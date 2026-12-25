package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var interfaceLanguages = []string{"en", "de", "es", "fr"}

// Every language file translates the same Polish texts and keeps their values.
func TestLanguagesAreComplete(t *testing.T) {
	type dictionary struct {
		Plurals  map[string][]string `json:"plurals"`
		Exact    map[string]string   `json:"exact"`
		Patterns map[string]string   `json:"patterns"`
	}
	slot := regexp.MustCompile(`\{\d+\}`)
	slots := func(text string) string {
		found := slot.FindAllString(text, -1)
		slices.Sort(found)
		return fmt.Sprint(slices.Compact(found))
	}
	var english dictionary
	for _, language := range interfaceLanguages {
		source, err := os.ReadFile("static/i18n-" + language + ".js")
		if err != nil {
			t.Fatal(err)
		}
		_, body, _ := strings.Cut(string(source), "const I18N_TEXT = ")
		body, _, _ = strings.Cut(body, "\n};\n")
		var words dictionary
		if err := json.Unmarshal([]byte(body+"\n}"), &words); err != nil {
			t.Fatalf("%s: %v", language, err)
		}
		if language == "en" {
			english = words
		}
		for noun := range english.Plurals {
			if len(words.Plurals[noun]) != 2 {
				t.Errorf("%s: plural of %q", language, noun)
			}
		}
		for name, pair := range map[string][2]map[string]string{"exact": {english.Exact, words.Exact}, "patterns": {english.Patterns, words.Patterns}} {
			if len(pair[0]) != len(pair[1]) {
				t.Errorf("%s: %d %s texts, English has %d", language, len(pair[1]), name, len(pair[0]))
			}
			for polish := range pair[0] {
				if text := pair[1][polish]; text == "" || slots(text) != slots(polish) {
					t.Errorf("%s: %q is %q", language, polish, text)
				}
			}
		}
	}
}

// The sign-in page and the push worker load their language before sign-in.
func TestLanguageFilesArePublic(t *testing.T) {
	app := newApplication(config{timeout: defaultTimeout})
	app.auth.enabled = true
	handler := app.routes()
	for _, path := range []string{"/i18n.js", "/i18n-lang.js", "/i18n-en.js", "/i18n-de.js", "/i18n-es.js", "/i18n-fr.js"} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusOK {
			t.Errorf("%s: %d", path, recorder.Code)
		}
	}
}

func TestViewerTexts(t *testing.T) {
	for _, language := range append(interfaceLanguages, "pl") {
		texts, ok := viewerTextsByLanguage[language]
		if !ok {
			t.Fatalf("no viewer texts for %s", language)
		}
		for _, action := range []string{"restart", "shutdown"} {
			for _, seconds := range powerNotices {
				if text := texts.notice(action, seconds); strings.Contains(text, "%") || text == "" {
					t.Errorf("%s %s: %q", language, action, text)
				}
			}
		}
	}
	if text := viewerTextsFor("").notice("restart", 60); text != "The server will restart in a minute. Playback will be back shortly." {
		t.Errorf("default: %q", text)
	}
}
