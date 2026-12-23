package launcher

import (
	"crypto/rand"
	"fmt"
	"strings"
)

// GivesConversationID reports whether the starter of program bin can choose the
// id of a new conversation (ConversationIDFlags).
func GivesConversationID(bin string) bool { return IsClaudeBin(bin) }

// NewConversationID is a random UUID (v4), the form Claude Code asks for.
func NewConversationID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails: it ends the process instead
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// ConversationIDFlags are the flags that give id to a new conversation of
// program bin started with args (without the program). None when it takes no id,
// or when args pick a conversation or an id already: Claude Code would refuse to
// start with both.
func ConversationIDFlags(bin string, args []string, id string) []string {
	if id == "" || !GivesConversationID(bin) || argsPickConversation(args) {
		return nil
	}
	return []string{"--session-id", id}
}

// argsPickConversation reports whether Claude Code's args name a conversation or
// an id, or start something else than a conversation here: a subcommand, the
// desktop app, one in the cloud. It can say yes to the value of another flag: the session then goes
// without an id of the host's, which only costs a question later. Scanning stops
// at the first "--", as in config.ArgsMode.
func argsPickConversation(args []string) bool {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return true // a subcommand
	}
	for _, a := range args {
		if a == "--" {
			return false
		}
		if !strings.HasPrefix(a, "--") {
			// -c, -r, -r<id>, and both among joined short flags (-pc).
			if len(a) > 1 && a[0] == '-' && strings.ContainsAny(a, "cr") {
				return true
			}
			continue
		}
		name, _, _ := strings.Cut(a, "=")
		switch name {
		case "--session-id", "--resume", "--continue", "--fork-session", "--from-pr", "--teleport", "--desktop", "--cloud":
			return true
		}
	}
	return false
}
