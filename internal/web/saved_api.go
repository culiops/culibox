package web

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/savedprompts"
)

const (
	savedBrowserOnlyMsg = "saved prompts need this page's signed-in browser session"
	savedBodyMax        = 64 << 10 // the longest prompt, every byte escaped, fits
	savedKind           = "saved"
	savedAllProjects    = "all projects"
	savedHiddenName     = "(name not shown)"

	savedSecretMsg      = "This looks like a secret. Saved prompts are stored as plain text."
	savedSecretNameMsg  = "The name looks like a secret, and names are written to the audit log. Choose another name."
	savedChangedMsg     = "This was changed in another window. Reopen it to see the newer text."
	savedFullMsg        = "This project has 100 saved items. Delete one first."
	savedFullAllMsg     = "You have 100 saved items for all projects. Delete one first."
	savedFullTextMsg    = "Your saved items together are at the size limit. Shorten or delete one first."
	savedUnreadableMsg  = "The saved list could not be read, so nothing was changed. Fix or rename saved-prompts.json in CuliBox's data folder."
	savedNoProjectMsg   = "This project no longer exists. Choose another one."
	savedNotFoundMsg    = "This saved item no longer exists."
	savedFailedMsg      = "Could not save this. The full error is in the CuliBox log."
	savedLeftMsg        = "The project was deleted, but any saved prompts and commands it had could not be removed and are still in the saved list."
	savedSecretAccepted = "secret warning accepted · "
)

var (
	errSavedSecret     = errors.New("the text looks like a secret")
	errSavedSecretName = errors.New("the name looks like a secret")
)

// savedView is an item as the page gets it. Starts says whether New session
// takes the text as a first message.
type savedView struct {
	ID      string            `json:"id"`
	Kind    savedprompts.Kind `json:"kind"`
	Name    string            `json:"name"`
	Project string            `json:"project"` // "" = all projects
	Text    string            `json:"text"`
	Rev     int               `json:"rev"`
	Starts  bool              `json:"starts"`
	Gone    bool              `json:"gone"` // its project does not exist
}

func viewSaved(it savedprompts.Item) savedView {
	return savedView{ID: it.ID, Kind: it.Kind, Name: it.Name, Project: it.Project, Text: it.Text, Rev: it.Rev,
		Starts: it.Kind == savedprompts.Prompt && launcher.ValidatePrompt(it.Text) == nil}
}

// UseSaved puts the saved list behind /api/saved and makes the delete of a
// project take the project's items. Call at boot, with Profiles and CredAudit set.
func (s *Server) UseSaved(st *savedprompts.Store) {
	s.Saved = st
	s.Profiles.SetAfterDelete(s.afterProjectDelete)
}

// afterProjectDelete takes what a deleted project leaves behind, so that a new
// one of the same name starts without it: what chat channels may do for it, and
// its saved items. It runs under the ProfileManager's lock.
func (s *Server) afterProjectDelete(project, actor string) error {
	if s.Channels != nil {
		s.Channels.Forget(project)
	}
	return s.deleteProjectSaved(project, actor)
}

// savedAuditName is a name for the audit log. The API refuses a name that looks
// like a secret, but the file can be edited by hand.
func savedAuditName(name string) string {
	if nameLooksSecret(name) {
		return savedHiddenName
	}
	return name
}

// recordSaved writes the audit row that goes before a change. It never holds
// text of an item.
func (s *Server) recordSaved(action, name, actor, detail string) error {
	if s.CredAudit == nil {
		return errors.New("no audit recorder is wired")
	}
	return s.CredAudit.RecordCred(broker.CredEvent{Action: action, Kind: savedKind, Name: name, Actor: actor, Detail: detail})
}

// savedDetail is "<kind> · <note><project>". The project comes last: the log cuts
// a long detail at its end.
func savedDetail(it savedprompts.Item, note string) string {
	place := it.Project
	if place == "" {
		place = savedAllProjects
	}
	return string(it.Kind) + " · " + note + place
}

// recordSavedWrite checks an item for secrets and writes its audit row. newText
// is false when the text is the stored one, which was answered for before.
func (s *Server) recordSavedWrite(action string, it savedprompts.Item, newText, secretOK bool) error {
	if nameLooksSecret(it.Name) {
		return errSavedSecretName
	}
	note := ""
	if newText && textLooksSecret(it.Text) {
		if !secretOK {
			return errSavedSecret
		}
		note = savedSecretAccepted
	}
	return s.recordSaved(action, it.Name, storeActor, savedDetail(it, note))
}

// deleteProjectSaved removes the items of a deleted project. It runs under the
// ProfileManager's lock, which comes before the store's. The project is gone by
// then, so its error is a sentence for the answer; the cause is logged.
func (s *Server) deleteProjectSaved(project, actor string) error {
	_, err := s.Saved.DeleteProject(project, func(gone []savedprompts.Item) error {
		names := make([]string, len(gone))
		for i, it := range gone {
			names[i] = savedAuditName(it.Name)
		}
		noun := "items"
		if len(names) == 1 {
			noun = "item"
		}
		return s.recordSaved("project_deleted", project, actor, boundedList(names, maxProfileDetail, noun))
	})
	if err != nil {
		log.Printf("saved prompts: the items of the deleted project %q are still in the list: %v", project, err)
		return errors.New(savedLeftMsg)
	}
	return nil
}

// inProject runs f while project exists. All projects ("") always does.
func (s *Server) inProject(project string, f func() error) error {
	if project == "" {
		return f()
	}
	return s.Profiles.WithProject(project, f)
}

// handleSaved serves /api/saved (GET, POST) and /api/saved/{id} (PUT, DELETE),
// for this page's signed-in browser only: a device token can neither read the
// items, which may hold a secret, nor write a text the person will run.
func (s *Server) handleSaved(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodGet {
		// A same-origin GET carries no Origin, which browserOnly asks for.
		if credKindOf(r) != credCookie || !sameOrigin(r) {
			writeErr(w, http.StatusForbidden, savedBrowserOnlyMsg)
			return
		}
	} else if !browserOnly(w, r, savedBrowserOnlyMsg) {
		return
	}
	id, one := strings.CutPrefix(r.URL.Path, "/api/saved/")
	switch {
	case !one && r.Method == http.MethodGet:
		s.listSaved(w)
	case !one && r.Method == http.MethodPost:
		s.addSaved(w, r)
	case one && r.Method == http.MethodPut:
		s.updateSaved(w, r, id)
	case one && r.Method == http.MethodDelete:
		rev, err := strconv.Atoi(r.URL.Query().Get("rev"))
		if err != nil || rev < 1 {
			writeErr(w, http.StatusBadRequest, "invalid request")
			return
		}
		err = s.Saved.Delete(id, rev, func(it savedprompts.Item) error {
			return s.recordSaved("deleted", savedAuditName(it.Name), storeActor, savedDetail(it, ""))
		})
		if err != nil {
			writeSavedErr(w, err, "")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Allow", map[bool]string{false: "GET, POST", true: "PUT, DELETE"}[one])
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) listSaved(w http.ResponseWriter) {
	items, err := s.Saved.List()
	if err != nil {
		writeSavedErr(w, err, "")
		return
	}
	exists := map[string]bool{"": true}
	for _, p := range s.Profiles.All() {
		exists[p.Name] = true
	}
	views := make([]savedView, len(items))
	for i, it := range items {
		views[i] = viewSaved(it)
		views[i].Gone = !exists[it.Project]
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": views})
}

// savedFields are the fields of a POST and a PUT. Project must be sent: a
// missing one would offer the item in every project.
type savedFields struct {
	Name     string  `json:"name"`
	Project  *string `json:"project"`
	Text     string  `json:"text"`
	SecretOK bool    `json:"secret_ok"`
}

func (s *Server) addSaved(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind savedprompts.Kind `json:"kind"`
		savedFields
	}
	if !decodeBodyMax(w, r, &req, savedBodyMax) {
		return
	}
	if req.Project == nil {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	it := savedprompts.Item{Kind: req.Kind, Name: req.Name, Project: *req.Project, Text: req.Text}
	err := s.inProject(it.Project, func() (err error) {
		it, err = s.Saved.Add(it, func(now savedprompts.Item) error {
			return s.recordSavedWrite("created", now, true, req.SecretOK)
		})
		return err
	})
	if err != nil {
		writeSavedErr(w, err, *req.Project)
		return
	}
	writeJSON(w, http.StatusCreated, viewSaved(it))
}

func (s *Server) updateSaved(w http.ResponseWriter, r *http.Request, id string) {
	var req struct {
		Rev int `json:"rev"`
		savedFields
	}
	if !decodeBodyMax(w, r, &req, savedBodyMax) {
		return
	}
	if req.Project == nil || req.Rev < 1 {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	it := savedprompts.Item{ID: id, Rev: req.Rev, Name: req.Name, Project: *req.Project, Text: req.Text}
	err := s.inProject(it.Project, func() (err error) {
		it, err = s.Saved.Update(it, func(was, now savedprompts.Item) error {
			return s.recordSavedWrite("updated", now, now.Text != was.Text, req.SecretOK)
		})
		return err
	})
	if err != nil {
		writeSavedErr(w, err, *req.Project)
		return
	}
	writeJSON(w, http.StatusOK, viewSaved(it))
}

// writeSavedErr answers a refused or failed request. No answer and no log line
// holds text of an item; a cause that can name a path goes to the log only.
func writeSavedErr(w http.ResponseWriter, err error, project string) {
	var bad *savedprompts.BadError
	switch {
	case errors.As(err, &bad):
		writeErrCode(w, http.StatusBadRequest, bad.Error(), "bad_saved")
	case errors.Is(err, errSavedSecretName):
		writeErrCode(w, http.StatusBadRequest, savedSecretNameMsg, "bad_saved")
	case errors.Is(err, errSavedSecret):
		writeErrCode(w, http.StatusConflict, savedSecretMsg, "looks_like_secret")
	case errors.Is(err, savedprompts.ErrChanged):
		writeErrCode(w, http.StatusConflict, savedChangedMsg, "saved_changed")
	case errors.Is(err, savedprompts.ErrFullText): // before ErrFull, which it is too
		writeErrCode(w, http.StatusConflict, savedFullTextMsg, "saved_full")
	case errors.Is(err, savedprompts.ErrFull) && project == "":
		writeErrCode(w, http.StatusConflict, savedFullAllMsg, "saved_full")
	case errors.Is(err, savedprompts.ErrFull):
		writeErrCode(w, http.StatusConflict, savedFullMsg, "saved_full")
	case errors.Is(err, savedprompts.ErrUnreadable):
		log.Printf("saved prompts: %v", err)
		writeErrCode(w, http.StatusConflict, savedUnreadableMsg, "saved_unreadable")
	case errors.Is(err, ErrNoProject):
		writeErrCode(w, http.StatusNotFound, savedNoProjectMsg, "no_such_project")
	case errors.Is(err, savedprompts.ErrNotFound):
		writeErrCode(w, http.StatusNotFound, savedNotFoundMsg, "not_found")
	default:
		log.Printf("saved prompts: %v", err)
		writeErrCode(w, http.StatusInternalServerError, savedFailedMsg, "failed")
	}
}
