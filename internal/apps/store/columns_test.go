package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeV1Without writes an apps.db at schema version 1 whose schema lacks
// the line with drop, as a build from before that column was added left it.
func writeV1Without(t *testing.T, drop string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "apps", "apps.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, line := range strings.Split(schemaV1, "\n") {
		if !strings.Contains(line, drop) {
			kept = append(kept, line)
		}
	}
	// An E3/E4 build's ledger had no trial column in its key either.
	schema := strings.ReplaceAll(strings.Join(kept, "\n"), "PRIMARY KEY(instance_id, month, source, trial)", "PRIMARY KEY(instance_id, month, source)")
	if drop != "trial INTEGER NOT NULL DEFAULT 0," {
		schema = strings.Join(kept, "\n")
	}
	if schema == schemaV1 {
		t.Fatalf("no schema line has %q", drop)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 1`); err != nil {
		t.Fatal(err)
	}
	return path
}

// Slice E review m4: schema v1 grew in place across slices, so a store made
// by an earlier build has user_version 1 but lacks columns this code reads.
// Open refuses it with an error that names the file, the missing column and
// the fix (move it aside; the next start makes a new store and keeps the app
// folders), instead of every read failing later with "no such column".
func TestOpenRefusesAStoreMissingAColumn(t *testing.T) {
	for _, c := range []struct{ drop, col string }{
		{"paid_caps TEXT", "steps.paid_caps"},
		{"principal TEXT", "steps.principal"},
		{"trial INTEGER NOT NULL DEFAULT 0,", "ledger.trial"},
		{"approved_hash TEXT", "instances.approved_hash"},
		{"needs_hash TEXT NOT NULL DEFAULT '',", "runs.needs_hash"},
		{"CREATE TABLE meta", "meta.key"},
	} {
		path := writeV1Without(t, c.drop)
		s, err := Open(path)
		if err == nil {
			s.Close()
			t.Fatalf("%s missing: Open = nil", c.col)
		}
		if s != nil {
			t.Errorf("%s missing: Open returned a store with its error", c.col)
		}
		msg := err.Error()
		t.Logf("%s missing: %v", c.col, err)
		if !errors.Is(err, ErrMissingColumns) || !strings.Contains(msg, path) || !strings.Contains(msg, c.col) ||
			!strings.Contains(msg, "move it aside") || !strings.Contains(msg, "the app folders it had are kept") {
			t.Errorf("%s missing: Open = %v; want ErrMissingColumns naming the file, the column and the fix", c.col, err)
		}
	}
}

// A store with every column opens, made now or reopened.
func TestOpenAcceptsTheWholeSchema(t *testing.T) {
	_, path := openTemp(t)
	s, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	s.Close()
}
