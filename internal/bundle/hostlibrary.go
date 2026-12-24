package bundle

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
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

// claudeSkillsPluginOff is claude's LibrarySkillsOff. A plugin given by flag is
// "<name>@inline" in enabledPlugins, and the nearer settings file wins; two
// arguments turn every plugin or every skill off. Managed settings are not read.
func claudeSkillsPluginOff(configDir, cwd string, args []string) (string, bool) {
	for _, a := range args {
		// "--" ends the options: the flag that follows it would be a word of the
		// first message.
		if a == "--" || a == "--safe-mode" || a == "--disable-slash-commands" {
			return "this project's arguments (" + a + ")", true
		}
	}
	where, off := "", false
	read := func(dir, rel, words string) {
		if dir == "" {
			return
		}
		if v, said := pluginSwitch(filepath.Join(dir, filepath.FromSlash(rel)), libraryPluginName+"@inline"); said {
			where, off = words, !v
		}
	}
	read(configDir, "settings.json", "your settings.json")
	read(cwd, ".claude/settings.json", "this folder's .claude/settings.json")
	read(cwd, ".claude/settings.local.json", "this folder's .claude/settings.local.json")
	if !off {
		return "", false
	}
	return where, true
}

// settingsMax is the most of a settings file that is read.
const settingsMax = 1 << 20

// pluginSwitch is what enabledPlugins in the settings file at p says of a
// plugin; said is false for a file that is not there, not a plain file, too
// large or not JSON, and for a plugin it does not name with a true or false.
func pluginSwitch(p, plugin string) (on, said bool) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false, false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return false, false
	}
	b, err := io.ReadAll(io.LimitReader(f, settingsMax+1))
	if err != nil || len(b) > settingsMax {
		return false, false
	}
	var doc struct {
		EnabledPlugins map[string]json.RawMessage `json:"enabledPlugins"`
	}
	if json.Unmarshal(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")), &doc) != nil {
		return false, false
	}
	switch strings.TrimSpace(string(doc.EnabledPlugins[plugin])) {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}
