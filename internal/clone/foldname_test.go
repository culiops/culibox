package clone

import (
	"fmt"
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

// Each rule that holds back a file by its name, asked about a spelling that is the
// same file on a disk that ignores case, but not letter by letter (#477).
func TestMergeRefusesFoldedNames(t *testing.T) {
	t.Parallel()
	const nfc, nfd = "r\u00e9gles", "re\u0301gles"
	for name, tc := range map[string]struct {
		host map[string]string
		box  string
		dirs []string // program folders, below the repo
	}{
		"a denied folder at the top": {box: ".con\ufb01g/x"},
		"a denied file name":         {box: "sub/\ufb02ake.nix"},
		"a denied name pattern":      {box: ".aide\u200dr.conf"},
		"a CLAUDE.md import":         {host: map[string]string{"CLAUDE.md": "@docs/" + nfc + ".md\n", "docs/" + nfc + ".md": "x\n"}, box: "docs/" + nfd + ".md"},
		"a script a config names":    {host: map[string]string{".envrc": "./" + nfc + "/run.sh\n", nfc + "/run.sh": "x\n"}, box: nfd + "/run.sh"},
		"a bare word of a config":    {host: map[string]string{".mcp.json": `{"mcpServers":{"a":{"command":"python3","args":["strasse"]}}}`}, box: "stra\u00dfe"},
		"a bare word outside ASCII":  {host: map[string]string{".mcp.json": `{"mcpServers":{"a":{"command":"python3","args":["` + nfc + `"]}}}`}, box: nfd},
		"a module outside ASCII":     {host: map[string]string{".mcp.json": `{"mcpServers":{"a":{"command":"python3","args":["-m","` + nfc + `.main"]}}}`}, box: nfd + "/helper.py"},
		"a program folder":           {box: nfd + "/tool.txt", dirs: []string{nfc}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newMergeFx(t, "main")
			if tc.host != nil {
				x.commit("host", tc.host)
			}
			x.box("main", map[string]string{tc.box: "b\n"})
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
		f.touches("t\u00e0i li\u1ec7u/h\u01b0\u1edbng d\u1eabn.md")
	}
}

func BenchmarkFoldEqASCII(b *testing.B) {
	for b.Loop() {
		foldEq("some-ordinary-name.go", "CLAUDE.local.md")
	}
}
