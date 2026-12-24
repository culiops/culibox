package bundle

import (
	"fmt"
	"sort"
)

// ReachVerdict is a reach check's answer for one remote MCP url. The bundle
// package holds no egress policy: the caller supplies the check and adapts its
// own verdict into this one. Host is the name only, never the url.
type ReachVerdict struct {
	Host      string
	Port      int
	Code      string // "" reachable; else not_allowed, port, http, local, bad_url
	Allowable bool   // the user can fix it by allowing Host
}

// Codes of a Library drop (a Library entry a session could not get). They sit
// beside the reach codes: a coded drop shows in New session. A Library drop
// carries Kind "mcp", "skill", "plugin", "folder" or "tool". A plugin's server left out
// when the picks are resolved is Kind "plugin", named "<plugin>/<server>"; one
// left out when the session's servers are composed (image, reach, replaced) is
// Kind "mcp", named as composed, with the plugin as its Entry.
const (
	CodeCredential    = "credential"     // no token of the entry's provider is bound, or none may go to its host
	CodeTokenChoice   = "token_choice"   // more than one is bound and the pick names none
	CodeImage         = "image"          // the box image lacks the program, or the skill copy is gone
	CodeHostSkill     = "host_skill"     // inert since Library slice 2 (no host skill reaches a box); the page still knows the word
	CodeNotInLibrary  = "not_in_library" // the pick names an entry the Library does not hold
	CodeStoreLocked   = "store_locked"   // the token's value is in the credential store, which is locked
	CodeVMNotShared   = "vm_not_shared"  // macOS: the box VM does not share the Library folder yet (one apply restarts it)
	CodeTokenKind     = "token_kind"     // every bound token of the entry's provider is of a kind the entry does not work with (the drop's reason is the entry's own words)
	CodeTokenStale    = "token_stale"    // a chosen token is no longer bound to the project (or no longer fits the entry)
	CodeNameClash     = "name_clash"     // another Library server of the session already has this name
	CodeNameTooLong   = "name_too_long"  // the server name derived from the entry and the token is over 63 characters
	CodePipeCap       = "pipe_cap"       // the session already has as many remote servers as the broker keeps open for one session
	CodePluginServer  = "plugin_server"  // a plugin's MCP server CuliBox cannot give the session for a reason with no code of its own (the fallback; words: "not available in this box")
	CodePluginToken   = "plugin_token"   // a plugin's MCP server declares oauth: it needs a token, which a plugin's server cannot be given (Host: the url's host, when it is a plain name)
	CodeUnresolvedVar = "unresolved_var" // a plugin's MCP server uses ${VAR} substitution (Host: the url's host, for a url server)
)

// Codes of a Library entry a Host session could not get (#485). They also need no
// box, so none of the words above fits. The reason of CodeActsAlone is what does
// it (HostActs…), of CodeTurnedOff where that is said (Layout.LibrarySkillsOff).
const (
	CodeCopyChanged   = "copy_changed"    // the skill's stored copy is not the one that was added
	CodeActsAlone     = "acts_alone"      // it can run commands without the agent deciding to
	CodeNeedsBox      = "needs_box"       // its kind works in box sessions only
	CodeAgentNoSkills = "agent_no_skills" // the agent takes no Library skills
	CodeTurnedOff     = "turned_off"      // the user, the folder or the project's arguments turn it off
	CodeCopyFailed    = "copy_failed"     // CuliBox could not make the session's copy
)

// What a skill of CodeActsAlone holds, when it is not a header key by name.
const (
	HostActsInline = "an inline command"
	// HostActsPlaceholder: a command that is there once a placeholder is filled in.
	HostActsPlaceholder = "a placeholder that can complete an inline command"
	HostActsHeader      = "a header CuliBox cannot read"
)

// HostDrop is the drop of a Library entry a Host session does not get; reason
// is for the codes that have one.
func HostDrop(kind, name, code, reason string) Drop {
	return Drop{Kind: kind, Name: name, Entry: name, Code: code, Reason: reason}
}

// Codes of a folder of programs a session could not get (Kind "folder"); see
// FolderDrop.
const (
	CodeFolderGone      = "folder_gone"       // nothing is there now
	CodeFolderWritable  = "folder_writable"   // a box can write there
	CodeFolderNotShared = "folder_not_shared" // macOS: the box VM does not see it
	CodeFolderUnsafe    = "folder_unsafe"     // every other rule; the drop's reason says which
	CodeFolderOverlap   = "folder_overlap"    // it is, is in or holds a folder the project reads
)

// Codes of a tool of the tool store a session could not get (Kind "tool"); see
// ToolDrop.
const (
	CodeToolMissing = "tool_missing" // it is not installed
	CodeToolFailed  = "tool_failed"  // its last install failed
	CodeToolArch    = "tool_arch"    // it has no download for the box image's processor
	CodeToolUnknown = "tool_unknown" // CuliBox cannot say how it stands; the words say why
	CodeToolGone    = "tool_gone"    // an MCP server runs from it, and it is not in the Library any more
	CodeServerTool  = "server_tool"  // an MCP server runs from it, and it is not ready; the words name it and say why
)

// Codes that a tool and a folder of programs share.
const (
	CodeToolShadow = "tool_shadow" // it loads, but another program of the name runs; see ToolShadowDrop
	CodeToolCap    = "tool_cap"    // the box's path has as many folders as it can; see ToolCapDrop
)

// ReasonFolderUnsafeFmt is the words for CodeFolderUnsafe, without the entry's
// name. The page shows them as they are, because only they say what is wrong.
const ReasonFolderUnsafeFmt = "CuliBox cannot use its folder: %s"

// ReasonNotInBox is the words for CodeImage, without the entry's name.
const ReasonNotInBox = "not available in this box"

// ReasonVMNotShared is the words for CodeVMNotShared, without the entry's name.
const ReasonVMNotShared = "needs a box VM restart first: press Apply in Settings › VM folders"

// FolderDrop is the drop for a folder of programs left out, in the words of its
// code. why is used for CodeFolderUnsafe only.
func FolderDrop(name, code, why string) Drop {
	d := Drop{Kind: "folder", Name: name, Code: code, Entry: name}
	switch code {
	case CodeFolderGone:
		d.Reason = "its folder is not on this machine"
	case CodeFolderWritable:
		d.Reason = "a box can change its folder"
	case CodeFolderNotShared:
		d.Reason = "its folder is not shared with the box VM"
	case CodeFolderUnsafe:
		d.Reason = fmt.Sprintf(ReasonFolderUnsafeFmt, why)
	case CodeFolderOverlap:
		d.Reason = "this project can already read its folder"
	}
	return d
}

// ToolDrop is the drop for a tool left out, in the words of its code. Those of
// CodeToolGone are for the server that runs from the tool.
func ToolDrop(name, code string) Drop {
	d := Drop{Kind: "tool", Name: name, Code: code, Entry: name}
	switch code {
	case CodeToolMissing:
		d.Reason = "not installed yet"
	case CodeToolFailed:
		d.Reason = "install failed"
	case CodeToolArch:
		d.Reason = "not available for this computer's processor"
	case CodeToolGone:
		d.Reason = fmt.Sprintf("its tool %s is no longer in your Library; add it again, or remove this server", name)
	}
	return d
}

// ToolShadowDrop is the line for a program of a tool or a folder of programs
// (kind) that never runs by its name, because one before it on the box's path has
// the name. Nothing is left out: the entry's other programs run.
func ToolShadowDrop(kind, name, program string) Drop {
	return Drop{Kind: kind, Name: name, Code: CodeToolShadow, Entry: name, Reason: fmt.Sprintf("the box's own %s is used", program)}
}

// ToolOtherDrop is ToolShadowDrop when the program that runs is another entry's:
// a tool or a folder that comes before it on the path. program and winner are
// checked names, not text of a folder.
func ToolOtherDrop(kind, name, program, winner string) Drop {
	return Drop{Kind: kind, Name: name, Code: CodeToolShadow, Entry: name, Reason: fmt.Sprintf("%s from %s is used", program, winner)}
}

// ToolCapDrop is the drop for a tool or a folder of programs (kind) past the most
// folders a box's path takes.
func ToolCapDrop(kind, name string, most int) Drop {
	return Drop{Kind: kind, Name: name, Code: CodeToolCap, Entry: name, Reason: fmt.Sprintf("a box can take at most %d tool folders", most)}
}

// Reach answers whether a box can connect to a remote MCP server's url.
type Reach func(rawURL string) ReachVerdict

// leftOutReason is the words for one refusal, without the server's name. A
// drop never holds the url: only the host the verdict names.
func leftOutReason(v ReachVerdict) string {
	switch v.Code {
	case "not_allowed":
		return v.Host + " is not allowed"
	case "port":
		return fmt.Sprintf("%s uses port %d; a box connects on port 443 only", v.Host, v.Port)
	case "http":
		return "uses http; a box connects over https only"
	case "local":
		return v.Host + " is a local or IP address; a box cannot reach it"
	default:
		return "its url is not valid"
	}
}

// LeaveOut asks reach about each server that has a url and returns the servers a
// box can reach, plus one coded drop per server it cannot (in name order).
// Stdio servers have no url and are never asked. servers is not modified. A nil
// reach keeps everything.
func LeaveOut(servers map[string]any, reach Reach) (kept map[string]any, left []Drop) {
	kept = make(map[string]any, len(servers))
	if reach == nil {
		for n, s := range servers {
			kept[n] = s
		}
		return kept, nil
	}
	names := make([]string, 0, len(servers))
	for n := range servers {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		s := servers[n]
		// A type switch matches exact types: filterMCPSource keeps the named
		// mcpServer, a decoded file holds the plain map.
		var u string
		switch m := s.(type) {
		case map[string]any:
			u, _ = m["url"].(string)
		case mcpServer:
			u, _ = m["url"].(string)
		}
		if u == "" {
			kept[n] = s
			continue
		}
		v := reach(u)
		if v.Code == "" {
			kept[n] = s
			continue
		}
		left = append(left, Drop{Kind: "mcp", Name: n, Reason: leftOutReason(v),
			Host: v.Host, Port: v.Port, Code: v.Code, Allowable: v.Allowable})
	}
	return kept, left
}
