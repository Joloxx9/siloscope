package main

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// playbackCommand pauses or resumes one Silo session through Silo's
// sequenced administrator commands.
func (a *application) playbackCommand(w http.ResponseWriter, r *http.Request) {
	if !sameOriginSettingsRequest(r) {
		writeJSONError(w, http.StatusForbidden, "Wymagane żądanie z tej samej strony")
		return
	}
	var input struct {
		ID     string `json:"id"`
		Action string `json:"action"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	var extra any
	if decoder.Decode(&input) != nil || decoder.Decode(&extra) != io.EOF || (input.Action != "pause" && input.Action != "resume") ||
		len(input.ID) == 0 || len(input.ID) > 200 || strings.Trim(input.ID, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") != "" {
		writeJSONError(w, http.StatusBadRequest, "Nieprawidłowe polecenie")
		return
	}
	endpoint := "/api/v2/admin/sessions/" + url.PathEscape(input.ID) + "/" + input.Action
	var body []byte
	var status int
	var err error
	// Another admin client may have used a higher sequence; Silo names it, so retry once above it.
	for attempt := 0; attempt < 2; attempt++ {
		payload, _ := json.Marshal(map[string]any{
			"command_id": newUUID(),
			"sequence":   a.broadcast.nextSequence(),
			// The player must confirm in time or Silo ends the session, so allow the longest wait.
			"deadline_ms": 10000,
		})
		var header http.Header
		body, status, header, err = a.transcoderResponse(r, http.MethodPost, endpoint, payload)
		if err != nil || status != http.StatusConflict {
			break
		}
		latest, parseErr := strconv.ParseInt(header.Get("X-Silo-Latest-Sequence"), 10, 64)
		if parseErr != nil {
			break
		}
		a.broadcast.raiseSequence(latest)
	}
	switch {
	case err != nil:
		log.Printf("playback %s %s: %v", input.Action, input.ID, err)
		writeJSONError(w, http.StatusBadGateway, "Silo jest niedostępne")
	case status == http.StatusAccepted || status == http.StatusOK:
		a.cache.mu.Lock()
		delete(a.cache.entries, "sessions")
		a.cache.mu.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write(body)
	case status == http.StatusNotFound || status == http.StatusGone:
		writeJSONError(w, http.StatusNotFound, "Ta sesja już się zakończyła")
	case status == http.StatusConflict:
		writeJSONError(w, http.StatusConflict, "Odtwarzacz nie jest teraz połączony ze sterowaniem Silo; spróbuj za chwilę")
	case status == http.StatusServiceUnavailable:
		writeJSONError(w, http.StatusServiceUnavailable, "Ten serwer Silo nie obsługuje sterowania odtwarzaniem")
	default:
		log.Printf("playback %s %s: Silo returned %d", input.Action, input.ID, status)
		writeJSONError(w, http.StatusBadGateway, "Silo nie przyjęło polecenia")
	}
}
