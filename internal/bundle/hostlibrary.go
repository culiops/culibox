package bundle

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

// claudeInline are the two forms of a command Claude Code runs while it loads a
// skill: !`command` in the text, and a fenced block opened with "!". Both are
// matched more widely than the agent does, so a text that only writes about them
// can be caught, and none that runs is let through.
var claudeInline = []*regexp.Regexp{
	regexp.MustCompile("(?s)!`[^`]+`"),
	regexp.MustCompile("(?m)(```|~~~)[ \t]*!"),
}

func claudeInlineCommand(text []byte) bool {
	for _, re := range claudeInline {
		if re.Match(text) {
			return true
		}
	}
	return false
}

// claudeSafeMode is the variable that starts claude with every plugin off.
const claudeSafeMode = "CLAUDE_CODE_SAFE_MODE"

// claudeSkillsPluginOff is claude's LibrarySkillsOff, in the agent's own order
// (measured on 2.1.354). A plugin given by flag is "<name>@inline" in
// enabledPlugins: the last --settings wins, then the folder's local settings, its
// shared ones and the user's, each file only when --setting-sources names it. Safe
// mode turns every plugin off, by an argument or by its variable, which --settings
// and the user's settings can set and the folder's cannot. Managed settings are
// not read.
func claudeSkillsPluginOff(run HostRun) (string, bool) {
	inArgs := func(a string) string { return "this project's arguments (" + a + ")" }
	flag, sources := claudeSettings{}, []string{"user", "project", "local"}
	for i, a := range run.Args {
		// "--" ends the options: the flag that follows it would be a word of the
		// first message.
		if a == "--" || a == "--safe-mode" || a == "--disable-slash-commands" {
			return inArgs(a), true
		}
		name, value, joined := strings.Cut(a, "=")
		if name != "--settings" && name != "--setting-sources" {
			continue
		}
		if !joined {
			if i+1 == len(run.Args) {
				continue
			}
			value = run.Args[i+1]
		}
		if name == "--settings" {
			flag = claudeSettingsArg(value, run.Cwd)
			continue
		}
		sources = strings.Split(value, ",")
		for j := range sources {
			sources[j] = strings.TrimSpace(sources[j])
		}
	}
	read := func(source, dir, rel string) claudeSettings {
		if dir == "" || !slices.Contains(sources, source) {
			return claudeSettings{}
		}
		return claudeSettingsFile(filepath.Join(dir, filepath.FromSlash(rel)))
	}
	user := read("user", run.ConfigDir, "settings.json")
	const userWords = "your settings.json"
	for _, f := range []struct {
		claudeSettings
		words string
	}{
		{flag, inArgs("--settings")},
		{read("local", run.Cwd, ".claude/settings.local.json"), "this folder's .claude/settings.local.json"},
		{read("project", run.Cwd, ".claude/settings.json"), "this folder's .claude/settings.json"},
		{user, userWords},
	} {
		if f.plugin == nil {
			continue
		}
		if !*f.plugin {
			return f.words, true
		}
		break
	}
	where, mode := "", ""
	switch {
	case flag.safeMode != nil:
		where, mode = inArgs("--settings"), *flag.safeMode
	case user.safeMode != nil:
		where, mode = userWords, *user.safeMode
	case run.Env != nil:
		where, mode = "the environment ("+claudeSafeMode+")", run.Env(claudeSafeMode)
	}
	if !claudeTrue(mode) {
		return "", false
	}
	return where, true
}

// claudeTrue is how claude reads a variable that is a switch.
func claudeTrue(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// claudeSettings is what one settings source says of the Library's plugin and of
// safe mode; nil: nothing.
type claudeSettings struct {
	plugin   *bool
	safeMode *string
}

// settingsMax is the most of a settings file that is read.
const settingsMax = 1 << 20

// claudeSettingsArg reads the value of --settings: JSON, or a file named from cwd.
func claudeSettingsArg(v, cwd string) claudeSettings {
	if strings.HasPrefix(strings.TrimSpace(v), "{") {
		return parseClaudeSettings([]byte(v))
	}
	if !filepath.IsAbs(v) {
		if cwd == "" {
			return claudeSettings{}
		}
		v = filepath.Join(cwd, v)
	}
	return claudeSettingsFile(v)
}

// claudeSettingsFile reads a settings file. One that is not there, not a plain
// file or too large says nothing.
func claudeSettingsFile(p string) claudeSettings {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return claudeSettings{}
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return claudeSettings{}
	}
	b, err := io.ReadAll(io.LimitReader(f, settingsMax+1))
	if err != nil || len(b) > settingsMax {
		return claudeSettings{}
	}
	return parseClaudeSettings(b)
}

func parseClaudeSettings(b []byte) (s claudeSettings) {
	var doc, plugins, env map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")), &doc) != nil {
		return s
	}
	if json.Unmarshal(doc["enabledPlugins"], &plugins) == nil {
		switch on := strings.TrimSpace(string(plugins[libraryPluginName+"@inline"])); on {
		case "true", "false":
			v := on == "true"
			s.plugin = &v
		}
	}
	if json.Unmarshal(doc["env"], &env) == nil && env[claudeSafeMode] != nil {
		raw := string(env[claudeSafeMode])
		var text string
		if json.Unmarshal(env[claudeSafeMode], &text) == nil {
			raw = text
		}
		s.safeMode = &raw
	}
	return s
}
