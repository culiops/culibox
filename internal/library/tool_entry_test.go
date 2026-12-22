package library

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/toolstore"
)

// toolEntry is an added release tool.
func toolEntry(name string) Entry {
	spec := goodTool()
	return Entry{Name: name, Kind: KindTool, Origin: OriginAdded, Source: Source{Type: SourceRelease}, Tool: &spec}
}

func TestEntryValidateTool(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(e *Entry)
		wantErr bool
	}{
		{"valid", func(e *Entry) {}, false},
		{"valid shipped with a description and a shipped-only field", func(e *Entry) {
			e.Origin, e.Description, e.Tool.Notice = OriginShipped, "Does things", toolNoticeNoSignin
		}, false},
		{"no spec", func(e *Entry) { e.Tool = nil }, true},
		{"a bad spec", func(e *Entry) { e.Tool.Version = "" }, true},
		{"a shipped-only field on an added tool", func(e *Entry) { e.Tool.Env = toolEnvGcloud }, true},
		{"no source type", func(e *Entry) { e.Source.Type = "" }, true},
		{"a url source", func(e *Entry) { e.Source = Source{Type: "url", URL: "https://example.com/x"} }, true},
		{"a host source", func(e *Entry) { e.Source = Source{Type: SourceHost, Path: "~/tool"} }, true},
		{"a folder source", func(e *Entry) { e.Source = Source{Type: SourceFolder, Path: "/srv/tool"} }, true},
		{"a url on the release source", func(e *Entry) { e.Source.URL = "https://example.com/x" }, true},
		{"a repo on the release source", func(e *Entry) { e.Source.Repo = "github.com/o/r" }, true},
		{"a path on the release source", func(e *Entry) { e.Source.Path = "/srv/tool" }, true},
		{"a command on the release source", func(e *Entry) { e.Source.Command = "x" }, true},
		{"args on the release source", func(e *Entry) { e.Source.Args = []string{"x"} }, true},
		{"follows on the release source", func(e *Entry) { e.Source.Follows = &Follows{Kind: "tag", Name: "v1"} }, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := toolEntry("mytool")
			c.mutate(&e)
			if err := e.Validate(); (err != nil) != c.wantErr {
				t.Fatalf("Validate() err = %v, wantErr %v", err, c.wantErr)
			}
		})
	}
}

// Only a tool has a release source or a tool spec.
func TestEntryValidateToolFieldsOnOtherKinds(t *testing.T) {
	others := map[string]Entry{
		"skill":  skillEntry("s", 'a'),
		"plugin": pluginEntry("p", 'a'),
		"mcp":    mcpEntry("m"),
		"folder": folderEntry("f"),
		"app":    {Name: "a", Kind: KindApp, Origin: OriginShipped, Source: Source{Type: SourceBuiltin}},
	}
	for name, e := range others {
		if err := e.Validate(); err != nil {
			t.Fatalf("%s: the base entry is invalid: %v", name, err)
		}
		withSpec := e
		spec := goodTool()
		withSpec.Tool = &spec
		if err := withSpec.Validate(); err == nil {
			t.Errorf("%s: a tool spec accepted", name)
		}
		e.Source = Source{Type: SourceRelease}
		if err := e.Validate(); err == nil {
			t.Errorf("%s: a release source accepted", name)
		}
	}
}

func TestStoreAddsATool(t *testing.T) {
	ts := newTestStore(t)
	if err := ts.Add(toolEntry("mytool"), ts.stage(t, "t"), "a"); err == nil {
		t.Fatal("a tool entry was added with staged files")
	}
	if err := ts.Add(toolEntry("mytool"), "", "a"); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(ts.data, nil, nil)
	if err != nil || s2.LoadErr() != nil {
		t.Fatalf("Open = %v, LoadErr = %v", err, s2.LoadErr())
	}
	got, ok := s2.Get(KindTool, "mytool")
	want := toolEntry("mytool")
	want.Added = &Added{At: fixedNow, By: "a"}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("the tool row read back as %+v, %v", got, ok)
	}

	// The same number of added entries as the other one-row kinds.
	for i := range MaxPerKind - 1 {
		if err := ts.Add(toolEntry(fmt.Sprintf("t%d", i)), "", "a"); err != nil {
			t.Fatalf("tool %d: %v", i+2, err)
		}
	}
	if err := ts.Add(toolEntry("one-more"), "", "a"); !errors.Is(err, ErrTooMany) {
		t.Errorf("tool %d = %v, want ErrTooMany", MaxPerKind+1, err)
	}
	if err := ts.Remove(KindTool, "mytool", "a"); err != nil {
		t.Fatal(err)
	}
	if _, ok := ts.Get(KindTool, "mytool"); ok {
		t.Error("the removed tool is still there")
	}
}

func TestStoreCloneCopiesTool(t *testing.T) {
	ts := newTestStore(t)
	spec := goodTool()
	spec.Hosts = []string{"a.example.com"}
	in := toolEntry("mytool")
	in.Tool = &spec
	if err := ts.Add(in, "", "a"); err != nil {
		t.Fatal(err)
	}
	// Neither the caller's entry nor a listed one shares memory with the store.
	spec.Version, spec.Files[0].Size = "changed", 999
	listed, ok := ts.Get(KindTool, "mytool")
	if !ok {
		t.Fatal("mytool is not there")
	}
	listed.Tool.Version = "changed"
	listed.Tool.Files[0].URL = "changed"
	listed.Tool.Programs[0].Name = "changed"
	listed.Tool.Hosts[0] = "changed"
	want := goodTool()
	want.Hosts = []string{"a.example.com"}
	again, _ := ts.Get(KindTool, "mytool")
	if !reflect.DeepEqual(*again.Tool, want) {
		t.Errorf("the store's tool changed: %+v", *again.Tool)
	}
}

// 7 is written only while a tool entry is there; a file with none reads as
// before by a build that does not know the kind.
func TestStoreFormatFollowsTools(t *testing.T) {
	ts := newTestStore(t)
	version := func(want int, what string) {
		t.Helper()
		if v := fileVersion(t, ts.data); v != want {
			t.Errorf("%s: version %d, want %d", what, v, want)
		}
	}
	if FormatVersion != 7 {
		t.Fatalf("FormatVersion = %d, want 7", FormatVersion)
	}
	if err := ts.Add(mcpEntry("plain"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if err := ts.Add(toolEntry("mytool"), "", "a"); err != nil {
		t.Fatal(err)
	}
	version(7, "a tool")
	if err := ts.Add(folderEntry("ops-bin"), "", "a"); err != nil {
		t.Fatal(err)
	}
	version(7, "a tool and a folder")

	file := filepath.Join(ts.data, DirName, FileName)
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		was := FormatVersion
		FormatVersion = 6
		defer func() { FormatVersion = was }()
		old, err := Open(ts.data, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !errors.Is(old.LoadErr(), ErrNewerFile) || errors.Is(old.LoadErr(), ErrCorrupt) {
			t.Errorf("a format-6 build: LoadErr = %v, want ErrNewerFile and not ErrCorrupt", old.LoadErr())
		}
		if err := old.Remove(KindMCP, "plain", "a"); !errors.Is(err, ErrNewerFile) {
			t.Errorf("a format-6 build removed from the file: %v", err)
		}
	}()
	if after, err := os.ReadFile(file); err != nil || string(after) != string(before) {
		t.Errorf("the older build rewrote the file: %v\n%s", err, after)
	}

	if err := ts.Remove(KindTool, "mytool", "a"); err != nil {
		t.Fatal(err)
	}
	version(6, "after the tool is removed, the folder stays")
	if err := os.WriteFile(file, []byte(`{"version":8,"entries":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(ts.data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(s2.LoadErr(), ErrNewerFile) {
		t.Errorf("version 8: LoadErr = %v, want ErrNewerFile", s2.LoadErr())
	}
}

// A kept row (one this build does not load) of a tool keeps the file at 7.
func TestStoreKeptToolRowKeepsVersion7(t *testing.T) {
	ts := newTestStore(t)
	ts.kept = append(ts.kept, []byte(`{"name":"later","kind":"tool"}`))
	if err := ts.Add(mcpEntry("plain"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 7 {
		t.Errorf("a kept tool row: version %d, want 7", v)
	}
}

// A check is never staged for a tool yet, and one must not fall through to the
// skills add.
func TestServiceAddDoesNotAddAToolAsSkills(t *testing.T) {
	env := newSvcEnv(t)
	env.Service.checks["c1"] = &check{id: "c1", kind: KindTool, at: *env.now}
	added, err := env.Add(context.Background(), "c1", AddPick{Name: "mytool"}, "a")
	var ref *Refusal
	if err == nil || len(added) != 0 || errors.As(err, &ref) && ref.Code == "no_skill" {
		t.Fatalf("Add of a tool check = %v, %v", added, err)
	}
}

func TestRefuseTooManyTools(t *testing.T) {
	want := fmt.Sprintf(TooManyFormat, MaxPerKind, "tools")
	if got := refuseTooMany(KindTool).Text; got != want {
		t.Errorf("refuseTooMany(tool) = %q, want %q", got, want)
	}
}

// Until tools are composed, a pick of one is one line and nothing else: in the
// library or not, and whatever the entry of that name looks like.
func TestResolveToolPickIsNeverAnMCPServer(t *testing.T) {
	picks := []config.LibraryPick{{Kind: "tool", Name: "mytool"}}
	for name, entries := range map[string][]Entry{
		"the tool is in the library": {toolEntry("mytool")},
		"the tool is gone":           nil,
		"an mcp server of the name":  {mcpEntry("mytool")},
	} {
		got := Resolve(entries, picks, nil, nil, "agentbox-env", ResolveEnv{})
		want := SessionSet{Drops: []bundle.Drop{{Kind: "tool", Name: "mytool", Entry: "mytool", Code: "tool_missing", Reason: "not installed yet"}}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}

// toolstore does not import the Library, so it holds its own copy of each rule
// the two share. These pin the copies.
func TestToolstoreNameRuleMatchesLibrary(t *testing.T) {
	if toolstore.NamePattern != NamePattern {
		t.Errorf("toolstore entry name %q, library %q", toolstore.NamePattern, NamePattern)
	}
}

func TestToolstoreProgramRuleMatchesLibrary(t *testing.T) {
	if toolProgramRE.String() != toolstore.ProgramNamePattern {
		t.Errorf("library program name %q, toolstore %q", toolProgramRE.String(), toolstore.ProgramNamePattern)
	}
	for _, name := range []string{"tofu", "Tool-ctl_2.0+x", "", "-x", ".x", "a b", "a/b", "a:b"} {
		lib := validToolProgram(ToolProgram{Name: name, Path: "bin/x"}) == nil
		if store := toolstore.ValidProgramName(name); lib != store {
			t.Errorf("program name %q: library %v, toolstore %v", name, lib, store)
		}
	}
}

func TestToolstorePathLimitMatchesLibrary(t *testing.T) {
	if got := toolstore.DefaultLimits().PathBytes; got != maxToolPath {
		t.Errorf("toolstore PathBytes %d, library maxToolPath %d", got, maxToolPath)
	}
}

func TestToolstoreArchsMatchLibrary(t *testing.T) {
	archs := []string{"amd64", "arm64", "386", "x86_64", "aarch64", "arm", ""}
	for _, a := range []toolstore.Arch{toolstore.ArchAMD64, toolstore.ArchARM64} {
		if !slices.Contains(archs, string(a)) {
			t.Errorf("toolstore arch %q is not in this test's list", a)
		}
	}
	for _, a := range archs {
		f := goodTool().Files[0]
		f.Arch = a
		lib := f.validate("files[0]") == nil
		if store := toolstore.ValidArch(toolstore.Arch(a)); lib != store {
			t.Errorf("arch %q: library %v, toolstore %v", a, lib, store)
		}
	}
}

// A program folder can never sit where the box mounts the store's tools.
func TestBoxToolsDirIsNoFolder(t *testing.T) {
	if bundle.BoxToolsDir != "/opt/culibox-tools" {
		t.Fatalf("BoxToolsDir = %q", bundle.BoxToolsDir)
	}
	if err := config.CheckToolFolderShape(bundle.BoxToolsDir + "/x"); err == nil {
		t.Error("a program folder under the tool mount is accepted")
	}
}
