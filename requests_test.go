package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func fakeRequestsSilo(t *testing.T, handle func(w http.ResponseWriter, r *http.Request) bool) *application {
	t.Helper()
	silo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/api/v2/admin/users" {
			_, _ = w.Write([]byte(`{"items":[{"id":"7","username":"Kamil","enabled":true}],"page":{"has_more":false}}`))
			return
		}
		if !handle(w, r) {
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(silo.Close)
	endpoint, _ := url.Parse(silo.URL)
	return newApplication(config{siloURL: endpoint, apiKey: "key", timeout: defaultTimeout})
}

func settingsRequest(method, target, body string, origin string) *http.Request {
	request := httptest.NewRequest(method, "http://siloscope.local"+target, strings.NewReader(body))
	request.Header.Set("Origin", origin)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Siloscope-Settings", "1")
	return request
}

// The list passes only known filters, names each requester and points
// posters at Siloscope, which holds the key Silo wants for them.
func TestRequestsListAddsNamesAndLocalPosters(t *testing.T) {
	var query url.Values
	app := fakeRequestsSilo(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/api/v2/admin/requests" {
			return false
		}
		query = r.URL.Query()
		_, _ = w.Write([]byte(`{"items":[{"id":"55","title":"Heat","media_type":"movie","status":"pending","outcome":"active","requested_by_user_id":"7","poster_url":"/api/v2/admin/requests/55/poster"}],"page":{"has_more":false}}`))
		return true
	})
	recorder := httptest.NewRecorder()
	app.requestsJSON(recorder, httptest.NewRequest(http.MethodGet, "/api/requests?view=needs_approval&q=heat", nil))
	var page struct {
		Items []map[string]any `json:"items"`
	}
	if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &page) != nil || len(page.Items) != 1 {
		t.Fatalf("list: %d %s", recorder.Code, recorder.Body)
	}
	if query.Get("view") != "needs_approval" || query.Get("q") != "heat" || query.Get("limit") != "50" {
		t.Fatalf("query sent to Silo: %v", query)
	}
	if page.Items[0]["requested_by_username"] != "Kamil" || page.Items[0]["poster_url"] != "/api/requests/55/poster" {
		t.Fatalf("item: %v", page.Items[0])
	}

	recorder = httptest.NewRecorder()
	app.requestsJSON(recorder, httptest.NewRequest(http.MethodGet, "/api/requests?view=everything", nil))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("unknown view: %d", recorder.Code)
	}
}

// Actions need a same-site request and carry the reason to Silo.
func TestRequestActionSendsTheReason(t *testing.T) {
	var path, body string
	app := fakeRequestsSilo(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/api/v2/admin/requests/") {
			return false
		}
		raw, _ := io.ReadAll(r.Body)
		path, body = r.URL.Path, string(raw)
		_, _ = w.Write([]byte(`{"id":"55","status":"pending","outcome":"declined"}`))
		return true
	})
	send := func(origin, action string) *httptest.ResponseRecorder {
		request := settingsRequest(http.MethodPost, "/api/requests/55/"+action, `{"reason":"Już jest w bibliotece"}`, origin)
		request.SetPathValue("id", "55")
		request.SetPathValue("action", action)
		recorder := httptest.NewRecorder()
		app.requestAction(recorder, request)
		return recorder
	}
	if response := send("http://elsewhere.example", "decline"); response.Code != http.StatusForbidden || path != "" {
		t.Fatalf("cross-site: %d, Silo saw %q", response.Code, path)
	}
	if response := send("http://siloscope.local", "delete"); response.Code != http.StatusBadRequest || path != "" {
		t.Fatalf("unknown action: %d, Silo saw %q", response.Code, path)
	}
	if response := send("http://siloscope.local", "decline"); response.Code != http.StatusOK {
		t.Fatalf("decline: %d %s", response.Code, response.Body)
	}
	if path != "/api/v2/admin/requests/55/decline" || !strings.Contains(body, "Już jest w bibliotece") {
		t.Fatalf("Silo saw %s %s", path, body)
	}
}

// Settings saves send back the ETag they read, and a stale one is reported.
func TestRequestSettingsUseTheETag(t *testing.T) {
	app := fakeRequestsSilo(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/api/v2/admin/request-settings" {
			return false
		}
		if r.Method == http.MethodPut && r.Header.Get("If-Match") != `"v1"` {
			w.WriteHeader(http.StatusPreconditionFailed)
			return true
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte(`{"requests_enabled":true,"global_max_requests":5,"global_window_days":7,"global_auto_approval_enabled":false,"force_dual_quality":false}`))
		return true
	})
	recorder := httptest.NewRecorder()
	app.requestSettingsJSON(recorder, httptest.NewRequest(http.MethodGet, "/api/requests/settings", nil))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"etag":"\"v1\""`) {
		t.Fatalf("read: %d %s", recorder.Code, recorder.Body)
	}
	value := `{"requests_enabled":true,"global_max_requests":9,"global_window_days":7,"global_auto_approval_enabled":false,"force_dual_quality":false}`
	for etag, want := range map[string]int{`"v1"`: http.StatusOK, `"v0"`: http.StatusPreconditionFailed} {
		body, _ := json.Marshal(map[string]any{"etag": etag, "value": json.RawMessage(value)})
		recorder = httptest.NewRecorder()
		app.requestSettingsJSON(recorder, settingsRequest(http.MethodPut, "/api/requests/settings", string(body), "http://siloscope.local"))
		if recorder.Code != want {
			t.Fatalf("save with %s: %d %s", etag, recorder.Code, recorder.Body)
		}
	}
}
