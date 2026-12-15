package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Trickplay (seek-bar previews). Silo reports counts per library and files
// per item, but has no list of failing files, so a scan walks every movie and
// series once and keeps the files that failed.

const (
	trickplayLibrariesPath = "/api/v2/admin/trickplay/libraries"
	catalogItemsPath       = "/api/v2/admin/catalog/items"
)

type trickplayProblemFile struct {
	FileID        string `json:"file_id"`
	ItemID        string `json:"item_id,omitempty"` // the movie or episode holding the file, to regenerate just it
	Label         string `json:"label,omitempty"`
	Path          string `json:"path,omitempty"`
	State         string `json:"state"`
	Failures      int    `json:"failures"`
	LastError     string `json:"last_error,omitempty"`
	SidecarStatus string `json:"sidecar_status,omitempty"`
}

type trickplayProblemItem struct {
	ID    string                 `json:"id"`
	Type  string                 `json:"type"`
	Title string                 `json:"title"`
	Year  int                    `json:"year,omitempty"`
	Files []trickplayProblemFile `json:"files"`
}

type trickplayScanState struct {
	Running    bool                   `json:"running"`
	Checked    int                    `json:"checked"`
	Total      int                    `json:"total"`
	StartedAt  *time.Time             `json:"started_at,omitempty"`
	FinishedAt *time.Time             `json:"finished_at,omitempty"`
	Error      string                 `json:"error,omitempty"`
	Items      []trickplayProblemItem `json:"items"`
}

type trickplayScanner struct {
	mu    sync.Mutex
	state trickplayScanState
}

var trickplayScan = &trickplayScanner{state: trickplayScanState{Items: []trickplayProblemItem{}}}

func (s *trickplayScanner) snapshot() trickplayScanState {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.state
	state.Items = append([]trickplayProblemItem(nil), s.state.Items...)
	return state
}

// trickplayJSON returns Silo's per-library counts and the last scan.
func (a *application) trickplayJSON(w http.ResponseWriter, r *http.Request) {
	status, _, body, err := a.subtitleRequest(r.Context(), http.MethodGet, trickplayLibrariesPath, nil, maxResponseBytes)
	response := struct {
		Libraries json.RawMessage    `json:"libraries,omitempty"`
		Error     string             `json:"error,omitempty"`
		Scan      trickplayScanState `json:"scan"`
	}{Scan: trickplayScan.snapshot()}
	switch {
	case err != nil:
		log.Printf("upstream trickplay: %v", err)
		response.Error = "Silo jest niedostępne"
	case status == http.StatusServiceUnavailable:
		response.Error = "Trickplay nie jest dostępny na tym serwerze Silo"
	case status == http.StatusForbidden || status == http.StatusUnauthorized:
		response.Error = "Klucz Siloscope nie ma dostępu do trickplay"
	case status != http.StatusOK || !json.Valid(body):
		log.Printf("upstream trickplay: Silo returned %d", status)
		response.Error = "Silo nie podało stanu trickplay"
	default:
		response.Libraries = body
	}
	writeJSON(w, http.StatusOK, response)
}

// startTrickplayScan looks for failing files in the background.
func (a *application) startTrickplayScan(w http.ResponseWriter, r *http.Request) {
	if !sameOriginSettingsRequest(r) {
		writeJSONError(w, http.StatusForbidden, "Wymagane żądanie z tej samej strony")
		return
	}
	trickplayScan.mu.Lock()
	if trickplayScan.state.Running {
		trickplayScan.mu.Unlock()
		writeJSON(w, http.StatusAccepted, trickplayScan.snapshot())
		return
	}
	now := time.Now()
	trickplayScan.state = trickplayScanState{Running: true, StartedAt: &now, Items: []trickplayProblemItem{}}
	trickplayScan.mu.Unlock()
	go a.runTrickplayScan()
	writeJSON(w, http.StatusAccepted, trickplayScan.snapshot())
}

type trickplayCatalogVersion struct {
	FileID   string `json:"file_id"`
	FilePath string `json:"file_path"`
}

type trickplayCatalogItem struct {
	ContentID     string                    `json:"content_id"`
	Type          string                    `json:"type"`
	Title         string                    `json:"title"`
	Year          int                       `json:"year"`
	SeriesTitle   string                    `json:"series_title"`
	SeasonNumber  *int                      `json:"season_number"`
	EpisodeNumber *int                      `json:"episode_number"`
	Versions      []trickplayCatalogVersion `json:"versions"`
}

func (item trickplayCatalogItem) label() string {
	if item.Type != "episode" {
		return item.Title
	}
	label := item.SeriesTitle
	if item.SeasonNumber != nil && item.EpisodeNumber != nil {
		label += fmt.Sprintf(" S%02dE%02d", *item.SeasonNumber, *item.EpisodeNumber)
	}
	if item.Title != "" {
		label += " – " + item.Title
	}
	return strings.TrimSpace(label)
}

func (a *application) runTrickplayScan() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	finish := func(message string) {
		trickplayScan.mu.Lock()
		now := time.Now()
		trickplayScan.state.Running = false
		trickplayScan.state.FinishedAt = &now
		trickplayScan.state.Error = message
		trickplayScan.mu.Unlock()
	}

	// Pass 1: every catalog item, to name files and find movies and series.
	files := map[string]trickplayProblemFile{}
	var parents []trickplayCatalogItem
	withPaths := true
	cursor := ""
	for {
		query := url.Values{"limit": {"200"}}
		if withPaths {
			query.Set("include_file_paths", "true")
		}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		status, _, body, err := a.subtitleRequest(ctx, http.MethodGet, catalogItemsPath+"?"+query.Encode(), nil, maxResponseBytes)
		if err == nil && withPaths && cursor == "" && (status == http.StatusForbidden || status == http.StatusBadRequest || status == http.StatusUnprocessableEntity) {
			withPaths = false // a scoped key may not read paths; names still work
			continue
		}
		if err != nil || status != http.StatusOK {
			log.Printf("trickplay scan: catalog page: status %d, %v", status, err)
			finish("Nie udało się odczytać katalogu Silo")
			return
		}
		var page struct {
			Items []trickplayCatalogItem `json:"items"`
			Page  *struct {
				NextCursor string `json:"next_cursor"`
				HasMore    bool   `json:"has_more"`
			} `json:"page"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			finish("Silo zwróciło nieprawidłowy katalog")
			return
		}
		for _, item := range page.Items {
			for _, version := range item.Versions {
				files[version.FileID] = trickplayProblemFile{ItemID: item.ContentID, Label: item.label(), Path: version.FilePath}
			}
			if item.Type == "movie" || item.Type == "series" {
				parents = append(parents, item)
			}
		}
		if page.Page == nil || !page.Page.HasMore || page.Page.NextCursor == "" {
			break
		}
		cursor = page.Page.NextCursor
	}
	trickplayScan.mu.Lock()
	trickplayScan.state.Total = len(parents)
	trickplayScan.mu.Unlock()

	// Pass 2: each movie's and series' files; keep the ones that failed.
	for _, parent := range parents {
		status, _, body, err := a.subtitleRequest(ctx, http.MethodGet, "/api/v2/admin/items/"+url.PathEscape(parent.ContentID)+"/trickplay", nil, maxResponseBytes)
		if ctx.Err() != nil {
			finish("Skanowanie trwało zbyt długo")
			return
		}
		var result struct {
			Files []trickplayProblemFile `json:"files"`
		}
		if err == nil && status == http.StatusOK && json.Unmarshal(body, &result) == nil {
			problem := trickplayProblemItem{ID: parent.ContentID, Type: parent.Type, Title: parent.Title, Year: parent.Year}
			for _, file := range result.Files {
				if file.State != "unusable" && file.Failures == 0 && file.LastError == "" &&
					file.SidecarStatus != "sidecar_stale" && file.SidecarStatus != "sidecar_invalid" {
					continue
				}
				if known, ok := files[file.FileID]; ok {
					file.ItemID, file.Label, file.Path = known.ItemID, known.Label, known.Path
				}
				problem.Files = append(problem.Files, file)
			}
			trickplayScan.mu.Lock()
			if len(problem.Files) > 0 {
				trickplayScan.state.Items = append(trickplayScan.state.Items, problem)
			}
			trickplayScan.mu.Unlock()
		}
		trickplayScan.mu.Lock()
		trickplayScan.state.Checked++
		trickplayScan.mu.Unlock()
	}
	finish("")
}

// regenerateTrickplay queues an item's previews ahead of the backlog.
func (a *application) regenerateTrickplay(w http.ResponseWriter, r *http.Request) {
	if !sameOriginSettingsRequest(r) {
		writeJSONError(w, http.StatusForbidden, "Wymagane żądanie z tej samej strony")
		return
	}
	id := r.PathValue("id")
	if !diagnosticID.MatchString(id) {
		writeJSONError(w, http.StatusBadRequest, "Nieprawidłowa pozycja")
		return
	}
	status, _, body, err := a.subtitleRequest(r.Context(), http.MethodPost, "/api/v2/admin/items/"+url.PathEscape(id)+"/trickplay/regenerate", nil, maxResponseBytes)
	switch {
	case err != nil:
		log.Printf("regenerate trickplay %s: %v", id, err)
		writeJSONError(w, http.StatusBadGateway, "Silo jest niedostępne")
	case status == http.StatusAccepted || status == http.StatusOK:
		var result struct {
			Requeued int `json:"requeued"`
		}
		_ = json.Unmarshal(body, &result)
		// The files are queued again, so drop them from the problem list.
		trickplayScan.mu.Lock()
		items := trickplayScan.state.Items[:0]
		for _, item := range trickplayScan.state.Items {
			if item.ID == id {
				continue
			}
			files := make([]trickplayProblemFile, 0, len(item.Files))
			for _, file := range item.Files {
				if file.ItemID != id {
					files = append(files, file)
				}
			}
			if len(files) > 0 {
				item.Files = files
				items = append(items, item)
			}
		}
		trickplayScan.state.Items = items
		trickplayScan.mu.Unlock()
		writeJSON(w, http.StatusAccepted, result)
	case status == http.StatusNotFound:
		writeJSONError(w, http.StatusNotFound, "Nie znaleziono plików tej pozycji")
	case status == http.StatusConflict:
		writeJSONError(w, http.StatusConflict, "Biblioteka tej pozycji nie generuje trickplay")
	default:
		log.Printf("regenerate trickplay %s: Silo returned %d", id, status)
		writeJSONError(w, http.StatusBadGateway, "Silo nie przyjęło ponownego generowania")
	}
}
