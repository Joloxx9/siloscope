package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"regexp"
	"sync"
	"time"
)

// Upstream reads behind the Tasks view. Each one mirrors a section of Silo's
// own server activity popover.
const (
	jobsTasksPath          = "/api/v2/admin/tasks?include_hidden=true"
	jobsPreparationsPath   = nodeJobsPreparationsPath // shares its cache entry with the node task history
	preparationsCancelPath = "/api/v2/admin/downloads/preparations/cancel"
)

var preparationID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type jobsSection struct {
	Available bool              `json:"available"`
	Items     []json.RawMessage `json:"items"`
	Counts    json.RawMessage   `json:"counts,omitempty"`
}

type jobsResponse struct {
	Tasks        jobsSection `json:"tasks"`
	SubtitleAI   jobsSection `json:"subtitle_ai"`
	Preparations jobsSection `json:"preparations"`
}

// jobsJSON reports the work Silo is doing right now: running scheduled tasks,
// active AI subtitle jobs and download preparations. A section whose upstream
// read fails (for example 503 when the feature is not configured) is reported
// as unavailable instead of failing the whole response.
func (a *application) jobsJSON(w http.ResponseWriter, r *http.Request) {
	var response jobsResponse
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		response.Tasks = a.jobsSection(r.Context(), "jobs-tasks", jobsTasksPath, func(body []byte) (jobsSection, bool) {
			var payload struct {
				Items []json.RawMessage `json:"items"`
			}
			if json.Unmarshal(body, &payload) != nil || payload.Items == nil {
				return jobsSection{}, false
			}
			return jobsSection{Items: filterJobItems(payload.Items, "state", "running", "cancelling")}, true
		})
	}()
	go func() {
		defer wg.Done()
		response.SubtitleAI = a.jobsSection(r.Context(), "jobs-subtitle-ai", subtitleJobsPath, func(body []byte) (jobsSection, bool) {
			jobs, ok := decodeActiveSubtitleJobs(body)
			if !ok {
				return jobsSection{}, false
			}
			items := make([]json.RawMessage, 0, len(jobs))
			for _, job := range jobs {
				raw, err := json.Marshal(job)
				if err != nil {
					return jobsSection{}, false
				}
				items = append(items, raw)
			}
			return jobsSection{Items: items}, true
		})
	}()
	go func() {
		defer wg.Done()
		response.Preparations = a.jobsSection(r.Context(), "jobs-preparations", jobsPreparationsPath, func(body []byte) (jobsSection, bool) {
			var payload struct {
				Items  []json.RawMessage `json:"items"`
				Counts json.RawMessage   `json:"counts"`
			}
			if json.Unmarshal(body, &payload) != nil || payload.Items == nil {
				return jobsSection{}, false
			}
			return jobsSection{Items: filterJobItems(payload.Items, "state", "running", "queued", "retrying", "paused"), Counts: payload.Counts}, true
		})
	}()
	wg.Wait()

	if !response.Tasks.Available && !response.SubtitleAI.Available && !response.Preparations.Available {
		writeJSONError(w, http.StatusBadGateway, "Silo jest niedostępne")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}

func (a *application) jobsSection(ctx context.Context, cacheKey, upstreamPath string, decode func([]byte) (jobsSection, bool)) jobsSection {
	body, _, err := a.fetch(ctx, cacheKey, upstreamPath, a.config.cacheTTL)
	if err != nil {
		log.Printf("upstream %s: %v", cacheKey, err)
		return jobsSection{Items: []json.RawMessage{}}
	}
	section, ok := decode(body)
	if !ok {
		log.Printf("upstream %s: Silo returned an unexpected response", cacheKey)
		return jobsSection{Items: []json.RawMessage{}}
	}
	section.Available = true
	return section
}

// filterJobItems keeps the items whose string field matches one of values.
func filterJobItems(items []json.RawMessage, field string, values ...string) []json.RawMessage {
	kept := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		var record map[string]json.RawMessage
		if json.Unmarshal(item, &record) != nil {
			continue
		}
		var value string
		if json.Unmarshal(record[field], &value) != nil {
			continue
		}
		for _, want := range values {
			if value == want {
				kept = append(kept, item)
				break
			}
		}
	}
	return kept
}

// cancelPreparation asks Silo to cancel one download preparation. Silo stops a
// running encode, drops the job and fails the downloads waiting on it.
func (a *application) cancelPreparation(w http.ResponseWriter, r *http.Request) {
	if !sameOriginSettingsRequest(r) {
		writeJSONError(w, http.StatusForbidden, "Wymagane żądanie z tej samej strony")
		return
	}
	id := r.PathValue("id")
	if !preparationID.MatchString(id) {
		writeJSONError(w, http.StatusBadRequest, "Nieprawidłowe zadanie")
		return
	}
	body, _ := json.Marshal(map[string][]string{"ids": {id}})
	status, _, raw, err := a.siloAdmin(r.Context(), http.MethodPost, preparationsCancelPath, nil, body, maxResponseBytes)
	if err != nil {
		log.Printf("cancel preparation %s: %v", id, err)
		writeJSONError(w, http.StatusBadGateway, "Silo jest niedostępne")
		return
	}
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		writeJSONError(w, http.StatusBadGateway, "Ta wersja Silo nie pozwala przerywać przygotowania pobrań")
		return
	}
	var payload struct {
		Results []struct {
			ID      string `json:"id"`
			Outcome string `json:"outcome"`
		} `json:"results"`
	}
	outcome := ""
	if status == http.StatusOK && json.Unmarshal(raw, &payload) == nil && len(payload.Results) == 1 && payload.Results[0].ID == id {
		outcome = payload.Results[0].Outcome
	}
	if outcome != "applied" && outcome != "not_found" {
		log.Printf("cancel preparation %s: Silo returned %d, outcome %q", id, status, outcome)
		writeJSONError(w, http.StatusBadGateway, "Silo nie zatrzymało zadania")
		return
	}
	a.cache.mu.Lock()
	delete(a.cache.entries, "jobs-preparations")
	a.cache.mu.Unlock()
	if outcome == "not_found" {
		writeJSONError(w, http.StatusNotFound, "Zadanie już się zakończyło")
		return
	}
	if a.store != nil {
		// The encode is already stopped, so a history error only gets logged.
		if err := a.store.markPreparationCanceled(context.WithoutCancel(r.Context()), id, time.Now()); err != nil {
			log.Printf("cancel preparation %s: history: %v", id, err)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}
