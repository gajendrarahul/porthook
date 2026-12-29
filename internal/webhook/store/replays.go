package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gajendrarahul/porthook/internal/webhook"
)

// maxAttempts is how many replays of one request are remembered.
const maxAttempts = 100

// RecordAttempt saves the outcome of a replay. It returns webhook.ErrNotFound
// if the request has been deleted.
func (s *Store) RecordAttempt(ctx context.Context, a webhook.Attempt) error {
	overridden, err := marshal(a.Overridden)
	if err != nil {
		return err
	}
	header, err := marshal(a.Header)
	if err != nil {
		return err
	}
	body := a.Body
	if body == nil {
		body = []byte{} // NULL is not allowed
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM requests WHERE id = ?)", a.RequestID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("%w has the ID %q", webhook.ErrNotFound, a.RequestID)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO replays
			(id, request_id, started_at, duration, url, signature, overridden_headers, status, error, truncated, headers, body)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.ID, a.RequestID, a.StartedAt.UnixNano(), int64(a.Duration), a.URL, string(a.Signature), overridden, a.Status, a.Error,
			a.Truncated, header, body); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM replays WHERE rowid IN
			(SELECT rowid FROM replays WHERE request_id = ? ORDER BY started_at DESC, rowid DESC LIMIT -1 OFFSET ?)`, a.RequestID, maxAttempts)
		return err
	})
	if err != nil {
		return fmt.Errorf("save replay: %w", err)
	}
	return nil
}

// Attempts returns the replays of a request, newest first. It needs the full
// ID.
func (s *Store) Attempts(ctx context.Context, requestID string) ([]webhook.Attempt, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, request_id, started_at, duration, url, signature, overridden_headers, status, error, truncated, headers, body
		FROM replays WHERE request_id = ? ORDER BY started_at DESC, rowid DESC`, requestID)
	if err != nil {
		return nil, fmt.Errorf("list replays: %w", err)
	}
	defer rows.Close()
	var out []webhook.Attempt
	for rows.Next() {
		var a webhook.Attempt
		var started int64
		var overridden, header string
		if err := rows.Scan(&a.ID, &a.RequestID, &started, &a.Duration, &a.URL, &a.Signature, &overridden, &a.Status, &a.Error,
			&a.Truncated, &header, &a.Body); err != nil {
			return nil, fmt.Errorf("list replays: %w", err)
		}
		a.StartedAt = time.Unix(0, started)
		a.Header = http.Header{}
		if err := errors.Join(json.Unmarshal([]byte(overridden), &a.Overridden), json.Unmarshal([]byte(header), &a.Header)); err != nil {
			return nil, fmt.Errorf("list replays: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list replays: %w", err)
	}
	return out, nil
}
