package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func preparationJSON(id, state string, nodeID int) json.RawMessage {
	job := map[string]any{
		"id": id, "state": state, "format": "transcode", "media_title": "Film " + id,
		"created_at": "2026-12-16T10:00:00Z",
		"requesters": []map[string]any{{"username": "ala", "profile_name": "Ala"}},
	}
	if nodeID > 0 {
		job["worker"] = map[string]any{"kind": "node", "node_id": nodeID, "name": "gpu"}
		job["started_at"] = "2026-12-16T10:01:00Z"
	}
	raw, _ := json.Marshal(job)
	return raw
}

// Jobs that leave Silo's list are kept: a running one as done, a queued one
// as canceled, and a failed one stays failed.
func TestNodeJobsKeepFinishedPreparations(t *testing.T) {
	s, err := openStore(filepath.Join(t.TempDir(), "siloscope.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	ctx := context.Background()
	now := time.Now()

	first := []json.RawMessage{preparationJSON("a", "running", 7), preparationJSON("b", "queued", 0), preparationJSON("c", "failed", 7), preparationJSON("d", "running", 8)}
	if err := s.recordPreparations(ctx, first, true, now); err != nil {
		t.Fatal(err)
	}
	// A truncated list marks nothing finished.
	if err := s.recordPreparations(ctx, nil, false, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := s.recordPreparations(ctx, []json.RawMessage{preparationJSON("d", "running", 8)}, true, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}

	states := map[string]string{}
	rows, err := s.db.Query(`SELECT id, state FROM node_jobs`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, state string
		_ = rows.Scan(&id, &state)
		states[id] = state
	}
	rows.Close()
	want := map[string]string{"a": "done", "b": "canceled", "c": "failed", "d": "running"}
	for id, state := range want {
		if states[id] != state {
			t.Errorf("job %s: state %q, want %q", id, states[id], state)
		}
	}

	// Node 7's history holds its preparations and the streams it served.
	fields := playFields{}
	fields.set("title", "Serial")
	fields.set("status", "stopped")
	fields.set("started_at", now.Add(-time.Hour))
	fields.set("ended_at", now.Add(time.Minute))
	fields.set("node", "gpu")
	fields.set("play_method", "transcode")
	fields.set("stream_video_resolution", "1080p")
	if _, _, err := s.upsertPlay(ctx, "silo", "s1", fields); err != nil {
		t.Fatal(err)
	}
	app := &application{store: s}
	request := httptest.NewRequest(http.MethodGet, "/api/nodes/7/jobs?name=gpu&limit=2", nil)
	request.SetPathValue("id", "7")
	recorder := httptest.NewRecorder()
	app.nodeJobsJSON(recorder, request)
	var response struct {
		More  bool `json:"more"`
		Items []struct {
			Kind  string `json:"kind"`
			ID    string `json:"id"`
			State string `json:"state"`
		} `json:"items"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err, recorder.Body.String())
	}
	if len(response.Items) != 2 || !response.More || response.Items[0].Kind != "stream" || response.Items[1].ID != "a" {
		t.Fatalf("unexpected history: %+v", response)
	}
}

// Jobs that finish in the same poll share a time; paging must not skip any.
func TestNodeJobsPageThroughTies(t *testing.T) {
	s, err := openStore(filepath.Join(t.TempDir(), "siloscope.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	ctx := context.Background()
	now := time.Now()
	var items []json.RawMessage
	for index := range 25 {
		items = append(items, preparationJSON("job"+strconv.Itoa(index), "running", 7))
	}
	if err := s.recordPreparations(ctx, items, true, now); err != nil {
		t.Fatal(err)
	}
	if err := s.recordPreparations(ctx, nil, true, now); err != nil {
		t.Fatal(err)
	}
	for index := range 25 {
		fields := playFields{}
		fields.set("status", "stopped")
		fields.set("started_at", now.Add(-time.Hour))
		fields.set("ended_at", now)
		fields.set("node", "gpu")
		if _, _, err := s.upsertPlay(ctx, "silo", "s"+strconv.Itoa(index), fields); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	before, after := int64(1<<62), ""
	for page := 0; page < 20; page++ {
		entries, err := s.nodeJobs(ctx, "7", "gpu", before, after, 7)
		if err != nil {
			t.Fatal(err)
		}
		more := len(entries) > 7
		if more {
			entries = entries[:7]
		}
		for _, entry := range entries {
			key := entry.Kind + ":" + entry.ID
			if seen[key] {
				t.Fatalf("%s listed twice", key)
			}
			seen[key] = true
			before, after = entry.At, key
		}
		if !more {
			break
		}
	}
	if len(seen) != 50 {
		t.Fatalf("paging reached %d of 50 jobs", len(seen))
	}
}

// Stopping a preparation cancels it in Silo and keeps it as canceled in the
// history, even when a poll read Silo's list just before.
func TestCancelPreparation(t *testing.T) {
	outcome, sent := "applied", ""
	app := fakeRequestsSilo(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || r.URL.Path != preparationsCancelPath {
			return false
		}
		raw, _ := io.ReadAll(r.Body)
		sent = string(raw)
		_, _ = w.Write([]byte(`{"results":[{"id":"a","outcome":"` + outcome + `"}]}`))
		return true
	})
	s, err := openStore(filepath.Join(t.TempDir(), "siloscope.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	app.store = s
	ctx := context.Background()
	running := []json.RawMessage{preparationJSON("a", "running", 7)}
	if err := s.recordPreparations(ctx, running, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	state := func() (value string) {
		_ = s.db.QueryRow(`SELECT state FROM node_jobs WHERE id = 'a'`).Scan(&value)
		return value
	}
	cancel := func(id, origin string) int {
		request := settingsRequest(http.MethodPost, "/api/jobs/preparations/"+id+"/cancel", "", origin)
		request.SetPathValue("id", id)
		recorder := httptest.NewRecorder()
		app.cancelPreparation(recorder, request)
		return recorder.Code
	}

	if code := cancel("a", "http://evil.example"); code != http.StatusForbidden || sent != "" {
		t.Fatalf("cross-site: %d, sent %q", code, sent)
	}
	if code := cancel("a.b", "http://siloscope.local"); code != http.StatusBadRequest || sent != "" {
		t.Fatalf("bad id: %d, sent %q", code, sent)
	}
	for value, want := range map[string]int{"not_found": http.StatusNotFound, "not_applicable": http.StatusBadGateway} {
		outcome = value
		if code := cancel("a", "http://siloscope.local"); code != want || state() != "running" {
			t.Fatalf("%s: %d, state %q", value, code, state())
		}
	}
	outcome = "applied"
	if code := cancel("a", "http://siloscope.local"); code != http.StatusNoContent || sent != `{"ids":["a"]}` || state() != "canceled" {
		t.Fatalf("cancel: %d, sent %q, state %q", code, sent, state())
	}
	for _, items := range [][]json.RawMessage{running, nil} {
		if err := s.recordPreparations(ctx, items, true, time.Now()); err != nil {
			t.Fatal(err)
		}
		if state() != "canceled" {
			t.Fatalf("after a poll: state %q", state())
		}
	}
}
