package main

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"log"
	"net/http"
	"sync"
	"time"
)

// Emergency sign-in while Silo is down.
//
// Each successful sign-in through Silo saves a salted PBKDF2 hash of that
// administrator's password in the settings table. When Silo cannot be
// reached (no connection, or a 502/503/504 answer), the same username and
// password are checked against that hash instead, so Siloscope stays usable
// during a Silo outage. A wrong password or an unknown name is still
// refused, the usual sign-in limits apply, and the hash is removed when Silo
// says the account is no longer an enabled administrator.

const (
	offlineSettingPrefix = "auth.offline."
	offlineIterations    = 600_000
	pendingVerifierTTL   = 10 * time.Minute
)

type offlineVerifier struct {
	UserID     string `json:"user_id"`
	Username   string `json:"username"`
	Salt       string `json:"salt"`
	Hash       string `json:"hash"`
	Iterations int    `json:"iterations"`
	SavedAt    int64  `json:"saved_at"`
}

func derivePassword(password string, salt []byte, iterations int) ([]byte, error) {
	return pbkdf2.Key(sha256.New, password, salt, iterations, 32)
}

func newOfflineVerifier(password string) (*offlineVerifier, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	hash, err := derivePassword(password, salt, offlineIterations)
	if err != nil {
		return nil, err
	}
	return &offlineVerifier{Salt: base64.RawStdEncoding.EncodeToString(salt), Hash: base64.RawStdEncoding.EncodeToString(hash), Iterations: offlineIterations}, nil
}

func (verifier *offlineVerifier) matches(password string) bool {
	salt, err := base64.RawStdEncoding.DecodeString(verifier.Salt)
	if err != nil || verifier.Iterations < 1 {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(verifier.Hash)
	if err != nil {
		return false
	}
	got, err := derivePassword(password, salt, verifier.Iterations)
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

// pendingVerifiers holds the password hash of a sign-in waiting for its
// second step, by challenge, so it can be saved once the code is accepted.
type pendingVerifiers struct {
	mu    sync.Mutex
	items map[string]pendingVerifier
}

type pendingVerifier struct {
	verifier *offlineVerifier
	expires  time.Time
}

func (pending *pendingVerifiers) put(challenge string, verifier *offlineVerifier) {
	pending.mu.Lock()
	defer pending.mu.Unlock()
	if pending.items == nil {
		pending.items = map[string]pendingVerifier{}
	}
	now := time.Now()
	for key, item := range pending.items {
		if now.After(item.expires) {
			delete(pending.items, key)
		}
	}
	pending.items[challenge] = pendingVerifier{verifier: verifier, expires: now.Add(pendingVerifierTTL)}
}

func (pending *pendingVerifiers) take(challenge string) *offlineVerifier {
	pending.mu.Lock()
	defer pending.mu.Unlock()
	item, ok := pending.items[challenge]
	delete(pending.items, challenge)
	if !ok || time.Now().After(item.expires) {
		return nil
	}
	return item.verifier
}

// rememberOffline saves the verifier for an administrator Silo just admitted.
func (auth *authService) rememberOffline(verifier *offlineVerifier, userID, username string) {
	if verifier == nil || auth.app.store == nil {
		return
	}
	verifier.UserID, verifier.Username, verifier.SavedAt = userID, username, time.Now().UnixMilli()
	encoded, _ := json.Marshal(verifier)
	auth.app.writeSetting(context.Background(), offlineSettingPrefix+signInName(username), string(encoded))
}

func (auth *authService) forgetOffline(userID string) {
	if auth.app.store == nil {
		return
	}
	rows, err := auth.app.store.db.Query(`SELECT key, value FROM settings WHERE key LIKE ?`, offlineSettingPrefix+"%")
	if err != nil {
		return
	}
	var remove []string
	for rows.Next() {
		var key, value string
		var verifier offlineVerifier
		if rows.Scan(&key, &value) == nil && json.Unmarshal([]byte(value), &verifier) == nil && verifier.UserID == userID {
			remove = append(remove, key)
		}
	}
	rows.Close()
	for _, key := range remove {
		_, _ = auth.app.store.db.Exec(`DELETE FROM settings WHERE key = ?`, key)
	}
}

// siloUnreachable reports a Silo answer that means Silo itself is down.
func siloUnreachable(response *http.Response, err error) bool {
	if err != nil || response == nil {
		return true
	}
	switch response.StatusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// offlineSignIn checks the password against the saved hash while Silo is down.
func (auth *authService) offlineSignIn(writer http.ResponseWriter, request *http.Request, username, password, nameKey string) {
	value, _ := auth.app.readSetting(request.Context(), offlineSettingPrefix+signInName(username))
	var verifier offlineVerifier
	if value == "" || json.Unmarshal([]byte(value), &verifier) != nil {
		writeJSONError(writer, http.StatusBadGateway, "Silo jest niedostępne, a to konto nie logowało się jeszcze do Siloscope, więc nie da się go sprawdzić awaryjnie.")
		return
	}
	if !verifier.matches(password) {
		writeJSONError(writer, http.StatusUnauthorized, "Błędna nazwa użytkownika lub hasło.")
		return
	}
	auth.byName.reset(nameKey)
	if err := auth.start(writer, request, verifier.UserID, verifier.Username); err != nil {
		writeJSONError(writer, http.StatusInternalServerError, "Nie udało się utworzyć sesji")
		return
	}
	log.Printf("emergency sign-in for %s: Silo is unreachable", verifier.Username)
	writeAuthJSON(writer, http.StatusOK, map[string]any{"signed_in": true, "username": verifier.Username, "offline": true})
}
