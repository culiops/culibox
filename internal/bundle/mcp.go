package bundle

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
)

// Prober answers whether a command would resolve inside the box image. It is an
// interface so classification is unit-testable without a docker daemon.
type Prober interface {
	Resolves(cmds []string) map[string]bool
}

// DenyAllProber is the safe default: with no way to check, no stdio server is
// assumed to work. Failing closed keeps a broken server out of the bundle
// instead of producing a session that dies confusingly.
type DenyAllProber struct{}

func (DenyAllProber) Resolves(cmds []string) map[string]bool {
	out := make(map[string]bool, len(cmds))
	for _, c := range cmds {
		out[c] = false
	}
	return out
}

// ImageProber asks the box image once per build whether each command exists,
// and which MCP servers the image declares (imagemcp.go).
type ImageProber struct {
	Docker string
	// Args are global docker flags (--host, --config) placed before the
	// subcommand, so the probe reaches the same daemon as every other call.
	Args  []string
	Image string
}

// Resolves keeps the plain Prober contract: every command false when the probe
// fails. The Manager uses Probe instead, so a failure there is an error.
func (p ImageProber) Resolves(cmds []string) map[string]bool {
	out := make(map[string]bool, len(cmds))
	for _, c := range cmds {
		out[c] = false
	}
	if len(cmds) == 0 || p.Docker == "" || p.Image == "" {
		return out
	}
	f, err := p.Probe(p.Image, cmds)
	if err != nil {
		return out
	}
	return f.Resolves
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// unresolvedVar matches ${VAR} / ${VAR:-default} substitution, a documented MCP
// config feature. A boxed session gets a curated environment, so such a variable
// is usually absent — and an unresolved one can invalidate the whole config file
// rather than just its own server.
var unresolvedVar = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*(:-[^}]*)?\}`)

type mcpServer map[string]any

// FilterMCP is filterMCP for callers outside the bundle (agent accounts that
// inherit the default account's MCP servers): same shape rules, same drops.
func FilterMCP(path string, prober Prober) (map[string]any, []Drop) {
	return filterMCP(path, prober)
}

// filterMCP classifies servers by SHAPE. No server is ever matched by name: the
// same rule has to work for configs this project has never seen.
func filterMCP(path string, prober Prober) (map[string]any, []Drop) {
	return filterMCPSource(readMCPSource(path), prober)
}

// mcpSource is the MCP file as read once per Ensure, so the hash, the image
// probe and the filter all see the same bytes: a content hash computed from one
// read and a bundle built from another would label a dir with servers it does
// not hold, and a later identical file would reuse it.
type mcpSource struct {
	path string
	raw  []byte
	err  error
}

// maxHostMCPFile caps the MCP file read. It is ~/.claude.json, which keeps
// each project's history and is often over 1 MiB; the clone merge guard reads
// the same file with the same 32 MiB cap (mergeUserJSONBytes).
const maxHostMCPFile = 32 << 20

// readMCPSource reads the MCP file without ever waiting: the open is
// non-blocking, so a named pipe (or a link to one) where the file is expected
// is not waited on, and anything but a regular file, or a file over
// maxHostMCPFile, is an error. A link to a regular file is followed, as it
// always was (the file is often a link a dotfiles tool made).
func readMCPSource(path string) mcpSource {
	raw, err := readCappedFile(path, maxHostMCPFile)
	return mcpSource{path: path, raw: raw, err: err}
}

// errHostFileTooLarge is a list file over its read cap.
var errHostFileTooLarge = errors.New("bundle: the file is larger than a listing reads")

// errHostNotRegular is a list file that is not a regular file.
var errHostNotRegular = errors.New("bundle: not a regular file")

// readCappedFile reads the regular file at p (a link followed), opened
// O_NONBLOCK so a pipe never blocks the open, at most max bytes.
func readCappedFile(p string, max int64) ([]byte, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errHostNotRegular
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, errHostFileTooLarge
	}
	return b, nil
}

// mcpFileDropReason is the drop's reason when the MCP file was not read: what
// is true about it, so a file there that is too large, not a regular file or
// not readable is never called missing. Internal text, not UI.
func mcpFileDropReason(src mcpSource) string {
	switch {
	case errors.Is(src.err, errHostFileTooLarge):
		return "the MCP configuration file is larger than a read allows"
	case errors.Is(src.err, errHostNotRegular):
		return "the MCP configuration file is not a regular file"
	case errors.Is(src.err, fs.ErrNotExist):
		return "no MCP configuration file at " + src.path
	}
	return "the MCP configuration file could not be read"
}

func filterMCPSource(src mcpSource, prober Prober) (map[string]any, []Drop) {
	raw, err := src.raw, src.err
	if err != nil {
		return map[string]any{}, []Drop{{Kind: "mcp", Name: "*", Reason: mcpFileDropReason(src)}}
	}
	var doc struct {
		MCPServers map[string]mcpServer `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return map[string]any{}, []Drop{{Kind: "mcp", Name: "*", Reason: "config file is not valid JSON"}}
	}

	names := make([]string, 0, len(doc.MCPServers))
	for n := range doc.MCPServers {
		names = append(names, n)
	}
	sort.Strings(names)

	// Collect stdio commands first so the image is probed once.
	var cmds []string
	for _, n := range names {
		if c, ok := doc.MCPServers[n]["command"].(string); ok && c != "" {
			cmds = append(cmds, c)
		}
	}
	resolves := prober.Resolves(cmds)

	kept := map[string]any{}
	var drops []Drop
	for _, n := range names {
		srv := doc.MCPServers[n]
		if reason, ok := rejectReason(srv, resolves); ok {
			drops = append(drops, Drop{Kind: "mcp", Name: n, Reason: reason})
			continue
		}
		kept[n] = srv
	}
	return kept, drops
}

// ReasonUnresolvedVar is the words for a server that uses ${VAR} substitution.
const ReasonUnresolvedVar = "uses ${VAR} substitution; a boxed session has a curated environment where that variable is absent"

// rejectReason returns why a server cannot enter the bundle, or ok=false to keep
// it. Ordered so the most specific reason wins.
func rejectReason(srv mcpServer, resolves map[string]bool) (string, bool) {
	// Converted to the unnamed map type on purpose: a Go type switch matches
	// exact types, so `case map[string]any` would not match the named type and
	// every substitution would slip through unchecked.
	return MCPRejectReason(map[string]any(srv), resolves)
}

// MCPRejectReason is rejectReason for a caller outside the bundle (a plugin's
// server the Library composes): same rules, same words. resolves says which
// commands exist in the box image; a stdio command it does not hold as true is
// refused, so a caller that checks the image elsewhere passes its command as
// true. A nil resolves refuses every stdio server.
func MCPRejectReason(srv map[string]any, resolves map[string]bool) (string, bool) {
	if hasUnresolvedVar(srv) {
		return ReasonUnresolvedVar, true
	}
	if env, ok := srv["env"].(map[string]any); ok && len(env) > 0 {
		return "declares literal env values; materializing them would write a secret into the bundle", true
	}
	if reason, ok := credentialReason(mcpServer(srv)); ok {
		return reason, true
	}
	if url, _ := srv["url"].(string); url != "" {
		return "", false // remote transport works in a box (subject to egress)
	}
	cmd, _ := srv["command"].(string)
	if strings.TrimSpace(cmd) == "" {
		return "has neither a url nor a command", true
	}
	if !resolves[cmd] {
		// Only the first word: the reason lands in the lock file the box mounts,
		// and the rest of a command string could hold a secret.
		return "command " + CommandName(cmd) + " does not exist inside the box image", true
	}
	return "", false
}

// CommandName is the base name of a command's first word, withheld unless it
// is a plain name: the reason is written to the lock file the box mounts. A
// command with no word gives "".
func CommandName(cmd string) string {
	if len(strings.Fields(cmd)) == 0 {
		return ""
	}
	return echoName(filepath.Base(strings.Fields(cmd)[0]))
}

func hasUnresolvedVar(v any) bool {
	switch t := v.(type) {
	case string:
		return unresolvedVar.MatchString(t)
	case []any:
		for _, e := range t {
			if hasUnresolvedVar(e) {
				return true
			}
		}
	case map[string]any:
		for _, e := range t {
			if hasUnresolvedVar(e) {
				return true
			}
		}
	}
	return false
}
