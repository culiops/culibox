// Package bundle materializes the slice of a user's agent configuration that is
// safe and useful to hand a contained session.
//
// The governing rule is an ALLOWLIST. A real agent config directory sits beside
// credentials, shell history and gigabytes of transcripts; a bundle is mounted
// into the box, so anything that lands in one is handed to the contained agent.
// Copying a directory wholesale would deliver exactly the secrets containment
// exists to withhold. Nothing is copied because it happened to be there.
package bundle

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	lockName = "bundle.lock"
	mcpName  = "mcp.json"
	// imageMCPName holds the image's own servers on their own, beside the merged
	// mcp.json: a session's config needs them apart to rank image > entry > host.
	imageMCPName = "image-mcp.json"
	// delegateName holds the host's statusLine command for the bundled script to
	// call (see statusline.go).
	delegateName = "statusline-delegate"
	// layoutMarker is folded into the source hash. v2 added image-mcp.json, v3
	// refuses MCP servers carrying credentials in headers/args/url, v4 ships
	// agent-box's statusLine script and replaces the host statusLine, so every
	// bundle built before it rebuilds once. v5 puts the files CLAUDE.md imports
	// beside the bundle (<dir>.imports) and lists them in the lock. v6 writes the
	// attribution-off settings, so a cached v5 bundle must not outlive the upgrade.
	// v7 leaves the host's skills, MCP servers and plugins out (Library slice
	// 2: they come from the Library), so no cached bundle keeps carrying them.
	// v8 holds the links of CLAUDE.md, agents and commands to the deny list a
	// copy from this machine has, so no bundle made without it is used again.
	// Bundle hashes are not part of the box key, so no box is recreated by that.
	layoutMarker = "layout\x00v8\n"
	// maxLinkDepth bounds symlink following. A cycle must terminate rather than
	// hang the daemon before a spawn.
	maxLinkDepth = 8
	// Bounds on what a link may drag in. Agents and commands legitimately
	// symlink into sibling repositories, so "outside the config directory" cannot
	// be the rejection rule — it would skip the very case dereferencing exists
	// for. The deny list says where a link never leads; these caps bound the rest.
	maxBundleFiles = 4000
	maxBundleBytes = 64 << 20
	// maxWalkDrops is how many things left out of one entry are named. A linked
	// repo can be one a box writes, and what it plants there must not grow the
	// lock, and the session record the drops are copied to, without limit.
	maxWalkDrops = 64
)

// Why the bundle's walk leaves something of CLAUDE.md, agents/ or commands/
// out, as the user reads it after its name ("commands/x — ..."), beside the
// words of pathologicalTarget, ReasonLinkIntoGit, ReasonImportNotRegular and
// ReasonImportChanged. Fixed strings: never where the link leads.
const (
	ReasonLinkDenied     = "leads to credentials, keys, agent transcripts or CuliBox's own files, or to a folder that holds some"
	ReasonLinkOtherAgent = "leads into another coding agent's own folder, which also holds its login and its chats, so only ~/.codex/AGENTS.md and ~/.codex/prompts of your own home reach a box; keep the file in a folder of its own and link to it from both"
	ReasonLinkSystem     = "leads into a system folder that holds what running programs use, secrets included"
	ReasonLinkUnresolved = "leads to a place CuliBox cannot reach or check"
	ReasonHardLinked     = "has a second name (a hard link), which could be a credential file; use a copy or a symbolic link instead"
	ReasonOverCaps       = "holds more files than a box's copy of your setup takes (4000 in all), so the rest is left out; a link in it probably leads to a large folder"
	ReasonOverCap        = "is larger than what a box's copy of your setup has room for (64 MB in all), so it and what comes after it are left out"
	ReasonAfterCap       = "is left out, because the copy of your setup had reached its limit (64 MB, 4000 files) before it"
	ReasonNotCopied      = "could not be copied whole, so it is left out; save it again to have the next new box try"
	ReasonMoreLeftOut    = "holds more that is left out than is listed here"
)

// allowlist is every entry that may enter a bundle, and how it is treated.
// Adding a key is a deliberate act; a new file in the source directory stays out
// by default rather than leaking by default. The host's skills are not in it: a
// box takes skills from the Library (Library slice 2), so the inherit tick
// brings CLAUDE.md, the settings keep-list, agents and commands only.
var allowlist = []entry{
	{rel: "CLAUDE.md", dir: false},
	{rel: "agents", dir: true},
	{rel: "commands", dir: true},
}

// inheritNames is what an agent account that inherits the default account's
// config links on the host (account provisioning, the host tier). It keeps
// skills: the Library never reaches a host-tier session, so those skills
// would have no way back.
var inheritNames = []string{"CLAUDE.md", "skills", "agents", "commands"}

// AllowlistNames is the personal-config list shared with host-tier agent
// accounts that inherit the default account's config. It is not the box
// bundle's allowlist, which leaves skills out.
func AllowlistNames() []string {
	return slices.Clone(inheritNames)
}

type entry struct {
	rel string
	dir bool
}

// Drop records something deliberately left out, so losing it is a named
// decision rather than a silent degradation.
type Drop struct {
	// Kind is "mcp" | "settings" | "symlink" (what the walk of CLAUDE.md, agents/
	// and commands/ left out, links or not) | "plugins" | "bundle" | "import".
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
	// Host, Port, Code and Allowable are set only on a remote MCP server left out
	// because a box cannot reach it, and Host (with Code) on a Library server
	// left out because no token may be sent to its host. Host is a name only,
	// never the url.
	Host      string `json:"host,omitempty"`
	Port      int    `json:"port,omitempty"`
	Code      string `json:"code,omitempty"`
	Allowable bool   `json:"allowable,omitempty"`
	// Provider is set only on a Library entry left out for its token: the
	// provider's label ("Sentry"), never a value.
	Provider string `json:"provider,omitempty"`
	// Entry is set on every Library drop: the Library entry the drop is about.
	// Name is the server's name, which differs from Entry when an entry has
	// one server per chosen token. Token is set only on CodeTokenStale,
	// CodeTokenKind (one server per chosen token) and
	// CodeNameTooLong: the token entry's name, never a value.
	Entry string `json:"entry,omitempty"`
	Token string `json:"token,omitempty"`
}

// Lock is the manifest: a hash per file plus everything dropped and why.
type Lock struct {
	Hash    string            `json:"hash"`
	Files   map[string]string `json:"files"`
	Dropped []Drop            `json:"dropped,omitempty"`
	ImageID string            `json:"image_id,omitempty"`
	// EntryResolves is the probe's answer for Options.EntryCommands (agentbox-env
	// and each token entry's MCP command). Absent when none were asked.
	EntryResolves map[string]bool `json:"entry_resolves,omitempty"`
	// Imports are the files CLAUDE.md imports that were copied to importsDir, by
	// in-box path. Their bytes are not in Files: they live beside the bundle, so
	// the dir mounted at BoxBundleDir never holds them.
	Imports []LockImport `json:"imports,omitempty"`
}

// LockImport is one bundled import: where it appears in the box and the hash of
// the bytes that were copied.
type LockImport struct {
	Box    string `json:"box"`
	SHA256 string `json:"sha256"`
}

// importsDir is where a bundle's imports are copied: beside the bundle dir, so
// the dir mounted at BoxBundleDir never holds them. Like the bundle dir it is
// removed only by GC, which keeps it for as long as any container mounts it, so
// a live box keeps the imports it was created with.
func importsDir(bundleDir string) string { return bundleDir + ".imports" }

func (l Lock) hasDrop(kind, name string) bool {
	for _, d := range l.Dropped {
		if d.Kind == kind && d.Name == name {
			return true
		}
	}
	return false
}

// Built is a materialized bundle.
type Built struct {
	Dir    string
	Hash   string
	Lock   Lock
	Reused bool
}

// Options configures a Manager.
type Options struct {
	Source string // agent config dir
	Root   string // where bundles are materialized
	// MCPFile is the file holding MCP server definitions. It lives BESIDE the
	// config directory, not inside it, so it is named separately.
	MCPFile string
	Prober  Prober // decides whether a command exists in the box image
	// EntryCommands are the commands token entries launch in the box
	// (agentbox-env and each entry's MCP command). They are probed with the
	// user's MCP commands and folded into the hash, so a new entry rebuilds the
	// bundle and a session's MCP config can name what the image lacks.
	EntryCommands []string
	// EntryCommandsFunc, when set, names more such commands, asked at every
	// build (the Library's plugin servers: a plugin added later changes the
	// hash, so the next spawn probes its program). It is read the way
	// EntryCommands is, once per Ensure: the hash and the probe use one answer.
	EntryCommandsFunc func() []string
	// HostHome is the home directory CLAUDE.md imports are resolved against.
	// Empty means os.UserHomeDir(), symlinks resolved.
	HostHome string
	// ImportDeny are host directories no import may come from (agent-box's own
	// data and state). Imports are also denied by the resolver's built-in list
	// and Claude Code's credentials file.
	ImportDeny []string
	// BundleDeny is ImportDeny for the bundle's own walk of CLAUDE.md, agents/ and
	// commands/ (bundleGuard); nil means ImportDeny. It names a file CuliBox reads
	// from a folder that is not its own (a config.json kept in a dotfiles repo) by
	// itself: ImportDeny has that whole folder, and the repo's agents with it.
	BundleDeny []string
}

// Manager builds and caches bundles.
type Manager struct {
	opts Options
	// gcMu makes Ensure's look-and-refresh of a bundle, the publish of a new one
	// and GC's look-and-rename of a bundle or an old plugin snapshot slot
	// exclude each other (Ensure makes no snapshot since Library slice 2, but GC
	// still collects the ones an earlier build left). See GC. Per root and not
	// per process on purpose: one Manager exists per root, and one daemon per
	// data dir.
	gcMu sync.Mutex
	// touch refreshes a dir's date; os.Chtimes outside a test of its failing.
	touch func(path string, t time.Time) error
	// last is the dir of the bundle the latest successful Ensure returned. The
	// MCP preview reads the image's servers from it and never builds or probes.
	last atomic.Pointer[string]
}

// lastDir is the dir of the last bundle Ensure returned, "" before the first.
func (m *Manager) lastDir() string {
	if p := m.last.Load(); p != nil {
		return *p
	}
	return ""
}

func New(opts Options) (*Manager, error) {
	if opts.Source == "" {
		return nil, fmt.Errorf("bundle: a source directory is required")
	}
	if opts.Root == "" {
		return nil, fmt.Errorf("bundle: a root directory is required")
	}
	if opts.Prober == nil {
		opts.Prober = DenyAllProber{}
	}
	return &Manager{opts: opts, touch: func(path string, t time.Time) error { return os.Chtimes(path, t, t) }}, nil
}

// Imports resolves the files CLAUDE.md imports, fresh from the host. It writes
// nothing.
//
// Besides Options.ImportDeny and the resolver's own list, it denies by identity
// every host file the bundle sanitizes or replaces (the MCP file, settings.json,
// settings.local.json) and the credentials the box must not hold. The resolver's
// reserved-path check sees only the in-box spelling, so an absolute or linked
// import of one of these files would otherwise keep its host path in the box and
// hand over the unsanitized original. Claude Code's OAuth credentials need an
// explicit entry too: the leading dot keeps them out of the credentials* glob.
func (m *Manager) Imports() ImportSet {
	home, ok := m.hostHome()
	if !ok {
		return ImportSet{Files: []ImportFile{}}
	}
	return resolveImports(importOpts{Source: m.opts.Source, HostHome: home, Deny: m.importDeny(home)})
}

// hostHome is Options.HostHome, or else the user's home with links resolved;
// ok is false when neither is known.
func (m *Manager) hostHome() (string, bool) {
	if m.opts.HostHome != "" {
		return m.opts.HostHome, true
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "", false
	}
	if r, err := filepath.EvalSymlinks(h); err == nil {
		h = r
	}
	return h, true
}

// bundleGuard is HostGuard for the bundle's own walk: the same list, but with
// Options.BundleDeny for ImportDeny, and with what that walk needs because it
// has no home rule: the places of the list by the names they have in any home,
// and which of them are another agent's.
func (m *Manager) bundleGuard() *HostGuard {
	home, ok := m.hostHome()
	if !ok {
		return &HostGuard{source: resolvedSource(m.opts.Source)}
	}
	own := m.opts.BundleDeny
	if own == nil {
		own = m.opts.ImportDeny
	}
	deny := m.hostDeny(home, own)
	g := newHostGuard(m.opts.Source, home, deny)
	g.homeNames, g.nameStart = map[string][]string{}, map[string]bool{}
	for _, d := range deny {
		rel, err := filepath.Rel(home, d)
		if err != nil {
			continue
		}
		rel = filepath.ToSlash(rel)
		// Only names a program chose: a hidden folder, or one of the fixed list.
		// A folder the user named (a data_dir ~/data) means nothing elsewhere.
		if strings.HasPrefix(rel, ".") && !strings.HasPrefix(rel, "..") && rel != "." || slices.Contains(homeCredentialPaths, rel) {
			n := "/" + strings.ToLower(rel)
			g.homeNames[path.Base(n)] = append(g.homeNames[path.Base(n)], n)
			for at := n; at != "/"; at = path.Dir(at) {
				g.nameStart[at] = true
			}
		}
	}
	for _, d := range otherAgentFolders {
		p := filepath.Join(home, d)
		g.agentDirs = append(g.agentDirs, p)
		if fi, err := os.Stat(p); err == nil {
			g.agentIDs = append(g.agentIDs, fi)
			if r, err := filepath.EvalSymlinks(p); err == nil {
				g.agentDirs = append(g.agentDirs, r)
			}
		}
	}
	return g
}

// importDeny is the deny list Imports hands the resolver (which adds
// box.HostSocketDirs itself): Options.ImportDeny (CuliBox's data and state),
// the files the bundle sanitizes or replaces, the agent's transcripts, and the
// credential stores. HostDeny holds a copy from this machine to the same list.
func (m *Manager) importDeny(home string) []string {
	return m.denyWith(home, m.opts.ImportDeny)
}

// denyWith is importDeny with own for CuliBox's own places.
func (m *Manager) denyWith(home string, own []string) []string {
	deny := slices.Clone(own)
	if m.opts.MCPFile != "" {
		deny = append(deny, m.opts.MCPFile)
	}
	for _, f := range []string{"settings.json", "settings.local.json", ".credentials.json"} {
		deny = append(deny, filepath.Join(m.opts.Source, f))
	}
	deny = append(deny, filepath.Join(home, ".claude", ".credentials.json"))
	// The agent's transcripts, prompt history and session data under a moved
	// config folder, and its own .claude.json (Claude Code keeps it inside a
	// CLAUDE_CONFIG_DIR); homeCredentialPaths holds the default spelling.
	for _, f := range append([]string{"projects", "history.jsonl", ".claude.json"}, agentSessionData...) {
		deny = append(deny, filepath.Join(m.opts.Source, f))
	}
	for _, p := range homeCredentialPaths {
		deny = append(deny, filepath.Join(home, filepath.FromSlash(p)))
	}
	return deny
}

// agentSessionData are the folders of the agent's config folder that hold
// what its sessions saw or ran, beside its transcripts: file edit history,
// per-session environment, session state, shell snapshots and backups of its
// state file.
var agentSessionData = []string{"file-history", "session-env", "sessions", "shell-snapshots", "backups"}

// codexFolder is another coding agent's folder: its login, its transcripts and
// its settings. otherAgentFolders are the entries of homeCredentialPaths that
// are one, for the words about a link into them (ReasonLinkOtherAgent).
const codexFolder = ".codex"

var otherAgentFolders = []string{codexFolder}

// codexShared are the two entries of codexFolder that hold no login and that
// people share with Claude Code by a link, the file and the folder: the
// bundle's walk follows a link to them (founder, 2026-12-26).
const (
	codexSharedFile   = "AGENTS.md"
	codexSharedFolder = "prompts"
)

// homeCredentialPaths are credential stores (and other places that hold a
// secret) under the home that are not already covered by box.HostSocketDirs
// (which holds .ssh, .docker and the like). They are slash paths. A CLAUDE.md
// import of a file in one is refused, and so is a link a copy from this
// machine follows into one or to a folder holding one.
var homeCredentialPaths = []string{
	// Cloud, cluster and infrastructure CLI credentials.
	".aws", ".config/gh", ".kube", ".config/gcloud", ".azure", ".terraform.d/credentials.tfrc.json",
	".config/op", ".oci", ".config/doctl", ".pgpass",
	// Git and package-registry tokens.
	".netrc", ".git-credentials", ".npmrc", ".pypirc", ".cargo/credentials.toml", ".m2/settings.xml",
	".gem/credentials", ".config/git/credentials", ".cargo/credentials", ".config/containers/auth.json",
	// Secret stores and keyrings (Linux and macOS).
	".gnupg", ".vault-token", ".password-store", ".local/share/keyrings", ".local/share/kwalletd",
	"Library/Keychains",
	// Agent transcripts, prompt history and session data, which hold whatever
	// a session saw (agentSessionData under the default config folder), and
	// another agent's folder whole.
	".claude/projects", ".claude/history.jsonl",
	".claude/file-history", ".claude/session-env", ".claude/sessions", ".claude/shell-snapshots", ".claude/backups",
	// (its login by itself too: a second name of it is refused in every case)
	codexFolder, codexFolder + "/auth.json", ".local/share/opencode/auth.json",
	// Flatpak app data: each app's own home, browsers' profiles included.
	".var/app",
	// Browser profiles (cookies and saved logins), Linux then macOS.
	".mozilla", ".config/mozilla", "snap/firefox", "snap/chromium",
	".config/google-chrome", ".config/google-chrome-beta", ".config/google-chrome-unstable",
	".config/chromium", ".config/BraveSoftware", ".config/microsoft-edge",
	// Google's folder whole: every Chrome channel and Google's other app data.
	"Library/Application Support/Google", "Library/Application Support/Chromium",
	"Library/Application Support/BraveSoftware", "Library/Application Support/Microsoft Edge",
	"Library/Application Support/Firefox", "Library/Safari", "Library/Cookies",
	"Library/Containers/com.apple.Safari",
}

// Ensure returns a bundle for the current source, building it if the source
// changed. Reuse requires the lock file, which is written last — so a build that
// died half-way cannot be mistaken for a complete one.
//
// The host's MCP servers and plugins are not part of a bundle (Library slice
// 2): mcp.json holds the image's servers only, settings.json never carries
// enabledPlugins, and no plugin snapshot is made or mounted.
func (m *Manager) Ensure() (*Built, error) {
	mcp := noHostMCP()
	imports := m.Imports()
	// Read once: EntryCommandsFunc can answer differently on a second call (a
	// plugin added mid-build), and the hash and the probe must see one list.
	entryCmds := m.entryCommands()
	hash, imageID, err := m.sourceHash(mcp, imports, entryCmds)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(m.opts.Root, hash)
	built, err := m.reuse(hash, dir)
	if err != nil {
		return nil, err
	}
	if built == nil {
		if built, err = m.materialize(hash, imageID, dir, mcp, imports, entryCmds); err != nil {
			return nil, err
		}
	}
	dirNow := built.Dir
	m.last.Store(&dirNow)
	return built, nil
}

// noHostMCP is the MCP source a bundle is built from: no server of the host's
// own. The image's servers are merged in as before (mergeImageMCP); the
// host's come from the Library now (Library slice 2), so the host file is
// never read for a bundle.
func noHostMCP() mcpSource {
	return mcpSource{raw: []byte(`{}`)}
}

// reuse returns the existing complete bundle at dir, or nil to build one. Handing
// it out refreshes its date: the spawn's container does not exist yet, so that
// date is all that keeps GC away until it does. A date that cannot be written is
// an error, because the dir would go out unprotected.
func (m *Manager) reuse(hash, dir string) (*Built, error) {
	m.gcMu.Lock()
	defer m.gcMu.Unlock()
	lock, ok := readLock(dir)
	if !ok || !importsPresent(dir, lock) {
		return nil, nil
	}
	if err := m.touch(dir, time.Now()); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("bundle: refreshing the date of %s: %w", dir, err)
	}
	return &Built{Dir: dir, Hash: hash, Lock: lock, Reused: true}, nil
}

// sourceHash fingerprints only the allowlisted entries, following symlinks so
// that editing a symlinked skill actually invalidates the cache. With an
// ImageProbe the box image ID is folded in too: the bundle depends on what the
// image declares and contains, so a new image rebuilds it.
//
// No host plugin set reaches a bundle (Library slice 2): settings.json never
// carries enabledPlugins and nothing is mounted for plugins, so no plugin
// state is folded in. A live box made before keeps the bundle dir and the
// plugin snapshot dirs it was created with until it is recreated (GC keeps a
// dir while a container mounts it).
//
// entryCmds is entryCommands as the caller read it, once per Ensure.
func (m *Manager) sourceHash(mcp mcpSource, imports ImportSet, entryCmds []string) (hash, imageID string, err error) {
	h := sha256.New()
	io.WriteString(h, layoutMarker)
	for _, c := range entryCmds {
		fmt.Fprintf(h, "entrycmd\x00%s\n", c)
	}
	if ip, ok := m.opts.Prober.(ImageProbe); ok {
		if imageID, err = ip.ImageID(); err != nil {
			return "", "", fmt.Errorf("bundle: box image: %w", err)
		}
		fmt.Fprintf(h, "image\x00%s\n", imageID)
	}
	guard := m.bundleGuard()
	for _, e := range allowlist {
		_ = m.walkAllowed(guard, e.rel, func(rel string, f HostFile) error {
			fmt.Fprintf(h, "%s\x00%d\x00%d\n", rel, f.Info.Size(), f.Info.ModTime().UnixNano())
			return nil
		}, func(d Drop) {
			// What is left out is in the lock, and no file above shows it.
			fmt.Fprintf(h, "left\x00%s\x00%s\n", d.Name, d.Reason)
		})
	}
	// The MCP file lives outside the source dir; fold it in so a change there
	// rebuilds too. By content, not mtime: see mcpFingerprint.
	fmt.Fprintf(h, "mcp\x00%s\n", mcpFingerprint(mcp))
	if fi, err := os.Stat(filepath.Join(m.opts.Source, "settings.json")); err == nil {
		fmt.Fprintf(h, "settings\x00%d\x00%d\n", fi.Size(), fi.ModTime().UnixNano())
	}
	// A bundle mounts no plugin set any more; the line the plugin verdict
	// wrote stays, fixed, so a bundle's hash is unchanged by that trim.
	io.WriteString(h, "plugins\x00false\n")
	// The imports' content and the refusals both reach the bundle (the files and
	// the lock's drops), so both are folded in.
	fmt.Fprintf(h, "imports\x00%s\n", imports.fingerprint())
	return hex.EncodeToString(h.Sum(nil))[:16], imageID, nil
}

// mcpFingerprint is what of the MCP file can reach the bundle: its top-level
// mcpServers (filterMCP, mcpCommands), or whether it is absent or invalid. The
// file is ~/.claude.json, which host claude rewrites constantly with tips,
// stats and project state, so folding its mtime in made a new, identical bundle
// dir on nearly every spawn (#3). Marshalling the decoded map sorts its keys, so
// a reordered rewrite fingerprints the same.
func mcpFingerprint(src mcpSource) string {
	raw, err := src.raw, src.err
	if err != nil {
		return "absent"
	}
	var doc struct {
		MCPServers map[string]any `json:"mcpServers"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return "invalid"
	}
	b, err := json.Marshal(doc.MCPServers)
	if err != nil {
		return "invalid"
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// entryCommands is the sorted, de-duplicated Options.EntryCommands and
// EntryCommandsFunc's.
func (m *Manager) entryCommands() []string {
	out := slices.Clone(m.opts.EntryCommands)
	if m.opts.EntryCommandsFunc != nil {
		out = append(out, m.opts.EntryCommandsFunc()...)
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// walkAllowed visits the regular files of the allowlisted entry rel, following
// links, and tells drop what it leaves out and why. A link may lead almost
// anywhere, but never into the deny list a copy from this machine is held to,
// nor to a folder that holds a place of it: guard is that list (bundleGuard), and
// the walk is its held one, so a folder swapped for a link while it runs leads
// nowhere else (walkBundle says where the two differ). One bad file never costs
// the rest of an entry. A link to nothing, a file that cannot be read, a target
// already visited and what is nested deeper than maxLinkDepth are skipped
// without a word, as is a .git.
func (m *Manager) walkAllowed(guard *HostGuard, rel string, visit func(rel string, f HostFile) error, drop func(Drop)) error {
	src, err := filepath.Abs(filepath.Join(m.opts.Source, rel))
	if err != nil {
		return err
	}
	name := func(sub string) string { return path.Join(rel, sub) }
	dropped := 0
	return guard.walkBundle(src, func(f HostFile) error { return visit(name(f.Rel), f) }, func(sub string, err error) {
		reason := walkDropReason(err)
		if reason == "" {
			return
		}
		switch dropped++; {
		case dropped <= maxWalkDrops:
			drop(Drop{Kind: "symlink", Name: name(sub), Reason: reason})
		case dropped == maxWalkDrops+1:
			drop(Drop{Kind: "symlink", Name: rel, Reason: ReasonMoreLeftOut})
		}
	})
}

// walkDropReason is the words for an entry the bundle's walk left out, or ""
// for one it skips without a word.
func walkDropReason(err error) string {
	var le *LinkError
	switch {
	case errors.Is(err, ErrWalkChanged):
		return ReasonImportChanged
	case errors.Is(err, ErrLinkUnresolved):
		return ReasonLinkUnresolved // Reason is an error text, with a path in it
	case errors.As(err, &le) && errors.Is(err, ErrLinkRefused):
		if le.Reason == ReasonImportDenied {
			return ReasonLinkDenied
		}
		return le.Reason
	}
	return ""
}

// pathologicalTarget rejects link targets that would pull in a whole home or
// filesystem. A link into a sibling repository is normal and must be followed —
// that is how skills are shared between projects — so the test is not "outside
// the config directory" but "is this an enclosing tree".
func pathologicalTarget(source, target string) (string, bool) {
	return enclosingTree(resolvedSource(source), target)
}

// resolvedSource is the config folder's real path (as given when it has none).
func resolvedSource(source string) string {
	if src, err := filepath.EvalSymlinks(source); err == nil {
		return src
	}
	return source
}

// enclosingTree is pathologicalTarget for a config folder that is resolved: a
// guard resolves it once, not for each of thousands of links.
func enclosingTree(src, target string) (string, bool) {
	clean := filepath.Clean(target)
	if clean == string(filepath.Separator) {
		return "link resolves to the filesystem root", true
	}
	if home, err := os.UserHomeDir(); err == nil && filepath.Clean(home) == clean {
		return "link resolves to the home directory; following it would copy the whole home into a directory mounted in the box", true
	}
	if rel, err := filepath.Rel(clean, src); err == nil && rel != "." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".." {
		return "link resolves to a directory containing the config directory", true
	}
	return "", false
}

// materialize builds into a temp dir and renames, writing the lock last as the
// completion sentinel. entryCmds is the list the hash was made from.
func (m *Manager) materialize(hash, imageID, final string, mcp mcpSource, imports ImportSet, entryCmds []string) (*Built, error) {
	// The image is probed before anything is written. A failed probe publishes
	// nothing: a cached bundle would pin "no image servers" and "every stdio
	// server dropped" until the source changed, while an error lets the spawn
	// run without a bundle and the next spawn retry.
	prober := m.opts.Prober
	var facts ImageFacts
	if ip, ok := m.opts.Prober.(ImageProbe); ok {
		var err error
		cmds := mcpCommands(mcp)
		for _, c := range entryCmds {
			if !slices.Contains(cmds, c) {
				cmds = append(cmds, c)
			}
		}
		if facts, err = ip.Probe(imageID, cmds); err != nil {
			return nil, fmt.Errorf("bundle: probing the box image: %w", err)
		}
		prober = resolvedProber(facts.Resolves)
	}

	if err := os.MkdirAll(m.opts.Root, 0o700); err != nil {
		return nil, fmt.Errorf("bundle: creating root: %w", err)
	}
	tmp, err := os.MkdirTemp(m.opts.Root, ".tmp-")
	if err != nil {
		return nil, fmt.Errorf("bundle: temp dir: %w", err)
	}
	defer os.RemoveAll(tmp)

	lock := Lock{Hash: hash, Files: map[string]string{}, ImageID: imageID}
	if len(entryCmds) > 0 {
		lock.EntryResolves = prober.Resolves(entryCmds)
	}
	addDrop := func(d Drop) { lock.Dropped = append(lock.Dropped, d) }
	files := &bundleCopy{to: tmp, max: maxBundleBytes, sums: lock.Files}

	// Built again, not kept from the hash: probing the image can take a while,
	// and a credential file saved meanwhile is a new file.
	guard := m.bundleGuard()
	full := false
	for _, e := range allowlist {
		if _, err := os.Lstat(filepath.Join(m.opts.Source, e.rel)); err != nil {
			continue // absent entries are normal, not errors
		}
		if full {
			addDrop(Drop{Kind: "symlink", Name: filepath.ToSlash(e.rel), Reason: ReasonAfterCap})
			continue
		}
		err := m.walkAllowed(guard, e.rel, func(rel string, f HostFile) error {
			return files.add(e.rel, rel, f, addDrop)
		}, addDrop)
		if full = errors.Is(err, errBundleFull); err != nil && !full {
			return nil, err
		}
	}

	// settings.json: keep-list filtered, never copied verbatim.
	settings, sdrops := filterSettings(filepath.Join(m.opts.Source, "settings.json"))
	// Always stripped: a bundle mounts no plugin set (Library plugins load
	// through their own flag), and without one a box would git-clone the
	// marketplace and install unpinned plugins from the network.
	delete(settings, "enabledPlugins")
	lock.Dropped = append(lock.Dropped, sdrops...)
	if err := m.applyStatusLine(tmp, settings, &lock); err != nil {
		return nil, err
	}
	applyAttributionOff(settings, &lock)
	if sum, err := writeJSON(filepath.Join(tmp, "settings.json"), settings); err == nil {
		lock.Files["settings.json"] = sum
	}

	// mcp.json: shape-classified, never name-matched; the image's own servers
	// are merged in after the user filter.
	servers, mdrops := filterMCPSource(mcp, prober)
	servers, mdrops, imageServers := mergeImageMCP(servers, mdrops, facts)
	lock.Dropped = append(lock.Dropped, mdrops...)
	if sum, err := writeJSON(filepath.Join(tmp, mcpName), map[string]any{"mcpServers": servers}); err == nil {
		lock.Files[mcpName] = sum
	}
	// The image's servers alone, for the per-session config (sessionmcp.go).
	if sum, err := writeJSON(filepath.Join(tmp, imageMCPName), map[string]any{"mcpServers": imageServers}); err == nil {
		lock.Files[imageMCPName] = sum
	}

	// Imports are copied from the bytes the resolver hashed, never re-read from
	// the host. They go into a temp dir of their own and are renamed into place
	// before the bundle, so the lock, which lands last, never names imports that
	// are not there.
	impTmp, err := writeImports(m.opts.Root, imports, &lock)
	if err != nil {
		return nil, err
	}
	if impTmp != "" {
		defer os.RemoveAll(impTmp)
	}
	for _, r := range imports.Refused {
		addDrop(Drop{Kind: KindImport, Name: r.Import, Reason: r.Reason})
	}

	// The lock is the completion sentinel and therefore written last.
	if _, err := writeJSON(filepath.Join(tmp, lockName), lock); err != nil {
		return nil, err
	}
	// Under gcMu: a pass that read this hash as old must not rename half a publish.
	m.gcMu.Lock()
	defer m.gcMu.Unlock()
	_ = os.RemoveAll(final)
	if impTmp != "" {
		_ = os.RemoveAll(importsDir(final))
		if err := os.Rename(impTmp, importsDir(final)); err != nil {
			return nil, fmt.Errorf("bundle: publishing imports of %s: %w", final, err)
		}
	}
	if err := os.Rename(tmp, final); err != nil {
		return nil, fmt.Errorf("bundle: publishing %s: %w", final, err)
	}
	return &Built{Dir: final, Hash: hash, Lock: lock}, nil
}

func writeJSON(path string, v any) (string, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func readLock(dir string) (Lock, bool) {
	b, err := os.ReadFile(filepath.Join(dir, lockName))
	if err != nil {
		return Lock{}, false
	}
	var l Lock
	if err := json.Unmarshal(b, &l); err != nil {
		return Lock{}, false
	}
	return l, true
}

// ExpandTilde resolves a leading ~ against the user's home. The daemon had no
// tilde expansion, so a perfectly reasonable "~/.claude" in config resolved to a
// relative path, missed, and degraded to "run bare" without saying why.
func ExpandTilde(p string) string {
	if p == "" || p[0] != '~' {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

// SourceOf is the config bundle's source dir for the bundle_source setting:
// "" for "off", the configured dir (tilde expanded), or DefaultSource().
func SourceOf(setting string) string {
	if setting == "off" {
		return ""
	}
	if src := ExpandTilde(setting); src != "" {
		return src
	}
	return DefaultSource()
}

// DefaultSource resolves the agent config directory the way the agent does:
// $CLAUDE_CONFIG_DIR when set, else ~/.claude.
func DefaultSource() string {
	if v := os.Getenv("CLAUDE_CONFIG_DIR"); v != "" {
		return ExpandTilde(v)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude")
}

// DefaultMCPFile is the file holding MCP servers, which sits BESIDE the config
// directory rather than inside it.
func DefaultMCPFile(source string) string {
	return filepath.Join(filepath.Dir(source), ".claude.json")
}

var _ = strconv.Itoa
