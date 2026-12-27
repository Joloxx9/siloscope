package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// runActivity polls live sessions for push notifications and service alerts.
// Playback history no longer depends on it: the Silo ingester records
// plays from events. Without push notifications nothing here needs to run.
func (app *application) runActivity(ctx context.Context) {
	if app.notifications == nil {
		return
	}
	app.pollActivity(ctx)
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			app.pollActivity(ctx)
		}
	}
}

func (app *application) pollActivity(ctx context.Context) {
	var tasks sync.WaitGroup
	tasks.Add(1)
	go func() { defer tasks.Done(); app.pollNodeAlerts(ctx) }()
	tasks.Add(1)
	go func() {
		defer tasks.Done()
		var sessions []notificationSession
		body, _, err := app.fetch(ctx, "sessions", "/api/v2/admin/sessions", app.config.cacheTTL)
		available := err == nil && json.Unmarshal(body, &sessions) == nil && sessions != nil
		now := time.Now()
		if app.notifications != nil {
			app.notifications.observeService("Silo", "Silo", &available, now)
		}
		if available && app.notifications != nil {
			app.notifications.observeSessions("Silo", sessions, now)
		}
	}()
	tasks.Wait()
}

// playbackActivity is one History row: a viewing (viewings.go), with its
// totals and the client details of its latest sitting. The first block keeps the fields the
// History tab already reads; the rest expose what the play store now records.
type playbackActivity struct {
	Poster          string   `json:"poster_url,omitempty"`
	Series          string   `json:"series_name,omitempty"`
	Season          *int64   `json:"season_number,omitempty"`
	Episode         *int64   `json:"episode_number,omitempty"`
	EpisodeName     string   `json:"episode_name,omitempty"`
	ID              string   `json:"id"`
	Source          string   `json:"source"`
	Title           string   `json:"title"`
	TitleKey        string   `json:"title_key,omitempty"` // opens the title's stats page
	User            string   `json:"user"`
	Method          string   `json:"method"`
	Status          string   `json:"status"`
	StartedAt       string   `json:"started_at"`
	LastSeen        string   `json:"last_seen"`
	EndedAt         *string  `json:"ended_at,omitempty"`
	AlreadyActive   bool     `json:"already_active"`
	DurationSeconds int64    `json:"duration_seconds"`
	PersonID        *int64   `json:"person_id,omitempty"`
	Person          string   `json:"person,omitempty"`
	Profile         string   `json:"profile,omitempty"`
	State           string   `json:"state,omitempty"`
	Origin          string   `json:"origin"`
	EndReason       string   `json:"end_reason,omitempty"`
	PlayedSeconds   *float64 `json:"played_seconds,omitempty"`
	PausedSeconds   *float64 `json:"paused_seconds,omitempty"`
	Percent         *float64 `json:"percent_complete,omitempty"`
	Watched         *bool    `json:"watched,omitempty"`
	Client          string   `json:"client,omitempty"`
	Platform        string   `json:"platform,omitempty"`
	IP              string   `json:"ip_address,omitempty"`
	Location        string   `json:"location,omitempty"`
	Quality         string   `json:"quality,omitempty"`
	Sittings        int      `json:"sittings,omitempty"` // how many times it was opened and really watched
}

var activityMethods = map[string]string{"direct_play": "Direct play", "direct_stream": "Direct stream", "transcode": "Transcoding"}

// activityJSON serves GET /api/activity?limit=N&before=<unix ms>, newest
// activity first: when each viewing's latest sitting ended, or was last seen
// while active.
func (app *application) activityJSON(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Content-Type", "application/json")
	if app.store == nil {
		_, _ = writer.Write([]byte("[]"))
		return
	}
	limit, _ := strconv.Atoi(request.URL.Query().Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	before, _ := strconv.ParseInt(request.URL.Query().Get("before"), 10, 64)
	if before <= 0 {
		before = 1 << 62
	}
	all, viewings, err := app.store.loadViewings(request.Context())
	if err != nil {
		writeJSONError(writer, http.StatusInternalServerError, "Nie udało się odczytać historii")
		return
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].lastActivity > all[j].lastActivity })
	shown := []int64{}
	for _, view := range all {
		if view.lastActivity < before && len(shown) < limit {
			shown = append(shown, view.latest)
		}
	}
	ids, _ := json.Marshal(shown)
	rows, err := app.store.db.QueryContext(request.Context(), `SELECT p.id, p.source, COALESCE(p.title, ''), COALESCE(p.series_title, ''),
			p.season_number, p.episode_number, COALESCE(p.episode_title, ''), COALESCE(p.poster_url, ''),
			COALESCE(NULLIF(a.display_name, ''), NULLIF(a.username, ''), pe.display_name, ''), pe.id, COALESCE(pe.display_name, ''), COALESCE(p.profile_name, ''),
			COALESCE(p.play_method, ''), p.status, COALESCE(p.state, ''), p.origin, COALESCE(p.end_reason, ''),
			p.ended_at, p.updated_at, p.played_s IS NOT NULL,
			COALESCE(p.client_name, p.client_product, ''), COALESCE(p.platform, ''), COALESCE(p.ip_address, ''), COALESCE(p.location, ''),
			COALESCE(p.source_video_resolution, ''), COALESCE(p.media_type, '')
		FROM plays p
		LEFT JOIN accounts a ON a.id = p.account_id
		LEFT JOIN people pe ON pe.id = a.person_id
		WHERE p.id IN (SELECT value FROM json_each(?))
		ORDER BY COALESCE(p.ended_at, p.updated_at) DESC`, string(ids))
	if err != nil {
		writeJSONError(writer, http.StatusInternalServerError, "Nie udało się odczytać historii")
		return
	}
	defer rows.Close()
	entries := []playbackActivity{}
	for rows.Next() {
		var entry playbackActivity
		var id, updated int64
		var ended, season, episode, personID sql.NullInt64
		var measured bool
		var source, method, series, episodeTitle, mediaType string
		if err := rows.Scan(&id, &source, &entry.Title, &series, &season, &episode, &episodeTitle, &entry.Poster,
			&entry.User, &personID, &entry.Person, &entry.Profile, &method, &entry.Status, &entry.State, &entry.Origin, &entry.EndReason,
			&ended, &updated, &measured,
			&entry.Client, &entry.Platform, &entry.IP, &entry.Location, &entry.Quality, &mediaType); err != nil {
			writeJSONError(writer, http.StatusInternalServerError, "Nie udało się odczytać historii")
			return
		}
		view := viewings[id]
		if view == nil {
			continue
		}
		entry.ID = strconv.FormatInt(id, 10)
		entry.TitleKey, _, _ = titleKeyFor(mediaType, entry.Title, series, episode.Valid)
		entry.Source = map[string]string{"silo": "Silo", "plex": "Plex"}[source]
		if series != "" {
			entry.Series = series
			entry.EpisodeName = episodeTitle
			entry.Title = series + ": " + episodeTitle
		}
		if season.Valid {
			entry.Season = &season.Int64
		}
		if episode.Valid {
			entry.Episode = &episode.Int64
		}
		if entry.Profile != "" && entry.Profile != entry.User {
			entry.User = entry.User + " (" + entry.Profile + ")"
		}
		if entry.User == "" {
			entry.User = entry.Person
		}
		if personID.Valid {
			entry.PersonID = &personID.Int64
		}
		entry.Method = activityMethods[method]
		entry.StartedAt = time.UnixMilli(view.started).UTC().Format(time.RFC3339Nano)
		entry.LastSeen = time.UnixMilli(updated).UTC().Format(time.RFC3339Nano)
		if ended.Valid {
			text := time.UnixMilli(ended.Int64).UTC().Format(time.RFC3339Nano)
			entry.EndedAt = &text
			entry.LastSeen = text
		}
		entry.DurationSeconds = int64(view.played)
		if measured {
			entry.PlayedSeconds = &view.played
		}
		entry.PausedSeconds = &view.paused
		if view.percent.Valid {
			entry.Percent = &view.percent.Float64
		}
		entry.Watched = &view.finished
		entry.Sittings = view.attempts
		entries = append(entries, entry)
	}
	_ = json.NewEncoder(writer).Encode(entries)
}

func activityText(value string) string {
	text := []rune(strings.TrimSpace(value))
	if len(text) > 180 {
		text = text[:180]
	}
	return string(text)
}
