package session

import (
	"fmt"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/toolstore"
)

// deskHostGuidance is what a claude session in Desk's folder on the host is told
// at start: Desk's CLAUDE.md (one an earlier CuliBox wrote says "You are running
// inside a CuliBox box") must not make it think it is contained.
const deskHostGuidance = "This session runs on the host, not in a CuliBox box: nothing contains it, and it can change anything the user can. Ignore any note in this folder that says you run inside a box."

// cloneGuidance is the one line a boxed claude in a private copy is told at
// start (claude --append-system-prompt): where its work goes. push says the
// binding can push to the clone's origin; autoReturn says the branches come
// home on their own after each turn and when the session ends. Every variant
// ends by saying CuliBox never commits: uncommitted files do not come home.
func cloneGuidance(of string, push, autoReturn bool) string {
	const commit = " CuliBox never commits for you: commit your work on a branch when you finish a task; uncommitted files do not come home."
	s := "CuliBox: you are working in a private copy of " + of + ". "
	if push {
		s += `Commit on a branch, push it with "git push -u origin <branch>" and open a PR with "gh pr create"; pushing to main may be rejected by branch protection. `
		if autoReturn {
			return s + "Your branches also come home to " + of + " as box/<branch> after each turn and when this session ends." + commit
		}
		return s + "Your branches reach " + of + " as box/<branch> when the user brings them home." + commit
	}
	s += "It cannot push to GitHub from here: commit on a branch, and your branches "
	if autoReturn {
		return s + "come home to " + of + " as box/<branch> after each turn and when this session ends." + commit
	}
	return s + "reach " + of + " as box/<branch> when the user brings them home." + commit
}

// pageGuidance is the part of the start note that says how to show the person a page
// (a mockup, design options): as a file CuliBox opens, not as an address in the box.
// Measured on 2026-12-28 with Claude Code 2.1.354: 10 of 10 requests ended with a page,
// 5 of 10 without the note, and all 22 options were named in words their page shows (asked
// for a "<short name>", most were not). Those words matter: the person's pick comes back
// under data-choice. Measure again when this text changes.
const pageGuidance = `To show the user a page, a mockup or design options, write one self-contained .html file in the workspace (inline CSS, no JavaScript, no remote files) and end your turn with its path: CuliBox opens it for them. Mark each option with data-choice="<its name, in the same words the page shows>"; their pick comes back as their next message. Do not start a server to show them something, they cannot reach ports in this box. A server for your own checks is fine.`

// maxGuidanceNames caps how many names of one kind credGuidance lists, so a
// profile with many bindings cannot grow the system prompt without bound.
const maxGuidanceNames = 8

// credGuidance is what a boxed agent is told at start about the credentials
// its session holds: the names, which are PROD and how each kind is used. It
// is built only from validated names, GitHub owners and permission keys, never
// a value, an account, a role, a label or a description (free text must not
// become a system instruction). The set is the one at spawn (a token entry
// deleted on the host later is refused by the broker, not added back); live
// state (the write window) is in agentbox-env --list; the base-role check
// there is from session start; sign-in problems show in the broker's errors.
// It does not claim the env holds no keys: legacy secrets are still plain env.
// A PAT owner never gets the App permissions: CuliBox does not narrow a
// personal access token. "" when nothing is bound.
func credGuidance(bs config.Bindings) string {
	if !bs.Any() {
		return ""
	}
	parts := []string{"CuliBox credentials for this session, as set up when it started (every use goes through CuliBox's credential broker: never ask the user to paste a key, and if one you need is missing, tell the user to bind it in CuliBox):"}
	var aws []string
	if bs.AWS != nil {
		aws = append(aws, prodName("agentbox", bs.AWS.Prod))
	}
	for _, c := range bs.AWSConns {
		aws = append(aws, prodName(c.Name, c.Prod))
	}
	if len(aws) > 0 {
		parts = append(parts, "AWS profiles: "+guidanceNames(aws)+" (use aws --profile <name>, never aws configure).")
	}
	if g := bs.GitHub; g != nil {
		var apps, pats []string
		for _, o := range g.Owners {
			if o.Token != "" {
				pats = append(pats, o.Owner)
			} else {
				apps = append(apps, o.Owner)
			}
		}
		var write []string
		for k, v := range g.EffectivePermissions() {
			if v == "write" {
				write = append(write, k)
			}
		}
		perm := "read only"
		if len(write) > 0 {
			slices.Sort(write)
			perm = "write: " + strings.Join(write, ", ")
		}
		if len(apps) > 0 {
			parts = append(parts, "GitHub owners: "+guidanceNames(apps)+" (git and gh; "+perm+").")
		}
		if len(pats) > 0 {
			parts = append(parts, "GitHub owners with a personal access token: "+guidanceNames(pats)+" (git and gh; the token's own scopes, not narrowed by CuliBox).")
		}
	}
	if len(bs.Tokens) > 0 {
		toks := make([]string, len(bs.Tokens))
		for i, t := range bs.Tokens {
			toks[i] = prodName(t.Name, t.Prod)
		}
		parts = append(parts, "Tokens: "+guidanceNames(toks)+" (run agentbox-env <name> -- <command>).")
	}
	// The legacy binding alone gets no agentbox-env script, so --list would
	// only say there is nothing to list.
	if len(bs.AWSConns) > 0 || bs.GitHub != nil || len(bs.Tokens) > 0 {
		s := "Run agentbox-env --list for the details"
		switch {
		case len(bs.AWSConns) > 0:
			s += ", including the live write window of each AWS connection"
		case bs.AWS != nil: // exclusive with AWSConns; it has no aws.json
			s += "; profile agentbox is not in it"
		}
		parts = append(parts, s+".")
	}
	parts = append(parts, "If a credential error says a human must sign in, stop and tell the user.")
	return strings.Join(parts, " ")
}

// hostCredLine ends the credential note of a Host session (#360, D5): its
// credentials are the same as a box's, but it is not in one, so it must also
// be told they are a default and the machine's own logins are not to be used.
const hostCredLine = "This session runs on the host, not in a box: these are the default credentials, not a limit. Use them, not this machine's own logins."

// hostNoPushLine is added to a Host note whose GitHub binding cannot push: the
// user's way to a push is this machine's own login (#375). A Host start uses it
// by default when CuliBox detects one on this machine (#414 D8), and the desktop
// Change on the Host card offers it for any bound kind, detected or not. The
// agent cannot pick it, so the line tells it to ask the user: to sign in on this
// machine (the same words as agentbox-cred.js's HOST_PUSH_POINTER), outside
// this session, then start a new session.
func hostNoPushLine(contents string) string {
	if contents == "" {
		contents = "none"
	}
	return "This project's GitHub binding is read only (contents: " + contents + "), so git push from this Host session fails. CuliBox uses the user's own GitHub login on Host when this machine has one: ask the user to sign in with gh auth login on this machine, outside this session, then start a new session."
}

// hostOwnLoginLine names the kinds this session takes from this machine's own
// login (own: "github" / "aws"), whether the user picked them or CuliBox did by
// default (#414 D8), so it does not say who chose.
func hostOwnLoginLine(own []string) string {
	var labels []string
	for _, k := range own {
		switch k {
		case launcher.OwnLoginGitHub:
			labels = append(labels, "GitHub")
		case launcher.OwnLoginAWS:
			labels = append(labels, "AWS")
		}
	}
	return "Exception to that, for this session only: for " + strings.Join(labels, " and ") + ", use this machine's own login."
}

// hostCredGuidance is credGuidance for a bound Host session: the same note and
// hostCredLine, then the kinds on this machine's own login, then (a GitHub
// binding that cannot push) hostNoPushLine. "" when nothing is bound.
func hostCredGuidance(bs config.Bindings, own []string) string {
	s := credGuidance(bs)
	if s == "" {
		return ""
	}
	s += " " + hostCredLine
	if len(own) > 0 {
		s += " " + hostOwnLoginLine(own)
	}
	if bs.GitHub != nil && !bs.GitHub.PushRoute() {
		s += " " + hostNoPushLine(bs.GitHub.EffectivePermissions()["contents"])
	}
	return s
}

func prodName(name string, prod bool) string {
	if prod {
		return name + " (PROD)"
	}
	return name
}

// guidanceNames joins names, listing at most maxGuidanceNames of them.
func guidanceNames(names []string) string {
	if len(names) <= maxGuidanceNames {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:maxGuidanceNames], ", ") + fmt.Sprintf(", and %d more", len(names)-maxGuidanceNames)
}

// toolsGuidance is the part of the start note that names the programs of the
// project's program folders, so the agent knows it can run them. folders are the
// ones of the session with the programs that run (toolSet.runs). A program the box
// has itself is not named: the box's own wins on the path. While nobody knows what
// the box has (library.FolderFacts.BoxAsked), BoxHas is empty and its programs are
// named too. The names are those of files, so only ones that pass
// library.ValidProgramName are written. "" when there are none.
func toolsGuidance(folders []ToolFolder) string {
	var names []string
	for _, f := range folders {
		for _, n := range f.Programs {
			if library.ValidProgramName(n) && !slices.Contains(f.BoxHas, n) {
				names = append(names, n)
			}
		}
	}
	if len(names) == 0 {
		return ""
	}
	slices.Sort(names)
	return "Programs from the user's " + box.ToolFolderKind + "s: " + guidanceNames(slices.Compact(names)) + "."
}

// libraryAsk is the part of the start note every boxed claude spawn gets, with
// or without Library entries: it says where to ask for a tool the session
// lacks, instead of installing one.
const libraryAsk = "If you need a tool, MCP server or skill this session does not have, do not try to install it: tell the user they can add it or turn it on in CuliBox, Settings, Library."

// The kind words of a plugin in the start note (words P31): "plugin <name>"
// for one, "plugins <a>, <b>" for more. The kind is the stored one, so the
// words carry no agent name.
const (
	libraryPluginOne  = "plugin "
	libraryPluginMany = "plugins "
)

// libName is a loaded Library server for the start note: its name, and whether
// the token it runs with, or the grant it sends, is a PROD one.
type libName struct {
	Name string
	Prod bool
}

// libraryGuidance is the Library's part of the start note: the names of the
// MCP servers, skills and plugins that actually loaded in this session (not the ones
// that are off or were left out), then libraryAsk. Names only, each one passing
// the entry-name rule (a name that does not is dropped here as well, so no text
// from an outside source can reach a system prompt); capped like credGuidance.
// A server of a PROD token is marked as the credential line marks its tokens,
// after the name check, so the mark never reaches the check. With nothing
// loaded only libraryAsk is returned. It does not claim the list
// is complete: an account that inherits personal config has the host's own too.
func libraryGuidance(mcp []libName, skills, plugins []string) string {
	return libraryGuidanceAs(mcp, skills, plugins, nil, nil)
}

// ToolNote is a tool of the tool store in the start note (toolSet.runs): the
// programs of it that run, whether it has others too, which another program of
// their name hides (Partial), and whether CuliBox says that nobody is signed in.
type ToolNote struct {
	Name     string
	Programs []string
	Partial  bool
	NoSignin bool
}

// maxNotePrograms is the most programs the start note names of one tool.
const maxNotePrograms = 3

// validToolNotes is the tools as the note words them. Only names that pass
// CuliBox's own rules are written: a tool's by the entry-name rule, a program's by
// the one it was installed by, which has no space, quote or control character.
// A tool "runs as" its programs, unless the one of its own name is hidden: that
// would say the tool is another command, so it "adds" the others.
func validToolNotes(tools []ToolNote) []string {
	var out []string
	for _, t := range tools {
		if !library.ValidName(t.Name) {
			continue
		}
		var more []string
		programs := slices.DeleteFunc(slices.Clone(t.Programs), func(p string) bool { return !toolstore.ValidProgramName(p) })
		if len(programs) > 0 && !slices.Equal(programs, []string{t.Name}) {
			verb := "runs as "
			if t.Partial && !slices.Contains(programs, t.Name) {
				verb = "adds "
			}
			runs := verb + strings.Join(programs[:min(len(programs), maxNotePrograms)], ", ")
			if n := len(programs) - maxNotePrograms; n > 0 {
				runs += fmt.Sprintf(" and %d more", n)
			}
			more = append(more, runs)
		}
		if t.NoSignin {
			more = append(more, "not signed in to Google Cloud")
		}
		if len(more) > 0 {
			out = append(out, t.Name+" ("+strings.Join(more, "; ")+")")
		} else {
			out = append(out, t.Name)
		}
	}
	return out
}

// libraryGuidanceAs is libraryGuidance with each skill named as the agent
// lists it: skillAs (the layout's LibrarySkillAs) of the name, after the name
// passed the entry-name rule; nil names it as it is. tools are the tools of the
// tool store whose programs run (toolSet.runs).
func libraryGuidanceAs(mcp []libName, skills, plugins []string, skillAs func(string) string, tools []ToolNote) string {
	var parts []string
	if names := validLibraryServers(mcp); len(names) > 0 {
		kind := "MCP server "
		if len(names) > 1 {
			kind = "MCP servers "
		}
		parts = append(parts, kind+guidanceNames(names))
	}
	if names := validLibraryNames(skills); len(names) > 0 {
		if skillAs != nil {
			for i, n := range names {
				names[i] = skillAs(n)
			}
		}
		kind := "skill "
		if len(names) > 1 {
			kind = "skills "
		}
		parts = append(parts, kind+guidanceNames(names))
	}
	if names := validLibraryNames(plugins); len(names) > 0 {
		kind := libraryPluginOne
		if len(names) > 1 {
			kind = libraryPluginMany
		}
		parts = append(parts, kind+guidanceNames(names))
	}
	if names := validToolNotes(tools); len(names) > 0 {
		kind := "tool "
		if len(names) > 1 {
			kind = "tools "
		}
		parts = append(parts, kind+guidanceNames(names))
	}
	if len(parts) == 0 {
		return libraryAsk
	}
	return "From the CuliBox library for this project: " + strings.Join(parts, "; ") + ". " + libraryAsk
}

// validLibraryServers is the names of the servers that pass the entry-name rule
// (library.ValidName), in order, each marked when its token is PROD.
func validLibraryServers(mcp []libName) []string {
	var out []string
	for _, m := range mcp {
		if library.ValidName(m.Name) {
			out = append(out, prodName(m.Name, m.Prod))
		}
	}
	return out
}

// validLibraryNames is names without the ones that break the entry-name rule
// (library.ValidName), in order: only a name CuliBox itself accepted may be
// written into the system prompt.
func validLibraryNames(names []string) []string {
	var out []string
	for _, n := range names {
		if library.ValidName(n) {
			out = append(out, n)
		}
	}
	return out
}

// setStartNote returns argv with the value of its --append-system-prompt flag,
// when it is old, replaced by note: the one note of a spawn, completed once the
// box step knows which Library entries loaded. argv is not modified; an argv
// that does not carry old as the flag's value is returned as it is.
func setStartNote(argv []string, old, note string) []string {
	i := slices.Index(argv, "--append-system-prompt")
	if i < 0 || i+1 >= len(argv) || argv[i+1] != old {
		return argv
	}
	out := slices.Clone(argv)
	out[i+1] = note
	return out
}
