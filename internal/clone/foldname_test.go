package clone

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"
)

// Names a disk that ignores letter case treats as one (#477): one letter that
// folds to two, a letter with its accent as one character or two, a character
// the comparison skips. APFS and a case-folding ext4 differ in detail; a pair
// here is one name on at least one of them.
func TestFoldEq(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ a, b string }{
		{"CLAUDE.md", "claude.MD"},
		{"settings", "\u017fettings"},          // long s
		{"hooks", "hoo\u212as"},                // Kelvin sign
		{"stra\u00dfe", "STRASSE"},             // sharp s
		{"stra\u1e9ee", "strasse"},             // capital sharp s
		{"config.fish", "con\ufb01g.\ufb01sh"}, // fi ligature
		{"office", "o\ufb03ce"},                // ffi ligature
		{"first", "fir\ufb05"},                 // long s t ligature
		{"caf\u00e9", "cafe\u0301"},            // composed, decomposed
		{"CAF\u00c9", "cafe\u0301"},            //
		{"\u1f80", "\u1f00\u03b9"},             // iota subscript
		{"\u0130x", "i\u0307x"},                // capital I with dot
		{"\u03a3", "\u03c2"},                   // sigma, final sigma
		{".git", ".g\u200dit"},                 // zero width joiner: skipped by HFS+ and ext4
		{".envrc", ".env\ufeffrc"},             //
	} {
		if !foldEq(tc.a, tc.b) || !foldEq(tc.b, tc.a) || foldKey(tc.a) != foldKey(tc.b) {
			t.Errorf("%+q and %+q: not one name (keys %+q, %+q)", tc.a, tc.b, foldKey(tc.a), foldKey(tc.b))
		}
		if !foldPrefix([]string{"x", tc.a}, []string{"X", tc.b, "y"}) {
			t.Errorf("foldPrefix does not see %+q as %+q", tc.a, tc.b)
		}
	}
	for _, tc := range []struct{ a, b string }{
		{"cafe", "caf\u00e9"}, {"strase", "stra\u00dfe"}, {"a", "b"}, {"", "a"},
		{"\u0131", "i"}, // dotless i is its own letter
		{"a\xff", "a"},
	} {
		if foldEq(tc.a, tc.b) || foldKey(tc.a) == foldKey(tc.b) {
			t.Errorf("%+q and %+q: one name", tc.a, tc.b)
		}
	}
}

// The full folding never loses a pair the letter by letter one had, a key is its
// own key, and it leaves the separators of a path and the signs of a pattern be.
func TestFoldKeyCoversSimpleFolding(t *testing.T) {
	t.Parallel()
	for r := rune(1); r < 0x20000; r++ { // no letter with a case lies above
		if r >= 0xd800 && r <= 0xdfff {
			continue
		}
		k := foldKey(string(r))
		if f := unicode.SimpleFold(r); f != r && foldKey(string(f)) != k {
			t.Errorf("%U and %U: keys %+q and %+q", r, f, k, foldKey(string(f)))
		}
		if foldKey(k) != k {
			t.Errorf("%U: the key %+q has another key %+q", r, k, foldKey(k))
		}
		if r > 0x7f && strings.ContainsAny(k, `/*?[]\-^`) {
			t.Errorf("%U: the key %+q has a separator or a pattern sign", r, k)
		}
	}
	for _, s := range []string{"a/B", "*.Toml", `[!A-c]?\`} {
		if got := foldKey(s); got != strings.ToLower(s) {
			t.Errorf("foldKey(%q) = %q", s, got)
		}
	}
}

// boxAsSpelled points refs/heads/box/<name> at a commit that adds the file rel
// under exactly that name, as a box on Linux makes it. It does not go through the
// disk: on macOS two spellings are one file there, and git composes the accents.
func (x *mergeFx) boxAsSpelled(name, rel string) {
	x.t.Helper()
	src := filepath.Join(x.t.TempDir(), "f")
	if err := os.WriteFile(src, []byte("b\n"), 0o644); err != nil {
		x.t.Fatal(err)
	}
	blob := x.out("hash-object", "-w", "--no-filters", src)
	x.out("-c", "core.precomposeunicode=false", "update-index", "--add", "--cacheinfo", "100644,"+blob+","+rel)
	sha := x.out("commit-tree", "-m", "box", "-p", "HEAD", x.out("write-tree"))
	x.out("reset", "-q") // the index alone was changed
	x.out("update-ref", "refs/heads/box/"+name, sha)
	if got := x.out("diff-tree", "-r", "-z", "--name-only", "HEAD", sha); got != rel+"\x00" {
		x.t.Fatalf("the box's commit has %+q, want %+q", got, rel)
	}
}

// Each rule that holds back a file by its name, asked about a spelling that is the
// same file on a disk that ignores case, but not letter by letter (#477).
func TestMergeRefusesFoldedNames(t *testing.T) {
	t.Parallel()
	const nfc, nfd = "r\u00e9gles", "re\u0301gles"
	const joined = "\u0645\u06cc\u200c\u0631\u0648\u062f" // a Persian word, with the joiner it is written with
	for name, tc := range map[string]struct {
		host map[string]string
		box  string
		dirs []string // program folders, below the repo

		config []string // one setting of the repo's git config
	}{
		"a denied folder at the top": {box: ".con\ufb01g/x"},
		"a denied file name":         {box: "sub/\ufb02ake.nix"},
		"a denied name pattern":      {box: ".aide\u200dr.conf"},
		"a CLAUDE.md import":         {host: map[string]string{"CLAUDE.md": "@docs/" + nfc + ".md\n", "docs/" + nfc + ".md": "x\n"}, box: "docs/" + nfd + ".md"},
		"a script a config names":    {host: map[string]string{".envrc": "./" + nfc + "/run.sh\n", nfc + "/run.sh": "x\n"}, box: nfd + "/run.sh"},
		"a bare word of a config":    {host: map[string]string{".mcp.json": `{"mcpServers":{"a":{"command":"python3","args":["strasse"]}}}`}, box: "stra\u00dfe"},
		"a bare word outside ASCII":  {host: map[string]string{".mcp.json": `{"mcpServers":{"a":{"command":"python3","args":["` + nfc + `"]}}}`}, box: nfd},
		"a module outside ASCII":     {host: map[string]string{".mcp.json": `{"mcpServers":{"a":{"command":"python3","args":["-m","` + nfc + `.main"]}}}`}, box: nfd + "/helper.py"},
		"the git folder":             {box: ".g\u00adit/info/attributes"},
		"the git folder, below":      {box: "sub/.git\ufe0f/commondir"},
		"a denied folder anywhere":   {box: "sub/.c\u200dlaude/x"},
		"a denied path at the top":   {box: ".github/in\u017ftructions/x.md"},
		"a word with a joiner":       {host: map[string]string{".mcp.json": `{"mcpServers":{"a":{"command":"python3","args":["` + joined + `"]}}}`}, box: joined + "/__main__.py"},
		"a word with a sign":         {host: map[string]string{".mcp.json": `{"mcpServers":{"a":{"command":"python3","args":["a\u00b7b"]}}}`}, box: "a\u00b7b/__main__.py"},
		"a task include":             {host: map[string]string{".claude/settings.json": hookSettings("task lint"), "Taskfile.yml": "version: '3'\nincludes:\n  " + nfc + ": ./sub/Taskfile.yml\n", "sub/Taskfile.yml": "tasks:\n  lint:\n    cmds:\n      - ./inc/x.sh\n"}, box: "inc/x.sh"},
		"a one line task":            {host: map[string]string{".claude/settings.json": hookSettings("task lint"), "Taskfile.yml": "tasks:\n  " + nfc + ": ./one/x.sh\n"}, box: "one/x.sh"},
		"a hooks folder":             {box: nfd + "/pre-commit", config: []string{"core.hooksPath", nfc}},
		"a file git reads":           {box: nfd + "/ignore", config: []string{"include.path", "../" + nfc + "/ignore"}},
		"a program folder":           {box: nfd + "/tool.txt", dirs: []string{nfc}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newMergeFx(t, "main")
			if tc.host != nil {
				x.commit("host", tc.host)
			}
			if tc.config != nil {
				fixtureGit(t, x.of, append([]string{"config"}, tc.config...)...)
			}
			x.boxAsSpelled("main", tc.box)
			var dirs []string
			for _, d := range tc.dirs {
				dirs = append(dirs, filepath.Join(x.of, d))
			}
			res := x.runTools(&auditRec{}, dirs...)
			wantMergeReason(t, res, MergeGuarded)
			if !slices.Contains(res.Paths, sanitize(tc.box)) {
				t.Errorf("Paths = %+q, want %+q", res.Paths, tc.box)
			}
		})
	}
}

func TestDocsNameRulesFoldNames(t *testing.T) {
	t.Parallel()
	if !underShare("re\u0301gles/a.md", []string{"r\u00e9gles"}) {
		t.Error("a share in another Unicode form is not seen")
	}
	if !agentInstructionName("CLAUDE.\u200dmd") {
		t.Error("an instruction file with a skipped character is not seen")
	}
	for _, rel := range []string{"\u00ad.clinerules/b.md", "a/\u2060.x/b.md"} {
		if !hasDotComponent(rel) {
			t.Errorf("%+q: the hidden folder is not seen", rel)
		}
	}
	if !agentInstructionName("rules.\u200dmdc") || !skipDocsDir("node_module\u017f") || !dotDirWanted(".c\u200dlaude") {
		t.Error("a name in another spelling is not seen")
	}
}

func TestHostNamesInAnotherSpelling(t *testing.T) {
	t.Parallel()
	const nfc, nfd = "r\u00e9gles", "re\u0301gles"
	if !matchesProject("/home/user/"+nfd+"/", []string{"/home/user/" + nfc}) {
		t.Error("the project's entry in the user's Claude Code config is not found")
	}
	if !namedInUse(map[string]bool{"refs/heads/box/" + nfc: true}, "refs/heads/box/"+nfd) {
		t.Error("the checked-out branch is not seen")
	}
	if got := hookScanDirs([]string{nfc, nfd}); len(got) != 2 {
		t.Errorf("hookScanDirs = %+q", got)
	}
	var r toolRule
	r.addPath(toolRepo{paths: [][]string{{"w", nfc}}}, "/w/"+nfd+"/Tools")
	if len(r.under) != 1 || !slices.Equal(r.under[0], []string{"tools"}) {
		t.Errorf("addPath: %+q", r.under)
	}
	// The answer is used to open files, so it keeps the spelling it was given.
	for _, tc := range [][3]string{
		{"/W/" + nfc, "/w/" + nfd + "/\u2764\ufe0f/Hooks", "\u2764\ufe0f/Hooks"},
		{"/W/" + nfc, "/w/" + nfd, "."},
		{"/W/" + nfc, "/w/other", ""},
	} {
		if got := absInside(tc[0], tc[1]); got != tc[2] {
			t.Errorf("absInside(%+q, %+q) = %+q, want %+q", tc[0], tc[1], got, tc[2])
		}
	}
}

// A check that ran out of time refuses nothing by itself: it is an error, so the
// merge does not happen.
func TestDenyFirstStopsWithTheContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	asked := 0
	got, err := denyFirst(ctx, []mergeEntry{{path: "a"}, {path: "b"}}, 3, func(mergeEntry) bool { asked++; cancel(); return false })
	if !errors.Is(err, context.Canceled) || got != nil || asked != 1 {
		t.Fatalf("got %q, %v after %d questions", got, err, asked)
	}
}

// A range of many names outside ASCII against a full list of named paths stays
// cheap: the merge has a time limit.
func BenchmarkTouchesNonASCII(b *testing.B) {
	var list []string
	for i := range 2048 {
		list = append(list, fmt.Sprintf("dir%d/Script-%d.sh", i, i))
	}
	f := foldPaths(list)
	for b.Loop() {
		f.touches(foldComps("t\u00e0i li\u1ec7u/h\u01b0\u1edbng d\u1eabn.md"))
	}
}

func BenchmarkFoldEqASCII(b *testing.B) {
	for b.Loop() {
		foldEq("some-ordinary-name.go", "CLAUDE.local.md")
	}
}

// One long name outside ASCII, asked of every rule: it is keyed once.
func BenchmarkKindLongName(b *testing.B) {
	r := &hostRules{gc: &gitConfigScan{}, rd: &refDenies{denied: func([]string) bool { return false }}, links: newLinkDenies()}
	long := strings.Repeat("\u03b1\u03b2\u03b3\u03b4/", 450) + "x" // about 4 KB
	for b.Loop() {
		r.folded = map[string][]string{}
		if k, ok := r.kind(long, false); ok {
			b.Fatal(k)
		}
	}
}
