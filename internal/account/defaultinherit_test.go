package account

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Library slice 2 (B5, R17-R19): the default account follows its tick. No
// default-account.json means ON, exactly what every install did before, so an
// upgrade changes nothing until the user unticks.
func TestDefaultAccountTickAbsentFileIsOn(t *testing.T) {
	s, data := newStore(t)
	if r, _ := s.Resolve(Default); !r.InheritPersonal || !r.IsDefault {
		t.Fatalf("Resolve(default) = %+v, want the tick on", r)
	}
	if l := s.List(); !l[0].IsDefault || !l[0].InheritPersonal {
		t.Fatalf("List()[0] = %+v, want the tick on", l[0])
	}
	if !DefaultResolved("").InheritPersonal {
		t.Fatal("DefaultResolved must start with the tick on")
	}
	if _, err := os.Lstat(filepath.Join(data, DefaultAccountFile)); !os.IsNotExist(err) {
		t.Fatalf("reading the tick wrote the file: %v", err)
	}
}

// The tick is stored in its own file, 0600, and read back by a fresh store;
// accounts.json never gains a "default" row, so an older build still opens it.
func TestDefaultAccountTickPersistsOutsideAccountsJSON(t *testing.T) {
	s, data := newStore(t)
	if _, err := s.Create(Account{Name: "work", Provider: ProviderClaude}); err != nil {
		t.Fatal(err)
	}
	r, err := s.SetDefaultInherit(false)
	if err != nil {
		t.Fatal(err)
	}
	if r.InheritPersonal || !r.IsDefault || r.Name != Default {
		t.Fatalf("SetDefaultInherit(false) = %+v", r)
	}
	if got, _ := s.Resolve(""); got.InheritPersonal {
		t.Fatal("Resolve(\"\") still inherits")
	}
	if l := s.List(); l[0].InheritPersonal {
		t.Fatalf("List()[0] = %+v", l[0])
	}
	p := filepath.Join(data, DefaultAccountFile)
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%s: %v %v, want a regular 0600 file", p, fi, err)
	}
	b, _ := os.ReadFile(p)
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil || len(doc) != 1 || doc["inherit_personal"] != false {
		t.Fatalf("%s = %s", p, b)
	}
	// accounts.json: the named accounts only, and an older build (Open runs
	// Validate on every row) still opens it.
	raw, err := os.ReadFile(filepath.Join(data, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"default"`) {
		t.Fatalf("accounts.json holds a default row: %s", raw)
	}
	var rows []Account
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for _, a := range rows {
		if err := a.Validate(); err != nil {
			t.Fatalf("accounts.json row %+v would stop an older build: %v", a, err)
		}
	}
	s2, err := Open(filepath.Join(data, "accounts.json"), data, s.defaultDir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if r, _ := s2.Resolve(Default); r.InheritPersonal {
		t.Fatal("a fresh store lost the tick")
	}
	if _, err := s2.SetDefaultInherit(true); err != nil {
		t.Fatal(err)
	}
	if r, _ := s2.Resolve(Default); !r.InheritPersonal {
		t.Fatal("the tick did not come back on")
	}
	if b, _ := os.ReadFile(p); !strings.Contains(string(b), `"inherit_personal": true`) {
		t.Fatalf("%s = %s", p, b)
	}
}

// WriteDefaultInherit is what culibox init uses on a fresh install: OFF,
// written once, never over a choice already made.
func TestWriteDefaultInheritNeverOverwrites(t *testing.T) {
	data := t.TempDir()
	wrote, err := WriteDefaultInherit(data, false)
	if err != nil || !wrote {
		t.Fatalf("first write: %v %v", wrote, err)
	}
	wrote, err = WriteDefaultInherit(data, true)
	if err != nil || wrote {
		t.Fatalf("second write: %v %v, want left alone", wrote, err)
	}
	s, err := Open(filepath.Join(data, "accounts.json"), data, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if r, _ := s.Resolve(Default); r.InheritPersonal {
		t.Fatal("the fresh install's OFF was overwritten")
	}
}

// A file CuliBox cannot read as the tick (not JSON, another shape, a folder)
// does not stop the store: the tick reads OFF, so the user's own config never
// reaches a box by accident, and the user can tick it again.
func TestDefaultAccountTickUnreadableIsOff(t *testing.T) {
	for name, body := range map[string]string{
		"not json":   "{",
		"no member":  `{}`,
		"wrong type": `{"inherit_personal":"yes"}`,
		"a folder":   "",
	} {
		t.Run(name, func(t *testing.T) {
			data := t.TempDir()
			p := filepath.Join(data, DefaultAccountFile)
			var err error
			if name == "a folder" {
				err = os.Mkdir(p, 0o700)
			} else {
				err = os.WriteFile(p, []byte(body), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			s, err := Open(filepath.Join(data, "accounts.json"), data, t.TempDir())
			if err != nil {
				t.Fatalf("an unreadable tick file stopped the store: %v", err)
			}
			defer s.Close()
			if r, _ := s.Resolve(Default); r.InheritPersonal {
				t.Fatal("an unreadable tick file reads ON")
			}
		})
	}
}

// A named pipe, a link or an oversized file at default-account.json never
// holds up the store: it is not opened as the tick (no read blocks on a pipe
// with no writer, serve start included) and the tick reads OFF, as for any
// file that cannot be read as the tick.
func TestDefaultAccountTickOddFileIsOffWithoutBlocking(t *testing.T) {
	for _, name := range []string{"fifo", "link", "huge"} {
		t.Run(name, func(t *testing.T) {
			data := t.TempDir()
			p := filepath.Join(data, DefaultAccountFile)
			switch name {
			case "fifo":
				if err := syscall.Mkfifo(p, 0o600); err != nil {
					t.Skipf("mkfifo: %v", err)
				}
			case "link":
				real := filepath.Join(t.TempDir(), "tick.json")
				if err := os.WriteFile(real, []byte(`{"inherit_personal":true}`), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(real, p); err != nil {
					t.Fatal(err)
				}
			case "huge":
				body := `{"inherit_personal":true}` + strings.Repeat(" ", 1<<20)
				if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			type opened struct {
				s   *Store
				err error
			}
			done := make(chan opened, 1)
			go func() {
				s, err := Open(filepath.Join(data, "accounts.json"), data, t.TempDir())
				done <- opened{s, err}
			}()
			var o opened
			select {
			case o = <-done:
			case <-time.After(5 * time.Second):
				if name == "fifo" {
					// Unblock the stuck open so the test process can end.
					if f, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
						f.Close()
					}
				}
				t.Fatal("Open blocked on the tick file")
			}
			if o.err != nil {
				t.Fatalf("an odd tick file stopped the store: %v", o.err)
			}
			defer o.s.Close()
			if r, _ := o.s.Resolve(Default); r.InheritPersonal {
				t.Fatal("an odd tick file reads ON")
			}
		})
	}
}
