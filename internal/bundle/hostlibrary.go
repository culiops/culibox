package bundle

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
)

// claudeInline are the two forms of a command Claude Code runs while it loads a
// skill: !`command` in the text, and a fenced block opened with "!". Both are
// matched more widely than the agent does, so a text that only writes about them
// can be caught, and none that runs is let through. A command that is still open at
// the end of the text counts: the agent puts the arguments of a call there when the
// skill has no placeholder for them, and a backtick in them closes it. Only a letter,
// a digit or "_" right before the "!" makes the first form plain text (`println!`).
var claudeInline = []*regexp.Regexp{
	regexp.MustCompile("(?s)(?:^|[^0-9A-Za-z_])!`(?:[^`]+`|[^`]*$)"),
	regexp.MustCompile("(?m)(```|~~~)[ \t]*!"),
}

// filledWide is a "$" with all that may belong to its name, in whatever convention: whatever an agent fills in lies inside
// one of these, however it is nested and whatever names a header declares. The app's sk_text reads a text the same way.
var filledWide = regexp.MustCompile(`\$[\p{L}\p{N}_$\[\]{}.\-]+`)

// sessionWide is a ${PREFIX_name}, which some agent may fill in without an argument; its group is the prefix.
var sessionWide = regexp.MustCompile(`\$\{(user_config|[A-Za-z0-9]+_)[A-Za-z0-9_.\-]*\}`)

// tildeFence is a run of "~" that opens or closes a fence, in a widened text: a name between two of them may be filled
// in with nothing.
var tildeFence = regexp.MustCompile(`~(?:\$0)*~(?:\$0)*~(?:(?:\$0)*~)*`)

// loadPrefixesMax is the most prefixes of session values that are each read without, as sk_text has it.
const loadPrefixesMax = 8

// filledNested: a name with more "$" than this is not followed.
const filledNested = 3

// LoadCommand is what in text, a SKILL.md, an agent could run while it loads the skill (HostActs…), "" for nothing. It is
// wider than a Host session's look at a Library skill, for a text that CuliBox is about to write: the Inline rule of each
// agent's HostRefusals reads it as written, then with every $name a placeholder and "~~~" a fence as "```" is, and both
// again for each prefix of session values the text holds, with those values gone, which can join what stands around them.
func LoadCommand(text []byte) string {
	// What an agent marks its work with and takes out at the end: no header or body should hold one.
	if bytes.ContainsAny(text, "\x00\ufffe\uffff") {
		return HostActsPlaceholder
	}
	for _, name := range filledWide.FindAll(text, -1) {
		if bytes.Count(name, []byte("$")) > filledNested {
			return HostActsPlaceholder
		}
	}
	var prefixes []string
	for _, m := range sessionWide.FindAllSubmatch(text, -1) {
		if p := string(m[1]); !slices.Contains(prefixes, p) {
			if len(prefixes) == loadPrefixesMax {
				return HostActsPlaceholder
			}
			prefixes = append(prefixes, p)
		}
	}
	readings := [][]byte{text}
	widen := func(t []byte) {
		wide := filledWide.ReplaceAllLiteral(t, []byte("$0"))
		// A fence of "~" is read as one of backquotes, which changes how the backquotes pair: both ways.
		fenced := tildeFence.ReplaceAllFunc(wide, func(run []byte) []byte { return bytes.ReplaceAll(run, []byte("~"), []byte("`")) })
		readings = append(readings, wide, fenced)
	}
	widen(text)
	// An agent fills in its own prefix only, and user_config beside it.
	for _, p := range prefixes {
		widen(sessionWide.ReplaceAllFunc(text, func(v []byte) []byte {
			if bytes.HasPrefix(v, []byte("${"+p)) || bytes.HasPrefix(v, []byte("${user_config")) {
				return nil
			}
			return v
		}))
	}
	// Most texts read the same several ways over.
	readings = slices.CompactFunc(readings, bytes.Equal)
	for _, l := range layouts {
		if r := l.LibraryHostRefuses; r != nil && r.Inline != nil {
			// A large text with many prefixes is many readings: they are read at the same time, and the first in order answers.
			why := make([]string, len(readings))
			var wg sync.WaitGroup
			for i, t := range readings {
				wg.Go(func() { why[i] = r.Inline(t, nil) })
			}
			wg.Wait()
			if first := cmp.Or(why...); first != "" {
				return first
			}
		}
	}
	return ""
}

// claudeTouched is a placeholder beside the characters of a marker, in a text where
// each placeholder is a NUL. Filled in with nothing or with backticks it completes
// one: next to the "!" (backticks may stand between them), after a command that is
// open and has no end, or just after the backticks of a fence, where it can be the
// "!" too.
var claudeTouched = regexp.MustCompile("(?:^|[^0-9A-Za-z_])!`[^`]*\x00|!\x00|\x00[`\x00]*[ \t]*!|`\x00*`\x00*`[ \t]*\x00")

// claudeJoined is a placeholder, a NUL, that stands in a word begun by an earlier "$"
// or placeholder. Versions up to at least 2.1.220 fill one name in after the other,
// each where it fits, so of $q$long-names the name "long" can go first and leave
// $q-names, which is the next one. What such a word leaves is not followed: all of it
// may go.
var claudeJoined = regexp.MustCompile(`[$\x00][\w$\[\]{}.\-]*\x00[\w$\[\]{}.\-\x00]*`)

// claudeNested is how often a placeholder may appear only because another one is
// gone. Nobody writes that, so a text that goes on is refused, not followed.
const claudeNested = 3

// claudeInlineCommand is claude's HostRefusals.Inline. The agent looks for a
// command after it filled its placeholders in, and versions up to at least
// 2.1.330 run one that only then is there. A Host session runs the version the
// user has, so the text is read as written, with every placeholder gone, and for a
// placeholder whose value could complete a command. names are the arguments the
// header names; $other is plain text to the agent.
//
// What is taken for a placeholder may be more than the agent fills in, but it
// never holds a "!" or a backtick: taking those out would hide a command.
func claudeInlineCommand(text []byte, names []string) string {
	placeholder := claudePlaceholder(names)
	if why := claudeCommandIn(text, placeholder); why != "" {
		return why
	}
	// A session value that is empty can join a placeholder's two halves.
	if joined := claudeSessionValue.ReplaceAll(text, nil); len(joined) < len(text) {
		return claudeCommandIn(joined, placeholder)
	}
	return ""
}

func claudeCommandIn(text []byte, placeholder *regexp.Regexp) string {
	for _, re := range claudeInline {
		if re.Match(text) {
			return HostActsInline
		}
	}
	for n, gone := 0, text; ; n++ {
		next := placeholder.ReplaceAll(gone, nil)
		if len(next) == len(gone) {
			break
		}
		if n == claudeNested {
			return HostActsPlaceholder
		}
		gone = next
		for _, re := range claudeInline {
			if re.Match(gone) {
				return HostActsPlaceholder
			}
		}
	}
	marked := claudeJoined.ReplaceAll(placeholder.ReplaceAll(text, []byte{0}), []byte{0})
	if claudeTouched.Match(marked) {
		return HostActsPlaceholder
	}
	for line := range bytes.Lines(marked) {
		if bytes.IndexByte(line, 0) >= 0 && claudeValueOpens(line) {
			return HostActsPlaceholder
		}
	}
	return ""
}

// claudeSessionValue matches the placeholders that take no argument, and the two
// characters the agent marks its work with and takes out at the end.
var claudeSessionValue = regexp.MustCompile(sessionValue)

const sessionValue = `\$\{(?:CLAUDE_|user_config)[\w.-]*\}|[\x{FFFE}\x{FFFF}\x00]`

// claudePlaceholder matches everything the agent fills in.
func claudePlaceholder(names []string) *regexp.Regexp {
	names = slices.Clone(names)
	slices.SortFunc(names, func(a, b string) int { return len(b) - len(a) }) // the longest that fits, as the agent does
	p := `ARGUMENTS\[\d+\]|ARGUMENTS|\d+`
	for _, n := range names {
		p += "|" + regexp.QuoteMeta(n)
	}
	return regexp.MustCompile(`\$(?:` + p + `)|` + sessionValue)
}

// claudeValueOpens reports whether a line, its placeholders NULs, has one where a
// value "!" would start a command: before the backticks that open code, or in the
// line that opens a fence. Backticks are paired from the left, so a placeholder
// that ends a piece of code ("`git show $1`") is not one; with a piece left open,
// or closed by another number of backticks, nothing is certain, and any
// placeholder before a backtick counts.
func claudeValueOpens(line []byte) bool {
	// The runs of backticks so far, a NUL before one of them, a run that closes one
	// of another length, and the length of the last.
	runs, before, uneven, last := 0, false, false, 0
	for i := 0; i < len(line); i++ {
		if line[i] != '`' {
			continue
		}
		if i > 0 && line[i-1] == 0 {
			if runs%2 == 0 {
				return true
			}
			before = true
		}
		start := i
		for i+1 < len(line) && line[i+1] == '`' {
			i++
		}
		n := i + 1 - start
		uneven = uneven || runs%2 == 1 && n != last
		runs, last = runs+1, n
	}
	if runs%2 == 0 {
		return before && uneven
	}
	return before || last >= 3 && bytes.IndexByte(line[bytes.LastIndexByte(line, '`'):], 0) >= 0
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
