package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// Sittings of one title add up to one viewing, which counts as a full one once
// they reach 80% of the runtime.
func TestSittingsAddUpToOneViewing(t *testing.T) {
	s, err := openStore(filepath.Join(t.TempDir(), "siloscope.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	app := &application{store: s}
	ctx := context.Background()
	account, _ := s.ensureAccount(ctx, accountInfo{Source: "silo", ExternalID: "1", DisplayName: "Sam"}, time.Time{})
	clock := time.Now().Add(-6 * 24 * time.Hour)
	const runtime = 6000.0
	sit := func(key, item, profile string, startPercent, percent float64, watched bool) {
		t.Helper()
		played := runtime * percent / 100
		clock = clock.Add(3 * time.Hour)
		fields := playFields{}
		fields.set("status", "stopped")
		fields.set("account_id", account)
		fields.set("profile_id", profile)
		fields.set("media_type", "movie")
		fields.set("item_id", item)
		fields.set("title", item)
		fields.set("started_at", clock)
		fields.set("ended_at", clock.Add(time.Duration(played)*time.Second))
		fields.set("start_position_s", runtime*startPercent/100)
		fields.set("played_s", played)
		fields.set("media_duration_s", runtime)
		fields.set("watched", watched)
		if _, _, err := s.upsertPlay(ctx, "silo", key, fields); err != nil {
			t.Fatal(err)
		}
	}
	type row struct {
		Title    string  `json:"title"`
		Percent  float64 `json:"percent_complete"`
		Watched  bool    `json:"watched"`
		Sittings int     `json:"sittings"`
		Duration int     `json:"duration_seconds"`
	}
	check := func(step string, plays int, history ...row) {
		t.Helper()
		payload, err := app.buildStats(httptest.NewRequest("GET", "/api/stats?range=30d", nil), 0)
		if err != nil {
			t.Fatal(err)
		}
		if payload.Totals.Viewings != plays {
			t.Errorf("%s: %d full viewings, want %d", step, payload.Totals.Viewings, plays)
		}
		recorder := httptest.NewRecorder()
		app.activityJSON(recorder, httptest.NewRequest("GET", "/api/activity", nil))
		var rows []row
		if err := json.Unmarshal(recorder.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		if len(rows) != len(history) {
			t.Fatalf("%s: history %+v, want %+v", step, rows, history)
		}
		for i := range rows {
			rows[i].Percent = float64(int(rows[i].Percent + 0.5))
			if rows[i] != history[i] {
				t.Errorf("%s: history %+v, want %+v", step, rows[i], history[i])
			}
		}
	}

	for i := range 10 {
		sit("a"+string(rune('0'+i)), "Film", "p1", float64(i*6), 6, false)
	}
	check("ten sittings of 6%", 0, row{"Film", 60, false, 10, 3600})
	sit("b", "Film", "p1", 60, 22, false)
	check("82%", 1, row{"Film", 82, true, 11, 4920})
	sit("c", "Film", "p1", 82, 18, true)
	recorder := httptest.NewRecorder()
	app.titleStatsJSON(recorder, httptest.NewRequest("GET", "/api/stats/title?key=movie:film&range=30d", nil))
	var title titleStats
	if err := json.Unmarshal(recorder.Body.Bytes(), &title); err != nil {
		t.Fatal(err)
	}
	if title.Totals.Plays != 12 || title.Totals.Viewings != 1 || title.Viewers[0].Plays != 12 || title.Viewers[0].Viewings != 1 {
		t.Errorf("title totals %+v, viewers %+v, want 12 plays and 1 full viewing", title.Totals, title.Viewers)
	}
	// The title lists every play, with how far the viewing had got by then.
	if len(title.Recent) != 12 || !title.Recent[0].Watched || title.Recent[2].Watched || int(*title.Recent[2].Percent+0.5) != 60 {
		t.Errorf("title plays %+v", title.Recent)
	}
	check("the credits", 1, row{"Film", 100, true, 12, 6000})
	sit("d", "Film", "p1", 0, 10, false)
	check("started again", 1, row{"Film", 10, false, 1, 600}, row{"Film", 100, true, 12, 6000})
	sit("e", "Film", "p1", 10, 80, true)
	check("a rewatch", 2, row{"Film", 90, true, 2, 5400}, row{"Film", 100, true, 12, 6000})
	sit("f", "Skipped", "p1", 90, 5, true) // Silo completes it by position
	check("skipped to the end", 2, row{"Skipped", 5, false, 1, 300}, row{"Film", 90, true, 2, 5400}, row{"Film", 100, true, 12, 6000})
	sit("g", "Skipped", "p2", 0, 78, false) // another profile is another viewer
	check("another profile", 2, row{"Skipped", 78, false, 1, 4680}, row{"Skipped", 5, false, 1, 300}, row{"Film", 90, true, 2, 5400}, row{"Film", 100, true, 12, 6000})

	// The first viewing reached 80% earlier; a range starting at its credits must not count it again.
	r := statsRange{from: clock.Add(-13 * time.Hour), to: time.Now(), location: time.UTC, bucket: "day"}
	plays, err := app.loadStatsPlays(httptest.NewRequest("GET", "/api/stats", nil), r, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	counted := 0
	for _, play := range plays {
		if play.counts {
			counted++
		}
	}
	if counted != 1 { // only the rewatch
		t.Errorf("late range counts %d plays, want 1", counted)
	}
}
