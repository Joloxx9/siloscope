package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

func (app *application) terminatePlayback(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Content-Type", "application/json")
	if !sameOriginSettingsRequest(request) {
		writeJSONError(writer, http.StatusForbidden, "Wymagane żądanie z tej samej strony")
		return
	}
	var input struct {
		Source string `json:"source"`
		ID     string `json:"id"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(writer, request.Body, 1024))
	decoder.DisallowUnknownFields()
	var extra any
	if decoder.Decode(&input) != nil || decoder.Decode(&extra) != io.EOF || input.Source != "silo" || len(input.ID) == 0 || len(input.ID) > 200 || strings.Trim(input.ID, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") != "" {
		writeJSONError(writer, http.StatusBadRequest, "Nieprawidłowa sesja odtwarzania")
		return
	}
	body, status, err := app.transcoderRequest(request, http.MethodPost, "/api/v2/admin/sessions/"+input.ID+"/terminate", []byte(`{"reason":"Stopped by administrator"}`))
	if err == nil && status >= 200 && status < 300 {
		var receipt struct {
			SessionID        string `json:"session_id"`
			AuthorityRevoked bool   `json:"authority_revoked"`
			DurableState     string `json:"durable_state"`
		}
		if status != http.StatusOK || json.Unmarshal(body, &receipt) != nil || receipt.SessionID != input.ID || !receipt.AuthorityRevoked || receipt.DurableState != "stopped" {
			err = errors.New("invalid Silo termination receipt")
		}
	}
	if status == http.StatusNotFound {
		writeJSONError(writer, http.StatusNotFound, "Sesja już nie istnieje albo zatrzymanie nie jest obsługiwane")
		return
	}
	if status == http.StatusForbidden || status == http.StatusUnauthorized {
		writeJSONError(writer, http.StatusForbidden, "Serwer nie pozwala zatrzymać tej sesji")
		return
	}
	if err != nil || status < 200 || status >= 300 {
		writeJSONError(writer, http.StatusBadGateway, "Nie udało się potwierdzić zatrzymania. Sprawdź odtwarzanie przed ponowną próbą.")
		return
	}
	app.cache.mu.Lock()
	delete(app.cache.entries, "sessions")
	app.cache.mu.Unlock()
	writer.WriteHeader(http.StatusAccepted)
	_, _ = io.WriteString(writer, `{"status":"requested"}`)
}

func (app *application) restartStatus(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Content-Type", "application/json")
	body, status, err := app.transcoderRequest(request, http.MethodGet, "/api/v2/admin/server/status", nil)
	if err != nil || status != http.StatusOK {
		writeJSONError(writer, http.StatusBadGateway, "Stan restartu Silo jest niedostępny")
		return
	}
	var result struct {
		RestartRequired  *bool  `json:"restart_required"`
		StartedAt        string `json:"started_at"`
		RestartRequested bool   `json:"restart_requested"`
	}
	if json.Unmarshal(body, &result) != nil || result.RestartRequired == nil || result.StartedAt == "" {
		writeJSONError(writer, http.StatusBadGateway, "Nieprawidłowy stan restartu Silo")
		return
	}
	_ = json.NewEncoder(writer).Encode(result)
}

func sameOriginSettingsRequest(request *http.Request) bool {
	origin, err := url.Parse(request.Header.Get("Origin"))
	contentType, _, _ := mime.ParseMediaType(request.Header.Get("Content-Type"))
	return err == nil && (origin.Scheme == "http" || origin.Scheme == "https") && origin.Host == request.Host && origin.User == nil && origin.Path == "" && origin.RawQuery == "" && origin.Fragment == "" && request.Header.Get("X-Siloscope-Settings") == "1" && contentType == "application/json" && request.Header.Get("Sec-Fetch-Site") != "cross-site"
}

func (app *application) restartServer(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Content-Type", "application/json")
	if !sameOriginSettingsRequest(request) {
		writeJSONError(writer, http.StatusForbidden, "Wymagane żądanie ustawień z tej samej strony")
		return
	}
	body, status, err := app.transcoderRequest(request, http.MethodPost, "/api/v2/admin/server/restart", []byte(`{}`))
	if status == http.StatusServiceUnavailable || status == http.StatusForbidden {
		writeJSONError(writer, status, "Restart Silo jest niedostępny lub niedozwolony")
		return
	}
	var result struct {
		Status string `json:"status"`
	}
	if err != nil || status != http.StatusAccepted || json.Unmarshal(body, &result) != nil || (result.Status != "restart_requested" && result.Status != "already_requested") {
		writeJSONError(writer, http.StatusBadGateway, "Nie udało się potwierdzić żądania restartu. Sprawdź stan serwera przed ponowną próbą.")
		return
	}
	writer.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(writer).Encode(result)
}

type transcoderField struct {
	Key         string      `json:"key"`
	Label       string      `json:"label"`
	Group       string      `json:"group"`
	Type        string      `json:"type"`
	Options     [][2]string `json:"options,omitempty"`
	Min         int         `json:"min,omitempty"`
	Placeholder string      `json:"placeholder,omitempty"`
}

func transcoderFields() []transcoderField {
	body, err := staticFiles.ReadFile("static/transcoder-fields.json")
	if err != nil {
		panic(err)
	}
	var fields []transcoderField
	if err := json.Unmarshal(body, &fields); err != nil {
		panic(err)
	}
	return fields
}

func validTranscoderValue(field transcoderField, value string) bool {
	if len(value) > 4096 || strings.ContainsAny(value, "\x00\r\n") {
		return false
	}
	switch field.Type {
	case "boolean":
		return value == "true" || value == "false"
	case "select":
		for _, option := range field.Options {
			if value == option[0] {
				return true
			}
		}
		return false
	case "number":
		number, err := strconv.ParseInt(value, 10, 32)
		if err != nil || number < int64(field.Min) {
			return false
		}
		return field.Key != "playback.segment_retention_seconds" || number == 0 || number >= 120
	case "text":
		return true
	}
	return false
}

func (app *application) transcoderRequest(request *http.Request, method, endpoint string, body []byte) ([]byte, int, error) {
	result, status, _, err := app.transcoderResponse(request, method, endpoint, body)
	return result, status, err
}

func (app *application) transcoderResponse(request *http.Request, method, endpoint string, body []byte) ([]byte, int, http.Header, error) {
	upstream := *app.config.siloURL
	upstream.Path = strings.TrimRight(upstream.Path, "/") + endpoint
	upstreamRequest, err := http.NewRequestWithContext(request.Context(), method, upstream.String(), bytes.NewReader(body))
	if err != nil {
		return nil, 0, nil, err
	}
	upstreamRequest.Header.Set("Authorization", "Bearer "+app.config.apiKey)
	upstreamRequest.Header.Set("Accept", "application/json")
	if method == http.MethodPut {
		upstreamRequest.Header.Set("If-Match", request.Header.Get("If-Match"))
	}
	if method == http.MethodPut || method == http.MethodPost {
		upstreamRequest.Header.Set("Content-Type", "application/json")
	}
	client := *app.client
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(upstreamRequest)
	if err != nil {
		return nil, 0, nil, err
	}
	defer response.Body.Close()
	result, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil || len(result) > maxResponseBytes || !json.Valid(result) {
		return nil, response.StatusCode, response.Header, errors.New("invalid settings response")
	}
	return result, response.StatusCode, response.Header, nil
}

func (app *application) transcoderSettings(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Content-Type", "application/json")
	fields := transcoderFields()
	allowed := make(map[string]transcoderField, len(fields))
	for _, field := range fields {
		allowed[field.Key] = field
	}
	if request.Method == http.MethodPut {
		if !sameOriginSettingsRequest(request) {
			writeJSONError(writer, http.StatusForbidden, "Wymagane żądanie ustawień z tej samej strony")
			return
		}
		var update struct {
			Values map[string]string `json:"values"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(writer, request.Body, 65536))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&update); err != nil {
			writeJSONError(writer, http.StatusBadRequest, "Nieprawidłowe żądanie ustawień")
			return
		}
		var extra any
		if decoder.Decode(&extra) != io.EOF || len(update.Values) == 0 || len(update.Values) > len(allowed) {
			writeJSONError(writer, http.StatusBadRequest, "Nieprawidłowe żądanie ustawień")
			return
		}
		for key, value := range update.Values {
			field, exists := allowed[key]
			if !exists || !validTranscoderValue(field, value) {
				writeJSONError(writer, http.StatusBadRequest, "Nieobsługiwane ustawienie lub nieprawidłowa wartość")
				return
			}
		}
		etag := request.Header.Get("If-Match")
		if len(etag) < 2 || len(etag) > 1024 || etag[0] != '"' || etag[len(etag)-1] != '"' || strings.ContainsAny(etag[1:len(etag)-1], "\"\r\n") {
			writeJSONError(writer, http.StatusPreconditionRequired, "Przeładuj ustawienia przed zapisem; wymagana jest aktualna wersja ustawień.")
			return
		}
		payload, _ := json.Marshal(update)
		body, status, headers, err := app.transcoderResponse(request, http.MethodPut, "/api/v2/admin/settings", payload)
		if status == http.StatusPreconditionFailed || status == http.StatusPreconditionRequired {
			writeJSONError(writer, status, "Ustawienia Silo się zmieniły. Przeładuj ustawienia przed ponownym zapisem.")
			return
		}
		if status == http.StatusBadRequest || status == http.StatusConflict || status == http.StatusUnprocessableEntity {
			writeJSONError(writer, http.StatusBadRequest, "Silo odrzuciło te ustawienia. Sprawdź wartości i zgodność routingu.")
			return
		}
		if err != nil || status != http.StatusOK || headers.Get("ETag") == "" {
			writeJSONError(writer, http.StatusBadGateway, "Nie udało się potwierdzić zapisu ustawień. Przeładuj przed ponowną próbą.")
			return
		}
		var result struct {
			Values          map[string]string `json:"values"`
			RestartRequired bool              `json:"restart_required"`
			RestartKeys     []string          `json:"restart_required_keys"`
		}
		if json.Unmarshal(body, &result) != nil || result.Values == nil {
			writeJSONError(writer, http.StatusBadGateway, "Nie udało się potwierdzić zapisu ustawień. Przeładuj przed ponowną próbą.")
			return
		}
		for key := range result.Values {
			if _, exists := allowed[key]; !exists {
				delete(result.Values, key)
			}
		}
		keys := make([]string, 0)
		for _, key := range result.RestartKeys {
			if _, exists := allowed[key]; exists {
				keys = append(keys, key)
			}
		}
		result.RestartKeys = keys
		writer.Header().Set("ETag", headers.Get("ETag"))
		_ = json.NewEncoder(writer).Encode(result)
		return
	}
	body, status, headers, err := app.transcoderResponse(request, http.MethodGet, "/api/v2/admin/settings/effective", nil)
	if err != nil || status != http.StatusOK || headers.Get("ETag") == "" {
		writeJSONError(writer, http.StatusBadGateway, "Ustawienia transkodera Silo są niedostępne")
		return
	}
	var values map[string]string
	if json.Unmarshal(body, &values) != nil || values == nil {
		writeJSONError(writer, http.StatusBadGateway, "Nieprawidłowa odpowiedź ustawień Silo")
		return
	}
	for key := range values {
		if _, exists := allowed[key]; !exists {
			delete(values, key)
		}
	}
	body, status, err = app.transcoderRequest(request, http.MethodGet, "/api/v2/admin/settings/restart-keys", nil)
	if err != nil || status != http.StatusOK {
		writeJSONError(writer, http.StatusBadGateway, "Wymagania restartu Silo są niedostępne")
		return
	}
	var registry struct {
		Keys     []string `json:"keys"`
		Prefixes []string `json:"prefixes"`
	}
	if json.Unmarshal(body, &registry) != nil {
		writeJSONError(writer, http.StatusBadGateway, "Nieprawidłowe wymagania restartu Silo")
		return
	}
	restartKeys := make([]string, 0)
	for _, field := range fields {
		restart := false
		for _, key := range registry.Keys {
			if field.Key == key {
				restart = true
			}
		}
		for _, prefix := range registry.Prefixes {
			if strings.HasPrefix(field.Key, prefix) {
				restart = true
			}
		}
		if restart {
			restartKeys = append(restartKeys, field.Key)
		}
	}
	writer.Header().Set("ETag", headers.Get("ETag"))
	_ = json.NewEncoder(writer).Encode(struct {
		Fields      []transcoderField `json:"fields"`
		Values      map[string]string `json:"values"`
		RestartKeys []string          `json:"restart_keys"`
	}{fields, values, restartKeys})
}
