package main

import (
	"context"
	"database/sql"
	"net/mail"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreBroadcastLifecycle(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db", "siloscope.db")
	s, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.createBroadcast(ctx, "email", "Przerwa", "Serwer będzie wyłączony", []broadcastRecipient{
		{Target: "a@example.com", Label: "a"}, {Target: "b@example.com", Label: "b"}, {Target: "c@example.com", Label: "c"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.updateRecipient(ctx, id, 0, "sent", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.updateRecipient(ctx, id, 1, "failed", "rejected"); err != nil {
		t.Fatal(err)
	}
	s.db.Close()

	// Reopening runs no migration twice and fails what a crash left pending.
	s, err = openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.recoverBroadcasts(ctx); err != nil {
		t.Fatal(err)
	}
	record, err := s.getBroadcast(ctx, id)
	if err != nil || record == nil {
		t.Fatalf("getBroadcast = %v, %v", record, err)
	}
	if record.Sent != 1 || record.Failed != 2 || record.Pending != 0 || record.FinishedAt == nil || len(record.Recipients) != 3 || record.Recipients[1].Error != "rejected" {
		t.Fatalf("unexpected record %+v", record)
	}
	list, err := s.listBroadcasts(ctx, 10)
	if err != nil || len(list) != 1 || list[0].Body != "Serwer będzie wyłączony" {
		t.Fatalf("listBroadcasts = %+v, %v", list, err)
	}
}

func TestBuildMessageEncodesSubjectAndStripsHeaderBreaks(t *testing.T) {
	message := string(buildMessage(mail.Address{Name: "Silo", Address: "silo@example.com"}, mail.Address{Address: "a@example.com"}, "Przerwa świąteczna\r\nBcc: x@example.com", "Linia 1\nLinia 2"))
	header, body, _ := strings.Cut(message, "\r\n\r\n")
	if strings.Contains(header, "\r\nBcc:") || !strings.Contains(header, "Subject: =?utf-8?q?") {
		t.Fatalf("unsafe or unencoded header:\n%s", header)
	}
	if body != "Linia 1\r\nLinia 2\r\n" {
		t.Fatalf("body = %q", body)
	}
}

// A database file from before the merge held only broadcasts, settings and
// resource history under its own version table. Opening it keeps that data.
func TestStoreKeepsDataFromTheEarlierBroadcastDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "siloscope.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`CREATE TABLE schema_version (version INTEGER NOT NULL);
		INSERT INTO schema_version VALUES (2);
		CREATE TABLE broadcasts (id INTEGER PRIMARY KEY AUTOINCREMENT, kind TEXT NOT NULL CHECK (kind IN ('screen', 'email')),
			title TEXT NOT NULL DEFAULT '', body TEXT NOT NULL, created_at INTEGER NOT NULL, finished_at INTEGER);
		CREATE TABLE broadcast_recipients (broadcast_id INTEGER NOT NULL REFERENCES broadcasts(id) ON DELETE CASCADE,
			position INTEGER NOT NULL, target TEXT NOT NULL, label TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL CHECK (status IN ('pending', 'sent', 'failed')), error TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL, PRIMARY KEY (broadcast_id, position));
		CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at INTEGER NOT NULL);
		CREATE TABLE metric_samples (source TEXT NOT NULL, resolution INTEGER NOT NULL CHECK (resolution IN (60, 3600)),
			t INTEGER NOT NULL, cpu_pct REAL, mem_pct REAL, net_rx_bps REAL, net_tx_bps REAL, gpu_pct REAL, jobs REAL,
			egress_kbps REAL, healthy REAL, samples INTEGER NOT NULL, PRIMARY KEY (source, resolution, t)) WITHOUT ROWID;
		INSERT INTO broadcasts (kind, title, body, created_at, finished_at) VALUES ('screen', '', 'Restart at 22:00', 1, 2);
		INSERT INTO metric_samples (source, resolution, t, cpu_pct, samples) VALUES ('host', 60, 60000, 12.5, 12);`); err != nil {
		t.Fatal(err)
	}
	old.Close()

	s, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	records, err := s.listBroadcasts(context.Background(), 10)
	if err != nil || len(records) != 1 || records[0].Body != "Restart at 22:00" {
		t.Fatalf("earlier broadcasts were not kept: %+v, %v", records, err)
	}
	var samples, versionTables int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM metric_samples`).Scan(&samples); err != nil || samples != 1 {
		t.Fatalf("earlier resource history was not kept: %d, %v", samples, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'schema_version'`).Scan(&versionTables); err != nil || versionTables != 0 {
		t.Fatalf("the old version table remains: %d, %v", versionTables, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM plays`).Scan(&samples); err != nil {
		t.Fatalf("playback tables were not created: %v", err)
	}
}
