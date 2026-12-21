package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

// The Subtitles view reads Silo's stored-subtitle list and its AI job overview,
// and offers the administrator actions Silo's own Admin › Subtitles page has:
// download, delete and stopping an AI job.

const (
	subtitlesListPath   = "/api/v2/admin/subtitles"
	subtitlesPageSize   = "50"
	maxSubtitleDownload = 8 << 20
)

// subtitleRequest sends one administrator request to Silo and returns the
// status, headers and body (bounded by limit).
func (a *application) subtitleRequest(ctx context.Context, method, endpoint string, header http.Header, limit int64) (int, http.Header, []byte, error) {
	upstream := *a.config.siloURL
	path, query, _ := strings.Cut(endpoint, "?")
	upstream.Path = strings.TrimRight(upstream.Path, "/") + path
	upstream.RawQuery = query
	client := *a.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := a.doSilo(ctx, &client, func() (*http.Request, error) {
		request, err := http.NewRequestWithContext(ctx, method, upstream.String(), nil)
		if err != nil {
			return nil, err
		}
		for key, values := range header {
			request.Header[key] = values
		}
		request.Header.Set("Authorization", "Bearer "+a.config.apiKey)
		if request.Header.Get("Accept") == "" {
			request.Header.Set("Accept", "application/json")
		}
		return request, nil
	})
	if err != nil {
		return 0, nil, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return 0, nil, nil, err
	}
	if int64(len(body)) > limit {
		return 0, nil, nil, errors.New("Silo response is too large")
	}
	return response.StatusCode, response.Header, body, nil
}

// subtitlesJSON lists stored subtitles, newest first, 50 per page.
func (a *application) subtitlesJSON(w http.ResponseWriter, r *http.Request) {
	query := url.Values{"limit": {subtitlesPageSize}}
	for _, key := range []string{"provider", "language", "q", "cursor"} {
		value := strings.TrimSpace(r.URL.Query().Get(key))
		if value == "" {
			continue
		}
		if len(value) > 8192 || (key != "cursor" && len(value) > 200) {
			writeJSONError(w, http.StatusBadRequest, "Nieprawidłowy filtr napisów")
			return
		}
		query.Set(key, value)
	}
	status, _, body, err := a.subtitleRequest(r.Context(), http.MethodGet, subtitlesListPath+"?"+query.Encode(), nil, maxResponseBytes)
	switch {
	case err != nil:
		log.Printf("upstream subtitles: %v", err)
		writeJSONError(w, http.StatusBadGateway, "Silo jest niedostępne")
	case status == http.StatusServiceUnavailable:
		writeJSONError(w, http.StatusServiceUnavailable, "Zarządzanie napisami nie jest dostępne na tym serwerze Silo")
	case status == http.StatusUnprocessableEntity || status == http.StatusBadRequest:
		writeJSONError(w, http.StatusBadRequest, "Silo odrzuciło filtr lub stronę")
	case status != http.StatusOK || !json.Valid(body):
		log.Printf("upstream subtitles: Silo returned %d", status)
		writeJSONError(w, http.StatusBadGateway, "Silo nie wyświetliło listy napisów")
	default:
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}
}

// Silo's administrator AI subtitle job API: the active queue across accounts,
// and outcome counts for a rolling day, week or month.
const (
	subtitleJobsPath       = "/api/v2/admin/subtitle-jobs?limit=200"
	subtitleJobHistoryPath = "/api/v2/admin/subtitle-jobs/history?period="
)

type siloSubtitleJob struct {
	ID          string  `json:"id"`
	MediaFileID string  `json:"media_file_id"`
	Title       string  `json:"title"`
	Season      *int    `json:"season"`
	Episode     *int    `json:"episode"`
	Requester   string  `json:"requester"`
	Kind        string  `json:"kind"`
	Status      string  `json:"status"`
	Language    string  `json:"language"`
	Progress    float64 `json:"progress"`
	UpdatedAt   string  `json:"updated_at"`
}

// subtitleAIJob is the job shape the Tasks and Subtitles views render.
type subtitleAIJob struct {
	ID             string  `json:"id"`
	MediaFileID    string  `json:"media_file_id"`
	Title          string  `json:"title,omitempty"`
	SeasonNumber   *int    `json:"season_number,omitempty"`
	EpisodeNumber  *int    `json:"episode_number,omitempty"`
	RequestedBy    string  `json:"requested_by,omitempty"`
	Kind           string  `json:"kind"`
	Status         string  `json:"status"`
	TargetLanguage string  `json:"target_language,omitempty"`
	Progress       float64 `json:"progress"`
	UpdatedAt      string  `json:"updated_at,omitempty"`
}

func convertSubtitleJobs(rows []siloSubtitleJob) []subtitleAIJob {
	jobs := make([]subtitleAIJob, 0, len(rows))
	for _, row := range rows {
		jobs = append(jobs, subtitleAIJob{
			ID: row.ID, MediaFileID: row.MediaFileID, Title: row.Title, SeasonNumber: row.Season, EpisodeNumber: row.Episode,
			RequestedBy: row.Requester, Kind: row.Kind, Status: row.Status, TargetLanguage: row.Language,
			Progress: row.Progress, UpdatedAt: row.UpdatedAt,
		})
	}
	return jobs
}

// decodeActiveSubtitleJobs reads one page of Silo's active AI job queue.
func decodeActiveSubtitleJobs(body []byte) ([]subtitleAIJob, bool) {
	var payload struct {
		Items []siloSubtitleJob `json:"items"`
	}
	if json.Unmarshal(body, &payload) != nil || payload.Items == nil {
		return nil, false
	}
	return convertSubtitleJobs(payload.Items), true
}

type subtitleJobCounts struct {
	Completed int `json:"completed"`
	Failed    int `json:"failed"`
}

type subtitleJobHistory struct {
	subtitleJobCounts
	Recent    []siloSubtitleJob `json:"recent"`
	Languages []struct {
		Language  string `json:"language"`
		Completed int    `json:"completed"`
	} `json:"languages"`
}

type subtitleLanguageCount struct {
	Language string `json:"language"`
	Count    int    `json:"count"`
}

type subtitleAIOverview struct {
	Active    []subtitleAIJob         `json:"active"`
	Recent    []subtitleAIJob         `json:"recent"`
	Last24h   *subtitleJobCounts      `json:"last_24h,omitempty"`
	Last7d    *subtitleJobCounts      `json:"last_7d,omitempty"`
	Last30d   *subtitleJobCounts      `json:"last_30d,omitempty"`
	Languages []subtitleLanguageCount `json:"languages"`
}

// subtitleAIJSON returns the AI job overview: active jobs, recent outcomes,
// counts for 24 hours, 7 days and 30 days, and the most used languages. The
// active queue shares its cache entry with the Tasks view.
func (a *application) subtitleAIJSON(w http.ResponseWriter, r *http.Request) {
	var overview subtitleAIOverview
	var activeOK bool
	periods := []string{"day", "week", "month"}
	histories := make([]*subtitleJobHistory, len(periods))
	var wg sync.WaitGroup
	wg.Add(1 + len(periods))
	go func() {
		defer wg.Done()
		body, _, err := a.fetch(r.Context(), "jobs-subtitle-ai", subtitleJobsPath, a.config.cacheTTL)
		if err != nil {
			log.Printf("upstream jobs-subtitle-ai: %v", err)
			return
		}
		overview.Active, activeOK = decodeActiveSubtitleJobs(body)
	}()
	for i, period := range periods {
		go func() {
			defer wg.Done()
			body, _, err := a.fetch(r.Context(), "subtitle-ai-history-"+period, subtitleJobHistoryPath+period, a.config.cacheTTL)
			if err != nil {
				log.Printf("upstream subtitle-ai-history-%s: %v", period, err)
				return
			}
			var history subtitleJobHistory
			if json.Unmarshal(body, &history) == nil {
				histories[i] = &history
			}
		}()
	}
	wg.Wait()
	if !activeOK {
		writeJSONError(w, http.StatusServiceUnavailable, "Napisy AI nie są dostępne na tym serwerze Silo")
		return
	}
	overview.Recent = []subtitleAIJob{}
	overview.Languages = []subtitleLanguageCount{}
	for i, target := range []**subtitleJobCounts{&overview.Last24h, &overview.Last7d, &overview.Last30d} {
		if histories[i] != nil {
			counts := histories[i].subtitleJobCounts
			*target = &counts
		}
	}
	// The longest period carries the most recent outcomes and languages.
	for i := len(histories) - 1; i >= 0; i-- {
		if history := histories[i]; history != nil {
			overview.Recent = convertSubtitleJobs(history.Recent)
			for _, language := range history.Languages {
				overview.Languages = append(overview.Languages, subtitleLanguageCount{Language: language.Language, Count: language.Completed})
			}
			break
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, overview)
}

func subtitleID(r *http.Request) (string, bool) {
	id := r.PathValue("id")
	number, err := strconv.ParseInt(id, 10, 64)
	return id, err == nil && number > 0 && strconv.FormatInt(number, 10) == id
}

// deleteSubtitle removes one stored subtitle. Silo requires the current
// revision's ETag, so it is read first and sent back as If-Match.
func (a *application) deleteSubtitle(w http.ResponseWriter, r *http.Request) {
	if !sameOriginSettingsRequest(r) {
		writeJSONError(w, http.StatusForbidden, "Wymagane żądanie z tej samej strony")
		return
	}
	id, ok := subtitleID(r)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "Nieprawidłowe napisy")
		return
	}
	endpoint := subtitlesListPath + "/" + id
	status, header, _, err := a.subtitleRequest(r.Context(), http.MethodGet, endpoint, nil, maxResponseBytes)
	if err == nil && status == http.StatusOK && header.Get("ETag") != "" {
		status, _, _, err = a.subtitleRequest(r.Context(), http.MethodDelete, endpoint, http.Header{"If-Match": {header.Get("ETag")}}, maxResponseBytes)
	}
	switch {
	case err != nil:
		log.Printf("delete subtitle %s: %v", id, err)
		writeJSONError(w, http.StatusBadGateway, "Silo jest niedostępne; przeładuj, aby sprawdzić, czy napisy zostały usunięte")
	case status == http.StatusNoContent || status == http.StatusNotFound:
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	case status == http.StatusPreconditionFailed:
		writeJSONError(w, http.StatusConflict, "Napisy zmieniły się w trakcie usuwania; spróbuj ponownie")
	default:
		log.Printf("delete subtitle %s: Silo returned %d", id, status)
		writeJSONError(w, http.StatusBadGateway, "Silo nie usunęło napisów")
	}
}

// downloadSubtitle passes a stored subtitle file through as an attachment.
func (a *application) downloadSubtitle(w http.ResponseWriter, r *http.Request) {
	id, ok := subtitleID(r)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "Nieprawidłowe napisy")
		return
	}
	status, header, body, err := a.subtitleRequest(r.Context(), http.MethodGet, subtitlesListPath+"/"+id+"/download", http.Header{"Accept": {"*/*"}}, maxSubtitleDownload)
	switch {
	case err != nil:
		log.Printf("download subtitle %s: %v", id, err)
		writeJSONError(w, http.StatusBadGateway, "Silo jest niedostępne")
		return
	case status == http.StatusNotFound:
		writeJSONError(w, http.StatusNotFound, "Nie znaleziono napisów")
		return
	case status != http.StatusOK:
		writeJSONError(w, http.StatusBadGateway, "Silo nie odczytało napisów")
		return
	}
	filename := "subtitle-" + id
	if _, params, err := mime.ParseMediaType(header.Get("Content-Disposition")); err == nil && params["filename"] != "" {
		filename = params["filename"]
	}
	contentType := header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write(body)
}

// cancelSubtitleAIJob asks Silo to stop a pending or running AI job.
func (a *application) cancelSubtitleAIJob(w http.ResponseWriter, r *http.Request) {
	if !sameOriginSettingsRequest(r) {
		writeJSONError(w, http.StatusForbidden, "Wymagane żądanie z tej samej strony")
		return
	}
	id, ok := subtitleID(r)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "Nieprawidłowe zadanie")
		return
	}
	status, _, _, err := a.subtitleRequest(r.Context(), http.MethodPost, "/api/v2/admin/subtitle-jobs/"+id+"/cancel", nil, maxResponseBytes)
	switch {
	case err != nil:
		log.Printf("cancel subtitle job %s: %v", id, err)
		writeJSONError(w, http.StatusBadGateway, "Silo jest niedostępne")
	case status == http.StatusNoContent:
		a.cache.mu.Lock()
		delete(a.cache.entries, "jobs-subtitle-ai")
		a.cache.mu.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	case status == http.StatusNotFound:
		writeJSONError(w, http.StatusNotFound, "Nie znaleziono zadania")
	default:
		log.Printf("cancel subtitle job %s: Silo returned %d", id, status)
		writeJSONError(w, http.StatusBadGateway, "Silo nie zatrzymało zadania")
	}
}
