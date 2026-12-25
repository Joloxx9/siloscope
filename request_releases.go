package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Streaming release dates for the Requests view. Silo knows only a film's
// main (usually cinema) date, so films come from Radarr, which has the
// digital release. A series' seasons come from Silo, which reads TMDB.

const (
	releaseTTL        = 12 * time.Hour
	releaseRetry      = time.Minute // after a failed lookup
	releaseCacheLimit = 2000
	releaseBatch      = 10 // titles per request from the view
	releaseTimeLimit  = 40 * time.Second
)

var (
	releaseTitle       = regexp.MustCompile(`^(movie|series):([1-9][0-9]{0,9})$`)
	errNoReleaseSource = errors.New("Radarr is not configured")
)

type seasonRelease struct {
	Season int    `json:"season"`
	Date   string `json:"date,omitempty"` // YYYY-MM-DD; empty when not announced
}

// titleRelease is one title's dates. State is "ok" (an empty date then means
// not announced), "no_source" (films without Radarr) or "failed".
type titleRelease struct {
	State   string          `json:"state"`
	Date    string          `json:"date,omitempty"`
	Seasons []seasonRelease `json:"seasons,omitempty"`
}

type releaseCache struct {
	mu        sync.Mutex
	titles    map[string]cachedRelease
	profile   string
	profileAt time.Time
}

type cachedRelease struct {
	value   titleRelease
	expires time.Time
}

func (a *application) requestReleasesJSON(w http.ResponseWriter, r *http.Request) {
	var titles []string
	for _, title := range strings.Split(r.URL.Query().Get("titles"), ",") {
		if !releaseTitle.MatchString(title) || len(titles) == releaseBatch {
			writeJSONError(w, http.StatusBadRequest, "Nieprawidłowa prośba")
			return
		}
		titles = append(titles, title)
	}
	allowSlow(w, releaseTimeLimit+5*time.Second)
	ctx, cancel := context.WithTimeout(r.Context(), releaseTimeLimit)
	defer cancel()
	result := make(map[string]titleRelease, len(titles))
	var mu sync.Mutex
	var group sync.WaitGroup
	slots := make(chan struct{}, 3)
	for _, title := range titles {
		group.Add(1)
		go func() {
			defer group.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			release := a.titleRelease(ctx, title)
			mu.Lock()
			defer mu.Unlock()
			result[title] = release
		}()
	}
	group.Wait()
	writeJSON(w, http.StatusOK, map[string]any{"titles": result})
}

func (a *application) titleRelease(ctx context.Context, title string) titleRelease {
	cache := &a.releases
	cache.mu.Lock()
	cached, ok := cache.titles[title]
	cache.mu.Unlock()
	if ok && time.Now().Before(cached.expires) {
		return cached.value
	}
	kind, id, _ := strings.Cut(title, ":")
	value, ttl := titleRelease{State: "ok"}, releaseTTL
	var err error
	if kind == "movie" {
		value.Date, err = a.movieDigitalRelease(ctx, id)
	} else {
		value.Seasons, err = a.seasonReleases(ctx, id)
	}
	switch {
	case errors.Is(err, errNoReleaseSource):
		return titleRelease{State: "no_source"}
	case err != nil:
		if ctx.Err() != nil {
			return titleRelease{State: "failed"} // the view left or time ran out
		}
		log.Printf("release date of %s: %v", title, err)
		value, ttl = titleRelease{State: "failed"}, releaseRetry
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.titles == nil || len(cache.titles) >= releaseCacheLimit {
		cache.titles = make(map[string]cachedRelease)
	}
	cache.titles[title] = cachedRelease{value, time.Now().Add(ttl)}
	return value
}

// calendarDay is the date part of a date or timestamp, or "" when it is not one.
func calendarDay(value string) string {
	if len(value) < len(time.DateOnly) {
		return ""
	}
	day, err := time.Parse(time.DateOnly, value[:len(time.DateOnly)])
	if err != nil || day.Year() < 1900 {
		return ""
	}
	return value[:len(time.DateOnly)]
}

func (a *application) movieDigitalRelease(ctx context.Context, tmdbID string) (string, error) {
	radarr := a.arr.clients["radarr"]
	if radarr == nil {
		return "", errNoReleaseSource
	}
	// The lookup answers for films Radarr does not hold as well.
	var movie struct {
		DigitalRelease string `json:"digitalRelease"`
	}
	status, err := radarr.request(ctx, http.MethodGet, "movie/lookup/tmdb", url.Values{"tmdbId": {tmdbID}}, nil, &movie)
	if status == http.StatusNotFound {
		return "", nil
	}
	return calendarDay(movie.DigitalRelease), err
}

func (a *application) seasonReleases(ctx context.Context, tmdbID string) ([]seasonRelease, error) {
	profile, err := a.releaseProfile(ctx)
	if err != nil {
		return nil, err
	}
	status, _, raw, err := a.siloAdmin(ctx, http.MethodGet, "/api/v2/requests/detail/series/"+tmdbID, http.Header{"X-Profile-Id": {profile}}, nil, maxResponseBytes)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return nil, nil
	}
	var detail struct {
		Seasons []struct {
			Number  int    `json:"season_number"`
			AirDate string `json:"air_date"`
		} `json:"seasons"`
	}
	if status != http.StatusOK || json.Unmarshal(raw, &detail) != nil {
		return nil, fmt.Errorf("Silo returned %d: %s", status, siloProblem(raw))
	}
	var seasons []seasonRelease
	for _, season := range detail.Seasons {
		seasons = append(seasons, seasonRelease{Season: season.Number, Date: calendarDay(season.AirDate)})
	}
	return seasons, nil
}

// releaseProfile is the main profile of the key's account: Silo answers title
// details only to a profile.
func (a *application) releaseProfile(ctx context.Context) (string, error) {
	cache := &a.releases
	cache.mu.Lock()
	profile, fresh := cache.profile, time.Since(cache.profileAt) < time.Hour
	cache.mu.Unlock()
	if profile != "" && fresh {
		return profile, nil
	}
	body, err := a.siloCollection(ctx, "/api/v2/profiles")
	if err != nil {
		return "", err
	}
	var profiles []struct {
		ID      string `json:"id"`
		Primary bool   `json:"is_primary"`
	}
	if err := json.Unmarshal(body, &profiles); err != nil {
		return "", err
	}
	if len(profiles) == 0 {
		return "", errors.New("the key's Silo account has no profile")
	}
	profile = profiles[0].ID
	for _, candidate := range profiles {
		if candidate.Primary {
			profile = candidate.ID
			break
		}
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.profile, cache.profileAt = profile, time.Now()
	return profile, nil
}
