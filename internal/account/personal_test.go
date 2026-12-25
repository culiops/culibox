package account

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

var (
	ownID = TokenID(Default)
	boxID = TokenID(BoxAccount)
)

// initShaped creates the claude-box account init makes: its own token, with
// inherit as given.
func initShaped(t *testing.T, s *Store, inherit bool) Resolved {
	t.Helper()
	r, err := s.Create(Account{Name: BoxAccount, Provider: ProviderClaude, TokenSecret: boxID, InheritPersonal: inherit})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func reopen(t *testing.T, s *Store, data string) *Store {
	t.Helper()
	s2, err := Open(filepath.Join(data, "accounts.json"), data, s.defaultDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s2.Close() })
	return s2
}

func names(l []Resolved) string {
	var out []string
	for _, r := range l {
		out = append(out, r.Name)
	}
	return strings.Join(out, ",")
}

// fileBytes is the file's content, or nil when there is none.
func fileBytes(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDefaultTokenPointer(t *testing.T) {
	s, data := newStore(t)
	p := filepath.Join(data, PersonalFile)
	if got := s.DefaultTokenID(); got != "ACCT_DEFAULT_TOKEN" {
		t.Fatalf("DefaultTokenID = %q", got)
	}
	if r, _ := s.Resolve(Default); r.TokenSecret != "" || r.OwnsStoreToken() {
		t.Fatalf("no pointer yet: %+v", r)
	}
	r, err := s.SetDefaultToken(ownID)
	if err != nil {
		t.Fatal(err)
	}
	if r.Name != Default || !r.IsDefault || r.TokenSecret != ownID || r.ConfigDir != s.defaultDir || !r.OwnsStoreToken() {
		t.Fatalf("after save: %+v", r)
	}
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%s: %v %v", PersonalFile, fi, err)
	}
	s2 := reopen(t, s, data)
	if got, _ := s2.Resolve(""); got.TokenSecret != ownID {
		t.Fatalf("reopened: %+v", got)
	}
	if l := s2.List(); l[0].TokenSecret != ownID {
		t.Fatalf("List: %+v", l[0])
	}
	if got := ReadPersonal(data); got.TokenSecret != ownID || got.Combined || got.Version != 1 {
		t.Fatalf("ReadPersonal = %+v", got)
	}
	if r, err = s.SetDefaultToken(""); err != nil || r.TokenSecret != "" {
		t.Fatalf("clear: %+v, %v", r, err)
	}
	if got := ReadPersonal(data); got.TokenSecret != "" {
		t.Fatalf("after clear: %+v", got)
	}
}

func TestDefaultTokenRefusesOtherIDs(t *testing.T) {
	s, data := newStore(t)
	initShaped(t, s, false)
	for _, id := range []string{"ACCT_WORK_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "acct_default_token", boxID} {
		if _, err := s.SetDefaultToken(id); err == nil {
			t.Errorf("SetDefaultToken(%q) on an install that has not combined: no error", id)
		}
	}
	if b := fileBytes(t, filepath.Join(data, PersonalFile)); b != nil {
		t.Errorf("a refused id wrote %s", b)
	}
	if r, _ := s.Resolve(Default); r.TokenSecret != "" {
		t.Errorf("default = %+v", r)
	}
}

func TestPersonalFileNamingAnotherIDGivesNoToken(t *testing.T) {
	for name, body := range map[string]string{
		"another account's id":       `{"version":1,"token_secret":"ACCT_WORK_TOKEN"}`,
		"claude-box without combine": `{"version":1,"token_secret":"ACCT_CLAUDE_BOX_TOKEN"}`,
		"another, combined":          `{"version":1,"token_secret":"ACCT_WORK_TOKEN","combined":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			s, data := newStore(t)
			writeNote(t, filepath.Join(data, PersonalFile), body)
			if got := ReadPersonal(data); got.TokenSecret != "" {
				t.Errorf("ReadPersonal = %+v", got)
			}
			s2 := reopen(t, s, data)
			if r, _ := s2.Resolve(Default); r.TokenSecret != "" {
				t.Errorf("default = %+v", r)
			}
		})
	}
}

// A file that is not a small regular file of this version is the zero value,
// and is kept aside only when something is written over it.
func TestPersonalFileUnreadable(t *testing.T) {
	good := `{"version":1,"token_secret":"ACCT_DEFAULT_TOKEN"}`
	cases := map[string]func(t *testing.T, p string){
		"symlink": func(t *testing.T, p string) {
			target := filepath.Join(filepath.Dir(p), "other.json")
			writeNote(t, target, good)
			if err := os.Symlink("other.json", p); err != nil {
				t.Fatal(err)
			}
		},
		"named pipe": func(t *testing.T, p string) {
			if err := syscall.Mkfifo(p, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"oversize":      func(t *testing.T, p string) { writeNote(t, p, good+strings.Repeat(" ", 64<<10)) },
		"not JSON":      func(t *testing.T, p string) { writeNote(t, p, "{") },
		"newer version": func(t *testing.T, p string) { writeNote(t, p, `{"version":2,"token_secret":"ACCT_DEFAULT_TOKEN"}`) },
	}
	for name, plant := range cases {
		t.Run(name, func(t *testing.T) {
			s, data := newStore(t)
			p := filepath.Join(data, PersonalFile)
			plant(t, p)
			done := make(chan *Store, 1)
			go func() {
				if got := ReadPersonal(data); !reflect.DeepEqual(got, Personal{}) {
					t.Errorf("ReadPersonal = %+v, want the zero value", got)
				}
				s2, err := Open(filepath.Join(data, "accounts.json"), data, s.defaultDir)
				if err != nil {
					t.Error(err)
				}
				done <- s2
			}()
			var s2 *Store
			select {
			case s2 = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("reading the file blocked")
			}
			defer s2.Close()
			if r, _ := s2.Resolve(Default); r.TokenSecret != "" {
				t.Errorf("default = %+v", r)
			}
			if _, err := os.Lstat(p + ".bad"); !os.IsNotExist(err) {
				t.Errorf("renamed before a write: %v", err)
			}
			if _, err := s2.SetDefaultToken(ownID); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(p + ".bad"); err != nil {
				t.Errorf("not kept aside: %v", err)
			}
			if got := ReadPersonal(data); got.TokenSecret != ownID {
				t.Errorf("after the write: %+v", got)
			}
		})
	}
}

func TestDefaultTokenSaveLeavesOlderFiles(t *testing.T) {
	s, data := newStore(t)
	initShaped(t, s, false)
	if _, err := s.SetDefaultInherit(true); err != nil {
		t.Fatal(err)
	}
	acc, tick := filepath.Join(data, "accounts.json"), filepath.Join(data, DefaultAccountFile)
	accB, tickB := fileBytes(t, acc), fileBytes(t, tick)
	if _, err := s.SetDefaultToken(ownID); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(accB, fileBytes(t, acc)) || !bytes.Equal(tickB, fileBytes(t, tick)) {
		t.Error("a token save rewrote accounts.json or default-account.json")
	}
}

func TestCombineOffer(t *testing.T) {
	for _, tc := range []struct {
		name string
		acct *Account
		want string
	}{
		{"no claude-box", nil, ""},
		{"init-shaped", &Account{Name: BoxAccount, Provider: ProviderClaude, TokenSecret: boxID}, "offer"},
		{"init-shaped, inherit on", &Account{Name: BoxAccount, Provider: ProviderClaude, TokenSecret: boxID, InheritPersonal: true}, "offer"},
		{"its own login", &Account{Name: BoxAccount, Provider: ProviderClaude}, ""},
		{"a token named by hand", &Account{Name: BoxAccount, Provider: ProviderClaude, TokenSecret: "WORK_TOKEN"}, ""},
		{"codex", &Account{Name: BoxAccount, Provider: ProviderCodex, TokenSecret: boxID}, ""},
		{"another name", &Account{Name: "work", Provider: ProviderClaude, TokenSecret: TokenID("work")}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, data := newStore(t)
			if tc.acct != nil {
				if _, err := s.Create(*tc.acct); err != nil {
					t.Fatal(err)
				}
			}
			if got := s.CombineOffer(); got != tc.want {
				t.Fatalf("CombineOffer = %q, want %q", got, tc.want)
			}
			if tc.want != "" {
				return
			}
			// Without an offer, neither answer is taken.
			if err := s.KeepSeparate(); err == nil {
				t.Error("KeepSeparate without an offer: no error")
			}
			if _, err := s.RecordCombined(boxID); err == nil {
				t.Error("RecordCombined without an offer: no error")
			}
			if b := fileBytes(t, filepath.Join(data, PersonalFile)); b != nil {
				t.Errorf("wrote %s", b)
			}
		})
	}
}

// HasInitMade is about the account alone: the answer to the offer and where the
// default config folder is do not matter, being combined does.
func TestHasInitMade(t *testing.T) {
	s, data := newStore(t)
	if s.HasInitMade() {
		t.Fatal("no claude-box")
	}
	r := initShaped(t, s, false)
	inside, err := Open(filepath.Join(data, "accounts.json"), data, r.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inside.Close() })
	if !s.HasInitMade() || !inside.HasInitMade() || inside.CombineOffer() != "" {
		t.Fatalf("usual folder %v, inside the accounts folder %v, offer %q", s.HasInitMade(), inside.HasInitMade(), inside.CombineOffer())
	}
	if err := s.KeepSeparate(); err != nil || !s.HasInitMade() {
		t.Fatalf("kept separate: %v, %v", s.HasInitMade(), err)
	}
	if _, err := s.RecordCombined(boxID); err != nil || s.HasInitMade() {
		t.Fatalf("combined: %v, %v", s.HasInitMade(), err)
	}
	s2, _ := newStore(t)
	if _, err := s2.Create(Account{Name: BoxAccount, Provider: ProviderClaude, TokenSecret: "WORK_TOKEN"}); err != nil || s2.HasInitMade() {
		t.Fatalf("one a person made: %v, %v", s2.HasInitMade(), err)
	}
}

func TestKeepSeparate(t *testing.T) {
	s, data := newStore(t)
	initShaped(t, s, false)
	if err := s.KeepSeparate(); err != nil {
		t.Fatal(err)
	}
	s2 := reopen(t, s, data)
	if got := s2.CombineOffer(); got != "separate" {
		t.Fatalf("CombineOffer = %q", got)
	}
	if !s2.Personal().KeptSeparate || s2.Canonical(BoxAccount) != BoxAccount {
		t.Fatalf("personal = %+v", s2.Personal())
	}
	// The row's menu still combines.
	if _, err := s2.RecordCombined(boxID); err != nil {
		t.Fatal(err)
	}
	if got := s2.CombineOffer(); got != "" || s2.Personal().KeptSeparate {
		t.Fatalf("after combine: offer %q, %+v", got, s2.Personal())
	}
}

func TestCombinedNameIsDefault(t *testing.T) {
	s, data := newStore(t)
	box := initShaped(t, s, true)
	if s.CombinedDir() != "" || s.Canonical(BoxAccount) != BoxAccount {
		t.Fatalf("before: dir %q canonical %q", s.CombinedDir(), s.Canonical(BoxAccount))
	}
	acc := filepath.Join(data, "accounts.json")
	accB := fileBytes(t, acc)
	if _, err := s.RecordCombined(boxID); err != nil {
		t.Fatal(err)
	}
	for _, st := range []*Store{s, reopen(t, s, data)} {
		r, err := st.Resolve(BoxAccount)
		if err != nil || r.Name != Default || !r.IsDefault || r.ConfigDir != st.defaultDir || r.TokenSecret != boxID || !r.OwnsStoreToken() {
			t.Fatalf("Resolve = %+v, %v", r, err)
		}
		if got := names(st.List()); got != Default {
			t.Fatalf("List = %s", got)
		}
		if _, err := st.Create(Account{Name: BoxAccount, Provider: ProviderClaude}); !errors.Is(err, ErrExists) {
			t.Fatalf("Create = %v", err)
		}
		if _, err := st.Update(BoxAccount, "", false); !errors.Is(err, ErrUnknown) {
			t.Fatalf("Update = %v", err)
		}
		if _, err := st.Delete(BoxAccount); !errors.Is(err, ErrUnknown) {
			t.Fatalf("Delete = %v", err)
		}
		if st.Canonical(BoxAccount) != Default || st.Canonical("") != Default || st.Canonical("work") != "work" {
			t.Fatalf("Canonical: %q %q %q", st.Canonical(BoxAccount), st.Canonical(""), st.Canonical("work"))
		}
		if st.CombinedDir() != box.ConfigDir {
			t.Fatalf("CombinedDir = %q, want %q", st.CombinedDir(), box.ConfigDir)
		}
		if st.DefaultTokenID() != boxID {
			t.Fatalf("DefaultTokenID = %q", st.DefaultTokenID())
		}
	}
	p := ReadPersonal(data)
	if !p.Combined || p.CombinedAt.IsZero() || p.Canonical(BoxAccount) != Default || p.Canonical("") != Default {
		t.Fatalf("ReadPersonal = %+v", p)
	}
	if !bytes.Equal(accB, fileBytes(t, acc)) {
		t.Error("Combine rewrote accounts.json")
	}
	// A new token may move to default's own id and back.
	for _, id := range []string{ownID, boxID, ""} {
		if _, err := s.SetDefaultToken(id); err != nil {
			t.Fatalf("SetDefaultToken(%q): %v", id, err)
		}
	}
	if s.DefaultTokenID() != ownID || !s.Personal().Combined {
		t.Fatalf("after removing the token: %q %+v", s.DefaultTokenID(), s.Personal())
	}
}

// A combined install whose accounts.json lost the row still keeps the name.
func TestCombinedNameStaysTakenWithoutItsRow(t *testing.T) {
	s, data := newStore(t)
	writeNote(t, filepath.Join(data, PersonalFile), `{"version":1,"combined":true}`)
	s2 := reopen(t, s, data)
	if _, err := s2.Create(Account{Name: BoxAccount, Provider: ProviderClaude}); !errors.Is(err, ErrExists) {
		t.Fatalf("Create = %v", err)
	}
}

func TestRecordCombinedTick(t *testing.T) {
	for _, tc := range []struct {
		name               string
		def, box           bool
		wantOff, wantAfter bool
	}{
		{"default on, box off", true, false, true, false},
		{"default off, box on", false, true, true, false},
		{"both on", true, true, false, true},
		{"both off", false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, data := newStore(t)
			if _, err := s.SetDefaultInherit(tc.def); err != nil {
				t.Fatal(err)
			}
			initShaped(t, s, tc.box)
			off, err := s.RecordCombined(boxID)
			if err != nil || off != tc.wantOff {
				t.Fatalf("RecordCombined = %v, %v; want %v", off, err, tc.wantOff)
			}
			s2 := reopen(t, s, data)
			if r, _ := s2.Resolve(Default); r.InheritPersonal != tc.wantAfter {
				t.Errorf("default tick = %v, want %v", r.InheritPersonal, tc.wantAfter)
			}
			if got := s2.Personal().Result.InheritOff; got != tc.wantOff {
				t.Errorf("recorded InheritOff = %v", got)
			}
		})
	}
}

// Stopped after the tick file was written and before the record: the next call
// completes it.
func TestRecordCombinedAfterAnInterruption(t *testing.T) {
	s, data := newStore(t)
	initShaped(t, s, true)
	if _, err := s.SetDefaultInherit(false); err != nil {
		t.Fatal(err)
	}
	s2 := reopen(t, s, data)
	off, err := s2.RecordCombined(boxID)
	if err != nil || !off || !s2.Personal().Combined {
		t.Fatalf("RecordCombined = %v, %v, %+v", off, err, s2.Personal())
	}
}

// Default ticked, claude-box not: once the tick is written the two are equal,
// so the call that completes a stopped one must still say it was turned off. A
// folder where a write puts its temporary file makes that write fail.
func TestRecordCombinedKeepsInheritOff(t *testing.T) {
	for name, tc := range map[string]struct {
		blocked string // the file whose write fails in the first call
		then    func(t *testing.T, s *Store)
	}{
		"stopped before the tick write": {DefaultAccountFile, func(*testing.T, *Store) {}},
		// The tick write of the stopped call, made here: the record never was.
		"stopped after the tick write": {DefaultAccountFile, func(t *testing.T, s *Store) {
			if _, err := s.SetDefaultInherit(false); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s, data := newStore(t)
			initShaped(t, s, false)
			block := filepath.Join(data, tc.blocked+".tmp")
			mustDir(t, block)
			if _, err := s.RecordCombined(boxID); err == nil {
				t.Fatal("the blocked write: no error")
			}
			if err := os.Remove(block); err != nil {
				t.Fatal(err)
			}
			tc.then(t, s)
			s2 := reopen(t, s, data)
			off, err := s2.RecordCombined(boxID)
			if err != nil || !off {
				t.Fatalf("second call = %v, %v; want true", off, err)
			}
			if p := s2.Personal(); !p.Combined || !p.Result.InheritOff {
				t.Fatalf("personal = %+v", p)
			}
			if r, _ := reopen(t, s2, data).Resolve(Default); r.InheritPersonal {
				t.Error("default is still ticked")
			}
		})
	}
}

// A stopped call said the tick was turned off, then the person turned it on
// again on both accounts: nothing is off, so the result must not say it.
func TestRecordCombinedForgetsAnOldInheritOff(t *testing.T) {
	s, data := newStore(t)
	initShaped(t, s, false)
	block := filepath.Join(data, DefaultAccountFile+".tmp")
	mustDir(t, block)
	if _, err := s.RecordCombined(boxID); err == nil || !s.Personal().Result.InheritOff {
		t.Fatalf("the blocked write: %v, %+v", err, s.Personal().Result)
	}
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	s = reopen(t, s, data)
	if _, err := s.Update(BoxAccount, boxID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetDefaultInherit(true); err != nil {
		t.Fatal(err)
	}
	off, err := s.RecordCombined(boxID)
	if r, _ := s.Resolve(Default); err != nil || off || s.Personal().Result.InheritOff || !r.InheritPersonal {
		t.Fatalf("RecordCombined = %v, %v; result %+v, tick %v", off, err, s.Personal().Result, r.InheritPersonal)
	}
}

// What is saved before the tick write combines nothing.
func TestSavedInheritOffAloneHasNoEffect(t *testing.T) {
	s, data := newStore(t)
	initShaped(t, s, false)
	mustDir(t, filepath.Join(data, DefaultAccountFile+".tmp"))
	if _, err := s.RecordCombined(boxID); err == nil {
		t.Fatal("the blocked write: no error")
	}
	for _, st := range []*Store{s, reopen(t, s, data)} {
		p := st.Personal()
		if !p.Result.InheritOff || p.Combined || p.TokenSecret != "" || p.KeptSeparate || p.Done {
			t.Fatalf("personal = %+v", p)
		}
		if st.Canonical(BoxAccount) != BoxAccount || st.CombineOffer() != "offer" || st.CombinedDir() != "" ||
			names(st.List()) != "default,claude-box" || st.DefaultTokenID() != ownID {
			t.Fatalf("canonical %q offer %q dir %q list %s", st.Canonical(BoxAccount), st.CombineOffer(), st.CombinedDir(), names(st.List()))
		}
		if r, _ := st.Resolve(Default); !r.InheritPersonal {
			t.Error("default's tick was changed")
		}
		if err := st.SaveCombineResult(true, CombineResult{}); err == nil {
			t.Error("SaveCombineResult: no error")
		}
	}
}

func TestRecordCombinedTwiceChangesNothing(t *testing.T) {
	s, data := newStore(t)
	initShaped(t, s, false)
	if off, err := s.RecordCombined(boxID); err != nil || !off {
		t.Fatalf("first = %v, %v", off, err)
	}
	p, tick := filepath.Join(data, PersonalFile), filepath.Join(data, DefaultAccountFile)
	if _, err := s.SetDefaultInherit(true); err != nil { // ticked again by the person
		t.Fatal(err)
	}
	pB, tickB := fileBytes(t, p), fileBytes(t, tick)
	s2 := reopen(t, s, data)
	off, err := s2.RecordCombined(ownID)
	if err != nil || !off {
		t.Fatalf("second = %v, %v; want the recorded true", off, err)
	}
	if !bytes.Equal(pB, fileBytes(t, p)) || !bytes.Equal(tickB, fileBytes(t, tick)) {
		t.Error("the second call wrote")
	}
}

func TestRecordCombinedTokenIDs(t *testing.T) {
	for _, id := range []string{"", ownID, boxID} {
		s, data := newStore(t)
		initShaped(t, s, true)
		if _, err := s.RecordCombined(id); err != nil {
			t.Fatalf("%q: %v", id, err)
		}
		if got := ReadPersonal(data); got.TokenSecret != id || !got.Combined {
			t.Fatalf("%q: %+v", id, got)
		}
	}
	s, data := newStore(t)
	initShaped(t, s, false)
	if _, err := s.RecordCombined("ACCT_WORK_TOKEN"); err == nil {
		t.Fatal("another id: no error")
	}
	if fileBytes(t, filepath.Join(data, PersonalFile)) != nil || fileBytes(t, filepath.Join(data, DefaultAccountFile)) != nil {
		t.Error("a refused id wrote a file")
	}
}

func TestSaveCombineResult(t *testing.T) {
	s, data := newStore(t)
	initShaped(t, s, false)
	res := CombineResult{Chats: 3, Waiting: 1, Taken: []string{"a"}, KeptAside: []string{"b"}, At: mergeDay}
	if err := s.SaveCombineResult(false, res); err == nil {
		t.Fatal("before Combine: no error")
	}
	if _, err := s.RecordCombined(boxID); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveCombineResult(true, res); err != nil {
		t.Fatal(err)
	}
	s2 := reopen(t, s, data)
	got := s2.Personal()
	want := res
	want.InheritOff = true // recorded by RecordCombined, not the mover's to drop
	if !got.Done || !reflect.DeepEqual(got.Result, want) {
		t.Fatalf("result = %+v done=%v, want %+v", got.Result, got.Done, want)
	}
	// The caller's copy is its own.
	got.Result.Taken[0] = "changed"
	if s2.Personal().Result.Taken[0] != "a" {
		t.Error("Personal shares its slices with the store")
	}
	body := string(fileBytes(t, filepath.Join(data, PersonalFile)))
	for _, key := range []string{`"token_secret"`, `"combined"`, `"combined_at"`, `"done"`, `"result"`, `"chats"`, `"waiting"`, `"taken"`, `"inherit_off"`, `"kept_aside"`, `"at"`} {
		if !strings.Contains(body, key) {
			t.Errorf("%s is missing from %s", key, body)
		}
	}
}

func TestOwnsStoreTokenDefault(t *testing.T) {
	for id, want := range map[string]bool{ownID: true, boxID: true, "ACCT_WORK_TOKEN": false, "": false} {
		if got := (Account{Name: Default, TokenSecret: id}).OwnsStoreToken(); got != want {
			t.Errorf("default with %q = %v", id, got)
		}
	}
	if (Account{Name: "work", TokenSecret: ownID}).OwnsStoreToken() {
		t.Error("a named account owns default's id")
	}
}

// The memory merge takes a combined claude-box whatever its tick, and not
// before it is combined.
func mergeCombined(t *testing.T) func(*Store) []MergeOutcome {
	return func(s *Store) []MergeOutcome {
		t.Helper()
		outs, err := s.MergeCombinedMemory()
		if err != nil {
			t.Error(err)
		}
		return outs
	}
}

func TestMergeCombinedClaudeBox(t *testing.T) {
	for name, run := range map[string]func(*Store) []MergeOutcome{
		"MergeCombinedMemory": mergeCombined(t),
	} {
		t.Run(name, func(t *testing.T) {
			s, data := newStore(t)
			box := initShaped(t, s, false)
			am := acctMem(box, "s")
			writeNote(t, filepath.Join(am, "a.md"), "A")
			var asked []string
			var a auditRec
			s.SetMemoryMerge(hooks(&a, func(n string) bool { asked = append(asked, n); return false }))
			if outs := run(s); len(outs) != 0 || len(asked) > 0 && name == "MergeCombinedMemory" {
				t.Fatalf("before Combine: %+v, asked %v", outs, asked)
			}
			if _, err := s.RecordCombined(boxID); err != nil {
				t.Fatal(err)
			}
			asked = nil
			outs := run(s)
			if len(outs) != 1 || !outs[0].Merged || outs[0].Account != BoxAccount || outs[0].Reason != "" {
				t.Fatalf("outcomes = %+v", outs)
			}
			if strings.Join(asked, ",") != BoxAccount {
				t.Errorf("Live asked %v", asked)
			}
			if got := readStr(t, filepath.Join(defMem(s, "s"), "a.md")); got != "A" {
				t.Errorf("a.md = %q", got)
			}
			if rows := a.list(); len(rows) != 1 || rows[0] != "claude-box|s: 1 note" {
				t.Errorf("audit = %v", rows)
			}
			if st := readStatus(t, data); len(st) != 0 {
				t.Errorf("status = %v", st)
			}
		})
	}
}

// MergeCombinedMemory is claude-box alone, and records why it stays split.
func TestMergeCombinedMemoryLiveAndAlone(t *testing.T) {
	s, data := newStore(t)
	work, err := s.Create(Account{Name: "work", Provider: ProviderClaude})
	if err != nil {
		t.Fatal(err)
	}
	writeNote(t, filepath.Join(acctMem(work, "w"), "w.md"), "W")
	if _, err := s.Update("work", "", true); err != nil {
		t.Fatal(err)
	}
	box := initShaped(t, s, false)
	writeNote(t, filepath.Join(acctMem(box, "s"), "a.md"), "A")
	if _, err := s.RecordCombined(boxID); err != nil {
		t.Fatal(err)
	}
	if outs, err := s.MergeCombinedMemory(); outs != nil || err != nil {
		t.Fatalf("without hooks: %+v", outs)
	}
	var a auditRec
	s.SetMemoryMerge(hooks(&a, func(string) bool { return true }))
	outs := mergeCombined(t)(s)
	if len(outs) != 1 || outs[0].Account != BoxAccount || outs[0].Reason != ReasonLive {
		t.Fatalf("outcomes = %+v", outs)
	}
	if st := readStatus(t, data); len(st) != 1 || st["claude-box/s"].Reason != ReasonLive {
		t.Errorf("status = %v", st)
	}
	if outs := s.MergeSplitMemory(); len(outs) != 1 || outs[0].Account != "work" {
		t.Errorf("MergeSplitMemory: %+v", outs)
	}
	if st := readStatus(t, data); len(st) != 2 || st["claude-box/s"].Reason != ReasonLive {
		t.Errorf("status after it = %v", st)
	}
}

// The session list asks these every second under the session manager's lock,
// and a memory merge holds the Store's lock from start to end: they must not
// wait for it, and still say what the last write said.
func TestPersonalAnswersWhileTheStoreIsLocked(t *testing.T) {
	s, data := newStore(t)
	initShaped(t, s, false)
	ask := func(when, canonical, dir string, chats int) {
		t.Helper()
		s.mu.Lock()
		defer s.mu.Unlock()
		done := make(chan struct{})
		go func() {
			defer close(done)
			if got := s.Canonical(BoxAccount); got != canonical {
				t.Errorf("%s: Canonical = %q, want %q", when, got, canonical)
			}
			if got := s.CombinedDir(); got != dir {
				t.Errorf("%s: CombinedDir = %q, want %q", when, got, dir)
			}
			if got := s.Personal(); got.Combined != (dir != "") || got.Result.Chats != chats {
				t.Errorf("%s: Personal = %+v", when, got)
			}
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: waited for the Store's lock", when)
		}
	}
	old := filepath.Join(s.Root(BoxAccount), "claude")
	ask("before", BoxAccount, "", 0)
	if _, err := s.RecordCombined(boxID); err != nil {
		t.Fatal(err)
	}
	ask("combined", Default, old, 0)
	if err := s.SaveCombineResult(true, CombineResult{Chats: 3}); err != nil {
		t.Fatal(err)
	}
	ask("result saved", Default, old, 3)
	// A write that fails changes nothing.
	mustDir(t, filepath.Join(data, PersonalFile+".tmp"))
	if err := s.SaveCombineResult(true, CombineResult{Chats: 4}); err == nil {
		t.Fatal("the blocked write: no error")
	}
	ask("write failed", Default, old, 3)
	s = reopen(t, s, data)
	ask("opened again", Default, old, 3)
}

// culibox init writes default's pointer while serve is up: what serve writes
// later keeps it, whichever of its writes that is.
func TestPersonalWritesKeepWhatAnotherProcessWrote(t *testing.T) {
	for name, write := range map[string]func(*Store) error{
		"keep separate":   (*Store).KeepSeparate,
		"combine, result": func(s *Store) error { return s.SaveCombineResult(true, CombineResult{Chats: 3}) },
	} {
		t.Run(name, func(t *testing.T) {
			serve, data := newStore(t)
			initShaped(t, serve, false)
			if name != "keep separate" {
				if _, err := serve.RecordCombined(""); err != nil {
					t.Fatal(err)
				}
			}
			init := reopen(t, serve, data)
			if _, err := init.SetDefaultToken(ownID); err != nil {
				t.Fatal(err)
			}
			if err := write(serve); err != nil {
				t.Fatal(err)
			}
			p := ReadPersonal(data)
			if p.TokenSecret != ownID || !p.KeptSeparate && p.Result.Chats != 3 {
				t.Fatalf("the file says %+v", p)
			}
			if serve.Personal().TokenSecret != ownID {
				t.Error("serve does not know the token it kept")
			}
		})
	}
	// A file that is gone, or no longer readable, does not make serve forget.
	for _, body := range []string{"", "{"} {
		serve, data := newStore(t)
		initShaped(t, serve, false)
		if _, err := serve.RecordCombined(boxID); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(data, PersonalFile)
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		if body != "" {
			if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := serve.SaveCombineResult(true, CombineResult{}); err != nil {
			t.Fatal(err)
		}
		if p := ReadPersonal(data); !p.Combined || p.TokenSecret != boxID || !p.Done {
			t.Fatalf("with %q there: %+v", body, p)
		}
	}
}

// Two processes at once: no write is lost between the other's read and write.
func TestPersonalWritesTakeTurns(t *testing.T) {
	serve, data := newStore(t)
	initShaped(t, serve, false)
	if _, err := serve.RecordCombined(""); err != nil {
		t.Fatal(err)
	}
	init := reopen(t, serve, data)
	done := make(chan error, 1)
	go func() {
		var err error
		for i := 0; i < 50 && err == nil; i++ {
			err = serve.SaveCombineResult(false, CombineResult{Chats: i})
		}
		done <- err
	}()
	for i := range 50 {
		id := ""
		if i%2 == 1 {
			id = ownID
		}
		if _, err := init.SetDefaultToken(id); err != nil {
			t.Fatal(err)
		}
		if p := ReadPersonal(data); p.TokenSecret != id {
			t.Fatalf("write %d was lost: %+v", i, p)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if p := ReadPersonal(data); p.Result.Chats != 49 {
		t.Fatalf("%+v", p)
	}
}

func TestLoginAside(t *testing.T) {
	s, data := newStore(t)
	if _, err := s.SetDefaultToken(ownID); err != nil {
		t.Fatal(err)
	}
	set := func(s *Store, scope, mark string) {
		t.Helper()
		if err := s.SetLoginAside(scope, mark); err != nil {
			t.Fatal(err)
		}
	}
	set(s, "a", "m1")
	before, err := s.Resolve(Default)
	if err != nil {
		t.Fatal(err)
	}
	set(s, "b", "m2")
	if len(before.LoginAside) != 1 {
		t.Fatalf("an answer given before changed: %v", before.LoginAside)
	}
	s2 := reopen(t, s, data)
	r, err := s2.Resolve(Default)
	if err != nil || !maps.Equal(r.LoginAside, map[string]string{"a": "m1", "b": "m2"}) || r.TokenSecret != ownID {
		t.Fatalf("reopened: %+v, %v", r, err)
	}
	// Another sign-in was seen, but the person set that one aside meanwhile.
	if dropped, err := s2.DropLoginAside("a", "m0"); err != nil || dropped || s2.Personal().LoginAside["a"] != "m1" {
		t.Fatalf("dropped another mark: %+v, %v", s2.Personal(), err)
	}
	if dropped, err := s2.DropLoginAside("a", "m1"); err != nil || !dropped || !maps.Equal(s2.Personal().LoginAside, map[string]string{"b": "m2"}) {
		t.Fatalf("dropped: %+v, %v", s2.Personal(), err)
	}
	if err := s2.ClearLoginAside(); err != nil || len(s2.Personal().LoginAside) != 0 || s2.Personal().TokenSecret != ownID {
		t.Fatalf("taken back: %+v, %v", s2.Personal(), err)
	}
	// Without the token nothing stands in for the sign-in.
	set(s2, "a", "m2")
	if r, err := s2.SetDefaultToken(""); err != nil || len(r.LoginAside) != 0 {
		t.Fatalf("no token: %+v, %v", r, err)
	}
	// It was removed while the person pressed the button: a token saved later must
	// not take over from the login without another press.
	if err := s2.SetLoginAside("a", "m2"); !errors.Is(err, ErrNoToken) || len(s2.Personal().LoginAside) != 0 {
		t.Fatalf("set aside for no token: %v, %+v", err, s2.Personal())
	}
}
