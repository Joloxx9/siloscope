package main

import (
	"context"
	"encoding/json"
	"log"
	"net/url"
	"strconv"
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
		if file := files[entry.ID]; file != nil {
			entry.File = file
		} else if complete {
			entry.File = &preparedFile{ID: entry.ID, State: "missing"}
		}
	}
}
