package library

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"sort"
	"syscall"
	"time"
)

// NotCarriedFile is the record, inside the Library folder, of what an
// inheriting account's boxes got from this machine's own setup before Library
// slice 2 and no longer get: the names of the host's skills, MCP servers and
// plugins the bundle carried, and the accounts that inherited them. It is
// written once, at the first start of a build with the trimmed bundle, and
// never rewritten. Names only, 0600, host-only: no box mounts the Library
// folder itself (the session folders live elsewhere).
const NotCarriedFile = "not-carried.json"

// NotCarried is the record's shape. Each list is sorted and holds names as
// "Add from this machine" lists them (a skill by its SKILL.md header name,
// else its folder; a plugin by the part of its installed key before '@'; a
// server by its key).
type NotCarried struct {
	Accounts []string `json:"accounts"`
	Skills   []string `json:"skills"`
	// SkillFolders is, for a recorded skill whose name (its SKILL.md header
	// name) is not its folder's, that folder name: a skill that can no longer
	// be ticked is listed by its folder name, and still matches.
	SkillFolders map[string]string `json:"skill_folders,omitempty"`
	// SkillsFolderRefused: the skills folder as a whole was refused at the
	// record (HostSetup.SkillsRefused), so no skill name could be read, while
	// the bundle before the trim may have carried them.
	SkillsFolderRefused bool     `json:"skills_folder_refused,omitempty"`
	MCP                 []string `json:"mcp"`
	// MCPFileRefused and PluginsListRefused are the same note for the MCP
	// file and the installed plugins list: there at the record but not
	// readable, so no name of that kind could be recorded.
	MCPFileRefused     bool      `json:"mcp_file_refused,omitempty"`
	Plugins            []string  `json:"plugins"`
	PluginsListRefused bool      `json:"plugins_list_refused,omitempty"`
	At                 time.Time `json:"at"`
}

// NotCarriedCounts is, per kind, how many recorded items an account's New
// session still names: on this machine and not in the Library. Skills, MCP
// and Plugins count the ones "Add from this machine" can tick (Q6); the
// *Blocked counts are the ones it lists with a reason they cannot be added
// (RW1), or does not list because their whole folder is refused (RW7: the
// skills folder), so none of them leaves New session without a word.
type NotCarriedCounts struct {
	Skills         int `json:"skills"`
	MCP            int `json:"mcp"`
	Plugins        int `json:"plugins"`
	SkillsBlocked  int `json:"skills_blocked"`
	MCPBlocked     int `json:"mcp_blocked"`
	PluginsBlocked int `json:"plugins_blocked"`
}

// RecordNotCarried writes NotCarriedFile once: accounts are the accounts whose
// tick was on at this start (the default account as "default"), and the names
// are what the bundle carried into their boxes, read from this machine's
// setup now (every listed skill, every server the bundle's MCP rules kept,
// every installed plugin). With no inheriting account nothing was carried, and
// the record names nothing. wrote is false when a record is already there
// (or anything else is at its name: it is never followed or replaced).
// ErrNotFound when no host setup is wired.
func (s *Service) RecordNotCarried(accounts []string) (wrote bool, err error) {
	root, err := os.OpenRoot(s.libDir)
	if err != nil {
		return false, err
	}
	defer root.Close()
	if _, err := root.Lstat(NotCarriedFile); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	set, ok := s.hostSetup()
	if !ok {
		return false, ErrNotFound
	}
	rec := NotCarried{Accounts: sortedUnique(accounts), Skills: []string{}, MCP: []string{}, Plugins: []string{}, At: s.now().UTC()}
	if len(rec.Accounts) > 0 {
		// A refused skills folder lists no skill, but the bundle before the
		// trim followed a link out of the home, so its skills may have been
		// carried: the record says so instead of naming them.
		rec.SkillsFolderRefused = set.SkillsRefused != ""
		for _, r := range s.hostSkillRows(set) {
			rec.Skills = append(rec.Skills, r.row.Name)
			if f := hostDisplayName(r.folder); f != r.row.Name {
				if rec.SkillFolders == nil {
					rec.SkillFolders = map[string]string{}
				}
				if _, dup := rec.SkillFolders[r.row.Name]; !dup {
					rec.SkillFolders[r.row.Name] = f
				}
			}
		}
		for _, m := range set.MCP {
			if m.Reason == "" {
				rec.MCP = append(rec.MCP, hostDisplayName(m.Name))
			}
		}
		for _, p := range set.Plugins {
			rec.Plugins = append(rec.Plugins, hostDisplayName(p.Name))
		}
		// The same for the MCP file and the plugins list: unreadable here,
		// so no name of the kind was recorded.
		rec.MCPFileRefused = set.MCPRefused != ""
		rec.PluginsListRefused = set.PluginsRefused != ""
	}
	rec.Skills, rec.MCP, rec.Plugins = sortedUnique(rec.Skills), sortedUnique(rec.MCP), sortedUnique(rec.Plugins)
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return false, err
	}
	return writeOnce(root, NotCarriedFile, b)
}

// writeOnce makes name (relative to root) hold b, 0600, only if nothing is at
// name: written in full to a temp file first, then hard-linked into place, so
// the name never shows a part-written file and an existing one is never
// replaced (link fails on an existing name).
func writeOnce(root *os.Root, name string, b []byte) (bool, error) {
	tmp := name + ".tmp"
	_ = root.Remove(tmp) // a leftover of a start that died mid-write
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false, err
	}
	defer root.Remove(tmp)
	if _, err := f.Write(b); err != nil {
		f.Close()
		return false, err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return false, err
	}
	if err := f.Close(); err != nil {
		return false, err
	}
	if err := root.Link(tmp, name); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func sortedUnique(in []string) []string {
	out := slices.Clone(in)
	if out == nil {
		out = []string{}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// notCarried reads the record; ok is false when there is none or it cannot be
// read (then nobody gets counts and the list keeps its own order).
func (s *Service) notCarried() (NotCarried, bool) {
	root, err := os.OpenRoot(s.libDir)
	if err != nil {
		return NotCarried{}, false
	}
	defer root.Close()
	b, err := readNotCarriedFile(root)
	if err != nil {
		return NotCarried{}, false
	}
	var rec NotCarried
	if json.Unmarshal(b, &rec) != nil {
		return NotCarried{}, false
	}
	return rec, true
}

// maxNotCarriedFile bounds the record's size: names only, far below it.
const maxNotCarriedFile = 1 << 20

// readNotCarriedFile reads the record through root: a regular file no larger than
// maxNotCarriedFile, opened without blocking and without following a link,
// and still the file its Lstat saw, so a pipe or a link swapped in between
// can neither hang the read nor lead it elsewhere.
func readNotCarriedFile(root *os.Root) ([]byte, error) {
	fi, err := root.Lstat(NotCarriedFile)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxNotCarriedFile {
		return nil, errors.New("library: the record is not a small regular file")
	}
	f, err := root.OpenFile(NotCarriedFile, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || !os.SameFile(st, fi) {
		return nil, errors.New("library: the record changed while it was read")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxNotCarriedFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxNotCarriedFile {
		return nil, errors.New("library: the record is too large")
	}
	return b, nil
}

// NotCarriedFor is the counts for New session for an account named in the
// record, whatever its tick is now (ruling R31); ok is false for any other
// account, with no record, or with no host setup wired. A recorded item
// counts while this machine still lists it and the Library does not have it
// (taken: by name, or a server by its address too), as addable when it can be
// ticked and as blocked when it is listed with a reason (countNotCarried), so
// each count goes to zero by itself as items are added or leave the host. A
// recorded skill matches a row by the row's name, or its recorded folder by
// the row's folder (a skill is recorded by its header name, and listed by its
// folder name once it cannot be ticked); only a record with no folders
// matches a name against either.
//
// Only "it does not exist" means gone. With the skills folder itself refused,
// every recorded skill the Library does not hold by name is blocked (RW7), and
// at least one when the folder was already refused at the record
// (SkillsFolderRefused: no name could be read then); once that folder can be
// listed, every skill in it counts as recorded. Likewise, with the MCP file or
// the installed plugins list there but unreadable (MCPRefused,
// PluginsRefused), every recorded server or plugin the Library does not hold
// by name is blocked, and at least one when it was already unreadable at the
// record (MCPFileRefused, PluginsListRefused); once readable, every server
// the bundle's MCP rules keep, or every installed plugin, counts as recorded.
func (s *Service) NotCarriedFor(account string) (NotCarriedCounts, bool) {
	rec, ok := s.notCarried()
	if !ok || !slices.Contains(rec.Accounts, account) {
		return NotCarriedCounts{}, false
	}
	set, ok := s.hostSetup()
	if !ok {
		return NotCarriedCounts{}, false
	}
	var out NotCarriedCounts
	if len(rec.Skills) > 0 || rec.SkillsFolderRefused {
		if set.SkillsRefused != "" {
			// RW7: the skills folder itself is refused, so no skill is
			// listed; the recorded skills are not gone from this machine,
			// only unlisted. Each one the Library does not hold by name
			// cannot be added, and Add from this machine says why for the
			// whole group.
			out.SkillsBlocked = s.notHeld(KindSkill, rec.Skills)
			if rec.SkillsFolderRefused && out.SkillsBlocked == 0 {
				out.SkillsBlocked = 1
			}
		} else {
			items := recordedItems(rec.Skills, rec.SkillFolders)
			var rows []notCarriedRow
			for _, r := range s.hostSkillRows(set) {
				row := s.takenByName(KindSkill, r.row)
				folder := hostDisplayName(r.folder)
				rows = append(rows, notCarriedRow{HostRow: row, folder: folder})
				if rec.SkillsFolderRefused {
					items = append(items, notCarriedItem{name: row.Name, folder: folder, exact: true})
				}
			}
			out.Skills, out.SkillsBlocked = countNotCarriedItems(items, rows)
		}
	}
	if len(rec.MCP) > 0 || rec.MCPFileRefused {
		if set.MCPRefused != "" {
			out.MCPBlocked = s.notHeld(KindMCP, rec.MCP)
			if rec.MCPFileRefused && out.MCPBlocked == 0 {
				out.MCPBlocked = 1
			}
		} else {
			recorded := rec.MCP
			if rec.MCPFileRefused {
				// No name was recorded: every server the bundle's MCP rules
				// keep is what it carried.
				for _, m := range set.MCP {
					if m.Reason == "" {
						recorded = append(slices.Clone(recorded), hostDisplayName(m.Name))
					}
				}
			}
			var rows []HostRow
			for _, r := range s.hostMCPRows(set) {
				rows = append(rows, r.row.HostRow)
			}
			out.MCP, out.MCPBlocked = countNotCarried(recorded, rows)
		}
	}
	if len(rec.Plugins) > 0 || rec.PluginsListRefused {
		if set.PluginsRefused != "" {
			out.PluginsBlocked = s.notHeld(KindPlugin, rec.Plugins)
			if rec.PluginsListRefused && out.PluginsBlocked == 0 {
				out.PluginsBlocked = 1
			}
		} else {
			recorded := rec.Plugins
			var rows []HostRow
			for _, r := range s.hostPluginRows(set, false) {
				rows = append(rows, s.takenByName(KindPlugin, r.row.HostRow))
				if rec.PluginsListRefused {
					recorded = append(slices.Clone(recorded), r.row.Name)
				}
			}
			out.Plugins, out.PluginsBlocked = countNotCarried(recorded, rows)
		}
	}
	return out, true
}

// notHeld counts the distinct names the Library has no entry of, of kind.
func (s *Service) notHeld(kind Kind, names []string) int {
	n := 0
	for _, name := range sortedUnique(names) {
		if _, ok := s.st.Get(kind, name); !ok {
			n++
		}
	}
	return n
}

// notCarriedItem is one recorded item and how it finds its rows. A skill is
// recorded by its header name and, when that differs, its folder's
// (NotCarried.SkillFolders): with a folder the item matches a row by name, or
// by the row's folder (exact items too, which are a row's own pair). Without
// one the name matches a row by either, for a record of the build before the
// folders were kept, or an item of a kind with no folder.
type notCarriedItem struct {
	name, folder string
	exact        bool
}

// recordedItems is one item per recorded name. A record that holds
// SkillFolders gives every item its folder (the name itself when it is not in
// the map: a skill is kept there only when its folder differs), so a name is
// matched against the rows' names and a folder against the rows' folders
// only; a record without it keeps the cross match.
func recordedItems(names []string, folders map[string]string) []notCarriedItem {
	out := make([]notCarriedItem, 0, len(names))
	for _, n := range names {
		it := notCarriedItem{name: n}
		if len(folders) > 0 {
			it.exact, it.folder = true, n
			if f, ok := folders[n]; ok {
				it.folder = f
			}
		}
		out = append(out, it)
	}
	return out
}

// takenByName marks a skill or plugin row that cannot be ticked taken when
// the Library has an entry of its name: the host list takes only the rows it
// could tick, and a recorded item the Library has by name is no longer one
// New session names (a server row is taken whatever its reason already).
func (s *Service) takenByName(kind Kind, r HostRow) HostRow {
	if r.Reason != "" && !r.Taken {
		if _, ok := s.st.Get(kind, r.Name); ok {
			r.take(r.Name)
		}
	}
	return r
}

// countNotCarried counts the distinct recorded names the rows list (RW1): a
// name is open when any of its rows can be ticked; else, when none of its
// rows is taken (the Library has an entry of that name or address), it is
// blocked when any of its rows carries a reason. A name with no row is gone
// from this machine and counts in neither.
func countNotCarried(recorded []string, rows []HostRow) (open, blocked int) {
	nr := make([]notCarriedRow, len(rows))
	for i, r := range rows {
		nr[i] = notCarriedRow{HostRow: r}
	}
	return countNotCarriedItems(recordedItems(recorded, nil), nr)
}

// notCarriedRow is a row of the host list, with the folder name of a skill
// row ("" for the other kinds).
type notCarriedRow struct {
	HostRow
	folder string
}

// countNotCarriedItems is countNotCarried for items that may go by more than
// one name (a skill's header name and its folder name): an item's rows are
// those notCarriedItem describes. Items are distinct by their name.
func countNotCarriedItems(items []notCarriedItem, rows []notCarriedRow) (open, blocked int) {
	byName, byFolder := map[string][]int{}, map[string][]int{}
	for i, r := range rows {
		byName[r.Name] = append(byName[r.Name], i)
		if r.folder != "" {
			byFolder[r.folder] = append(byFolder[r.folder], i)
		}
	}
	done := map[string]bool{}
	for _, it := range items {
		if done[it.name] {
			continue
		}
		done[it.name] = true
		matched := slices.Clone(byName[it.name])
		if it.exact {
			matched = append(matched, byFolder[it.folder]...)
		} else {
			matched = append(matched, byFolder[it.name]...)
		}
		var tickable, taken, reason bool
		for _, i := range matched {
			switch r := rows[i]; {
			case r.Taken:
				taken = true
			case r.Reason == "":
				tickable = true
			default:
				reason = true
			}
		}
		switch {
		case tickable:
			open++
		case !taken && reason:
			blocked++
		}
	}
	return open, blocked
}

// recordedFirst moves the rows whose name the record holds to the front,
// keeping the order within each part.
func recordedFirst[R any](rows []R, recorded []string, name func(R) string) {
	if len(recorded) == 0 {
		return
	}
	sort.SliceStable(rows, func(i, j int) bool {
		return slices.Contains(recorded, name(rows[i])) && !slices.Contains(recorded, name(rows[j]))
	})
}
