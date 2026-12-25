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
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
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
// cwd starts with. A file the agent would leave out, because it is not there or is
// not valid JSON, says nothing; which sources the arguments turn off is not asked,
// so one of those can count.
func settingsSignIn(env map[string]string, cwd string, args []string) OtherSignIn {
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

	for i, a := range args {
		if a == "--" { // what follows is no option
			break
		}
		name, v, joined := strings.Cut(a, "=")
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

	if cwd != "" {
		for _, f := range []string{".claude/settings.local.json", ".claude/settings.json"} {
			add("this folder's "+f, filepath.Join(cwd, filepath.FromSlash(f)))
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
	switch dir := env[claudeConfigDir]; {
	case dir != "":
		for _, f := range []string{"settings.json", ".claude.json", ".config.json"} {
			mine(filepath.Join(dir, f))
		}
	case home != "":
		for _, f := range []string{".claude/settings.json", ".claude.json", ".claude/.config.json"} {
			mine(filepath.Join(home, filepath.FromSlash(f)))
		}
	}
	return firstOther(found...)
}

// settingsFile is settingsWords of a file. One too large to read may say anything.
func settingsFile(path, where string) OtherSignIn {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return OtherSignIn{}
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return OtherSignIn{}
	}
	b, err := io.ReadAll(io.LimitReader(f, claudeSettingsMax+1))
	if err != nil || len(b) > claudeSettingsMax {
		return OtherSignIn{Kind: OtherUnknown, Where: where}
	}
	return settingsWords(b, where)
}

// settingsWords is what one settings document says, by the names in it.
func settingsWords(b []byte, where string) OtherSignIn {
	var doc struct {
		Env    map[string]any `json:"env"`
		Helper any            `json:"apiKeyHelper"`
	}
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	if json.Unmarshal(b, &doc) != nil {
		// Not valid for the agent either, or one of the two has a shape it does not
		// take. Then the other still counts.
		var raw map[string]json.RawMessage
		if json.Unmarshal(b, &raw) != nil {
			return OtherSignIn{}
		}
		doc.Env, doc.Helper = nil, nil
		_ = json.Unmarshal(raw["env"], &doc.Env)
		_ = json.Unmarshal(raw["apiKeyHelper"], &doc.Helper)
	}
	set := func(v any) bool { return v != nil && v != "" }
	var found []OtherSignIn
	if set(doc.Helper) {
		found = append(found, OtherSignIn{OtherHelper, "apiKeyHelper", where})
	}
	names := make([]string, 0, len(doc.Env))
	for n, v := range doc.Env {
		if set(v) {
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
// of the shell can say what that is: the check prints the names, then becomes the
// agent. The last line says that all of them are there.
const (
	shellNamesScript = `awk 'BEGIN { for (k in ENVIRON) if (ENVIRON[k] != "" && k ~ /^(ANTHROPIC|CLAUDE|AWS_BEARER_TOKEN)_/) print "` + shellNameMark + `" k; print "` + shellNameMark + `" }'; exec "$@"`
	shellNameMark    = "culibox-env "
	shellFiles       = "your login shell's startup files"
)

// statusCommand is `auth status` for cfg as loginArgv takes it.
func statusCommand(cfg config.AgentConfig) []string {
	cmd := []string{cfg.Bin, "auth", "status", "--json"}
	if cfg.BasePolicy() == config.BaseLogin {
		cmd = append([]string{"/bin/sh", "-c", shellNamesScript, "sh"}, cmd...)
	}
	return cmd
}

// shellSignIn reads the names a login shell's check printed. was is the env the
// shell was given: what is in it is no word of the shell's files.
func shellSignIn(out []byte, was map[string]string) OtherSignIn {
	var found []OtherSignIn
	whole := false
	for line := range strings.Lines(string(out)) {
		name, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), shellNameMark)
		switch {
		case !ok:
		case name == "":
			whole = true
		case was[name] == "":
			found = append(found, otherVariable(name, shellFiles))
		}
	}
	if !whole {
		found = append(found, OtherSignIn{Kind: OtherUnknown, Where: shellFiles})
	}
	return firstOther(found...)
}
