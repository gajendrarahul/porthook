package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/gajendrarahul/porthook/internal/webhook"
)

func attempt(id, requestID string, n int) webhook.Attempt {
	return webhook.Attempt{
		ID: id, RequestID: requestID, StartedAt: time.Unix(1700000000, int64(n)), Duration: 1234567, URL: "http://127.0.0.1/?token=[redacted]",
		Signature: webhook.SignatureOriginal, Overridden: []string{"X-A"}, Status: 500, Header: http.Header{"A": {"1", "2"}},
		Body: []byte("\x00\xff"), Truncated: true, Error: "cut off",
	}
}

func TestAttempts(t *testing.T) {
	s, _ := create(t, Retention{})
	record(t, s, request("one", 0, "x"), request("two", 0, "x"))
	want := attempt("a", "one", 1)
	for _, a := range []webhook.Attempt{want, attempt("b", "one", 2), attempt("c", "two", 3)} {
		if err := s.RecordAttempt(t.Context(), a); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Attempts(t.Context(), "one")
	if err != nil || len(got) != 2 || got[0].ID != "b" || !reflect.DeepEqual(got[1], want) {
		t.Errorf("got %+v, %v", got, err)
	}
	if err := s.RecordAttempt(t.Context(), attempt("d", "gone", 1)); !errors.Is(err, webhook.ErrNotFound) {
		t.Errorf("unknown request: %v", err)
	}
	if _, err := s.Delete(t.Context(), []string{"one"}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Attempts(t.Context(), "one"); len(got) != 0 || err != nil {
		t.Errorf("replays outlived their request: %+v, %v", got, err)
	}
	if got, _ := s.Attempts(t.Context(), "two"); len(got) != 1 {
		t.Error("deleted the replays of another request")
	}
}

func TestOldAttemptsAreRemoved(t *testing.T) {
	s, _ := create(t, Retention{})
	record(t, s, request("one", 0, "x"))
	for i := range maxAttempts + 2 {
		if err := s.RecordAttempt(t.Context(), attempt(fmt.Sprint(i), "one", i)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Attempts(t.Context(), "one")
	if err != nil || len(got) != maxAttempts || got[0].ID != fmt.Sprint(maxAttempts+1) {
		t.Errorf("got %d attempts, %v", len(got), err)
	}
}

// Databases written by Milestone 4 keep their requests.
func TestUpgradeFromFirstVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	script, err := migrationFiles.ReadFile("migrations/0001_requests.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{string(script), "PRAGMA user_version = 1",
		`INSERT INTO requests VALUES ('old', 1, 1, 'POST', 'h', '/kept', '', 'HTTP/1.1', '', '{}', 'null', x'61')`} {
		if _, err := db.ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if r, err := s.Get(t.Context(), "old"); err != nil || r.Target != "/kept" {
		t.Errorf("got %+v, %v", r, err)
	}
	if err := s.RecordAttempt(t.Context(), attempt("a", "old", 1)); err != nil {
		t.Error(err)
	}
}
