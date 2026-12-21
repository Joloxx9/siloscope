package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestDeleteSubtitleSendsTheCurrentRevision(t *testing.T) {
	var deletedWith string
	silo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/admin/subtitles/42":
			w.Header().Set("ETag", `"rev-7"`)
			_, _ = w.Write([]byte(`{"id":"42"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v2/admin/subtitles/42":
			deletedWith = r.Header.Get("If-Match")
			if deletedWith != `"rev-7"` {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer silo.Close()
	endpoint, _ := url.Parse(silo.URL)
	app := newApplication(config{siloURL: endpoint, apiKey: "key", timeout: defaultTimeout})

	send := func(origin string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodDelete, "http://siloscope.local/api/subtitles/42", strings.NewReader("{}"))
		request.SetPathValue("id", "42")
		request.Header.Set("Origin", origin)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Siloscope-Settings", "1")
		recorder := httptest.NewRecorder()
		app.deleteSubtitle(recorder, request)
		return recorder
	}

	if response := send("http://elsewhere.example"); response.Code != http.StatusForbidden || deletedWith != "" {
		t.Fatalf("cross-site delete: status %d, sent %q", response.Code, deletedWith)
	}
	if response := send("http://siloscope.local"); response.Code != http.StatusNoContent || deletedWith != `"rev-7"` {
		t.Fatalf("delete: status %d %s, If-Match %q", response.Code, response.Body, deletedWith)
	}
}

// Silo answers AI job reads from /admin/subtitle-jobs; Siloscope reshapes them
// for the Tasks and Subtitles views.
func TestSubtitleAIReadsTheAdminJobAPI(t *testing.T) {
	silo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v2/admin/subtitle-jobs":
			_, _ = w.Write([]byte(`{"items":[{"id":"14","media_file_id":"17362","title":"Starship","requester":"Kamil","kind":"transcribe_translate","status":"running","language":"pl","progress":0.48,"updated_at":"2026-12-21T19:28:13Z"}],"page":{"has_more":false},"total":1}`))
		case r.URL.Path == "/api/v2/admin/subtitle-jobs/history":
			completed := map[string]string{"day": "0", "week": "1", "month": "3"}[r.URL.Query().Get("period")]
			_, _ = w.Write([]byte(`{"recent":[{"id":"13","media_file_id":"17007","title":"Klątwa Wyspy Dębów","season":14,"episode":6,"requester":"Bogdan","kind":"translate","status":"completed","language":"pl","progress":1,"updated_at":"2026-12-16T16:25:35Z"}],"completed":` + completed + `,"failed":0,"languages":[{"language":"pl","completed":` + completed + `}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer silo.Close()
	endpoint, _ := url.Parse(silo.URL)
	app := newApplication(config{siloURL: endpoint, apiKey: "key", timeout: defaultTimeout})

	recorder := httptest.NewRecorder()
	app.subtitleAIJSON(recorder, httptest.NewRequest(http.MethodGet, "/api/subtitles/ai", nil))
	var overview subtitleAIOverview
	if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &overview) != nil {
		t.Fatalf("overview: %d %s", recorder.Code, recorder.Body)
	}
	if len(overview.Active) != 1 || overview.Active[0].RequestedBy != "Kamil" || overview.Active[0].TargetLanguage != "pl" {
		t.Fatalf("active: %+v", overview.Active)
	}
	if len(overview.Recent) != 1 || *overview.Recent[0].SeasonNumber != 14 || overview.Last7d.Completed != 1 || overview.Last30d.Completed != 3 {
		t.Fatalf("history: %s", recorder.Body)
	}
	if len(overview.Languages) != 1 || overview.Languages[0].Count != 3 {
		t.Fatalf("languages: %+v", overview.Languages)
	}

	recorder = httptest.NewRecorder()
	app.jobsJSON(recorder, httptest.NewRequest(http.MethodGet, "/api/jobs", nil))
	var jobs struct {
		SubtitleAI struct {
			Available bool            `json:"available"`
			Items     []subtitleAIJob `json:"items"`
		} `json:"subtitle_ai"`
	}
	if json.Unmarshal(recorder.Body.Bytes(), &jobs) != nil || !jobs.SubtitleAI.Available || len(jobs.SubtitleAI.Items) != 1 || jobs.SubtitleAI.Items[0].Title != "Starship" {
		t.Fatalf("tasks view: %d %s", recorder.Code, recorder.Body)
	}
}
