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
	maxToolStrip    = 2
	maxToolExcludes = 4
	maxToolPath     = 1024 // the store's limit for a path inside a tool
)

var (
	toolProgramRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	// An excluded folder is given to tar one per line and matched as written, so
	// it holds no space, newline or wildcard.
	toolExcludeRE = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
)

// validate checks the spec's shape. origin is the entry's: anything that is not
// OriginShipped is held to the rules of an added entry.
func (t ToolSpec) validate(origin string) error {
	if t.Version == "" || len(t.Version) > maxToolVersion || !oneLine(t.Version) {
		return fmt.Errorf("library: a tool's version is 1 to %d characters of text", maxToolVersion)
	}
	if len(t.Files) == 0 {
		return errors.New("library: a tool has at least one file")
	}
	for i, f := range t.Files {
		if err := f.validate(); err != nil {
			return err
		}
		if slices.ContainsFunc(t.Files[:i], func(prev ToolFile) bool { return prev.Arch == f.Arch }) {
			return fmt.Errorf("library: a tool has two files for %s", f.Arch)
		}
	}
	if len(t.Programs) == 0 {
		return errors.New("library: a tool adds at least one program")
	}
	for i, p := range t.Programs {
		if err := validToolProgram(p); err != nil {
			return err
		}
		// Each name is a file in one bin folder, and a Mac's disk does not tell
		// capitals apart.
		if slices.ContainsFunc(t.Programs[:i], func(prev ToolProgram) bool { return strings.EqualFold(prev.Name, p.Name) }) {
			return fmt.Errorf("library: program %q is named twice", p.Name)
		}
	}
	for _, h := range t.Hosts {
		if n, ok := hostmatch.Normalize(h); !ok || n != h {
			return fmt.Errorf("library: tool host %q is not an exact host name in normal form", h)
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
		return fmt.Errorf("library: unknown tool notice %q", t.Notice)
	}
	if t.Env != "" && t.Env != toolEnvGcloud {
		return fmt.Errorf("library: unknown tool env %q", t.Env)
	}
	if len(t.Exclude) == 0 {
		return nil
	}
	if len(t.Exclude) > maxToolExcludes {
		return fmt.Errorf("library: a tool has at most %d exclude folders", maxToolExcludes)
	}
	for _, e := range t.Exclude {
		if !insideTool(e) || !toolExcludeRE.MatchString(e) || strings.HasPrefix(e, "-") {
			return fmt.Errorf("library: exclude %q is not a plain folder inside the archive", e)
		}
	}
	for _, f := range t.Files {
		if !f.isTar() {
			return fmt.Errorf("library: exclude works on a tar file only, not %s", f.Format)
		}
	}
	return nil
}

func (f ToolFile) validate() error {
	if f.Arch != "amd64" && f.Arch != "arm64" {
		return fmt.Errorf("library: unknown processor %q", f.Arch)
	}
	u, err := url.Parse(f.URL)
	// A query can hold a signed, short-lived or secret value, so none is kept.
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || (u.Port() != "" && u.Port() != "443") {
		return errors.New("library: a tool file is an https:// address on port 443 with no user name and no query")
	}
	if !digestRE.MatchString(f.SHA256) {
		return errors.New("library: a tool file needs a sha256 of 64 lower-case hex characters")
	}
	if f.Size <= 0 {
		return errors.New("library: a tool file needs its size")
	}
	switch f.Format {
	case "tar.gz", "tar.xz", "zip", "bare":
	default:
		return fmt.Errorf("library: unknown tool file format %q", f.Format)
	}
	if f.Strip < 0 || f.Strip > maxToolStrip {
		return fmt.Errorf("library: strip is 0 to %d", maxToolStrip)
	}
	// Only the tar unpacker drops folders; elsewhere it would be ignored.
	if f.Strip > 0 && !f.isTar() {
		return fmt.Errorf("library: strip works on a tar file only, not %s", f.Format)
	}
	return nil
}

func (f ToolFile) isTar() bool { return f.Format == "tar.gz" || f.Format == "tar.xz" }

// validToolProgram checks one program a tool adds. The name becomes a file in
// the tool's bin folder and the path is looked up under its files.
func validToolProgram(p ToolProgram) error {
	if !toolProgramRE.MatchString(p.Name) {
		return fmt.Errorf("library: invalid program name %q", p.Name)
	}
	if !insideTool(p.Path) || len(p.Path) > maxToolPath || !oneLine(p.Path) {
		return fmt.Errorf("library: program %q needs a relative path inside the tool", p.Name)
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

// clone is a deep copy: ToolFile and ToolProgram hold no reference, so copying
// each slice is enough.
func (t ToolSpec) clone() ToolSpec {
	t.Files = slices.Clone(t.Files)
	t.Programs = slices.Clone(t.Programs)
	t.Hosts = slices.Clone(t.Hosts)
	t.Exclude = slices.Clone(t.Exclude)
	return t
}
