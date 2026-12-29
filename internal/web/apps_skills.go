package web

// The list the skills picker offers (a setting of type skills): GET
// …/apps/{app}/skills. What it lists comes from records and files a box may
// have written, so nothing of it goes into a log, and no reason from the disk
// goes to the browser.

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/manifest"
)

const (
	appsSkillsOffMsg    = "the list of your skills is not available"
	appsSkillsFailedMsg = "Your past runs could not be read."
	appsSkillsNoneMsg   = "this app does not pick skills"
	// appsSkillsTimeout bounds a read that no caller can cancel; the reader
	// has a limit of its own below it.
	appsSkillsTimeout = time.Minute
)

// AppSkill is one skill that ran in a project: its name, whose it is (project,
// person, linked, library, plugin or missing), where a linked one is, and how
// many times it ran.
type AppSkill struct {
	Name  string `json:"name"`
	Whose string `json:"whose"`
	Place string `json:"place"`
	Runs  int    `json:"runs"`
}

// appsSkillsRead is one reading of a project's runs, which every call for that
// project that comes while it is out gets the answer of. done is closed once it
// is set.
type appsSkillsRead struct {
	project string
	done    chan struct{}
	skills  []AppSkill
	notRead []string
	err     error
}

// appsSkillsJoinHook, when set by a test, is called as a call starts to wait
// for a reading that another call began, of its project or of another.
var appsSkillsJoinHook func()

// picksSkills says whether the catalog's app has a setting of type skills.
func (e *AppsEngine) picksSkills(app string) (bool, error) {
	if cat := e.Svc.Catalog(); cat != nil {
		if a, ok := cat.Get(app); ok {
			for _, p := range a.Manifest.Params {
				if p.Type == manifest.ParamSkills {
					return true, nil
				}
			}
			return false, nil
		}
	}
	return false, apps.ErrNoSuchApp
}

func (e *AppsEngine) skills(w http.ResponseWriter, r *http.Request, rt appsRoute) {
	picks, err := e.picksSkills(rt.app)
	if err == nil {
		_, err = e.project(rt.project)
	}
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	if !picks {
		writeErr(w, http.StatusNotFound, appsSkillsNoneMsg)
		return
	}
	if e.Skills == nil {
		writeErr(w, http.StatusServiceUnavailable, appsSkillsOffMsg)
		return
	}
	var read *appsSkillsRead
	for ours := false; !ours; {
		read, ours = e.readSkills(r.Context(), rt.project)
		select {
		case <-read.done:
		case <-r.Context().Done():
			return // nobody is left to answer; the reading goes on for the others
		}
	}
	if read.err != nil {
		writeErr(w, http.StatusInternalServerError, appsSkillsFailedMsg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"skills": read.skills, "not_read": read.notRead})
}

// readSkills is the reading that is out, else a new one of project's runs. One
// at a time for the whole server, as a GET costs a read and a page can ask
// again and again. ours is false when the one that is out is of another
// project: the caller waits for it to end and asks again. Nothing is kept once
// a reading ends.
func (e *AppsEngine) readSkills(ctx context.Context, project string) (read *appsSkillsRead, ours bool) {
	e.skillsMu.Lock()
	defer e.skillsMu.Unlock()
	if out := e.skillsOut; out != nil {
		if appsSkillsJoinHook != nil {
			appsSkillsJoinHook()
		}
		return out, out.project == project
	}
	read = &appsSkillsRead{project: project, done: make(chan struct{})}
	e.skillsOut = read
	// Not the caller's context: others wait for the same answer.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), appsSkillsTimeout)
	go func() {
		defer cancel()
		defer func() {
			// Off the request's goroutine, where net/http no longer catches it.
			// What it panicked with can name a file, so it is not logged.
			if recover() != nil {
				read.skills, read.notRead, read.err = nil, nil, errors.New("panic")
			}
			if read.err != nil {
				log.Printf("apps: %s: the list of skills could not be read", project)
			}
			e.skillsMu.Lock()
			e.skillsOut = nil
			e.skillsMu.Unlock()
			close(read.done)
		}()
		skills, notRead, err := e.Skills(ctx, project)
		read.skills, read.notRead, read.err = offeredSkills(skills), append([]string{}, notRead...), err
	}()
	return read, true
}

// offeredSkills drops what could not be saved as a pick: a name that
// manifest.SkillNames refuses, and a name that is in the list already.
func offeredSkills(list []AppSkill) []AppSkill {
	out := []AppSkill{}
	seen := map[string]bool{} // a box writes the names, so there can be very many
	for _, s := range list {
		if _, err := manifest.SkillNames([]any{s.Name}); err == nil && !seen[s.Name] {
			seen[s.Name] = true
			out = append(out, s)
		}
	}
	return out
}
