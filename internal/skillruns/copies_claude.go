package skillruns

// The mark of a copy. A Library copy and a plugin of a marketplace lie outside
// the folder a box works in, so what lies where says nothing of them: they are
// judged by where they were made from, as the Library's store and Claude
// Code's own records say (measured 2026-12-28: <agent folder>/plugins holds
// known_marketplaces.json and cache/<market>/<plugin>/<version>). A source on
// GitHub or another remote is no box's. A source that is not known, or cannot
// be read, is taken as one a box wrote, but where no box ever worked.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/culiops/culibox/internal/bundle"
)

const (
	claudePluginCache   = "/plugins/cache/"
	claudeMarketRecord  = "known_marketplaces.json"
	claudeMarketList    = "marketplace.json"
	claudeMarketListDir = ".claude-plugin"
	// maxMarketBytes is the longest of those two files read.
	maxMarketBytes = 1 << 20
)

// marketSource is where a marketplace, or a plugin it lists, comes from.
type marketSource struct {
	Source string `json:"source"`
	Path   string `json:"path"`
	URL    string `json:"url"`
}

// claudeCopyMarked says whether the plugin's or the Library's skill, loaded from
// loadedFrom, was copied from what a box can write. A plugin that is loaded
// where it lies is no copy: its file is judged as it is.
func (r *reading) claudeCopyMarked(plugin, skill, loadedFrom string) bool {
	layout, ok := bundle.LayoutFor(claudeAgent)
	dir := filepath.Clean(loadedFrom)
	switch {
	case ok && plugin == layout.LibrarySkillsPlugin:
		return r.claudeLibraryMarked(false, skill, "")
	case strings.Contains(dir, claudePluginCache):
		return r.claudeCacheMarked(dir)
	case under(dir, r.c.DataDir) || under(resolved(dir), r.data): // CuliBox's own copy: a Library plugin
		rel := filepath.Join("skills", skill)
		if _, after, found := strings.Cut(dir, "/plugins/"+plugin+"/"); found {
			rel = after
		}
		return r.claudeLibraryMarked(true, plugin, rel)
	}
	return false
}

// claudeLibraryMarked is the mark of the Library's entry name. rel is the
// skill's folder within a plugin, "" for a skill.
func (r *reading) claudeLibraryMarked(plugin bool, name, rel string) bool {
	from, known := "", false
	if r.c.LibrarySource != nil {
		from, known = r.c.LibrarySource(plugin, name)
	}
	switch rest, home := strings.CutPrefix(from, "~/"); {
	case !known:
		return !r.neverBoxed
	case from == "":
		return false
	case home:
		from = filepath.Join(r.c.Home, rest)
	case !filepath.IsAbs(from):
		return !r.neverBoxed
	}
	dir := filepath.Join(from, rel)
	file := filepath.Join(dir, claudeSkillFile)
	if !plugin || !strings.Contains(dir, claudePluginCache) {
		return r.sourceMarked(file)
	}
	// Copied from the agent's cache: an update takes the old version away, so it
	// is the marketplace that counts, and the file only while it is there.
	if _, err := os.Lstat(file); !absent(err) && r.sourceMarked(file) {
		return true
	}
	return r.claudeCacheMarked(dir)
}

// claudeCacheMarked is the mark of the marketplace that the skill's folder dir,
// in an agent's plugin cache, was installed from.
func (r *reading) claudeCacheMarked(dir string) bool {
	i := strings.LastIndex(dir, claudePluginCache)
	parts := strings.Split(dir[i+len(claudePluginCache):], "/") // <market>/<plugin>/<version>/<in the plugin>
	if len(parts) < 4 {
		return !r.neverBoxed
	}
	var markets map[string]struct {
		Source marketSource `json:"source"`
	}
	if marked, ok := r.claudeRecord(filepath.Join(dir[:i], "plugins", claudeMarketRecord), &markets); !ok {
		return marked
	}
	from := markets[parts[0]].Source
	root, list := "", ""
	switch kind := from.Source; {
	case kind == "github" || kind == "npm":
		return false
	case (kind == "git" || kind == "url") && remoteAddress(from.URL):
		return false
	case kind == "directory" || kind == "git":
		root = localAddress(from.Path + from.URL)
		list = filepath.Join(root, claudeMarketListDir, claudeMarketList)
	case kind == "file" || kind == "url":
		list = localAddress(from.Path + from.URL)
		if root = filepath.Dir(list); filepath.Base(root) == claudeMarketListDir {
			root = filepath.Dir(root)
		}
	}
	if !filepath.IsAbs(root) || !filepath.IsAbs(list) {
		return !r.neverBoxed
	}
	return r.claudeListedMarked(root, list, parts[1], filepath.Join(parts[3:]...))
}

// claudeListedMarked is the mark of the plugin that the local marketplace's
// list names, rel being the skill's folder within it.
func (r *reading) claudeListedMarked(root, list, plugin, rel string) bool {
	var doc struct {
		Metadata struct {
			PluginRoot string `json:"pluginRoot"`
		} `json:"metadata"`
		Plugins []struct {
			Name   string          `json:"name"`
			Source json.RawMessage `json:"source"`
		} `json:"plugins"`
	}
	if marked, ok := r.claudeRecord(list, &doc); !ok {
		return marked
	}
	for _, p := range doc.Plugins {
		if p.Name != plugin {
			continue
		}
		var in string
		if json.Unmarshal(p.Source, &in) == nil && in != "" {
			dir := filepath.Join(root, doc.Metadata.PluginRoot, in)
			if _, err := os.Stat(dir); err != nil {
				dir = filepath.Join(root, in)
			}
			return r.sourceMarked(filepath.Join(dir, rel, claudeSkillFile))
		}
		var from marketSource
		if json.Unmarshal(p.Source, &from) != nil {
			break
		}
		switch from.Source {
		case "github", "npm", "pip":
			return false
		case "url", "git", "git-subdir":
			// "owner/repo" alone is GitHub's short form; "./kit" and "../kit" are folders.
			owner, _, _ := strings.Cut(from.URL, "/")
			short := strings.Count(from.URL, "/") == 1 && owner != "." && owner != ".."
			if remoteAddress(from.URL) || short && !filepath.IsAbs(localAddress(from.URL)) {
				return false
			}
			if dir := localAddress(from.URL); filepath.IsAbs(dir) {
				return r.sourceMarked(filepath.Join(dir, from.Path, rel, claudeSkillFile))
			}
		}
		break
	}
	return !r.neverBoxed
}

// claudeRecord reads one of the agent's json files into v. ok is false when the
// copy's mark is told already: the file is a box's to write, or not to be read.
func (r *reading) claudeRecord(file string, v any) (marked, ok bool) {
	real, err := filepath.EvalSymlinks(file)
	if err != nil {
		return !r.neverBoxed, false
	}
	if r.sourceMarked(file) {
		return true, false
	}
	b, read := r.readReal(real, maxMarketBytes)
	if !read || json.Unmarshal(b, v) != nil {
		return !r.neverBoxed, false
	}
	return false, true
}

// sourceMarked is the mark of the file a copy was made from, by the rule of a
// file that is read: see boxTurn and boxMayWrite.
func (r *reading) sourceMarked(file string) bool {
	file = filepath.Clean(file)
	real, err := filepath.EvalSymlinks(file)
	if err != nil {
		return !r.neverBoxed
	}
	turned, ok := r.boxTurn(file, real)
	return !ok || turned || r.boxMayWrite(real)
}

// remoteAddress reports an address of another machine, scp's form included.
func remoteAddress(s string) bool {
	for _, scheme := range []string{"https://", "http://", "ssh://", "git://"} {
		if strings.HasPrefix(s, scheme) {
			return true
		}
	}
	host, _, found := strings.Cut(s, ":")
	return found && strings.Contains(host, "@") && !strings.Contains(host, "/")
}

// localAddress is a path of this machine as an address may spell it.
func localAddress(s string) string { return strings.TrimPrefix(s, "file://") }
