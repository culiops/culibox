package library

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/bundle"
)

// TestFolderWords holds the Go words of a folder of programs to the plan's Words
// table (docs/handover/box/2026-12-11-library-3a-plan.md). Every text here is
// typed from the table, not read from the code.
//
// W34 (auditlog) is held by TestDescribeLibraryFolder there and, for the path,
// by TestAuditFolderSource in web. W28 (config), W32 (session) and W33 (box) are built from box.ToolFolderKind and
// this package cannot reach them: their own packages' tests hold the whole sentence, and
// the kind's name is held here.
func TestFolderWords(t *testing.T) {
	type word struct{ row, got, want string }
	words := []word{
		{"W1", box.ToolFolderKind, "program folder"},
		{"W8", FolderWritableFormat, "A box can change files here: this folder %s. Copy the programs to a new folder no box works in, then add that one."},
		// R1 to R13: the reasons of W7.
		{"R1", reasonFolderGone, "there is no folder at this path"},
		{"R2", reasonFolderLink, "a part of its path is a link"},
		{"R3", reasonFolderHome, "it is your home folder"},
		{"R4", reasonFolderHoldsHome, "it holds your home folder"},
		{"R5", reasonFolderSystem, "it is a system folder or one boxes use for themselves"},
		{"R6", reasonFolderOwn, "it is part of CuliBox's own folders"},
		{"R7", reasonFolderIPC, "it holds a socket or a named pipe"},
		{"R8", reasonFolderTooLarge, "it is too large to check"},
		{"R9", reasonFolderTooMany, "it holds more than 1000 files"},
		{"R10", reasonFolderHardLink, "a file in it also has another name on this computer (a hard link)"},
		{"R11", reasonFolderMount, "another disk or folder is mounted inside it"},
		{"R12", reasonFolderOthers, "other users of this computer can change it"},
		{"R13", reasonFolderChar, "its path has a character CuliBox cannot pass to a box"},
		{"W5", FolderPathText, "Give the full path of a folder, starting with /."},
		{"W6", FolderFileText, "This is a file. Give the folder that holds it."},
		{"W7", fmt.Sprintf(FolderUnsafeFormat, "<reason>"), "CuliBox cannot use this folder: <reason>."},
		{"W23", fmt.Sprintf(FolderSameFormat, "<name>"), "The library already has this folder as <name>."},
		{"W24", fmt.Sprintf(FolderOverlapFormat, "<name>"), "This folder overlaps <name>, which is already in the library."},
		{"W38", refuseTooMany(KindFolder).Text, "The library can keep at most 64 added folders. Remove some and try again."},
		{"W8p", WritablePlace{What: "workspace", Path: "/srv/w"}.words(), "the folder a box works in (/srv/w)"},
		{"W8p", WritablePlace{What: "copy", Path: "/srv/c"}.words(), "a private copy of a repository (/srv/c)"},
		{"W8p", WritablePlace{What: "data", Path: "/srv/d"}.words(), "CuliBox's data folder (/srv/d)"},
		// The session's left-out lines, after "<name>" and the dash.
		{"W30a", bundle.FolderDrop("x", bundle.CodeFolderGone, "").Reason, "its folder is not on this machine"},
		{"W30b", bundle.FolderDrop("x", bundle.CodeFolderWritable, "").Reason, "a box can change its folder"},
		{"W30c", bundle.FolderDrop("x", bundle.CodeFolderNotShared, "").Reason, "its folder is not shared with the box VM"},
		{"W30d", bundle.ReasonFolderUnsafeFmt, "CuliBox cannot use its folder: %s"},
		{"W30e", bundle.FolderDrop("x", bundle.CodeFolderOverlap, "").Reason, "this project can already read its folder"},
	}

	// W8's "is inside / holds / is": how the folder and the place lie.
	base := filepath.Join(t.TempDir(), "work")
	if err := os.MkdirAll(filepath.Join(base, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ folder, want string }{
		{base, "is"},
		{filepath.Join(base, "tools"), "is inside"},
		{filepath.Dir(base), "holds"},
	} {
		o, err := findOverlap(c.folder, []WritablePlace{{What: "workspace", Path: base}}, noAlias{}, false)
		if err != nil {
			t.Fatal(err)
		}
		words = append(words, word{"W8", o.how, c.want})
	}

	// Drafts, mine: written after the table was approved and not in it. One
	// list, so a change to any of them has to come here.
	drafts := []word{
		{"draft", reasonFolderUnreadable, "CuliBox cannot read everything in it"},
		{"draft", reasonFolderUnsure, "CuliBox cannot check whether it overlaps %s"},
		{"draft", reasonFolderPlaceHangs, "CuliBox cannot check whether it overlaps %s, because the disk of that place does not answer"},
		{"draft", reasonFolderLinkInto, "%s in it is a link into %s, which a box can change"},
		{"draft", reasonFolderLinkLost, "CuliBox cannot tell where the link %s in it leads"},
		{"draft", FolderNotCheckedText, "CuliBox could not check this folder. The full error is in the CuliBox log."},
	}

	profile := regexp.MustCompile(`(?i)\bprofiles?\b`)
	for _, w := range append(words, drafts...) {
		if w.got != w.want {
			t.Errorf("%s: %q, want %q", w.row, w.got, w.want)
		}
		if profile.MatchString(w.got) {
			t.Errorf("%s: %q says profile", w.row, w.got)
		}
	}
}

// A reason added to foldercheck.go is a sentence a person reads: it has to be
// in one of the lists above. Read from the two sources, so that nothing has to
// remember to add it here.
func TestFolderWordsHoldEveryReason(t *testing.T) {
	parse := func(file string) *ast.File {
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	// Only what stands in the words and drafts lists is held to a text.
	listed := map[string]bool{}
	ast.Inspect(parse("folderwords_test.go"), func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		name, ok := as.Lhs[0].(*ast.Ident)
		if !ok || (name.Name != "words" && name.Name != "drafts") {
			return true
		}
		if list, ok := as.Rhs[0].(*ast.CompositeLit); ok {
			ast.Inspect(list, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					listed[id.Name] = true
				}
				return true
			})
		}
		return true
	})
	declared := 0
	ast.Inspect(parse("foldercheck.go"), func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for _, id := range spec.Names {
			if !strings.HasPrefix(id.Name, "reasonFolder") {
				continue
			}
			declared++
			if !listed[id.Name] {
				t.Errorf("%s is in no list of TestFolderWords", id.Name)
			}
		}
		return true
	})
	if declared < 17 {
		t.Fatalf("the scan found %d reasons, want R1 to R13 and the four drafts", declared)
	}
}
