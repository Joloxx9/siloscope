package main

import (
	"context"
	"encoding/json"
	"log"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The files Silo prepared for offline downloads. Silo keeps one while a device
// waits for it and for a cache period after its last use, then deletes it.
const (
	preparedFilesPath     = "/api/v2/admin/downloads/storage/files?sort=created&limit=200"
	preparedFilesMaxPages = 5
)

// preparedFile is what Silo still holds of one finished preparation, by the
// preparation's id.
type preparedFile struct {
	ID           string `json:"id"`
	State        string `json:"state"` // Silo's in_use, cached or expired; missing when Silo has no record of it
	Location     string `json:"location,omitempty"`
	LocationName string `json:"location_name,omitempty"`
	Bytes        int64  `json:"bytes"`
	ExpiresAt    string `json:"expires_at,omitempty"`
	Waiting      int    `json:"waiting"`
	Downloading  int    `json:"downloading"`
	Finished     int    `json:"finished"`
}

// neverFinished reports a preparation that was stopped before it made a file:
// Silo keeps the empty record when the last device cancels its download.
func (file *preparedFile) neverFinished() bool {
	return file.State == "expired" && file.Bytes == 0
}

// checkFinishedPreparations corrects the history of jobs that just left Silo's
// queue. Leaving it looks the same whether the encode finished or was canceled,
// in Silo or on the device; only a finished one has a file. checked holds the
// runs already found to have one.
func (a *application) checkFinishedPreparations(ctx context.Context, checked map[string]bool, now time.Time) error {
	rows, err := a.store.db.QueryContext(ctx, `SELECT id, finished_at FROM node_jobs
		WHERE kind = 'preparation' AND state = 'done' AND finished_at > ?`, now.Add(-time.Hour).UnixMilli())
	if err != nil {
		return err
	}
	runs := map[string]string{}
	for rows.Next() {
		var id string
		var finished int64
		if err := rows.Scan(&id, &finished); err != nil {
			rows.Close()
			return err
		}
		if run := id + "@" + strconv.FormatInt(finished, 10); !checked[run] {
			runs[id] = run
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(runs) == 0 {
		return err
	}
	// A list cached while the job still ran would lack its file.
	a.cache.mu.Lock()
	for key := range a.cache.entries {
		if strings.HasPrefix(key, "prepared-files-") {
			delete(a.cache.entries, key)
		}
	}
	a.cache.mu.Unlock()
	files, complete, err := a.preparedFiles(ctx)
	if err != nil {
		return err
	}
	for id, run := range runs {
		file := files[id]
		if file == nil && !complete {
			continue
		}
		if file == nil || file.neverFinished() {
			if err := a.store.markUnfinishedPreparation(ctx, id); err != nil {
				return err
			}
			continue
		}
		checked[run] = true
	}
	return nil
}

// preparedFiles lists ready and deleted files. complete is false when Silo has
// more than were read, so a file not listed may still exist.
func (a *application) preparedFiles(ctx context.Context) (files map[string]*preparedFile, complete bool, err error) {
	files, complete = map[string]*preparedFile{}, true
	// Expired first: a file prepared again between the reads then ends up ready.
	for _, state := range []string{"expired", ""} {
		cursor := ""
		for page := 0; ; page++ {
			if page == preparedFilesMaxPages {
				complete = false
				break
			}
			path := preparedFilesPath
			if state != "" {
				path += "&state=" + state
			}
			if cursor != "" {
				path += "&cursor=" + url.QueryEscape(cursor)
			}
			body, _, err := a.fetch(ctx, "prepared-files-"+state+"-"+strconv.Itoa(page), path, a.config.cacheTTL)
			if err != nil {
				return nil, false, err
			}
			var payload struct {
				Items []*preparedFile `json:"items"`
				Page  struct {
					NextCursor string `json:"next_cursor"`
				} `json:"page"`
			}
			if err := json.Unmarshal(body, &payload); err != nil {
				return nil, false, err
			}
			for _, file := range payload.Items {
				if file != nil {
					files[file.ID] = file
				}
			}
			if cursor = payload.Page.NextCursor; cursor == "" {
				break
			}
		}
	}
	return files, complete, nil
}

// addPreparedFiles attaches to each finished preparation the file Silo holds.
// Without an answer from Silo the entries stay as they are.
func (a *application) addPreparedFiles(ctx context.Context, entries []nodeJobEntry) {
	needed := false
	for _, entry := range entries {
		needed = needed || entry.Kind == "preparation" && entry.State == "done"
	}
	if !needed || a.config.siloURL == nil {
		return
	}
	files, complete, err := a.preparedFiles(ctx)
	if err != nil {
		log.Printf("prepared download files: %v", err)
		return
	}
	for index := range entries {
		entry := &entries[index]
		if entry.Kind != "preparation" || entry.State != "done" {
			continue
		}
		if file := files[entry.ID]; file != nil && file.neverFinished() {
			entry.State = "canceled"
		} else if file != nil {
			entry.File = file
		} else if complete {
			entry.File = &preparedFile{ID: entry.ID, State: "missing"}
		}
	}
}
