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
	if dir != "" {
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

// settingsFile is settingsWords of a file. One that is there and cannot be read, or
// is too large, may say anything. So may what is no file, and it is not opened: a pipe
// would take from the agent what it says, a terminal never ends. A path that leads
// nowhere, or that this user may not read, says nothing to the agent either.
func settingsFile(path, where string) OtherSignIn {
	unknown := OtherSignIn{Kind: OtherUnknown, Where: where}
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

// routeSettings are the settings beside env that can change where a session's
// requests go or what goes with them: headers from a program, and a gateway to sign
// in at. Their names are the agent's (2.1.354); what each does was not measured.
var routeSettings = []string{"customHeadersHelper", "forceLoginGatewayUrl", "inferenceIdpOidc"}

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
// of the shell can say what that is: the check prints the names, then goes to the home
// folder ($1) and becomes the agent. The files can have printed too, without ending the line, so an empty one
// goes first. The last line says that all names are there. A switch that is off
// (switchedOff) is not named.
const (
	shellNamesScript = `awk 'BEGIN { print ""; for (k in ENVIRON) if (ENVIRON[k] != "" && k ~ /^(ANTHROPIC|CLAUDE|AWS_BEARER_TOKEN)_/ && !(k ~ /^CLAUDE_CODE_USE_/ && tolower(ENVIRON[k]) ~ /^[ \t]*(0|false|no|off)[ \t]*$/)) print "` + shellNameMark + `" k; print "` + shellNameMark + `" }'; cd -- "$1" || exit; shift; exec "$@"`
	shellNameMark    = "culibox-env "
	shellFiles       = "your login shell's startup files"
)

// statusCommand is `auth status` for cfg as loginArgv takes it.
func statusCommand(cfg config.AgentConfig, home string) []string {
	cmd := []string{cfg.Bin, "auth", "status", "--json"}
	if cfg.BasePolicy() == config.BaseLogin {
		cmd = append([]string{"/bin/sh", "-c", shellNamesScript, "sh", home}, cmd...)
	}
	return cmd
}

// shellSignIn reads the names a login shell's check printed. was is the env the
// shell was given: what is in it is no word of the shell's files. dir is
// loginAnswer.dir: without it a CLAUDE_CONFIG_DIR there leaves open which settings
// the agent has.
func shellSignIn(out []byte, was map[string]string, dir string) OtherSignIn {
	var found []OtherSignIn
	whole := false
	for line := range strings.Lines(string(out)) {
		name, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), shellNameMark)
		switch {
		case !ok:
		case name == "":
			whole = true
		case name == claudeConfigDir && dir == "":
			found = append(found, OtherSignIn{OtherUnknown, name, shellFiles})
		case was[name] == "":
			found = append(found, otherVariable(name, shellFiles))
		}
	}
	if !whole {
		found = append(found, OtherSignIn{Kind: OtherUnknown, Where: shellFiles})
	}
	return firstOther(found...)
}
