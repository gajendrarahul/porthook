// Package store keeps captured requests in a SQLite database.
package store

import (
	"bytes"
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"modernc.org/sqlite" // also registers the "sqlite" driver
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/gajendrarahul/porthook/internal/webhook"
)

// ErrNoDatabase means that nothing has ever been captured.
var ErrNoDatabase = errors.New("no webhook database")

// ErrNewer means that a later version of Porthook wrote the database.
var ErrNewer = errors.New("the webhook database was created by a newer version of porthook")

const (
	busyTimeout = 5 * time.Second
	busyRetry   = 10 * time.Millisecond
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Retention limits what is kept. Zero fields mean no limit.
type Retention struct {
	MaxAge       time.Duration
	MaxRequests  int
	MaxTotalSize int64 // of bodies
}

// Store is safe for concurrent use, including by several processes.
type Store struct {
	db        *sql.DB
	retention Retention
}

// Create opens the database, creating it if needed. Only the current user can
// read it.
func Create(ctx context.Context, path string, r Retention) (*Store, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	// Tighten permissions in case the directory or file already existed.
	// SQLite gives its extra files the same mode as the main one.
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("protect data directory: %w", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create webhook database: %w", err)
	}
	if err := errors.Join(f.Chmod(0o600), f.Close()); err != nil {
		return nil, fmt.Errorf("protect webhook database: %w", err)
	}
	return open(ctx, path, r)
}

// Open opens an existing database, or returns ErrNoDatabase.
func Open(ctx context.Context, path string) (*Store, error) {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoDatabase
	} else if err != nil {
		return nil, fmt.Errorf("open webhook database: %w", err)
	}
	return open(ctx, path, Retention{})
}

func open(ctx context.Context, path string, r Retention) (*Store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("open webhook database: %w", err)
	}
	dsn := url.URL{Scheme: "file", Path: uriPath(filepath.ToSlash(abs)), RawQuery: url.Values{
		"_busy_timeout": {strconv.FormatInt(busyTimeout.Milliseconds(), 10)},
		"_journal_mode": {"WAL"},  // readers do not block the listener
		"_synchronous":  {"FULL"}, // a sender does not retry after a 200
		"_foreign_keys": {"on"},
		"_pragma":       {"secure_delete(1)"},
		"_txlock":       {"immediate"},
	}.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("open webhook database: %w", err)
	}
	db.SetMaxOpenConns(1) // SQLite allows one writer; queue here, not in SQLite
	s := &Store{db, r}
	if err := s.prepare(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("prepare webhook database: %w", err)
	}
	return s, nil
}

// uriPath makes "C:/x" into "/C:/x". Otherwise "C:" would be read as the name
// of another machine.
func uriPath(path string) string {
	if !strings.HasPrefix(path, "/") {
		return "/" + path
	}
	return path
}

// Close releases the database.
func (s *Store) Close() error { return s.db.Close() }

// prepare makes the first connection and brings the schema up to date.
//
// Switching a new database to WAL mode needs an exclusive lock. If another
// process is doing the same, SQLite fails at once instead of waiting for
// _busy_timeout, so wait here.
func (s *Store) prepare(ctx context.Context) error {
	deadline := time.Now().Add(busyTimeout)
	for {
		err := s.migrate(ctx)
		var serr *sqlite.Error
		if !errors.As(err, &serr) || serr.Code()&0xff != sqlite3.SQLITE_BUSY || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(busyRetry):
		}
	}
}

// migrate runs the numbered files that the database has not had yet.
func (s *Store) migrate(ctx context.Context) error {
	files, err := fs.Glob(migrationFiles, "migrations/*.sql") // sorted by name
	if err != nil {
		return err
	}
	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version == len(files) {
		return nil
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		// Another process may have migrated while this one waited.
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		if version > len(files) {
			return ErrNewer
		}
		for _, name := range files[version:] {
			script, err := migrationFiles.ReadFile(name)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, string(script)); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		_, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", len(files)))
		return err
	})
}

func (s *Store) tx(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := f(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// Record saves a request and applies the retention limits. When it returns
// nil, the request is on disk.
func (s *Store) Record(ctx context.Context, r webhook.Request) error {
	header, err := marshal(r.Header)
	if err != nil {
		return err
	}
	dropped, err := marshal(r.DroppedHeaders)
	if err != nil {
		return err
	}
	body := r.Body
	if body == nil {
		body = []byte{} // NULL is not allowed
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO requests
			(id, received_at, size, method, host, target, content_type, proto, remote_addr, headers, dropped_headers, body)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.ID, r.ReceivedAt.UnixNano(), len(body), r.Method, r.Host, r.Target, r.ContentType, r.Proto, r.RemoteAddr, header, dropped, body)
		if err != nil {
			return err
		}
		return s.expire(ctx, tx, r.ID)
	})
	if err != nil {
		return fmt.Errorf("save request: %w", err)
	}
	return nil
}

// Expire applies the retention limits now.
func (s *Store) Expire(ctx context.Context) error {
	if err := s.tx(ctx, func(tx *sql.Tx) error { return s.expire(ctx, tx, "") }); err != nil {
		return fmt.Errorf("remove old requests: %w", err)
	}
	return nil
}

// expire removes the oldest requests beyond the limits, but never keep: its
// sender is about to be told that it was saved.
func (s *Store) expire(ctx context.Context, tx *sql.Tx, keep string) error {
	if s.retention.MaxAge > 0 {
		oldest := time.Now().Add(-s.retention.MaxAge).UnixNano()
		if _, err := tx.ExecContext(ctx, "DELETE FROM requests WHERE received_at < ? AND id <> ?", oldest, keep); err != nil {
			return err
		}
	}
	if s.retention.MaxRequests > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM requests WHERE id <> ? AND rowid IN
			(SELECT rowid FROM requests ORDER BY received_at DESC, rowid DESC LIMIT -1 OFFSET ?)`, keep, s.retention.MaxRequests); err != nil {
			return err
		}
	}
	if s.retention.MaxTotalSize > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM requests WHERE id <> ? AND rowid IN
			(SELECT rowid FROM (SELECT rowid, sum(size) OVER (ORDER BY received_at DESC, rowid DESC) AS total FROM requests)
			WHERE total > ?)`, keep, s.retention.MaxTotalSize); err != nil {
			return err
		}
	}
	return nil
}

// Filter selects requests to list. Zero fields are ignored.
type Filter struct {
	Method string
	Path   string // part of the path or query
	Since  time.Time
	Search string // text anywhere in the path, headers or body
	Limit  int
}

const summaryColumns = "id, received_at, size, method, host, target, content_type"

func summaryFields(s *webhook.Summary, received *int64) []any {
	return []any{&s.ID, received, &s.Size, &s.Method, &s.Host, &s.Target, &s.ContentType}
}

// List returns matching requests, newest first.
func (s *Store) List(ctx context.Context, f Filter) ([]webhook.Summary, error) {
	query, args := "SELECT "+summaryColumns+" FROM requests WHERE 1", []any{}
	where := func(cond string, values ...any) {
		query += " AND " + cond
		args = append(args, values...)
	}
	if f.Method != "" {
		where("method = ?", strings.ToUpper(f.Method))
	}
	if f.Path != "" {
		where("instr(target, ?) > 0", f.Path)
	}
	if !f.Since.IsZero() {
		where("received_at >= ?", f.Since.UnixNano())
	}
	if f.Search != "" {
		// Headers are stored as JSON, so look for the text as JSON writes it.
		quoted, err := marshal(f.Search)
		if err != nil {
			return nil, err
		}
		where("(instr(target, ?) > 0 OR instr(headers, ?) > 0 OR instr(body, ?) > 0)",
			f.Search, quoted[1:len(quoted)-1], []byte(f.Search))
	}
	query += " ORDER BY received_at DESC, rowid DESC"
	if f.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, f.Limit)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list requests: %w", err)
	}
	defer rows.Close()
	var out []webhook.Summary
	for rows.Next() {
		var r webhook.Summary
		var received int64
		if err := rows.Scan(summaryFields(&r, &received)...); err != nil {
			return nil, fmt.Errorf("list requests: %w", err)
		}
		r.ReceivedAt = time.Unix(0, received)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list requests: %w", err)
	}
	return out, nil
}

// Resolve completes an ID from its first characters.
func (s *Store) Resolve(ctx context.Context, prefix string) (string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM requests WHERE substr(id, 1, ?) = ? LIMIT 2", len(prefix), strings.ToLower(prefix))
	if err != nil {
		return "", fmt.Errorf("find request: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return "", fmt.Errorf("find request: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("find request: %w", err)
	}
	switch {
	case len(ids) == 0 || prefix == "":
		return "", fmt.Errorf("%w has the ID %q", webhook.ErrNotFound, prefix)
	case len(ids) > 1:
		return "", fmt.Errorf("%w has an ID starting with %q; use more characters", webhook.ErrAmbiguous, prefix)
	}
	return ids[0], nil
}

// Get returns one request. The ID may be shortened.
func (s *Store) Get(ctx context.Context, prefix string) (webhook.Request, error) {
	id, err := s.Resolve(ctx, prefix)
	if err != nil {
		return webhook.Request{}, err
	}
	var r webhook.Request
	var received int64
	var header, dropped string
	fields := append(summaryFields(&r.Summary, &received), &r.Proto, &r.RemoteAddr, &header, &dropped, &r.Body)
	err = s.db.QueryRowContext(ctx, "SELECT "+summaryColumns+", proto, remote_addr, headers, dropped_headers, body FROM requests WHERE id = ?", id).Scan(fields...)
	if errors.Is(err, sql.ErrNoRows) { // removed since it was resolved
		return webhook.Request{}, fmt.Errorf("%w has the ID %q", webhook.ErrNotFound, prefix)
	}
	if err != nil {
		return webhook.Request{}, fmt.Errorf("read request: %w", err)
	}
	r.ReceivedAt = time.Unix(0, received)
	r.Header = http.Header{}
	if err := errors.Join(json.Unmarshal([]byte(header), &r.Header), json.Unmarshal([]byte(dropped), &r.DroppedHeaders)); err != nil {
		return webhook.Request{}, fmt.Errorf("read request headers: %w", err)
	}
	return r, nil
}

// Delete removes requests by their full IDs and returns how many existed.
func (s *Store) Delete(ctx context.Context, ids []string) (int64, error) {
	var n int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			res, err := tx.ExecContext(ctx, "DELETE FROM requests WHERE id = ?", id)
			if err != nil {
				return err
			}
			deleted, err := res.RowsAffected()
			if err != nil {
				return err
			}
			n += deleted
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("delete requests: %w", err)
	}
	return n, s.scrub(ctx)
}

// Count returns how many requests were received before a time, or how many
// there are if it is zero.
func (s *Store) Count(ctx context.Context, before time.Time) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM requests WHERE received_at < ?", cutoff(before)).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count requests: %w", err)
	}
	return n, nil
}

// Purge deletes the requests that Count counts.
func (s *Store) Purge(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, "DELETE FROM requests WHERE received_at < ?", cutoff(before))
	if err != nil {
		return 0, fmt.Errorf("delete requests: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("delete requests: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, "VACUUM"); err != nil {
		return n, fmt.Errorf("requests were deleted, but the database could not be compacted: %w", err)
	}
	return n, s.scrub(ctx)
}

func cutoff(before time.Time) int64 {
	if before.IsZero() {
		return 1<<63 - 1
	}
	return before.UnixNano()
}

// scrub empties the write-ahead log, which can still hold deleted data. If
// another process is using the database, SQLite does as much as it can.
func (s *Store) scrub(ctx context.Context) error {
	var busy, logged, moved int
	if err := s.db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logged, &moved); err != nil {
		return fmt.Errorf("requests were deleted, but traces may remain in the log file: %w", err)
	}
	return nil
}

func marshal(v any) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}
