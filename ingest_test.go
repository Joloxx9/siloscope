package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// fakeServers stands in for Silo closely enough to drive the ingester
// through its real HTTP and websocket paths.
type fakeServers struct {
	mu           sync.Mutex
	siloSessions []map[string]any
	siloHistory  []map[string]any
	siloSockets  chan *websocket.Conn
}

func newFakeServers(t *testing.T) (*fakeServers, *httptest.Server) {
	fake := &fakeServers{siloSockets: make(chan *websocket.Conn, 4)}
	upgrader := websocket.Upgrader{Subprotocols: []string{"silo.events.v2"}}
	silo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		page := func(items any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "page": map[string]any{"has_more": false}})
		}
		// Like Silo, refuse query parameters an operation does not declare.
		allowed := map[string][]string{
			"/api/v2/admin/users": {"limit", "cursor"}, "/api/v2/admin/playback-history": {"limit", "cursor", "ended_after"},
			"/api/v2/admin/sessions": {"limit", "cursor"}, "/api/v2/admin/catalog/items": {"limit", "cursor", "type"},
			"/api/v2/events/ws": {"channels"}, "/api/v1/images/poster-2.png": {"sig"},
		}
		for key := range r.URL.Query() {
			ok := false
			for _, name := range allowed[r.URL.Path] {
				ok = ok || name == key
			}
			if !ok {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
		}
		switch r.URL.Path {
		case "/api/v2/libraries":
			page([]map[string]any{{"id": "1", "name": "Movies", "type": "movies", "paths": []string{"/Media/Movies"}, "enabled": true}})
		case "/api/v2/admin/catalog/items":
			if r.URL.Query().Get("type") == "movie" {
				page([]map[string]any{{"versions": []map[string]any{{"file_id": "f1", "file_size": 1000, "library_id": "1"}, {"file_id": "f2", "file_size": 500, "library_id": "1"}}}})
			} else {
				page([]map[string]any{})
			}
		case "/api/v2/admin/users":
			page([]map[string]any{{"id": "7", "username": "sam", "email": "sam@example.test"}, {"id": "8", "username": "silo-only"}})
		case "/api/v2/admin/playback-history":
			page(fake.siloHistory)
		case "/api/v2/admin/sessions":
			page(fake.siloSessions)
		case "/api/v1/images/poster-2.png":
			if r.Header.Get("Authorization") != "Bearer admin-key" || r.URL.Query().Get("sig") == "" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 64)...))
		case "/api/v2/events/ws-ticket":
			if r.Header.Get("Authorization") != "Bearer monitor-key" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte(`{"ticket":"t1","protocol":"silo.events.v2"}`))
		case "/api/v2/events/ws":
			if r.URL.Query().Get("channels") != "sessions" || !strings.Contains(r.Header.Get("Sec-WebSocket-Protocol"), "silo.ticket.t1") {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			fake.mu.Unlock()
			connection, err := upgrader.Upgrade(w, r, nil)
			fake.mu.Lock()
			if err == nil {
				_ = connection.WriteJSON(map[string]any{"type": "hello", "available_channels": []string{"sessions"}})
				fake.siloSockets <- connection
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(silo.Close)
	return fake, silo
}

func waitFor(t *testing.T, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestIngesterRecordsPlays(t *testing.T) {
	fake, siloServer := newFakeServers(t)
	fake.siloHistory = []map[string]any{{
		"session_id": "old-1", "user_id": "8", "username": "silo-only", "profile_id": "p1", "profile_name": "Kid",
		"media_item_id": "movie-1", "media_title": "Backfilled", "media_type": "movie",
		"started_at": "2026-01-01T10:00:00Z", "ended_at": "2026-01-01T11:00:00Z", "completed": true,
		"duration_seconds": 3600, "watched_seconds": 3500, "played_seconds": 3400, "paused_seconds": 120,
		"play_method": "direct_play", "video_decision": "direct", "audio_decision": "direct", "client_ip": "192.0.2.4",
	}}

	siloURL, _ := url.Parse(siloServer.URL)
	app := newApplication(config{siloURL: siloURL, apiKey: "admin-key", siloMonitorKey: "monitor-key", timeout: 5 * time.Second})
	s, err := openStore(filepath.Join(t.TempDir(), "siloscope.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	app.store = s
	if app.posters, err = newPosterCache(app, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go newSiloIngester(app, s).run(ctx)

	count := func(query string, args ...any) int {
		var n int
		if err := s.db.QueryRow(query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Silo backfill.
	waitFor(t, "silo backfill", func() bool {
		return count(`SELECT COUNT(*) FROM plays WHERE source='silo' AND origin='silo_history'`) == 1
	})
	var played, paused float64
	var ip string
	if err := s.db.QueryRow(`SELECT played_s, paused_s, ip_address FROM plays WHERE session_key='old-1'`).Scan(&played, &paused, &ip); err != nil || played != 3400 || paused != 120 || ip != "192.0.2.4" {
		t.Fatalf("backfilled silo play = %v %v %q %v", played, paused, ip, err)
	}

	// Silo live: a lifecycle event opens a play, session.stopped finalizes it.
	siloSocket := <-fake.siloSockets
	defer siloSocket.Close()
	row := map[string]any{"session_id": "live-1", "lifecycle_seq": 5, "user_id": "7", "username": "sam", "content_id": "movie-2", "media_title": "Live Film",
		"media_type": "movie", "is_paused": false, "started_at": time.Now().UTC().Format(time.RFC3339), "position_seconds": 10, "file_duration": 7200,
		"play_method": "transcode", "video_decision": "transcode", "audio_decision": "direct", "stream_location": "remote", "client_ip": "198.51.100.2",
		"poster_url": "/api/v1/images/poster-2.png?sig=abc"}
	_ = siloSocket.WriteJSON(map[string]any{"type": "event", "channel": "sessions", "event": "session.started", "data": map[string]any{"session_id": "live-1", "seq": 5, "state": "playing", "session": row}})
	waitFor(t, "silo live play", func() bool {
		return count(`SELECT COUNT(*) FROM plays WHERE session_key='live-1' AND status='active' AND play_method='transcode' AND location='wan'`) == 1
	})
	// Silo's relative, signed poster is cached and served from Siloscope.
	var poster string
	_ = s.db.QueryRow(`SELECT COALESCE(poster_url, '') FROM plays WHERE session_key='live-1'`).Scan(&poster)
	if !strings.HasPrefix(poster, "/api/silo/poster?key=") {
		t.Fatalf("silo poster_url = %q", poster)
	}
	posterResponse := httptest.NewRecorder()
	app.siloPoster(posterResponse, httptest.NewRequest(http.MethodGet, poster, nil))
	if posterResponse.Code != http.StatusOK || posterResponse.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("cached poster = %d %q", posterResponse.Code, posterResponse.Header().Get("Content-Type"))
	}
	fake.mu.Lock()
	fake.siloSessions = []map[string]any{row}
	fake.mu.Unlock()
	sessionsResponse := httptest.NewRecorder()
	app.siloSessionsJSON(sessionsResponse, httptest.NewRequest(http.MethodGet, "/api/sessions", nil))
	if !strings.Contains(sessionsResponse.Body.String(), `"poster_url":"`+strings.ReplaceAll(poster, "&", "\\u0026")) {
		t.Fatalf("playing feed poster not rewritten: %s", sessionsResponse.Body.String())
	}
	fake.mu.Lock()
	fake.siloSessions = nil
	fake.mu.Unlock()

	_ = siloSocket.WriteJSON(map[string]any{"type": "event", "channel": "sessions", "event": "session.stopped", "data": map[string]any{"session_id": "live-1", "seq": 9, "state": "stopped",
		"history": map[string]any{"session_id": "live-1", "lifecycle_seq": 9, "user_id": "7", "username": "sam", "media_item_id": "movie-2", "media_title": "Live Film", "media_type": "movie",
			"started_at": "2026-11-08T10:00:00Z", "ended_at": "2026-11-08T10:30:00Z", "completed": false, "duration_seconds": 7200, "watched_seconds": 1800, "played_seconds": 1750,
			"paused_seconds": 30, "end_reason": "stopped", "play_method": "transcode"}}})
	waitFor(t, "silo stop", func() bool {
		return count(`SELECT COUNT(*) FROM plays WHERE session_key='live-1' AND status='stopped' AND played_s=1750 AND end_reason='stopped'`) == 1
	})
	// A stale event with a lower sequence must not reopen it.
	_ = siloSocket.WriteJSON(map[string]any{"type": "event", "channel": "sessions", "event": "session.paused", "data": map[string]any{"session_id": "live-1", "seq": 6, "state": "paused", "session": row}})
	time.Sleep(200 * time.Millisecond)
	if count(`SELECT COUNT(*) FROM plays WHERE session_key='live-1' AND status='stopped'`) != 1 {
		t.Fatal("stale event reopened a stopped Silo play")
	}

	// Library sizes total the catalog's files per library.
	app.refreshLibraryUsage(context.Background())
	if app.libraryUsage.lastError != "" || len(app.libraryUsage.libraries) != 1 || app.libraryUsage.libraries[0].Bytes != 1500 || app.libraryUsage.libraries[0].Files != 2 {
		t.Fatalf("library usage = %+v, error %q", app.libraryUsage.libraries, app.libraryUsage.lastError)
	}

	// The History API serves all of it, newest first.
	recorder := httptest.NewRecorder()
	app.activityJSON(recorder, httptest.NewRequest(http.MethodGet, "/api/activity", nil))
	var entries []playbackActivity
	if err := json.Unmarshal(recorder.Body.Bytes(), &entries); err != nil || len(entries) != 2 {
		t.Fatalf("activity = %d entries, %v: %s", len(entries), err, recorder.Body.String())
	}
}

func TestResumeGrouping(t *testing.T) {
	s, err := openStore(filepath.Join(t.TempDir(), "siloscope.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	ctx := context.Background()
	account, _ := s.ensureAccount(ctx, accountInfo{Source: "silo", ExternalID: "1"}, time.Time{})
	base := time.Date(2026, 11, 1, 20, 0, 0, 0, time.UTC)
	play := func(key string, start time.Time, startPos, endPos float64, watched bool) int64 {
		fields := playFields{}
		fields.set("status", "stopped")
		fields.set("account_id", account)
		fields.set("item_id", "500")
		fields.set("started_at", start)
		fields.set("ended_at", start.Add(30*time.Minute))
		fields.set("start_position_s", startPos)
		fields.set("end_position_s", endPos)
		fields.set("watched", watched)
		id, _, err := s.upsertPlay(ctx, "silo", key, fields)
		if err != nil {
			t.Fatal(err)
		}
		s.finalizeGroup(ctx, id)
		return id
	}
	first := play("a", base, 0, 1800, false)
	second := play("b", base.Add(2*time.Hour), 1790, 3600, false)
	third := play("c", base.Add(3*time.Hour), 600, 900, false) // jumped back: new group
	group := func(id int64) (g int64) {
		_ = s.db.QueryRow(`SELECT group_id FROM plays WHERE id=?`, id).Scan(&g)
		return
	}
	if group(first) != first || group(second) != first || group(third) != third {
		t.Fatalf("groups = %d %d %d", group(first), group(second), group(third))
	}
}

// A pause long enough for Silo to expire the session splits one viewing into
// attempts; with no stop position, start plus watch time places the stop.
func TestResumeAfterLongPauseJoinsTheSameGroup(t *testing.T) {
	s, err := openStore(filepath.Join(t.TempDir(), "siloscope.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	ctx := context.Background()
	account, _ := s.ensureAccount(ctx, accountInfo{Source: "silo", ExternalID: "1"}, time.Time{})
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	play := func(key string, start time.Time, startPos, played float64) int64 {
		fields := playFields{}
		fields.set("status", "stopped")
		fields.set("account_id", account)
		fields.set("item_id", "e4311")
		fields.set("started_at", start)
		fields.set("ended_at", start.Add(40*time.Minute))
		fields.set("start_position_s", startPos)
		fields.set("played_s", played)
		id, _, err := s.upsertPlay(ctx, "silo", key, fields)
		if err != nil {
			t.Fatal(err)
		}
		s.finalizeGroup(ctx, id)
		return id
	}
	first := play("a", base, 0, 665)
	second := play("b", base.Add(54*time.Minute), 805, 296) // a seek of 140 s
	third := play("c", base.Add(30*time.Hour), 1101, 650)   // carried on the next day
	fresh := play("d", base.Add(31*time.Hour), 0, 600)      // started again from the top
	group := func(id int64) (g int64) {
		_ = s.db.QueryRow(`SELECT group_id FROM plays WHERE id=?`, id).Scan(&g)
		return
	}
	if group(second) != first || group(third) != first || group(fresh) != fresh {
		t.Fatalf("groups = %d %d %d %d", group(first), group(second), group(third), group(fresh))
	}
}

func TestPersonNamesFollowAccountsUntilRenamed(t *testing.T) {
	s, err := openStore(filepath.Join(t.TempDir(), "siloscope.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	ctx := context.Background()
	name := func(id int64) (value string) {
		_ = s.db.QueryRow(`SELECT p.display_name FROM accounts a JOIN people p ON p.id = a.person_id WHERE a.id = ?`, id).Scan(&value)
		return
	}
	// History import knows only the number; a later account sync supplies the name.
	id, _ := s.ensureAccount(ctx, accountInfo{Source: "silo", ExternalID: "429535384"}, time.Time{})
	if got := name(id); got != "Silo user 429535384" {
		t.Fatalf("placeholder name = %q", got)
	}
	_, _ = s.ensureAccount(ctx, accountInfo{Source: "silo", ExternalID: "429535384", DisplayName: "Jo"}, time.Time{})
	_ = s.autoLink(ctx)
	if got := name(id); got != "Jo" {
		t.Fatalf("name after sync = %q, want Jo", got)
	}
	// A manual rename sticks.
	var personID int64
	_ = s.db.QueryRow(`SELECT person_id FROM accounts WHERE id = ?`, id).Scan(&personID)
	_, _ = s.db.Exec(`UPDATE people SET display_name = 'Joanna', name_manual = 1 WHERE id = ?`, personID)
	_, _ = s.ensureAccount(ctx, accountInfo{Source: "silo", ExternalID: "429535384", DisplayName: "Jo B"}, time.Time{})
	_ = s.autoLink(ctx)
	if got := name(id); got != "Joanna" {
		t.Fatalf("manual name = %q, want Joanna", got)
	}
}
