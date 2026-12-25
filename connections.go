package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Siloscope's connections (Silo, sign-in, email, push, InfiniDysk, Sonarr,
// Radarr) can be set in the app instead of the container environment.
// They are stored in the settings table as "env.<NAME>" and applied to this
// process's environment at startup, so every integration keeps reading its
// usual variable. A variable set in the container environment wins and is
// shown read-only. Saving restarts Siloscope in place so every integration
// starts again with the new values.

const connectionSettingPrefix = "env."

type connectionField struct {
	Key         string   `json:"key"`
	Group       string   `json:"group"`
	Label       string   `json:"label"`
	Kind        string   `json:"kind"` // text, url, secret, number, bool, select
	Options     []string `json:"options,omitempty"`
	Labels      []string `json:"labels,omitempty"` // shown for Options, same order
	Placeholder string   `json:"placeholder,omitempty"`
	Help        string   `json:"help,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Setup       bool     `json:"setup,omitempty"` // asked for on first start
}

var connectionFields = []connectionField{
	{Key: "SILO_URL", Group: "Silo", Label: "Adres Silo", Kind: "url", Placeholder: "http://silo:8080", Help: "Osiągalny z kontenera Siloscope, bez /api/v2.", Required: true, Setup: true},
	{Key: "SILO_API_KEY", Group: "Silo", Label: "Klucz API administratora", Kind: "secret", Help: "Klucz bez ograniczeń zakresu, należący do aktywnego administratora Silo.", Required: true, Setup: true},
	{Key: "SILO_MONITOR_API_KEY", Group: "Silo", Label: "Klucz API monitorowania", Kind: "secret", Help: "Opcjonalny klucz tylko z admin:monitor:read. Historia jest wtedy zapisywana z wydarzeń na żywo zamiast odpytywania.", Setup: true},
	{Key: "IGNORE_USERS", Group: "Silo", Label: "Ignorowani użytkownicy", Kind: "text", Placeholder: "alex, bob", Help: "Oddzieleni przecinkami. Ich odtwarzanie jest pomijane w Odtwarzaniu, historii i statystykach."},
	{Key: "AUTH_MODE", Group: "Logowanie", Label: "Logowanie", Kind: "select", Options: []string{"silo", "none"}, Help: "silo: logowanie kontem administratora Silo. none: tylko za proxy, które samo uwierzytelnia.", Setup: true},
	{Key: "TRUSTED_PROXIES", Group: "Logowanie", Label: "Zaufane proxy", Kind: "text", Placeholder: "127.0.0.0/8,::1/128", Help: "Adresy, którym wierzy się w nagłówkach X-Forwarded-For i X-Forwarded-Host."},
	{Key: "EMAIL_SOURCE", Group: "E-mail", Label: "Dane wysyłki", Kind: "select", Options: []string{"silo", "manual"}, Labels: []string{"Z serwera Silo", "Wpisane ręcznie"}, Help: "Z serwera Silo: Siloscope pobiera ustawienia SMTP Silo (z hasłem) i trzyma ich kopię, więc wyśle e-mail także wtedy, gdy Silo nie działa. Pola poniżej są wtedy pomijane."},
	{Key: "SMTP_HOST", Group: "E-mail", Label: "Serwer SMTP", Kind: "text", Placeholder: "smtp.example.com"},
	{Key: "SMTP_PORT", Group: "E-mail", Label: "Port SMTP", Kind: "number", Placeholder: "587", Help: "587 używa STARTTLS, 465 używa TLS."},
	{Key: "SMTP_USERNAME", Group: "E-mail", Label: "Użytkownik SMTP", Kind: "text"},
	{Key: "SMTP_PASSWORD", Group: "E-mail", Label: "Hasło SMTP", Kind: "secret"},
	{Key: "SMTP_FROM", Group: "E-mail", Label: "Nadawca", Kind: "text", Placeholder: "Silo <silo@example.com>"},
	{Key: "PUSH_CONTACT", Group: "Powiadomienia push", Label: "Kontakt nadawcy", Kind: "text", Placeholder: "mailto:you@example.com", Help: "Adres mailto: albo URL HTTPS, pod którym usługi push mogą się z tobą skontaktować. Push wymaga HTTPS."},
	{Key: "IFD_URL", Group: "InfiniDysk", Label: "Adres InfiniDysk", Kind: "url", Placeholder: "http://infinidysk:3000", Help: "Tylko InfiniDysk 2.x."},
	{Key: "IFD_API_KEY", Group: "InfiniDysk", Label: "Klucz API administratora", Kind: "secret"},
	{Key: "LIBRARY_ENABLED", Group: "Biblioteka", Label: "Pokaż Bibliotekę", Kind: "bool", Help: "Wyszukiwanie i podmiana plików przez Sonarr i Radarr."},
	{Key: "SONARR_URL", Group: "Biblioteka", Label: "Adres Sonarr", Kind: "url", Placeholder: "http://sonarr:8989"},
	{Key: "SONARR_API_KEY", Group: "Biblioteka", Label: "Klucz API Sonarr", Kind: "secret"},
	{Key: "RADARR_URL", Group: "Biblioteka", Label: "Adres Radarr", Kind: "url", Placeholder: "http://radarr:7878", Help: "Podaje też Prośbom daty premier filmów na streamingu, nawet gdy Biblioteka jest ukryta."},
	{Key: "RADARR_API_KEY", Group: "Biblioteka", Label: "Klucz API Radarr", Kind: "secret"},
	{Key: "ARR_REPLACEMENTS_ENABLED", Group: "Biblioteka", Label: "Zezwól na podmianę plików", Kind: "bool", Help: "Pozwala Bibliotece usunąć plik i wyszukać zamiennik."},
	{Key: "UNRAID_URL", Group: "Unraid", Label: "Adres Unraid", Kind: "url", Placeholder: "https://192.168.1.10", Help: "Do restartu i wyłączania Silo z Ustawień. Certyfikat samopodpisany jest akceptowany."},
	{Key: "UNRAID_API_KEY", Group: "Unraid", Label: "Klucz API Unraid", Kind: "secret", Help: "Klucz z Settings → Management Access → API Keys, z prawem do zarządzania kontenerami Docker."},
	{Key: "SILO_CONTAINER", Group: "Unraid", Label: "Kontener Silo", Kind: "text", Placeholder: "Silo", Help: "Nazwa kontenera Silo w Unraid."},
	{Key: "METRICS_RETENTION_DAYS", Group: "Historia", Label: "Historia zasobów (dni)", Kind: "number", Placeholder: "90", Help: "Jak długo trzymać godzinową historię CPU, pamięci, sieci i węzłów (od 7 do 3650)."},
}

func findConnectionField(key string) (connectionField, bool) {
	for _, field := range connectionFields {
		if field.Key == key {
			return field, true
		}
	}
	return connectionField{}, false
}

// connectionState is captured before stored values are applied, so the
// container's own environment can be told apart from Siloscope's settings.
type connectionState struct {
	mu          sync.Mutex
	store       *store
	environment []string        // the container's environment, for restarting
	fromEnv     map[string]bool // keys the container environment sets
	stored      map[string]string
}

func captureConnectionState() *connectionState {
	state := &connectionState{environment: os.Environ(), fromEnv: map[string]bool{}, stored: map[string]string{}}
	for _, field := range connectionFields {
		if strings.TrimSpace(os.Getenv(field.Key)) != "" {
			state.fromEnv[field.Key] = true
		}
	}
	return state
}

// load reads stored values and applies those the environment does not set.
func (state *connectionState) load(ctx context.Context, s *store) error {
	state.store = s
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings WHERE key LIKE ?`, connectionSettingPrefix+"%")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return err
		}
		name := strings.TrimPrefix(key, connectionSettingPrefix)
		if _, known := findConnectionField(name); known {
			state.stored[name] = value
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for name, value := range state.stored {
		if !state.fromEnv[name] {
			os.Setenv(name, value)
		}
	}
	return nil
}

type connectionValue struct {
	Value   string `json:"value,omitempty"`
	Set     bool   `json:"set"`
	FromEnv bool   `json:"from_env,omitempty"`
}

// view lists each field's current value. Secrets only say whether one is set.
func (state *connectionState) view() map[string]connectionValue {
	values := make(map[string]connectionValue, len(connectionFields))
	for _, field := range connectionFields {
		current := strings.TrimSpace(os.Getenv(field.Key))
		value := connectionValue{Set: current != "", FromEnv: state.fromEnv[field.Key]}
		if field.Kind != "secret" {
			value.Value = current
		}
		values[field.Key] = value
	}
	return values
}

// merge builds the full set of values a save would apply: submitted values
// replace stored ones; a secret left out (null) keeps its stored value.
func (state *connectionState) merge(submitted map[string]*string) (map[string]string, error) {
	next := make(map[string]string, len(connectionFields))
	for _, field := range connectionFields {
		if state.fromEnv[field.Key] {
			continue
		}
		next[field.Key] = state.stored[field.Key]
	}
	for key, value := range submitted {
		field, known := findConnectionField(key)
		if !known {
			return nil, fmt.Errorf("unknown setting %s", key)
		}
		if state.fromEnv[key] || value == nil {
			continue
		}
		trimmed := strings.TrimSpace(*value)
		if len(trimmed) > 4096 || strings.ContainsAny(trimmed, "\x00\r\n") {
			return nil, fmt.Errorf("%s is not a valid value", field.Label)
		}
		if field.Kind == "bool" && trimmed != "" && trimmed != "true" && trimmed != "false" {
			return nil, fmt.Errorf("%s must be on or off", field.Label)
		}
		next[key] = trimmed
	}
	return next, nil
}

// validate checks values the way startup will, so a save can never leave
// Siloscope unable to start. It also asks Silo to accept the API key. While
// Silo is down, settings can still be saved as long as Silo's own address and
// key stay the same.
func (state *connectionState) validate(ctx context.Context, values map[string]string) error {
	state.mu.Lock()
	defer state.mu.Unlock()
	previous := map[string]string{}
	for key, value := range values {
		previous[key] = os.Getenv(key)
		if value == "" {
			os.Unsetenv(key)
		} else {
			os.Setenv(key, value)
		}
	}
	defer func() {
		for key, value := range previous {
			if value == "" {
				os.Unsetenv(key)
			} else {
				os.Setenv(key, value)
			}
		}
	}()
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if _, err := mailerFromEnvironment(); err != nil {
		return err
	}
	if _, err := newMetricRecorder(nil); err != nil {
		return err
	}
	if mode := strings.ToLower(strings.TrimSpace(os.Getenv("AUTH_MODE"))); mode != "" && mode != "silo" && mode != "none" {
		return errors.New("Sign-in must be silo or none")
	}
	if source := strings.ToLower(strings.TrimSpace(os.Getenv("EMAIL_SOURCE"))); source != "" && source != "silo" && source != "manual" {
		return errors.New("Email source must be silo or manual")
	}
	if trusted := strings.TrimSpace(os.Getenv("TRUSTED_PROXIES")); trusted != "" {
		if _, err := parsePrefixes(trusted); err != nil {
			return fmt.Errorf("Trusted proxies: %w", err)
		}
	}
	if contact := strings.TrimSpace(os.Getenv("PUSH_CONTACT")); contact != "" {
		if err := validatePushContact(contact); err != nil {
			return err
		}
	}
	if enabled := strings.TrimSpace(os.Getenv("ARR_REPLACEMENTS_ENABLED")); cfg.libraryEnabled && enabled == "true" && len(cfg.arrConfigs) == 0 {
		return errors.New("Configure Sonarr or Radarr before allowing replacements")
	}
	err = checkSiloKey(ctx, cfg.siloURL, cfg.apiKey)
	if errors.Is(err, errSiloDown) {
		unchanged := true
		for _, key := range []string{"SILO_URL", "SILO_API_KEY"} {
			if before, submitted := previous[key]; submitted && strings.TrimSpace(before) != values[key] {
				unchanged = false
			}
		}
		if unchanged {
			return nil
		}
	}
	return err
}

func validatePushContact(contact string) error {
	contactURL, err := url.Parse(contact)
	if err != nil || (contactURL.Scheme != "mailto" && contactURL.Scheme != "https") || (contactURL.Scheme == "mailto" && !strings.Contains(contactURL.Opaque, "@")) || (contactURL.Scheme == "https" && contactURL.Host == "") {
		return errors.New("PUSH_CONTACT must be a mailto address or HTTPS contact URL")
	}
	return nil
}

// errSiloDown marks a check that failed because Silo did not answer.
var errSiloDown = errors.New("Silo is not answering")

// checkSiloKey asks Silo for its build with the key: an administrator key
// gets 200, anything else means the address or key is wrong.
func checkSiloKey(ctx context.Context, base *url.URL, key string) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second) // below the server's write limit
	defer cancel()
	target := *base
	target.Path = strings.TrimRight(target.Path, "/") + "/api/v2/admin/system/build"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Authorization", "Bearer "+key)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("%w at %s: %v", errSiloDown, base.Redacted(), err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
	switch response.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return errors.New("Silo rejected the API key; use an unscoped key of an enabled administrator")
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return fmt.Errorf("%w: it returned %s", errSiloDown, response.Status)
	default:
		return fmt.Errorf("Silo answered %s; check the address", response.Status)
	}
}

// save stores the values. Empty values are removed so a variable is unset.
func (state *connectionState) save(ctx context.Context, values map[string]string) error {
	tx, err := state.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	for key, value := range values {
		if value == "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, connectionSettingPrefix+key); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, connectionSettingPrefix+key, value, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// restart replaces this process with a fresh copy started with the
// container's own environment, which then reads the saved settings. It
// keeps the container (and its PID) and needs no restart policy.
func (state *connectionState) restart(before func()) {
	go func() {
		time.Sleep(500 * time.Millisecond)
		if before != nil {
			before()
		}
		executable, err := os.Executable()
		if err != nil {
			executable = os.Args[0]
		}
		log.Print("restarting to apply saved changes")
		if err := syscall.Exec(executable, os.Args, state.environment); err != nil {
			log.Fatalf("restart failed: %v", err)
		}
	}()
}

type connectionsPayload struct {
	Fields  []connectionField          `json:"fields"`
	Values  map[string]connectionValue `json:"values"`
	Problem string                     `json:"problem,omitempty"`
}

type connectionsRequest struct {
	Values map[string]*string `json:"values"`
	Code   string             `json:"code,omitempty"`
}

func decodeConnections(w http.ResponseWriter, r *http.Request) (*connectionsRequest, bool) {
	var body connectionsRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&body); err != nil || body.Values == nil {
		writeJSONError(w, http.StatusBadRequest, "Nieprawidłowe ustawienia")
		return nil, false
	}
	return &body, true
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// applyConnections validates, stores and restarts; shared by Settings and
// first-start setup.
func (state *connectionState) applyConnections(w http.ResponseWriter, r *http.Request, submitted map[string]*string, beforeRestart func()) {
	values, err := state.merge(submitted)
	if err != nil {
		writeJSONError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := state.validate(r.Context(), values); err != nil {
		writeJSONError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := state.save(r.Context(), values); err != nil {
		log.Printf("connection settings: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "Nie udało się zapisać ustawień")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"restarting": true})
	state.restart(beforeRestart)
}

func (a *application) connectionsJSON(w http.ResponseWriter, r *http.Request) {
	if a.connections == nil || a.connections.store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Ustawienia połączeń wymagają DATABASE_PATH")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, connectionsPayload{Fields: connectionFields, Values: a.connections.view()})
	case http.MethodPut:
		body, ok := decodeConnections(w, r)
		if !ok {
			return
		}
		a.connections.applyConnections(w, r, body.Values, func() { _ = a.store.close() })
	}
}

// adoptConnections copies values the container environment sets into
// Siloscope, so the variables can then be removed from the container.
func (a *application) adoptConnections(w http.ResponseWriter, r *http.Request) {
	if a.connections == nil || a.connections.store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Ustawienia połączeń wymagają DATABASE_PATH")
		return
	}
	values := map[string]string{}
	for key := range a.connections.fromEnv {
		values[key] = strings.TrimSpace(os.Getenv(key))
	}
	if err := a.connections.save(r.Context(), values); err != nil {
		log.Printf("connection settings: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "Nie udało się zapisać ustawień")
		return
	}
	for key, value := range values {
		a.connections.stored[key] = value
	}
	writeJSON(w, http.StatusOK, map[string]int{"copied": len(values)})
}

// runSetup serves only the first-start page until Silo is configured. The
// form needs a one-time code printed in the container log, so nobody else on
// the network can claim an unconfigured Siloscope.
func runSetup(state *connectionState, address, problem string) {
	code := setupCode()
	log.Printf("Siloscope is not configured yet (%s). Open it in a browser and enter setup code %s", problem, code)
	static, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic(err)
	}
	files := http.FileServer(http.FS(static))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "setup\n") })
	mux.HandleFunc("GET /api/setup", func(w http.ResponseWriter, _ *http.Request) {
		fields := make([]connectionField, 0)
		for _, field := range connectionFields {
			if field.Setup {
				fields = append(fields, field)
			}
		}
		writeJSON(w, http.StatusOK, connectionsPayload{Fields: fields, Values: state.view(), Problem: problem})
	})
	var attempts sync.Mutex
	failures := 0
	mux.HandleFunc("POST /api/setup", func(w http.ResponseWriter, r *http.Request) {
		body, ok := decodeConnections(w, r)
		if !ok {
			return
		}
		attempts.Lock()
		if failures >= 20 {
			attempts.Unlock()
			writeJSONError(w, http.StatusTooManyRequests, "Zbyt wiele błędnych kodów; zrestartuj kontener, aby dostać nowy")
			return
		}
		normalize := func(value string) string {
			return strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(value))
		}
		if normalize(body.Code) != normalize(code) {
			failures++
			attempts.Unlock()
			writeJSONError(w, http.StatusForbidden, "Błędny kod konfiguracji; znajdziesz go w logu kontenera")
			return
		}
		attempts.Unlock()
		for key := range body.Values {
			if field, known := findConnectionField(key); !known || !field.Setup {
				writeJSONError(w, http.StatusBadRequest, "Nieprawidłowe ustawienia")
				return
			}
		}
		state.applyConnections(w, r, body.Values, func() { _ = state.store.close() })
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/index.html" || r.URL.Path == "/login" {
			w.Header().Set("Cache-Control", "no-store")
			http.ServeFileFS(w, r, static, "setup.html")
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeJSONError(w, http.StatusServiceUnavailable, "Siloscope nie jest jeszcze skonfigurowany")
			return
		}
		files.ServeHTTP(w, r)
	})
	server := &http.Server{Addr: address, Handler: securityHeaders(mux), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second}
	log.Printf("setup listening on %s", address)
	log.Fatal(server.ListenAndServe())
}

func setupCode() string {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	var builder strings.Builder
	for index := 0; index < 8; index++ {
		number, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			panic(err)
		}
		if index == 4 {
			builder.WriteByte('-')
		}
		builder.WriteByte(alphabet[number.Int64()])
	}
	return builder.String()
}
