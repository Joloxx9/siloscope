package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync/atomic"
	"testing"
)

func releasesOf(t *testing.T, app *application, titles string) map[string]titleRelease {
	t.Helper()
	recorder := httptest.NewRecorder()
	app.requestReleasesJSON(recorder, httptest.NewRequest(http.MethodGet, "/api/requests/releases?titles="+titles, nil))
	var result struct {
		Titles map[string]titleRelease `json:"titles"`
	}
	if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &result) != nil {
		t.Fatalf("releases: %d %s", recorder.Code, recorder.Body)
	}
	return result.Titles
}

func TestRequestReleaseDates(t *testing.T) {
	var lookups atomic.Int32
	app := fakeRequestsSilo(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/api/v2/profiles":
			_, _ = w.Write([]byte(`{"items":[{"id":"kid"},{"id":"main","is_primary":true}],"page":{"has_more":false}}`))
		case "/api/v2/requests/detail/series/20":
			if r.Header.Get("X-Profile-Id") != "main" {
				t.Errorf("profile %q", r.Header.Get("X-Profile-Id"))
			}
			// The film's cinema date must never be shown as a streaming date.
			_, _ = w.Write([]byte(`{"release_date":"2020-01-01","seasons":[{"season_number":1,"air_date":"2024-05-06"},{"season_number":2}]}`))
		case "/api/v2/requests/detail/series/21":
			w.WriteHeader(http.StatusConflict)
		default:
			return false
		}
		return true
	})
	radarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lookups.Add(1)
		if r.URL.Path != "/api/v3/movie/lookup/tmdb" || r.Header.Get("X-Api-Key") != "arr" {
			t.Errorf("Radarr got %s", r.URL)
		}
		if r.URL.Query().Get("tmdbId") == "10" {
			_, _ = w.Write([]byte(`{"inCinemas":"2026-11-01T00:00:00Z","digitalRelease":"2027-01-12T00:00:00Z"}`))
			return
		}
		_, _ = w.Write([]byte(`{"inCinemas":"2027-03-01T00:00:00Z"}`))
	}))
	t.Cleanup(radarr.Close)

	if got := releasesOf(t, app, "movie:10")["movie:10"]; got.State != "no_source" {
		t.Fatalf("film without Radarr: %+v", got)
	}
	address, _ := url.Parse(radarr.URL)
	app.arr = newArrService(map[string]arrConfig{"radarr": {URL: address, Key: "arr"}})
	want := map[string]titleRelease{
		"movie:10":  {State: "ok", Date: "2027-01-12"},
		"movie:11":  {State: "ok"},
		"series:20": {State: "ok", Seasons: []seasonRelease{{1, "2024-05-06"}, {2, ""}}},
		"series:21": {State: "failed"},
		"series:22": {State: "ok"},
	}
	for range 2 { // the second round comes from the cache
		if got := releasesOf(t, app, "movie:10,movie:11,series:20,series:21,series:22"); !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v", got)
		}
	}
	if n := lookups.Load(); n != 2 {
		t.Fatalf("%d Radarr lookups", n)
	}
	for _, bad := range []string{"", "movie:0", "movie:1/../x", "album:1"} {
		recorder := httptest.NewRecorder()
		app.requestReleasesJSON(recorder, httptest.NewRequest(http.MethodGet, "/api/requests/releases?titles="+url.QueryEscape(bad), nil))
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("%q: %d", bad, recorder.Code)
		}
	}
}
