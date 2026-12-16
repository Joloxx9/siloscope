package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	maxBroadcastTitle   = 256
	maxBroadcastMessage = 2048
	maxEmailMessage     = 20000
	maxEmailRecipients  = 500
	emailSendInterval   = 2 * time.Second
)

// broadcaster sends one message to many people, one recipient at a time:
// on-screen messages to live Silo playback sessions and email to Silo users.
type broadcaster struct {
	mu       sync.Mutex
	sequence int64
	emailing bool
}

// nextSequence allocates a rising command sequence, the way Silo's web app
// does: the wall clock in milliseconds, kept strictly increasing.
func (b *broadcaster) nextSequence() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sequence = max(b.sequence+1, time.Now().UnixMilli())
	return b.sequence
}

// raiseSequence moves the next sequence above one Silo reports as already used.
func (b *broadcaster) raiseSequence(latest int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sequence = max(b.sequence, latest)
}

func newUUID() string {
	var value [16]byte
	_, _ = rand.Read(value[:])
	value[6] = value[6]&0x0f | 0x40
	value[8] = value[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", value[0:4], value[4:6], value[6:8], value[8:10], value[10:16])
}

type siloUser struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Email    string `json:"email"`
	Enabled  bool   `json:"enabled"`
}

type liveSession struct {
	SessionID   string `json:"session_id"`
	Username    string `json:"username"`
	ProfileName string `json:"profile_name"`
	MediaTitle  string `json:"media_title"`
	SeriesTitle string `json:"series_title"`
	ClientName  string `json:"client_name"`
}

func (s liveSession) label() string {
	title := s.MediaTitle
	if s.SeriesTitle != "" {
		title = s.SeriesTitle + " – " + s.MediaTitle
	}
	parts := []string{s.Username}
	if s.ProfileName != "" && !strings.EqualFold(s.ProfileName, s.Username) {
		parts[0] += " (" + s.ProfileName + ")"
	}
	if title != "" {
		parts = append(parts, title)
	}
	if s.ClientName != "" {
		parts = append(parts, s.ClientName)
	}
	return strings.Join(parts, " · ")
}

func (a *application) siloCollection(ctx context.Context, path string) ([]byte, error) {
	upstream := *a.config.siloURL
	upstream.Path = strings.TrimRight(upstream.Path, "/") + path
	return a.fetchCollection(ctx, upstream)
}

// emailUsers lists every address that can be emailed: each enabled
// account's own address and the notification address of each of its
// profiles (fork Silo's newsletter recipients), one entry per address.
// ID is "account:<user>" or "profile:<user>:<profile>"; Username is the
// label shown in the dialog.
func (a *application) emailUsers(ctx context.Context) ([]siloUser, error) {
	body, err := a.siloCollection(ctx, "/api/v2/admin/users")
	if err != nil {
		return nil, err
	}
	var accounts []siloUser
	if err := json.Unmarshal(body, &accounts); err != nil {
		return nil, fmt.Errorf("decode Silo users: %w", err)
	}
	enabled := make(map[string]siloUser, len(accounts))
	for _, account := range accounts {
		if account.Enabled {
			enabled[account.ID] = account
		}
	}
	type profileAddress struct {
		UserID      json.Number `json:"user_id"` // a number here, a string in /admin/users
		ProfileID   string      `json:"profile_id"`
		ProfileName string      `json:"profile_name"`
		Email       string      `json:"email"`
	}
	var profiles struct {
		Items []profileAddress `json:"items"`
	}
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	if raw, status, err := a.transcoderRequest(request, http.MethodGet, "/api/v2/admin/notifications/newsletter/recipients", nil); err != nil || status != http.StatusOK || json.Unmarshal(raw, &profiles) != nil {
		// Without the fork's newsletter, only account addresses are known.
		log.Printf("profile email addresses: status %d, %v", status, err)
		profiles.Items = nil
	}

	seen := map[string]bool{}
	var list []siloUser
	add := func(id, label, address string) {
		address = strings.TrimSpace(address)
		key := strings.ToLower(address)
		if !strings.Contains(address, "@") || seen[key] {
			return
		}
		seen[key] = true
		list = append(list, siloUser{ID: id, Username: label, Email: address, Enabled: true})
	}
	for _, account := range accounts {
		if !account.Enabled {
			continue
		}
		add("account:"+account.ID, account.Username+" (konto)", account.Email)
		for _, profile := range profiles.Items {
			if profile.UserID.String() != account.ID {
				continue
			}
			label := account.Username + " · profil " + profile.ProfileName
			add("profile:"+account.ID+":"+profile.ProfileID, label, profile.Email)
		}
	}
	return list, nil
}

// allLiveSessions includes ignored users: a restart reaches them too.
func (a *application) allLiveSessions(ctx context.Context) ([]liveSession, error) {
	body, err := a.siloCollection(ctx, "/api/v2/admin/sessions")
	if err != nil {
		return nil, err
	}
	var sessions []liveSession
	if err := json.Unmarshal(body, &sessions); err != nil {
		return nil, fmt.Errorf("decode Silo sessions: %w", err)
	}
	kept := sessions[:0]
	for _, session := range sessions {
		if session.SessionID != "" {
			kept = append(kept, session)
		}
	}
	return kept, nil
}

func (a *application) liveSessions(ctx context.Context) ([]liveSession, error) {
	sessions, err := a.allLiveSessions(ctx)
	if err != nil {
		return nil, err
	}
	kept := sessions[:0]
	for _, session := range sessions {
		if session.SessionID != "" && !a.config.ignoresUser(session.Username) {
			kept = append(kept, session)
		}
	}
	return kept, nil
}

// broadcastJSON describes what can be sent and lists recent broadcasts.
func (a *application) broadcastJSON(w http.ResponseWriter, r *http.Request) {
	type user struct {
		ID       string `json:"id"`
		Username string `json:"username"`
		Email    string `json:"email"`
	}
	response := struct {
		Screen struct {
			Available bool `json:"available"`
		} `json:"screen"`
		Email struct {
			Available     bool   `json:"available"`
			Reason        string `json:"reason,omitempty"`
			Source        string `json:"source"`
			Note          string `json:"note,omitempty"`
			From          string `json:"from,omitempty"`
			Sending       bool   `json:"sending"`
			UsersFromCopy bool   `json:"users_from_copy"`
			Users         []user `json:"users"`
		} `json:"email"`
		HistoryAvailable bool              `json:"history_available"`
		Recent           []broadcastRecord `json:"recent"`
	}{Recent: []broadcastRecord{}}
	response.Email.Users = []user{}

	if body, status, err := a.transcoderRequest(r, http.MethodGet, "/api/v2/admin/sessions/command-capabilities", nil); err == nil && status == http.StatusOK {
		var capabilities struct {
			Available bool     `json:"available"`
			Actions   []string `json:"actions"`
		}
		if json.Unmarshal(body, &capabilities) == nil && capabilities.Available {
			for _, action := range capabilities.Actions {
				response.Screen.Available = response.Screen.Available || action == "message"
			}
		}
	}
	email := a.currentEmail(r.Context())
	response.Email.Source = email.source
	response.Email.Note = email.note
	if email.mailer != nil {
		response.Email.From = email.mailer.from.String()
	}
	if a.store == nil {
		response.Email.Reason = "E-mail wymaga bazy Siloscope (DATABASE_PATH)."
	} else {
		// Users are listed even when email cannot go out yet, so the
		// recipients are visible while the settings are being fixed.
		users, fromCopy, err := a.recipientUsers(r.Context())
		switch {
		case err != nil:
			log.Printf("broadcast users: %v", err)
			response.Email.Reason = "Nie udało się wczytać użytkowników Silo."
		case email.mailer == nil:
			response.Email.Reason = email.note
		default:
			response.Email.Available = true
		}
		response.Email.UsersFromCopy = fromCopy
		for _, item := range users {
			response.Email.Users = append(response.Email.Users, user{ID: item.ID, Username: item.Username, Email: item.Email})
		}
		a.broadcast.mu.Lock()
		response.Email.Sending = a.broadcast.emailing
		a.broadcast.mu.Unlock()
	}
	if a.store != nil {
		response.HistoryAvailable = true
		if recent, err := a.store.listBroadcasts(r.Context(), 20); err == nil {
			response.Recent = recent
		} else {
			log.Printf("broadcast history: %v", err)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}

func decodeBroadcastInput(w http.ResponseWriter, r *http.Request, limit int64, target any) bool {
	if !sameOriginSettingsRequest(r) {
		writeJSONError(w, http.StatusForbidden, "Wymagane żądanie z tej samej strony")
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	var extra any
	if decoder.Decode(target) != nil || decoder.Decode(&extra) != io.EOF {
		writeJSONError(w, http.StatusBadRequest, "Nieprawidłowe żądanie")
		return false
	}
	return true
}

func cleanText(value string, limit int) (string, bool) {
	value = strings.TrimSpace(value)
	return value, utf8.ValidString(value) && utf8.RuneCountInString(value) <= limit
}

// broadcastScreen shows a message on every live Silo playback session, or on
// the listed ones, sending to one session at a time.
func (a *application) broadcastScreen(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Title      string   `json:"title"`
		Message    string   `json:"message"`
		SessionIDs []string `json:"session_ids"`
	}
	if !decodeBroadcastInput(w, r, 16<<10, &input) {
		return
	}
	title, titleOK := cleanText(input.Title, maxBroadcastTitle)
	message, messageOK := cleanText(input.Message, maxBroadcastMessage)
	if !titleOK || !messageOK || message == "" {
		writeJSONError(w, http.StatusBadRequest, "Wpisz wiadomość do 2048 znaków i tytuł do 256 znaków")
		return
	}
	sessions, err := a.liveSessions(r.Context())
	if err != nil {
		log.Printf("broadcast sessions: %v", err)
		writeJSONError(w, http.StatusBadGateway, "Nie udało się wczytać sesji Silo")
		return
	}
	if len(input.SessionIDs) > 0 {
		wanted := make(map[string]bool, len(input.SessionIDs))
		for _, id := range input.SessionIDs {
			wanted[id] = true
		}
		selected := sessions[:0]
		for _, session := range sessions {
			if wanted[session.SessionID] {
				selected = append(selected, session)
			}
		}
		sessions = selected
	}
	if len(sessions) == 0 {
		writeJSONError(w, http.StatusConflict, "Nikt teraz nie ogląda w Silo")
		return
	}

	recipients := make([]broadcastRecipient, len(sessions))
	for index, session := range sessions {
		recipients[index] = broadcastRecipient{Target: session.SessionID, Label: session.label(), Status: "pending"}
	}
	var id int64
	if a.store != nil {
		if id, err = a.store.createBroadcast(r.Context(), "screen", title, message, recipients); err != nil {
			log.Printf("broadcast record: %v", err)
			id = 0
		}
	}
	for index, session := range sessions {
		payload, _ := json.Marshal(map[string]any{
			"command_id": newUUID(),
			"sequence":   a.broadcast.nextSequence(),
			"title":      title,
			"message":    message,
		})
		body, status, err := a.transcoderRequest(r, http.MethodPost, "/api/v2/admin/sessions/"+url.PathEscape(session.SessionID)+"/message", payload)
		recipient := &recipients[index]
		switch {
		case err != nil:
			recipient.Status, recipient.Error = "failed", "Nie udało się połączyć z Silo"
		case status == http.StatusOK || status == http.StatusAccepted:
			var receipt struct {
				Delivery string `json:"delivery"`
			}
			_ = json.Unmarshal(body, &receipt)
			recipient.Status = "sent"
			if receipt.Delivery == "dispatched" {
				recipient.Error = "Wysłano; odtwarzacz nie potwierdził"
			}
		case status == http.StatusNotFound || status == http.StatusGone:
			recipient.Status, recipient.Error = "failed", "Odtwarzanie już się zakończyło"
		default:
			recipient.Status, recipient.Error = "failed", "Silo odpowiedziało HTTP "+strconv.Itoa(status)
		}
		if id != 0 {
			if err := a.store.updateRecipient(r.Context(), id, index, recipient.Status, recipient.Error); err != nil {
				log.Printf("broadcast record: %v", err)
			}
		}
	}
	if id != 0 {
		_ = a.store.finishBroadcast(r.Context(), id)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "recipients": recipients})
}

// broadcastEmail queues one email per selected Silo user and sends them in
// the background, one at a time; the database records each outcome.
func (a *application) broadcastEmail(w http.ResponseWriter, r *http.Request) {
	if a.store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "E-mail wymaga bazy Siloscope (DATABASE_PATH)")
		return
	}
	var input struct {
		Subject string   `json:"subject"`
		Message string   `json:"message"`
		UserIDs []string `json:"user_ids"`
	}
	if !decodeBroadcastInput(w, r, 64<<10, &input) {
		return
	}
	subject, subjectOK := cleanText(input.Subject, maxBroadcastTitle)
	message, messageOK := cleanText(input.Message, maxEmailMessage)
	if !subjectOK || !messageOK || subject == "" || message == "" {
		writeJSONError(w, http.StatusBadRequest, "Wpisz temat i wiadomość")
		return
	}
	email := a.currentEmail(r.Context())
	if email.mailer == nil {
		writeJSONError(w, http.StatusServiceUnavailable, email.note)
		return
	}
	users, _, err := a.recipientUsers(r.Context())
	if err != nil {
		log.Printf("broadcast users: %v", err)
		writeJSONError(w, http.StatusBadGateway, "Nie udało się wczytać użytkowników Silo")
		return
	}
	wanted := make(map[string]bool, len(input.UserIDs))
	for _, id := range input.UserIDs {
		wanted[id] = true
	}
	recipients := make([]broadcastRecipient, 0, len(users))
	for _, user := range users {
		if wanted[user.ID] {
			recipients = append(recipients, broadcastRecipient{Target: user.Email, Label: user.Username + " <" + user.Email + ">", Status: "pending"})
		}
	}
	if len(recipients) == 0 || len(recipients) > maxEmailRecipients {
		writeJSONError(w, http.StatusBadRequest, "Wybierz co najmniej jednego użytkownika z adresem e-mail")
		return
	}
	a.broadcast.mu.Lock()
	if a.broadcast.emailing {
		a.broadcast.mu.Unlock()
		writeJSONError(w, http.StatusConflict, "Inna wysyłka e-maili jeszcze trwa")
		return
	}
	a.broadcast.emailing = true
	a.broadcast.mu.Unlock()

	id, err := a.store.createBroadcast(r.Context(), "email", subject, message, recipients)
	if err != nil {
		a.broadcast.mu.Lock()
		a.broadcast.emailing = false
		a.broadcast.mu.Unlock()
		log.Printf("broadcast record: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "Nie udało się zapisać wysyłki")
		return
	}
	go a.sendEmails(email.mailer, id, subject, message, recipients)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{"id": id})
}

func (a *application) sendEmails(sender *mailer, id int64, subject, message string, recipients []broadcastRecipient) {
	defer func() {
		a.broadcast.mu.Lock()
		a.broadcast.emailing = false
		a.broadcast.mu.Unlock()
	}()
	ctx := context.Background()
	for index, recipient := range recipients {
		if index > 0 {
			time.Sleep(emailSendInterval)
		}
		status, problem := "sent", ""
		if err := sender.send(recipient.Target, subject, message); err != nil {
			status, problem = "failed", err.Error()
			log.Printf("broadcast email %d to recipient %d: %v", id, index+1, err)
		}
		if err := a.store.updateRecipient(ctx, id, index, status, problem); err != nil {
			log.Printf("broadcast record: %v", err)
		}
	}
	if err := a.store.finishBroadcast(ctx, id); err != nil {
		log.Printf("broadcast record: %v", err)
	}
}

func (a *application) broadcastStatus(w http.ResponseWriter, r *http.Request) {
	if a.store == nil {
		writeJSONError(w, http.StatusNotFound, "Historia wysyłek jest wyłączona")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		writeJSONError(w, http.StatusNotFound, "Nie znaleziono wysyłki")
		return
	}
	record, err := a.store.getBroadcast(r.Context(), id)
	if err != nil {
		log.Printf("broadcast history: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "Nie udało się odczytać wysyłki")
		return
	}
	if record == nil {
		writeJSONError(w, http.StatusNotFound, "Nie znaleziono wysyłki")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(record)
}
