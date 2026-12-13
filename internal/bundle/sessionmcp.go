package bundle

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/box"
)

const (
	// BoxSessionMCPDir is where the directory holding a session's personal-server
	// MCP config is mounted (read-only) inside a box.
	BoxSessionMCPDir = "/opt/agent-session-mcp"
	// sessionMCPDir sits beside the bundle dirs under Options.Root. It is not a
	// bundle dir and never part of one: a bundle's identity is its content hash.
	sessionMCPDir = "session-mcp"
)

var sessionMCPKeyRe = regexp.MustCompile(`^[0-9a-z-]{1,64}$`)

// EntryLauncher is the in-box command that fetches an entry's token and runs the
// real server with it: the generated config names it and never a value. It is
// the one launcher a box session's servers are composed with, a token entry's
// and a Library server's alike (library.Resolve is given the same value).
const EntryLauncher = "agentbox-env"

// EntryServer is one box-side MCP server a bound token entry declares.
type EntryServer struct {
	Server  string   // the MCP server name
	Entry   string   // the token entry that declares it
	Command string   // the entry's MCP command, as probed
	Args    []string // the full agentbox-env argv: entry, extras, "--", command, args
}

// SessionMCP is one session's MCP config: the document, the key that names its
// file, and the drops (the bundle's own, adjusted for what the entries replaced).
type SessionMCP struct {
	Doc   []byte
	Key   string
	Drops []Drop
	// LeftOut counts the remote servers a reach check refused (their drops are in
	// Drops, coded). Zero when no reach check was given.
	LeftOut int
}

// LibServer is one MCP server a project's Library picks give a session. Probe is
// the program to look up in the image ("" for a url server, which needs none).
type LibServer struct {
	Name   string
	Entry  string // the Library entry it comes from
	Probe  string
	Server map[string]any
	// Token is the token entry the server is for: the one a stdio server runs
	// with, or the one a bearer pipe's grant sends (the pipe never holds it).
	// "" for a url or image server. Prod is that token's Prod flag, shown in
	// the start note.
	Token string
	Prod  bool
}

// ComposeSessionMCP merges the three server sources with the precedence image >
// entry > host. user is the host servers the bundle kept (nil for an account
// that does not inherit them); image is the image's own.
//
// resolves is the probe of the entries' commands, nil when nothing was probed
// (no bundle). Otherwise an entry is left out, with a named reason, when the
// image lacks agentbox-env or the entry's command. An entry that is used
// replaces a host server of the same name, and that is recorded as a drop; an
// image server replaces an entry of the same name, the same way.
//
// launcher is the command an entry server runs: EntryLauncher in a box, the
// session's own shim (an absolute path) on Host, where nothing is probed.
//
// The result holds no value: an entry server is the launcher and its argv.
func ComposeSessionMCP(user, image map[string]any, resolves map[string]bool, drops []Drop, entries []EntryServer, launcher string) (map[string]any, []Drop) {
	return ComposeWithLibrary(user, image, resolves, drops, entries, nil, launcher)
}

// appendOnce adds d unless a drop of the same server and words is already there
// (the first one stays, with its Entry): a Library server and a token entry of
// one name are both replaced by the image's, and that is one fact.
func appendOnce(drops []Drop, d Drop) []Drop {
	if slices.ContainsFunc(drops, func(x Drop) bool { return x.Kind == d.Kind && x.Name == d.Name && x.Reason == d.Reason }) {
		return drops
	}
	return append(drops, d)
}

// ComposeWithLibrary is ComposeSessionMCP with the project's Library servers as
// a fourth source. Precedence, highest first: image, token entry, Library, host.
// A Library server replaces a host server of its name (the host's own drop row
// goes; one row says "replaced by the library's <name>"); a token entry or an
// image server replaces a Library server the same way an entry replaces a host
// one. A Library stdio server is left out, coded CodeImage, when a probe was run
// and the image lacks launcher or its Probe program, or when launcher is empty.
// launcher must be the value library.Resolve built the servers with.
func ComposeWithLibrary(user, image map[string]any, resolves map[string]bool, drops []Drop, entries []EntryServer, lib []LibServer, launcher string) (map[string]any, []Drop) {
	out := make(map[string]any, len(user)+len(lib)+len(entries)+len(image))
	for k, v := range user {
		out[k] = v
	}
	drops = slices.Clone(drops)
	libEntry := map[string]string{} // the kept Library servers' entries, by server name
	for _, l := range lib {
		if l.Probe != "" && (launcher == "" || resolves != nil && (!resolves[launcher] || !resolves[l.Probe])) {
			drops = append(drops, Drop{Kind: "mcp", Name: l.Name, Code: CodeImage, Entry: l.Entry, Reason: ReasonNotInBox})
			continue
		}
		if _, ok := image[l.Name]; ok {
			drops = appendOnce(drops, Drop{Kind: "mcp", Name: l.Name, Entry: l.Entry, Reason: "replaced by the image's " + l.Name})
			continue
		}
		replaced := out[l.Name] != nil
		kept := drops[:0:0]
		for _, d := range drops {
			if d.Kind == "mcp" && d.Name == l.Name && l.Name != "*" {
				replaced = true
				continue
			}
			kept = append(kept, d)
		}
		drops = kept
		out[l.Name] = l.Server
		libEntry[l.Name] = l.Entry
		if replaced {
			drops = append(drops, Drop{Kind: "mcp", Name: l.Name, Reason: "replaced by the library's " + l.Name})
		}
	}
	for _, e := range entries {
		switch {
		case resolves != nil && !resolves[launcher]:
			drops = append(drops, Drop{Kind: "mcp", Name: e.Server,
				Reason: "the box image has no " + EntryLauncher + "; update box_image"})
			continue
		case resolves != nil && !resolves[e.Command]:
			drops = append(drops, Drop{Kind: "mcp", Name: e.Server,
				Reason: "command " + e.Command + " does not exist inside the box image"})
			continue
		}
		if _, ok := image[e.Server]; ok {
			drops = appendOnce(drops, Drop{Kind: "mcp", Name: e.Server, Reason: "replaced by the image's " + e.Server})
			continue
		}
		// A host server of this name, kept or dropped, is replaced. Its own drop
		// row goes: the replacement row says what became of it.
		replaced := out[e.Server] != nil
		kept := drops[:0:0]
		for _, d := range drops {
			if d.Kind == "mcp" && d.Name == e.Server && e.Server != "*" {
				replaced = true
				continue
			}
			kept = append(kept, d)
		}
		drops = kept
		out[e.Server] = map[string]any{"type": "stdio", "command": launcher, "args": slices.Clone(e.Args)}
		if replaced {
			// Entry is the Library entry of a Library server this one replaced, if any.
			drops = append(drops, Drop{Kind: "mcp", Name: e.Server, Entry: libEntry[e.Server], Reason: "replaced by token entry " + e.Entry})
		}
	}
	for k, v := range image {
		out[k] = v
	}
	return out, drops
}

// ComposeLibraryReach is ComposeWithLibrary followed by the reach check: the one
// composition every Library session config and every preview of it goes through.
// The refused servers are out of the result and each is a coded drop appended to
// drops; leftOut counts them. A nil reach keeps everything.
func ComposeLibraryReach(user, image map[string]any, resolves map[string]bool, drops []Drop, entries []EntryServer, lib []LibServer, launcher string, reach Reach) (servers map[string]any, all []Drop, leftOut int) {
	servers, all = ComposeWithLibrary(user, image, resolves, drops, entries, lib, launcher)
	if reach != nil {
		var left []Drop
		servers, left = LeaveOut(servers, reach)
		// LeaveOut knows servers, not entries: a refused Library server's row
		// names the Library entry it comes from.
		for i := range left {
			if j := slices.IndexFunc(lib, func(l LibServer) bool { return l.Name == left[i].Name }); j >= 0 && left[i].Entry == "" {
				left[i].Entry = lib[j].Entry
			}
		}
		all = append(all, left...)
		leftOut = len(left)
	}
	return servers, all, leftOut
}

// SessionMCP builds the MCP config for one boxed session: the shared bundle's
// servers (only when includeUser: the account gate), the entry servers and the
// image's. drops is what the caller already holds (the bundle grant's). The Key
// names the file; it depends on the bundle and on includeUser, and the binding
// dir it lands in is keyed by the token set, so one key is one content.
//
// reach, when not nil, leaves out the remote servers a box cannot connect to,
// each as a coded drop. It does not change the Key: the dir key already carries
// the egress policy. Entry servers are stdio and never asked.
//
// g is the spawn's grant from For, nil when it has none (an account that does
// not inherit the personal config is never granted the bundle). With a grant the
// config is composed from the grant's own bundle dir, so the spawn ensures the
// bundle once and its flags and session config come from one bundle; without
// one the bundle is ensured here.
func (p *Provider) SessionMCP(g *Grant, includeUser bool, drops []Drop, entries []EntryServer, reach Reach) (SessionMCP, error) {
	return p.SessionMCPLib(g, includeUser, drops, entries, nil, reach)
}

// SessionMCPLib is SessionMCP with a project's Library servers as one more
// source (ComposeWithLibrary, with EntryLauncher and the grant's probe of the
// Library programs). A document that was given a Library server has no Key: it
// is one session's own (written to that session's folder by the library
// package), never a file shared by key, which WriteSessionMCP and the binding
// dir's writer refuse without one. With lib nil it is SessionMCP exactly.
func (p *Provider) SessionMCPLib(g *Grant, includeUser bool, drops []Drop, entries []EntryServer, lib []LibServer, reach Reach) (SessionMCP, error) {
	var dir, hash string
	var resolves map[string]bool
	if g != nil && g.Dir != "" {
		dir, hash, resolves = g.Dir, g.Hash, g.EntryResolves
	} else {
		built, err := p.m.Ensure()
		if err != nil {
			return SessionMCP{}, err
		}
		dir, hash, resolves = built.Dir, built.Hash, built.Lock.EntryResolves
	}
	image, err := readServers(filepath.Join(dir, imageMCPName))
	if err != nil {
		return SessionMCP{}, err
	}
	var user map[string]any
	suffix := "-i"
	if includeUser {
		suffix = "-u"
		if user, err = readServers(filepath.Join(dir, mcpName)); err != nil {
			return SessionMCP{}, err
		}
		for n := range image { // the merged file already holds the image's servers
			delete(user, n)
		}
	}
	servers, drops, leftOut := ComposeLibraryReach(user, image, resolves, drops, entries, lib, EntryLauncher, reach)
	doc, err := marshalMCPDoc(servers)
	if err != nil {
		return SessionMCP{}, err
	}
	key := hash + suffix
	if len(lib) > 0 {
		key = ""
	}
	return SessionMCP{Doc: doc, Key: key, Drops: drops, LeftOut: leftOut}, nil
}

// previewSources reads what a preview composes from, never building or probing:
// the user's servers fresh from the host file (a url server needs no probe),
// the image's and the entries' probe from the last bundle Ensure returned.
// Before any Ensure, or when that dir is gone, the image holds none.
func (p *Provider) previewSources(includeUser bool) (user, image map[string]any, resolves map[string]bool) {
	if includeUser {
		user, _ = filterMCPSource(readMCPSource(p.m.opts.MCPFile), DenyAllProber{})
	}
	image = map[string]any{}
	if dir := p.m.lastDir(); dir != "" {
		if got, err := readServers(filepath.Join(dir, imageMCPName)); err == nil {
			image = got
		}
		if lock, ok := readLock(dir); ok {
			resolves = lock.EntryResolves
		}
	}
	for n := range image {
		delete(user, n)
	}
	return user, image, resolves
}

// PreviewMCP answers which remote servers a session would leave out, without
// building or probing anything (see previewSources). The result holds only
// coded drops.
func (p *Provider) PreviewMCP(includeUser bool, entries []EntryServer, reach Reach) ([]Drop, error) {
	user, image, resolves := p.previewSources(includeUser)
	servers, _ := ComposeSessionMCP(user, image, resolves, nil, entries, EntryLauncher)
	_, left := LeaveOut(servers, reach)
	return left, nil
}

// LibraryLoaded returns, in lib's order, the names of the Library servers the
// composed servers hold exactly as the Library gave them: not left out by the
// probe or the reach check, and not replaced by a token entry's or the image's
// server of their name.
func LibraryLoaded(servers map[string]any, lib []LibServer) []string {
	var out []string
	for _, l := range lib {
		got, ok := servers[l.Name]
		if !ok {
			continue
		}
		a, aerr := json.Marshal(got)
		b, berr := json.Marshal(l.Server)
		if aerr == nil && berr == nil && bytes.Equal(a, b) && !slices.Contains(out, l.Name) {
			out = append(out, l.Name)
		}
	}
	return out
}

// PreviewLibraryMCP is PreviewMCP with a project's Library servers as one more
// source: it composes with ComposeWithLibrary, as SessionMCPLib does, and
// leaves out what reach refuses, without building or probing anything. loaded
// is the names of the Library servers the session's config would hold as the
// Library gave them; drops is every drop of the composition and the reach check
// (the coded ones and the replaced-by rows), so the caller keeps what it needs.
// A nil reach keeps everything.
func (p *Provider) PreviewLibraryMCP(includeUser bool, entries []EntryServer, lib []LibServer, reach Reach) (loaded []string, drops []Drop) {
	user, image, resolves := p.previewSources(includeUser)
	servers, drops, _ := ComposeLibraryReach(user, image, resolves, nil, entries, lib, EntryLauncher, reach)
	return LibraryLoaded(servers, lib), drops
}

// HostHasSkill reports whether the spawn would find a host skill of this name in
// the bundle (Grant.HasSkill): the answer for the host-skill clash (design
// section 12 item 3c) before a spawn. The bundle carries only the regular files
// walkAllowed reaches, so a skill folder counts only when one is there. With a
// last bundle, its skills/<name> is the answer; before any bundle, the user's
// own folder is read the way the bundle would: a link followed, a directory
// required, at least one regular file in it. A name that is not one plain path
// element has none.
func (p *Provider) HostHasSkill(name string) bool {
	if dir := p.m.lastDir(); dir != "" {
		return Grant{Dir: dir}.HasSkill(name)
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return false
	}
	return p.m.holdsRegularFile(filepath.Join(p.m.opts.Source, "skills", name))
}

// holdsRegularFile reports whether path, a link followed, is or holds a regular
// file. It reads the tree with the bundle's own walk (walkAllowed), so it has
// the same link depth cap, visited set and refusal of a link to an enclosing
// tree: a link loop cannot fan out and the answer matches what a bundle copies.
func (m *Manager) holdsRegularFile(path string) bool {
	found := false
	_ = m.walkAllowed(path, "", 0, map[string]bool{}, func(_ string, fi os.FileInfo) error {
		if fi.Mode().IsRegular() {
			found = true
		}
		return nil
	}, nil)
	return found
}

// A config that carries the user's personal servers must never be readable from
// a box whose account did not opt into personal config. The binding dir cannot
// hold it: it is keyed by the binding alone and mounted into every account's box
// with that binding. So the personal config gets a directory of its own, keyed
// by the binding, that only a box which already receives the personal bundle
// mounts (the session layer gates both on the same account test). A config with
// only entry and image servers is not personal and stays in the binding dir.

// SessionMCPMount ensures the personal-config directory for a binding and
// returns the mount that exposes it. The caller adds it only to boxes of an
// account that inherits the personal config, for every agent bin: a box is
// shared by the bins of one workspace and its mounts are fixed at start.
func (p *Provider) SessionMCPMount(bindingKey string) (box.Mount, error) {
	dir, root, err := p.ensureSessionMCPDir(bindingKey)
	if err != nil {
		return box.Mount{}, err
	}
	_ = root.Close()
	return box.Mount{Host: dir, Box: BoxSessionMCPDir}, nil
}

// WriteSessionMCP writes one personal-server config into that directory and
// returns where the box sees it. The write goes through os.Root and replaces
// atomically: a symlink planted at the name is replaced, never followed.
func (p *Provider) WriteSessionMCP(bindingKey, key string, doc []byte) (string, error) {
	if !sessionMCPKeyRe.MatchString(key) {
		return "", fmt.Errorf("bundle: bad session key %q", key)
	}
	dir, root, err := p.ensureSessionMCPDir(bindingKey)
	if err != nil {
		return "", err
	}
	defer root.Close()
	name := "mcp-" + key + ".json"
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", fmt.Errorf("bundle: %w", err)
	}
	rel, err := filepath.Rel(p.m.opts.Root, dir)
	if err != nil {
		return "", fmt.Errorf("bundle: %w", err)
	}
	tmp := filepath.Join(rel, "."+name+"."+hex.EncodeToString(nonce[:])+".tmp")
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("bundle: writing %s: %w", name, err)
	}
	_, err = f.Write(doc)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, filepath.Join(rel, name))
	}
	if err != nil {
		_ = root.Remove(tmp)
		return "", fmt.Errorf("bundle: writing %s: %w", name, err)
	}
	return BoxSessionMCPDir + "/" + name, nil
}

// ensureSessionMCPDir creates the binding's directory (0700) under Root through
// os.Root and returns its path with the open root, which the caller closes.
func (p *Provider) ensureSessionMCPDir(bindingKey string) (string, *os.Root, error) {
	if !sessionMCPKeyRe.MatchString(bindingKey) {
		return "", nil, fmt.Errorf("bundle: bad binding key %q", bindingKey)
	}
	if err := os.MkdirAll(p.m.opts.Root, 0o700); err != nil {
		return "", nil, fmt.Errorf("bundle: creating root: %w", err)
	}
	root, err := os.OpenRoot(p.m.opts.Root)
	if err != nil {
		return "", nil, fmt.Errorf("bundle: opening root: %w", err)
	}
	rel := filepath.Join(sessionMCPDir, bindingKey)
	for _, d := range []string{sessionMCPDir, rel} {
		if err := root.Mkdir(d, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			_ = root.Close()
			return "", nil, fmt.Errorf("bundle: %w", err)
		}
	}
	if fi, err := root.Lstat(rel); err != nil || !fi.IsDir() {
		_ = root.Close()
		return "", nil, fmt.Errorf("bundle: %s is not a plain directory", rel)
	}
	return filepath.Join(p.m.opts.Root, rel), root, nil
}

// MarshalSessionMCP renders a composed server set as the file claude reads.
func MarshalSessionMCP(servers map[string]any) ([]byte, error) { return marshalMCPDoc(servers) }

func marshalMCPDoc(servers map[string]any) ([]byte, error) {
	b, err := json.MarshalIndent(map[string]any{"mcpServers": servers}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// readServers reads the mcpServers object of one bundle file. A bundle built
// before image-mcp.json existed cannot be reused (the layout version is hashed),
// so a missing file is an error, not an empty set.
func readServers(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("bundle: %w", err)
	}
	var doc struct {
		MCPServers map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("bundle: %s: %w", filepath.Base(path), err)
	}
	if doc.MCPServers == nil {
		doc.MCPServers = map[string]any{}
	}
	return doc.MCPServers, nil
}
