package web

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/culiops/culibox/internal/account"
)

// Combining the claude-box account that init made into default: one click on its
// row, or "keep separate". serve does the work (Combiner); this is the page's
// side of it.

// Combiner combines claude-box into default and goes on with it in the
// background. Both writes record who asked before they change anything, and
// give ErrNothingToCombine when there is no such account. actor is who asked,
// as the audit names them.
type Combiner interface {
	// Combine returns once the two are one account: the chats move after it. On
	// a combined install it changes and starts nothing.
	Combine(actor string) error
	KeepSeparate(actor string) error
	Status() CombineStatus
}

// CombineStatus is what the background work does now.
type CombineStatus struct {
	Running bool // it works, or is about to
	Failed  bool // its last try did not get everything done; it tries again
}

// ErrNothingToCombine: there is no claude-box account as init made it.
var ErrNothingToCombine = errors.New("there is no claude-box account to combine")

// combineView is the reply of GET /api/accounts/combine. Line is the text for
// the person, "" before Combine.
type combineView struct {
	State  string                `json:"state"` // none | running | waiting | done
	Result account.CombineResult `json:"result"`
	Line   string                `json:"line"`
}

// handleCombineAnswer is POST /api/accounts/claude-box/combine (202) and
// .../keep-separate (204), from the page's own signed-in browser only.
func (s *Server) handleCombineAnswer(w http.ResponseWriter, r *http.Request, combine bool) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.Combiner == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if !browserOnly(w, r, "combining accounts needs this page's signed-in browser session") {
		return
	}
	answer, code := s.Combiner.KeepSeparate, http.StatusNoContent
	if combine {
		answer, code = s.Combiner.Combine, http.StatusAccepted
	}
	// Not next to a save of default's token: Combine decides which token is
	// default's, and moves its pointer.
	s.defaultTokenMu.Lock()
	defer s.defaultTokenMu.Unlock()
	before := s.Accounts.Personal().TokenSecret
	if err := answer(storeActor); errors.Is(err, ErrNothingToCombine) {
		writeErr(w, http.StatusConflict, "There is no claude-box account to combine with default.")
		return
	} else if err != nil {
		log.Printf("accounts: combining claude-box and default: %v", err)
		writeErr(w, http.StatusInternalServerError, "This could not be saved, so the two accounts are as they were. The reason is in CuliBox's log. Try again.")
		return
	}
	if before != "" && s.Accounts.Personal().TokenSecret != before {
		s.defaultTokenChanged()
	}
	w.WriteHeader(code)
}

// handleCombineStatus is GET /api/accounts/combine.
func (s *Server) handleCombineStatus(w http.ResponseWriter) {
	var st CombineStatus
	if s.Combiner != nil {
		st = s.Combiner.Status() // before the record: a run that ends in between shows as done
	}
	p := s.Accounts.Personal()
	v := combineView{State: "none"}
	if p.Combined {
		dir := tildePath(s.Home, s.Accounts.DefaultDir()) // no lock: a memory merge holds the Store's
		v.State, v.Result = "waiting", p.Result
		switch {
		case p.Done:
			v.State = "done"
		case st.Running:
			v.State = "running"
		}
		v.Line = combineLine(p.Result, dir, p.Done, st.Failed)
	}
	writeJSON(w, http.StatusOK, v)
}

// combineNamesShown is how many names one sentence lists.
const combineNamesShown = 3

// combineLine is what Combine did, for the person. dir is default's config
// folder as shown.
func combineLine(r account.CombineResult, dir string, done, failed bool) string {
	out := []string{"Combined."}
	say := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	one := func(n int, single, more string) string {
		if n == 1 {
			return single
		}
		return more
	}
	blocked := r.Waiting > 0 && r.Blocked == account.BlockedUsageData
	switch {
	case r.Chats > 0:
		say("%d %s moved to %s.", r.Chats, one(r.Chats, "chat", "chats"), dir)
		if r.Waiting > 0 && !blocked {
			say("%d %s.", r.Waiting, one(r.Waiting, "moves when its session ends", "move when their sessions end"))
		}
	case r.Waiting > 0 && !blocked:
		say("%d %s to %s when %s.", r.Waiting, one(r.Waiting, "chat moves", "chats move"), dir, one(r.Waiting, "its session ends", "their sessions end"))
	case done && len(r.Taken) == 0:
		say("There were no chats to move.")
	}
	if blocked {
		say("%d %s in the old folder for now: the usage database cannot be opened, and a move without it would count %s usage twice. "+
			"New sessions start as usual. The command culibox doctor says what to do.", r.Waiting, one(r.Waiting, "chat stays", "chats stay"), one(r.Waiting, "its", "their"))
	}
	if n := len(r.Taken); n > 0 {
		say("%d %s: %s.", n, one(n, "item stays in the old folder, because its name is taken or it is a link",
			"items stay in the old folder, because their names are taken or they are links"), someNames(r.Taken))
	}
	if r.InheritOff {
		say(`"Bring my own CLAUDE.md, settings, agents and commands into boxes" was turned off, because the two accounts differed.`)
	}
	if n := len(r.KeptAside); n > 0 {
		say("The folders default kept for %s %s stay on disk, but %s boxes use the ones of claude-box.",
			one(n, "project", "projects"), someNames(r.KeptAside), one(n, "its", "their"))
	}
	if r.NotesLeft > 0 {
		say("The memory notes of %d %s are still in the old folder. The command culibox doctor says why.",
			r.NotesLeft, one(r.NotesLeft, "project", "projects"))
	}
	if failed {
		say("Some of it could not be done yet. CuliBox tries again, and its log says why.")
	}
	return strings.Join(out, " ")
}

// someNames lists the first names, and how many more there are.
func someNames(names []string) string {
	if len(names) <= combineNamesShown {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:combineNamesShown], ", "), len(names)-combineNamesShown)
}
