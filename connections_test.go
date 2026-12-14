package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// Stored connection settings fill in what the container environment leaves
// unset, and the environment always wins.
func TestConnectionSettingsApplyUnderTheEnvironment(t *testing.T) {
	t.Setenv("SILO_URL", "http://from-env:8080")
	t.Setenv("SILO_API_KEY", "")
	t.Setenv("IGNORE_USERS", "")
	s, err := openStore(filepath.Join(t.TempDir(), "siloscope.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	state := captureConnectionState()
	state.store = s
	if err := state.save(context.Background(), map[string]string{"SILO_URL": "http://stored:8080", "SILO_API_KEY": "stored-key", "IGNORE_USERS": "alex"}); err != nil {
		t.Fatal(err)
	}
	state = captureConnectionState()
	if err := state.load(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.siloURL.Host != "from-env:8080" || cfg.apiKey != "stored-key" || !cfg.ignoresUser("Alex") {
		t.Fatalf("got %s, %q, ignored %v", cfg.siloURL, cfg.apiKey, cfg.ignoredUsers)
	}
	view := state.view()
	if !view["SILO_URL"].FromEnv || view["SILO_API_KEY"].Value != "" || !view["SILO_API_KEY"].Set {
		t.Fatalf("view leaks or mislabels values: %+v", view)
	}

	// A secret left out keeps its stored value; an empty string removes it.
	keep, err := state.merge(map[string]*string{"SILO_API_KEY": nil})
	if err != nil || keep["SILO_API_KEY"] != "stored-key" {
		t.Fatalf("secret was not kept: %v, %v", keep, err)
	}
	empty := ""
	cleared, err := state.merge(map[string]*string{"IGNORE_USERS": &empty})
	if err != nil || cleared["IGNORE_USERS"] != "" {
		t.Fatalf("value was not cleared: %v, %v", cleared, err)
	}
	if _, known := cleared["SILO_URL"]; known {
		t.Fatal("a value set by the environment would be stored")
	}
}

// A save is checked with Silo first, so a wrong key never reaches the
// database and Siloscope keeps starting.
func TestConnectionSettingsRefuseAKeySiloRejects(t *testing.T) {
	silo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer silo.Close()
	for _, key := range []string{"SILO_URL", "SILO_API_KEY", "AUTH_MODE"} {
		t.Setenv(key, "")
	}
	state := captureConnectionState()
	bad := map[string]string{"SILO_URL": silo.URL, "SILO_API_KEY": "bad"}
	if err := state.validate(context.Background(), bad); err == nil {
		t.Fatal("accepted a key Silo rejects")
	}
	good := map[string]string{"SILO_URL": silo.URL, "SILO_API_KEY": "good", "AUTH_MODE": "maybe"}
	if err := state.validate(context.Background(), good); err == nil {
		t.Fatal("accepted an unknown sign-in mode")
	}
	good["AUTH_MODE"] = "none"
	if err := state.validate(context.Background(), good); err != nil {
		t.Fatal(err)
	}
	if getenv("SILO_API_KEY") != "" || getenv("SILO_URL") != "" {
		t.Fatal("validation left its values in the environment")
	}
}

func getenv(key string) string { return os.Getenv(key) }
