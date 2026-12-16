package library

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/bundle"
)

// This file is "Add from this machine" (Library slice 2, Part B): the list of
// what this machine's own setup holds and the check that copies one item into
// staging. The copy itself is CopyFromHost (hostcopy.go); the add is the
// ordinary Add, which pins the copy by its content digest.

// Reason codes of a row of the host list that cannot be ticked, and the
// codes of the refusals CheckHost gives for them ("host_" + the reason). The
// words live in Go, in the constants below and in the existing 1a words; the
// page shows reason_text, and draws its own line for program (N1).
const (
	// HostReasonPlace: the item is in a place CuliBox does not copy from (a
	// link or folder outside the home, in a credential or socket folder, or in
	// CuliBox's own data).
	HostReasonPlace = "refused_place"
	// HostReasonBadName: the name CuliBox would give it is not a valid one.
	HostReasonBadName = "bad_name"
	// HostReasonInstallPath: a plugin whose folder is not inside the plugin
	// cache.
	HostReasonInstallPath = "install_path"
	// HostReasonProgram: an MCP server that starts a program (no url).
	HostReasonProgram = "program"
	// HostReasonHeaders: a url server that sends headers of its own.
	HostReasonHeaders = "headers"
	// HostReasonOtherType: a url server of a kind other than http.
	HostReasonOtherType = "other_type"
	// HostReasonURLSecret: a url server whose address holds a password or a
	// token.
	HostReasonURLSecret = "url_secret"
	// HostReasonDuplicate: another item of this machine has the same name and
	// is listed first.
	HostReasonDuplicate = "duplicate"
	// HostReasonRefused: a server the bundle's MCP rules refuse (a secret in
	// its url or env, a ${VAR}); the words are the bundle's own.
	HostReasonRefused = "refused"
	// HostReasonUnreadable: the MCP file or the installed plugins list is
	// there but cannot be read (a group reason: nothing of it is listed).
	HostReasonUnreadable = "unreadable"
)

// Draft words (controller ruling R33), each in one constant so the founder
// can change it in one place. They ship as written and go first in the
// handoff.
const (
	// HostCredentialURLText is D1 (ErrHostCredentialURL, code host_credential_url).
	HostCredentialURLText = "Its files hold a web address with a password or token in it."
	// HostInstallPathText is D2 (ErrHostInstallPath, reason install_path).
	HostInstallPathText = "It is not in Claude's plugin folder on this machine."
	// HostTooDeepText is D3 (ErrHostTooDeep, code host_too_deep).
	HostTooDeepText = "Its folders go more than 8 levels deep."
	// HostChangedText is D4 (ErrHostChanged, code host_changed). It also
	// answers a name that is no longer listed.
	HostChangedText = "It changed on this machine while CuliBox was copying it. Try again."
	// HostHeadersText is D5 (a url server with headers, reason headers).
	HostHeadersText = "It sends its own headers. CuliBox cannot copy those yet."
	// HostURLSecretText is D7 (a url server whose address holds a password
	// or a token, reason url_secret).
	HostURLSecretText = "Its address holds a password or a token."
	// HostRefusedText is D8 (any other refusal of the bundle's MCP rules,
	// reason refused).
	HostRefusedText = "CuliBox cannot copy this server."
	// HostDuplicateText is D9 (reason duplicate).
	HostDuplicateText = "Another item on this machine has the same name."
	// HostProgramText is N1, approved (reason program).
	HostProgramText = "It starts a program on this machine. CuliBox cannot copy those yet."
	// HostOtherTypeText is D6 (another kind of connection, reason other_type).
	HostOtherTypeText = "It uses a kind of connection CuliBox cannot copy yet."
)

// HostWhere is the first words of a host check's "where" line: "this machine ·
// <~/path> · <digest7>". The audit detail starts with it too.
const HostWhere = "this machine"

// HostLinkFormat is D10: a link in the item that leads out of the item's own
// folder (a fact in step 2, like a secret finding): the link's path in the
// copy, then where it leads on this machine ("~/...").
const HostLinkFormat = "%s is a link to %s on this machine."

// HostMoreFormat ends step 2's facts when maxHostSecrets cut them: the number
// not shown. The words of the changes dock's "and N more" (dockchanges.js).
const HostMoreFormat = "and %d more"

// maxHostSecrets bounds the secret findings of one check that step 2 shows
// (one more line, HostMoreFormat, says how many were cut). D10 lines are not
// counted and never cut: the copy's walk refuses an item with more than
// bundle.MaxLinksOut (20) links leading out of it, so there are at most 20.
const maxHostSecrets = 20

// HostRow is one skill of this machine's setup, as GET /api/library/host
// lists it. Taken: the Library has an entry the item would collide with
// (ruling R29), which also greys the row; TakenBy is that entry's name (an
// MCP server's url can be held by an entry of another name). Reason is "" for
// a row that can be ticked, else one of the HostReason* codes; ReasonText is
// its words.
type HostRow struct {
	Name       string `json:"name"`
	Taken      bool   `json:"taken"`
	TakenBy    string `json:"taken_by,omitempty"`
	Reason     string `json:"reason,omitempty"`
	ReasonText string `json:"reason_text,omitempty"`
}

// take marks the row taken by the Library entry named by.
func (r *HostRow) take(by string) { r.Taken, r.TakenBy = true, by }

// HostMCPRow is an MCP server. Program is true for one that starts a program.
type HostMCPRow struct {
	HostRow
	Program bool `json:"program"`
}

// HostPluginRow is a plugin. Hooks is true when its folder declares a hook
// (false too when that could not be read: step 2 then says what it finds).
type HostPluginRow struct {
	HostRow
	Hooks bool `json:"hooks"`
}

// HostList is the reply of GET /api/library/host. SkillsReason is set when
// the skills folder as a whole is refused (then no skill is listed); MCPReason
// and PluginsReason likewise for the file that lists that group.
type HostList struct {
	Skills           []HostRow       `json:"skills"`
	MCP              []HostMCPRow    `json:"mcp"`
	Plugins          []HostPluginRow `json:"plugins"`
	SkillsReason     string          `json:"skills_reason,omitempty"`
	SkillsReasonText string          `json:"skills_reason_text,omitempty"`
	// MCPReason and PluginsReason are set when the MCP file, or the
	// installed plugins list, is there but cannot be read (then none of that
	// group is listed); the texts are their words.
	MCPReason         string `json:"mcp_reason,omitempty"`
	MCPReasonText     string `json:"mcp_reason_text,omitempty"`
	PluginsReason     string `json:"plugins_reason,omitempty"`
	PluginsReasonText string `json:"plugins_reason_text,omitempty"`
}

// hostFrom is what a staged check remembers of where it came from: the
// display path of a skill or plugin copy and the findings of its files. An
// MCP check from this machine has the zero value (only the audit row says so).
type hostFrom struct {
	path    string
	secrets []string
}

// SetHost gives the service this machine's setup (bundle.Manager.HostSetup),
// read fresh at every list and check. Without it HostList and CheckHost answer
// ErrNotFound.
func (s *Service) SetHost(f func() bundle.HostSetup) {
	s.mu.Lock()
	s.host = f
	s.mu.Unlock()
}

func (s *Service) hostSetup() (bundle.HostSetup, bool) {
	s.mu.Lock()
	f := s.host
	s.mu.Unlock()
	if f == nil {
		return bundle.HostSetup{}, false
	}
	return f(), true
}

// HostListFileUnreadFormat is the group reason of the MCP servers or the
// plugins when the file that lists them (the MCP file, the installed plugins
// list; "~/..." or its base name) is there but cannot be read. DRAFT words,
// [Q6].
const HostListFileUnreadFormat = "CuliBox could not read %s, so nothing in it is listed."

// reasonHostUnread is the plain reason (for UnsafeFormat) for a host folder
// that cannot be listed (no permission, an I/O error). DRAFT words, [Q6].
const reasonHostUnread = "its folder could not be read"

// hostRefusalText is the words for a place the guard refuses. The bundle's two
// import reasons read as "it <reason>"; anything else (a link that cannot be
// followed) uses the 1a words for a link.
func hostRefusalText(reason string) string {
	switch reason {
	case bundle.ReasonImportOutsideHome, bundle.ReasonImportDenied:
		return fmt.Sprintf(UnsafeFormat, "it "+reason)
	case bundle.ReasonHostNotFolder: // a pipe, socket or device where a folder is expected
		return fmt.Sprintf(UnsafeFormat, reasonOddFile)
	case bundle.ReasonHostUnreadable:
		return fmt.Sprintf(UnsafeFormat, reasonHostUnread)
	}
	return fmt.Sprintf(UnsafeFormat, reasonSymlink)
}

// hostSkillsFolderTooBigFormat is the plain reason (for UnsafeFormat) for the
// skills folder as a whole holding more entries than a listing reads; it takes
// that cap. DRAFT words, [Q6]. Shown as: "CuliBox did not add this: the skills
// folder holds more than 4000 entries, more than CuliBox lists."
const hostSkillsFolderTooBigFormat = "the skills folder holds more than %d entries, more than CuliBox lists"

// hostListingText is the words for a refused listing: reason is a
// bundle.Reason* of HostSetup.SkillsRefused (group true, the skills folder as a
// whole) or of one HostSkill.Refused (group false). A single skill folder over
// the listing cap is over the skill file limit too, so it says that limit, the
// service's own (lim). Any other reason is hostRefusalText's.
func hostListingText(reason string, group bool, lim Limits) string {
	if reason == bundle.ReasonHostTooManyEntries {
		if group {
			return fmt.Sprintf(UnsafeFormat, fmt.Sprintf(hostSkillsFolderTooBigFormat, bundle.MaxHostDirEntries))
		}
		lim = lim.withDefaults()
		return fmt.Sprintf(TooLargeFormat, lim.SkillFiles, lim.SkillBytes>>20)
	}
	return hostRefusalText(reason)
}

// hostSkillRef is a listed skill with what a check needs to copy it.
type hostSkillRef struct {
	row    HostRow
	folder string
	item   bundle.HostSkill
}

type hostPluginRef struct {
	row  HostPluginRow
	item bundle.HostPlugin
}

type hostMCPRef struct {
	row HostMCPRow
	url string
}

// hostSkillRows lists the skills: a skill is named by its SKILL.md header,
// else by its folder (the rule 1a uses). The second of two folders with one
// name gets the duplicate reason.
func (s *Service) hostSkillRows(set bundle.HostSetup) []hostSkillRef {
	out := []hostSkillRef{}
	seen := map[string]bool{}
	for _, hs := range set.Skills {
		name := hs.Name
		if hs.Refused == "" && hs.Path != "" {
			name = hostSkillName(set.Guard, hs.Dir, hs.Name, s.f.Limits.withDefaults().FileBytes)
		}
		r := hostSkillRef{row: HostRow{Name: hostDisplayName(name)}, folder: hs.Name, item: hs}
		switch {
		case hs.Refused != "":
			r.row.Reason, r.row.ReasonText = HostReasonPlace, hostListingText(hs.Refused, false, s.f.Limits)
		case hs.Path == "":
			r.row.Reason, r.row.ReasonText = HostReasonPlace, hostRefusalText(bundle.ReasonImportOutsideHome)
		case !ValidName(name):
			r.row.Reason, r.row.ReasonText = HostReasonBadName, BadNameText
		default:
			if _, ok := s.st.Get(KindSkill, name); ok {
				r.row.take(name)
			}
			if seen[name] {
				r.row.Reason, r.row.ReasonText = HostReasonDuplicate, HostDuplicateText
			}
			seen[name] = true
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].row.Name < out[j].row.Name })
	return out
}

// hostDisplayName is a name as a row shows it: control characters become
// spaces and it is cut to 64 bytes, so an odd header never makes an odd row.
func hostDisplayName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, name)
	if len(name) > 64 {
		name = name[:64]
		for !utf8.ValidString(name) {
			name = name[:len(name)-1]
		}
	}
	return name
}

// hostSkillName is the name in dir/SKILL.md's header, else folder. The file
// is read only when the guard allows its place, it is a plain file with one
// name and no more than the file limit; anything else gives the folder name
// (the copy refuses such a file with its own words).
func hostSkillName(g *bundle.HostGuard, dir, folder string, fileMax int64) string {
	real, err := filepath.EvalSymlinks(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return folder
	}
	if _, bad := g.LinkRefused(real); bad {
		return folder
	}
	fi, err := os.Lstat(real)
	if err != nil || !fi.Mode().IsRegular() || hardLinked(fi) || g.FileDenied(fi) {
		return folder
	}
	if name, ok := skillNameOfFile(real, fi, fileMax); ok {
		return name
	}
	return folder
}

// skillNameOfFile is the header name of the SKILL.md at p (listed as fi).
func skillNameOfFile(p string, fi os.FileInfo, fileMax int64) (string, bool) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", false
	}
	defer f.Close()
	if got, err := f.Stat(); err != nil || !os.SameFile(fi, got) {
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(f, fileMax+1))
	if err != nil || int64(len(b)) > fileMax {
		return "", false
	}
	return headerName(b)
}

// hostPluginRows lists the installed plugins by the part of the installed
// key before '@'. withHooks reads each tickable plugin's folder once for its
// hooks flag (ruling R12): the manifest and the files that can declare a hook,
// not every file (pluginHasHooks).
func (s *Service) hostPluginRows(set bundle.HostSetup, withHooks bool) []hostPluginRef {
	out := []hostPluginRef{}
	seen := map[string]bool{}
	plugins := slices.Clone(set.Plugins)
	sort.SliceStable(plugins, func(i, j int) bool {
		if plugins[i].Name != plugins[j].Name {
			return plugins[i].Name < plugins[j].Name
		}
		return plugins[i].Market < plugins[j].Market
	})
	for _, p := range plugins {
		r := hostPluginRef{row: HostPluginRow{HostRow: HostRow{Name: hostDisplayName(p.Name)}}, item: p}
		switch {
		case p.Refused != "":
			r.row.Reason, r.row.ReasonText = HostReasonInstallPath, HostInstallPathText
		case p.Path == "":
			r.row.Reason, r.row.ReasonText = HostReasonPlace, hostRefusalText(bundle.ReasonImportOutsideHome)
		case !ValidName(p.Name):
			r.row.Reason, r.row.ReasonText = HostReasonBadName, BadNameText
		case !pluginNameOK(p.Name):
			// The plugin a session's Library skills come in (#453): the
			// marketplace row's words for a name a plugin cannot take.
			r.row.Reason, r.row.ReasonText = HostReasonBadName, PluginBadNameText
		default:
			if _, ok := s.st.Get(KindPlugin, p.Name); ok {
				r.row.take(p.Name)
			}
			dup := seen[p.Name]
			seen[p.Name] = true
			if dup {
				r.row.Reason, r.row.ReasonText = HostReasonDuplicate, HostDuplicateText
			} else if withHooks {
				r.row.Hooks = pluginHasHooks(p.Dir)
			}
		}
		out = append(out, r)
	}
	return out
}

// hostMCPRows lists the servers of the host's MCP file, sorted by name. A
// server is taken when the Library has an MCP entry of that name or with that
// url; TakenBy names that entry (the one of the same name first).
func (s *Service) hostMCPRows(set bundle.HostSetup) []hostMCPRef {
	out := []hostMCPRef{}
	byURL := map[string]string{}
	for _, e := range s.st.List() {
		if e.Kind == KindMCP && e.Source.URL != "" {
			if _, ok := byURL[e.Source.URL]; !ok {
				byURL[e.Source.URL] = e.Name
			}
		}
	}
	for _, m := range set.MCP {
		r := hostMCPRef{row: HostMCPRow{HostRow: HostRow{Name: hostDisplayName(m.Name)}, Program: m.Program}}
		switch {
		case m.Program:
			r.row.Reason, r.row.ReasonText = HostReasonProgram, HostProgramText
		case m.Headers:
			r.row.Reason, r.row.ReasonText = HostReasonHeaders, HostHeadersText
		case m.URLSecret:
			r.row.Reason, r.row.ReasonText = HostReasonURLSecret, HostURLSecretText
		case m.Reason != "":
			r.row.Reason, r.row.ReasonText = HostReasonRefused, HostRefusedText
		case m.OtherType || !m.Tickable:
			r.row.Reason, r.row.ReasonText = HostReasonOtherType, HostOtherTypeText
		default:
			r.url = m.URL
		}
		if _, ok := s.st.Get(KindMCP, m.Name); ok {
			r.row.take(m.Name)
		} else if by, ok := byURL[strings.TrimSpace(r.url)]; ok && r.url != "" {
			r.row.take(by)
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].row.Name < out[j].row.Name })
	return out
}

// HostList is what this machine's setup holds that can be copied, by name,
// with whether the Library has it already and why a row cannot be ticked; in
// each group the items the record of what no longer comes along names come
// first (NotCarriedFile). It
// reads the setup fresh, runs nothing and writes nothing; a plugin's folder is
// read once for its hooks flag. ErrNotFound when no host setup is wired.
func (s *Service) HostList() (HostList, error) {
	set, ok := s.hostSetup()
	if !ok {
		return HostList{}, ErrNotFound
	}
	out := HostList{Skills: []HostRow{}, MCP: []HostMCPRow{}, Plugins: []HostPluginRow{}}
	if set.SkillsRefused != "" {
		out.SkillsReason, out.SkillsReasonText = HostReasonPlace, hostListingText(set.SkillsRefused, true, s.f.Limits)
	}
	if set.MCPRefused != "" {
		out.MCPReason, out.MCPReasonText = HostReasonUnreadable, fmt.Sprintf(HostListFileUnreadFormat, set.MCPFilePath)
	}
	if set.PluginsRefused != "" {
		out.PluginsReason, out.PluginsReasonText = HostReasonUnreadable, fmt.Sprintf(HostListFileUnreadFormat, set.PluginListPath)
	}
	for _, r := range s.hostSkillRows(set) {
		out.Skills = append(out.Skills, r.row)
	}
	for _, r := range s.hostMCPRows(set) {
		out.MCP = append(out.MCP, r.row)
	}
	for _, r := range s.hostPluginRows(set, true) {
		out.Plugins = append(out.Plugins, r.row)
	}
	// What boxes no longer get from this machine (NotCarriedFile) comes first
	// in each group, so the user finds it at the top.
	if rec, ok := s.notCarried(); ok {
		recordedFirst(out.Skills, rec.Skills, func(r HostRow) string { return r.Name })
		recordedFirst(out.MCP, rec.MCP, func(r HostMCPRow) string { return r.Name })
		recordedFirst(out.Plugins, rec.Plugins, func(r HostPluginRow) string { return r.Name })
	}
	return out, nil
}

// hostRowRefusal is the refusal for a row that cannot be ticked.
func hostRowRefusal(row HostRow) *Refusal {
	return &Refusal{Code: "host_" + row.Reason, Text: row.ReasonText}
}

// hostChanged is the refusal for an item that is no longer there, or no longer
// the same (D4).
func hostChanged() *Refusal { return &Refusal{Code: "host_changed", Text: HostChangedText} }

// hostCopyErr turns an error of CopyFromHost into the refusal the API sends:
// a refusal with an existing word as it is, the ErrHost* errors with their
// words, anything else (I/O) as it is for the web layer's generic line.
func hostCopyErr(err error) error {
	var ref *Refusal
	switch {
	case errors.As(err, &ref):
		return ref
	case errors.Is(err, ErrHostCredentialURL):
		return &Refusal{Code: "host_credential_url", Text: HostCredentialURLText}
	case errors.Is(err, ErrHostInstallPath):
		return &Refusal{Code: "host_" + HostReasonInstallPath, Text: HostInstallPathText}
	case errors.Is(err, ErrHostTooDeep):
		return &Refusal{Code: "host_too_deep", Text: HostTooDeepText}
	case errors.Is(err, ErrHostChanged):
		return hostChanged()
	}
	var place *hostPlaceError
	if errors.As(err, &place) {
		return &Refusal{Code: "host_" + HostReasonPlace, Text: hostRefusalText(place.reason)}
	}
	if errors.Is(err, ErrHostRefusedPlace) {
		return &Refusal{Code: "host_" + HostReasonPlace, Text: hostRefusalText("")}
	}
	return err
}

// CheckHost looks the named item up again in a fresh host setup (nothing the
// client sent is a path), refuses one that cannot be ticked, and:
//   - skill, plugin: copies it into staging/<id>/<name> (CopyFromHost), stages
//     the check for 15 minutes like a git check, and answers the same step 2
//     with source "host", the digest as the commit and step 2's facts as
//     secrets (hostSecrets: each link leading out of the skill, and
//     bundle.ImportWarnings over the copied files; facts, never a
//     refusal). On any error staging/<id> is removed.
//   - mcp: runs 1a's check of the server's url (ruling R9), with the host's
//     name prefilled; the entry added from it is an ordinary url entry.
//
// ErrNotFound when no host setup is wired or kind is none of the three; a
// name that is not listed any more is the changed refusal (D4).
func (s *Service) CheckHost(ctx context.Context, kind Kind, name string) (CheckResult, error) {
	s.Sweep()
	set, ok := s.hostSetup()
	if !ok {
		return CheckResult{}, ErrNotFound
	}
	switch kind {
	case KindSkill:
		return s.checkHostSkill(set, name)
	case KindPlugin:
		return s.checkHostPlugin(set, name)
	case KindMCP:
		return s.checkHostMCP(ctx, set, name)
	}
	return CheckResult{}, fmt.Errorf("%w: %s", ErrNotFound, kind)
}

// pickRow is the first row of that name that can be ticked, else the first of
// that name.
func pickRow[R any](rows []R, name string, hr func(R) HostRow) (R, bool) {
	var first R
	found := false
	for _, r := range rows {
		row := hr(r)
		if row.Name != name {
			continue
		}
		if row.Reason == "" && !row.Taken {
			return r, true
		}
		if !found {
			first, found = r, true
		}
	}
	return first, found
}

func (s *Service) checkHostSkill(set bundle.HostSetup, name string) (CheckResult, error) {
	ref, ok := pickRow(s.hostSkillRows(set), name, func(r hostSkillRef) HostRow { return r.row })
	if !ok {
		return CheckResult{}, hostChanged()
	}
	if err := hostRowErr(ref.row, KindSkill); err != nil {
		return CheckResult{}, err
	}
	item := HostItem{Kind: KindSkill, Name: name, Dir: ref.item.Dir, Path: ref.item.Path, Source: set.Source, Guard: set.Guard}
	return s.stageHost(item, func(stageDir string, inv Inventory) (*check, error) {
		// What was listed under this name is what was copied: the copy's own
		// header gives the same name.
		got := ref.folder
		if fi, err := os.Lstat(filepath.Join(stageDir, "SKILL.md")); err == nil {
			if n, ok := skillNameOfFile(filepath.Join(stageDir, "SKILL.md"), fi, s.f.Limits.withDefaults().FileBytes); ok {
				got = n
			}
		}
		if got != name {
			return nil, hostChanged()
		}
		return &check{kind: KindSkill, skills: []stagedSkill{{name: name, path: item.Path, inv: inv}}}, nil
	})
}

func (s *Service) checkHostPlugin(set bundle.HostSetup, name string) (CheckResult, error) {
	ref, ok := pickRow(s.hostPluginRows(set, false), name, func(r hostPluginRef) HostRow { return r.row.HostRow })
	if !ok {
		return CheckResult{}, hostChanged()
	}
	if err := hostRowErr(ref.row.HostRow, KindPlugin); err != nil {
		return CheckResult{}, err
	}
	item := HostItem{Kind: KindPlugin, Name: name, Dir: ref.item.Dir, Path: ref.item.Path, Source: set.Source,
		Market: ref.item.Market, Guard: set.Guard}
	return s.stageHost(item, func(stageDir string, inv Inventory) (*check, error) {
		if err := stagedManifestNameErr(stageDir, name); err != nil {
			return nil, err
		}
		desc, err := pluginDescription(stageDir)
		if err != nil {
			return nil, refuseUnsafe(reasonPluginJSON)
		}
		return &check{kind: KindPlugin, plugin: &stagedPlugin{name: name, path: item.Path, description: desc, inv: inv}}, nil
	})
}

// hostRowErr is the refusal for a row that cannot be ticked or is taken, or
// nil.
func hostRowErr(row HostRow, k Kind) error {
	switch {
	case row.Reason != "":
		return hostRowRefusal(row)
	case row.Taken:
		if row.TakenBy != "" {
			return refuseTaken(row.TakenBy)
		}
		return refuseTaken(row.Name)
	}
	return nil
}

// stageHost copies item into staging/<id>/<name> and stages the check mk
// builds from the copy.
func (s *Service) stageHost(item HostItem, mk func(stageDir string, inv Inventory) (*check, error)) (CheckResult, error) {
	if !s.takeSlot() {
		return CheckResult{}, errBusy()
	}
	defer s.freeSlot()
	id, err := newID(s.randSrc)
	if err != nil {
		return CheckResult{}, err
	}
	stageRel := path.Join(stagingDir, id)
	stageDir := filepath.Join(s.libDir, stagingDir, id, item.Name)
	// Any error removes what the copy made, a part-made folder included.
	fail := func(err error) (CheckResult, error) {
		s.removeRel(stageRel)
		return CheckResult{}, err
	}
	if s.testBeforeHostCopy != nil {
		s.testBeforeHostCopy()
	}
	inv, links, err := copyFromHost(item, stageDir, s.f.Limits)
	if err != nil {
		return fail(hostCopyErr(err))
	}
	c, err := mk(stageDir, inv)
	if err != nil {
		return fail(err)
	}
	secrets, err := hostSecrets(stageDir, inv, links, s.f.Limits.withDefaults().FileBytes)
	if err != nil {
		return fail(err)
	}
	c.id, c.at, c.commit = id, s.now(), HostDigest(inv)
	c.from = &hostFrom{path: item.Path, secrets: secrets}
	s.mu.Lock()
	s.checks[id] = c
	for len(s.checks) > maxChecks {
		s.dropOldestLocked()
	}
	s.mu.Unlock()
	return s.result(Address{}, c), nil
}

// hostSecrets is step 2's facts about the staged copy. First one line per
// link in the item that leads out of its own folder (links, from the copy's
// own walk; D10), every one: they are never cut, so links planted as decoys
// cannot push a real one out of sight, and the walk refuses an item with more
// than bundle.MaxLinksOut of them, so they cannot bury it by volume either.
// Then bundle.ImportWarnings over the files in inventory order (the words the
// imports row shows: a secret-looking name at any depth, a line that looks
// like a credential), at most maxHostSecrets, and when more were found one
// last line (HostMoreFormat) says how many. It never echoes a value.
func hostSecrets(stageDir string, inv Inventory, links []HostLink, fileMax int64) ([]string, error) {
	root, err := os.OpenRoot(stageDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var out []string
	for _, l := range links {
		out = append(out, fmt.Sprintf(HostLinkFormat, l.Rel, l.Origin))
	}
	var found []string
	for _, f := range inv.Files {
		fh, err := root.Open(f.Path)
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(io.LimitReader(fh, fileMax+1))
		fh.Close()
		if err != nil {
			return nil, err
		}
		found = append(found, bundle.ImportWarnings(f.Path, b)...)
	}
	if len(found) > maxHostSecrets {
		found = append(found[:maxHostSecrets:maxHostSecrets], fmt.Sprintf(HostMoreFormat, len(found)-maxHostSecrets))
	}
	return append(out, found...), nil
}

// checkHostMCP is 1a's MCP check on the host server's url (R9). The staged
// check carries the server's own name as its prefill when it is a valid
// library name. Nothing but an MCP answer is accepted: an address that turns
// out to be a repository is dropped.
func (s *Service) checkHostMCP(ctx context.Context, set bundle.HostSetup, name string) (CheckResult, error) {
	ref, ok := pickRow(s.hostMCPRows(set), name, func(r hostMCPRef) HostRow { return r.row.HostRow })
	if !ok {
		return CheckResult{}, hostChanged()
	}
	if err := hostRowErr(ref.row.HostRow, KindMCP); err != nil {
		return CheckResult{}, err
	}
	res, err := s.Check(ctx, CheckRequest{Address: ref.url})
	if err != nil {
		return CheckResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, staged := s.checks[res.Check]
	if res.Kind != KindMCP {
		if staged {
			s.dropLocked(c)
		}
		return CheckResult{}, errNotFound()
	}
	if !staged {
		return CheckResult{}, ErrCheckExpired
	}
	c.from = &hostFrom{}
	if ValidName(name) {
		c.name = name
	}
	res.Name = c.name
	return res, nil
}
