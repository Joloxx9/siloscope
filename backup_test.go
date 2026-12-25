package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func backupApp(t *testing.T) (*application, http.Handler, *http.Cookie) {
	t.Helper()
	app := newApplication(config{siloURL: siloAt(t, http.NotFound), apiKey: "key", timeout: time.Second})
	var err error
	if app.store, err = openStore(filepath.Join(t.TempDir(), "siloscope.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.store.close() })
	recorder := httptest.NewRecorder()
	if err := app.auth.start(recorder, httptest.NewRequest(http.MethodPost, "/", nil), "1", "admin"); err != nil {
		t.Fatal(err)
	}
	return app, app.routes(), recorder.Result().Cookies()[0]
}

func backupRequest(handler http.Handler, cookie *http.Cookie, method, path string, body []byte) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, bytes.NewReader(body))
	request.Header.Set("X-Siloscope-Settings", "1")
	if cookie != nil {
		request.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func addPerson(t *testing.T, s *store, name string) {
	t.Helper()
	if _, err := s.db.Exec(`INSERT INTO people (display_name, created_at, updated_at) VALUES (?, 1, 1)`, name); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, s *store, query string, args ...any) (n int) {
	t.Helper()
	if err := s.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestBackupRoundTrip(t *testing.T) {
	app, handler, cookie := backupApp(t)
	addPerson(t, app.store, "before")
	if n := count(t, app.store, `SELECT COUNT(*) FROM auth_sessions`); n != 1 {
		t.Fatalf("%d sessions before the backup", n)
	}
	download := backupRequest(handler, cookie, http.MethodGet, "/api/backup", nil)
	if download.Code != http.StatusOK || !strings.HasPrefix(download.Body.String(), "SQLite format 3") {
		t.Fatalf("download: %d", download.Code)
	}
	copied := download.Body.Bytes()
	addPerson(t, app.store, "after")

	if response := backupRequest(handler, cookie, http.MethodPost, "/api/backup/restore", copied); response.Code != http.StatusAccepted {
		t.Fatalf("restore: %d %s", response.Code, response.Body)
	}
	path := app.store.path
	// The running database is untouched until the restart.
	if n := count(t, app.store, `SELECT COUNT(*) FROM people`); n != 2 {
		t.Fatalf("%d people before the restart", n)
	}
	app.store.close()
	if err := applyPendingRestore(path); err != nil {
		t.Fatal(err)
	}
	restored, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.close()
	if n := count(t, restored, `SELECT COUNT(*) FROM people WHERE display_name = 'before'`); n != 1 || count(t, restored, `SELECT COUNT(*) FROM people`) != 1 {
		t.Fatal("restored database has the wrong people")
	}
	if n := count(t, restored, `SELECT COUNT(*) FROM auth_sessions`); n != 0 {
		t.Fatalf("the backup kept %d sessions", n)
	}
	previous, err := openStore(path + replacedSuffix)
	if err != nil {
		t.Fatal(err)
	}
	defer previous.close()
	if n := count(t, previous, `SELECT COUNT(*) FROM people`); n != 2 {
		t.Fatalf("the replaced database has %d people", n)
	}
	if left, _ := filepath.Glob(path + ".tmp-*"); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestRestoreRejectsBadFiles(t *testing.T) {
	app, handler, cookie := backupApp(t)
	good := backupRequest(handler, cookie, http.MethodGet, "/api/backup", nil).Body.Bytes()
	other := filepath.Join(t.TempDir(), "newer.db")
	if err := os.WriteFile(other, good, 0o600); err != nil {
		t.Fatal(err)
	}
	newer, err := openStore(other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newer.db.Exec(`INSERT INTO schema_migrations VALUES (9999, 1)`); err != nil {
		t.Fatal(err)
	}
	newer.close()
	fromNewer, _ := os.ReadFile(other)
	for name, body := range map[string][]byte{"empty": nil, "text": []byte("not a database"), "truncated": good[:len(good)/2], "newer": fromNewer} {
		if response := backupRequest(handler, cookie, http.MethodPost, "/api/backup/restore", body); response.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, response.Code, response.Body)
		}
	}
	files, _ := filepath.Glob(app.store.path + ".*")
	if len(files) != 0 {
		t.Fatalf("left behind: %v", files)
	}
}

func TestBackupNeedsSignIn(t *testing.T) {
	app, handler, cookie := backupApp(t)
	if code := backupRequest(handler, nil, http.MethodGet, "/api/backup", nil).Code; code != http.StatusUnauthorized {
		t.Fatalf("signed out: %d", code)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/backup", nil)
	request.AddCookie(cookie)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("without the settings header: %d", recorder.Code)
	}
	app.auth.enabled = false
	for method, path := range map[string]string{http.MethodGet: "/api/backup", http.MethodPost: "/api/backup/restore"} {
		if code := backupRequest(handler, nil, method, path, nil).Code; code != http.StatusForbidden {
			t.Fatalf("%s without sign-in enabled: %d", path, code)
		}
	}
}

// A slow upload has to outlast the server's ordinary limits.
func TestRestoreOutlastsServerLimits(t *testing.T) {
	app, handler, cookie := backupApp(t)
	copied := backupRequest(handler, cookie, http.MethodGet, "/api/backup", nil).Body.Bytes()
	reader, writer := io.Pipe()
	go func() {
		_, _ = writer.Write(copied[:len(copied)/2])
		time.Sleep(600 * time.Millisecond)
		_, _ = writer.Write(copied[len(copied)/2:])
		writer.Close()
	}()
	request, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, slowServer(t, app).URL+"/api/backup/restore", reader)
	request.Header.Set("X-Siloscope-Settings", "1")
	request.AddCookie(cookie)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("status %d", response.StatusCode)
	}
}

// An interrupted swap must not lose the database it had already moved aside.
func TestInterruptedRestoreKeepsPreviousDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "siloscope.db")
	for name, content := range map[string]string{path + replacedSuffix: "old", path + "-wal": "old wal", path + restoreSuffix: "new"} {
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := applyPendingRestore(path); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{path: "new", path + replacedSuffix: "old", path + replacedSuffix + "-wal": "old wal"} {
		if got, _ := os.ReadFile(name); string(got) != want {
			t.Errorf("%s: %q", filepath.Base(name), got)
		}
	}
	if _, err := os.Stat(path + "-wal"); err == nil {
		t.Error("the old write-ahead log would be applied to the restored database")
	}
}
