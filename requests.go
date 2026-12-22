package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// The Requests view: Silo's media requests (titles people asked for) with
// what Silo's admin API lets an administrator change. A request itself has
// no editable fields; it can be approved, declined, cancelled or retried,
// each with an optional reason. Around it, the server-wide request settings
// and each account's limit and approval mode can be edited. Settings and
// limits use Silo's ETag: a save sends back the version it read, so two
// administrators cannot silently overwrite each other.

const (
	requestsPath      = "/api/v2/admin/requests"
	requestSettings   = "/api/v2/admin/request-settings"
	maxRequestReason  = 500
	maxRequestPoster  = 5 << 20
	requestUsersCache = time.Minute
)

var (
	requestIDPattern   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	requestUserPattern = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)
	requestActions     = map[string]bool{"approve": true, "decline": true, "cancel": true, "retry": true}
)

// siloAdmin sends one administrator request with an optional JSON body and
// returns the status, headers and body (bounded by limit).
func (a *application) siloAdmin(ctx context.Context, method, endpoint string, header http.Header, body []byte, limit int64) (int, http.Header, []byte, error) {
	upstream := *a.config.siloURL
	path, query, _ := strings.Cut(endpoint, "?")
	upstream.Path = strings.TrimRight(upstream.Path, "/") + path
	upstream.RawQuery = query
	client := *a.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := a.doSilo(ctx, &client, func() (*http.Request, error) {
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		request, err := http.NewRequestWithContext(ctx, method, upstream.String(), reader)
		if err != nil {
			return nil, err
		}
		for key, values := range header {
			request.Header[key] = values
		}
		request.Header.Set("Authorization", "Bearer "+a.config.apiKey)
		if request.Header.Get("Accept") == "" {
			request.Header.Set("Accept", "application/json")
		}
		if body != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		return request, nil
	})
	if err != nil {
		return 0, nil, nil, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return 0, nil, nil, err
	}
	if int64(len(raw)) > limit {
		return 0, nil, nil, errors.New("Silo response is too large")
	}
	return response.StatusCode, response.Header, raw, nil
}

// siloProblem is the reason Silo gives in a problem response, if any.
func siloProblem(raw []byte) string {
	var problem struct {
		Detail string `json:"detail"`
		Title  string `json:"title"`
	}
	if json.Unmarshal(raw, &problem) != nil {
		return ""
	}
	if problem.Detail != "" {
		return problem.Detail
	}
	return problem.Title
}

// writeRequestError turns a Silo failure into a message for the view.
func writeRequestError(w http.ResponseWriter, what string, status int, raw []byte, err error) {
	switch {
	case err != nil:
		log.Printf("requests %s: %v", what, err)
		writeJSONError(w, http.StatusBadGateway, "Silo jest niedostępne")
	case status == http.StatusNotFound:
		writeJSONError(w, http.StatusNotFound, "Nie znaleziono prośby")
	case status == http.StatusForbidden || status == http.StatusUnauthorized:
		writeJSONError(w, http.StatusForbidden, "Klucz Siloscope nie ma dostępu do próśb")
	case status == http.StatusPreconditionFailed || status == http.StatusPreconditionRequired:
		writeJSONError(w, http.StatusPreconditionFailed, "Ktoś inny zmienił te ustawienia. Wczytaj je ponownie przed zapisem.")
	case status == http.StatusServiceUnavailable:
		writeJSONError(w, http.StatusServiceUnavailable, "Prośby nie są dostępne na tym serwerze Silo")
	case status == http.StatusConflict || status == http.StatusUnprocessableEntity || status == http.StatusBadRequest:
		message := "Silo odrzuciło tę zmianę"
		if detail := siloProblem(raw); detail != "" {
			message += ": " + detail
		}
		writeJSONError(w, http.StatusConflict, message)
	default:
		log.Printf("requests %s: Silo returned %d", what, status)
		writeJSONError(w, http.StatusBadGateway, "Silo nie odpowiedziało poprawnie")
	}
}

// requestUsers maps Silo account IDs to usernames, cached for a minute.
type requestUserNames struct {
	mu      sync.Mutex
	names   map[string]string
	fetched time.Time
}

func (a *application) requestUserNames(ctx context.Context) map[string]string {
	cache := &a.requestUsers
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.names != nil && time.Since(cache.fetched) < requestUsersCache {
		return cache.names
	}
	body, err := a.siloCollection(ctx, "/api/v2/admin/users")
	var users []siloUser
	if err != nil || json.Unmarshal(body, &users) != nil {
		if cache.names == nil {
			return map[string]string{}
		}
		return cache.names
	}
	names := make(map[string]string, len(users))
	for _, user := range users {
		names[user.ID] = user.Username
	}
	cache.names, cache.fetched = names, time.Now()
	return names
}

// requestsJSON lists requests, 50 per page, with each requester's name and
// a poster address served by Siloscope.
func (a *application) requestsJSON(w http.ResponseWriter, r *http.Request) {
	query := url.Values{"limit": {"50"}}
	allowed := map[string][]string{
		"view":       {"needs_approval", "in_progress", "failed", "done"},
		"media_type": {"movie", "series"},
	}
	for _, key := range []string{"view", "media_type", "q", "requested_by_user_id", "cursor"} {
		value := strings.TrimSpace(r.URL.Query().Get(key))
		if value == "" {
			continue
		}
		valid := len(value) <= 200 || (key == "cursor" && len(value) <= 8192)
		if options, ok := allowed[key]; ok {
			valid = false
			for _, option := range options {
				valid = valid || option == value
			}
		}
		if key == "requested_by_user_id" {
			valid = requestUserPattern.MatchString(value)
		}
		if !valid {
			writeJSONError(w, http.StatusBadRequest, "Nieprawidłowy filtr próśb")
			return
		}
		query.Set(key, value)
	}
	status, _, raw, err := a.siloAdmin(r.Context(), http.MethodGet, requestsPath+"?"+query.Encode(), nil, nil, maxResponseBytes)
	if err != nil || status != http.StatusOK {
		writeRequestError(w, "list", status, raw, err)
		return
	}
	var page struct {
		Items []map[string]any `json:"items"`
		Page  json.RawMessage  `json:"page"`
	}
	if json.Unmarshal(raw, &page) != nil {
		writeJSONError(w, http.StatusBadGateway, "Silo nie odpowiedziało poprawnie")
		return
	}
	names := a.requestUserNames(r.Context())
	for _, item := range page.Items {
		id, _ := item["id"].(string)
		if poster, _ := item["poster_url"].(string); poster != "" && requestIDPattern.MatchString(id) {
			item["poster_url"] = "/api/requests/" + id + "/poster"
		} else {
			delete(item, "poster_url")
		}
		if user, _ := item["requested_by_user_id"].(string); user != "" {
			if name := names[user]; name != "" {
				item["requested_by_username"] = name
			}
		}
	}
	if page.Items == nil {
		page.Items = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, page)
}

// requestsSummaryJSON returns the count in each queue view and whether
// requests are available on this server.
func (a *application) requestsSummaryJSON(w http.ResponseWriter, r *http.Request) {
	status, _, counts, err := a.siloAdmin(r.Context(), http.MethodGet, requestsPath+"/counts", nil, nil, maxResponseBytes)
	if err != nil || status != http.StatusOK || !json.Valid(counts) {
		writeRequestError(w, "counts", status, counts, err)
		return
	}
	capabilities := json.RawMessage("null")
	if status, _, raw, err := a.siloAdmin(r.Context(), http.MethodGet, requestsPath+"/capabilities", nil, nil, maxResponseBytes); err == nil && status == http.StatusOK && json.Valid(raw) {
		capabilities = raw
	}
	writeJSON(w, http.StatusOK, map[string]json.RawMessage{"counts": counts, "capabilities": capabilities})
}

func requestPathID(r *http.Request) (string, bool) {
	id := r.PathValue("id")
	return id, requestIDPattern.MatchString(id)
}

// requestEventsJSON lists one request's history, newest first.
func (a *application) requestEventsJSON(w http.ResponseWriter, r *http.Request) {
	id, ok := requestPathID(r)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "Nieprawidłowa prośba")
		return
	}
	status, _, raw, err := a.siloAdmin(r.Context(), http.MethodGet, requestsPath+"/"+id+"/events", nil, nil, maxResponseBytes)
	if err != nil || status != http.StatusOK || !json.Valid(raw) {
		writeRequestError(w, "events", status, raw, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

// requestPoster serves a request's poster through Siloscope, since Silo
// only gives it out with the administrator key.
func (a *application) requestPoster(w http.ResponseWriter, r *http.Request) {
	id, ok := requestPathID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	status, header, raw, err := a.siloAdmin(r.Context(), http.MethodGet, requestsPath+"/"+id+"/poster", http.Header{"Accept": {"image/*"}}, nil, maxRequestPoster)
	contentType := http.DetectContentType(raw)
	if err != nil || status != http.StatusOK || !strings.HasPrefix(contentType, "image/") {
		http.NotFound(w, r)
		return
	}
	if declared := header.Get("Content-Type"); strings.HasPrefix(declared, "image/") && !strings.Contains(declared, "svg") {
		contentType = declared
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(raw)
}

// requestAction approves, declines, cancels or retries a request.
func (a *application) requestAction(w http.ResponseWriter, r *http.Request) {
	if !sameOriginSettingsRequest(r) {
		writeJSONError(w, http.StatusForbidden, "Wymagane żądanie z tej samej strony")
		return
	}
	id, ok := requestPathID(r)
	action := r.PathValue("action")
	if !ok || !requestActions[action] {
		writeJSONError(w, http.StatusBadRequest, "Nieprawidłowa prośba")
		return
	}
	var input struct {
		Reason string `json:"reason"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input) != nil {
		writeJSONError(w, http.StatusBadRequest, "Nieprawidłowe żądanie")
		return
	}
	input.Reason = strings.TrimSpace(input.Reason)
	if len([]rune(input.Reason)) > maxRequestReason {
		writeJSONError(w, http.StatusBadRequest, "Powód może mieć najwyżej 500 znaków")
		return
	}
	body := []byte("{}")
	if input.Reason != "" {
		body, _ = json.Marshal(map[string]string{"reason": input.Reason})
	}
	status, _, raw, err := a.siloAdmin(r.Context(), http.MethodPost, requestsPath+"/"+id+"/"+action, nil, body, maxResponseBytes)
	if err != nil || status < 200 || status > 299 {
		writeRequestError(w, action, status, raw, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if !json.Valid(raw) || len(raw) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

// editableJSON reads (GET) or saves (PUT) a Silo object guarded by an ETag.
// The view gets {"etag", "value"} and sends both back to save.
func (a *application) editableJSON(w http.ResponseWriter, r *http.Request, path, what string) {
	if r.Method == http.MethodGet {
		status, header, raw, err := a.siloAdmin(r.Context(), http.MethodGet, path, nil, nil, maxResponseBytes)
		if err != nil || status != http.StatusOK || !json.Valid(raw) {
			writeRequestError(w, what, status, raw, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"etag": header.Get("ETag"), "value": json.RawMessage(raw)})
		return
	}
	if !sameOriginSettingsRequest(r) {
		writeJSONError(w, http.StatusForbidden, "Wymagane żądanie z tej samej strony")
		return
	}
	var input struct {
		ETag  string          `json:"etag"`
		Value json.RawMessage `json:"value"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&input) != nil || input.ETag == "" || len(input.ETag) > 256 || !json.Valid(input.Value) || !bytes.HasPrefix(bytes.TrimSpace(input.Value), []byte("{")) {
		writeJSONError(w, http.StatusBadRequest, "Nieprawidłowe ustawienia")
		return
	}
	status, header, raw, err := a.siloAdmin(r.Context(), http.MethodPut, path, http.Header{"If-Match": {input.ETag}}, input.Value, maxResponseBytes)
	if err != nil || status != http.StatusOK || !json.Valid(raw) {
		writeRequestError(w, what, status, raw, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"etag": header.Get("ETag"), "value": json.RawMessage(raw)})
}

func (a *application) requestSettingsJSON(w http.ResponseWriter, r *http.Request) {
	a.editableJSON(w, r, requestSettings, "settings")
}

// requestUserLimitJSON reads or saves one account's request limit; a read
// also includes the account's current usage.
func (a *application) requestUserLimitJSON(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	if !requestUserPattern.MatchString(user) {
		writeJSONError(w, http.StatusBadRequest, "Nieprawidłowy użytkownik")
		return
	}
	path := "/api/v2/admin/request-users/" + user + "/limit"
	if r.Method != http.MethodGet {
		a.editableJSON(w, r, path, "user limit")
		return
	}
	status, header, raw, err := a.siloAdmin(r.Context(), http.MethodGet, path, nil, nil, maxResponseBytes)
	if err != nil || status != http.StatusOK || !json.Valid(raw) {
		writeRequestError(w, "user limit", status, raw, err)
		return
	}
	usage := json.RawMessage("null")
	if status, _, used, err := a.siloAdmin(r.Context(), http.MethodGet, "/api/v2/admin/request-users/"+user+"/usage", nil, nil, maxResponseBytes); err == nil && status == http.StatusOK && json.Valid(used) {
		usage = used
	}
	writeJSON(w, http.StatusOK, map[string]any{"etag": header.Get("ETag"), "value": json.RawMessage(raw), "usage": usage})
}

// requestUsersJSON lists Silo accounts by ID and name, for choosing whose
// limit to edit.
func (a *application) requestUsersJSON(w http.ResponseWriter, r *http.Request) {
	names := a.requestUserNames(r.Context())
	type account struct {
		ID       string `json:"id"`
		Username string `json:"username"`
	}
	accounts := make([]account, 0, len(names))
	for id, name := range names {
		accounts = append(accounts, account{id, name})
	}
	sort.Slice(accounts, func(i, j int) bool {
		return strings.ToLower(accounts[i].Username) < strings.ToLower(accounts[j].Username)
	})
	writeJSON(w, http.StatusOK, map[string]any{"items": accounts})
}
