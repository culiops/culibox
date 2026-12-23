package library

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

// kindMarketplace is the kind of a check answer that lists a marketplace's
// plugins. It is on the wire only: nothing is staged or stored under it.
const kindMarketplace Kind = "marketplace"

// TooManyHooksText is for a plugin that declares more hooks or servers than
// the Library keeps (code too_large). It is not in the Words table.
const TooManyHooksText = "This plugin declares more hooks or servers than CuliBox can show."

// pluginDescriptionMax is the most bytes of a plugin's description that are
// kept. It is shown as text and never put in a prompt.
const pluginDescriptionMax = 200

// CheckRequest is what a check asks for. Plugin names one plugin of a
// marketplace; Skills asks for the skill check of a repository that holds a
// plugin or a marketplace too.
type CheckRequest struct {
	Address, Plugin string
	Skills          bool
	// Fingerprint is of a download: the fingerprint itself, or the address of the
	// publisher's list of them. Actor is who asks, for the audit rows of its check.
	Fingerprint, Actor string
}

// stagedPlugin is the plugin of a staged check; its files are in
// staging/<id>/<name>.
type stagedPlugin struct {
	name, path, description string
	inv                     Inventory
}

// MarketRow is one plugin of a marketplace answer. Address is where a plugin
// that lives in another repository can be added from, when there is one.
type MarketRow struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	OK          bool   `json:"ok"`
	Reason      string `json:"reason,omitempty"`
	Address     string `json:"address,omitempty"`
	Taken       bool   `json:"taken"`
}

// CheckPlugin is the plugin of a plugin check result.
type CheckPlugin struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Files       int            `json:"files"`
	Lines       int            `json:"lines"`
	Skills      []CheckPart    `json:"skills"`
	Commands    []CheckPart    `json:"commands"`
	Agents      []CheckPart    `json:"agents"`
	Hooks       []CheckHook    `json:"hooks"`
	MCP         []CheckServer  `json:"mcp"`
	LSP         []CheckLSP     `json:"lsp"`
	Programs    []CheckProgram `json:"programs"`
	Scripts     []string       `json:"scripts"`
	Extra       []string       `json:"extra"`
	Asks        []string       `json:"asks"`
	Runs        bool           `json:"runs"`
	Approves    bool           `json:"approves"`
	// Manifest is true when the plugin has a .claude-plugin/plugin.json: the
	// file is optional, and a View of it is offered only when it is there.
	Manifest bool `json:"manifest"`
	Taken    bool `json:"taken"`
}

// CheckPart is a skill, command or agent of a plugin.
type CheckPart struct {
	Name  string   `json:"name"`
	Path  string   `json:"path"`
	Extra []string `json:"extra"`
}

// CheckHook is one hook of a plugin.
type CheckHook struct {
	Event    string `json:"event"`
	Matcher  string `json:"matcher,omitempty"`
	Type     string `json:"type"`
	Command  string `json:"command,omitempty"`
	Path     string `json:"path"`
	Approves bool   `json:"approves"`
}

// CheckServer is one MCP server of a plugin; LeftOut is why it cannot load.
type CheckServer struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Host    string `json:"host,omitempty"`
	Command string `json:"command,omitempty"`
	LeftOut string `json:"left_out,omitempty"`
}

// CheckLSP is one language server of a plugin.
type CheckLSP struct {
	Name    string `json:"name"`
	Command string `json:"command"`
}

// CheckProgram is a program a plugin ships or names that is not a hook or a
// server (a monitor, a bin file, a workflow).
type CheckProgram struct {
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	Command string `json:"command,omitempty"`
}

// stageGit is the check of a repository: with no skills asked for, the
// repository may be a plugin or a marketplace (the plugin fetch, or the
// marketplace answer); anything else is the skill check of slice 1a, unchanged.
// A marketplace answer stages nothing: it returns the result and no check.
func (s *Service) stageGit(ctx context.Context, a Address, c *check, r CheckRequest) (*CheckResult, error) {
	if !r.Skills {
		if r.Plugin != "" {
			return nil, s.stagePlugin(ctx, a, c, r.Plugin)
		}
		m, err := s.market(ctx, a)
		switch {
		case err == nil && m.IsPlugin:
			return nil, s.stagePlugin(ctx, a, c, "")
		case err == nil:
			res := s.marketResult(m)
			return &res, nil
		case !errors.Is(err, ErrNotPlugin):
			return nil, failure(ctx, err)
		}
	}
	return nil, s.stageSkills(ctx, a, c)
}

// marketResult is the answer for a marketplace: its plugins, each with its
// reason when it cannot be added from this repository and whether the Library
// has it already.
func (s *Service) marketResult(m MarketResult) CheckResult {
	r := CheckResult{Kind: kindMarketplace, Marketplace: m.Name, SkillCount: m.Skills, Plugins: []MarketRow{}}
	r.Where = strings.TrimPrefix(m.Repo, "https://")
	if len(m.Commit) >= 7 {
		r.Where += " · " + m.Commit[:7]
	}
	for _, p := range m.Plugins {
		row := MarketRow{Name: p.Name, Description: p.Description, OK: p.Reason == "", Reason: p.Reason, Address: p.Elsewhere}
		_, row.Taken = s.st.Get(KindPlugin, p.Name)
		r.Plugins = append(r.Plugins, row)
	}
	return r
}

// stagePlugin fetches one plugin, reads its inventory and moves the fetched
// folder to staging/<id>. Nothing is left behind on a failure.
func (s *Service) stagePlugin(ctx context.Context, a Address, c *check, name string) error {
	found, err := s.plugin(ctx, a, name)
	if err != nil {
		return failure(ctx, err)
	}
	rel, ok := s.relInLibrary(found.Dir)
	if !ok {
		return errNotFound()
	}
	if len(found.Skills) != 1 {
		s.removeRel(rel)
		return errNotFound()
	}
	fp := found.Skills[0]
	dir := filepath.Join(found.Dir, fp.Name)
	inv, err := BuildPluginInventory(dir)
	if err != nil {
		s.removeRel(rel)
		return pluginInventoryRefusal(err)
	}
	desc, err := pluginDescription(dir)
	if err != nil {
		s.removeRel(rel)
		return refuseUnsafe(reasonPluginJSON)
	}
	if err := s.moveToStaging(rel, c.id); err != nil {
		s.removeRel(rel)
		return errNotFound()
	}
	c.repo, c.commit, c.tag, c.follows = found.Repo, found.Commit, found.Tag, found.Follows
	c.kind = KindPlugin
	c.plugin = &stagedPlugin{name: fp.Name, path: fp.Path, description: desc, inv: inv}
	return nil
}

// pluginInventoryRefusal is the refusal for a staged plugin folder
// BuildPluginInventory could not list.
func pluginInventoryRefusal(err error) *Refusal {
	if errors.Is(err, errPluginTooMany) {
		return &Refusal{Code: "too_large", Text: TooManyHooksText}
	}
	if reason, ok := pluginRefusalReason(err); ok {
		return refuseUnsafe(reason)
	}
	return refuseUnsafe(reasonOddFile)
}

// stagedManifestNameErr is manifestNameErr for the staged plugin folder dir.
func stagedManifestNameErr(dir, name string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return refuseUnsafe(reasonPluginJSON)
	}
	defer root.Close()
	return manifestNameErr(root, name)
}

// pluginDescription is the description in plugin.json, cleaned and cut to
// pluginDescriptionMax bytes; "" when there is none.
func pluginDescription(dir string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	man, err := readPluginManifest(root)
	if err != nil {
		return "", err
	}
	d, _ := man["description"].(string)
	return cleanText(d, pluginDescriptionMax), nil
}

// pluginView is the plugin of a check result.
func (s *Service) pluginView(p *stagedPlugin) *CheckPlugin {
	v := &CheckPlugin{Name: p.name, Description: p.description, Files: len(p.inv.Files), Lines: p.inv.Lines,
		Skills: []CheckPart{}, Commands: []CheckPart{}, Agents: []CheckPart{}, Hooks: []CheckHook{},
		MCP: []CheckServer{}, LSP: []CheckLSP{}, Programs: []CheckProgram{},
		Scripts: slices.Clone(p.inv.Scripts), Extra: []string{}, Asks: []string{},
		Approves: Approves(&p.inv), Manifest: p.inv.HasPluginManifest()}
	if v.Scripts == nil {
		v.Scripts = []string{}
	}
	_, v.Taken = s.st.Get(KindPlugin, p.name)
	parts := p.inv.Plugin
	if parts == nil {
		return v
	}
	v.Runs = parts.Runs(p.inv)
	conv := func(rs []PartRec) []CheckPart {
		out := []CheckPart{}
		for _, r := range rs {
			out = append(out, CheckPart{Name: r.Name, Path: r.Path, Extra: append([]string{}, r.Extra...)})
		}
		return out
	}
	v.Skills, v.Commands, v.Agents = conv(parts.Skills), conv(parts.Commands), conv(parts.Agents)
	for _, h := range parts.Hooks {
		v.Hooks = append(v.Hooks, CheckHook{Event: h.Event, Matcher: h.Matcher, Type: h.Type, Command: h.Command, Path: h.Path, Approves: h.Approves})
	}
	for _, m := range parts.MCP {
		v.MCP = append(v.MCP, CheckServer{Name: m.Name, Type: m.Type, Host: m.Host, Command: m.Command, LeftOut: m.LeftOut})
	}
	for _, l := range parts.LSP {
		v.LSP = append(v.LSP, CheckLSP{Name: l.Name, Command: l.Command})
	}
	for _, g := range parts.Programs {
		v.Programs = append(v.Programs, CheckProgram{Kind: g.Kind, Path: g.Path, Command: g.Command})
	}
	v.Extra = append(v.Extra, parts.Other...)
	v.Asks = append(v.Asks, parts.Asks...)
	return v
}

// addPlugin adds the plugin of a plugin check: the staged folder moves into
// the store as it was shown. The pick must name the plugin of the check.
// s.mu is held.
func (s *Service) addPlugin(c *check, p AddPick, actor string) ([]Entry, error) {
	sp := c.plugin
	if p.Plugin != sp.name {
		return nil, noPlugin(p.Plugin)
	}
	if _, ok := s.st.Get(KindPlugin, sp.name); ok {
		return nil, refuseTaken(sp.name)
	}
	have := 0
	for _, e := range s.st.List() {
		if e.Kind == KindPlugin && e.Origin == OriginAdded {
			have++
		}
	}
	if have+1 > maxPerKind(KindPlugin) {
		return nil, refuseTooMany(KindPlugin)
	}
	// What moves into the store is what the user was shown: a staged folder
	// whose listing changed since the check is refused.
	staged := filepath.Join(s.libDir, stagingDir, c.id, sp.name)
	inv, err := BuildPluginInventory(staged)
	if err != nil || !reflect.DeepEqual(inv, sp.inv) {
		s.dropLocked(c)
		return nil, ErrCheckExpired
	}
	// The name the agent will give it is the plugin.json one: it must be the
	// entry's, and never the skills plugin's (#453). A check that fails this
	// cannot pass by choosing again, so it goes.
	if err := stagedManifestNameErr(staged, sp.name); err != nil {
		s.dropLocked(c)
		return nil, err
	}
	e := Entry{Name: sp.name, Kind: KindPlugin, Origin: OriginAdded, Description: sp.description,
		Source:  Source{Type: "git", Repo: c.repo, Path: sp.path},
		Version: Version{Commit: c.commit, Tag: c.tag, Inventory: &inv}}
	if c.follows.Kind != "" {
		f := c.follows
		e.Source.Follows = &f
	}
	if c.from != nil {
		e.Source = Source{Type: SourceHost, Path: sp.path}
		e.Version = Version{Commit: HostDigest(inv), Inventory: &inv}
	}
	if err := s.st.Add(e, staged, actor); err != nil {
		return nil, storeErr(KindPlugin, sp.name, err)
	}
	s.dropLocked(c)
	got, _ := s.st.Get(KindPlugin, sp.name)
	return []Entry{got}, nil
}
