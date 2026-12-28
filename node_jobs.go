package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Node task history. Silo lists a download preparation only while it waits or
// runs, and a failed one for 24 hours, so Siloscope keeps its own record: each
// poll saves every listed job, and a job that leaves the list is marked
// finished. Streams a node transcoded come from the play store.

const (
	nodeJobsPollInterval = 15 * time.Second
	nodeJobsRetention    = 365 * 24 * time.Hour
	// Silo's maximum page; a full page may leave jobs out, so nothing is
	// marked finished from it.
	nodeJobsPreparationsLimit = 500
	nodeJobsPreparationsPath  = "/api/v2/admin/downloads/preparations?limit=500"
)

func (a *application) runNodeJobs(ctx context.Context) {
	checked := map[string]bool{}
	a.pollNodeJobs(ctx, checked)
	ticker := time.NewTicker(nodeJobsPollInterval)
	defer ticker.Stop()
	prune := time.NewTicker(24 * time.Hour)
	defer prune.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.pollNodeJobs(ctx, checked)
		case now := <-prune.C:
			_, _ = a.store.db.ExecContext(ctx, `DELETE FROM node_jobs WHERE COALESCE(finished_at, last_seen) < ?`, now.Add(-nodeJobsRetention).UnixMilli())
		}
	}
}

func (a *application) pollNodeJobs(ctx context.Context, checked map[string]bool) {
	body, _, err := a.fetch(ctx, "jobs-preparations", nodeJobsPreparationsPath, a.config.cacheTTL)
	if err != nil {
		return
	}
	var payload struct {
		Items []json.RawMessage `json:"items"`
	}
	if json.Unmarshal(body, &payload) != nil || payload.Items == nil {
		return
	}
	if err := a.store.recordPreparations(ctx, payload.Items, len(payload.Items) < nodeJobsPreparationsLimit, time.Now()); err != nil {
		log.Printf("node task history: %v", err)
		return
	}
	if err := a.checkFinishedPreparations(ctx, checked, time.Now()); err != nil {
		log.Printf("node task history: prepared files: %v", err)
	}
}

type preparationRecord struct {
	ID       string `json:"id"`
	State    string `json:"state"`
	Created  string `json:"created_at"`
	Started  string `json:"started_at"`
	FailedAt string `json:"failed_at"`
	Worker   *struct {
		Kind   string          `json:"kind"`
		NodeID json.RawMessage `json:"node_id"`
		Name   string          `json:"name"`
	} `json:"worker"`
}

func unixMilliOrNil(value string) any {
	if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return parsed.UnixMilli()
	}
	return nil
}

// recordPreparations saves the jobs Silo lists now. When complete is true the
// list holds every open job, so open jobs missing from it have finished: one
// last seen running is taken for done until checkFinishedPreparations looks for
// its file, and one last seen waiting or paused was
// canceled. A list read just before a cancel does not reopen the job.
func (s *store) recordPreparations(ctx context.Context, items []json.RawMessage, complete bool, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	at := now.UnixMilli()
	seen := make([]any, 0, len(items))
	for _, raw := range items {
		var job preparationRecord
		if json.Unmarshal(raw, &job) != nil || job.ID == "" || job.State == "" {
			continue
		}
		seen = append(seen, job.ID)
		var nodeID, nodeName, workerKind any
		if job.Worker != nil {
			workerKind = job.Worker.Kind
			nodeName = nullIfEmpty(job.Worker.Name)
			if id := strings.Trim(string(job.Worker.NodeID), `"`); id != "" && id != "null" {
				nodeID = id
			}
		}
		finished := unixMilliOrNil(job.FailedAt)
		// A started_at replaces an older one only when present, so a job that
		// waits to retry keeps when it last ran.
		if _, err := tx.ExecContext(ctx, `INSERT INTO node_jobs (id, kind, state, node_id, node_name, worker_kind, created_at, started_at, finished_at, first_seen, last_seen, data)
			VALUES (?, 'preparation', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET state = excluded.state,
				node_id = COALESCE(excluded.node_id, node_jobs.node_id),
				node_name = COALESCE(excluded.node_name, node_jobs.node_name),
				worker_kind = COALESCE(excluded.worker_kind, node_jobs.worker_kind),
				started_at = COALESCE(excluded.started_at, node_jobs.started_at),
				finished_at = excluded.finished_at,
				last_seen = excluded.last_seen, data = excluded.data
			WHERE node_jobs.state != 'canceled' OR excluded.last_seen > node_jobs.finished_at + 60000`,
			job.ID, job.State, nodeID, nodeName, workerKind, unixMilliOrNil(job.Created), unixMilliOrNil(job.Started), finished,
			at, at, string(raw)); err != nil {
			return err
		}
	}
	if complete {
		query := `UPDATE node_jobs SET state = CASE WHEN state = 'running' THEN 'done' ELSE 'canceled' END, finished_at = ?
			WHERE kind = 'preparation' AND state IN ('running', 'queued', 'retrying', 'paused')`
		args := []any{at}
		if len(seen) > 0 {
			query += ` AND id NOT IN (` + strings.TrimSuffix(strings.Repeat("?,", len(seen)), ",") + `)`
			args = append(args, seen...)
		}
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// markPreparationCanceled records a job canceled from Siloscope, even when a
// poll already took its absence for a finished encode.
func (s *store) markPreparationCanceled(ctx context.Context, id string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `UPDATE node_jobs SET state = 'canceled', finished_at = ? WHERE kind = 'preparation' AND id = ?`, now.UnixMilli(), id)
	return err
}

// markUnfinishedPreparation turns a job taken for done into a canceled one.
func (s *store) markUnfinishedPreparation(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `UPDATE node_jobs SET state = 'canceled' WHERE kind = 'preparation' AND id = ? AND state = 'done'`, id)
	return err
}

func nullIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// nodeJobEntry is one row of a node's task history: a download preparation
// (with Silo's last listing of it in job) or a stream the node served.
type nodeJobEntry struct {
	Kind       string          `json:"kind"` // preparation, stream
	ID         string          `json:"id"`
	State      string          `json:"state"`
	At         int64           `json:"at"` // unix ms the row sorts by: when it finished, or was last seen
	CreatedAt  *int64          `json:"created_at,omitempty"`
	StartedAt  *int64          `json:"started_at,omitempty"`
	FinishedAt *int64          `json:"finished_at,omitempty"`
	Job        json.RawMessage `json:"job,omitempty"`
	Stream     *nodeStream     `json:"stream,omitempty"`
	File       *preparedFile   `json:"file,omitempty"` // a finished preparation's file, when Silo reports it
}

type nodeStream struct {
	Title          string `json:"title"`
	Series         string `json:"series_name,omitempty"`
	Season         *int64 `json:"season_number,omitempty"`
	Episode        *int64 `json:"episode_number,omitempty"`
	EpisodeName    string `json:"episode_name,omitempty"`
	User           string `json:"user,omitempty"`
	Profile        string `json:"profile,omitempty"`
	Device         string `json:"device,omitempty"`
	Platform       string `json:"platform,omitempty"`
	Method         string `json:"method,omitempty"`
	VideoDecision  string `json:"video_decision,omitempty"`
	AudioDecision  string `json:"audio_decision,omitempty"`
	Reason         string `json:"reason,omitempty"`
	HWEncode       string `json:"hw_encode,omitempty"`
	ToneMapping    string `json:"tone_mapping,omitempty"`
	SourceVideo    string `json:"source_video_codec,omitempty"`
	SourceRes      string `json:"source_resolution,omitempty"`
	SourceRange    string `json:"source_dynamic_range,omitempty"`
	SourceAudio    string `json:"source_audio_codec,omitempty"`
	SourceChannels *int64 `json:"source_audio_channels,omitempty"`
	SourceBitrate  *int64 `json:"source_bitrate_kbps,omitempty"`
	StreamVideo    string `json:"stream_video_codec,omitempty"`
	StreamRes      string `json:"stream_resolution,omitempty"`
	StreamAudio    string `json:"stream_audio_codec,omitempty"`
	StreamChannels *int64 `json:"stream_audio_channels,omitempty"`
	StreamBitrate  *int64 `json:"stream_bitrate_kbps,omitempty"`
	Container      string `json:"container,omitempty"`
	PlayedSeconds  *int64 `json:"played_seconds,omitempty"`
}

// nodeJobsJSON serves GET /api/nodes/{id}/jobs?name=<node name>&limit=N&before=<unix ms>&after=<kind>:<id>:
// the node's download preparations and streams, newest first. Streams are
// matched by the node's name, which is what the play store keeps. before and
// after name the last row already shown; several jobs can share its time.
// GET /api/jobs/preparations serves every preparation, wherever it ran.
func (a *application) nodeJobsJSON(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if a.store == nil {
		_, _ = w.Write([]byte(`{"available":false,"items":[]}`))
		return
	}
	id := r.PathValue("id")
	query := r.URL.Query()
	name := ""
	if id != "" {
		name = strings.TrimSpace(query.Get("name"))
	}
	limit, _ := strconv.Atoi(query.Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	before, _ := strconv.ParseInt(query.Get("before"), 10, 64)
	if before <= 0 {
		before = 1 << 62
	}
	items, err := a.store.nodeJobs(r.Context(), id, name, before, query.Get("after"), limit)
	if err != nil {
		log.Printf("node task history: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "Nie udało się odczytać historii zadań")
		return
	}
	more := len(items) > limit
	if more {
		items = items[:limit]
	}
	a.addPreparedFiles(r.Context(), items)
	_ = json.NewEncoder(w).Encode(struct {
		Available bool           `json:"available"`
		More      bool           `json:"more"`
		Items     []nodeJobEntry `json:"items"`
	}{true, more, items})
}

// nodeJobs reads up to limit+1 rows of both kinds, newest first. Rows sharing
// a time are ordered preparations first, then by id; after ("kind:id") is the
// last row of the previous page, at the time before. Without a node it reads
// every preparation and no streams.
func (s *store) nodeJobs(ctx context.Context, nodeID, nodeName string, before int64, after string, limit int) ([]nodeJobEntry, error) {
	entries := []nodeJobEntry{}
	afterKind, afterID, _ := strings.Cut(after, ":")
	afterPlay, _ := strconv.ParseInt(afterID, 10, 64)
	rows, err := s.db.QueryContext(ctx, `SELECT id, state, COALESCE(finished_at, last_seen), created_at, started_at, finished_at, data
		FROM node_jobs
		WHERE (? = '' OR node_id = ? OR (node_id IS NULL AND ? <> '' AND node_name = ?)) AND COALESCE(finished_at, last_seen) <= ?
			AND (COALESCE(finished_at, last_seen) < ? OR (? = 'preparation' AND id > ?))
		ORDER BY COALESCE(finished_at, last_seen) DESC, id LIMIT ?`, nodeID, nodeID, nodeName, nodeName, before, before, afterKind, afterID, limit+1)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var entry nodeJobEntry
		var created, started, finished sql.NullInt64
		var data string
		if err := rows.Scan(&entry.ID, &entry.State, &entry.At, &created, &started, &finished, &data); err != nil {
			rows.Close()
			return nil, err
		}
		entry.Kind = "preparation"
		entry.CreatedAt, entry.StartedAt, entry.FinishedAt = nullInt(created), nullInt(started), nullInt(finished)
		entry.Job = json.RawMessage(data)
		entries = append(entries, entry)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if nodeName != "" {
		rows, err := s.db.QueryContext(ctx, `SELECT p.id, p.status, COALESCE(p.ended_at, p.updated_at), p.started_at, p.ended_at,
				COALESCE(p.title, ''), COALESCE(p.series_title, ''), p.season_number, p.episode_number, COALESCE(p.episode_title, ''),
				COALESCE(NULLIF(a.display_name, ''), NULLIF(a.username, ''), ''), COALESCE(p.profile_name, ''),
				COALESCE(p.device_name, ''), COALESCE(p.platform, ''),
				COALESCE(p.play_method, ''), COALESCE(p.video_decision, ''), COALESCE(p.audio_decision, ''), COALESCE(p.transcode_reason, ''),
				COALESCE(p.transcode_hw_encode, ''), COALESCE(p.tone_mapping, ''),
				COALESCE(p.source_video_codec, ''), COALESCE(p.source_video_resolution, ''), COALESCE(p.source_video_dynamic_range, ''),
				COALESCE(p.source_audio_codec, ''), p.source_audio_channels, p.source_bitrate_kbps,
				COALESCE(p.stream_video_codec, ''), COALESCE(p.stream_video_resolution, ''), COALESCE(p.stream_audio_codec, ''),
				p.stream_audio_channels, p.stream_bitrate_kbps, COALESCE(p.stream_container, ''), p.played_s
			FROM plays p
			LEFT JOIN accounts a ON a.id = p.account_id
			WHERE p.node = ? AND COALESCE(p.ended_at, p.updated_at) <= ?
				AND (COALESCE(p.ended_at, p.updated_at) < ? OR ? = 'preparation' OR (? = 'stream' AND p.id > ?))
			ORDER BY COALESCE(p.ended_at, p.updated_at) DESC, p.id LIMIT ?`, nodeName, before, before, afterKind, afterKind, afterPlay, limit+1)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var entry nodeJobEntry
			var stream nodeStream
			var id, started int64
			var ended, season, episode, sourceChannels, sourceBitrate, streamChannels, streamBitrate sql.NullInt64
			var played sql.NullFloat64
			if err := rows.Scan(&id, &entry.State, &entry.At, &started, &ended,
				&stream.Title, &stream.Series, &season, &episode, &stream.EpisodeName,
				&stream.User, &stream.Profile, &stream.Device, &stream.Platform,
				&stream.Method, &stream.VideoDecision, &stream.AudioDecision, &stream.Reason,
				&stream.HWEncode, &stream.ToneMapping,
				&stream.SourceVideo, &stream.SourceRes, &stream.SourceRange,
				&stream.SourceAudio, &sourceChannels, &sourceBitrate,
				&stream.StreamVideo, &stream.StreamRes, &stream.StreamAudio,
				&streamChannels, &streamBitrate, &stream.Container, &played); err != nil {
				return nil, err
			}
			entry.Kind = "stream"
			entry.ID = strconv.FormatInt(id, 10)
			entry.StartedAt = &started
			entry.FinishedAt = nullInt(ended)
			stream.Season, stream.Episode = nullInt(season), nullInt(episode)
			stream.SourceChannels, stream.SourceBitrate = nullInt(sourceChannels), nullInt(sourceBitrate)
			stream.StreamChannels, stream.StreamBitrate = nullInt(streamChannels), nullInt(streamBitrate)
			if played.Valid {
				seconds := int64(played.Float64)
				stream.PlayedSeconds = &seconds
			}
			entry.Stream = &stream
			entries = append(entries, entry)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	// Merge both lists by time, newest first; the stable sort keeps tied rows
	// in the order described above.
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].At > entries[j].At })
	if len(entries) > limit+1 {
		entries = entries[:limit+1]
	}
	return entries, nil
}

func nullInt(value sql.NullInt64) *int64 {
	if !value.Valid {
		return nil
	}
	v := value.Int64
	return &v
}
