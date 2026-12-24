package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The database holds API keys and the SMTP password, so only its owner may read it.
func TestOpenStoreRestrictsDatabaseFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "siloscope.db")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS permission_probe (id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode&0o077 != 0 {
			t.Errorf("%s has mode %o, want no group or other access", filepath.Base(name), mode)
		}
	}
}
