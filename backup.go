package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// Settings "Kopia zapasowa": download a copy of the database, or replace the
// database with such a copy. Temporary files live next to the database: the
// container's /tmp is a tiny in-memory disk.

const (
	maxBackupBytes  = 2 << 30
	backupTimeLimit = 30 * time.Minute
	restoreSuffix   = ".restore"        // checked and waiting for the restart
	replacedSuffix  = ".before-restore" // the database a restore replaced
)

var databaseFileSuffixes = []string{"", "-wal", "-shm"}

var errNotABackup = errors.New("To nie jest kopia zapasowa Siloscope")

type backupState struct {
	mu sync.Mutex // one backup or restore at a time
}

func removeDatabaseFiles(path string) {
	for _, suffix := range databaseFileSuffixes {
		_ = os.Remove(path + suffix)
	}
}

// newBackupFile creates an empty file only its owner can read.
func newBackupFile(database string) (*os.File, error) {
	return os.CreateTemp(filepath.Dir(database), filepath.Base(database)+".tmp-*")
}

// backup writes a consistent copy of the database and returns its path. It
// reads through its own connection, so the app keeps working meanwhile.
func (s *store) backup(ctx context.Context) (path string, err error) {
	file, err := newBackupFile(s.path)
	if err != nil {
		return "", err
	}
	path = file.Name()
	file.Close()
	defer func() {
		if err != nil {
			removeDatabaseFiles(path)
		}
	}()
	source, err := sql.Open("sqlite", "file:"+s.path+"?_pragma=busy_timeout(5000)&_pragma=cache_size(-2000)")
	if err != nil {
		return "", err
	}
	defer source.Close()
	source.SetMaxOpenConns(1)
	if _, err = source.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		return "", err
	}
	return path, forgetSessions(ctx, path)
}

// forgetSessions removes sign-ins from a copy, so that nobody can use one from
// an old file and a restore does not bring ended ones back.
func forgetSessions(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=secure_delete(1)&_pragma=cache_size(-2000)")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, `DELETE FROM auth_sessions`)
	return err
}

// checkBackup makes sure an uploaded file is an intact Siloscope database that
// this version can open, and brings its schema up to date.
func checkBackup(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=cache_size(-2000)")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var tables, version int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name IN ('plays', 'people', 'schema_migrations')`).Scan(&tables); err != nil || tables != 3 {
		return errNotABackup
	}
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version); err != nil || version < 1 {
		return errNotABackup
	}
	if version > len(migrations) {
		return errors.New("Kopia pochodzi z nowszej wersji Siloscope. Najpierw zaktualizuj Siloscope.")
	}
	var result string
	if err := db.QueryRowContext(ctx, `PRAGMA quick_check(1)`).Scan(&result); err != nil || result != "ok" {
		return errors.New("Plik kopii jest uszkodzony")
	}
	db.Close()

	migrated, err := openStore(path)
	if err != nil {
		log.Printf("restore: open the uploaded database: %v", err)
		return errNotABackup
	}
	if err := migrated.close(); err != nil {
		return err
	}
	return forgetSessions(ctx, path)
}

// applyPendingRestore puts a restored database in place before the database is
// opened. The replaced one stays next to it.
func applyPendingRestore(path string) error {
	pending := path + restoreSuffix
	if leftovers, err := filepath.Glob(path + ".tmp-*"); err == nil {
		for _, leftover := range leftovers {
			_ = os.Remove(leftover)
		}
	}
	if _, err := os.Stat(pending); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	// Without a main file an earlier attempt already moved it aside.
	if _, err := os.Stat(path); err == nil {
		removeDatabaseFiles(path + replacedSuffix)
	}
	for _, suffix := range databaseFileSuffixes {
		if err := os.Rename(path+suffix, path+replacedSuffix+suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := os.Rename(pending, path); err != nil {
		return err
	}
	log.Printf("database restored from a backup; the previous one is %s", path+replacedSuffix)
	return nil
}

// allowBackup refuses requests that may not touch the whole database. A backup
// holds every saved key, so it needs somebody signed in.
func (a *application) allowBackup(w http.ResponseWriter, r *http.Request) bool {
	switch {
	case r.Header.Get("X-Siloscope-Settings") != "1":
		writeJSONError(w, http.StatusForbidden, "Wymagane żądanie z tej samej strony")
	case !a.auth.enabled:
		writeJSONError(w, http.StatusForbidden, "Kopia zapasowa wymaga włączonego logowania, bo zawiera zapisane klucze")
	case a.store == nil:
		writeJSONError(w, http.StatusConflict, "Siloscope działa bez bazy danych")
	case !a.backups.mu.TryLock():
		writeJSONError(w, http.StatusConflict, "Trwa już tworzenie lub przywracanie kopii")
	default:
		return true
	}
	return false
}

func (a *application) downloadBackup(w http.ResponseWriter, r *http.Request) {
	if !a.allowBackup(w, r) {
		return
	}
	defer a.backups.mu.Unlock()
	allowSlow(w, backupTimeLimit)
	path, err := a.store.backup(r.Context())
	if err != nil {
		log.Printf("backup: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "Nie udało się utworzyć kopii. Sprawdź wolne miejsce i log kontenera.")
		return
	}
	defer removeDatabaseFiles(path)
	file, err := os.Open(path)
	if err != nil {
		log.Printf("backup: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "Nie udało się utworzyć kopii. Sprawdź wolne miejsce i log kontenera.")
		return
	}
	defer file.Close()
	if info, err := file.Stat(); err == nil {
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/vnd.sqlite3")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="siloscope-%s.db"`, time.Now().Format("2006-01-02")))
	_, _ = io.Copy(w, file)
}

// stageRestore checks an uploaded copy and leaves it for the next start.
func (s *store) stageRestore(ctx context.Context, upload io.Reader) error {
	file, err := newBackupFile(s.path)
	if err != nil {
		return err
	}
	path := file.Name()
	defer removeDatabaseFiles(path) // nothing is left there after the rename
	_, err = io.Copy(file, upload)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errUpload, err)
	}
	if err := checkBackup(ctx, path); err != nil {
		return err
	}
	return os.Rename(path, s.path+restoreSuffix)
}

var errUpload = errors.New("upload")

func (a *application) restoreBackup(w http.ResponseWriter, r *http.Request) {
	if !a.allowBackup(w, r) {
		return
	}
	allowSlow(w, backupTimeLimit)
	err := a.store.stageRestore(r.Context(), http.MaxBytesReader(w, r.Body, maxBackupBytes))
	if err != nil {
		a.backups.mu.Unlock()
		log.Printf("restore: %v", err)
		var tooLarge *http.MaxBytesError
		switch {
		case errors.As(err, &tooLarge):
			writeJSONError(w, http.StatusRequestEntityTooLarge, "Plik kopii jest za duży")
		case errors.Is(err, errUpload):
			writeJSONError(w, http.StatusInternalServerError, "Nie udało się zapisać pliku. Sprawdź wolne miejsce i log kontenera.")
		default:
			writeJSONError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	// The lock stays held: the process is about to be replaced.
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "restarting"})
	a.restartForRestore()
}

func (a *application) restartForRestore() {
	if a.connections == nil {
		return // tests
	}
	a.connections.restart(func() { _ = a.store.close() })
}
