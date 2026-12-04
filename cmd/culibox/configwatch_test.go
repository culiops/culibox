package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// writeCfg writes body to path and moves its mtime on by n seconds so a
// same-size edit is still seen as a change (a real editor's save is later).
func writeCfg(t *testing.T, path, body string, n int) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Duration(n) * time.Second)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestConfigWatchUnchanged(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	writeCfg(t, p, `{"env_label":"a","port":8080}`, 0)
	st := newConfigWatch(p, true).State()
	if st.Changed == nil || len(st.Changed) != 0 || st.Error != "" {
		t.Fatalf("state = %+v, want empty changed and no error", st)
	}
	if st.Restart != "culibox service restart" {
		t.Fatalf("service restart = %q", st.Restart)
	}
	if st := newConfigWatch(p, false).State(); st.Restart != "" {
		t.Fatalf("hand-run restart = %q, want empty", st.Restart)
	}
}

func TestConfigWatchChangedKeys(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	writeCfg(t, p, `{"env_label":"a","env_color":"red","port":8080}`, 0)
	w := newConfigWatch(p, false)
	// edit env_label, remove port, add default_runtime.
	writeCfg(t, p, `{"env_label":"b","env_color":"red","default_runtime":"box"}`, 2)
	st := w.State()
	want := []string{"default_runtime", "env_label", "port"}
	if !reflect.DeepEqual(st.Changed, want) || st.Error != "" {
		t.Fatalf("state = %+v, want changed %v", st, want)
	}
	// Putting everything back is no change any more.
	writeCfg(t, p, `{"env_label":"a","env_color":"red","port":8080}`, 4)
	if st := w.State(); len(st.Changed) != 0 || st.Error != "" {
		t.Fatalf("after revert: %+v", st)
	}
}

func TestConfigWatchFormattingOnly(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	writeCfg(t, p, `{"env_label":"a","github_apps":[{"name":"x","id":1}],"port":8080}`, 0)
	w := newConfigWatch(p, false)
	writeCfg(t, p, "{\n  \"port\": 8080,\n  \"github_apps\": [ { \"name\": \"x\",\n \"id\": 1 } ],\n  \"env_label\": \"a\"\n}\n", 2)
	if st := w.State(); len(st.Changed) != 0 || st.Error != "" {
		t.Fatalf("a re-indent and key reorder reported %+v", st)
	}
}

func TestConfigWatchInvalid(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	writeCfg(t, p, `{"env_label":"a","port":8080}`, 0)
	w := newConfigWatch(p, true)

	writeCfg(t, p, `{"env_label":"a",`, 2)
	st := w.State()
	if st.Error == "" || len(st.Error) > 300 || len(st.Changed) != 0 {
		t.Fatalf("broken JSON: %+v", st)
	}

	// Valid JSON that config.Load rejects, with a secret-looking value that
	// must never come back.
	writeCfg(t, p, `{"allow_public":"hunter2-secret-value"}`, 4)
	st = w.State()
	if st.Error == "" || len(st.Error) > 300 || len(st.Changed) != 0 {
		t.Fatalf("rejected value: %+v", st)
	}
	if strings.Contains(st.Error, "hunter2") {
		t.Fatalf("the error leaks a config value: %q", st.Error)
	}

	// A very long error is capped.
	writeCfg(t, p, `{"`+strings.Repeat("k", 2000)+`":`, 6)
	if st := w.State(); st.Error == "" || len([]rune(st.Error)) > 300 {
		t.Fatalf("long error: %d chars", len([]rune(st.Error)))
	}

	// Fixing the file clears the error and reports the real change.
	writeCfg(t, p, `{"env_label":"b","port":8080}`, 8)
	if st := w.State(); st.Error != "" || !reflect.DeepEqual(st.Changed, []string{"env_label"}) {
		t.Fatalf("fixed: %+v", st)
	}
}

func TestConfigWatchFileCreatedOrRemoved(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	w := newConfigWatch(p, false) // absent at start
	if st := w.State(); len(st.Changed) != 0 || st.Error != "" {
		t.Fatalf("absent file: %+v", st)
	}
	writeCfg(t, p, `{"env_label":"a","port":8080}`, 0)
	if st := w.State(); !reflect.DeepEqual(st.Changed, []string{"env_label", "port"}) || st.Error != "" {
		t.Fatalf("created: %+v", st)
	}

	p2 := filepath.Join(t.TempDir(), "config.json")
	writeCfg(t, p2, `{"b":1,"a":2}`, 0)
	w2 := newConfigWatch(p2, false)
	if err := os.Remove(p2); err != nil {
		t.Fatal(err)
	}
	if st := w2.State(); !reflect.DeepEqual(st.Changed, []string{"a", "b"}) || st.Error != "" {
		t.Fatalf("removed: %+v", st)
	}
}

func TestConfigWatchStatOnly(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	writeCfg(t, p, `{"env_label":"a"}`, 0)
	w := newConfigWatch(p, false)
	reads := 0
	real := w.readFile
	w.readFile = func(name string) ([]byte, error) { reads++; return real(name) }
	for i := 0; i < 5; i++ {
		w.State()
	}
	if reads != 0 {
		t.Fatalf("an untouched file was read %d times", reads)
	}
	writeCfg(t, p, `{"env_label":"b"}`, 2)
	w.State()
	w.State()
	if reads != 1 {
		t.Fatalf("a changed file was read %d times, want 1", reads)
	}
}
