package main

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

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
