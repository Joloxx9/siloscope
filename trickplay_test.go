package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestTrickplayScanRemembersHealthyItems(t *testing.T) {
	var mu sync.Mutex
	asked := map[string]int{}
	state := map[string]string{"1": "ready", "2": "unusable", "3": "ready", "4": "ready"}
	size, orphans, requeued := 10, 1, 1
	app := fakeRequestsSilo(t, func(w http.ResponseWriter, r *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		file := func(id string) string {
			failures := 0
			if state[id] == "unusable" {
				failures = 3
			}
			return fmt.Sprintf(`{"file_id":"%s","state":"%s","failures":%d}`, id, state[id], failures)
		}
		switch path := r.URL.Path; {
		case path == trickplayLibrariesPath:
			unusable := orphans
			for _, value := range state {
				if value == "unusable" {
					unusable++
				}
			}
			_, _ = fmt.Fprintf(w, `{"items":[{"library_id":"1","name":"Filmy","unusable":%d}]}`, unusable)
		case path == catalogItemsPath && r.URL.Query().Get("cursor") == "":
			_, _ = fmt.Fprintf(w, `{"items":[{"content_id":"a","type":"movie","title":"A","versions":[{"file_id":"1","file_size":%d}]},
				{"content_id":"e1","type":"episode","series_id":"s","series_title":"S","season_number":1,"episode_number":1,"versions":[{"file_id":"2","file_path":"/tv/s1.mkv"}]}],
				"page":{"has_more":true,"next_cursor":"next"}}`, size)
		case path == catalogItemsPath:
			_, _ = w.Write([]byte(`{"items":[{"content_id":"e2","type":"episode","series_id":"s","series_title":"S","season_number":1,"episode_number":2,"versions":[{"file_id":"3"}]},
				{"content_id":"m","type":"movie","title":"M","versions":[{"file_id":"4"}]},{"content_id":"s","type":"series","title":"S","versions":[]}],"page":{"has_more":false}}`))
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusAccepted)
			_, _ = fmt.Fprintf(w, `{"requeued":%d}`, requeued)
		case strings.HasSuffix(path, "/trickplay"):
			id := strings.Split(path, "/")[5]
			asked[id]++
			files := map[string]string{"a": file("1"), "s": file("2") + "," + file("3"), "m": file("4")}[id]
			_, _ = fmt.Fprintf(w, `{"files":[%s]}`, files)
		default:
			return false
		}
		return true
	})
	var err error
	if app.store, err = openStore(filepath.Join(t.TempDir(), "siloscope.db")); err != nil {
		t.Fatal(err)
	}
	defer app.store.close()
	scan := func(step, wantAsked, wantFailing string) {
		t.Helper()
		clear(asked)
		if !app.trickplay.begin() {
			t.Fatal("a scan is already running")
		}
		app.runTrickplayScan(context.Background())
		result := app.trickplay.snapshot()
		var failing []string
		for _, item := range result.Items {
			for _, file := range item.Files {
				failing = append(failing, file.ItemID)
			}
		}
		if got := fmt.Sprint(asked); got != wantAsked || strings.Join(failing, ",") != wantFailing || result.Error != "" || result.Running || result.Checked != result.Total {
			t.Fatalf("%s: asked %s, failing %v, %+v", step, got, failing, result)
		}
	}

	if !app.trickplayScanDue(context.Background()) {
		t.Fatal("the first scan is not due")
	}
	scan("first", "map[a:1 m:1 s:1]", "e1")
	if app.trickplayScanDue(context.Background()) {
		t.Fatal("a scan is due although nothing changed")
	}

	// The memo survives a restart, results included.
	app.trickplay = &trickplayScanner{}
	app.loadTrickplayMemo()
	if items := app.trickplay.snapshot().Items; len(items) != 1 || items[0].Files[0].Path != "/tv/s1.mkv" {
		t.Fatalf("restored %+v", items)
	}
	scan("only the failing series", "map[s:1]", "e1")
	size = 11
	scan("a replaced file", "map[a:1 s:1]", "e1")
	// A file that was fine fails: Silo's count rises, so everything is asked.
	state["4"] = "unusable"
	if !app.trickplayScanDue(context.Background()) {
		t.Fatal("a new failure does not make a scan due")
	}
	scan("a new failure", "map[a:1 m:1 s:1]", "m,e1")
	// One more leftover of a deleted file costs one full scan, not one each time.
	orphans = 2
	scan("a new leftover", "map[a:1 m:1 s:1]", "m,e1")
	scan("after the leftover", "map[m:1 s:1]", "m,e1")

	regenerate := func() (int, int) {
		request := settingsRequest(http.MethodPost, "/api/trickplay/items/e1/regenerate", `{}`, "http://siloscope.local")
		request.SetPathValue("id", "e1")
		recorder := httptest.NewRecorder()
		app.regenerateTrickplay(recorder, request)
		return recorder.Code, len(app.trickplay.snapshot().Items)
	}
	requeued = 0
	if code, left := regenerate(); code != http.StatusConflict || left != 2 {
		t.Fatalf("refused file: %d, %d left", code, left)
	}
	requeued = 1
	if code, left := regenerate(); code != http.StatusAccepted || left != 1 {
		t.Fatalf("queued file: %d, %d left", code, left)
	}
	if !app.trickplayScanDue(context.Background()) {
		t.Fatal("a retry is not followed up")
	}
}
