package store

import (
	"regexp"
	"testing"
)

// Slice E re-review N1: a store gets its own id when Open makes its schema,
// kept across reopens; a new file (missing, 0 bytes) gets a new one. The
// sweep of instance folders compares it with each folder's marker.
func TestStoreIDMadeWithTheSchema(t *testing.T) {
	s, path := openTemp(t)
	id, err := s.StoreID()
	if err != nil || !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(id) {
		t.Fatalf("StoreID = %q, %v; want 32 hex", id, err)
	}
	s.Close()
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if id2, _ := again.StoreID(); id2 != id {
		t.Fatalf("reopened id %q, want %q", id2, id)
	}
	other, _ := openTemp(t)
	if id3, _ := other.StoreID(); id3 == id || id3 == "" {
		t.Fatalf("a second store has id %q (first %q)", id3, id)
	}
}

// A store whose meta row is gone has no id: an error, never "".
func TestStoreIDMissingIsAnError(t *testing.T) {
	s, _ := openTemp(t)
	if _, err := s.db.Exec(`DELETE FROM meta`); err != nil {
		t.Fatal(err)
	}
	if id, err := s.StoreID(); err == nil {
		t.Fatalf("StoreID = %q, nil", id)
	}
}
