package library

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/culiops/culibox/internal/toolstore"
)

// Texts of the tool store's part of the Library. Each is one constant so the
// founder can change it in one place. Those marked draft he has not seen.
const (
	ToolNoFingerprintText  = "Paste the fingerprint the publisher lists for this file."
	ToolMismatchText       = "The downloaded file does not match the fingerprint. CuliBox kept nothing."
	ToolDownloadText       = "CuliBox could not download this file. Try again."
	ToolRedirectText       = "The download moved to another site, which CuliBox does not follow."
	ToolNoProgramText      = "No program was found in this download."
	ToolNoArchText         = "Not available for this computer's processor."
	ToolTooLargeFormat     = "This download is too large (limit: %d MB)."
	ToolOtherArchFormat    = "This program is built for another kind of processor. Choose the publisher's file for Linux on %s."
	ToolOtherSystemFormat  = "This program is not built for Linux. Choose the publisher's file for Linux on %s."
	ProgramOtherArchFormat = "%s will not run in a box: it is built for another kind of processor."
	ProgramOtherSysFormat  = "%s will not run in a box: it is not built for Linux."
	ToolDiskFormat         = "There is not enough free disk space for this (it needs %d GB)."
	ToolTimeFormat         = "The install took longer than %d minutes and was stopped."

	// toolContentFormat takes one of the reasons under it.
	toolContentFormat     = "CuliBox did not install this: %s."
	toolReasonLinkOut     = "it contains a link to a file outside the tool"
	toolReasonHardLink    = "it contains a hard link"
	toolReasonDevice      = "it contains a device file"
	toolReasonCaseClash   = "two files have names that differ only in capital letters"
	toolReasonManyFormat  = "it holds too many files (limit: %d)"
	toolReasonLargeFormat = "it is too large when unpacked (limit: %d GB)"
	toolReasonBadName     = "it contains a file name CuliBox cannot keep" // draft

	// ToolInstallingFormat takes the tool's name (code installing). Draft, in the
	// Words table.
	ToolInstallingFormat = "%s is installing. Cancel the install first."

	// The rest is draft and not in the Words table.
	ToolStoreFullFormat      = "The tool store is full (limit: %d GB). Uninstall a tool you do not use."
	ToolDiskText             = "There is not enough free disk space for this."
	ToolCancelledText        = "The install was cancelled."
	ToolStoreDamagedText     = "CuliBox cannot read which tools are installed. The full error is in the CuliBox log."
	ToolFailedText           = "CuliBox could not finish this. The full error is in the CuliBox log."
	ToolSumsText             = "CuliBox could not read a fingerprint for this file at that address. Paste the fingerprint itself."
	ToolSumsTooLargeFormat   = "The file at the fingerprint's address is too large (limit: %d KB). Paste the fingerprint itself."
	ToolFormatText           = "CuliBox can unpack .tar.gz, .tar.xz and .zip files. Choose one of those from the publisher."
	ToolQueueText            = "Too many installs are waiting. Try again in a few minutes."
	ToolWaitText             = "CuliBox is installing another tool. Try again when it is done."
	ToolBusyFormat           = "%s is being changed. Try again in a moment."
	ToolStillCheckingText    = "CuliBox is still checking this download."
	ToolBeingAddedText       = "This tool is being added."
	ToolRemoveInsteadText    = "You added this tool. Remove it instead."
	ToolBadVersionText       = "A version is up to 64 characters of visible text."
	ToolNothingPickedText    = "Tick at least one program to add."
	ToolNotInCheckText       = "That program is not in this check. Check the address again."
	ToolTooManyProgramFormat = "A tool can add at most %d programs. Untick some."
)

// The codes of a refusal that are not the tool store's own.
const (
	codeNoFingerprint = "no_fingerprint" // the page shows the fingerprint field
	codeInstalling    = "installing"
	codeBusy          = "busy"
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

// ToolRecent is how young a release is pointed out.
const ToolRecent = 14 * 24 * time.Hour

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

// Tools is the tool store as the service uses it. All fields but Keep are needed.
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
}

// keep is Keep, also when that is nil.
func (t *Tools) keep(arch, entry, vid string) bool { return t.Keep != nil && t.Keep(arch, entry, vid) }

// ToolImage is what the service asks about the box image (toolstore.ImageFacts).
type ToolImage interface {
	Arch() (toolstore.Arch, error)
	Has(programs []string) (map[string]bool, error)
}

// ToolState is how a tool stands on this computer, for the box image's processor.
// FailedCode and FailedText say why the last install failed; with ToolUnknown the
// text says that CuliBox cannot know. Installed is the version that is there, which
// is older than the entry's when CuliBox was updated after the install.
type ToolState struct {
	State, FailedCode, FailedText, Installed string
}

// CheckTool is the check of a download: State is "working" (Done and Total are
// bytes, Total 0 when not known), "refused" (Code and Text) or "ready", and then
// the rest is there too.
type CheckTool struct {
	State string `json:"state"`
	Done  int64  `json:"done,omitempty"`
	Total int64  `json:"total,omitempty"`
	Code  string `json:"code,omitempty"`
	Text  string `json:"text,omitempty"`

	Host        string             `json:"host"`
	File        string             `json:"file"`
	Name        string             `json:"name"`    // offered; "" when the file's name gives none
	Version     string             `json:"version"` // offered; "" when the address names none
	Size        int64              `json:"size,omitempty"`
	Published   string             `json:"published,omitempty"` // RFC 3339; absent: not known
	Recent      bool               `json:"recent,omitempty"`
	Fingerprint string             `json:"fingerprint,omitempty"`
	Programs    []CheckToolProgram `json:"programs,omitempty"`
}

// CheckToolProgram is one program of a checked download. Path and Needs are the
// download's own text, escaped.
type CheckToolProgram struct {
	Name string `json:"name"`
	Path string `json:"path"`
	// Refuse is why it can never run in a box (other_arch, other_system), with its
	// words. It cannot be added.
	Refuse     string `json:"refuse,omitempty"`
	RefuseText string `json:"refuse_text,omitempty"`
	Needs      string `json:"needs,omitempty"`   // an interpreter or library the box lacks
	BoxHas     bool   `json:"box_has,omitempty"` // the box image has a program of this name
}

// RunningCheck is the check of a download that runs or waits to be added, so that
// a page that was loaded again can go on with it.
type RunningCheck struct {
	ID      string `json:"id"`
	Address string `json:"address"`
}

// toolCheck is the tool part of a check. Only the fields from ended on change,
// under Service.mu.
type toolCheck struct {
	job                string // the runner's
	arch               toolstore.Arch
	url, file, format  string
	sha, name, version string

	ended     bool // the result is below
	placing   bool // an Add is at it
	refusal   *toolstore.Refusal
	result    *toolstore.JobResult
	published time.Time
	has       map[string]bool
}

// SetTools gives the service the tool store. Without it a download is not an
// address the service knows and no tool can be installed.
func (s *Service) SetTools(t *Tools) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tools = t
}

func (s *Service) toolset() *Tools {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tools
}

// download is an address that names a file to download.
type download struct{ file, format string }

// asDownload reports whether the address, at which nothing else answered, is a
// download: its name says so, it is a file of a GitHub release, or the server
// calls it a file.
func (s *Service) asDownload(ctx context.Context, a Address) (download, bool) {
	u, err := url.Parse(a.Raw)
	if err != nil {
		return download{}, false
	}
	segs := addrSegments(u.EscapedPath())
	if len(segs) == 0 {
		return download{}, false
	}
	file, err := url.PathUnescape(segs[len(segs)-1])
	if err != nil {
		return download{}, false
	}
	d := download{file: file, format: "bare"}
	low := strings.ToLower(file)
	for ext, format := range map[string]string{".tar.gz": "tar.gz", ".tgz": "tar.gz", ".tar.xz": "tar.xz", ".zip": "zip"} {
		if strings.HasSuffix(low, ext) {
			d.format = format
			return d, true
		}
	}
	if releaseTag(a) != "" {
		return d, true
	}
	return d, s.fileProbe(ctx, a, s.client(a.Host))
}

// releaseTag is the tag in github.com/<owner>/<repo>/releases/download/<tag>/<file>,
// or "".
func releaseTag(a Address) string {
	u, err := url.Parse(a.Raw)
	if err != nil || a.Host != "github.com" {
		return ""
	}
	segs := addrSegments(u.EscapedPath())
	if len(segs) != 6 || segs[2] != "releases" || segs[3] != "download" {
		return ""
	}
	tag, err := url.PathUnescape(segs[4])
	if err != nil {
		return ""
	}
	return tag
}

// probeFile asks for the head of the answer at the address. A page is no download,
// and neither is what an API or an MCP server says.
func probeFile(ctx context.Context, a Address, c *http.Client) bool {
	if c == nil {
		return false
	}
	defer c.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, probeStepTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, a.Raw, nil)
	if err != nil {
		return false
	}
	resp, err := c.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	if d, _, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil && d == "attachment" {
		return true
	}
	mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return err == nil && !strings.Contains(mt, "html") && !strings.Contains(mt, "json") && mt != "text/event-stream"
}

// toolNotFiles are names of downloads that can hold no program CuliBox can take
// out, by their ending. Without it such a file would be added as a program.
var toolNotFiles = map[string]string{
	".deb": ToolFormatText, ".rpm": ToolFormatText, ".apk": ToolFormatText, ".tar": ToolFormatText, ".gz": ToolFormatText,
	".bz2": ToolFormatText, ".xz": ToolFormatText, ".zst": ToolFormatText, ".7z": ToolFormatText, ".tbz": ToolFormatText,
	".exe": ToolOtherSystemFormat, ".msi": ToolOtherSystemFormat, ".dmg": ToolOtherSystemFormat, ".pkg": ToolOtherSystemFormat,
	".txt": ToolNoProgramText, ".md": ToolNoProgramText, ".json": ToolNoProgramText, ".sha256": ToolNoProgramText,
	".sha256sum": ToolNoProgramText, ".sha512": ToolNoProgramText, ".sig": ToolNoProgramText, ".asc": ToolNoProgramText,
	".pem": ToolNoProgramText,
}

// checkDownload starts the check of a download and answers at once: a job fetches
// and unpacks it, and CheckState says how far it is. It outlives ctx, which is
// the request's. Without a fingerprint nothing is asked of the download's server.
func (s *Service) checkDownload(ctx context.Context, t *Tools, a Address, d download, r CheckRequest) (CheckResult, error) {
	// An entry keeps its address, so one that carries a query is refused.
	if !downloadableURL(a.Raw) {
		return CheckResult{}, errNotValid()
	}
	text, bad := toolNotFiles[strings.ToLower(path.Ext(d.file))]
	if bad && d.format == "bare" && text != ToolOtherSystemFormat {
		return CheckResult{}, &Refusal{Code: toolstore.CodeNoProgram, Text: text}
	}
	if strings.TrimSpace(r.Fingerprint) == "" {
		return CheckResult{}, &Refusal{Code: codeNoFingerprint, Text: ToolNoFingerprintText}
	}
	arch, err := t.Image.Arch()
	if err != nil {
		return CheckResult{}, toolFailure("asking for the box image's processor", err)
	}
	if bad && d.format == "bare" {
		return CheckResult{}, toolRefusal(&toolstore.Refusal{Code: toolstore.CodeOtherSystem}, arch)
	}
	sha, err := t.fingerprint(ctx, r.Fingerprint, d.file)
	if err != nil {
		return CheckResult{}, err
	}
	tc := &toolCheck{arch: arch, url: a.Raw, file: d.file, format: d.format, sha: sha,
		name: toolNameFromFile(d.file), version: toolVersionFromTag(releaseTag(a))}
	job := toolstore.Job{Check: true, Arch: arch, URL: a.Raw, SHA256: sha, Format: d.format, Actor: r.Actor}
	if d.format == "bare" {
		// The file is the program, under a name that is ours to give.
		n := programFromFile(d.file)
		job.Programs = []toolstore.Program{{Name: n, Path: n}}
	}
	id, err := newID(s.randSrc)
	if err != nil {
		return CheckResult{}, err
	}
	if tc.job, err = t.Runner.Submit(job); err != nil {
		return CheckResult{}, submitRefusal(err)
	}
	c := &check{id: id, kind: KindTool, at: s.now(), url: a.Raw, host: a.Host, tool: tc}
	s.mu.Lock()
	s.checks[id] = c
	s.dropExtraLocked()
	res := s.toolResultLocked(c)
	s.mu.Unlock()
	go s.followCheck(t, c)
	return res, nil
}

// fingerprint is what the user gave as the file's fingerprint: itself, also in the
// form GitHub shows it ("sha256:..."), or the address of the publisher's list. An
// error never repeats what was given.
func (t *Tools) fingerprint(ctx context.Context, given, file string) (string, error) {
	given = strings.TrimSpace(given)
	if !strings.HasPrefix(strings.ToLower(given), "https://") {
		sha := strings.TrimPrefix(strings.ToLower(given), "sha256:")
		if !digestRE.MatchString(sha) {
			return "", &Refusal{Code: codeNoFingerprint, Text: ToolNoFingerprintText}
		}
		return sha, nil
	}
	a, err := ParseAddress(given)
	if err != nil {
		var ref *Refusal
		if errors.As(err, &ref) {
			return "", &Refusal{Code: codeNoFingerprint, Text: ref.Text}
		}
		return "", err
	}
	sha, err := t.Fingerprint(ctx, a.Raw, file)
	if err == nil {
		return sha, nil
	}
	log.Printf("library: reading a fingerprint: %q", err) // the store's errors hold no query
	text := ToolSumsText
	var ref *toolstore.Refusal
	if errors.As(err, &ref) && ref.Code == toolstore.CodeTooLarge {
		text = fmt.Sprintf(ToolSumsTooLargeFormat, ref.Limit>>10)
	}
	return "", &Refusal{Code: codeNoFingerprint, Text: text}
}

// followCheck waits for the end of a check's job and keeps the result: the runner
// forgets a job after some others. The 15 minutes of the check start here.
func (s *Service) followCheck(t *Tools, c *check) {
	published := make(chan time.Time, 1)
	go func() {
		at, _ := t.Published(context.Background(), c.tool.url)
		published <- at
	}()
	st := t.Runner.Wait(context.Background(), c.tool.job)
	var has map[string]bool
	if st.Result != nil {
		var names []string
		for _, p := range st.Result.Programs {
			names = append(names, p.Name)
		}
		var err error
		if has, err = t.Image.Has(names); err != nil {
			log.Printf("library: asking which programs the box image has: %q", err)
		}
	}
	at := <-published
	s.mu.Lock()
	defer s.mu.Unlock()
	tc := c.tool
	tc.ended, tc.result, tc.refusal, tc.has, tc.published = true, st.Result, st.Refusal, has, at
	if tc.result == nil && tc.refusal == nil {
		tc.refusal = &toolstore.Refusal{Code: toolstore.CodeContainer}
	}
	c.at = s.now()
}

// busy reports a check that is still being made or added: it neither expires nor
// makes room. Callers hold Service.mu.
func (c *check) busy() bool { return c.tool != nil && (!c.tool.ended || c.tool.placing) }

// expiredLocked reports a check that is over its time.
func (s *Service) expiredLocked(c *check) bool { return !c.busy() && s.now().Sub(c.at) > checkTTL }

// dropExtraLocked removes the oldest checks past maxChecks. Those that are busy do
// not count: the runner's queue bounds them.
func (s *Service) dropExtraLocked() {
	for {
		idle := 0
		for _, c := range s.checks {
			if !c.busy() {
				idle++
			}
		}
		if idle <= maxChecks {
			return
		}
		s.dropOldestLocked()
	}
}

// dropTool ends what a check that was dropped still has: its job, or its unpacked
// files. It does not wait, because the store may be busy with a large tool and the
// caller holds Service.mu.
func (t *Tools) dropTool(job string) {
	go func() {
		if err := t.Runner.Discard(job); err != nil && !errors.Is(err, toolstore.ErrNoJob) {
			log.Printf("library: removing a checked download: %q", err)
		}
	}()
}

// CheckState is the check of a download as it is now.
func (s *Service) CheckState(id string) (CheckResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.toolCheckLocked(id)
	if err != nil {
		return CheckResult{}, err
	}
	return s.toolResultLocked(c), nil
}

// CancelCheck stops the check of a download, or forgets it when it has ended.
func (s *Service) CancelCheck(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.toolCheckLocked(id)
	if err != nil {
		return err
	}
	if c.tool.placing {
		return &Refusal{Code: codeBusy, Text: ToolBeingAddedText}
	}
	s.dropLocked(c)
	return nil
}

func (s *Service) toolCheckLocked(id string) (*check, error) {
	c, ok := s.checks[id]
	if !ok || c.tool == nil {
		return nil, ErrCheckExpired
	}
	if s.expiredLocked(c) {
		s.dropLocked(c)
		return nil, ErrCheckExpired
	}
	return c, nil
}

// RunningCheck is the newest check of a download that runs or waits to be added.
func (s *Service) RunningCheck() (RunningCheck, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var last *check
	for _, c := range s.checks {
		if c.tool == nil || c.tool.refusal != nil || s.expiredLocked(c) {
			continue
		}
		if last == nil || c.at.After(last.at) {
			last = c
		}
	}
	if last == nil {
		return RunningCheck{}, false
	}
	return RunningCheck{ID: last.id, Address: last.url}, true
}

func (s *Service) toolResultLocked(c *check) CheckResult {
	tc := c.tool
	v := &CheckTool{State: checkWorking, Host: c.host, File: showToolText(tc.file), Name: tc.name, Version: tc.version}
	r := CheckResult{Check: c.id, Kind: KindTool, Tool: v}
	switch {
	case !tc.ended:
		if s.tools != nil {
			st := s.tools.Runner.State(tc.job)
			v.Done, v.Total = st.Done, st.Total
		}
		return r
	case tc.refusal != nil:
		ref := toolRefusal(tc.refusal, tc.arch)
		v.State, v.Code, v.Text = checkRefused, ref.Code, ref.Text
		return r
	}
	v.State, v.Size, v.Fingerprint = checkReady, tc.result.Size, tc.result.SHA256
	if !tc.published.IsZero() {
		v.Published = tc.published.UTC().Format(time.RFC3339)
		v.Recent = s.now().Sub(tc.published) < ToolRecent
	}
	for _, p := range tc.result.Programs {
		row := CheckToolProgram{Name: p.Name, Path: showToolText(p.Path), BoxHas: tc.has[p.Name]}
		if f, ok := tc.fact(p); ok {
			row.Refuse, row.RefuseText = f.Refuse, programRefuseText(f)
			row.Needs = showToolText(cmp.Or(f.Interp, f.Library))
		}
		v.Programs = append(v.Programs, row)
	}
	return r
}

// fact is what speaks against a program of the check.
func (tc *toolCheck) fact(p toolstore.Program) (toolstore.ProgramFact, bool) {
	i := slices.IndexFunc(tc.result.Facts, func(f toolstore.ProgramFact) bool { return f.Path == p.Path })
	if i < 0 {
		return toolstore.ProgramFact{}, false
	}
	return tc.result.Facts[i], true
}

func programRefuseText(f toolstore.ProgramFact) string {
	switch f.Refuse {
	case toolstore.CodeOtherArch:
		return fmt.Sprintf(ProgramOtherArchFormat, f.Program)
	case toolstore.CodeOtherSystem:
		return fmt.Sprintf(ProgramOtherSysFormat, f.Program)
	}
	return ""
}

// showToolText is text out of a download that is safe to show: one line, nothing
// that hides or turns text around, and not too long.
func showToolText(s string) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() > maxShownPath {
			b.WriteString("...")
			break
		}
		if r != unicode.ReplacementChar && unicode.IsPrint(r) {
			b.WriteRune(r)
			continue
		}
		q := strconv.QuoteRuneToASCII(r)
		b.WriteString(q[1 : len(q)-1])
	}
	return b.String()
}

// toolFileTail is where a file's name stops naming the tool: at its version, its
// system or its processor.
var toolFileTail = regexp.MustCompile(`(?i)[-_.](?:v?[0-9]|linux|x86|x64|amd64|arm64|aarch64).*$`)

// toolFileStem is the part of a file's name that names the tool.
func toolFileStem(file string) string {
	low := strings.ToLower(file)
	for _, ext := range []string{".tar.gz", ".tgz", ".tar.xz", ".zip"} {
		if strings.HasSuffix(low, ext) {
			file = file[:len(file)-len(ext)]
			break
		}
	}
	return toolFileTail.ReplaceAllString(file, "")
}

// toolNameFromFile is the name a tool is offered under (tofu_1.13.11_linux_amd64.tar.gz
// gives tofu), or "" when the file's name gives no valid one.
func toolNameFromFile(file string) string {
	name := nameCharsRE.ReplaceAllString(strings.ToLower(toolFileStem(file)), "-")
	name = name[:min(len(name), 63)]
	if !ValidName(name) {
		return ""
	}
	return name
}

var programCharsRE = regexp.MustCompile(`[^A-Za-z0-9._+-]+`)

// programFromFile is the name a download that is itself the program is run by.
func programFromFile(file string) string {
	name := strings.TrimLeft(programCharsRE.ReplaceAllString(toolFileStem(file), "-"), "._+-")
	if name = name[:min(len(name), 64)]; !toolstore.ValidProgramName(name) {
		return "program"
	}
	return name
}

// toolVersionFromTag is the version a release's tag names, or "".
func toolVersionFromTag(tag string) string {
	if len(tag) > 1 && tag[0] == 'v' && tag[1] >= '0' && tag[1] <= '9' {
		tag = tag[1:]
	}
	if !versionText(tag) || len(tag) > maxToolVersion {
		return ""
	}
	return tag
}

// toolFailure is the refusal for a fault that is not the tool's. The cause goes to
// the log only.
func toolFailure(what string, err error) *Refusal {
	log.Printf("library: %s: %q", what, err)
	return &Refusal{Code: toolstore.CodeContainer, Text: ToolFailedText}
}

// submitRefusal is why the runner did not take a job.
func submitRefusal(err error) *Refusal {
	if errors.Is(err, toolstore.ErrQueueFull) {
		return &Refusal{Code: codeBusy, Text: ToolQueueText}
	}
	return toolFailure("starting an install", err)
}

// toolRefusal is a refusal of the tool store in the words a person reads. arch is
// the box image's processor. A Limit of 0 is not known: state.json keeps the code
// alone.
func toolRefusal(r *toolstore.Refusal, arch toolstore.Arch) *Refusal {
	lim := toolstore.DefaultLimits()
	limit := func(standard int64) int64 { return cmp.Or(r.Limit, standard) }
	content := func(reason string) string { return fmt.Sprintf(toolContentFormat, reason) }
	built := string(arch)
	if arch == toolstore.ArchAMD64 {
		built = "amd64 (also called x86_64)"
	}
	text := ToolFailedText
	switch r.Code {
	case toolstore.CodeDownload:
		text = ToolDownloadText
	case toolstore.CodeTooLarge:
		text = fmt.Sprintf(ToolTooLargeFormat, limit(lim.DownloadBytes)>>20)
	case toolstore.CodeRedirect:
		text = ToolRedirectText
	case toolstore.CodeChecksum:
		text = ToolMismatchText
	case toolstore.CodeAddress:
		text = AddressNotValidText
	case toolstore.CodeLinkOut:
		text = content(toolReasonLinkOut)
	case toolstore.CodeHardLink:
		text = content(toolReasonHardLink)
	case toolstore.CodeDevice:
		text = content(toolReasonDevice)
	case toolstore.CodeCaseClash:
		text = content(toolReasonCaseClash)
	case toolstore.CodeBadName:
		text = content(toolReasonBadName)
	case toolstore.CodeTooManyFiles:
		text = content(fmt.Sprintf(toolReasonManyFormat, limit(int64(lim.Files))))
	case toolstore.CodeTooBigUnpacked:
		text = content(fmt.Sprintf(toolReasonLargeFormat, limit(lim.UnpackedBytes)>>30))
	case toolstore.CodeNoProgram:
		text = ToolNoProgramText
	case toolstore.CodeOtherArch:
		text = fmt.Sprintf(ToolOtherArchFormat, built)
	case toolstore.CodeOtherSystem:
		text = fmt.Sprintf(ToolOtherSystemFormat, built)
	case toolstore.CodeDisk:
		text = ToolDiskText
		if r.Limit > 0 {
			text = fmt.Sprintf(ToolDiskFormat, (r.Limit+1<<30-1)>>30) // rounded up: less is not enough
		}
	case toolstore.CodeStoreFull:
		text = fmt.Sprintf(ToolStoreFullFormat, limit(lim.StoreBytes)>>30)
	case toolstore.CodeTimeout:
		text = fmt.Sprintf(ToolTimeFormat, limit(int64(lim.JobTime/time.Minute)))
	case toolstore.CodeCancelled:
		text = ToolCancelledText
	}
	return &Refusal{Code: r.Code, Text: text}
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

// current is the record of the version in use, if it is there and whole.
func (t *Tools) current(st toolstore.InstallState, name string, arch toolstore.Arch) (toolstore.Record, bool) {
	vid, ok := st.Current[name][arch]
	if !ok {
		return toolstore.Record{}, false
	}
	return t.Store.Ready(string(arch), name, vid)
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
	arch, err := t.Image.Arch()
	if err != nil {
		return toolFailure("asking for the box image's processor", err)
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
		Format: f.Format, Strip: f.Strip, Exclude: e.Tool.Exclude, Wrapper: e.Tool.Env, Actor: actor}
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

// Remove removes an added entry (Store.Remove), a tool as RemoveTool does.
func (s *Service) Remove(k Kind, name, actor string) error {
	if k != KindTool {
		return s.st.Remove(k, name, actor)
	}
	return s.RemoveTool(name, actor, func() error { return nil })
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
	arch := s.shownArch(t)
	for _, id := range t.active(name) {
		return t.Runner.State(id).Log, nil
	}
	st, err := t.Store.State()
	if err != nil {
		return nil, err
	}
	vid := st.Current[name][arch]
	if f, ok := st.Failed[name][arch]; ok {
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
	for _, e := range s.st.List() {
		if e.Kind != KindTool {
			continue
		}
		if arch == "" {
			arch = s.shownArch(t)
			st, stErr = t.Store.State()
			s.logToolFault(stErr)
		}
		v := ToolState{State: ToolNotInstalled}
		rec, ready := t.current(st, e.Name, arch)
		if ready {
			v.State, v.Installed = ToolReady, rec.Version
		} else if _, ok := e.Tool.fileFor(arch); !ok {
			v.State = ToolNoArch
		} else if stErr != nil {
			v.State, v.FailedText = ToolUnknown, ToolStoreDamagedText
		} else if f, ok := st.Failed[e.Name][arch]; ok && f.Code != toolstore.CodeCancelled {
			// A cancelled install is what the user wanted, not a failure.
			ref := toolRefusal(&toolstore.Refusal{Code: f.Code}, arch)
			v.State, v.FailedCode, v.FailedText = ToolFailed, ref.Code, ref.Text
		}
		if len(t.active(e.Name)) > 0 {
			v = ToolState{State: ToolInstalling, Installed: v.Installed}
		}
		out[e.Name] = v
	}
	return out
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

// shownArch is the box image's processor for what is only shown. It never waits
// long for docker: until that answers it is what it was last, or this machine's,
// which an image that runs here is built for.
func (s *Service) shownArch(t *Tools) toolstore.Arch {
	s.mu.Lock()
	if s.toolArchAsk == nil && s.now().Sub(s.toolArchAt) >= toolArchTime {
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
	if ask != nil && !known {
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
		for _, n := range names {
			errs = append(errs, s.sweepTool(t, n))
		}
	}
	return errors.Join(append(errs, t.Store.Sweep(t.keep))...)
}

func (s *Service) sweepTool(t *Tools, name string) error {
	release, err := s.claimTool(name)
	if err != nil {
		return nil // being added or removed: the next sweep looks again
	}
	defer release()
	if _, ok := s.st.Get(KindTool, name); ok || len(t.active(name)) > 0 {
		return nil
	}
	return t.Store.Uninstall(name, t.keep)
}
