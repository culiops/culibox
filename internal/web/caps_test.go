package web

import (
	"os"
	"regexp"
	"strconv"
	"testing"

	"github.com/culiops/culibox/internal/broker"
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

// The page's left-out line for a remote server past the session's pipe cap
// names the number the broker refuses a session's stream past (#448).
func TestAccPipeCapMatchesBroker(t *testing.T) {
	if got := jsIntConst(t, "static/accessmodel.js", "ACC_PIPE_CAP"); got != broker.MCPStreamsPerSession {
		t.Errorf("accessmodel.js ACC_PIPE_CAP = %d, broker.MCPStreamsPerSession = %d", got, broker.MCPStreamsPerSession)
	}
}
