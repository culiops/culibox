// Package hostlogin reports which kinds of credential this machine already has
// a login for, so a Host start can default to using it. It answers presence
// only: it never returns, logs or keeps a token or secret value, and it reads
// only the daemon user's own files, never a session's hidden view.
package hostlogin

import (
	"bufio"
	"io"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/culiops/culibox/internal/awshost"
	"github.com/culiops/culibox/internal/launcher"
)

// maxFileBytes bounds how much of any one file is read.
const maxFileBytes = 1 << 20

// Probe is the machine the detector looks at. Every effect is injected so the
// tests run over a fixture home; there is no GOOS branch (macOS uses the same
// paths and its keychain is never touched).
type Probe struct {
	Getenv func(string) string
	Home   string
	// Open opens a file the probe reads; nil means OpenRegular, which is what
	// the daemon uses. Only a regular file may be read: open(2) on a FIFO with
	// no writer blocks forever, and the /api/meta probe runs under a lock.
	Open        func(path string) (io.ReadCloser, error)
	AWSProfiles func() ([]awshost.Profile, error)
}

// OpenRegular opens path for reading only when it is a regular file (a
// symlink to one counts: gh and git follow them). The open never blocks and the
// type is judged on the open file, so a FIFO swapped in after any earlier look
// is refused, not waited on (awshost.OpenRegular).
func OpenRegular(path string) (io.ReadCloser, error) {
	f, err := awshost.OpenRegular(path)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// GitHub reports whether the machine has a GitHub login. Sources, in order:
// GH_TOKEN or GITHUB_TOKEN set (presence only), a `user:` under github.com in
// gh's hosts.yml, a github.com entry in ~/.git-credentials. The token value in
// any of them is never inspected.
func (p Probe) GitHub() bool {
	if p.Getenv("GH_TOKEN") != "" || p.Getenv("GITHUB_TOKEN") != "" {
		return true
	}
	if p.hostsYmlHasUser() {
		return true
	}
	return p.gitCredentialsHasGitHub()
}

// AWS reports whether the host's AWS config file lists at least one profile.
func (p Probe) AWS() bool {
	if p.AWSProfiles == nil {
		return false
	}
	profiles, err := p.AWSProfiles()
	return err == nil && len(profiles) > 0
}

// Kinds lists the kinds with an own login, in the fixed order github, aws. It
// is never nil.
func (p Probe) Kinds() []string {
	kinds := []string{}
	if p.GitHub() {
		kinds = append(kinds, launcher.OwnLoginGitHub)
	}
	if p.AWS() {
		kinds = append(kinds, launcher.OwnLoginAWS)
	}
	return kinds
}

// ghConfigDir is where the gh CLI keeps its config: $GH_CONFIG_DIR, else
// $XDG_CONFIG_HOME/gh, else ~/.config/gh. The first one set wins, whether or
// not it holds a file.
func (p Probe) ghConfigDir() string {
	if d := p.Getenv("GH_CONFIG_DIR"); d != "" {
		return d
	}
	if d := p.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "gh")
	}
	return filepath.Join(p.Home, ".config", "gh")
}

// lines calls fn for each line of the file at path (at most maxFileBytes of it)
// until fn returns true. A missing, unreadable or non-regular file (a FIFO, a
// device, a directory, or a symlink to one) is no lines (OpenRegular).
func (p Probe) lines(path string, fn func(line string) bool) bool {
	open := p.Open
	if open == nil {
		open = OpenRegular
	}
	f, err := open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(io.LimitReader(f, maxFileBytes))
	sc.Buffer(make([]byte, 0, 64*1024), maxFileBytes)
	for sc.Scan() {
		if fn(sc.Text()) {
			return true
		}
	}
	return false
}

// hostsYmlHasUser scans gh's hosts.yml with no YAML parser: inside the
// column-0 `github.com:` block, a trimmed line that starts with `user:` and has
// a non-empty rest. Every other line (oauth_token included) is skipped
// unexamined. The keychain form (user, no token) counts.
func (p Probe) hostsYmlHasUser() bool {
	inBlock := false
	return p.lines(filepath.Join(p.ghConfigDir(), "hosts.yml"), func(line string) bool {
		line = strings.TrimRight(line, " \t\r")
		if line == "" {
			return false
		}
		if line[0] != ' ' && line[0] != '\t' {
			inBlock = line == "github.com:"
			return false
		}
		if !inBlock {
			return false
		}
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "user:")
		if !ok {
			return false
		}
		rest = strings.Trim(strings.TrimSpace(rest), `"'`)
		return rest != ""
	})
}

// gitCredentialsHasGitHub reports whether any line of ~/.git-credentials is a
// github.com URL. Only the host is looked at; the password is never read.
func (p Probe) gitCredentialsHasGitHub() bool {
	return p.lines(filepath.Join(p.Home, ".git-credentials"), func(line string) bool {
		u, err := url.Parse(strings.TrimSpace(line))
		return err == nil && u.Hostname() == "github.com"
	})
}
