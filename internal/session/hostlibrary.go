package session

import (
	"log"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/reach"
)

// LibrarySkill is a Library skill a Host session was given: its name, and what
// to type for it (the agent's own convention, bundle.Layout.LibrarySkillCall).
type LibrarySkill struct {
	Name string `json:"name"`
	Call string `json:"call"`
}

// hostLibrary is a Host spawn's Library part (#485): only skills load, as one
// read-only plugin folder of the session's own, beside the user's own setup. No
// flag that limits the agent to CuliBox's settings or MCP servers is ever added,
// and every entry the project turned on that does not load is one coded drop.
// Nothing here refuses a start.
type hostLibrary struct {
	layout   bundle.Layout
	sessions library.HostSessions
	copies   []library.SkillCopy // the skills to copy (hostSkillPicks)
	args     []string            // the arguments the project gives the agent
	flags    []string            // for the agent, once write has made the folder
	skills   []LibrarySkill      // what the session has
	drops    []bundle.Drop       // what it goes without
}

// hostSkillPicks is the first half, shared with the preview: which skills could
// load for an agent of bin with these arguments of the project, and the drops of
// everything else the project turned on.
func hostSkillPicks(h LibraryHooks, bin string, picks []config.LibraryPick, args []string) (layout bundle.Layout, copies []library.SkillCopy, drops []bundle.Drop) {
	layout, _ = bundle.LayoutFor(bin)
	if len(picks) == 0 {
		return layout, nil, nil
	}
	var entries []library.Entry
	le, known := h.(LibraryEntries)
	if known {
		entries = le.Entries()
	}
	where, off := "", false
	if layout.TakesHostLibrarySkills() && layout.LibrarySkillsOff != nil {
		where, off = layout.LibrarySkillsOff(bundle.HostRun{Args: args})
	}
	var skills []config.LibraryPick
	for _, p := range picks {
		say := func(code, reason string) { drops = append(drops, bundle.HostDrop(p.Kind, p.Name, code, reason)) }
		switch {
		case known && !slices.ContainsFunc(entries, func(e library.Entry) bool { return string(e.Kind) == p.Kind && e.Name == p.Name }):
			say(bundle.CodeNotInLibrary, library.ReasonNotInLibrary)
		case p.Kind != config.LibraryKindSkill:
			say(bundle.CodeNeedsBox, "")
		case !layout.TakesHostLibrarySkills():
			say(bundle.CodeAgentNoSkills, "")
		case off:
			say(bundle.CodeTurnedOff, where)
		case h == nil:
			say(bundle.CodeCopyFailed, "")
		default:
			skills = append(skills, p)
		}
	}
	if len(skills) == 0 {
		return layout, nil, drops
	}
	set := h.Resolve(skills, config.Bindings{}, "", false, "", nil)
	for _, d := range set.Drops {
		code, reason := bundle.CodeCopyChanged, "" // the version's folder is gone
		if d.Code == bundle.CodeNotInLibrary {
			code, reason = d.Code, d.Reason
		}
		drops = append(drops, bundle.HostDrop(d.Kind, d.Name, code, reason))
	}
	return layout, set.Skills, drops
}

// hostLibraryPlan is what the project's Library entries come to for a Host start
// of spec, whose agent is bin. Nothing is written.
func (m *Manager) hostLibraryPlan(spec launcher.SpawnSpec, bin string) hostLibrary {
	lr, ok := m.launcher.(LibraryResolver)
	if !ok {
		return hostLibrary{}
	}
	picks := lr.LibraryFor(spec.Agent)
	if len(picks) == 0 {
		return hostLibrary{}
	}
	m.mu.Lock()
	h := m.library
	m.mu.Unlock()
	var args []string
	if r, ok := m.launcher.(ReachResolver); ok {
		if f, err := r.ReachFor(spec); err == nil {
			args = f.Args
			for _, o := range f.Options { // a launch option can be a flag too
				if flag := o.Value[1]; flag != "" {
					args = append(args, flag, o.Value[0])
				}
			}
		}
	}
	l := hostLibrary{args: args}
	l.layout, l.copies, l.drops = hostSkillPicks(h, bin, picks, args)
	if h != nil {
		l.sessions = h.HostSessions()
	}
	return l
}

// write makes the folder of the session id and the flags that name it.
func (l *hostLibrary) write(id string) {
	f := libFolder(l.layout)
	copied, left, err := l.sessions.Write(id, f, l.layout.LibraryHostRefuses, l.copies)
	if err != nil {
		log.Printf("session %s: its library skills could not be copied: %v", id, err)
		copied, left = nil, nil
		for _, sk := range l.copies {
			left = append(left, bundle.HostDrop(config.LibraryKindSkill, sk.Name, bundle.CodeCopyFailed, ""))
		}
	}
	l.drops = append(l.drops, left...)
	if len(copied) == 0 {
		return
	}
	for _, n := range copied {
		l.skills = append(l.skills, LibrarySkill{Name: n, Call: l.layout.LibrarySkillCall(n)})
	}
	l.flags = l.layout.LibrarySkillsHostFlags(l.sessions.PluginDir(id, f))
}

// settings looks at the settings the agent will read, told by the finished env:
// where they turn the skills off, that is the user's choice, and it is said. The
// folder and the flag stay: the agent leaves the plugin off by itself.
func (l *hostLibrary) settings(env []string, cwd string) {
	if len(l.skills) == 0 || l.layout.LibrarySkillsOff == nil {
		return
	}
	run := bundle.HostRun{Cwd: cwd, Args: l.args, Env: func(n string) string { return envValue(env, n) }}
	if l.layout.HostSkills != nil {
		vars := map[string]string{}
		for _, n := range []string{l.layout.HostSkills.ConfigEnv, "HOME"} {
			vars[n] = envValue(env, n)
		}
		run.ConfigDir = l.layout.HostSkills.ConfigDir(vars)
	}
	where, off := l.layout.LibrarySkillsOff(run)
	if !off {
		return
	}
	for _, sk := range l.skills {
		l.drops = append(l.drops, bundle.HostDrop(config.LibraryKindSkill, sk.Name, bundle.CodeTurnedOff, where))
	}
	l.skills = nil
}

// log says what the session goes without.
func (l *hostLibrary) log(id, agent string) {
	if len(l.drops) == 0 {
		return
	}
	var items []string
	for _, d := range l.drops {
		items = append(items, d.Kind+" "+d.Name+" ("+d.Code+")")
	}
	log.Printf("session %s: host run of profile %q without library entries: %s", id, agent, strings.Join(items, ", "))
}

// endHostLibrary removes a Host session's Library folder, if it has one.
func (m *Manager) endHostLibrary(id string) {
	m.mu.Lock()
	h := m.library
	m.mu.Unlock()
	if h != nil {
		h.HostSessions().End(id)
	}
}

// hostSkillItems is the skills of the project's Library list for the facts of a
// Host start: its other entries reach no Host session. An agent that takes no
// Library skills there has none.
func (m *Manager) hostSkillItems(spec launcher.SpawnSpec) []reach.Item {
	m.mu.Lock()
	h := m.library
	m.mu.Unlock()
	lr, ok := m.launcher.(LibraryResolver)
	br, hasBin := m.launcher.(BinResolver)
	if h == nil || !ok || !hasBin {
		return nil
	}
	bin, err := br.BinFor(spec)
	if err != nil {
		return nil
	}
	if layout, _ := bundle.LayoutFor(bin); !layout.TakesHostLibrarySkills() {
		return nil
	}
	picks := slices.DeleteFunc(lr.LibraryFor(spec.Agent), func(p config.LibraryPick) bool { return p.Kind != config.LibraryKindSkill })
	return libraryItems(picks, h)
}

// PreviewHostLibrary is what a Host session of an agent bin, as far as run is
// known, would do with the project's Library entries: the skills that load, with what to
// type for each, and one coded drop for every other entry. It reads the stored
// versions and the settings files run names, and writes nothing. A copy that then fails is known only to
// the start.
func PreviewHostLibrary(h LibraryHooks, bin string, picks []config.LibraryPick, run bundle.HostRun) LibraryPreview {
	layout, copies, drops := hostSkillPicks(h, bin, picks, run.Args)
	out := LibraryPreview{LeftOut: drops}
	where, off := "", false
	if len(copies) > 0 && layout.LibrarySkillsOff != nil {
		where, off = layout.LibrarySkillsOff(run)
	}
	for _, sk := range copies {
		d := library.CheckHostSkill(sk, layout.LibraryHostRefuses)
		switch {
		case d != nil:
			out.LeftOut = append(out.LeftOut, *d)
		case off:
			out.LeftOut = append(out.LeftOut, bundle.HostDrop(config.LibraryKindSkill, sk.Name, bundle.CodeTurnedOff, where))
		default:
			if out.SkillCalls == nil {
				out.SkillCalls = map[string]string{}
			}
			out.Skills = append(out.Skills, sk.Name)
			out.SkillCalls[sk.Name] = layout.LibrarySkillCall(sk.Name)
		}
	}
	return out
}
