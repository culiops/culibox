package web

import (
	"os"
	"regexp"
	"strconv"
	"testing"

	"github.com/culiops/culibox/internal/config"
)

// jsIntConst reads `const NAME = <int>;` from a page script, the one place the
// page writes a number the server also enforces.
func jsIntConst(t *testing.T, file, name string) int {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^const ` + name + ` = (\d+);`).FindSubmatch(b)
	if m == nil {
		t.Fatalf("%s: no `const %s = <int>;`", file, name)
	}
	n, err := strconv.Atoi(string(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// The page caps the token ticks of one entry at the number the server refuses a
// save past (#448): a drifted copy would let the page offer a tick the save then
// refuses, or refuse one the server takes.
func TestLibMaxTokensMatchesMaxPickTokens(t *testing.T) {
	if got := jsIntConst(t, "static/librarymodel.js", "LIB_MAX_TOKENS"); got != config.MaxPickTokens {
		t.Errorf("librarymodel.js LIB_MAX_TOKENS = %d, config.MaxPickTokens = %d", got, config.MaxPickTokens)
	}
}
