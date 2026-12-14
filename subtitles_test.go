package main

import (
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
