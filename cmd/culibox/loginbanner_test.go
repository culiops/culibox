package main

import (
	"strings"
	"testing"
)

func TestLoginBanner(t *testing.T) {
	b := loginBanner("http://127.0.0.1:8899/login#token=T", "", "/d/login.token")
	want := "\nculibox: open http://127.0.0.1:8899/login#token=T\n           (token stored in /d/login.token)\n           Open it in a browser and choose New session.\n\n"
	if b != want {
		t.Fatalf("%q", b)
	}
	if b := loginBanner("u", "h", "p"); !strings.Contains(b, "u\n           (h)\n") {
		t.Fatalf("the hint stays on its own line: %q", b)
	}
}
