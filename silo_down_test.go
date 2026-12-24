package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// slowServer runs the app behind limits shorter than the upstream's answer.
func slowServer(t *testing.T, app *application) *httptest.Server {
	t.Helper()
	front := httptest.NewUnstartedServer(app.routes())
	front.Config.ReadTimeout, front.Config.WriteTimeout = 300*time.Millisecond, 300*time.Millisecond
	front.Start()
	t.Cleanup(front.Close)
	return front
}

func siloAt(t *testing.T, handler http.HandlerFunc) *url.URL {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	address, _ := url.Parse(server.URL)
	return address
}

func TestEmergencySignInWhileSiloHangs(t *testing.T) {
	silo := siloAt(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	})
	app := newApplication(config{siloURL: silo, apiKey: "key", timeout: time.Second})
	var err error
	if app.store, err = openStore(filepath.Join(t.TempDir(), "siloscope.db")); err != nil {
		t.Fatal(err)
	}
	defer app.store.close()
	verifier, _ := newOfflineVerifier("secret")
	app.auth.rememberOffline(verifier, "1", "admin")
	response, err := http.Post(slowServer(t, app).URL+"/api/auth/login", "application/json", strings.NewReader(`{"username":"admin","password":"secret"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status %d", response.StatusCode)
	}
}

func TestDiagnosticDownloadOutlastsServerLimits(t *testing.T) {
	silo := siloAt(t, func(w http.ResponseWriter, _ *http.Request) {
		for range 10 {
			_, _ = w.Write([]byte(strings.Repeat("x", 1000)))
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
	})
	app := newApplication(config{siloURL: silo, apiKey: "key", timeout: time.Second})
	app.auth.enabled = false
	response, err := http.Get(slowServer(t, app).URL + "/api/diagnostics/abc/download")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || len(body) != 10000 {
		t.Fatalf("got %d bytes, %v", len(body), err)
	}
}

// fakeUnraid answers the two queries server power uses and records mutations.
func fakeUnraid(t *testing.T, state string) chan string {
	operations := make(chan string, 4)
	address := siloAt(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "mutation") {
			for _, name := range []string{"restart(", "start(", "stop("} {
				if strings.Contains(string(body), " "+name) {
					operations <- strings.TrimSuffix(name, "(")
				}
			}
			state = "RUNNING"
			_, _ = io.WriteString(w, `{"data":{}}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":{"docker":{"containers":[{"id":"c","names":["/Silo"],"state":"`+state+`"}]}}}`)
	})
	t.Setenv("UNRAID_URL", address.String())
	t.Setenv("UNRAID_API_KEY", "key")
	t.Setenv("SILO_CONTAINER", "")
	return operations
}

func postPower(t *testing.T, app *application, action string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "http://scope/api/server/power", strings.NewReader(`{"action":"`+action+`"}`))
	request.Header.Set("Origin", "http://scope")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Siloscope-Settings", "1")
	recorder := httptest.NewRecorder()
	app.serverPowerStart(recorder, request)
	return recorder
}

func TestRestartIsAllowedWhileSiloIsDown(t *testing.T) {
	fakeUnraid(t, "RUNNING")
	down, _ := url.Parse("http://127.0.0.1:1")
	app := newApplication(config{siloURL: down, apiKey: "key", timeout: time.Second})
	recorder := postPower(t, app, "restart")
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", recorder.Code, recorder.Body)
	}
	if view := app.serverPowerView(); view.Phase != "countdown" || view.SecondsLeft > 5 {
		t.Fatalf("unexpected state %+v", view)
	}
	app.power.cancel()
}

// A failing session list is not proof that nobody watches.
func TestRestartWarnsWhenOnlyTheSessionListFails(t *testing.T) {
	fakeUnraid(t, "RUNNING")
	silo := siloAt(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/server/status") {
			_, _ = io.WriteString(w, `{}`)
			return
		}
		http.Error(w, "broken", http.StatusInternalServerError)
	})
	app := newApplication(config{siloURL: silo, apiKey: "key", timeout: time.Second})
	if recorder := postPower(t, app, "restart"); recorder.Code != http.StatusAccepted {
		t.Fatalf("status %d", recorder.Code)
	}
	if view := app.serverPowerView(); view.SecondsLeft < 50 {
		t.Fatalf("expected the long countdown, got %+v", view)
	}
	app.power.cancel()
}

func TestStartSilo(t *testing.T) {
	operations := fakeUnraid(t, "EXITED")
	silo := siloAt(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) })
	app := newApplication(config{siloURL: silo, apiKey: "key", timeout: time.Second})
	if recorder := postPower(t, app, "start"); recorder.Code != http.StatusAccepted {
		t.Fatalf("status %d", recorder.Code)
	}
	for range 50 {
		if app.serverPowerView().Phase == "done" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if view := app.serverPowerView(); view.Phase != "done" {
		t.Fatalf("unexpected state %+v", view)
	}
	if operation := <-operations; operation != "start" {
		t.Fatalf("ran %q", operation)
	}
}

// Other settings can be saved while Silo is down, a new Silo address cannot.
func TestSettingsSaveWhileSiloIsDown(t *testing.T) {
	t.Setenv("SILO_URL", "http://127.0.0.1:1")
	t.Setenv("SILO_API_KEY", "key")
	state := &connectionState{}
	values := map[string]string{"SILO_URL": "http://127.0.0.1:1", "SILO_API_KEY": "key", "SMTP_HOST": "mail", "SMTP_FROM": "a@example.com"}
	if err := state.validate(context.Background(), values); err != nil {
		t.Fatal(err)
	}
	values["SILO_URL"] = "http://127.0.0.1:2"
	if state.validate(context.Background(), values) == nil {
		t.Fatal("an unreachable new Silo address was accepted")
	}
}
