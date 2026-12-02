package box

import (
	"reflect"
	"strings"
	"testing"
)

func TestFileIDsRoundTrip(t *testing.T) {
	a := FileID{Dev: 2049, Ino: 131074, Birth: 1796176689574270431} // the birth time travels too
	b := FileID{Dev: 64769, Ino: 18446744073709551615}
	ms := []Mount{
		{Host: "/h/a \"q\" é\nx", Box: "/h/a \"q\" é\nx", ID: &a, CheckID: true, kind: mountGuard},
		{Host: "/real/ctx", Box: "/ctx/p", ID: &b, CheckID: true},
	}
	s := encodeFileIDs(ms)
	if strings.Contains(s, "\n") {
		t.Fatalf("the label must be one line: %q", s)
	}
	got, err := decodeFileIDs(s)
	if err != nil {
		t.Fatal(err)
	}
	want := []bornID{
		{Box: ms[0].Box, Host: ms[0].Host, ID: a},
		{Box: ms[1].Box, Host: ms[1].Host, ID: b},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// A path is bytes, not text: one that is not valid UTF-8 must come back exactly,
// or Task 2's match of a recorded Box against the live mount would miss it.
func TestFileIDsRoundTripPathsThatAreNotUTF8(t *testing.T) {
	a, b := FileID{Dev: 1, Ino: 2}, FileID{Dev: 3, Ino: 4}
	ms := []Mount{
		{Host: "/h/\xff\n1", Box: "/x/\xff\n1", ID: &a, CheckID: true, kind: mountGuard},
		{Host: "/h/\xfe", Box: "/x/\xfe", ID: &b, CheckID: true, kind: mountGuard},
	}
	s := encodeFileIDs(ms)
	if strings.Contains(s, "\n") {
		t.Fatalf("the label must be one line: %q", s)
	}
	got, err := decodeFileIDs(s)
	if err != nil {
		t.Fatal(err)
	}
	want := []bornID{
		{Box: "/x/\xff\n1", Host: "/h/\xff\n1", ID: a},
		{Box: "/x/\xfe", Host: "/h/\xfe", ID: b},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
	if got[0].Box == got[1].Box || got[0].Host == got[1].Host {
		t.Fatalf("two different invalid paths collapsed: %#v", got)
	}
}

func TestFileIDsSkipTheWorkspaceAndUncheckedMounts(t *testing.T) {
	id := FileID{Dev: 1, Ino: 2}
	ms := []Mount{
		{Host: "/w", Box: "/w", ID: &id, CheckID: true, kind: mountWorkspace},
		{Host: "/unchecked", Box: "/unchecked", ID: &id},
		{Host: "/noid", Box: "/noid", CheckID: true},
	}
	// Still a record: an empty one, so the box is not taken for an older
	// CuliBox's (reuseRecord).
	if s := encodeFileIDs(ms); s != "[]" {
		t.Fatalf("nothing to record, got %q, want []", s)
	}
	kept := append(ms, Mount{Host: "/g", Box: "/g", ID: &id, CheckID: true, kind: mountGuard})
	got, err := decodeFileIDs(encodeFileIDs(kept))
	if err != nil {
		t.Fatal(err)
	}
	if want := []bornID{{Box: "/g", Host: "/g", ID: id}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("only the guard is recorded: got %+v, want %+v", got, want)
	}
}

func TestDecodeFileIDsRejectsGarbage(t *testing.T) {
	for _, s := range []string{"{", `[{"b":"L3g=","h":"L3g=","i":"nope"}]`, `[{"b":"not base64!","h":"L3g=","i":"1:2"}]`,
		`[{"b":"L3g=","h":"L3g=","i":"1:2","t":-5}]`, `[{"b":"L3g=","h":"L3g=","i":"1:2","t":"5"}]`} {
		if got, err := decodeFileIDs(s); err == nil {
			t.Fatalf("%q must fail, got %+v", s, got)
		}
	}
}

func TestRunArgsCarryTheFileIDsLabel(t *testing.T) {
	m := newTestManager(t)
	id := FileID{Dev: 7, Ino: 9}
	guard := Mount{Host: "/w/.git/config", Box: "/w/.git/config", ID: &id, CheckID: true, kind: mountGuard}
	label := LabelFileIDs + "=" + encodeFileIDs([]Mount{guard})

	with := m.runArgs("ab-box-x", "/w", []Mount{guard}, false, false, "", DefaultMemory, "", nil)
	found := false
	for i, a := range with {
		if a == "--label" && i+1 < len(with) && with[i+1] == label {
			found = true
		}
	}
	if !found {
		t.Fatalf("want --label %s in %v", label, with)
	}

	// With no checked mount the label is still there, empty: every box this
	// build makes carries it, and one without it is an older CuliBox's.
	without := m.runArgs("ab-box-x", "/w", []Mount{{Host: "/h", Box: "/b"}}, false, false, "", DefaultMemory, "", nil)
	if !containsPair(without, "--label", LabelFileIDs+"=[]") {
		t.Fatalf("no checked mount, want an empty record: %v", without)
	}
}
