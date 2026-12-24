package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Restarting, shutting down or starting Silo from Settings. With nobody watching the
// action runs after a short grace period. With viewers it waits a minute and
// shows a countdown on every player every 15 seconds (Apple apps show an
// admin message for 10 s, Android TV for 5 s, so notices do not pile up).
// When Silo does not answer nobody can be watching, so the action still runs;
// when only its session list fails, viewers are assumed.
//
// The container is restarted or stopped through the Unraid API: Silo's own
// restart only exits the process and the Unraid template restarts the
// container on failure only, so it would not come back.

const (
	powerIdleDelay    = 5 * time.Second
	powerViewersDelay = 60 * time.Second
)

// Seconds before the action at which players are told; the first is the start.
var powerNotices = []int{60, 45, 30, 15, 5}

type serverPower struct {
	mu       sync.Mutex
	action   string // restart | shutdown | start
	phase    string // countdown | running | done | failed | cancelled
	deadline time.Time
	viewers  int
	notified int
	message  string
	updated  time.Time
	cancel   context.CancelFunc
}

type serverPowerView struct {
	Action      string `json:"action,omitempty"`
	Phase       string `json:"phase,omitempty"`
	SecondsLeft int    `json:"seconds_left,omitempty"`
	Viewers     int    `json:"viewers"`
	Notified    int    `json:"notified"`
	Message     string `json:"message,omitempty"`
	Unraid      bool   `json:"unraid"`
	Container   string `json:"container"`
	// Watching right now, filled when the confirmation asks (?check=1).
	Active []string `json:"active,omitempty"`
	Check  string   `json:"check,omitempty"`
}

func unraidConfigured() bool {
	return strings.TrimSpace(os.Getenv("UNRAID_URL")) != "" && strings.TrimSpace(os.Getenv("UNRAID_API_KEY")) != ""
}

func siloContainerName() string {
	if name := strings.Trim(strings.TrimSpace(os.Getenv("SILO_CONTAINER")), "/"); name != "" {
		return name
	}
	return "Silo"
}

func (a *application) serverPowerView() serverPowerView {
	p := &a.power
	p.mu.Lock()
	defer p.mu.Unlock()
	view := serverPowerView{Unraid: unraidConfigured(), Container: siloContainerName()}
	// A finished action is shown for a while, then forgotten.
	if p.phase == "" || (p.phase != "countdown" && p.phase != "running" && time.Since(p.updated) > 10*time.Minute) {
		return view
	}
	view.Action, view.Phase, view.Viewers, view.Notified, view.Message = p.action, p.phase, p.viewers, p.notified, p.message
	if p.phase == "countdown" {
		left := time.Until(p.deadline)
		view.SecondsLeft = int((left + time.Second - 1) / time.Second)
		if view.SecondsLeft < 0 {
			view.SecondsLeft = 0
		}
	}
	return view
}

func (a *application) serverPowerJSON(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	view := a.serverPowerView()
	if r.URL.Query().Get("check") == "1" {
		sessions, err := a.allLiveSessions(r.Context())
		if err != nil {
			view.Check = "Nie udało się sprawdzić, czy ktoś ogląda"
		}
		for _, session := range sessions {
			view.Active = append(view.Active, session.label())
		}
	}
	_ = json.NewEncoder(w).Encode(view)
}

func (a *application) serverPowerStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if !sameOriginSettingsRequest(r) {
		writeJSONError(w, http.StatusForbidden, "Wymagane żądanie z tej samej strony")
		return
	}
	var input struct {
		Action string `json:"action"`
	}
	if !decodeBroadcastInput(w, r, 1024, &input) || (input.Action != "restart" && input.Action != "shutdown" && input.Action != "start") {
		writeJSONError(w, http.StatusBadRequest, "Nieprawidłowe polecenie")
		return
	}
	if !unraidConfigured() {
		writeJSONError(w, http.StatusBadRequest, "Najpierw ustaw adres i klucz API Unraid w Połączeniach")
		return
	}
	var sessions []liveSession
	viewers := false
	if input.Action != "start" {
		allowSlow(w, 30*time.Second)
		var err error
		sessions, err = a.allLiveSessions(r.Context())
		viewers = len(sessions) > 0
		if err != nil {
			viewers = a.siloAnswers(r.Context())
			log.Printf("server power: list sessions: %v (Silo answers: %t)", err, viewers)
		}
	}
	p := &a.power
	p.mu.Lock()
	if p.phase == "countdown" || p.phase == "running" {
		p.mu.Unlock()
		writeJSONError(w, http.StatusConflict, "Restart albo wyłączenie już trwa")
		return
	}
	delay := powerIdleDelay
	if viewers {
		delay = powerViewersDelay
	}
	phase := "countdown"
	if input.Action == "start" {
		phase, delay = "running", 0
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.action, p.phase, p.deadline, p.viewers, p.notified, p.message, p.updated, p.cancel =
		input.Action, phase, time.Now().Add(delay), len(sessions), 0, "", time.Now(), cancel
	p.mu.Unlock()
	log.Printf("server power: %s in %s (%d viewers)", input.Action, delay, len(sessions))
	if input.Action == "start" {
		cancel()
		go a.performServerPower(input.Action)
	} else {
		go a.runServerPower(ctx, input.Action, viewers)
	}
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(a.serverPowerView())
}

func (a *application) serverPowerCancel(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if !sameOriginSettingsRequest(r) {
		writeJSONError(w, http.StatusForbidden, "Wymagane żądanie z tej samej strony")
		return
	}
	p := &a.power
	p.mu.Lock()
	if p.phase != "countdown" {
		p.mu.Unlock()
		writeJSONError(w, http.StatusConflict, "Nie ma czego anulować")
		return
	}
	p.cancel()
	action, notified := p.action, p.notified
	p.phase, p.message, p.updated = "cancelled", "Anulowano", time.Now()
	p.mu.Unlock()
	log.Printf("server power: %s cancelled", action)
	if notified > 0 {
		go func() {
			ctx, done := context.WithTimeout(context.Background(), 30*time.Second)
			defer done()
			a.notifyViewers(ctx, powerTitle(action), powerVerb(action)+" serwera został anulowany.")
		}()
	}
	_ = json.NewEncoder(w).Encode(a.serverPowerView())
}

func powerTitle(action string) string {
	if action == "shutdown" {
		return "Wyłączenie serwera"
	}
	return "Restart serwera"
}

func powerVerb(action string) string {
	if action == "shutdown" {
		return "Wyłączenie"
	}
	return "Restart"
}

func powerNoticeText(action string, seconds int) string {
	when := fmt.Sprintf("za %d sekund", seconds)
	if seconds >= 60 && seconds%60 == 0 {
		when = "za minutę"
		if seconds > 60 {
			when = fmt.Sprintf("za %d min", seconds/60)
		}
	}
	if action == "shutdown" {
		return "Serwer zostanie wyłączony " + when + "."
	}
	return "Serwer zostanie uruchomiony ponownie " + when + ". Odtwarzanie wróci po chwili."
}

func (a *application) runServerPower(ctx context.Context, action string, viewers bool) {
	p := &a.power
	p.mu.Lock()
	deadline := p.deadline
	p.mu.Unlock()
	if viewers {
		for _, seconds := range powerNotices {
			at := deadline.Add(-time.Duration(seconds) * time.Second)
			if wait := time.Until(at); wait > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
				}
			}
			sent := a.notifyViewers(ctx, powerTitle(action), powerNoticeText(action, seconds))
			p.mu.Lock()
			p.notified += sent
			p.mu.Unlock()
		}
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Until(deadline)):
	}
	p.mu.Lock()
	if p.phase != "countdown" {
		p.mu.Unlock()
		return
	}
	p.phase, p.updated = "running", time.Now()
	p.mu.Unlock()
	a.performServerPower(action)
}

// performServerPower runs the action through Unraid and records the outcome.
func (a *application) performServerPower(action string) {
	p := &a.power
	err := a.unraidContainerAction(action)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.updated = time.Now()
	if err != nil {
		log.Printf("server power: %s failed: %v", action, err)
		p.phase, p.message = "failed", err.Error()
		return
	}
	log.Printf("server power: %s done", action)
	p.phase = "done"
	switch action {
	case "shutdown":
		p.message = "Silo zostało wyłączone. Włączysz je przyciskiem „Uruchom serwer”."
	case "start":
		p.message = "Silo działa."
	default:
		p.message = "Silo uruchomiło się ponownie."
	}
}

// notifyViewers shows a message on every live session and returns how many
// Silo accepted. Players without a control connection just miss it.
func (a *application) notifyViewers(ctx context.Context, title, message string) int {
	sessions, err := a.allLiveSessions(ctx)
	if err != nil {
		log.Printf("server power: list sessions: %v", err)
		return 0
	}
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
	sent := 0
	for _, session := range sessions {
		payload, _ := json.Marshal(map[string]any{
			"command_id": newUUID(),
			"sequence":   a.broadcast.nextSequence(),
			"title":      title,
			"message":    message,
		})
		_, status, err := a.transcoderRequest(request, http.MethodPost, "/api/v2/admin/sessions/"+url.PathEscape(session.SessionID)+"/message", payload)
		if err == nil && (status == http.StatusOK || status == http.StatusAccepted) {
			sent++
		}
	}
	return sent
}

var unraidClient = &http.Client{
	// The Unraid web UI uses a self-signed certificate on the LAN.
	Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, //nolint:gosec
	Timeout:   3 * time.Minute,
}

func unraidGraphQL(ctx context.Context, query string, variables map[string]any, target any) error {
	endpoint := strings.TrimRight(strings.TrimSpace(os.Getenv("UNRAID_URL")), "/")
	if !strings.HasSuffix(endpoint, "/graphql") {
		endpoint += "/graphql"
	}
	body, _ := json.Marshal(map[string]any{"query": query, "variables": variables})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("Nieprawidłowy adres Unraid")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("x-api-key", strings.TrimSpace(os.Getenv("UNRAID_API_KEY")))
	response, err := unraidClient.Do(request)
	if err != nil {
		return fmt.Errorf("Unraid nie odpowiada: %w", err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if response.StatusCode == http.StatusGatewayTimeout {
		return errGatewayTimeout
	}
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return errors.New("Unraid odrzucił klucz API")
	}
	var result struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return fmt.Errorf("Unraid odpowiedział HTTP %d", response.StatusCode)
	}
	if len(result.Errors) > 0 {
		return fmt.Errorf("Unraid: %s", result.Errors[0].Message)
	}
	if target != nil {
		return json.Unmarshal(result.Data, target)
	}
	return nil
}

// Unraid's nginx gives up after about a minute while Docker keeps stopping
// the container (Silo is allowed two minutes to stop).
var errGatewayTimeout = errors.New("gateway timeout")

type unraidContainer struct {
	ID    string   `json:"id"`
	Names []string `json:"names"`
	State string   `json:"state"`
}

func findSiloContainer(ctx context.Context) (unraidContainer, error) {
	var data struct {
		Docker struct {
			Containers []unraidContainer `json:"containers"`
		} `json:"docker"`
	}
	if err := unraidGraphQL(ctx, `{ docker { containers { id names state } } }`, nil, &data); err != nil {
		return unraidContainer{}, err
	}
	want := siloContainerName()
	for _, container := range data.Docker.Containers {
		for _, name := range container.Names {
			if strings.EqualFold(strings.TrimPrefix(name, "/"), want) {
				return container, nil
			}
		}
	}
	return unraidContainer{}, fmt.Errorf("Nie znaleziono kontenera %q w Unraid", want)
}

func (a *application) unraidContainerAction(action string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	container, err := findSiloContainer(ctx)
	if err != nil {
		return err
	}
	operation := map[string]string{"restart": "restart", "shutdown": "stop", "start": "start"}[action]
	// Starting a container that already runs only waits for Silo to answer.
	if action != "start" || container.State != "RUNNING" {
		mutation := `mutation($id: PrefixedID!) { docker { ` + operation + `(id: $id) { state } } }`
		err = unraidGraphQL(ctx, mutation, map[string]any{"id": container.ID}, nil)
		if err != nil && !errors.Is(err, errGatewayTimeout) {
			return err
		}
	}
	// Wait for the container to reach the expected state.
	for {
		current, findErr := findSiloContainer(ctx)
		if findErr == nil && ((action == "shutdown" && current.State != "RUNNING") || (action != "shutdown" && current.State == "RUNNING" && a.siloAnswers(ctx))) {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("Nie udało się potwierdzić, że kontener " + map[string]string{"restart": "wrócił", "start": "działa", "shutdown": "się zatrzymał"}[action])
		case <-time.After(3 * time.Second):
		}
	}
}

func (a *application) siloAnswers(ctx context.Context) bool {
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	_, status, err := a.transcoderRequest(request, http.MethodGet, "/api/v2/admin/server/status", nil)
	return err == nil && status == http.StatusOK
}
