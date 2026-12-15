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

// subtitleAIJSON returns Silo's full AI job overview: active and recent jobs,
// status counts and the most used target languages. It shares its cache entry
// with the Tasks view, which reads the same endpoint.
func (a *application) subtitleAIJSON(w http.ResponseWriter, r *http.Request) {
	body, _, err := a.fetch(r.Context(), "jobs-subtitle-ai", jobsSubtitleAIPath, a.config.cacheTTL)
	if err != nil {
		log.Printf("upstream jobs-subtitle-ai: %v", err)
		writeJSONError(w, http.StatusServiceUnavailable, "Napisy AI nie są dostępne na tym serwerze Silo")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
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
	status, _, _, err := a.subtitleRequest(r.Context(), http.MethodPost, "/api/v2/subtitles/ai/jobs/"+id+"/cancel", nil, maxResponseBytes)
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
