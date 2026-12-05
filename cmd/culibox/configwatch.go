package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/config"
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
// count), stats the file on each call and re-reads it only when its mtime or
// size moved.
type configWatch struct {
	path    string
	restart string

	readFile func(string) ([]byte, error) // test seam
	// check is what serve's start does to the config file (startCheck); nil
	// checks that the file parses and nothing more.
	check func(path string) error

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
// read, checked the way serve's start checks it (startCheck). src is the
// Source Resolve returned, explicit whether -config was given.
func newStartConfigWatch(src config.Source, explicit bool, home string, asService bool) *configWatch {
	c := newConfigWatch(watchedConfigPath(src), asService)
	c.check = startCheck(explicit, src.Root.Path, home)
	return c
}

// State is the answer for GET /api/config-state.
func (c *configWatch) State() web.ConfigState {
	c.mu.Lock()
	defer c.mu.Unlock()
	cur := statCfg(c.path)
	if cur == c.seen {
		return c.cached
	}
	c.seen = cur
	c.cached = c.evaluate(cur)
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
	if cur.exists {
		b, err := c.readFile(c.path)
		if err != nil {
			st.Error = capError("cannot read config.json: " + err.Error())
			return st
		}
		// What serve's start does with the file (see startCheck); parse only
		// when no check was set. Its message names fields, never values.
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

// startCheck is the check serve's start applies to the config file, as one
// function the config banner calls on every change: the ownership check
// Resolve makes of a file it finds itself (not of an explicit -config), Load,
// the data dir default Resolve gives a file without data_dir, credentials.json
// merged without boot's log lines, then the validation boot runs
// (credState.validateBoot: a reference to a web entry skipped at load is a
// warning at boot, so it is no error here). root is the data root serve
// resolved, home the user's home. A failure's text has any value from the
// files taken out (scrubValues).
//
// It is not the whole of the start: Resolve's check of the data root
// directory and the checks serve makes after validation (the port, the
// folders, the box layer) are not repeated here.
func startCheck(explicit bool, root, home string) func(string) error {
	return func(path string) error {
		cfg, err := checkStartFile(path, explicit, root, home)
		if err != nil {
			return errors.New(scrubValues(err.Error(), valueLeaves(path, cfg)))
		}
		return nil
	}
}

// checkStartFile is startCheck without the scrub; cfg is the merged config
// when the file got that far.
func checkStartFile(path string, explicit bool, root, home string) (config.Config, error) {
	if !explicit {
		fi, err := os.Stat(path)
		if err != nil {
			return config.Config{}, err
		}
		if err := config.CheckOwned(path, fi); err != nil {
			return config.Config{}, err
		}
	}
	cfg, err := config.Load(path)
	if err != nil {
		return config.Config{}, err
	}
	cfg = cfg.WithDataDirDefault(root)
	merged, cred := mergeCredentialsTo(cfg, home, nil)
	_, err = cred.validateBoot(merged)
	return merged, err
}

// quotedString is a Go-quoted string inside a message (%q).
var quotedString = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

// scrubValues replaces each quoted string in msg that is a value from the
// config files with "…". Validation messages name the field and quote the
// offending value (a runtime, a bind address, a token command with a secret in
// it); the banner shows the field but not what was typed into it. Names that
// identify an entry (an agent's or a token's name, an option's key) stay, so
// the message still says which one. leaves is valueLeaves' answer.
func scrubValues(msg string, leaves map[string]bool) string {
	return quotedString.ReplaceAllStringFunc(msg, func(q string) string {
		s, err := strconv.Unquote(q)
		if err != nil || leaves[s] {
			return `"…"`
		}
		return q
	})
}

// nameKeys are the keys whose strings identify an entry (or name one, in a
// profile's binding lists) rather than hold a setting, so a message may say them.
var nameKeys = map[string]bool{
	"name": true, "key": true, "tokens": true, "aws_connections": true, "token": true, "extra": true,
}

// valueLeaves is every string a config file holds as a value, from the file as
// written and from the merged config (which adds credentials.json), except the
// ones under nameKeys. A value that is also an entry's name is kept visible.
func valueLeaves(path string, merged config.Config) map[string]bool {
	vals, names := map[string]bool{}, map[string]bool{}
	var walk func(key string, v any)
	walk = func(key string, v any) {
		switch x := v.(type) {
		case string:
			switch {
			case x == "":
			case nameKeys[key]:
				names[x] = true
			default:
				vals[x] = true
			}
		case []any:
			for _, e := range x {
				walk(key, e)
			}
		case map[string]any:
			for k, e := range x {
				walk(k, e)
			}
		}
	}
	if b, err := os.ReadFile(path); err == nil {
		var raw any
		if json.Unmarshal(b, &raw) == nil {
			walk("", raw)
		}
	}
	if b, err := json.Marshal(merged); err == nil {
		var raw any
		if json.Unmarshal(b, &raw) == nil {
			walk("", raw)
		}
	}
	for n := range names {
		delete(vals, n)
	}
	return vals
}
