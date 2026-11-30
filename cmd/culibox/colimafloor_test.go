package main

import (
	"bytes"
	"strings"
	"testing"
)

// box setup refuses colima below the floor and warns on an unreadable
// version (#368).
func TestBoxSetupColimaFloor(t *testing.T) {
	for _, c := range []struct {
		v      string
		ok     bool
		prefix string
	}{
		{"0.8.1", false, "FAIL colima"},
		{"0.10.1", false, "FAIL colima"},
		{"0.10.2", true, ""},
		{"0.10.3", true, ""},
		{"", true, "WARN colima"},
		{"garbage", true, "WARN colima"},
	} {
		var b bytes.Buffer
		if got := boxSetupColimaFloor(c.v, false, &b); got != c.ok {
			t.Errorf("%q: ok = %v, want %v (%s)", c.v, got, c.ok, b.String())
		}
		if c.prefix == "" && b.Len() != 0 {
			t.Errorf("%q: want no line, got %q", c.v, b.String())
		}
		if c.prefix != "" && !strings.HasPrefix(b.String(), c.prefix) {
			t.Errorf("%q: want %q, got %q", c.v, c.prefix, b.String())
		}
		if !c.ok && !strings.Contains(b.String(), "brew upgrade colima") {
			t.Errorf("%q: the refusal must say how to fix it: %q", c.v, b.String())
		}
	}
}

func TestBoxSetupColimaFloorNamesTheRecreateForASetUpVM(t *testing.T) {
	var b bytes.Buffer
	boxSetupColimaFloor("0.8.1", true, &b)
	if !strings.Contains(b.String(), "box setup -recreate") {
		t.Fatalf("got %q", b.String())
	}
	b.Reset()
	boxSetupColimaFloor("0.8.1", false, &b)
	if strings.Contains(b.String(), "-recreate") {
		t.Fatalf("no VM yet, no recreate: %q", b.String())
	}
}
