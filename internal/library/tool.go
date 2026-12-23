package library

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/hostmatch"
)

// ToolSpec is what a tool entry pins: the exact files CuliBox downloads, one
// for each processor, and the programs they add to a box.
type ToolSpec struct {
	Version  string        `json:"version"` // exact; the label shown
	Files    []ToolFile    `json:"files"`
	Programs []ToolProgram `json:"programs"`
	// Published is when the publisher released this version. Zero: unknown.
	Published time.Time `json:"published,omitzero"`
	// Hosts are websites the programs reach when they run. They are shown on
	// the tool's row only; CuliBox never adds them to a project's Websites.
	Hosts []string `json:"hosts,omitempty"`

	// The three fields below steer what CuliBox itself does at install, so only
	// a shipped entry may set them.

	// Notice is a code for a line the row shows: toolNoticeNoSignin.
	Notice string `json:"notice,omitempty"`
	// Env is a code naming a wrapper fixed in code, which starts each program
	// with the variables it needs: toolEnvGcloud.
	Env string `json:"env,omitempty"`
	// Exclude is folders of the archive that are not unpacked, as the archive
	// names them, before Strip.
	Exclude []string `json:"exclude,omitempty"`
}

// SourceRelease is the Source.Type of a tool made of release files: the
// addresses, fingerprints and sizes are in Entry.Tool, so the source itself
// names nothing.
const SourceRelease = "release"

// validateTool checks a tool entry: a source that is its type alone, and a spec
// held to the rules of the entry's origin.
func (e Entry) validateTool() error {
	if s := e.Source; s.Repo != "" || s.URL != "" || s.Command != "" || len(s.Args) > 0 || s.Path != "" || s.Follows != nil {
		return errors.New("library: a release source has no address of its own")
	}
	if e.Tool == nil {
		return errors.New("library: a tool entry needs its tool spec")
	}
	return e.Tool.validate(e.Origin)
}

// SourceTool is the Source.Type of an MCP server whose program is one of a tool
// of the tool store.
const SourceTool = "tool"

const (
	maxToolMCPArgs = 16
	maxToolMCPArg  = 256 // characters
)

// validateToolMCP checks an MCP server that runs from a tool: which program, with
// which arguments, and at most the provider of the token it is started with. What
// the arguments say is not checked here (toolMCPArgs): a row that fails this costs
// the whole list, and a later CuliBox may know more shapes of a secret. Such a
// server is left out of the session instead (MCPTool.command).
func (e Entry) validateToolMCP() error {
	s, n := e.Source, e.Needs
	if s.Repo != "" || s.URL != "" || s.Path != "" || s.Follows != nil {
		return errors.New("library: a server that runs from a tool has no address")
	}
	if !ValidName(s.Tool) || !toolProgramRE.MatchString(s.Command) {
		return errors.New("library: a server that runs from a tool names the tool and one of its programs")
	}
	if len(n.Hosts)+len(n.Vars)+len(n.LeaveOut) > 0 || n.Recipe != nil {
		return errors.New("library: a server that runs from a tool needs a provider's token or nothing")
	}
	if n.Provider != "" && !toolProviderRE.MatchString(n.Provider) || n.ProviderLabel != "" && (n.Provider == "" || len(n.ProviderLabel) > maxToolVersion || !versionText(n.ProviderLabel)) {
		return errors.New("library: the provider of a server that runs from a tool is not a provider's name")
	}
	if !toolMCPArgsShape(s.Args) {
		return fmt.Errorf("library: arguments: "+ToolMCPArgsFormat, maxToolMCPArgs, maxToolMCPArg)
	}
	return nil
}

func toolMCPArgsShape(args []string) bool {
	return len(args) <= maxToolMCPArgs && !slices.ContainsFunc(args, func(a string) bool {
		return utf8.RuneCountInString(a) > maxToolMCPArg || !utf8.ValidString(a) || strings.ContainsFunc(a, unicode.IsControl)
	})
}

// codeVariableArg is the refusal of an argument with a ${VAR} in it. The agent
// fills those in from its own environment, and one it cannot fill in can cost the
// session its whole MCP config.
const codeVariableArg = "variable_arg"

// toolMCPArgs refuses arguments a server cannot be started with: a wrong shape, a
// secret (a box can read its servers' command lines) and a variable. The words
// never repeat an argument.
func toolMCPArgs(args []string) *Refusal {
	if !toolMCPArgsShape(args) {
		return &Refusal{Code: "bad_args", Text: fmt.Sprintf(ToolMCPArgsFormat, maxToolMCPArgs, maxToolMCPArg)}
	}
	if i, what, ok := bundle.ToolArgsCredential(args); ok {
		return &Refusal{Code: "secret_arg", Text: fmt.Sprintf(ToolMCPSecretFormat, i+1, what)}
	}
	if i, ok := bundle.ArgsVariable(args); ok {
		return &Refusal{Code: codeVariableArg, Text: fmt.Sprintf(ToolMCPVariableFormat, i+1)}
	}
	return nil
}

// ToolFile is the download for one processor.
type ToolFile struct {
	Arch   string `json:"arch"` // "amd64" or "arm64"
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Format string `json:"format"`          // "tar.gz", "tar.xz", "zip" or "bare"
	Strip  int    `json:"strip,omitempty"` // leading folders to drop
}

// ToolProgram is one command a tool adds: the name it is run by, and where its
// file is inside the unpacked files.
type ToolProgram struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

const (
	toolNoticeNoSignin = "no_signin"
	toolEnvGcloud      = "gcloud"
)

const (
	maxToolVersion  = 64
	maxToolURL      = 2048
	maxToolStrip    = 2
	maxToolExcludes = 4
	maxToolPrograms = 64
	maxToolHosts    = 32
	maxToolPath     = 1024 // the store's limit for a path inside a tool
)

var (
	toolProgramRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	// An excluded folder is given to tar one per line and matched as written, so
	// it holds no space, newline or wildcard.
	toolExcludeRE = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	// The provider of a token entry (config.StaticToken).
	toolProviderRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
)

// validate checks the spec's shape. origin is the entry's: anything that is not
// OriginShipped is held to the rules of an added entry.
//
// An error names the field and its position and never repeats the value: a
// refused address can hold a password or a signed query, and errors reach logs
// and screens.
func (t ToolSpec) validate(origin string) error {
	if len(t.Version) > maxToolVersion || !versionText(t.Version) {
		return fmt.Errorf("library: version is 1 to %d characters of visible text", maxToolVersion)
	}
	if len(t.Files) == 0 {
		return errors.New("library: a tool has at least one file")
	}
	for i, f := range t.Files {
		if err := f.validate(fmt.Sprintf("files[%d]", i)); err != nil {
			return err
		}
		if slices.ContainsFunc(t.Files[:i], func(prev ToolFile) bool { return prev.Arch == f.Arch }) {
			return fmt.Errorf("library: files[%d].arch: two files for %s", i, f.Arch)
		}
	}
	if len(t.Programs) == 0 {
		return errors.New("library: a tool adds at least one program")
	}
	if len(t.Programs) > maxToolPrograms {
		return fmt.Errorf("library: a tool adds at most %d programs", maxToolPrograms)
	}
	for i, p := range t.Programs {
		if err := validToolProgram(p); err != nil {
			return fmt.Errorf("library: programs[%d].%w", i, err)
		}
		// Each name is a file in one bin folder, and a Mac's disk does not tell
		// capitals apart.
		if j := slices.IndexFunc(t.Programs[:i], func(prev ToolProgram) bool { return strings.EqualFold(prev.Name, p.Name) }); j >= 0 {
			return fmt.Errorf("library: programs[%d].name is named twice, first at programs[%d]", i, j)
		}
	}
	if len(t.Hosts) > maxToolHosts {
		return fmt.Errorf("library: a tool names at most %d hosts", maxToolHosts)
	}
	for i, h := range t.Hosts {
		if n, ok := hostmatch.Normalize(h); !ok || n != h {
			return fmt.Errorf("library: hosts[%d] is not an exact host name in normal form", i)
		}
		if j := slices.Index(t.Hosts[:i], h); j >= 0 {
			return fmt.Errorf("library: hosts[%d] is the same host as hosts[%d]", i, j)
		}
	}
	return t.validateShippedOnly(origin)
}

// validateShippedOnly checks Notice, Env and Exclude.
func (t ToolSpec) validateShippedOnly(origin string) error {
	if origin != OriginShipped && (t.Notice != "" || t.Env != "" || len(t.Exclude) > 0) {
		return errors.New("library: notice, env and exclude are for a shipped tool only")
	}
	if t.Notice != "" && t.Notice != toolNoticeNoSignin {
		return errors.New("library: notice is not a code CuliBox knows")
	}
	if t.Env != "" && t.Env != toolEnvGcloud {
		return errors.New("library: env is not a code CuliBox knows")
	}
	if len(t.Exclude) == 0 {
		return nil
	}
	if len(t.Exclude) > maxToolExcludes {
		return fmt.Errorf("library: a tool has at most %d exclude folders", maxToolExcludes)
	}
	for i, e := range t.Exclude {
		if !insideTool(e) || !toolExcludeRE.MatchString(e) || strings.HasPrefix(e, "-") {
			return fmt.Errorf("library: exclude[%d] is not a plain folder inside the archive", i)
		}
	}
	for i, f := range t.Files {
		if !f.isTar() {
			return fmt.Errorf("library: exclude works on a tar file only, and files[%d] (%s) is not one", i, f.Arch)
		}
	}
	return nil
}

// validate checks one file. at is where it is in the spec; once the processor
// is known to be one of the two, an error names it too.
func (f ToolFile) validate(at string) error {
	if f.Arch != "amd64" && f.Arch != "arm64" {
		return fmt.Errorf("library: %s.arch is not a processor CuliBox knows (amd64 or arm64)", at)
	}
	bad := func(field, problem string) error {
		return fmt.Errorf("library: %s.%s (%s) %s", at, field, f.Arch, problem)
	}
	if !downloadableURL(f.URL) {
		return bad("url", "is not an https address of a host name on port 443, with no user name, query or fragment")
	}
	if !digestRE.MatchString(f.SHA256) {
		return bad("sha256", "is not 64 lower-case hex characters")
	}
	if f.Size <= 0 {
		return bad("size", "is missing")
	}
	switch f.Format {
	case "tar.gz", "tar.xz", "zip", "bare":
	default:
		return bad("format", "is not tar.gz, tar.xz, zip or bare")
	}
	if f.Strip < 0 || f.Strip > maxToolStrip {
		return bad("strip", fmt.Sprintf("is not 0 to %d", maxToolStrip))
	}
	// Only the tar unpacker drops folders; elsewhere it would be ignored.
	if f.Strip > 0 && !f.isTar() {
		return bad("strip", "works on a tar file only")
	}
	return nil
}

// downloadableURL reports whether raw is an address a tool file can be fetched
// from: https on port 443, on a host name the downloader accepts (so no IP
// address), and nothing that could carry a secret.
func downloadableURL(raw string) bool {
	// url.Parse drops an empty fragment, so the text is checked for "#".
	if len(raw) > maxToolURL || strings.Contains(raw, "#") {
		return false
	}
	u, err := url.Parse(raw)
	// A query can hold a signed, short-lived or secret value, so none is kept.
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		(u.Port() != "" && u.Port() != "443") {
		return false
	}
	host := u.Hostname()
	_, ok := hostmatch.Normalize(host)
	return ok && !strings.HasSuffix(host, ".")
}

func (f ToolFile) isTar() bool { return f.Format == "tar.gz" || f.Format == "tar.xz" }

// validToolProgram checks one program a tool adds. The name becomes a file in
// the tool's bin folder and the path is looked up under its files. The error
// starts with the field's name.
func validToolProgram(p ToolProgram) error {
	if !toolProgramRE.MatchString(p.Name) {
		return errors.New("name is not a program name")
	}
	if !insideTool(p.Path) || len(p.Path) > maxToolPath || !oneLine(p.Path) {
		return errors.New("path is not a clean relative path inside the tool")
	}
	return nil
}

// insideTool reports whether p is a clean relative path that names something
// below the folder it is read from.
func insideTool(p string) bool { return p != "." && fs.ValidPath(p) }

// oneLine reports whether s is text with no control character.
func oneLine(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// versionText reports whether s can be shown as a version: something to read,
// and no character that hides, reorders or breaks the text (as cleanText).
func versionText(s string) bool {
	return utf8.ValidString(s) && strings.TrimSpace(s) != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) || r == unicode.ReplacementChar
	})
}

// clone is a deep copy: ToolFile and ToolProgram hold no reference, so copying
// each slice is enough.
func (t ToolSpec) clone() ToolSpec {
	t.Files = slices.Clone(t.Files)
	t.Programs = slices.Clone(t.Programs)
	t.Hosts = slices.Clone(t.Hosts)
	t.Exclude = slices.Clone(t.Exclude)
	return t
}
