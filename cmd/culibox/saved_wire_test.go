package main

import (
	"os"
	"strings"
	"testing"
)

// Without this call the page has no saved prompts, and the delete of a project
// leaves its items behind. It needs the server's Profiles and CredAudit, so it
// comes after the server is made and before the handler is.
func TestServeWiresSavedPrompts(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	made := strings.Index(src, "srv := &web.Server{")
	use := strings.Index(src, "\n\tsrv.UseSaved(savedprompts.New(filepath.Join(dataDir, savedprompts.FileName)))\n")
	handler := strings.Index(src, "{Handler: srv.Handler()}")
	if made < 0 || use < made || handler < use {
		t.Errorf("server made at %d, UseSaved at %d, handler at %d: want them in this order", made, use, handler)
	}
}
