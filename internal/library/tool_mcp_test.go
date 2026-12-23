package library

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/toolstore"
)

// toolMCP is the MCP server srv that runs the program run of the tool mytool.
func toolMCP(provider string, args ...string) Entry {
	e := Entry{Name: "srv", Kind: KindMCP, Origin: OriginAdded, Source: Source{Type: SourceTool, Tool: "mytool", Command: "run", Args: args}}
	if provider != "" {
		e.Needs = Needs{Provider: provider, ProviderLabel: "Acme"}
	}
	return e
}

// mytoolAt is what a session's box mounts for the tool of toolMCP.
func mytoolAt(vid string) ResolveEnv {
	return ResolveEnv{MCPTools: map[string]MCPTool{"mytool": {InstalledTool: InstalledTool{ToolVersion: ToolVersion{Entry: "mytool", Vid: vid}, Programs: []string{"other", "run"}}}}}
}

// The command is the program's full path in the version the box mounts: the server
// starts whether or not the tool is on the box's path, and no question goes to the
// box image, which does not have the program.
func TestResolveToolMCPAbsoluteCommand(t *testing.T) {
	entries := []Entry{toolEntry("mytool"), toolMCP("", "serve", "--stdio")}
	for vid, want := range map[string]string{"1.0-ab": "/opt/culibox-tools/mytool/1.0-ab/bin/run", "2.0-cd": "/opt/culibox-tools/mytool/2.0-cd/bin/run"} {
		got := Resolve(entries, []config.LibraryPick{mcpPick("srv", "")}, nil, noVersions, "agentbox-env", mytoolAt(vid))
		if len(got.MCP) != 1 || got.Drops != nil || got.Grants != nil {
			t.Fatalf("got %+v", got)
		}
		if s := got.MCP[0]; s.Server["command"] != want || s.Probe != "" || s.Token != "" || s.Name != "srv" || s.Entry != "srv" {
			t.Errorf("got %+v", s)
		}
	}
	if a := entries[1].Source; a.Command != "run" || !slices.Equal(a.Args, []string{"serve", "--stdio"}) {
		t.Errorf("the entry changed: %+v", a)
	}
}

func TestResolveToolMCPWithoutToken(t *testing.T) {
	for name, args := range map[string][]string{"arguments": {"serve", "--stdio"}, "none": nil} {
		got := Resolve([]Entry{toolMCP("", args...)}, []config.LibraryPick{mcpPick("srv", "")}, []config.StaticToken{tok("a", "acme", "ACME_TOKEN")}, noVersions, "agentbox-env", mytoolAt("1"))
		want := []bundle.LibServer{{Name: "srv", Entry: "srv", Server: map[string]any{"type": "stdio", "command": "/opt/culibox-tools/mytool/1/bin/run", "args": append([]string{}, args...)}}}
		if !reflect.DeepEqual(got.MCP, want) || got.Drops != nil {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}

// With a provider it starts as a shipped server does: the launcher puts the
// token's variables in its environment, and no value is in its arguments.
func TestResolveToolMCPWithToken(t *testing.T) {
	entries := []Entry{toolMCP("acme", "serve")}
	pick := []config.LibraryPick{mcpPick("srv", "")}
	tk := tok("acme-prod", "acme", "ACME_TOKEN")
	tk.Prod = true
	got := Resolve(entries, pick, []config.StaticToken{tk}, noVersions, "agentbox-env", mytoolAt("1"))
	want := []bundle.LibServer{{Name: "srv", Entry: "srv", Token: "acme-prod", Prod: true, Server: map[string]any{"type": "stdio", "command": "agentbox-env",
		"args": []string{"acme-prod", "--", "/opt/culibox-tools/mytool/1/bin/run", "serve"}}}}
	if !reflect.DeepEqual(got.MCP, want) || got.Drops != nil {
		t.Errorf("got %+v", got)
	}
	// Without a token of the provider it is left out as any server is.
	got = Resolve(entries, pick, []config.StaticToken{tok("x", "sentry", "S")}, noVersions, "agentbox-env", mytoolAt("1"))
	if len(got.MCP) != 0 || len(got.Drops) != 1 || got.Drops[0].Code != bundle.CodeCredential || got.Drops[0].Provider != "Acme" {
		t.Errorf("no token: %+v", got)
	}
}

func TestResolveToolMCPNotReady(t *testing.T) {
	drop := func(code, reason string) []bundle.Drop {
		return []bundle.Drop{{Kind: "mcp", Name: "srv", Entry: "srv", Code: code, Reason: reason}}
	}
	missing, failed, arch := bundle.ToolDrop("mytool", bundle.CodeToolMissing), bundle.ToolDrop("mytool", bundle.CodeToolFailed), bundle.ToolDrop("mytool", bundle.CodeToolArch)
	noProgram := mytoolAt("1")
	noProgram.MCPTools["mytool"] = MCPTool{InstalledTool: InstalledTool{ToolVersion: ToolVersion{Entry: "mytool", Vid: "1"}, Programs: []string{"other"}}}
	for name, c := range map[string]struct {
		env  ResolveEnv
		want []bundle.Drop
	}{
		"not installed":        {ResolveEnv{MCPTools: map[string]MCPTool{"mytool": {Drop: missing}}}, drop(missing.Code, missing.Reason)},
		"failed":               {ResolveEnv{MCPTools: map[string]MCPTool{"mytool": {Drop: failed}}}, drop(failed.Code, failed.Reason)},
		"another processor":    {ResolveEnv{MCPTools: map[string]MCPTool{"mytool": {Drop: arch}}}, drop(arch.Code, arch.Reason)},
		"not shared":           {ResolveEnv{MCPTools: map[string]MCPTool{"mytool": {Drop: NotShared(KindTool, "mytool", "mytool")}}}, drop(bundle.CodeVMNotShared, bundle.ReasonVMNotShared)},
		"program is gone":      {noProgram, drop(bundle.CodeImage, bundle.ReasonNotInBox)},
		"nobody asked":         {ResolveEnv{}, drop(bundle.CodeImage, bundle.ReasonNotInBox)},
		"another tool's place": {ResolveEnv{MCPTools: map[string]MCPTool{"mytool": {InstalledTool: InstalledTool{ToolVersion: ToolVersion{Entry: "x", Vid: "1"}, Programs: []string{"run"}}}}}, drop(bundle.CodeImage, bundle.ReasonNotInBox)},
	} {
		for _, provider := range []string{"", "acme"} {
			got := Resolve([]Entry{toolMCP(provider)}, []config.LibraryPick{mcpPick("srv", "")}, []config.StaticToken{tok("a", "acme", "T")}, noVersions, "agentbox-env", c.env)
			if len(got.MCP) != 0 || !reflect.DeepEqual(got.Drops, c.want) {
				t.Errorf("%s, provider %q: got %+v, want %+v", name, provider, got, c.want)
			}
		}
	}
}

// Two tokens are two servers of one program, and the box mounts its version once.
func TestResolveToolMCPTwoTokens(t *testing.T) {
	g := newToolEnv(t)
	if _, err := g.add("mytool", "tool"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddToolMCP("mytool", ToolMCPPick{Name: "srv", Command: "tool", Provider: "acme", ProviderLabel: "Acme"}, "web"); err != nil {
		t.Fatal(err)
	}
	picks := []config.LibraryPick{{Kind: "mcp", Name: "srv", Tokens: []string{"eu", "us"}}}
	tools, release := g.SessionTools(picks)
	defer release()
	if len(tools.Mounts) != 1 || tools.Path != nil || tools.Loaded != nil || tools.Drops != nil {
		t.Fatalf("got %+v", tools)
	}
	got := Resolve(g.st.List(), picks, []config.StaticToken{tok("eu", "acme", "T"), tok("us", "acme", "T")}, noVersions, "agentbox-env", ResolveEnv{MCPTools: tools.MCP})
	command := tools.Mounts[0].BoxBin() + "/tool"
	if !slices.Equal(serverNames(got), []string{"srv-eu", "srv-us"}) || !slices.Equal(argv(got.MCP[0]), []string{"eu", "--", command}) || !slices.Equal(argv(got.MCP[1]), []string{"us", "--", command}) {
		t.Errorf("got %+v", got)
	}
}

// SessionTools asks the store about a server's tool in the check that names the
// box, with the tool turned on in the project or not.
func TestSessionToolsOfAnMCPServer(t *testing.T) {
	g := newToolEnv(t)
	if _, err := g.add("mytool", "tool"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddToolMCP("mytool", ToolMCPPick{Name: "srv", Command: "tool"}, "web"); err != nil {
		t.Fatal(err)
	}
	srv := config.LibraryPick{Kind: "mcp", Name: "srv"}
	got, release := g.SessionTools([]config.LibraryPick{srv})
	if len(got.Mounts) != 1 || got.Path != nil || got.Drops != nil || got.MCP["mytool"].Vid != got.Mounts[0].Vid || got.MCP["mytool"].Drop.Code != "" {
		t.Errorf("not picked: %+v", got)
	}
	if other, _ := g.SessionTools([]config.LibraryPick{{Kind: "skill", Name: "srv"}, {Kind: "folder", Name: "srv"}, {Kind: "mcp", Name: "other"}}); !reflect.DeepEqual(other, SessionTools{}) {
		t.Errorf("a skill of the server's name: %+v", other)
	}
	// The store is asked once, so the server runs from the version that is mounted.
	asked := 0
	g.tools.Shared = func(string) error { asked++; return nil }
	both, release2 := g.SessionTools(append(toolPicks("mytool"), srv))
	release2()
	if asked != 1 {
		t.Errorf("asked %d times", asked)
	}
	if len(both.Mounts) != 1 || len(both.Path) != 1 || len(both.Loaded) != 1 || both.MCP["mytool"].Entry != "mytool" {
		t.Errorf("picked too: %+v", both)
	}
	g.SetTools(nil)
	if none, _ := g.SessionTools([]config.LibraryPick{srv}); none.MCP["mytool"].Drop.Code != bundle.CodeServerTool {
		t.Errorf("without a tool store: %+v", none)
	}
	g.SetTools(g.tools)
	// The hold is on the server's tool too.
	if err := g.RemoveTool("mytool", "web", func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if n := len(g.dirNames("store/amd64/mytool")); n != 1 {
		t.Errorf("%d versions left while one is held", n)
	}
	release()
	// The server is still in the Library: its line names the tool that is not.
	gone, release3 := g.SessionTools([]config.LibraryPick{srv})
	release3()
	if gone.Mounts != nil || gone.Drops != nil || gone.MCP["mytool"].Drop != bundle.ToolDrop("mytool", bundle.CodeToolGone) {
		t.Errorf("the tool is gone: %+v", gone)
	}
}

// The line of a server whose tool is not ready names the tool, in the words of the
// project editor. The tool's own line does not need to.
func TestSessionToolsNameTheServersTool(t *testing.T) {
	g := newToolEnv(t)
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	if _, err := g.add("mytool", "tool"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddToolMCP("mytool", ToolMCPPick{Name: "srv", Command: "tool"}, "web"); err != nil {
		t.Fatal(err)
	}
	picks := append(toolPicks("mytool"), config.LibraryPick{Kind: "mcp", Name: "srv"})
	want := func(name, server, toolCode string) {
		t.Helper()
		got, release := g.SessionTools(picks)
		release()
		line := Resolve(g.svcEnv.st.List(), picks, nil, noVersions, "agentbox-env", ResolveEnv{MCPTools: got.MCP}).Drops
		if len(line) != 1 || line[0] != (bundle.Drop{Kind: "mcp", Name: "srv", Entry: "srv", Code: bundle.CodeServerTool, Reason: server}) {
			t.Errorf("%s: the server's line %+v, want %q", name, line, server)
		}
		if len(got.Drops) != 1 || got.Drops[0].Name != "mytool" || got.Drops[0].Code != toolCode {
			t.Errorf("%s: the tool's line %+v, want %s", name, got.Drops, toolCode)
		}
	}
	if err := g.tools.Store.Uninstall("mytool", nil); err != nil {
		t.Fatal(err)
	}
	want("missing", "its tool mytool is not installed", bundle.CodeToolMissing)
	g.set(func() { g.fetchErr = &toolstore.Refusal{Code: toolstore.CodeDownload} })
	if err := g.InstallTool("mytool", "web"); err != nil {
		t.Fatal(err)
	}
	g.waitState("mytool", ToolFailed)
	want("failed", "the install of its tool mytool failed", bundle.CodeToolFailed)
	// It is tried again: the old failure is not the news.
	block := make(chan struct{})
	g.set(func() { g.block = block })
	if err := g.InstallTool("mytool", "web"); err != nil {
		t.Fatal(err)
	}
	want("installing", "its tool mytool is installing", bundle.CodeToolMissing)
	close(block)
	g.waitState("mytool", ToolFailed)
	g.set(func() { g.arch = toolstore.ArchARM64 })
	g.advance(2 * toolArchTime) // the processor is asked for again
	g.eventually("the new processor is known", func() bool { return g.ToolStates()["mytool"].State == ToolNoArch })
	want("processor", "its tool mytool is not available for this computer's processor", bundle.CodeToolArch)
	g.SetTools(nil)
	want("unknown", "its tool mytool is not available in this box", bundle.CodeImage)
	g.SetTools(g.tools)
}

// A tool that CuliBox cannot say anything about has a cause, which the Library tab
// shows: a session's lines show the same.
func TestSessionToolsSayWhyUnknown(t *testing.T) {
	g := newToolEnv(t)
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	if _, err := g.add("mytool", "tool"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddToolMCP("mytool", ToolMCPPick{Name: "srv", Command: "tool"}, "web"); err != nil {
		t.Fatal(err)
	}
	picks := append(toolPicks("mytool"), config.LibraryPick{Kind: "mcp", Name: "srv"})
	want := func(text string) {
		t.Helper()
		if v := g.ToolStates()["mytool"]; v.State != ToolUnknown || v.FailedText != text {
			t.Errorf("the Library tab: %+v, want %q", v, text)
		}
		got, release := g.SessionTools(picks)
		release()
		if w := []bundle.Drop{{Kind: "tool", Name: "mytool", Entry: "mytool", Code: bundle.CodeToolUnknown, Reason: text}}; !slices.Equal(got.Drops, w) {
			t.Errorf("the tool's line %+v, want %+v", got.Drops, w)
		}
		if d := got.MCP["mytool"].Drop; d.Code != bundle.CodeServerTool || d.Reason != "its tool mytool is not available in this box: "+text {
			t.Errorf("the server's line %+v", d)
		}
	}
	if err := os.WriteFile(filepath.Join(g.dir, "state.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	want(ToolStoreDamagedText)
	g.svcEnv.st.mu.Lock()
	g.svcEnv.st.kept = []json.RawMessage{json.RawMessage(`{"kind":"tool","name":"mytool"}`)}
	g.svcEnv.st.mu.Unlock()
	want(ToolNameHeldText)
}

func TestToolMCPArgsRefuseSecretShape(t *testing.T) {
	g := newToolEnv(t)
	if _, err := g.add("mytool", "tool"); err != nil {
		t.Fatal(err)
	}
	add := func(args ...string) error {
		_, err := g.AddToolMCP("mytool", ToolMCPPick{Name: "srv", Command: "tool", Args: args}, "web")
		return err
	}
	fake := "ghp_" + strings.Repeat("a", 36)
	for _, args := range [][]string{{"serve", fake}, {"--header", "Authorization:", "Bearer", "hunter2"}, {"--token", "hunter2"}, {"--password=hunter2"}, {"--url", "https://u:pw@example.com/"}, {"-c", "run --token hunter2"}} {
		var ref *Refusal
		if err := add(args...); !errors.As(err, &ref) || ref.Code != "secret_arg" || strings.Contains(ref.Text, "hunter2") || strings.Contains(ref.Text, fake) || strings.Contains(ref.Text, "pw@") {
			t.Errorf("%q: %v", args, err)
		}
	}
	// The limit is in characters, as its words say.
	long := strings.Repeat("\u00e9", maxToolMCPArg)
	for _, args := range [][]string{slices.Repeat([]string{"a"}, maxToolMCPArgs+1), {long + "a"}, {"a\nb"}, {"\xff"}} {
		var ref *Refusal
		if err := add(args...); !errors.As(err, &ref) || ref.Code != "bad_args" {
			t.Errorf("%d arguments: %v", len(args), err)
		}
	}
	if err := toolMCP("", long+"a").Validate(); err == nil {
		t.Error("a stored row takes an argument that is too long")
	}
	wantRefusal(t, add("serve", "--dir", "${HOME}/x"), "variable_arg",
		"Argument 3 has a variable in ${ }, and a box does not fill those in. Write the value itself. For a secret, use Token it needs.")
	if err := add(append(slices.Repeat([]string{"a"}, maxToolMCPArgs-3), long, "--token-file", "/home/agent/x/token")...); err != nil {
		t.Errorf("good arguments: %v", err)
	}
}

// Someone edited library.json, or a later CuliBox knows more shapes of a secret:
// that server is left out and says so. Its row never costs the whole list.
func TestToolMCPStoredArgsLeaveOnlyThatServerOut(t *testing.T) {
	g := newToolEnv(t)
	if _, err := g.add("mytool", "tool"); err != nil {
		t.Fatal(err)
	}
	args := map[string][]string{"good": {"serve"}, "secret": {"--header", "Authorization:", "Bearer", "hunter2"}, "variable": {"--dir", "${HOME}"}}
	var picks []config.LibraryPick
	for name, a := range args {
		e := toolMCP("", a...)
		e.Name, e.Source.Command = name, "tool"
		if err := g.st.Add(e, "", "web"); err != nil {
			t.Fatal(err)
		}
		picks = append(picks, mcpPick(name, ""))
	}
	g.restart()
	if err := g.st.LoadErr(); err != nil {
		t.Fatal(err)
	}
	tools, release := g.SessionTools(picks)
	defer release()
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	got := Resolve(g.st.List(), picks, nil, noVersions, "agentbox-env", ResolveEnv{MCPTools: tools.MCP})
	if s := logged.String(); strings.Count(s, "\n") != 2 || !strings.Contains(s, `library: the server "secret" is left out: secret_arg`) ||
		!strings.Contains(s, `library: the server "variable" is left out: variable_arg`) || strings.Contains(s, "hunter2") || strings.Contains(s, "HOME") {
		t.Errorf("logged %q", s)
	}
	if !slices.Equal(serverNames(got), []string{"good"}) {
		t.Errorf("servers %+v", got.MCP)
	}
	slices.SortFunc(got.Drops, func(a, b bundle.Drop) int { return strings.Compare(a.Name, b.Name) })
	if want := []bundle.Drop{NotInBox(KindMCP, "secret", "secret"),
		{Kind: "mcp", Name: "variable", Entry: "variable", Code: bundle.CodeUnresolvedVar, Reason: bundle.ReasonUnresolvedVar}}; !reflect.DeepEqual(got.Drops, want) {
		t.Errorf("drops %+v, want %+v", got.Drops, want)
	}
}

// What is wrong with the tool, in the words its own row has for it.
func TestToolMCPAddSaysHowTheToolStands(t *testing.T) {
	g := newToolEnv(t)
	if _, err := g.add("mytool", "tool"); err != nil {
		t.Fatal(err)
	}
	add := func() error {
		_, err := g.AddToolMCP("mytool", ToolMCPPick{Name: "srv", Command: "tool"}, "web")
		return err
	}
	state := filepath.Join(g.dir, "state.json")
	if err := os.WriteFile(state, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, add(), ToolUnknown, ToolStoreDamagedText)
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, add(), ToolNotInstalled, "mytool is not installed. Install it first.")

	block := make(chan struct{})
	g.set(func() { g.block, g.fetchErr = block, &toolstore.Refusal{Code: toolstore.CodeDownload} })
	if err := g.InstallTool("mytool", "web"); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, add(), "installing", "mytool is still installing. Try again when it is done.")
	close(block)
	g.waitState("mytool", ToolFailed)
	wantRefusal(t, add(), ToolFailed, "The last install of mytool failed. "+ToolDownloadText)

	g.set(func() { g.arch = toolstore.ArchARM64 })
	g.advance(2 * toolArchTime) // the processor is asked for again
	g.eventually("the new processor is known", func() bool { return g.ToolStates()["mytool"].State == ToolNoArch })
	wantRefusal(t, add(), ToolNoArch, ToolNoArchText)
}

func TestToolMCPAddNameRules(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	g.install("shiptool")
	if _, err := g.add("mytool", "tool"); err != nil {
		t.Fatal(err)
	}
	add := func(tool, name, command string) error {
		_, err := g.AddToolMCP(tool, ToolMCPPick{Name: name, Command: command}, "web")
		return err
	}
	wantRefusal(t, add("mytool", "Bad Name", "tool"), "bad_name", BadNameText)
	reserved := g.st.Reserved()[0]
	wantRefusal(t, add("mytool", reserved, "tool"), "name_reserved", refuseReserved(reserved).Text)
	wantRefusal(t, add("mytool", "srv", "nope"), "no_program", ToolMCPProgramText)
	wantRefusal(t, add("shiptool", "srv", "tool"), "shipped", ToolMCPAddedOnlyText)
	if err := add("nope", "srv", "tool"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such tool: %v", err)
	}
	// The tool's own name is free for a server: the kinds have their own names.
	e, err := g.AddToolMCP("mytool", ToolMCPPick{Name: "mytool", Command: "tool", Args: []string{"serve"}, Provider: "acme", ProviderLabel: "Acme"}, "web")
	if err != nil {
		t.Fatal(err)
	}
	if want := (Source{Type: SourceTool, Tool: "mytool", Command: "tool", Args: []string{"serve"}}); !reflect.DeepEqual(e.Source, want) || e.Kind != KindMCP || e.Origin != OriginAdded || e.Needs.Provider != "acme" || e.Needs.ProviderLabel != "Acme" || e.Added == nil || e.Added.By != "web" {
		t.Errorf("added %+v", e)
	}
	wantRefusal(t, add("mytool", "mytool", "tool"), "name_taken", refuseTaken("mytool").Text)
	// It is there after a restart too.
	g.restart()
	if got, ok := g.st.Get(KindMCP, "mytool"); !ok || !reflect.DeepEqual(got.Source, e.Source) {
		t.Errorf("after a restart: %+v", got)
	}
	// A tool that is not installed cannot be tried.
	g.ship("newtool")
	release, err := g.claimTool("mytool")
	if err != nil {
		t.Fatal(err)
	}
	if err := add("mytool", "srv", "tool"); err == nil {
		t.Error("added while the tool is being changed")
	}
	release()
	if err := os.RemoveAll(filepath.Join(g.dir, "state.json")); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, add("mytool", "srv", "tool"), ToolNotInstalled, "mytool is not installed. Install it first.")
}

func TestEntryValidateToolMCP(t *testing.T) {
	if err := toolMCP("acme", "serve").Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(e *Entry){
		"a path as the program":   func(e *Entry) { e.Source.Command = "../../bin/sh" },
		"no program":              func(e *Entry) { e.Source.Command = "" },
		"a path as the tool":      func(e *Entry) { e.Source.Tool = "../x" },
		"no tool":                 func(e *Entry) { e.Source.Tool = "" },
		"an address":              func(e *Entry) { e.Source.URL = "https://x.example.com" },
		"a path":                  func(e *Entry) { e.Source.Path = "x" },
		"a variable mapping":      func(e *Entry) { e.Needs.Vars = []VarMap{{Want: "A", From: []string{"B"}}} },
		"a provider with a space": func(e *Entry) { e.Needs.Provider = "a b" },
		"a label of two lines":    func(e *Entry) { e.Needs.ProviderLabel = "a\nb" },
		"a label alone":           func(e *Entry) { e.Needs.Provider = "" },
		"bearer auth":             func(e *Entry) { e.Needs.Auth, e.Needs.Token = AuthBearer, "t" },
		"a skill":                 func(e *Entry) { e.Kind = KindSkill },
		"a tool on a url server":  func(e *Entry) { e.Source = Source{Type: "url", URL: "https://x.example.com", Tool: "mytool"} },
	} {
		e := toolMCP("acme", "serve")
		mutate(&e)
		if e.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if e := toolMCP("", "serve"); &e.clone().Source.Args[0] == &e.Source.Args[0] {
		t.Error("a copy shares the arguments")
	}
}

// An older CuliBox does not know the source, so it must not read the file.
func TestToolMCPWritesFormat7(t *testing.T) {
	s := newTestStore(t)
	if err := s.Add(toolMCP(""), "", "web"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, s.data); v != 7 {
		t.Errorf("written as %d", v)
	}
}

// A Mac whose box VM does not see the tool store yet: the row says so, and one
// question is asked for all tools.
func TestToolStatesNotShared(t *testing.T) {
	g := newToolEnv(t)
	g.ship("atool")
	g.ship("btool")
	g.ship("ctool")
	g.install("atool")
	g.install("btool")
	n, answer := 0, error(ErrNotShared)
	g.tools.Shared = func(string) error { n++; return answer }
	st := g.ToolStates()
	if !st["atool"].NotShared || !st["btool"].NotShared || st["ctool"].NotShared || st["atool"].State != ToolReady || n != 1 {
		t.Errorf("%d questions, %+v", n, st)
	}
	for _, answer = range []error{nil, errors.New("the list is damaged")} {
		if st := g.ToolStates(); st["atool"].NotShared || st["btool"].NotShared {
			t.Errorf("%v: %+v", answer, st)
		}
	}
}
