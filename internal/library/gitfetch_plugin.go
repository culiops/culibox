package library

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path"
)

// ErrNotPlugin is what Marketplace answers for an address that is neither a
// plugin nor a marketplace: the caller then runs the skill check (Skills)
// unchanged.
var ErrNotPlugin = errors.New("library: this address holds no plugin and no marketplace")

const (
	pluginJSONPath = ".claude-plugin/plugin.json"
	marketPath     = ".claude-plugin/marketplace.json"
	// pluginJSONMax is the size of plugin.json (and of the other plugin JSON
	// files Task 3 reads).
	pluginJSONMax = 256 << 10
)

// MarketResult is what Marketplace read at an address. For a marketplace:
// Name, Plugins and Skills (how many skill folders the repository holds, for
// a row that offers the skill check). For a plugin: IsPlugin and PluginDir, the
// plugin's folder in the repository ("" for the top).
type MarketResult struct {
	Repo, Commit, Tag string
	Follows           Follows
	Name              string
	Plugins           []MarketPlugin
	Skills            int
	IsPlugin          bool
	PluginDir         string
}

// Marketplace fetches the repository a names, as Skills does, and says what it
// is: a plugin (the address names a folder with .claude-plugin/plugin.json, or
// names none and the top holds one and no marketplace), a marketplace (the top
// holds .claude-plugin/marketplace.json), or neither (ErrNotPlugin). It reads
// at most marketplace.json, as a blob, and never runs or follows anything in it.
func (f Fetcher) Marketplace(ctx context.Context, a Address) (MarketResult, error) {
	lim := f.Limits.withDefaults()
	ctx, cancel := context.WithTimeout(ctx, lim.FetchTime)
	defer cancel()
	r, end, err := f.begin(ctx, a, lim)
	if err != nil {
		return MarketResult{}, err
	}
	defer end()
	p, commit, err := r.fetchCommit(ctx, a)
	if err != nil {
		return MarketResult{}, err
	}
	tree, err := r.lsTree(ctx, commit)
	if err != nil {
		return MarketResult{}, err
	}
	res := MarketResult{Repo: repoAddress(a), Commit: commit, Tag: p.tag, Follows: p.follows}
	idx := indexTree(tree)
	if p.path != "" {
		if _, ok := idx[p.path+"/"+pluginJSONPath]; !ok {
			return MarketResult{}, ErrNotPlugin
		}
		res.IsPlugin, res.PluginDir = true, p.path
		return res, nil
	}
	if _, ok := idx[marketPath]; ok {
		name, plugins, err := r.readMarket(ctx, idx)
		if err != nil {
			return MarketResult{}, err
		}
		// Count the skill folders without the add limit: the row only says how
		// many there are, and a check of them applies its own limits.
		count := lim
		count.AddSkills = math.MaxInt32
		dirs, err := findSkillDirs(ctx, tree, "", count)
		if err != nil {
			return MarketResult{}, err
		}
		res.Name, res.Plugins, res.Skills = name, plugins, len(dirs)
		return res, nil
	}
	if _, ok := idx[pluginJSONPath]; ok {
		res.IsPlugin = true
		return res, nil
	}
	return MarketResult{}, ErrNotPlugin
}

// Plugin fetches the repository a names and stages one plugin folder, as
// Skills stages a skill, in Found.Dir/<name>/ (one FoundSkill holds the name
// and the folder). The plugin is the folder the address names when it holds
// .claude-plugin/plugin.json; else, when the address names none, the
// marketplace entry called name; else the top of a repository that holds a
// plugin.json and no marketplace. The plugin's name is the one in its
// plugin.json, which must be there and not empty (the agent loads a plugin from
// --plugin-dir only by it, #453) and must be a Library name; name may be "" for
// a plugin that is not chosen from a marketplace, else it must be that name.
//
// Refusals: no_plugin (none of that name), plugin_elsewhere (the marketplace
// keeps it in another repository; the text carries the address), unsafe_content
// (a refused shape, no plugin.json name, a name that plugin.json contradicts,
// or the reason the marketplace gives for the entry), too_large. Nothing is left behind on any
// failure.
func (f Fetcher) Plugin(ctx context.Context, a Address, name string) (found Found, err error) {
	lim := f.Limits.withDefaults()
	ctx, cancel := context.WithTimeout(ctx, lim.FetchTime)
	defer cancel()
	r, end, err := f.begin(ctx, a, lim)
	if err != nil {
		return Found{}, err
	}
	defer end()
	r.plugin = true
	p, commit, err := r.fetchCommit(ctx, a)
	if err != nil {
		return Found{}, err
	}
	tree, err := r.lsTree(ctx, commit)
	if err != nil {
		return Found{}, err
	}
	idx := indexTree(tree)

	dir, err := r.pluginFolder(ctx, idx, p, name)
	if err != nil {
		return Found{}, err
	}
	files := entriesUnder(tree, dir)
	if len(files) == 0 {
		return Found{}, noPlugin(name)
	}
	if reason := treeShape(dir, files); reason != "" {
		return Found{}, refuseUnsafe(reason)
	}
	var total int64
	for _, e := range files {
		total += e.size
		if e.size > lim.FileBytes {
			return Found{}, refuseTooLarge(lim.PluginFiles, lim.FileBytes)
		}
	}
	if int64(len(files)) > lim.PluginFiles || total > lim.PluginBytes {
		return Found{}, refuseTooLarge(lim.PluginFiles, lim.PluginBytes)
	}
	name, err = r.pluginName(ctx, idx, dir, name)
	if err != nil {
		return Found{}, err
	}

	staged, err := os.MkdirTemp(r.tmpRoot, "found-")
	if err != nil {
		return Found{}, err
	}
	defer func() {
		if err != nil {
			removeTemp(r.tr, staged)
		}
	}()
	if err := r.stage(ctx, staged, []skillDir{{dir: dir, name: name, files: files}}); err != nil {
		return Found{}, err
	}
	return Found{Repo: repoAddress(a), Commit: commit, Tag: p.tag, Follows: p.follows, Dir: staged,
		Skills: []FoundSkill{{Name: name, Path: dir}}}, nil
}

// indexTree maps each path of the tree to its entry.
func indexTree(tree []treeEntry) map[string]treeEntry {
	m := make(map[string]treeEntry, len(tree))
	for _, e := range tree {
		m[e.path] = e
	}
	return m
}

func noPlugin(name string) *Refusal {
	if n := cleanName(name); n != "" {
		return &Refusal{Code: "no_plugin", Text: fmt.Sprintf(NoPluginFormat, n)}
	}
	return &Refusal{Code: "no_plugin", Text: NoPluginAnyText}
}

// readBlob reads one blob of the tree, at most max bytes, which must be what
// the listing said.
func (r *fetchRun) readBlob(ctx context.Context, e treeEntry, max int64) ([]byte, error) {
	if e.size > max {
		return nil, errOverCap
	}
	var buf bytes.Buffer
	w := &limitWriter{w: &buf, max: max}
	if err := r.stream(ctx, w, "cat-file", "blob", e.oid); err != nil {
		return nil, fmt.Errorf("library: reading %s: %w", e.path, err)
	}
	if w.n != e.size {
		return nil, fmt.Errorf("library: %s holds %d bytes, its listing said %d", e.path, w.n, e.size)
	}
	return buf.Bytes(), nil
}

// readMarket reads and parses the marketplace file at the top of the tree. A
// file that is not a regular file, is over the limit, or cannot be read with
// certainty refuses the check.
func (r *fetchRun) readMarket(ctx context.Context, idx map[string]treeEntry) (string, []MarketPlugin, error) {
	e := idx[marketPath]
	if reason := modeReason(e.mode); reason != "" {
		return "", nil, refuseUnsafe(reason)
	}
	b, err := r.readBlob(ctx, e, r.lim.MarketBytes)
	if errors.Is(err, errOverCap) {
		return "", nil, &Refusal{Code: "too_large", Text: MarketTooLargeText}
	}
	if err != nil {
		return "", nil, err
	}
	name, plugins, err := ParseMarketplace(b)
	switch {
	case errors.Is(err, errMarketTooLarge):
		return "", nil, &Refusal{Code: "too_large", Text: MarketTooLargeText}
	case err != nil:
		return "", nil, refuseUnsafe(reasonPluginJSON)
	}
	return name, plugins, nil
}

// pluginFolder is the folder Plugin reads, in the order Marketplace uses.
func (r *fetchRun) pluginFolder(ctx context.Context, idx map[string]treeEntry, p refPick, name string) (string, error) {
	if p.path != "" {
		if _, ok := idx[p.path+"/"+pluginJSONPath]; !ok {
			return "", noPlugin(name)
		}
		return p.path, nil
	}
	if _, ok := idx[marketPath]; ok {
		if name == "" {
			return "", noPlugin(name)
		}
		_, plugins, err := r.readMarket(ctx, idx)
		if err != nil {
			return "", err
		}
		for _, mp := range plugins {
			if mp.Name != name {
				continue
			}
			switch {
			case mp.Reason == "":
				return mp.Dir, nil
			case mp.other:
				return "", &Refusal{Code: "plugin_elsewhere", Text: mp.Reason}
			default:
				return "", refuseUnsafe(mp.plain)
			}
		}
		return "", noPlugin(name)
	}
	if _, ok := idx[pluginJSONPath]; ok {
		return "", nil
	}
	return "", noPlugin(name)
}

// pluginName settles the plugin's name: the one in plugin.json, which must be
// there and not empty (the agent loads a plugin from --plugin-dir only by it,
// #453 review M3) and, when a name was asked for, be that name (P14). It must
// be a Library name.
func (r *fetchRun) pluginName(ctx context.Context, idx map[string]treeEntry, dir, name string) (string, error) {
	pj := path.Join(dir, pluginJSONPath)
	declared, has := "", false
	if e, ok := idx[pj]; ok {
		b, err := r.readBlob(ctx, e, pluginJSONMax)
		if errors.Is(err, errOverCap) {
			return "", refuseUnsafe(reasonPluginJSON)
		}
		if err != nil {
			return "", err
		}
		v, err := readStrictJSON(b, pluginJSONMax, jsonMaxDepth)
		m, isObj := v.(map[string]any)
		if err != nil || !isObj {
			return "", refuseUnsafe(reasonPluginJSON)
		}
		if n, present := m["name"]; present {
			s, isStr := n.(string)
			if !isStr {
				return "", refuseUnsafe(reasonPluginJSON)
			}
			declared, has = s, true
		}
	}
	switch {
	case !has || declared == "":
		return "", refuseUnsafe(reasonPluginNoName)
	case name != "" && declared != name:
		return "", refuseUnsafe(reasonPluginMismatch)
	}
	name = declared
	if !pluginNameOK(name) {
		return "", refuseUnsafe(reasonPluginName)
	}
	return name, nil
}
