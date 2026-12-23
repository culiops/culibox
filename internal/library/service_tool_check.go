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
	"slices"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/toolstore"
)

// ToolRecent is how young a release is pointed out.
const ToolRecent = 14 * 24 * time.Hour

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
// the request's. Check has asked the address for a git repository and an MCP server
// before this. Without a fingerprint the file itself is not downloaded.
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
	arch, ref := t.boxArch()
	if ref != nil {
		return CheckResult{}, ref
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
