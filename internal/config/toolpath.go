package config

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ToolPathEnv names the folders a box adds to the end of its path, ":"-joined.
// Only CuliBox sets it: a token entry may not (tokenDeniedExact) and a host
// process never sees it (BoxOnlyEnv). The in-box wrapper (inContainerWrap in
// internal/box) reads it; box cannot import config, so it holds the name and
// the cap as text, and a test keeps them in step.
const ToolPathEnv = "CULIBOX_TOOL_PATH"

// MaxToolPathEntries bounds the folders of one ToolPathEnv value. Every program
// looked up by name and not found is looked for in each of them.
const MaxToolPathEntries = 32

// maxToolPathEntryLen is the longest path a lookup can use: Linux's PATH_MAX is
// 4096 with the ending NUL.
const maxToolPathEntryLen = 4095

// ValidToolPathEntry says why p may not be an entry of ToolPathEnv, nil when it
// may. A relative or empty entry would make the box run programs from whatever
// folder it is in, and a ":" would split into two entries.
func ValidToolPathEntry(p string) error {
	switch {
	case !strings.HasPrefix(p, "/"):
		return errors.New("must be an absolute path")
	case len(p) > maxToolPathEntryLen:
		return fmt.Errorf("must be at most %d bytes", maxToolPathEntryLen)
	case p == "/" || path.Clean(p) != p:
		return errors.New(`must have no empty, "." or ".." part and no "/" at the end`)
	case strings.Contains(p, ":"):
		return errors.New(`must not contain ":"`)
	case !utf8.ValidString(p):
		return errors.New("must be valid UTF-8")
	case strings.ContainsFunc(p, unicode.IsControl):
		return errors.New("must not contain a control character")
	}
	return nil
}

// ToolPathEnvValue is the value of ToolPathEnv for these in-box folders, in the
// caller's order: the first folder that has a program wins its name. "" for none.
func ToolPathEnvValue(dirs []string) (string, error) {
	if len(dirs) > MaxToolPathEntries {
		return "", fmt.Errorf("%s: %d folders, at most %d", ToolPathEnv, len(dirs), MaxToolPathEntries)
	}
	for _, d := range dirs {
		if err := ValidToolPathEntry(d); err != nil {
			return "", fmt.Errorf("%s %q: %w", ToolPathEnv, d, err)
		}
	}
	return strings.Join(dirs, ":"), nil
}

// ToolsHash identifies the set of host folders whose programs a box mounts, for
// the box name (box.BoxKey.Tools). It is ContextHash's rule: the order is
// irrelevant, 16 hex chars, or "" for none.
func ToolsHash(hostDirs []string) string { return ContextHash(hostDirs) }
