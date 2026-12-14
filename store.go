package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// store is Siloscope's own SQLite database. Silo keeps playback history and
// statistics itself, so this holds only what Siloscope creates: sent
// broadcasts, settings and the resource history Silo does not keep.
type store struct {
	db *sql.DB
}

// Migrations run in order; a database records how many it has applied.
// Append new steps, never edit or reorder applied ones.
var storeMigrations = []string{
	`CREATE TABLE broadcasts (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		kind TEXT NOT NULL CHECK (kind IN ('screen', 'email')),
		title TEXT NOT NULL DEFAULT '',
		body TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		finished_at INTEGER
	);
	CREATE TABLE broadcast_recipients (
		broadcast_id INTEGER NOT NULL REFERENCES broadcasts(id) ON DELETE CASCADE,
		position INTEGER NOT NULL,
		target TEXT NOT NULL,
		label TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL CHECK (status IN ('pending', 'sent', 'failed')),
		error TEXT NOT NULL DEFAULT '',
		updated_at INTEGER NOT NULL,
		PRIMARY KEY (broadcast_id, position)
	);
	CREATE INDEX broadcasts_created_at ON broadcasts(created_at DESC);
	CREATE TABLE settings (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL,
		updated_at INTEGER NOT NULL
	);`,
	`CREATE TABLE metric_samples (
		source TEXT NOT NULL,
		resolution INTEGER NOT NULL CHECK (resolution IN (60, 3600)),
		t INTEGER NOT NULL,
		cpu_pct REAL,
		mem_pct REAL,
		net_rx_bps REAL,
		net_tx_bps REAL,
		gpu_pct REAL,
		jobs REAL,
		egress_kbps REAL,
		healthy REAL,
		samples INTEGER NOT NULL,
		PRIMARY KEY (source, resolution, t)
	) WITHOUT ROWID;`,
}

func openStore(path string) (*store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &store{db: db}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("prepare schema version: %w", err)
	}
	var version int
	err := s.db.QueryRowContext(ctx, `SELECT version FROM schema_version`).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO schema_version (version) VALUES (0)`); err != nil {
			return fmt.Errorf("initialize schema version: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version > len(storeMigrations) {
		return fmt.Errorf("database schema %d is newer than this Siloscope (%d)", version, len(storeMigrations))
	}
	for index := version; index < len(storeMigrations); index++ {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, storeMigrations[index]); err != nil {
			tx.Rollback()
			return fmt.Errorf("apply database migration %d: %w", index+1, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE schema_version SET version = ?`, index+1); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

type broadcastRecipient struct {
	Target string `json:"-"`
	Label  string `json:"label"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

type broadcastRecord struct {
	ID         int64                `json:"id"`
	Kind       string               `json:"kind"`
	Title      string               `json:"title"`
	Body       string               `json:"body"`
	CreatedAt  time.Time            `json:"created_at"`
	FinishedAt *time.Time           `json:"finished_at,omitempty"`
	Sent       int                  `json:"sent"`
	Failed     int                  `json:"failed"`
	Pending    int                  `json:"pending"`
	Recipients []broadcastRecipient `json:"recipients,omitempty"`
}

func (s *store) createBroadcast(ctx context.Context, kind, title, body string, recipients []broadcastRecipient) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	result, err := tx.ExecContext(ctx, `INSERT INTO broadcasts (kind, title, body, created_at) VALUES (?, ?, ?, ?)`, kind, title, body, now)
	if err != nil {
		return 0, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, err
	}
	for position, recipient := range recipients {
		if _, err := tx.ExecContext(ctx, `INSERT INTO broadcast_recipients (broadcast_id, position, target, label, status, updated_at) VALUES (?, ?, ?, ?, 'pending', ?)`,
			id, position, recipient.Target, recipient.Label, now); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

func (s *store) updateRecipient(ctx context.Context, id int64, position int, status, message string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE broadcast_recipients SET status = ?, error = ?, updated_at = ? WHERE broadcast_id = ? AND position = ?`,
		status, message, time.Now().UnixMilli(), id, position)
	return err
}

func (s *store) finishBroadcast(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE broadcasts SET finished_at = ? WHERE id = ?`, time.Now().UnixMilli(), id)
	return err
}

// recoverBroadcasts marks work a previous process left unfinished as failed,
// so a restart never resends or leaves a broadcast pending forever.
func (s *store) recoverBroadcasts(ctx context.Context) error {
	now := time.Now().UnixMilli()
	if _, err := s.db.ExecContext(ctx, `UPDATE broadcast_recipients SET status = 'failed', error = 'Siloscope restarted before sending', updated_at = ? WHERE status = 'pending'`, now); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE broadcasts SET finished_at = ? WHERE finished_at IS NULL`, now)
	return err
}

func (s *store) listBroadcasts(ctx context.Context, limit int) ([]broadcastRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT b.id, b.kind, b.title, b.body, b.created_at, b.finished_at,
		COALESCE(SUM(r.status = 'sent'), 0), COALESCE(SUM(r.status = 'failed'), 0), COALESCE(SUM(r.status = 'pending'), 0)
		FROM broadcasts b LEFT JOIN broadcast_recipients r ON r.broadcast_id = b.id
		GROUP BY b.id ORDER BY b.created_at DESC, b.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := make([]broadcastRecord, 0)
	for rows.Next() {
		var record broadcastRecord
		var created int64
		var finished sql.NullInt64
		if err := rows.Scan(&record.ID, &record.Kind, &record.Title, &record.Body, &created, &finished, &record.Sent, &record.Failed, &record.Pending); err != nil {
			return nil, err
		}
		record.CreatedAt = time.UnixMilli(created).UTC()
		if finished.Valid {
			at := time.UnixMilli(finished.Int64).UTC()
			record.FinishedAt = &at
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

func (s *store) getBroadcast(ctx context.Context, id int64) (*broadcastRecord, error) {
	records, err := s.queryBroadcast(ctx, id)
	if err != nil || records == nil {
		return records, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT label, status, error FROM broadcast_recipients WHERE broadcast_id = ? ORDER BY position`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records.Recipients = make([]broadcastRecipient, 0)
	for rows.Next() {
		var recipient broadcastRecipient
		if err := rows.Scan(&recipient.Label, &recipient.Status, &recipient.Error); err != nil {
			return nil, err
		}
		records.Recipients = append(records.Recipients, recipient)
	}
	return records, rows.Err()
}

func (s *store) queryBroadcast(ctx context.Context, id int64) (*broadcastRecord, error) {
	var record broadcastRecord
	var created int64
	var finished sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT b.id, b.kind, b.title, b.body, b.created_at, b.finished_at,
		COALESCE(SUM(r.status = 'sent'), 0), COALESCE(SUM(r.status = 'failed'), 0), COALESCE(SUM(r.status = 'pending'), 0)
		FROM broadcasts b LEFT JOIN broadcast_recipients r ON r.broadcast_id = b.id
		WHERE b.id = ? GROUP BY b.id`, id).Scan(&record.ID, &record.Kind, &record.Title, &record.Body, &created, &finished, &record.Sent, &record.Failed, &record.Pending)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	record.CreatedAt = time.UnixMilli(created).UTC()
	if finished.Valid {
		at := time.UnixMilli(finished.Int64).UTC()
		record.FinishedAt = &at
	}
	return &record, nil
}
