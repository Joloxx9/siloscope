package main

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Trickplay (seek-bar previews). Silo reports counts per library and files
// per item, but has no list of failing files. A first scan asks about every
// movie and series; later ones only about what is new, changed or failing.

const (
	trickplayLibrariesPath = "/api/v2/admin/trickplay/libraries"
	catalogItemsPath       = "/api/v2/admin/catalog/items"
)

type trickplayProblemFile struct {
	FileID        string `json:"file_id"`
	ItemID        string `json:"item_id,omitempty"` // the movie or episode holding the file, to regenerate just it
	Label         string `json:"label,omitempty"`
	Path          string `json:"path,omitempty"`
	State         string `json:"state"`
	Failures      int    `json:"failures"`
	LastError     string `json:"last_error,omitempty"`
	SidecarStatus string `json:"sidecar_status,omitempty"`
}

type trickplayProblemItem struct {
	ID    string                 `json:"id"`
	Type  string                 `json:"type"`
	Title string                 `json:"title"`
	Year  int                    `json:"year,omitempty"`
	Files []trickplayProblemFile `json:"files"`
}

type trickplayScanState struct {
	Running    bool                   `json:"running"`
	Checked    int                    `json:"checked"`
	Total      int                    `json:"total"`
	StartedAt  *time.Time             `json:"started_at,omitempty"`
	FinishedAt *time.Time             `json:"finished_at,omitempty"`
	Error      string                 `json:"error,omitempty"`
	Items      []trickplayProblemItem `json:"items"`
}

type trickplayScanner struct {
	mu    sync.Mutex
	state trickplayScanState
	memo  trickplayMemo
}

// trickplayMemo is what a scan remembers, so the next one asks Silo only
// about new, changed and failing items. It is kept in the database.
type trickplayMemo struct {
	Healthy    map[string]string      `json:"healthy"`   // movie or series ID -> fingerprint of its files, all with previews
	Unplaced   *int                   `json:"unplaced"`  // failures Silo counts that no item holds, as the last full scan left them
	Signature  string                 `json:"signature"` // Silo's failure counts at the last scan
	FinishedAt *time.Time             `json:"finished_at"`
	Items      []trickplayProblemItem `json:"items"`
}

const (
	trickplayMemoKey      = "trickplay_scan"
	trickplayScanWorkers  = 4
	trickplayScanInterval = 10 * time.Minute
)

func (s *trickplayScanner) snapshot() trickplayScanState {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.state
	state.Items = append([]trickplayProblemItem{}, s.state.Items...)
	return state
}

// begin claims the scan; false when one is already running.
func (s *trickplayScanner) begin() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Running {
		return false
	}
	now := time.Now()
	// The last results stay on show until their items are checked again.
	s.state = trickplayScanState{Running: true, StartedAt: &now, Items: s.state.Items}
	return true
}

func (a *application) loadTrickplayMemo() {
	if a.store == nil {
		return
	}
	var memo trickplayMemo
	if json.Unmarshal([]byte(a.store.getState(trickplayMemoKey)), &memo) != nil {
		return
	}
	a.trickplay.mu.Lock()
	defer a.trickplay.mu.Unlock()
	a.trickplay.memo = memo
	a.trickplay.state.FinishedAt = memo.FinishedAt
	a.trickplay.state.Items = memo.Items
}

// saveTrickplayMemo stores the memo. The caller holds the scanner's lock.
func (a *application) saveTrickplayMemo() {
	if a.store == nil {
		return
	}
	a.trickplay.memo.Items = a.trickplay.state.Items
	data, err := json.Marshal(a.trickplay.memo)
	if err == nil {
		err = a.store.setState(trickplayMemoKey, string(data))
	}
	if err != nil {
		log.Printf("save trickplay scan: %v", err)
	}
}

type trickplayLibrary struct {
	ID       string `json:"library_id"`
	Pending  int    `json:"pending"`
	Running  int    `json:"running"`
	Unusable int    `json:"unusable"`
}

func (a *application) trickplayLibraries(ctx context.Context) ([]trickplayLibrary, error) {
	status, _, body, err := a.subtitleRequest(ctx, http.MethodGet, trickplayLibrariesPath, nil, maxResponseBytes)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("Silo returned %d", status)
	}
	var result struct {
		Items []trickplayLibrary `json:"items"`
	}
	return result.Items, json.Unmarshal(body, &result)
}

// trickplaySignature changes when Silo counts different failures.
func trickplaySignature(libraries []trickplayLibrary) string {
	var parts []string
	for _, library := range libraries {
		parts = append(parts, fmt.Sprintf("%s:%d", library.ID, library.Unusable))
	}
	return strings.Join(parts, ",")
}

// runTrickplayWatch scans in the background whenever Silo's failure counts
// change, so the list is ready before anyone opens it.
func (a *application) runTrickplayWatch(ctx context.Context) {
	for delay := time.Minute; sleepContext(ctx, delay) == nil; delay = trickplayScanInterval {
		if a.trickplayScanDue(ctx) && a.trickplay.begin() {
			a.runTrickplayScan(ctx)
		}
	}
}

func (a *application) trickplayScanDue(ctx context.Context) bool {
	libraries, err := a.trickplayLibraries(ctx)
	if err != nil {
		return false // off, unsupported or no access: the tab says which
	}
	for _, library := range libraries {
		if library.Running > 0 {
			return false // counts are still moving
		}
	}
	a.trickplay.mu.Lock()
	defer a.trickplay.mu.Unlock()
	return a.trickplay.memo.FinishedAt == nil || a.trickplay.memo.Signature != trickplaySignature(libraries)
}

// trickplayJSON returns Silo's per-library counts and the last scan.
func (a *application) trickplayJSON(w http.ResponseWriter, r *http.Request) {
	status, _, body, err := a.subtitleRequest(r.Context(), http.MethodGet, trickplayLibrariesPath, nil, maxResponseBytes)
	response := struct {
		Libraries json.RawMessage    `json:"libraries,omitempty"`
		Error     string             `json:"error,omitempty"`
		Scan      trickplayScanState `json:"scan"`
	}{Scan: a.trickplay.snapshot()}
	switch {
	case err != nil:
		log.Printf("upstream trickplay: %v", err)
		response.Error = "Silo jest niedostępne"
	case status == http.StatusServiceUnavailable:
		response.Error = "Trickplay nie jest dostępny na tym serwerze Silo"
	case status == http.StatusForbidden || status == http.StatusUnauthorized:
		response.Error = "Klucz Siloscope nie ma dostępu do trickplay"
	case status != http.StatusOK || !json.Valid(body):
		log.Printf("upstream trickplay: Silo returned %d", status)
		response.Error = "Silo nie podało stanu trickplay"
	default:
		response.Libraries = body
	}
	writeJSON(w, http.StatusOK, response)
}

// startTrickplayScan looks for failing files in the background.
func (a *application) startTrickplayScan(w http.ResponseWriter, r *http.Request) {
	if !sameOriginSettingsRequest(r) {
		writeJSONError(w, http.StatusForbidden, "Wymagane żądanie z tej samej strony")
		return
	}
	if a.trickplay.begin() {
		go a.runTrickplayScan(context.Background())
	}
	writeJSON(w, http.StatusAccepted, a.trickplay.snapshot())
}

type trickplayCatalogVersion struct {
	FileID   string `json:"file_id"`
	FilePath string `json:"file_path"`
	FileSize int64  `json:"file_size"`
}

type trickplayCatalogItem struct {
	ContentID     string                    `json:"content_id"`
	Type          string                    `json:"type"`
	Title         string                    `json:"title"`
	Year          int                       `json:"year"`
	AddedAt       string                    `json:"added_at"`
	SeriesID      string                    `json:"series_id"`
	SeriesTitle   string                    `json:"series_title"`
	SeasonNumber  *int                      `json:"season_number"`
	EpisodeNumber *int                      `json:"episode_number"`
	Versions      []trickplayCatalogVersion `json:"versions"`
}

func (item trickplayCatalogItem) label() string {
	if item.Type != "episode" {
		return item.Title
	}
	label := item.SeriesTitle
	if item.SeasonNumber != nil && item.EpisodeNumber != nil {
		label += fmt.Sprintf(" S%02dE%02d", *item.SeasonNumber, *item.EpisodeNumber)
	}
	if item.Title != "" {
		label += " – " + item.Title
	}
	return strings.TrimSpace(label)
}

// trickplayParent is a movie or series to check, with its files.
type trickplayParent struct {
	item    trickplayCatalogItem
	files   []string // "id:size"
	addedAt string   // newest file's item
}

func (parent *trickplayParent) fingerprint() string {
	slices.Sort(parent.files)
	sum := fnv.New64a()
	for _, file := range slices.Compact(parent.files) {
		fmt.Fprintln(sum, file)
	}
	return strconv.FormatUint(sum.Sum64(), 36)
}

// runTrickplayScan finds the failing files. begin must have claimed the scan.
func (a *application) runTrickplayScan(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	scanner := a.trickplay
	fail := func(message string) {
		scanner.mu.Lock()
		defer scanner.mu.Unlock()
		scanner.state.Running = false
		scanner.state.FinishedAt = scanner.memo.FinishedAt
		scanner.state.Error = message
	}

	libraries, err := a.trickplayLibraries(ctx)
	if err != nil {
		log.Printf("trickplay scan: libraries: %v", err)
		fail("Silo nie podało stanu trickplay")
		return
	}
	unusable := 0
	for _, library := range libraries {
		unusable += library.Unusable
	}

	files, parents, message := a.trickplayCatalog(ctx, libraries)
	if message != "" {
		fail(message)
		return
	}

	// Items whose files all had previews last time and have not changed since
	// are left for later, and asked about only if failures are missing.
	scanner.mu.Lock()
	present := map[string]bool{}
	var first, settled []*trickplayParent
	for _, parent := range parents {
		present[parent.item.ContentID] = true
		if known, ok := scanner.memo.Healthy[parent.item.ContentID]; ok && known == parent.fingerprint() {
			settled = append(settled, parent)
		} else {
			first = append(first, parent)
		}
	}
	failing := map[string]bool{}
	kept := []trickplayProblemItem{}
	for _, item := range scanner.state.Items {
		if present[item.ID] {
			failing[item.ID] = true
			kept = append(kept, item)
		}
	}
	scanner.state.Items = kept
	scanner.state.Total = len(first)
	unplaced := scanner.memo.Unplaced
	scanner.mu.Unlock()
	// Known failures first, then the newest titles, where new ones usually are.
	slices.SortStableFunc(first, func(x, y *trickplayParent) int {
		if failing[x.item.ContentID] != failing[y.item.ContentID] {
			if failing[x.item.ContentID] {
				return -1
			}
			return 1
		}
		return strings.Compare(y.addedAt, x.addedAt)
	})

	healthy := map[string]string{}
	found := map[string]bool{} // unusable files; one file can hold several episodes
	failed := a.checkTrickplay(ctx, first, files, healthy, found)
	if len(settled) > 0 && (unplaced == nil || unusable-len(found) > *unplaced) {
		// Silo counts more failures than were found: one of the items that
		// were fine has failed since.
		scanner.mu.Lock()
		scanner.state.Total += len(settled)
		scanner.mu.Unlock()
		failed += a.checkTrickplay(ctx, settled, files, healthy, found)
		settled = nil
	}
	if ctx.Err() != nil {
		fail("Skanowanie trwało zbyt długo")
		return
	}
	if failed > 0 {
		log.Printf("trickplay scan: %d items could not be checked", failed)
		fail("Nie udało się sprawdzić wszystkich pozycji. Spróbuj ponownie.")
		return
	}

	scanner.mu.Lock()
	defer scanner.mu.Unlock()
	for _, parent := range settled {
		healthy[parent.item.ContentID] = parent.fingerprint()
	}
	now := time.Now()
	missing := unusable - len(found)
	scanner.memo = trickplayMemo{Healthy: healthy, Unplaced: &missing, Signature: trickplaySignature(libraries), FinishedAt: &now}
	scanner.state.Running = false
	scanner.state.FinishedAt = &now
	a.saveTrickplayMemo()
}

// trickplayCatalog walks the libraries that make previews: every file's name
// and path, and the movies and series to check. message is set on failure.
func (a *application) trickplayCatalog(ctx context.Context, libraries []trickplayLibrary) (map[string]trickplayProblemFile, map[string]*trickplayParent, string) {
	files := map[string]trickplayProblemFile{}
	parents := map[string]*trickplayParent{}
	parentOf := func(id string) *trickplayParent {
		if parents[id] == nil {
			parents[id] = &trickplayParent{}
		}
		return parents[id]
	}
	withPaths := true
	for _, library := range libraries {
		cursor := ""
		for {
			query := url.Values{"limit": {"200"}, "library_id": {library.ID}}
			if withPaths {
				query.Set("include_file_paths", "true")
			}
			if cursor != "" {
				query.Set("cursor", cursor)
			}
			status, _, body, err := a.subtitleRequest(ctx, http.MethodGet, catalogItemsPath+"?"+query.Encode(), nil, maxResponseBytes)
			if err == nil && withPaths && cursor == "" && (status == http.StatusForbidden || status == http.StatusBadRequest || status == http.StatusUnprocessableEntity) {
				withPaths = false // a scoped key may not read paths; names still work
				continue
			}
			if err != nil || status != http.StatusOK {
				log.Printf("trickplay scan: catalog page: status %d, %v", status, err)
				return nil, nil, "Nie udało się odczytać katalogu Silo"
			}
			var page struct {
				Items []trickplayCatalogItem `json:"items"`
				Page  *struct {
					NextCursor string `json:"next_cursor"`
					HasMore    bool   `json:"has_more"`
				} `json:"page"`
			}
			if err := json.Unmarshal(body, &page); err != nil {
				return nil, nil, "Silo zwróciło nieprawidłowy katalog"
			}
			for _, item := range page.Items {
				id := item.ContentID
				if item.Type == "episode" {
					id = item.SeriesID
				}
				if id == "" {
					continue
				}
				parent := parentOf(id)
				if item.Type != "episode" {
					parent.item = item
				}
				parent.addedAt = max(parent.addedAt, item.AddedAt)
				for _, version := range item.Versions {
					files[version.FileID] = trickplayProblemFile{ItemID: item.ContentID, Label: item.label(), Path: version.FilePath}
					parent.files = append(parent.files, fmt.Sprintf("%s:%d", version.FileID, version.FileSize))
				}
			}
			if page.Page == nil || !page.Page.HasMore || page.Page.NextCursor == "" {
				break
			}
			cursor = page.Page.NextCursor
		}
	}
	for id, parent := range parents {
		if parent.item.ContentID == "" {
			delete(parents, id) // an episode whose series is not listed
		}
	}
	return files, parents, ""
}

// checkTrickplay asks Silo about each item, a few at a time. It updates the
// shown problems as it goes, records the items that are fine and the unusable
// files, and returns how many items it could not read.
func (a *application) checkTrickplay(ctx context.Context, parents []*trickplayParent, files map[string]trickplayProblemFile, healthy map[string]string, found map[string]bool) int {
	scanner := a.trickplay
	work := make(chan *trickplayParent)
	failed := 0
	var group sync.WaitGroup
	for range trickplayScanWorkers {
		group.Add(1)
		go func() {
			defer group.Done()
			for parent := range work {
				id := parent.item.ContentID
				status, _, body, err := a.subtitleRequest(ctx, http.MethodGet, "/api/v2/admin/items/"+url.PathEscape(id)+"/trickplay", nil, maxResponseBytes)
				var result struct {
					Files []trickplayProblemFile `json:"files"`
				}
				ok := err == nil && (status == http.StatusNotFound || status == http.StatusOK && json.Unmarshal(body, &result) == nil)
				problem := trickplayProblemItem{ID: id, Type: parent.item.Type, Title: parent.item.Title, Year: parent.item.Year}
				settled := true
				scanner.mu.Lock()
				for _, file := range result.Files {
					if file.State == "unusable" {
						found[file.FileID] = true
					}
					if file.State != "ready" && file.State != "off" {
						settled = false
					}
					if file.State != "unusable" && file.Failures == 0 && file.LastError == "" &&
						file.SidecarStatus != "sidecar_stale" && file.SidecarStatus != "sidecar_invalid" {
						continue
					}
					if known, ok := files[file.FileID]; ok {
						file.ItemID, file.Label, file.Path = known.ItemID, known.Label, known.Path
					}
					problem.Files = append(problem.Files, file)
				}
				if ok {
					scanner.state.Items = slices.DeleteFunc(scanner.state.Items, func(item trickplayProblemItem) bool { return item.ID == id })
					if len(problem.Files) > 0 {
						scanner.state.Items = append(scanner.state.Items, problem)
						slices.SortFunc(scanner.state.Items, func(x, y trickplayProblemItem) int {
							return strings.Compare(x.Title+x.ID, y.Title+y.ID)
						})
					} else if settled {
						healthy[id] = parent.fingerprint()
					}
				} else {
					failed++
				}
				scanner.state.Checked++
				scanner.mu.Unlock()
			}
		}()
	}
	for _, parent := range parents {
		if ctx.Err() != nil {
			break
		}
		work <- parent
	}
	close(work)
	group.Wait()
	return failed
}

// regenerateTrickplay queues an item's previews ahead of the backlog.
func (a *application) regenerateTrickplay(w http.ResponseWriter, r *http.Request) {
	if !sameOriginSettingsRequest(r) {
		writeJSONError(w, http.StatusForbidden, "Wymagane żądanie z tej samej strony")
		return
	}
	id := r.PathValue("id")
	if !diagnosticID.MatchString(id) {
		writeJSONError(w, http.StatusBadRequest, "Nieprawidłowa pozycja")
		return
	}
	status, _, body, err := a.subtitleRequest(r.Context(), http.MethodPost, "/api/v2/admin/items/"+url.PathEscape(id)+"/trickplay/regenerate", nil, maxResponseBytes)
	switch {
	case err != nil:
		log.Printf("regenerate trickplay %s: %v", id, err)
		writeJSONError(w, http.StatusBadGateway, "Silo jest niedostępne")
	case status == http.StatusAccepted || status == http.StatusOK:
		var result struct {
			Requeued int `json:"requeued"`
		}
		_ = json.Unmarshal(body, &result)
		if result.Requeued == 0 {
			writeJSONError(w, http.StatusConflict, "Silo nie dodało pliku do kolejki. Albo właśnie go generuje, albo nie potrafi go odczytać: przeskanuj bibliotekę w Silo lub podmień plik.")
			return
		}
		// The files are queued again, so drop them from the problem list.
		a.trickplay.mu.Lock()
		items := []trickplayProblemItem{}
		for _, item := range a.trickplay.state.Items {
			if item.ID == id {
				continue
			}
			files := make([]trickplayProblemFile, 0, len(item.Files))
			for _, file := range item.Files {
				if file.ItemID != id {
					files = append(files, file)
				}
			}
			if len(files) > 0 {
				item.Files = files
				items = append(items, item)
			}
		}
		a.trickplay.state.Items = items
		a.trickplay.memo.Signature = "" // check how it went once Silo is done
		a.saveTrickplayMemo()
		a.trickplay.mu.Unlock()
		writeJSON(w, http.StatusAccepted, result)
	case status == http.StatusNotFound:
		writeJSONError(w, http.StatusNotFound, "Nie znaleziono plików tej pozycji")
	case status == http.StatusConflict:
		writeJSONError(w, http.StatusConflict, "Biblioteka tej pozycji nie generuje trickplay")
	default:
		log.Printf("regenerate trickplay %s: Silo returned %d", id, status)
		writeJSONError(w, http.StatusBadGateway, "Silo nie przyjęło ponownego generowania")
	}
}
