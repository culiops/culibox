package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credfile"
	"github.com/culiops/culibox/internal/web"
)

const (
	configStateMaxKeys  = 50
	configStateMaxError = 300
)

// watchedConfigPath is the file the config banner watches: the one serve read,
// else where init writes it. Another candidate that appears later is not
// watched.
func watchedConfigPath(src config.Source) string {
	if src.Path != "" {
		return src.Path
	}
	return filepath.Join(src.Root.Path, "config.json")
}

// configWatch tells the UI that config.json changed after serve started. Every
// key is read once at start, so a change waits for a restart. It compares the
// top-level keys (each value compacted, so whitespace and key order do not
// count). On each call it stats the file and the credentials.json its check
// read, and looks again only when the mtime, size or mode of either moved.
type configWatch struct {
	path    string
	restart string

	readFile func(string) ([]byte, error) // test seam
	// check is what serve's start does to the config file (startChecker.Check);
	// nil checks that the file parses and nothing more.
	check func(path string) error
	// credPath is the credentials.json the last check read (nil: none is
	// watched). The verdict depends on it, so its stat is part of the stamp.
	credPath func() string
	// explicit: the file came from -config, so removing it is a failed
	// restart, not a fall back to another file.
	explicit bool

	mu     sync.Mutex
	base   map[string]string // key -> compacted value at start
	seen   cfgStamp          // the file as last looked at
	cached web.ConfigState
}

// cfgStamp is what a stat says about the file; a missing file is its own value.
type cfgStamp struct {
	exists bool
	mtime  time.Time
	size   int64
	mode   fs.FileMode // a chmod moves neither mtime nor size, and the start checks it
	err    string      // a stat failure other than "not found"
	// cred is the credentials.json the check read; the zero value when none is watched.
	cred credStamp
}

// credStamp is what a stat says about credentials.json.
type credStamp struct {
	exists bool
	mtime  time.Time
	size   int64
	mode   fs.FileMode // a chmod can make the file unreadable: boot then tolerates every reference
	err    string
}

func statCred(path string) credStamp {
	if path == "" {
		return credStamp{}
	}
	fi, err := os.Stat(path)
	switch {
	case err == nil:
		return credStamp{exists: true, mtime: fi.ModTime(), size: fi.Size(), mode: fi.Mode()}
	case errors.Is(err, fs.ErrNotExist):
		return credStamp{}
	default:
		return credStamp{err: err.Error()}
	}
}

func statCfg(path string) cfgStamp {
	fi, err := os.Stat(path)
	switch {
	case err == nil:
		return cfgStamp{exists: true, mtime: fi.ModTime(), size: fi.Size(), mode: fi.Mode()}
	case errors.Is(err, fs.ErrNotExist):
		return cfgStamp{}
	default:
		return cfgStamp{err: err.Error()}
	}
}

// newConfigWatch snapshots path as serve starts. A file that is absent or
// unreadable at start is an empty snapshot: every key it later gains counts
// as changed.
func newConfigWatch(path string, asService bool) *configWatch {
	c := &configWatch{path: path, readFile: os.ReadFile, base: map[string]string{}}
	if asService {
		c.restart = "culibox service restart"
	}
	// Stat before reading: a save in between then shows as a change.
	c.seen = statCfg(path)
	if c.seen.exists {
		if b, err := c.readFile(path); err == nil {
			if m, err := compactKeys(b); err == nil {
				c.base = m
			}
		}
	}
	c.cached = web.ConfigState{Changed: []string{}, Restart: c.restart}
	return c
}

// newStartConfigWatch is the watch serve runs: newConfigWatch for the file serve
// read, checked the way serve's start checks it (startChecker). src is the
// Source Resolve returned, explicit whether -config was given, dataDir the data
// dir serve started with (where credentials.json was read).
func newStartConfigWatch(src config.Source, explicit bool, home, dataDir string, asService bool) *configWatch {
	c := newConfigWatch(watchedConfigPath(src), asService)
	c.useStartChecker(newStartChecker(explicit, src.Root.Path, home, dataDir))
	return c
}

// useStartChecker makes the watch check the file as serve's start does, and
// watch the credentials.json that check reads.
func (c *configWatch) useStartChecker(sc *startChecker) {
	c.check, c.credPath, c.explicit = sc.Check, sc.CredPath, sc.explicit
	c.seen.cred = statCred(sc.CredPath())
}

// State is the answer for GET /api/config-state.
func (c *configWatch) State() web.ConfigState {
	c.mu.Lock()
	defer c.mu.Unlock()
	cur := statCfg(c.path)
	if c.credPath != nil {
		cur.cred = statCred(c.credPath())
	}
	if cur == c.seen {
		return c.cached
	}
	c.cached = c.evaluate(cur)
	// The stamp keeps the stat taken before the read. After a data_dir change
	// the check read another credentials.json; the next call sees that path
	// differ from this stamp and checks once more, so a write to it between
	// the read and now is not lost.
	c.seen = cur
	return c.cached
}

// evaluate is the changed-keys or error answer for the file as it is now.
func (c *configWatch) evaluate(cur cfgStamp) web.ConfigState {
	st := web.ConfigState{Changed: []string{}, Restart: c.restart}
	if cur.err != "" {
		st.Error = capError("cannot read config.json: " + cur.err)
		return st
	}
	now := map[string]string{}
	if !cur.exists && c.explicit && c.check != nil {
		// A restart stops on a missing -config file.
		if err := c.check(c.path); err != nil {
			st.Error = capError(err.Error())
			return st
		}
	}
	if cur.exists {
		b, err := c.readFile(c.path)
		if err != nil {
			st.Error = capError("cannot read config.json: " + err.Error())
			return st
		}
		// What serve's start does with the file (see startChecker); parse only
		// when no check was set. Its message names fields and quotes values;
		// scrubMessage hides the quoted ones before the banner shows it.
		check := c.check
		if check == nil {
			check = func(p string) error { _, err := config.Load(p); return err }
		}
		if err := check(c.path); err != nil {
			st.Error = capError(err.Error())
			return st
		}
		if now, err = compactKeys(b); err != nil {
			st.Error = capError(err.Error())
			return st
		}
	}
	var names []string
	for k, v := range now {
		if old, ok := c.base[k]; !ok || old != v {
			names = append(names, k)
		}
	}
	for k := range c.base {
		if _, ok := now[k]; !ok {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	if len(names) > configStateMaxKeys {
		names = names[:configStateMaxKeys]
	}
	if names != nil {
		st.Changed = names
	}
	return st
}

// compactKeys maps each top-level key to its value with insignificant
// whitespace removed.
func compactKeys(b []byte) (map[string]string, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		var buf bytes.Buffer
		if err := json.Compact(&buf, v); err != nil {
			return nil, err
		}
		out[k] = buf.String()
	}
	return out, nil
}

// capError is msg on one line, at most configStateMaxError characters.
func capError(msg string) string {
	msg = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, msg)
	if r := []rune(msg); len(r) > configStateMaxError {
		return string(r[:configStateMaxError-1]) + "…"
	}
	return msg
}

// startChecker is the check serve's start applies to the config file, as one
// object the config banner calls on every change: the ownership check Resolve
// makes of a file it finds itself (not of an explicit -config), Load, the data
// dir default Resolve gives a file without data_dir, credentials.json merged
// without boot's log lines, then the validation boot runs
// (credState.validateBoot: a reference to a web entry skipped at load is a
// warning at boot, so it is no error here). root is the data root serve
// resolved, home the user's home. A failure's text is scrubbed (scrubMessage).
//
// It is not the whole of the start: Resolve's check of the data root
// directory and the checks serve makes after validation (the port, the
// folders, the box layer) are not repeated here.
type startChecker struct {
	explicit   bool
	root, home string
	// credPath is the credentials.json the last check read; the watch stats it.
	credPath string
}

// newStartChecker: dataDir is the data dir serve started with, the first
// credentials.json the watch looks at before any check ran.
func newStartChecker(explicit bool, root, home, dataDir string) *startChecker {
	return &startChecker{explicit: explicit, root: root, home: home, credPath: credfile.Path(dataDir)}
}

// CredPath is the credentials.json the last check read.
func (s *startChecker) CredPath() string { return s.credPath }

// Check is nil when serve's start would accept the file.
func (s *startChecker) Check(path string) error {
	cfg, dataDir, err := checkStartFile(path, s.explicit, s.root, s.home)
	if dataDir != "" {
		s.credPath = credfile.Path(dataDir)
	}
	if err != nil {
		return errors.New(scrubMessage(err.Error(), cfg))
	}
	return nil
}

// checkStartFile is Check without the scrub. cfg is the merged config, and
// dataDir where credentials.json was read, once the file got that far.
func checkStartFile(path string, explicit bool, root, home string) (cfg config.Config, dataDir string, err error) {
	if !explicit {
		fi, err := os.Stat(path)
		if err != nil {
			return config.Config{}, "", err
		}
		if err := config.CheckOwned(path, fi); err != nil {
			return config.Config{}, "", err
		}
	}
	cfg, err = config.Load(path)
	if err != nil {
		return config.Config{}, "", err
	}
	cfg = cfg.WithDataDirDefault(root)
	merged, cred := mergeCredentialsTo(cfg, home, nil)
	_, err = cred.validateBoot(merged)
	return merged, merged.ResolvedDataDir(home), err
}

// quotedString is a Go-quoted string inside a message (%q, or a word the
// validator wrote in quotes).
var quotedString = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

// scrubMessage is msg with every quoted string replaced by "…", except the
// strings shownStrings lists. Validation messages name the field and quote the
// offending value (a runtime, a bind address, a token command with a secret in
// it); the banner shows the field but not the quoted text typed into it. This
// is default-deny: a quoted string is hidden unless it is known to be fixed
// vocabulary, the name of an entry, or a reference to an entry that is shorter
// than refShownBelow (see entryNames). Values a message writes without quotes
// are not touched, and some still show: numbers, the paths of extra_ca_certs
// files, a bind_addr that does not parse (the net error repeats it), option
// choices and a cidr's masked form. None of those fields holds a secret.
func scrubMessage(msg string, cfg config.Config) string {
	show := shownStrings(cfg)
	return quotedString.ReplaceAllStringFunc(msg, func(q string) string {
		if s, err := strconv.Unquote(q); err == nil && show[s] {
			return q
		}
		return `"…"`
	})
}

// shownStrings are the quoted strings a banner message may keep: the
// validator's fixed vocabulary, and the entry names in cfg.
func shownStrings(cfg config.Config) map[string]bool {
	show := map[string]bool{}
	for _, w := range validatorVocabulary() {
		show[w] = true
	}
	for n := range entryNames(cfg) {
		show[n] = true
	}
	return show
}

// validatorVocabulary is the one list of words the validators write in quotes
// themselves: enum values and reference types, from the config package's
// constants where there are any, then the few that are only literals in
// messages (listed in the last group). None is a secret.
func validatorVocabulary() []string {
	words := []string{
		config.RuntimeBox, config.RuntimeHost,
		config.BaseClean, config.BaseLogin, config.BaseInherit,
		config.OptBool, config.OptEnum,
		config.AWSModeSSODirect,
		config.RefAWS, config.RefGitHubApp, config.RefToken,
	}
	words = append(words, config.GitHubAppPermissionKeys()...)
	words = append(words, config.GitHubWritablePermissions()...)
	for _, v := range config.DefaultGitHubPermissions() {
		words = append(words, v)
	}
	return append(words,
		"read", "write", // permission levels (the constants are inline in github.go)
		"file", "env", "store", // KeyRef types (inline in github.go and keyref.go)
		"", "168h", "..", ".", ":", ":rw", "tier", // fixed text and examples inside messages
	)
}

// A reference that no entry defines is quoted only when it is shorter than
// refShownBelow characters; a longer one is hidden, whatever its letters. A
// long undefined reference may be a pasted key (a token, a passphrase, a
// "key-live-..." string all pass the entry-name shape), and no pattern tells
// them from a long typed name; a short one is most likely a typo the user needs
// to see in order to fix it. The banner still names the profile, the field and
// the index.
const refShownBelow = 16

// Entry names: a string counts as one only at a position that names an entry
// (a definition, or a profile's reference to one), never inside env or another
// free-form map, and only when it has the shape an entry name has. The
// reference fields take the strict static-token shape (config.ValidTokenName),
// which a pasted token (capitals, underscores) fails. Agent, GitHub App and
// option names have no stricter validator rule than non-empty, so they take
// the loose shape below.
var looseNameShape = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,63}$`)

// entryNames is every entry name in cfg (the merged config, so credentials.json
// entries count too): the definitions first, then the references that are
// defined or are short enough to be a name a person typed (refShownBelow).
func entryNames(cfg config.Config) map[string]bool {
	names := map[string]bool{}
	loose := func(s string) {
		if looseNameShape.MatchString(s) {
			names[s] = true
		}
	}
	strict := func(s string) {
		if config.ValidTokenName(s) {
			names[s] = true
		}
	}
	for _, a := range cfg.GitHubApps {
		loose(a.Name)
	}
	for _, o := range cfg.Options {
		loose(o.Key)
	}
	for _, t := range cfg.StaticTokens {
		strict(t.Name)
	}
	for _, c := range cfg.AWSConnections {
		strict(c.Name)
	}
	for _, a := range cfg.Agents {
		loose(a.Name)
	}
	// A reference is shown when it is a defined name, or has the strict shape
	// and is shorter than refShownBelow.
	defined := maps.Clone(names)
	ref := func(s string) {
		if config.ValidTokenName(s) && (defined[s] || len(s) < refShownBelow) {
			names[s] = true
		}
	}
	for _, t := range cfg.StaticTokens {
		if t.MCP != nil {
			for _, x := range t.MCP.Extra {
				ref(x)
			}
		}
	}
	for _, a := range cfg.Agents {
		for _, x := range a.Tokens {
			ref(x)
		}
		for _, x := range a.AWSConnections {
			ref(x)
		}
		if a.GitHub != nil {
			for _, o := range a.GitHub.Owners {
				ref(o.Token)
				if defined[o.App] { // a defined App keeps its name, whatever its case
					names[o.App] = true
				} else {
					ref(o.App)
				}
			}
		}
	}
	return names
}
