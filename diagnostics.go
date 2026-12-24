package main

import (
	"encoding/json"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Client error reports (crashes, hangs, manual reports) that Silo's apps upload.
const diagnosticsPath = "/api/v2/admin/diagnostics/reports"

var diagnosticID = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

func diagnosticsUnavailable(w http.ResponseWriter, status int) bool {
	switch status {
	case http.StatusServiceUnavailable:
		writeJSONError(w, http.StatusServiceUnavailable, "Raporty błędów nie są dostępne na tym serwerze Silo")
	case http.StatusForbidden, http.StatusUnauthorized:
		writeJSONError(w, http.StatusForbidden, "Klucz Siloscope nie ma dostępu do raportów błędów")
	case http.StatusNotFound:
		writeJSONError(w, http.StatusNotFound, "Nie znaleziono raportu")
	default:
		return false
	}
	return true
}

// diagnosticsJSON lists reports, newest first, 50 per page.
func (a *application) diagnosticsJSON(w http.ResponseWriter, r *http.Request) {
	query := url.Values{"limit": {"50"}}
	for _, key := range []string{"platform", "report_type", "cursor"} {
		value := strings.TrimSpace(r.URL.Query().Get(key))
		if value == "" {
			continue
		}
		if len(value) > 8192 || (key != "cursor" && len(value) > 64) {
			writeJSONError(w, http.StatusBadRequest, "Nieprawidłowy filtr raportów")
			return
		}
		query.Set(key, value)
	}
	status, _, body, err := a.subtitleRequest(r.Context(), http.MethodGet, diagnosticsPath+"?"+query.Encode(), nil, maxResponseBytes)
	switch {
	case err != nil:
		log.Printf("upstream diagnostics: %v", err)
		writeJSONError(w, http.StatusBadGateway, "Silo jest niedostępne")
	case status != http.StatusNotFound && diagnosticsUnavailable(w, status):
	case status == http.StatusUnprocessableEntity || status == http.StatusBadRequest:
		writeJSONError(w, http.StatusBadRequest, "Silo odrzuciło filtr lub stronę")
	case status != http.StatusOK || !json.Valid(body):
		log.Printf("upstream diagnostics: Silo returned %d", status)
		writeJSONError(w, http.StatusBadGateway, "Silo nie wyświetliło raportów")
	default:
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}
}

// diagnosticJSON returns one report with the app's original manifest.
func (a *application) diagnosticJSON(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !diagnosticID.MatchString(id) {
		writeJSONError(w, http.StatusBadRequest, "Nieprawidłowy raport")
		return
	}
	status, _, body, err := a.subtitleRequest(r.Context(), http.MethodGet, diagnosticsPath+"/"+url.PathEscape(id), nil, maxResponseBytes)
	switch {
	case err != nil:
		log.Printf("diagnostic %s: %v", id, err)
		writeJSONError(w, http.StatusBadGateway, "Silo jest niedostępne")
	case diagnosticsUnavailable(w, status):
	case status != http.StatusOK || !json.Valid(body):
		log.Printf("diagnostic %s: Silo returned %d", id, status)
		writeJSONError(w, http.StatusBadGateway, "Silo nie odczytało raportu")
	default:
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}
}

// downloadDiagnostic streams a report's .gz bundle straight from Silo.
func (a *application) downloadDiagnostic(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !diagnosticID.MatchString(id) {
		writeJSONError(w, http.StatusBadRequest, "Nieprawidłowy raport")
		return
	}
	allowSlow(w, 30*time.Minute)
	upstream := *a.config.siloURL
	upstream.Path = strings.TrimRight(upstream.Path, "/") + diagnosticsPath + "/" + url.PathEscape(id) + "/download"
	client := *a.client
	client.Timeout = 0 // bundles can be large; the request context still bounds it
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := a.doSilo(r.Context(), &client, func() (*http.Request, error) {
		request, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upstream.String(), nil)
		if err != nil {
			return nil, err
		}
		request.Header.Set("Authorization", "Bearer "+a.config.apiKey)
		request.Header.Set("Accept", "application/gzip, */*")
		return request, nil
	})
	if err != nil {
		log.Printf("download diagnostic %s: %v", id, err)
		writeJSONError(w, http.StatusBadGateway, "Silo jest niedostępne")
		return
	}
	defer response.Body.Close()
	if diagnosticsUnavailable(w, response.StatusCode) {
		return
	}
	if response.StatusCode == http.StatusConflict {
		writeJSONError(w, http.StatusConflict, "Raport nie jest jeszcze gotowy")
		return
	}
	if response.StatusCode != http.StatusOK {
		log.Printf("download diagnostic %s: Silo returned %d", id, response.StatusCode)
		writeJSONError(w, http.StatusBadGateway, "Silo nie wydało raportu")
		return
	}
	filename := "diagnostics-" + id + ".tar.gz"
	if _, params, err := mime.ParseMediaType(response.Header.Get("Content-Disposition")); err == nil && params["filename"] != "" {
		filename = params["filename"]
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	if length := response.Header.Get("Content-Length"); length != "" {
		w.Header().Set("Content-Length", length)
	}
	_, _ = io.Copy(w, response.Body)
}

// deleteDiagnostic removes a report from Silo.
func (a *application) deleteDiagnostic(w http.ResponseWriter, r *http.Request) {
	if !sameOriginSettingsRequest(r) {
		writeJSONError(w, http.StatusForbidden, "Wymagane żądanie z tej samej strony")
		return
	}
	id := r.PathValue("id")
	if !diagnosticID.MatchString(id) {
		writeJSONError(w, http.StatusBadRequest, "Nieprawidłowy raport")
		return
	}
	status, _, _, err := a.subtitleRequest(r.Context(), http.MethodDelete, diagnosticsPath+"/"+url.PathEscape(id), nil, maxResponseBytes)
	switch {
	case err != nil:
		log.Printf("delete diagnostic %s: %v", id, err)
		writeJSONError(w, http.StatusBadGateway, "Silo jest niedostępne; przeładuj, aby sprawdzić, czy raport został usunięty")
	case status == http.StatusNoContent || status == http.StatusNotFound:
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	case diagnosticsUnavailable(w, status):
	default:
		log.Printf("delete diagnostic %s: Silo returned %d", id, status)
		writeJSONError(w, http.StatusBadGateway, "Silo nie usunęło raportu")
	}
}
