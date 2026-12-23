package library

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/toolstore"
)

// The states of a tool on this computer, and of the check of a download.
const (
	ToolNotInstalled = "not_installed"
	ToolInstalling   = "installing"
	ToolReady        = "ready"
	ToolFailed       = "failed"
	ToolNoArch       = "no_arch"
	ToolUnknown      = "unknown" // the tool store's list cannot be read

	checkWorking = "working"
	checkReady   = "ready"
	checkRefused = "refused"
)

const (
	// toolStopWait is how long a removal waits for a cancelled install, which
	// removes its container first.
	toolStopWait = time.Minute
	// How long the list trusts what it knows of the image's processor, and how long
	// it waits to hear it: docker can be slow or not there at all.
	toolArchTime = time.Minute
	toolArchWait = 2 * time.Second
	// maxShownPath is the most of a path out of a download that is shown.
	maxShownPath = 200
)

var toolArches = []toolstore.Arch{toolstore.ArchAMD64, toolstore.ArchARM64}

// Tools is the tool store as the service uses it. All fields but Keep and Shared
// are needed.
type Tools struct {
	Store  *toolstore.Store
	Runner *toolstore.Runner
	Image  ToolImage
	// Fingerprint reads the fingerprint of file out of a checksums file, and
	// Published is when a download was published, if that is known: the store's
	// FingerprintFrom and Published with the dialer already given.
	Fingerprint func(ctx context.Context, checksumsURL, file string) (string, error)
	Published   func(ctx context.Context, rawURL string) (time.Time, bool)
	// Keep names the versions a sweep must leave although they are not in use any
	// more, because a running box mounts them. Nil keeps none, which is safe only as
	// long as no box mounts a tool: whoever adds the mounts sets it. It may only
	// read the store and must take no lock of the Library's (toolstore.Store.Sweep).
	Keep func(arch, entry, vid string) bool
	// Shared says whether the box VM sees a folder of this machine: ErrNotShared when
	// it does not yet, another error when that cannot be told. Nil: there is no VM.
	Shared func(host string) error

	list *Store // the Library's list, set by SetTools
}

// keep is Keep, also when that is nil.
func (t *Tools) keep(arch, entry, vid string) bool { return t.Keep != nil && t.Keep(arch, entry, vid) }

// ToolImage is what the service asks about the box image (toolstore.ImageFacts).
type ToolImage interface {
	Arch() (toolstore.Arch, error)
	Has(programs []string) (map[string]bool, error)
}

// ToolState is how a tool stands on this computer, for the box image's processor.
// FailedCode and FailedText say why the last install failed, with ToolReady that of
// a newer version than the one that works; with ToolUnknown the text says why
// CuliBox does not say more. Installed is the version that is there, which is older
// than the entry's when CuliBox was updated after the install. NotShared is only
// with ToolReady, on macOS: the box VM does not see the store's folder before its
// next restart, so no box gets the tool yet.
type ToolState struct {
	State, FailedCode, FailedText, Installed string
	NotShared                                bool
}

// SetTools gives the service the tool store. Without it a download is not an
// address the service knows and no tool can be installed.
func (s *Service) SetTools(t *Tools) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tools = t
	if s.toolHas == nil {
		s.toolHas = make(chan struct{}, 1)
	}
	if t != nil {
		t.list = s.st
	}
}

func (s *Service) toolset() *Tools {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tools
}

// claimTool makes the caller the only one that changes the tool name, or refuses.
// An install, an add, an uninstall and a removal each look at the runner and the
// store and then act on what they saw.
func (s *Service) claimTool(name string) (release func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.toolClaims[name] {
		return nil, &Refusal{Code: codeBusy, Text: fmt.Sprintf(ToolBusyFormat, name)}
	}
	if s.toolClaims == nil {
		s.toolClaims = map[string]bool{}
	}
	s.toolClaims[name] = true
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.toolClaims, name)
	}, nil
}

// shippedToolName reports a name CuliBox uses for a tool of its own. It is reserved
// for tools only: an MCP server or a skill may have it.
func shippedToolName(name string) bool {
	return slices.ContainsFunc(shippedTools, func(t shippedTool) bool { return t.Name == name })
}

// addTool makes a tool of a check that is done: the picked programs are checked
// again and the unpacked files placed as the tool's first version, and only then is
// the entry written, as the last step of the runner's job. When that fails the job
// takes its version out again, and only its own. It is not called with s.mu held.
// ctx bounds the time it waits behind another install; once the files are being
// placed it goes on to the end, or a version could stay without its entry.
func (s *Service) addTool(ctx context.Context, id string, p AddPick, actor string) ([]Entry, error) {
	t := s.toolset()
	if t == nil {
		return nil, ErrCheckExpired
	}
	if !ValidName(p.Name) {
		return nil, refuseBadPick("bad_name", BadNameText)
	}
	if shippedToolName(p.Name) {
		return nil, refuseReserved(p.Name)
	}
	release, err := s.claimTool(p.Name)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := s.st.vacant(KindTool, p.Name); err != nil {
		return nil, storeErr(KindTool, p.Name, err)
	}
	added := 0
	for _, e := range s.st.List() {
		if e.Kind == KindTool && e.Origin == OriginAdded {
			added++
		}
	}
	if added >= maxPerKind(KindTool) {
		return nil, refuseTooMany(KindTool)
	}

	c, e, err := s.takeToolCheck(id, p)
	if err != nil {
		return nil, err
	}
	// The entry is written by the runner's job; both are read after its end.
	placed, writeErr := false, error(nil)
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if c.tool.placing = false; placed {
			delete(s.checks, id) // its files are in the store now
		}
	}()
	var programs []toolstore.Program
	for _, g := range e.Tool.Programs {
		programs = append(programs, toolstore.Program(g))
	}
	vid, err := t.Store.NewVid(string(c.tool.arch), p.Name, e.Tool.Version)
	if err != nil {
		return nil, toolFailure("naming a tool's version", err)
	}
	job, err := t.Runner.SubmitPick(toolstore.Pick{Check: c.tool.job, Entry: p.Name, Vid: vid, Version: e.Tool.Version, Programs: programs, Actor: actor,
		Finish: func() error {
			placed = true
			writeErr = s.st.Add(e, "", actor)
			return writeErr
		}})
	switch {
	case errors.Is(err, toolstore.ErrNoJob), errors.Is(err, toolstore.ErrNotFound):
		return nil, ErrCheckExpired
	case err != nil:
		return nil, submitRefusal(err)
	}
	st := t.Runner.Wait(ctx, job)
	if st.Status == toolstore.JobWaiting && t.Runner.Cancel(job) == nil {
		// Cancel may have met it just as it started, so wait for what it says.
		t.Runner.Wait(context.Background(), job)
		if err := ctx.Err(); errors.Is(err, context.Canceled) {
			return nil, err
		}
		return nil, &Refusal{Code: codeBusy, Text: ToolWaitText}
	}
	st = t.Runner.Wait(context.Background(), job)
	if writeErr != nil {
		return nil, storeErr(KindTool, p.Name, writeErr)
	}
	if st.Refusal != nil {
		return nil, toolRefusal(st.Refusal, c.tool.arch)
	}
	got, _ := s.st.Get(KindTool, p.Name)
	return []Entry{got}, nil
}

// takeToolCheck is the check id, marked as being placed, and the entry the pick
// makes of it.
func (s *Service) takeToolCheck(id string, p AddPick) (*check, Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.toolCheckLocked(id)
	if err != nil {
		return nil, Entry{}, err
	}
	tc := c.tool
	switch {
	case !tc.ended:
		return nil, Entry{}, &Refusal{Code: codeBusy, Text: ToolStillCheckingText}
	case tc.placing:
		return nil, Entry{}, &Refusal{Code: codeBusy, Text: ToolBeingAddedText}
	case tc.refusal != nil:
		return nil, Entry{}, toolRefusal(tc.refusal, tc.arch)
	}
	var programs []ToolProgram
	for _, n := range p.Programs {
		i := slices.IndexFunc(tc.result.Programs, func(g toolstore.Program) bool { return g.Name == n })
		if i < 0 {
			return nil, Entry{}, refuseBadPick(toolstore.CodeNoProgram, ToolNotInCheckText)
		}
		g := ToolProgram(tc.result.Programs[i])
		if f, ok := tc.fact(tc.result.Programs[i]); ok && f.Refuse != "" {
			return nil, Entry{}, &Refusal{Code: f.Refuse, Text: programRefuseText(f)}
		}
		if !slices.Contains(programs, g) {
			programs = append(programs, g)
		}
	}
	switch {
	case len(programs) == 0:
		return nil, Entry{}, refuseBadPick(toolstore.CodeNoProgram, ToolNothingPickedText)
	case len(programs) > maxToolPrograms:
		return nil, Entry{}, refuseBadPick("too_many", fmt.Sprintf(ToolTooManyProgramFormat, maxToolPrograms))
	}
	version := strings.TrimSpace(p.Version)
	if version == "" {
		// Nobody knows it: the start of the fingerprint names these exact files, as
		// the start of a commit names a skill's.
		version = tc.result.SHA256[:7]
	}
	if len(version) > maxToolVersion || !versionText(version) {
		return nil, Entry{}, refuseBadPick("bad_version", ToolBadVersionText)
	}
	e := Entry{Name: p.Name, Kind: KindTool, Origin: OriginAdded, Source: Source{Type: SourceRelease},
		Tool: &ToolSpec{Version: version, Programs: programs, Published: tc.published,
			Files: []ToolFile{{Arch: string(tc.arch), URL: tc.url, SHA256: tc.result.SHA256, Size: tc.result.Size, Format: tc.format}}}}
	if err := e.Validate(); err != nil {
		return nil, Entry{}, toolFailure("a checked download makes no valid tool", err)
	}
	tc.placing = true
	return c, e, nil
}

// tool is the store and the entry of a tool, shipped or added.
func (s *Service) tool(name string) (*Tools, Entry, error) {
	t := s.toolset()
	e, ok := s.st.Get(KindTool, name)
	if t == nil || !ok {
		return nil, Entry{}, fmt.Errorf("%w: tool %s", ErrNotFound, name)
	}
	return t, e, nil
}

// active is the jobs of the tool that wait or work, for any processor.
func (t *Tools) active(name string) []string {
	var ids []string
	for _, a := range toolArches {
		if st := t.Runner.JobOf(name, a); st.Status == toolstore.JobWaiting || st.Status == toolstore.JobWorking {
			ids = append(ids, st.ID)
		}
	}
	return ids
}

// owns reports that what the store holds of a pin, CuliBox's own (shipped) or
// not, is the tool name's own. The store knows a tool by its name alone, and a
// later CuliBox can ship a name the user gave a download: neither tool then
// shows or runs what is the other's.
func (t *Tools) owns(name string, shipped bool) bool {
	e, ok := t.list.Get(KindTool, name)
	return !ok || shipped == (e.Origin == OriginShipped) && !t.list.toolRowKept(name)
}

// failure is the last install that did not work, if it was the tool's own.
func (t *Tools) failure(st toolstore.InstallState, name string, arch toolstore.Arch) (toolstore.Failure, bool) {
	f, ok := st.Failed[name][arch]
	return f, ok && t.owns(name, f.Shipped)
}

// current is the record of the version in use, if it is there, whole and the
// tool's own.
func (t *Tools) current(st toolstore.InstallState, name string, arch toolstore.Arch) (toolstore.Record, bool) {
	vid, ok := st.Current[name][arch]
	if !ok {
		return toolstore.Record{}, false
	}
	rec, ok := t.Store.Ready(string(arch), name, vid)
	if !ok || !t.owns(name, rec.Shipped) {
		return toolstore.Record{}, false
	}
	return rec, true
}

// nameHeld refuses to change what the store holds under a shipped tool's name
// while a row of the user's own has it (Store.toolRowKept).
func (s *Service) nameHeld(name string) error {
	if s.st.toolRowKept(name) {
		return &Refusal{Code: "name_taken", Text: ToolNameHeldText}
	}
	return nil
}

// boxArch is the box image's processor for a click, or a refusal that says why docker
// cannot tell. A page that is only shown uses shownArch.
func (t *Tools) boxArch() (toolstore.Arch, *Refusal) {
	arch, err := t.Image.Arch()
	if err == nil {
		return arch, nil
	}
	if text := t.Runner.WhyBlocked(); text != "" {
		return "", &Refusal{Code: toolstore.CodeBoxUnavailable, Text: text}
	}
	if errors.Is(err, context.DeadlineExceeded) { // a second question would wait as long again
		log.Printf("library: asking for the box image's processor: %q", err)
		return "", &Refusal{Code: toolstore.CodeBoxUnavailable, Text: ToolDockerSilentText}
	}
	// To ask can have helped: the image of an older CuliBox gets its new name then.
	if arch, err = t.Image.Arch(); err != nil {
		return "", toolFailure("asking for the box image's processor", err)
	}
	return arch, nil
}

func (t ToolSpec) fileFor(arch toolstore.Arch) (ToolFile, bool) {
	i := slices.IndexFunc(t.Files, func(f ToolFile) bool { return f.Arch == string(arch) })
	if i < 0 {
		return ToolFile{}, false
	}
	return t.Files[i], true
}

// InstallTool queues the install of a tool for the box image's processor. That it
// is being installed, or that these very files are there already, is no error.
func (s *Service) InstallTool(name, actor string) error {
	t, _, err := s.tool(name)
	if err != nil {
		return err
	}
	if err := s.nameHeld(name); err != nil {
		return err
	}
	release, err := s.claimTool(name)
	if err != nil {
		return err
	}
	defer release()
	// Again under the claim: it may have been removed meanwhile.
	_, e, err := s.tool(name)
	if err != nil {
		return err
	}
	arch, ref := t.boxArch()
	if ref != nil {
		return ref
	}
	f, ok := e.Tool.fileFor(arch)
	if !ok {
		return &Refusal{Code: ToolNoArch, Text: ToolNoArchText}
	}
	st, err := t.Store.State()
	if err != nil {
		return toolFailure("reading the tool store", err)
	}
	if rec, ok := t.current(st, name, arch); ok && rec.SHA256 == f.SHA256 {
		return nil
	}
	vid, err := t.Store.NewVid(string(arch), name, e.Tool.Version)
	if err != nil {
		return toolFailure("naming a tool's version", err)
	}
	j := toolstore.Job{Entry: name, Vid: vid, Version: e.Tool.Version, Arch: arch, URL: f.URL, SHA256: f.SHA256, Size: f.Size,
		Format: f.Format, Strip: f.Strip, Exclude: e.Tool.Exclude, Wrapper: e.Tool.Env, Shipped: e.Origin == OriginShipped, Actor: actor}
	for _, p := range e.Tool.Programs {
		j.Programs = append(j.Programs, toolstore.Program(p))
	}
	if _, err := t.Runner.Submit(j); err != nil && !errors.Is(err, toolstore.ErrInstalling) {
		return submitRefusal(err)
	}
	return nil
}

// CancelTool stops the install of a tool. One that has just ended is no error: the
// list says how.
func (s *Service) CancelTool(name string) error {
	t, _, err := s.tool(name)
	if err != nil {
		return err
	}
	for _, id := range t.active(name) {
		_ = t.Runner.Cancel(id)
	}
	return nil
}

// UninstallTool removes every installed version of a shipped tool, for every
// processor. The entry stays, and so do the projects' ticks. A version a session
// holds or a box mounts (Tools.Keep) stays on the disk until a sweep after that.
func (s *Service) UninstallTool(name, actor string) error {
	t, e, err := s.tool(name)
	if err != nil {
		return err
	}
	if e.Origin != OriginShipped {
		return &Refusal{Code: "not_shipped", Text: ToolRemoveInsteadText}
	}
	if err := s.nameHeld(name); err != nil {
		return err
	}
	release, err := s.claimTool(name)
	if err != nil {
		return err
	}
	defer release()
	if len(t.active(name)) > 0 {
		return &Refusal{Code: codeInstalling, Text: fmt.Sprintf(ToolInstallingFormat, name)}
	}
	known, err := t.Store.Entries()
	if err != nil {
		return toolFailure("reading the tool store", err)
	}
	if !slices.Contains(known, name) {
		return nil
	}
	if s.st.audit != nil {
		if err := s.st.audit("uninstalled", e, actor); err != nil {
			return err
		}
	}
	if err := t.Store.Uninstall(name, t.keep); err != nil {
		return toolFailure("uninstalling a tool", s.st.failedRow("uninstall_failed", e, actor, err))
	}
	return nil
}

// ToolMCPPick is an MCP server the user makes of a tool they added. ProviderLabel
// is the provider's name for people; the caller knows the providers.
type ToolMCPPick struct {
	Name, Command string
	Args          []string
	Provider      string
	ProviderLabel string
}

// AddToolMCP adds an MCP server that runs a program of an installed tool that the
// user added. It starts nothing and turns the server on in no project.
func (s *Service) AddToolMCP(tool string, p ToolMCPPick, actor string) (Entry, error) {
	// Claimed, so the tool does not go while an entry that needs it is written.
	release, err := s.claimTool(tool)
	if err != nil {
		return Entry{}, err
	}
	defer release()
	t, e, err := s.tool(tool)
	if err != nil {
		return Entry{}, err
	}
	if e.Origin != OriginAdded {
		return Entry{}, &Refusal{Code: "shipped", Text: ToolMCPAddedOnlyText}
	}
	st, stErr := t.Store.State()
	rec, v := t.standing(st, stErr, e, s.sessionArch(t))
	if v.State != ToolReady {
		return Entry{}, t.notReady(tool, v)
	}
	if !slices.ContainsFunc(rec.Programs, func(g toolstore.Program) bool { return g.Name == p.Command }) {
		return Entry{}, refuseBadPick(toolstore.CodeNoProgram, ToolMCPProgramText)
	}
	if ref := toolMCPArgs(p.Args); ref != nil {
		return Entry{}, ref
	}
	if err := s.mcpNameErr(p.Name); err != nil {
		return Entry{}, err
	}
	err = s.st.Add(Entry{Name: p.Name, Kind: KindMCP, Origin: OriginAdded,
		Source: Source{Type: SourceTool, Tool: tool, Command: p.Command, Args: p.Args},
		Needs:  Needs{Provider: p.Provider, ProviderLabel: p.ProviderLabel}}, "", actor)
	if err != nil {
		return Entry{}, storeErr(KindMCP, p.Name, err)
	}
	added, _ := s.st.Get(KindMCP, p.Name)
	return added, nil
}

// notReady is why nothing can run from the tool name now. v is how it stands
// (standing), which does not know of a running install.
func (t *Tools) notReady(name string, v ToolState) *Refusal {
	if len(t.active(name)) > 0 {
		return &Refusal{Code: codeInstalling, Text: fmt.Sprintf(ToolMCPInstallingFormat, name)}
	}
	switch v.State {
	case ToolNoArch:
		return &Refusal{Code: v.State, Text: ToolNoArchText}
	case ToolUnknown:
		return &Refusal{Code: v.State, Text: v.FailedText}
	case ToolFailed:
		return &Refusal{Code: v.State, Text: fmt.Sprintf(ToolMCPFailedFormat, name, strings.TrimPrefix(v.FailedText, toolLastFailedPrefix))}
	}
	return &Refusal{Code: ToolNotInstalled, Text: fmt.Sprintf(ToolMCPNotReadyFormat, name)}
}

// Remove removes an added entry (Store.Remove): a tool as RemoveTool does, and a
// folder with its protection (removeFolder).
func (s *Service) Remove(k Kind, name, actor string) error {
	switch k {
	case KindTool:
		return s.RemoveTool(name, actor, func() error { return nil })
	case KindFolder:
		return s.removeFolder(name, actor)
	case KindMCP, KindSkill, KindPlugin, KindApp:
	}
	return s.st.Remove(k, name, actor)
}

// RemoveTool removes an added tool: its install is stopped, then before runs, which
// takes the tool out of the projects, then the entry goes and last its files. A
// refusal, before's too, leaves the entry; one because of the tool itself comes
// before anything else has changed.
func (s *Service) RemoveTool(name, actor string, before func() error) error {
	t := s.toolset()
	if e, ok := s.st.Get(KindTool, name); t == nil || !ok || e.Origin != OriginAdded {
		if err := before(); err != nil {
			return err
		}
		return s.st.Remove(KindTool, name, actor)
	}
	release, err := s.claimTool(name)
	if err != nil {
		return err
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), toolStopWait)
	defer cancel()
	for _, id := range t.active(name) {
		_ = t.Runner.Cancel(id)
		t.Runner.Wait(ctx, id)
	}
	if len(t.active(name)) > 0 {
		return &Refusal{Code: codeInstalling, Text: fmt.Sprintf(ToolInstallingFormat, name)}
	}
	if err := before(); err != nil {
		return err
	}
	if err := s.st.Remove(KindTool, name, actor); err != nil {
		return err
	}
	return t.Store.Uninstall(name, t.keep)
}

// ToolLog is the last lines of what a tool's install said: the running one, else
// the last that failed, else the one that made the version in use.
func (s *Service) ToolLog(name string) ([]string, error) {
	t, _, err := s.tool(name)
	if err != nil {
		return nil, err
	}
	if s.st.toolRowKept(name) {
		return nil, fmt.Errorf("%w: tool %s has no log", ErrNotFound, name)
	}
	arch := s.shownArch(t)
	for _, id := range t.active(name) {
		return t.Runner.State(id).Log, nil
	}
	st, err := t.Store.State()
	if err != nil {
		return nil, err
	}
	var vid string
	if rec, ok := t.current(st, name, arch); ok {
		vid = rec.Vid
	}
	if f, ok := t.failure(st, name, arch); ok {
		vid = f.Vid
	}
	if vid == "" {
		return nil, fmt.Errorf("%w: tool %s has no log", ErrNotFound, name)
	}
	text, err := t.Store.Log(string(arch), name, vid)
	if errors.Is(err, toolstore.ErrNotFound) {
		return nil, fmt.Errorf("%w: tool %s has no log", ErrNotFound, name)
	}
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	return lines[max(0, len(lines)-t.Store.Limits.LogTail):], nil
}

// ToolStates is how each tool stands, by name; nil without a tool store.
func (s *Service) ToolStates() map[string]ToolState {
	t := s.toolset()
	if t == nil {
		return nil
	}
	out := map[string]ToolState{}
	var arch toolstore.Arch
	var st toolstore.InstallState
	var stErr error
	askShared, notShared := t.Shared != nil, false
	for _, e := range s.st.List() {
		if e.Kind != KindTool {
			continue
		}
		if arch == "" {
			arch = s.shownArch(t)
			st, stErr = t.Store.State()
			s.logToolFault(stErr)
		}
		rec, v := t.standing(st, stErr, e, arch)
		if len(t.active(e.Name)) > 0 {
			v = ToolState{State: ToolInstalling, Installed: v.Installed}
		}
		if s.st.toolRowKept(e.Name) {
			v = ToolState{State: ToolUnknown, FailedText: ToolNameHeldText}
		}
		if v.State == ToolReady && askShared {
			// The box VM is given one folder for all versions, so one answer is for all.
			if host, _, err := t.Store.VersionDir(string(arch), e.Name, rec.Vid); err == nil {
				askShared, notShared = false, errors.Is(t.Shared(host), ErrNotShared)
			}
		}
		v.NotShared = v.State == ToolReady && notShared
		out[e.Name] = v
	}
	return out
}

// standing is how the tool e stands for arch, whatever its running install does:
// with ToolReady also the record of the version in use. st and stErr are the
// store's State.
func (t *Tools) standing(st toolstore.InstallState, stErr error, e Entry, arch toolstore.Arch) (toolstore.Record, ToolState) {
	file, hasFile := e.Tool.fileFor(arch)
	if rec, ok := t.current(st, e.Name, arch); ok {
		v := ToolState{State: ToolReady, Installed: rec.Version}
		// An older version still works when the pinned one did not install.
		if hasFile && file.SHA256 != rec.SHA256 {
			v.FailedCode, v.FailedText = t.lastFailure(st, e.Name, arch)
		}
		return rec, v
	}
	v := ToolState{State: ToolNotInstalled}
	if !hasFile {
		v.State = ToolNoArch
	} else if stErr != nil {
		v.State, v.FailedText = ToolUnknown, ToolStoreDamagedText
	} else if code, text := t.lastFailure(st, e.Name, arch); code != "" {
		v.State, v.FailedCode, v.FailedText = ToolFailed, code, text
	}
	return toolstore.Record{}, v
}

// lastFailure is why the last install did not work, in words, both empty when
// there is none. A cancelled install is what the user wanted, not a failure. A reason
// that can be over by now says that it is about that install.
func (t *Tools) lastFailure(st toolstore.InstallState, name string, arch toolstore.Arch) (code, text string) {
	f, ok := t.failure(st, name, arch)
	if !ok || f.Code == toolstore.CodeCancelled {
		return "", ""
	}
	ref := toolRefusal(&toolstore.Refusal{Code: f.Code, Text: f.Text}, arch)
	switch f.Code {
	case toolstore.CodeBoxUnavailable, toolstore.CodeDisk, toolstore.CodeStoreFull:
		ref.Text = toolLastFailedPrefix + ref.Text
	}
	return ref.Code, ref.Text
}

// logToolFault logs why state.json cannot be read, once until that changes: the page
// asks for the list again and again. nil is that it can be read.
func (s *Service) logToolFault(err error) {
	text := ""
	if err != nil {
		text = err.Error()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if text != "" && text != s.toolFault {
		log.Printf("library: reading the tool store: %q", text)
	}
	s.toolFault = text
}

// shownArch is the box image's processor for what is only shown. Only the
// request that asks docker waits for it, and not long: until it answers it is
// what it was last, or this machine's, which an image that runs here is built
// for.
func (s *Service) shownArch(t *Tools) toolstore.Arch {
	s.mu.Lock()
	asks := s.toolArchAsk == nil && s.now().Sub(s.toolArchAt) >= toolArchTime
	if asks {
		asked := make(chan struct{})
		s.toolArchAsk = asked
		go func() {
			a, err := t.Image.Arch()
			s.mu.Lock()
			defer s.mu.Unlock()
			if err == nil {
				s.toolArch = a
			}
			s.toolArchAt, s.toolArchAsk = s.now(), nil
			close(asked)
		}()
	}
	ask, known := s.toolArchAsk, s.toolArch != ""
	s.mu.Unlock()
	// Only the request that asked waits: with a docker that hangs, the others
	// would each wait as long for nothing.
	if asks && !known {
		select {
		case <-ask:
		case <-time.After(toolArchWait):
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return cmp.Or(s.toolArch, toolstore.Arch(runtime.GOARCH))
}

// SweepTools removes what the store holds for nobody: the versions of a tool that
// is not in the Library any more (or never came in: CuliBox can stop between
// placing the files and writing the entry), and every version that is not in use
// and that no box holds. It walks large folders, so it is not for a request.
func (s *Service) SweepTools() error {
	t := s.toolset()
	if t == nil {
		return nil
	}
	var errs []error
	// A library.json that cannot be read, or a row in it, may name a tool.
	if s.st.LoadErr() == nil && len(s.st.LeftOut()) == 0 {
		names, err := t.Store.Entries()
		errs = append(errs, err)
		listed := s.st.hasList()
		var said []string
		for _, n := range names {
			line, err := s.sweepTool(t, n, listed)
			errs = append(errs, err)
			if line != "" && !slices.Contains(said, line) {
				said = append(said, line)
			}
		}
		s.logOrphans(said)
	}
	return errors.Join(append(errs, t.Store.Sweep(t.keep))...)
}

// sweepTool removes the files of a tool that has no entry, and returns the line for
// the log. Without a list (Store.hasList) it only says that they stay.
func (s *Service) sweepTool(t *Tools, name string, listed bool) (line string, err error) {
	release, err := s.claimTool(name)
	if err != nil {
		return "", nil // being added or removed: the next sweep looks again
	}
	defer release()
	if _, ok := s.st.Get(KindTool, name); ok || len(t.active(name)) > 0 {
		return "", nil
	}
	if !listed {
		return "keeping the files of tools the Library does not name: " + FileName + " was not there to read", nil
	}
	return fmt.Sprintf("removing the files of the tool %q: the Library has no tool of that name", name), t.Store.Uninstall(name, t.keep)
}

// logOrphans logs the lines the last sweep did not have: files that stay, because a
// box mounts them or there is no list, are met again at every sweep.
func (s *Service) logOrphans(lines []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range lines {
		if !slices.Contains(s.toolOrphans, l) {
			log.Printf("library: %s", l)
		}
	}
	s.toolOrphans = lines
}
