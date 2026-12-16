package library

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode"

	"github.com/culiops/culibox/internal/bundle"
)

// The words of a marketplace row and of the refusals made from one. P8, P9,
// P12 and P13 are Go words (controller ruling 8): the row's reason is the full
// sentence, and JS shows it as it is. Each plain reason is the lower-case form
// UnsafeFormat takes ("CuliBox did not add this: <reason>."); the sentence is
// made from it, so the two never differ. All are [Q6]: drafts of the plan's
// Words table, waiting on the founder.
const (
	// P9: the marketplace entry defines parts of the plugin.
	reasonMarketParts = "its marketplace adds parts to it that CuliBox does not copy yet"
	// P12: the name is not a Library name.
	reasonPluginName = "its name is not one CuliBox can use"
	// P13: the source is a form CuliBox does not read.
	reasonPluginSource = "CuliBox cannot read where this plugin is kept"
	// P14: plugin.json names another plugin than the one asked for.
	reasonPluginMismatch = "its plugin.json names another plugin"

	// P8 (the short form, and the long one that takes an address).
	PluginElsewhereText          = "It lives in another repository."
	PluginElsewhereAddressFormat = "It lives in another repository. To add it, use this address: %s"
	// NoPluginFormat is P19 and takes the plugin's name.
	NoPluginFormat = "There is no plugin named %s in this repository."
	// NoPluginAnyText is P38: the refusal when the name is empty or not one
	// that can be shown.
	NoPluginAnyText = "There is no plugin with that name in this repository."
	// MarketTooLargeText is for a marketplace file over its size limit or one
	// that lists more than MaxMarketPlugins. It is not in the Words table.
	MarketTooLargeText = "This marketplace is too large to read."
)

// Sentences of a marketplace row (P9, P12, P13).
var (
	PluginPartsText      = sentence(reasonMarketParts)
	PluginBadNameText    = sentence(reasonPluginName)
	PluginUnreadableText = sentence(reasonPluginSource)
)

func sentence(reason string) string { return strings.ToUpper(reason[:1]) + reason[1:] + "." }

const (
	// MaxMarketPlugins is how many plugins one marketplace may list.
	MaxMarketPlugins = 500
	// marketMaxBytes is the size of marketplace.json (1 MiB; DefaultLimits.MarketBytes takes it from here, so there is one value); jsonMaxDepth is the
	// nesting of any plugin JSON.
	marketMaxBytes = 1 << 20
	jsonMaxDepth   = 32
)

// MarketPlugin is one plugin a marketplace lists. Reason is "" when the plugin
// can be added from this repository, else the row's sentence (P8, P9, P12 or
// P13). Dir is its folder in the repository ("" for the top, and only when the
// source was a path inside the repository: see local). Elsewhere is the address
// of the repository it lives in, shown and never followed.
type MarketPlugin struct {
	Name, Description, Dir, Reason, Elsewhere string

	local bool   // the source was a folder of this repository
	other bool   // the source is another repository (P8)
	plain string // Reason as UnsafeFormat takes it
}

var errMarketTooLarge = errors.New("library: a marketplace lists too many plugins")

// repoPartRE is one part of a github "owner/name".
var repoPartRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

// parts that add to a plugin what its own folder does not hold; any of them in
// the marketplace entry is P9 (compared without regard to case).
var marketPartKeys = []string{"commands", "agents", "skills", "hooks", "mcpServers", "lspServers", "outputStyles"}

// ParseMarketplace reads a marketplace.json as data and lists its plugins. err
// is errPluginJSON when the file cannot be read with certainty, or
// errMarketTooLarge past MaxMarketPlugins. name is the marketplace's own name
// ("" when it has none). It makes no request and reads no other file.
func ParseMarketplace(b []byte) (name string, plugins []MarketPlugin, err error) {
	v, err := readStrictJSON(b, marketMaxBytes, jsonMaxDepth)
	if err != nil {
		return "", nil, err
	}
	doc, ok := v.(map[string]any)
	if !ok {
		return "", nil, errPluginJSON
	}
	if n, has := doc["name"]; has {
		if name, ok = n.(string); !ok {
			return "", nil, errPluginJSON
		}
		name = cleanText(name, 100)
	}
	list, ok := doc["plugins"].([]any)
	if !ok {
		return "", nil, errPluginJSON
	}
	if len(list) > MaxMarketPlugins {
		return "", nil, errMarketTooLarge
	}
	raw := make([]string, len(list)) // the names as written, for the clash check
	for i, it := range list {
		m, ok := it.(map[string]any)
		if !ok {
			return "", nil, errPluginJSON
		}
		s, ok := m["name"].(string)
		if !ok {
			s = ""
		}
		raw[i] = s
		plugins = append(plugins, marketEntry(s, m))
	}
	markClashes(plugins, raw)
	return name, plugins, nil
}

// marketEntry makes the row of one listed plugin. The first reason that
// applies wins: the name (P12), a source CuliBox does not read (P13), another
// repository (P8), parts the marketplace adds (P9).
func marketEntry(name string, m map[string]any) MarketPlugin {
	p := MarketPlugin{Name: cleanName(name)}
	if d, ok := m["description"].(string); ok {
		p.Description = cleanText(d, 200)
	}
	src := classifySource(m["source"])
	p.Dir, p.local, p.other = src.dir, src.kind == srcLocal, src.kind == srcRemote
	switch {
	case !pluginNameOK(name):
		p.setReason(reasonPluginName)
	case src.kind == srcBad:
		p.setReason(reasonPluginSource)
	case src.kind == srcRemote:
		p.Elsewhere = src.address
		p.Reason = PluginElsewhereText
		if src.address != "" {
			p.Reason = fmt.Sprintf(PluginElsewhereAddressFormat, src.address)
		}
		p.plain = strings.TrimSuffix(p.Reason, ".")
	case definesParts(m):
		p.setReason(reasonMarketParts)
	}
	return p
}

// pluginNameOK reports whether a plugin can take name in the Library: a
// Library name that is not the plugin a session's Library skills come in
// (bundle.ReservedPluginName, #453).
func pluginNameOK(name string) bool { return ValidName(name) && !bundle.ReservedPluginName(name) }

func (p *MarketPlugin) setReason(plain string) {
	p.plain, p.Reason = plain, sentence(plain)
}

// definesParts is a marketplace entry that adds to the plugin's own folder:
// "strict": false (or a strict that is not the plain true), or any key that
// names a part, in any letter case.
func definesParts(m map[string]any) bool {
	if s, has := m["strict"]; has && s != true {
		return true
	}
	for k := range m {
		for _, part := range marketPartKeys {
			if strings.EqualFold(k, part) {
				return true
			}
		}
	}
	return false
}

// markClashes gives P13 to every plugin that shares a folder or a name (equal
// after lowercasing) with another, and to a plugin that is the repository's
// top while another lives in a folder (it would hold the other's files too).
func markClashes(ps []MarketPlugin, raw []string) {
	bad := make([]bool, len(ps))
	dirs, names := map[string][]int{}, map[string][]int{}
	root, folders := -1, false
	for i, p := range ps {
		if p.local {
			dirs[p.Dir] = append(dirs[p.Dir], i)
			if p.Dir == "" {
				root = i
			} else {
				folders = true
			}
		}
		if raw[i] != "" {
			k := strings.ToLower(raw[i])
			names[k] = append(names[k], i)
		}
	}
	for _, group := range []map[string][]int{dirs, names} {
		for _, idx := range group {
			if len(idx) > 1 {
				for _, i := range idx {
					bad[i] = true
				}
			}
		}
	}
	if root >= 0 && folders {
		bad[root] = true
	}
	for i := range ps {
		if bad[i] {
			ps[i].setReason(reasonPluginSource)
			ps[i].Elsewhere, ps[i].other = "", false
		}
	}
}

type srcKind int

const (
	srcBad srcKind = iota
	srcLocal
	srcRemote
)

type source struct {
	kind    srcKind
	dir     string // srcLocal: the folder, "" for the top
	address string // srcRemote: where it lives, or ""
}

// classifySource reads one entry's "source". A path inside the repository is a
// string that starts "./" (or is "." or "./", the top) whose remainder passes
// pathShape as written, so no "..", ".", empty or backslash part is ever
// cleaned away. A source object of the github, url or git-subdir kind is
// another repository. Anything else is not read.
func classifySource(v any) source {
	switch s := v.(type) {
	case string:
		if s == "." || s == "./" {
			return source{kind: srcLocal}
		}
		// Only a "./relative/path" source is read. A bare name ("formatter")
		// resolves under metadata.pluginRoot in the agent's own reader; it is
		// P13 here whether or not pluginRoot is set, and pluginRoot never moves
		// a "./x" source (schema text of agent 2.1.325, measured by the controller).
		rel, ok := strings.CutPrefix(s, "./")
		if !ok || pathShape(rel) != "" || path.Clean(rel) != rel {
			return source{}
		}
		return source{kind: srcLocal, dir: rel}
	case map[string]any:
		kind, _ := s["source"].(string)
		switch kind {
		case "github", "url", "git-subdir":
			return source{kind: srcRemote, address: elsewhereAddress(kind, s)}
		}
	}
	return source{}
}

// elsewhereAddress is the https address the user can paste to add a plugin that
// lives in another repository ("" when there is none that the fetch accepts).
// It is built only from a validated github "owner/name" or from a "url" that
// ParseAddress accepts; with a folder it is a github.com browse address on a
// ref that is a branch name (a commit id is refused by the fetch on purpose,
// and "HEAD" is no branch). Every address is read back through ParseAddress and
// must give the same repository, ref and folder, or there is none. It is shown,
// never fetched.
func elsewhereAddress(kind string, m map[string]any) string {
	var repo string
	if kind == "github" {
		s, _ := m["repo"].(string)
		owner, name, ok := strings.Cut(s, "/")
		if !ok || !repoPartOK(owner) || !repoPartOK(name) {
			return ""
		}
		repo = "https://github.com/" + owner + "/" + name
	} else {
		repo, _ = m["url"].(string)
	}
	a, err := ParseAddress(repo)
	if err != nil || a.Browse || a.Repo == "https://"+a.Host {
		return ""
	}
	base := a.Repo
	pv, hasPath := m["path"]
	if !hasPath {
		if kind == "git-subdir" {
			return ""
		}
		return base
	}
	folder, _ := pv.(string)
	ref, _ := m["ref"].(string)
	if a.Host != "github.com" || !isRepoPath(a.Host, base) || folder == "" || pathShape(folder) != "" ||
		ref == "" || !validRef("refs/heads/"+ref, "refs/heads/") || !browsableRef(ref) {
		return ""
	}
	addr := base + "/tree/" + ref + "/" + folder
	b, err := ParseAddress(addr)
	if err != nil || !b.Browse || b.Repo != base || b.Remainder() != ref+"/"+folder {
		return ""
	}
	return addr
}

// browsableRef is a ref the fetch can find as a branch name in a browse address
// (ruling 7): not "HEAD" (no refs/heads/HEAD), not a full ref name (it would be
// looked up as refs/heads/refs/...), and not a commit id in its first part
// (browseRef refuses that on purpose, reasonCommit).
func browsableRef(ref string) bool {
	first, _, _ := strings.Cut(ref, "/")
	return ref != "HEAD" && first != "refs" && !commitLikeRE.MatchString(first)
}

func repoPartOK(s string) bool { return repoPartRE.MatchString(s) && s != "." && s != ".." }

// cleanName is a plugin name as a row shows it: the name when it is printable
// ASCII and short, else "" (a name that is not one CuliBox can use is never
// echoed with a character that could hide or reorder text).
func cleanName(s string) string {
	if len(s) > 100 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		if s[i] < ' ' || s[i] >= 0x7f {
			return ""
		}
	}
	return s
}

// cleanText is s with control and format characters (the bidi overrides among
// them) removed, cut to at most max bytes on a character boundary.
func cleanText(s string, max int) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar {
			continue
		}
		if b.Len()+len(string(r)) > max {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}
