package web

import (
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/bundle"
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

// The phone editor and the project page keep only the picks of a kind in this
// list: a kind the server takes and the list lacks is turned off by the next
// save of the project.
func TestLibPickKindsMatchConfig(t *testing.T) {
	b, err := os.ReadFile("static/librarymodel.js")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^const LIB_PICK_KINDS = \[([^\]]*)\];`).FindSubmatch(b)
	if m == nil {
		t.Fatal("static/librarymodel.js: no `const LIB_PICK_KINDS = [...];`")
	}
	var got []string
	for _, k := range strings.Split(string(m[1]), ",") {
		got = append(got, strings.Trim(strings.TrimSpace(k), `"`))
	}
	if !slices.Equal(got, config.LibraryPickKinds) {
		t.Errorf("librarymodel.js LIB_PICK_KINDS = %v, config.LibraryPickKinds = %v", got, config.LibraryPickKinds)
	}
}

// The page words these left-out folders by their code, the running session's
// rail by the server's reason: one sentence each.
func TestFolderLeftOutWordsMatchThePage(t *testing.T) {
	b, err := os.ReadFile("static/accessmodel.js")
	if err != nil {
		t.Fatal(err)
	}
	for name, code := range map[string]string{
		"ACC_FOLDER_GONE_LINE": bundle.CodeFolderGone, "ACC_FOLDER_WRITABLE_LINE": bundle.CodeFolderWritable,
		"ACC_FOLDER_NOT_SHARED_LINE": bundle.CodeFolderNotShared, "ACC_FOLDER_OVERLAP_LINE": bundle.CodeFolderOverlap,
	} {
		if line := "const " + name + " = " + strconv.Quote(bundle.FolderDrop("x", code, "").Reason) + ";"; !strings.Contains(string(b), line) {
			t.Errorf("accessmodel.js has no line %s", line)
		}
		if !strings.Contains(string(b), "case "+strconv.Quote(code)+": return name + \" \\u2014 \" + "+name+";") {
			t.Errorf("accessmodel.js does not show %s for %s", name, code)
		}
	}
	if !strings.Contains(string(b), "case "+strconv.Quote(bundle.CodeFolderUnsafe)+": return name + \" \\u2014 \" + (it.reason") {
		t.Error("accessmodel.js does not show the reason of a folder CuliBox cannot use")
	}
}
