package hosthelper

import (
	"context"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// ghMain is the gh wrapper: it asks the broker for a GitHub token for the repo's
// owner and runs the real gh with it in GH_TOKEN, for this one command only.
func ghMain(args []string, std IO) int {
	if noSession(std.Environ) {
		return agentboxFail(std, "not a CuliBox GitHub session (AGENTBOX_BROKER / AGENTBOX_BROKER_TOKEN unset)")
	}
	// A Host session names the gh on its PATH here. The default is a box's.
	real := getenv(std.Environ, "AGENTBOX_GH_REAL")
	if real == "" {
		real = "/opt/gh/bin/gh"
	}
	// Before any mint: a token for a gh that cannot run would be minted (and
	// audited) for nothing.
	if unix.Access(at(std.Dir, real), unix.X_OK) != nil {
		return agentboxFail(std, "gh is not installed on this machine; install it, then start a new session")
	}
	environ := std.Environ
	switch t := resolveTarget(args, std); {
	case t == nil:
		return agentboxFail(std, "cannot tell which GitHub owner to use (no -R, GH_REPO, origin remote or AGENTBOX_GH_OWNERS)")
	case t.bad != "":
		return agentboxFail(std, "cannot read the repository in "+quote(t.bad)+"; use -R OWNER/REPO")
	case t.other:
		// Another host: no broker call, no token. CuliBox holds none for it.
	default:
		token, _, err := mintGitHub(environ, t.ref)
		if err != nil {
			return agentboxFail(std, err.Error())
		}
		environ = append(environ[:len(environ):len(environ)], "GH_TOKEN="+token)
	}
	code, err := run(append([]string{real}, args...), environ, std, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT)
	if err != nil {
		agentboxSay(std, "cannot run gh ("+err.Error()+")")
	}
	return code
}

// target is what a gh command is about: a repo (or only an owner) on
// github.com, something on another host, or a value that cannot be read.
type target struct {
	ref   repoRef
	other bool
	bad   string
}

// otherHost: a host that is not github.com is not ours to answer for. The token
// is a github.com one and must never be sent anywhere else.
func otherHost(h string) bool { return h != "" && !strings.EqualFold(h, "github.com") }

// The patterns spell out their letters and "any character" instead of using (?i)
// and a dot: in Go those also match letters (a long s) and line ends that they do
// not match in the scripts.
const (
	reScheme = `(?:[hH][tT][tT][pP][sS]?|[sS][sS][hH]|[gG][iI][tT])://`
	reGitHub = `[gG][iI][tT][hH][uU][bB]\.[cC][oO][mM]`
	reDotGit = `(?:\.[gG][iI][tT])?`
	reAny    = `[^\n\r\x{2028}\x{2029}]*`
)

var (
	specURL = regexp.MustCompile(`^` + reScheme + `(?:[^@/]+@)?([^/:]+)(?::[0-9]+)?(?:/(` + reAny + `))?$`)
	specSCP = regexp.MustCompile(`^(?:[^@/:]+@)?([^/:@]+):(` + reAny + `)$`)

	remoteURL = regexp.MustCompile(`^` + reScheme + `(?:[^@/]+@)?` + reGitHub + `(?::[0-9]+)?/([^/]+)/([^/]+?)` + reDotGit + `/?$`)
	remoteSCP = regexp.MustCompile(`^(?:[^@/]+@)?` + reGitHub + `:([^/]+)/([^/]+?)` + reDotGit + `/?$`)
)

// repoSpec reads what gh accepts for a repository: [HOST/]OWNER/REPO, a URL or
// the scp form; nil for "". A value that is there but cannot be read is bad, and
// the caller fails closed on it: going on to another source could mint for the
// wrong owner (GitHub does not scope a personal token, so the repo named here is
// the only scope).
func repoSpec(s string) *target {
	if s == "" {
		return nil
	}
	m := specURL.FindStringSubmatch(s)
	if m == nil {
		m = specSCP.FindStringSubmatch(s)
	}
	var p []string
	if m != nil {
		if otherHost(m[1]) {
			return &target{other: true}
		}
		path := strings.TrimSuffix(m[2], "/")
		if i := len(path) - len(".git"); i >= 0 && strings.EqualFold(path[i:], ".git") {
			path = path[:i]
		}
		p = strings.Split(path, "/")
	} else if p = strings.Split(s, "/"); len(p) == 3 {
		if otherHost(p[0]) {
			return &target{other: true}
		}
		p = p[1:]
	}
	if len(p) != 2 || p[0] == "" || p[1] == "" {
		return &target{bad: s}
	}
	return &target{ref: repoRef{p[0], p[1]}}
}

// repoFromArgs is the first -R/--repo target, or another host when any flag
// names one (--hostname too). A flag's value is looked at as an argument again,
// so nothing that could name another host is passed over.
func repoFromArgs(args []string) *target {
	var found *target
	for i, a := range args {
		if a == "--" {
			break
		}
		next := ""
		if i+1 < len(args) {
			next = args[i+1]
		}
		spec, host := "", ""
		if a == "-R" || a == "--repo" {
			spec = next
		} else if v, ok := strings.CutPrefix(a, "--repo="); ok {
			spec = v
		} else if v, ok := strings.CutPrefix(a, "-R"); ok {
			spec = v
		} else if a == "--hostname" {
			host = next
		} else if v, ok := strings.CutPrefix(a, "--hostname="); ok {
			host = v
		}
		if otherHost(host) {
			return &target{other: true}
		}
		t := repoSpec(spec)
		if t != nil && (t.other || t.bad != "") {
			return t
		}
		if found == nil {
			found = t
		}
	}
	return found
}

// repoFromOrigin is the current folder's origin remote, nil when there is none
// on github.com.
func repoFromOrigin(std IO) *target {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var out []byte
	err := startOnPath([]string{"git", "remote", "get-url", "origin"}, std.Environ, std.Dir, func(file string, argv []string) (err error) {
		cmd := exec.CommandContext(ctx, file)
		cmd.Args, cmd.Env, cmd.Dir = argv, childEnv(std.Environ), std.Dir
		cmd.WaitDelay = time.Second // something git started may still hold the pipe
		out, err = cmd.Output()
		return err
	})
	if err != nil {
		return nil
	}
	url := strings.TrimSpace(string(out))
	for _, re := range []*regexp.Regexp{remoteURL, remoteSCP} {
		if m := re.FindStringSubmatch(url); m != nil {
			return &target{ref: repoRef{m[1], m[2]}}
		}
	}
	return nil
}

// resolveTarget is the first source that names something: the flags, GH_REPO,
// the origin remote, then the first owner of the binding.
func resolveTarget(args []string, std IO) *target {
	if otherHost(getenv(std.Environ, "GH_HOST")) {
		return &target{other: true}
	}
	if t := repoFromArgs(args); t != nil {
		return t
	}
	if t := repoSpec(getenv(std.Environ, "GH_REPO")); t != nil {
		return t
	}
	if t := repoFromOrigin(std); t != nil {
		return t
	}
	for _, o := range strings.Split(getenv(std.Environ, "AGENTBOX_GH_OWNERS"), ",") {
		if o = strings.TrimSpace(o); o != "" {
			return &target{ref: repoRef{Owner: o}}
		}
	}
	return nil
}
