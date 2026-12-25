package launcher

// This file answers one question about a Host session of the default account: does
// it sign in with this machine's own login, at Claude's own service? The token saved
// on that account can stand in only for that. With an API key, a key helper or a
// token in the person's Claude settings the agent uses that one, saved token or not;
// with another address there, the saved token would be sent to it.
//
// `auth status` names a credential that wins over the login, as far as it sees one
// from the home folder, and says nothing of an address (measured on Claude Code
// 2.1.354). So the settings are read as well, for names only: no value leaves this
// file, and none is a credential file.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/memhome"
)

// OtherSignIn is what a session signs in with instead of this machine's login, or
// what can send it to another address. The zero value: the login, at Claude's own.
type OtherSignIn struct {
	Kind string `json:"kind"`
	// Name is the variable or setting, Where the file it is in, in words for the
	// person. Both "" when only the agent's own answer says so.
	Name  string `json:"name,omitempty"`
	Where string `json:"where,omitempty"`
}

// The kinds. The ones that sign Claude in come first in signInKinds.
const (
	OtherKey      = "api_key"
	OtherHelper   = "key_helper"
	OtherToken    = "token"
	OtherProvider = "provider" // Bedrock, Vertex and so on
	OtherRoute    = "route"    // it can change the address, or what is sent to it
	OtherUnknown  = "unknown"  // something CuliBox cannot read or does not know
)

var signInKinds = []string{OtherKey, OtherHelper, OtherToken, OtherProvider, OtherUnknown, OtherRoute}

// ErrOtherSignIn: the session does not sign in with this machine's login at Claude's
// own service, so the saved token cannot stand in for it.
var ErrOtherSignIn = errors.New("this session's Claude settings give it another sign-in or another address, so the saved token is not used and nothing was changed")

// firstOther is the one of found that says most: what signs Claude in before what
// can only change its address, and of one kind the first.
func firstOther(found ...OtherSignIn) (best OtherSignIn) {
	at := len(signInKinds)
	for _, o := range found {
		if i := slices.Index(signInKinds, o.Kind); i >= 0 && i < at {
			best, at = o, i
		}
	}
	return best
}

// signInMethod reads `auth status --json` for a way in that is not the login: a
// claude.ai login, or the key /login makes for a Console account. A word this build
// does not know is not one.
func signInMethod(answer map[string]any) OtherSignIn {
	str := func(k string) string { v, _ := answer[k].(string); return v }
	if p := str("apiProvider"); p != "" && p != "firstParty" {
		return OtherSignIn{Kind: OtherProvider}
	}
	switch str("authMethod") {
	case "claude.ai":
		return OtherSignIn{}
	case "api_key":
		if str("apiKeySource") == "/login managed key" {
			return OtherSignIn{}
		}
		return OtherSignIn{Kind: OtherKey}
	case "api_key_helper":
		return OtherSignIn{Kind: OtherHelper}
	case "oauth_token":
		return OtherSignIn{Kind: OtherToken}
	case "third_party":
		return OtherSignIn{Kind: OtherProvider}
	}
	return OtherSignIn{Kind: OtherUnknown}
}

var plainName = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)

// switchedOff reports whether the variable is a provider's switch with a value that
// says no (measured on 2.1.354, which takes any value but a plain yes for one).
func switchedOff(name, value string) bool {
	if !strings.HasPrefix(name, "CLAUDE_CODE_USE_") {
		return false
	}
	return slices.Contains([]string{"0", "false", "no", "off"}, strings.ToLower(strings.TrimSpace(value)))
}

// otherVariable is what a variable with a value says, zero when it is not about the
// sign-in.
func otherVariable(name, where string) OtherSignIn {
	if !claudeCredentialEnv(name) {
		return OtherSignIn{}
	}
	o := OtherSignIn{Kind: OtherRoute, Name: name, Where: where}
	switch {
	case name == "ANTHROPIC_API_KEY":
		o.Kind = OtherKey
	case name == "ANTHROPIC_AUTH_TOKEN" || name == account.TokenEnv:
		o.Kind = OtherToken
	case strings.HasPrefix(name, "CLAUDE_CODE_USE_") || strings.HasPrefix(name, "AWS_BEARER_TOKEN_"):
		o.Kind = OtherProvider
	}
	if !plainName.MatchString(name) { // a project's file can hold any name
		o.Name = "a variable"
	}
	return o
}

// claudeSettingsMax is the most of one file that is read: .claude.json keeps the
// history of every project.
const claudeSettingsMax = 32 << 20

// claudeManagedDir is where Claude Code has the settings an organisation manages.
// A test points it elsewhere.
var claudeManagedDir = func() string {
	if runtime.GOOS == "darwin" {
		return "/Library/Application Support/ClaudeCode"
	}
	return "/etc/claude-code"
}()

// settingsSignIn reads the settings that a Host session with env, args and folder
// cwd starts with. dir is the folder the agent says it keeps its own in
// (loginAnswer.dir), "" to go by env. Which sources the arguments turn off is not
// asked, so one of those can count. Settings that no file here holds are not read:
// what an organisation sends from its own server or through device management.
func settingsSignIn(env map[string]string, dir, cwd string, args []string) OtherSignIn {
	var found []OtherSignIn
	add := func(where, path string) { found = append(found, settingsFile(path, where)) }

	const managed = "the managed settings"
	add(managed, filepath.Join(claudeManagedDir, "managed-settings.json"))
	dropIns := filepath.Join(claudeManagedDir, "managed-settings.d")
	ents, _ := os.ReadDir(dropIns)
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".json") {
			add(managed, filepath.Join(dropIns, e.Name()))
		}
	}

	for i, a := range args { // also after a "--", which can be the value of an option
		name, v, joined := strings.Cut(a, "=")
		if name == "--worktree" || worktreeLetter.MatchString(a) {
			found = append(found, OtherSignIn{Kind: OtherUnknown, Where: "this project's arguments (--worktree)"})
		}
		if name != "--settings" {
			continue
		}
		if !joined {
			if i+1 == len(args) {
				break
			}
			v = args[i+1]
		}
		const where = "this project's arguments (--settings)"
		switch {
		case strings.HasPrefix(strings.TrimSpace(v), "{"):
			found = append(found, settingsWords([]byte(v), where))
		case filepath.IsAbs(v) || cwd != "":
			if !filepath.IsAbs(v) {
				v = filepath.Join(cwd, v)
			}
			add(where, v)
		}
	}

	home := env["HOME"]
	mine := func(path string) {
		shown := path
		if rel, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok && home != "" {
			shown = "~/" + rel
		}
		add(shown, path)
	}
	if cwd != "" {
		for _, f := range []string{".claude/settings.local.json", ".claude/settings.json"} {
			add("this folder's "+f, filepath.Join(cwd, filepath.FromSlash(f)))
		}
		// In a folder of a repo or a worktree the agent takes the local settings of
		// the main checkout's root too, and not the shared ones (measured on 2.1.354,
		// in the terminal).
		mine(filepath.Join(memhome.ClaudeProjectRoot(cwd), ".claude", "settings.local.json"))
	}
	if dir = cmp.Or(dir, env[claudeConfigDir]); dir == "" && home != "" {
		dir = filepath.Join(home, ".claude")
	}
	if dir != "" && !filepath.IsAbs(dir) { // another one for the check, asked from home, than for the session
		found = append(found, OtherSignIn{Kind: OtherUnknown, Where: "a folder that is not a full path (" + claudeConfigDir + ")"})
	} else if dir != "" {
		for _, f := range []string{"settings.json", ".claude.json", ".config.json"} {
			mine(filepath.Join(dir, f))
		}
		if filepath.Base(dir) == ".claude" { // without the variable that names it, one file is beside it
			mine(filepath.Join(filepath.Dir(dir), ".claude.json"))
		}
	}
	return firstOther(found...)
}

// worktreeLetter is --worktree by its letter, alone or among others. It starts the
// agent in a new worktree, which has the committed settings and not the ones here.
var worktreeLetter = regexp.MustCompile(`^-[A-Za-z]*w`)

// throughProc reports whether path, with the links on its way, goes through /proc or
// /dev/fd: the agent finds itself there, and this process something else.
func throughProc(path string) bool {
	at, rest := "/", strings.Split(path, "/")
	for links := 0; len(rest) > 0; {
		name := rest[0]
		rest = rest[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			at = filepath.Dir(at)
			continue
		}
		next := filepath.Join(at, name)
		if next == "/proc" || next == "/dev/fd" {
			return true
		}
		to, err := os.Readlink(next)
		if err != nil { // no link, or nothing
			at = next
			continue
		}
		if links++; links > 255 { // nobody follows that many
			return false
		}
		if filepath.IsAbs(to) {
			at = "/"
		}
		rest = append(strings.Split(to, "/"), rest...)
	}
	return false
}

// settingsFile is settingsWords of a file. One that is there and cannot be read, or
// is too large, may say anything. So may what is no file, and it is not opened: a pipe
// would take from the agent what it says, a terminal never ends. A path that leads
// nowhere, or that this user may not read, says nothing to the agent either.
func settingsFile(path, where string) OtherSignIn {
	unknown := OtherSignIn{Kind: OtherUnknown, Where: where}
	if throughProc(path) {
		return unknown
	}
	st, err := os.Stat(path)
	switch null, nullErr := os.Stat(os.DevNull); {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.ENOTDIR), errors.Is(err, syscall.ELOOP):
		return OtherSignIn{}
	case err != nil:
		return unknown
	case st.IsDir(), nullErr == nil && os.SameFile(st, null):
		return OtherSignIn{}
	case !st.Mode().IsRegular():
		return unknown
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) // it can be another one by now
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		return OtherSignIn{}
	}
	if err != nil {
		return unknown
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return unknown
	}
	b, err := io.ReadAll(io.LimitReader(f, claudeSettingsMax+1))
	if err != nil || len(b) > claudeSettingsMax {
		return unknown
	}
	return settingsWords(b, where)
}

// routeSettings are the settings beside env that name a gateway to sign in at. The
// names are the agent's (2.1.354); what each does was not measured. Not among them:
// customHeadersHelper, whose headers cannot be the ones that say where to or who.
var routeSettings = []string{"forceLoginGatewayUrl", "inferenceIdpOidc"}

// settingsWords is what one settings document says, by the names in it. One that is
// not valid JSON here may say anything: the agent leaves most of those out, but takes
// UTF-16 and any depth. The names are compared as they are written, as it does;
// Go's struct fields would take another case for the same.
func settingsWords(b []byte, where string) OtherSignIn {
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	if len(bytes.TrimSpace(b)) == 0 {
		return OtherSignIn{}
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(b, &doc) != nil {
		return OtherSignIn{Kind: OtherUnknown, Where: where}
	}
	var env map[string]any // one of another shape is none for the agent either
	var helper any
	_ = json.Unmarshal(doc["env"], &env)
	_ = json.Unmarshal(doc["apiKeyHelper"], &helper)
	set := func(v any) bool { return v != nil && v != "" }
	var found []OtherSignIn
	if set(helper) {
		found = append(found, OtherSignIn{OtherHelper, "apiKeyHelper", where})
	}
	for _, k := range routeSettings {
		var v any
		if _ = json.Unmarshal(doc[k], &v); set(v) {
			found = append(found, OtherSignIn{OtherRoute, k, where})
		}
	}
	names := make([]string, 0, len(env))
	for n, v := range env {
		if set(v) && !switchedOff(n, fmt.Sprint(v)) {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	for _, n := range names {
		found = append(found, otherVariable(n, where))
	}
	return firstOther(found...)
}

// A project on the login shell gets what that shell's files export, and only a run
// of the shell can say what that is. The check prints the names, then a mark that all
// are there, then goes to the home folder ($4) and becomes `auth status`. All of that
// goes to descriptor 3, which shellCheck makes the check's output: what the files print
// themselves is no answer, for it can be text of the folder they start in. A switch
// that is off (switchedOff) is not named. Whatever leads the agent to other settings
// and another login than this machine's own ones is named when it is not what the shell
// was given: the home folder ($1), Claude's folder ($2), the folder it started in ($3).
//
// A session that got the token goes through the guard first, for its shell can do more
// than the check's: it has a terminal, where startup files may ask something. The
// guard drops the token when there is a name now that the check did not have ($4), or
// one of those folders is another one, and says so. It drops it too when it cannot
// look. It waits before it says so: what a program prints before CuliBox looks at its
// terminal is lost.
const (
	shellNameTest = `(ENVIRON[k] != "" && k != "CLAUDE_CONFIG_DIR" && (k ~ /^(ANTHROPIC|CLAUDE|AWS_BEARER_TOKEN)_/ || k ~ /^(USE_LOCAL_OAUTH|USE_STAGING_OAUTH|AGENT_PROXY_AUTH_TOKEN)$/) && !(k ~ /^CLAUDE_CODE_USE_/ && tolower(ENVIRON[k]) ~ /^[ \t]*(0|false|no|off)[ \t]*$/))`
	shellMoved    = `(ENVIRON["HOME"] "" != ARGV[1] "") ? "HOME" : (ENVIRON["CLAUDE_CONFIG_DIR"] "" != ARGV[2] "") ? "CLAUDE_CONFIG_DIR" : (ARGV[3] != "") ? "PWD" : ""`
	shellFolders  = `"$1" "$2" "$([ "$3" -ef . ] || echo moved)"` // -ef: a Mac takes a name in another letter case for the same folder

	shellNamesScript = `awk 'BEGIN { for (k in ENVIRON) if ` + shellNameTest + ` print "` + shellNameMark + `" k; moved = ` + shellMoved + `; if (moved != "") print "` + shellNameMark + `" moved; print "` + shellNameMark + `" }' ` + shellFolders + ` >&3; cd -- "$4" || exit; shift 4; exec "$@" >&3 3>&-`
	shellGuardScript = `culibox_new=$(awk 'BEGIN { n = split(ARGV[4], known, " "); for (i = 1; i <= n; i++) seen[known[i]] = 1; new = ` + shellMoved + `; for (k in ENVIRON) if (!(k in seen) && ` + shellNameTest + `) new = k; if (new == "") exit 0; if (new !~ /^[A-Za-z0-9_]+$/) new = "a variable"; print new; exit 1 }' ` + shellFolders + ` "$4") || { unset ` + account.TokenEnv + `; sleep 1; echo "CuliBox: your login shell set ${culibox_new:-something} here, so this session does not get the token you saved." >&2; }; shift 4; exec "$@"`

	shellNameMark = "culibox-env "
	shellFiles    = "your login shell's startup files"
)

// shellCheck runs a check that goes through the login shell, for what it sends to
// descriptor 3 alone.
func shellCheck(argv []string) []string {
	return append([]string{"/bin/sh", "-c", `exec 3>&1 >/dev/null; exec "$@"`, "sh"}, argv...)
}

// statusCommand is `auth status` for cfg as loginArgv takes it, to start in from.
func statusCommand(cfg config.AgentConfig, env map[string]string, from, home string) []string {
	cmd := []string{cfg.Bin, "auth", "status", "--json"}
	if cfg.BasePolicy() == config.BaseLogin {
		cmd = append([]string{"/bin/sh", "-c", shellNamesScript, "sh", env["HOME"], env[claudeConfigDir], from, home}, cmd...)
	}
	return cmd
}

// shellGuard is what goes before the command of a session with env in cwd that got the
// token: names are the ones the check had.
func shellGuard(names []string, env map[string]string, cwd string) []string {
	known := strings.Join(append([]string{account.TokenEnv}, names...), " ")
	return []string{"/bin/sh", "-c", shellGuardScript, "sh", env["HOME"], env[claudeConfigDir], cwd, known}
}

// shellNames reads what a login shell's check sent before the agent's answer, which is
// the rest: the names, and what they say. was is the env the shell was given: what is
// in it is no word of the shell's files. A shell that goes to another folder leaves
// open which settings and login the agent has. Without the mark after the names there
// is no answer.
func shellNames(out []byte, was map[string]string) (names []string, other OtherSignIn, answer []byte) {
	var found []OtherSignIn
	for {
		line, rest, whole := bytes.Cut(out, []byte("\n"))
		name, ok := strings.CutPrefix(string(line), shellNameMark)
		if !ok || !whole {
			return names, OtherSignIn{Kind: OtherUnknown, Where: shellFiles}, nil
		}
		out = rest
		switch {
		case name == "":
			return names, firstOther(found...), out
		case name == "HOME", name == claudeConfigDir, name == "PWD":
			found = append(found, OtherSignIn{OtherUnknown, name, shellFiles})
		case was[name] == "":
			found = append(found, otherVariable(name, shellFiles))
		}
		if plainName.MatchString(name) {
			names = append(names, name)
		}
	}
}
