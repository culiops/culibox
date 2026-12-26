package handback

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The page groups flags for files with no "#!" line apart from programs,
// archives and "#!" scripts, so a record says which they are (#423).
func TestStoreMarksFlagsWithNoShebang(t *testing.T) {
	root := t.TempDir()
	put(t, root, "run", []byte("echo hi\n"), 0o755)
	put(t, root, "go.sh", []byte("#!/bin/sh\necho hi\n"), 0o755)
	put(t, root, "tool", elfExec(), 0o755)
	s := newStore(t)
	rec, err := s.Merge(InPlaceKey(root), Record{Kind: KindInPlace, Workspace: root}, time.Now(),
		scan(t, root, time.Now().Add(-time.Minute), DefaultLimits()))
	if err != nil {
		t.Fatal(err)
	}
	recs, err := s.Pending()
	if err != nil || len(recs) != 1 {
		t.Fatalf("pending = %+v, %v", recs, err)
	}
	for _, r := range []Record{rec, recs[0]} {
		got := map[string]bool{}
		for _, f := range r.Flags {
			got[f.Path] = f.NoShebang
		}
		if len(got) != 3 || !got["run"] || got["go.sh"] || got["tool"] {
			t.Fatalf("no_shebang by path = %v, want run alone", got)
		}
	}
	raw, err := os.ReadFile(filepath.Join(s.Dir, rec.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), `"no_shebang":true`); n != 1 {
		t.Errorf("the stored record has %d no_shebang markers, want 1: %s", n, raw)
	}
}

// A record stored before the marker existed has the sentence alone, and a
// marked flag keeps its mark whatever the sentence says.
func TestStoreReadsNoShebangFromAnOldRecord(t *testing.T) {
	s := newStore(t)
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	flags := []Flag{
		{Path: "old", Classes: []Class{ClassScript}, Detail: "exec bit and no #! line: a shell runs it as a script"},
		{Path: "old-suid", Classes: []Class{ClassScript, ClassSetID}, Detail: "exec bit and no #! line: a shell runs it as a script; setuid bit"},
		{Path: "reworded", Classes: []Class{ClassScript}, Detail: "other words", NoShebang: true},
		{Path: "go.sh", Classes: []Class{ClassScript}, Detail: "script with exec bit"},
		{Path: "zip", Classes: []Class{ClassArchive}, Detail: "exec bit and no #! line: a shell runs it as a script"},
		{Path: "program", Classes: []Class{ClassExecutable}, Detail: "ELF executable", NoShebang: true},
	}
	raw, err := json.Marshal(map[string]any{"kind": KindInPlace, "workspace": "/w", "last_scan": time.Now(), "flags": flags})
	if err != nil {
		t.Fatal(err)
	}
	id := RecordID(InPlaceKey("/w"))
	if err := os.WriteFile(filepath.Join(s.Dir, id+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	recs, err := s.Pending()
	if err != nil || len(recs) != 1 {
		t.Fatalf("pending = %+v, %v", recs, err)
	}
	want := map[string]bool{"old": true, "old-suid": true, "reworded": true, "go.sh": false, "zip": false, "program": false}
	for _, f := range recs[0].Flags {
		if f.NoShebang != want[f.Path] {
			t.Errorf("%s: no_shebang = %v, want %v", f.Path, f.NoShebang, want[f.Path])
		}
	}
}

// The order follows the mark too, not the sentence alone.
func TestSortFlagsPutsAMarkedFlagLast(t *testing.T) {
	flags := []Flag{
		{Path: "a", Classes: []Class{ClassScript}, Detail: "other words", NoShebang: true},
		{Path: "b", Classes: []Class{ClassArchive}},
	}
	SortFlags(flags)
	if flags[0].Path != "b" {
		t.Fatalf("order = %v, want the archive first", paths(flags))
	}
}
