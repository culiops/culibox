package auditlog

import (
	"strconv"
	"strings"

	"github.com/culiops/culibox/internal/channel"
)

// channelKind is the cred_audit kind of a chat channel (internal/channel); name
// is the channel's ("telegram"), and the detail of each action is described
// beside its constant there. No row holds a word of a message.
const channelKind = "channel"

var (
	channelLevels = map[channel.Level]string{channel.LevelOff: "Off", channel.LevelName: "Name only",
		channel.LevelRead: "Read", channel.LevelAnswer: "Read and answer"}
	channelAnswers = map[string]string{"text": "text", "choice": "a choice", "deny": "denied", "allow": "allowed once"}
)

// channelParts words the rows of a chat channel: "Level of project culibox set
// to Read and answer in Telegram", "Answer from Telegram taken for session
// culibox-12 · text". A detail in another shape is shown as it was recorded; nil
// for any other row.
func channelParts(r rawRow) []Part {
	if r.b != channelKind || r.c == "" {
		return nil
	}
	name := strings.ToUpper(r.c[:1]) + r.c[1:]
	plain := func(head string) []Part {
		if r.e != "" {
			head += " · " + r.e
		}
		return compact(txt(head))
	}
	// who is a session's id, or an app's for what an app has to tell.
	who := func(kind, ref string) []Part {
		if kind == string(channel.KindNotice) {
			return []Part{txt(" for app "), ident(ref)}
		}
		return []Part{txt(" for session "), ident(ref)}
	}
	switch r.a {
	case channel.AuditConnected:
		return plain(name + " connected")
	case channel.AuditPaired:
		return plain(name + " paired with a person")
	case channel.AuditPaused:
		return plain(name + " paused")
	case channel.AuditResumed:
		return plain(name + " turned on again")
	case channel.AuditDisconnected:
		return plain(name + " disconnected")
	case channel.AuditLevel:
		if project, level, ok := cutLast(r.e, " "); ok && channelLevels[channel.Level(level)] != "" {
			return compact(txt("Level of project "), ident(project), txt(" set to "+channelLevels[channel.Level(level)]+" in "+name))
		}
		return plain("Level of a project changed in " + name)
	case channel.AuditHost:
		switch r.e {
		case "on":
			return compact(txt("Answers to Host sessions allowed in " + name))
		case "off":
			return compact(txt("Answers to Host sessions turned off in " + name))
		}
		return plain("Answers to Host sessions changed in " + name)
	case channel.AuditSwitch:
		if what, to, ok := cutLast(r.e, " "); ok && (to == "on" || to == "off") {
			if project, app, ok := cutLast(what, "/"); ok {
				return compact(txt("News of app "), ident(app), txt(" of project "), ident(project), txt(" turned "+to+" in "+name))
			}
		}
		return plain("News of an app changed in " + name)
	case channel.AuditAddress:
		if r.e == "" {
			return compact(txt("Address for the links in " + name + " removed"))
		}
		return compact(txt("Address for the links in "+name+" set to "), ident(r.e))
	case channel.AuditSent:
		if kind, ref, ok := strings.Cut(r.e, " "); ok {
			p := append([]Part{txt("Message sent to " + name)}, who(kind, ref)...)
			return compact(append(p, txt(" · "+kind))...)
		}
		return plain("Message sent to " + name)
	case channel.AuditAnswered:
		if f := strings.Fields(r.e); len(f) == 3 && channelAnswers[f[2]] != "" {
			p := append([]Part{txt("Answer from " + name + " taken")}, who(f[0], f[1])...)
			return compact(append(p, txt(" · "+channelAnswers[f[2]]))...)
		}
		return plain("Answer from " + name + " taken")
	case channel.AuditRefused:
		if why, ref, ok := cutLast(r.e, " "); ok {
			return compact(txt("Answer from "+name+" refused for "), ident(ref), txt(" · "+words(why)))
		}
		return plain("Answer from " + name + " refused")
	case channel.AuditStrangers:
		if n, err := strconv.ParseInt(r.e, 10, 64); err == nil {
			return compact(txt(plural(n, "1 message", r.e+" messages") + " from somebody who is not paired ignored in " + name))
		}
		return plain("Messages from somebody who is not paired ignored in " + name)
	}
	return nil
}
