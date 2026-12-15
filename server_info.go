package main

import (
	"encoding/json"
	"log"
	"net/http"
	"sync"
	"time"
)

// serverInfoJSON gathers what the Settings "Serwer" card shows: where Silo is
// reachable, its build and the library and account totals. Each part is
// fetched on its own, so one failing Silo endpoint only blanks its own rows.
func (a *application) serverInfoJSON(w http.ResponseWriter, r *http.Request) {
	parts := []struct {
		key, path string
	}{
		{"stats", "/api/v2/admin/stats"},
		{"build", "/api/v2/admin/system/build"},
		{"connections", "/api/v2/system/connections"},
	}
	results := make(map[string]json.RawMessage, len(parts))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, part := range parts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body, _, err := a.fetch(r.Context(), "server-info-"+part.key, part.path, time.Minute)
			if err != nil || !json.Valid(body) {
				if err != nil {
					log.Printf("server info %s: %v", part.key, err)
				}
				return
			}
			mu.Lock()
			results[part.key] = body
			mu.Unlock()
		}()
	}
	wg.Wait()

	siloURL := *a.config.siloURL
	siloURL.User = nil
	response := struct {
		SiloURL     string          `json:"silo_url"`
		Host        string          `json:"host"`
		Stats       json.RawMessage `json:"stats,omitempty"`
		Build       json.RawMessage `json:"build,omitempty"`
		Connections json.RawMessage `json:"connections,omitempty"`
	}{
		SiloURL:     siloURL.String(),
		Host:        siloURL.Hostname(),
		Stats:       results["stats"],
		Build:       results["build"],
		Connections: results["connections"],
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, response)
}
