package web

// The apps API (slice F1): the catalog, a project's app instances as cards,
// the enable / reconfirm summary (preview) and every power confirm of an app
// (enable, reconfirm, turn off, Run now, Run trial, approve, raise the
// monthly limit, change the run time, delete), the export and delete facts,
// and the run history with each run's steps, map, trial measurements and
// report.
//
// Rules (plan §4 F1, §8, rulings R11/R16/R17, controller resolutions):
//   - GETs are for the signed-in browser only (cookie + same origin); every
//     POST is browserOnly (cookie + strict same origin) and a refusal is
//     audited (app_refused, throttled), because each is a power confirm (§11).
//   - A confirm is bound to what was shown: enable and reconfirm post the
//     needs hash and the power digest of the preview with the same full-access
//     ticks, approve and renew post those the card showed (apps_approval.go),
//     delete posts the facts token, the limit raise posts the amount shown. Of the
//     two that change the project (apps_github.go), add-repos posts its revision
//     and allow-github the rev of the problem it answers.
//   - A run, step or app named in the URL must belong to the project's
//     instance; another project's run is "no such run".
//   - Every file read from an instance or run folder goes through an os.Root
//     with no link followed, one hard link, a size cap (state.OpenPlain): the
//     run folders hold what step boxes (and the macOS VM) wrote.
//   - No engine (the apps store could not be opened): every endpoint answers
//     the one "apps unavailable" error.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/findings"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/schedule"
	"github.com/culiops/culibox/internal/apps/state"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/datacompat"
	"github.com/culiops/culibox/internal/permission"
)

const (
	appsUnavailableMsg = "apps are not available: the apps store could not be opened (the CuliBox log says why)"
	appsBrowserOnlyMsg = "changing an app needs this page's signed-in browser session"
	appsReadOnlyMsg    = "apps are read from the web UI"
	appsFailedMsg      = "the app could not be changed; the CuliBox log has the reason"
	appsNoRunMsg       = "no such run of this app"
	// appsOffNotRecordedMsg is beside the card of an app that was turned off
	// with no audit row.
	appsOffNotRecordedMsg = "The app is off. CuliBox could not write this to the audit log: check the disk."
	// The two trials a turn on asked for and did not start, beside the card of
	// an app that is on.
	appsTrialFailedMsg = "The app is on, but its trial could not be started; the CuliBox log has the reason."
	appsTrialAgainMsg  = "This app is on already, so this press started nothing."
	// AppsVMOffText is the card's line for a box VM the person stopped by
	// hand (founder F5).
	AppsVMOffText = "Box VM is off: scheduled runs are skipped"
	// AppsSkippedStepText is a step whose `when` was false (slice E m1).
	AppsSkippedStepText = "did not run: its condition was false"

	appsBodyMax = 16 << 10
	// appsChoicesBodyMax is for enable and reconfirm, which post the settings:
	// manifest.MaxSkillNames names of 100 characters are over appsBodyMax.
	appsChoicesBodyMax = 64 << 10
	appsFindingsMax    = findings.MaxBytes // report.json read for the open-finding count
	appsRunsDefault    = 50
	appsRunsMax        = 200
	appsFindingsRuns   = 20  // ended runs looked at for the newest report.json
	appsMintsMax       = 500 // credential rows read for one run
	// appsOutputMax is the most of a step's output.json served: the runner
	// keeps no more (runner.MaxOutputJSON, pinned by TestAppsStepOutput).
	appsOutputMax   = 1 << 20
	appsRefuseEvery = time.Second
	appsActor       = storeActor
	appsRefusedKind = "app"
	appsRefusedWhat = "app_refused"
)

var (
	appNameRe = regexp.MustCompile(manifest.NamePattern)
	appRunRe  = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

// AppsEngine is the apps engine the API calls; cmd/culibox fills it from the
// running engine. Svc or Store nil (the apps store could not be opened):
// every apps endpoint answers "apps unavailable". Sched nil (a newer
// CuliBox's store, read only): Run now, Run trial and the time change answer
// it too, and the cards have no runs-left count.
type AppsEngine struct {
	Svc     *apps.Service
	Sched   *schedule.Scheduler
	Store   *store.Store
	DataDir string
	// Audit records the refusals (app_refused); the confirms are audited by
	// the engine itself. Nil: refusals are not recorded.
	Audit apps.Recorder
	// Project is the one project adapter (R13), with the headless token read:
	// the card's problems and gate. Nil: every project reads as missing.
	Project func(string) (needs.Project, error)
	// VMOffByHand is appsEngine.VMOffByHand (founder F5), served cached like
	// /api/vm-state. Nil: never off.
	VMOffByHand func(context.Context) bool
	// StepMints reads up to limit credential rows of the named step
	// principals (sessions) of an instance (actor, broker.StepActor), oldest
	// first (broker.Audit.StepRows). Nil: the minted credentials are unknown.
	StepMints func(actor string, sessions []string, limit int) ([]broker.Row, error)
	// SSOConns names those of the project's connections that sign in through
	// IAM Identity Center (the founder's F2 line). Nil: none known.
	SSOConns func(ctx context.Context, project string, conns []string) []string
	// Projects are the projects that the GitHub presses change (apps_github.go),
	// and whose revision the preview and the card carry. Nil: those presses answer
	// "not available" and there is no revision.
	Projects AppsProjects
	// ReposElsewhere are the repositories of all that project does not reach with a
	// GitHub App and another project has. It only computes: it is called under the
	// projects' lock. Nil: not known.
	ReposElsewhere func(all []config.AgentConfig, project string) []AppRepoElsewhere
	// Location is the host zone the schedule runs in (D7); nil = time.Local.
	Location *time.Location
	// Now is the clock; nil = time.Now.
	Now func() time.Time
	// Skills are the skills that ran in a project, with what could not be read
	// (apps_skills.go). Nil: the list is not available.
	Skills func(ctx context.Context, project string) ([]AppSkill, []string, error)
	// OpenSession starts the interactive session of Open session (F6) over
	// the fresh copy of a run's conversation the request carries. Nil: the
	// button is not offered and the endpoint answers "not available".
	OpenSession func(ctx context.Context, req AppOpenRequest) (any, error)
	// FindSkill finds the file of a skill by the digests it may have, for the owner whose, to write it
	// (apps_skilluse.go). Its errors are ErrSkillChanged, ErrSkillTwice, ErrSkillCopyOnly, else it could not be told.
	// Nil: no skill is written.
	FindSkill func(ctx context.Context, project, skill, whose string, accept []string) (SkillFile, error)

	vm       vmStateCache
	refuseMu sync.Mutex
	refused  map[string]time.Time
	pruned   time.Time

	// findCache is, per instance, the open-finding count of the newest run
	// whose report.json was parsed (a finished run's files do not change);
	// list drops the instances it no longer has.
	findMu    sync.Mutex
	findCache map[string]findingsHit

	// absent is, per instance and ended run, which of report.md and
	// report.json no step of the run kept (the absentMD / absentJSON bits).
	// The card is read every 4 s while a run is in progress, and a run with no
	// report would walk its steps and folders each time (slice F review m3).
	// A run's files are all kept before it ends and only go away later, so
	// "none" stands. Only a clean "not there" is remembered, never a link, a
	// too-large file or a read error, and never a run that is running.
	absentMu sync.Mutex
	absent   map[string]map[string]uint8

	// skillsOut is the reading of a project's skills that is out now, nil for none.
	skillsMu  sync.Mutex
	skillsOut *appsSkillsRead

	// looks holds, by app and kind of answer, the turn to look for its skills (lookAtSkills).
	looks sync.Map

	// skillWrite holds one token while a skill is used or undone (lockSkillWrites).
	skillWriteOnce sync.Once
	skillWrite     chan struct{}
}

const (
	absentMD   uint8 = 1 << iota // no step of the run kept a report.md
	absentJSON                   // no step of the run kept a report.json
)

// appsRunScanHook, when set by a test, is called each time the card's reads
// walk an ended run's steps for a file (its name).
var appsRunScanHook func(run, name string)

func (e *AppsEngine) isAbsent(inst, run string, bit uint8) bool {
	e.absentMu.Lock()
	defer e.absentMu.Unlock()
	return e.absent[inst][run]&bit != 0
}

func (e *AppsEngine) markAbsent(inst, run string, bit uint8) {
	e.absentMu.Lock()
	defer e.absentMu.Unlock()
	if e.absent == nil {
		e.absent = map[string]map[string]uint8{}
	}
	if e.absent[inst] == nil {
		e.absent[inst] = map[string]uint8{}
	}
	e.absent[inst][run] |= bit
}

// forgetAbsent drops what is remembered of runs the instance's list no longer
// has (retention removed them), so the memory stays as small as the list.
func (e *AppsEngine) forgetAbsent(inst string, runs []store.Run) {
	e.absentMu.Lock()
	defer e.absentMu.Unlock()
	for id := range e.absent[inst] {
		if !slices.ContainsFunc(runs, func(r store.Run) bool { return r.ID == id }) {
			delete(e.absent[inst], id)
		}
	}
}

// findingsHit is a parsed report.json: its run, step and count, and the findings
// that need the person.
type findingsHit struct {
	run, step string
	n         int
	needsYou  []string
	// bad: the file does not follow the findings contract (the card has no count); remembered so a finished run's bad list is parsed once.
	bad bool
}

func (e *AppsEngine) available() bool { return e != nil && e.Svc != nil && e.Store != nil }

func (e *AppsEngine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *AppsEngine) loc() *time.Location {
	if e.Location != nil {
		return e.Location
	}
	return time.Local
}

// appsRoute is one path under /api/projects/{project}/apps.
type appsRoute struct {
	project, app, op, run, file string
	// sub is "findings", "feedback" or "use" for …/runs/{run}/findings, …/feedback and …/use.
	sub string
	// step is the step of …/runs/{run}/output/{step} (file "output.json").
	step string
}

// parseAppsRoute splits
// /api/projects/{p}/apps[/{app}[/{op}[/{run}[/report.md | /findings | /feedback | /use | /output/{step} | /steps/{step}/open]]]].
// A project name has no "/". The app and the step must be names, the run 16 hex.
func parseAppsRoute(path string) (appsRoute, bool) {
	rest, ok := strings.CutPrefix(path, "/api/projects/")
	if !ok {
		return appsRoute{}, false
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 2 || parts[0] == "" || len(parts[0]) > 128 || parts[1] != "apps" {
		return appsRoute{}, false
	}
	rt := appsRoute{project: parts[0]}
	switch len(parts) {
	case 2:
		return rt, true
	case 8:
		// …/runs/{run}/steps/{step}/open (F6)
		if parts[3] != "runs" || !appRunRe.MatchString(parts[4]) || parts[5] != "steps" ||
			!appNameRe.MatchString(parts[6]) || parts[7] != appsOpenOp {
			return appsRoute{}, false
		}
		rt.app, rt.op, rt.run, rt.step = parts[2], appsOpenOp, parts[4], parts[6]
	case 7:
		if parts[5] != "output" || !appNameRe.MatchString(parts[6]) {
			return appsRoute{}, false
		}
		rt.file, rt.step = "output.json", parts[6]
		if parts[3] != "runs" || !appRunRe.MatchString(parts[4]) {
			return appsRoute{}, false
		}
		rt.run, rt.op, rt.app = parts[4], parts[3], parts[2]
	case 6:
		switch parts[5] {
		case "report.md":
			rt.file = parts[5]
		case appsFindingsSub, appsFeedbackSub, appsUseSub:
			rt.sub = parts[5]
		default:
			return appsRoute{}, false
		}
		fallthrough
	case 5:
		if parts[3] != "runs" || !appRunRe.MatchString(parts[4]) {
			return appsRoute{}, false
		}
		rt.run = parts[4]
		fallthrough
	case 4:
		rt.op = parts[3]
		if rt.op == "" {
			return appsRoute{}, false
		}
		fallthrough
	case 3:
		rt.app = parts[2]
	default:
		return appsRoute{}, false
	}
	if !appNameRe.MatchString(rt.app) {
		return appsRoute{}, false
	}
	return rt, true
}

// appsPostOps are the POSTs, with the words of their refusal row.
var appsPostOps = map[string]string{
	"preview":    "look at what it asks for",
	"enable":     "turn on",
	"reconfirm":  "confirm the new needs",
	"disable":    "turn off",
	"run":        "Run now",
	"trial":      "Run trial",
	"approve":    "approve the trial",
	"renew":      "renew the approval",
	appsAcceptOp: "accept that AWS does not limit a connection",
	"ceiling":    "raise the monthly limit",
	"schedule":   "change the run time",
	"delete":     "delete with its data",

	appsAllowGitHubOp: "let apps read more on GitHub",
	appsAddReposOp:    "add repositories to the project",
	appsGitHubCheckOp: "ask GitHub what is missing",

	appsUndoOp: "undo a change of a skill",
}

// appsGetOps are the GETs below an app.
var appsGetOps = map[string]bool{"": true, "runs": true, "export": true, "delete-facts": true, "skills": true, appsChangesOp: true}

// handleAppsCatalog serves GET /api/apps: the apps this CuliBox has.
func (s *Server) handleAppsCatalog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if credKindOf(r) != credCookie || !sameOrigin(r) {
		writeErr(w, http.StatusForbidden, appsReadOnlyMsg)
		return
	}
	e := s.Apps
	if !e.available() {
		writeErrCode(w, http.StatusServiceUnavailable, appsUnavailableMsg, "apps_unavailable")
		return
	}
	out := []appCatalogView{}
	if cat := e.Svc.Catalog(); cat != nil {
		list, _ := cat.List() // a broken app folder is left out (the log has it)
		projs := s.appsProjects()
		for _, a := range list {
			v := catalogView(a.Name, a.Version, a.Manifest, e.loc(), e.now())
			for _, pj := range projs {
				if apps.Fits(a.Manifest, pj.p) {
					v.Fits = append(v.Fits, pj.name)
				}
			}
			out = append(out, v)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"apps": out})
}

// namedProject is one project as the apps engine reads it.
type namedProject struct {
	name string
	p    needs.Project
}

// appsProjects reads every project once, sorted by name, for the catalog's
// fits: the engine's own adapter (local reads only, no AWS call). A project it
// cannot read is left out.
func (s *Server) appsProjects() []namedProject {
	if s.Profiles == nil {
		return nil
	}
	var out []namedProject
	for _, c := range s.Profiles.All() {
		if p, err := s.Apps.project(c.Name); err == nil {
			out = append(out, namedProject{name: c.Name, p: p})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// handleProjectApps serves everything under /api/projects/{p}/apps.
func (s *Server) handleProjectApps(w http.ResponseWriter, r *http.Request) {
	rt, ok := parseAppsRoute(r.URL.Path)
	if !ok {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	e := s.Apps
	switch r.Method {
	case http.MethodPost:
		what, ok := appsPostOps[rt.op]
		if rt.op == appsOpenOp {
			// Only the run-step route is an open; /apps/{app}/open is not.
			what, ok = appsOpenWhat, rt.run != "" && rt.step != ""
		} else if rt.sub == appsFeedbackSub {
			what, ok = appsFeedbackWhat, rt.op == "runs"
		} else if rt.sub == appsUseSub {
			what, ok = appsUseWhat, rt.op == "runs"
		} else if rt.run != "" {
			ok = false
		}
		if !ok {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		if credKindOf(r) != credCookie || !strictSameOrigin(r) {
			e.refusal(r, rt, what)
			writeErr(w, http.StatusForbidden, appsBrowserOnlyMsg)
			return
		}
	case http.MethodGet:
		if (rt.run == "" && !appsGetOps[rt.op]) || (rt.run != "" && rt.op != "runs") || rt.sub == appsFeedbackSub || rt.sub == appsUseSub ||
			(rt.app == "" && rt.op != "") {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		if credKindOf(r) != credCookie || !sameOrigin(r) {
			writeErr(w, http.StatusForbidden, appsReadOnlyMsg)
			return
		}
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !e.available() {
		writeErrCode(w, http.StatusServiceUnavailable, appsUnavailableMsg, "apps_unavailable")
		return
	}
	if r.Method == http.MethodPost {
		if rt.op == appsGitHubCheckOp {
			s.appsGitHubCheck(w, r, rt) // GitHub, and the budget of calls to it, are the server's
			return
		}
		e.post(w, r, rt)
		return
	}
	switch {
	case rt.app == "":
		e.list(w, r, rt.project)
	case rt.sub == appsFindingsSub:
		e.runFindingsGet(r.Context(), w, rt)
	case rt.step != "":
		e.output(w, rt)
	case rt.file != "":
		e.report(w, rt)
	case rt.run != "":
		e.runDetail(w, rt)
	case rt.op == "runs":
		e.runs(w, r, rt)
	case rt.op == "export":
		e.export(w, rt)
	case rt.op == "skills":
		e.skills(w, r, rt)
	case rt.op == appsChangesOp:
		e.skillChangesGet(r.Context(), w, rt)
	case rt.op == "delete-facts":
		e.deleteFacts(w, rt)
	default:
		e.one(w, r, rt)
	}
}

// refusal records a POST that was not from this page's signed-in browser,
// at most once a second per app and credential kind, and only for an app
// that is on in the project or one the catalog has for a project that
// exists, so a caller making up names cannot grow the audit store.
func (e *AppsEngine) refusal(r *http.Request, rt appsRoute, what string) {
	if e == nil || e.Audit == nil || !e.available() || rt.app == "" {
		return
	}
	if _, err := e.Store.FindInstance(rt.project, rt.app); err != nil {
		cat := e.Svc.Catalog()
		if cat == nil {
			return
		}
		if _, ok := cat.Get(rt.app); !ok || e.Project == nil {
			return
		}
		if _, err := e.Project(rt.project); err != nil {
			return
		}
	}
	cred := credName(r)
	key := rt.project + "/" + rt.app + "|" + cred
	now := e.now()
	e.refuseMu.Lock()
	if e.refused == nil {
		e.refused = map[string]time.Time{}
	}
	if now.Sub(e.pruned) >= appsRefuseEvery {
		e.pruned = now
		for k, t := range e.refused {
			if now.Sub(t) >= appsRefuseEvery {
				delete(e.refused, k)
			}
		}
	}
	if t, ok := e.refused[key]; ok && now.Sub(t) < appsRefuseEvery {
		e.refuseMu.Unlock()
		return
	}
	e.refused[key] = now
	e.refuseMu.Unlock()
	if err := e.Audit.RecordCred(broker.CredEvent{Action: appsRefusedWhat, Kind: appsRefusedKind,
		Name: rt.project + "/" + rt.app, Actor: cred,
		Detail: what + ": not from this page's signed-in browser session"}); err != nil {
		log.Printf("apps: the refusal row could not be written: %v", err)
	}
}

// ---- requests ----

// appsConfirmReq: acked maps each ticked full-access connection to the
// acknowledgement it was ticked for (the preview's ack_fp); a tick counts only
// for the connection's current one (apps tickedAcks).
type appsConfirmReq struct {
	Picks       map[string]string `json:"picks"`
	Acked       map[string]string `json:"acked"`
	Params      map[string]any    `json:"params"`
	NeedsHash   string            `json:"needs_hash"`
	PowerDigest string            `json:"power_digest"`
}

func (r appsConfirmReq) shown() apps.Shown {
	return apps.Shown{NeedsHash: r.NeedsHash, PowerDigest: r.PowerDigest}
}

// decodeAppsBody decodes one JSON object of at most appsBodyMax bytes with no
// unknown field. An empty body is {} (the POSTs that carry nothing).
func decodeAppsBody(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeAppsBodyOf(w, r, v, appsBodyMax)
}

func decodeAppsBodyOf(w http.ResponseWriter, r *http.Request, v any, max int64) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, max))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return false
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		raw = []byte("{}")
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil || dec.Decode(&json.RawMessage{}) != io.EOF {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return false
	}
	return true
}

func (e *AppsEngine) post(w http.ResponseWriter, r *http.Request, rt appsRoute) {
	svc := e.Svc
	switch rt.sub {
	case appsFeedbackSub:
		e.feedback(w, r, rt)
		return
	case appsUseSub:
		e.use(w, r, rt)
		return
	}
	switch rt.op {
	case appsUndoOp:
		e.undo(w, r, rt)
		return
	case appsOpenOp:
		e.openSession(w, r, rt)
		return
	case "preview":
		var req struct {
			Picks map[string]string `json:"picks"`
			Acked map[string]string `json:"acked"`
		}
		if !decodeAppsBody(w, r, &req) {
			return
		}
		// Before what is resolved from it: a project that changes in between is then
		// one the person did not see, and a press on it is refused.
		at := e.projectNow(rt.project)
		// A power that cannot be read now has no digest, and the list still says
		// what is in the way; the confirm is then refused with those words.
		res, pw, signing, err := svc.PreviewSigning(rt.project, rt.app, req.Picks, req.Acked)
		digest := ""
		switch {
		case err == nil:
			digest = pw.Digest()
		case res == nil || !errors.Is(err, apps.ErrPowerUnknown):
			writeAppsErr(w, err)
			return
		}
		v := e.previewView(r.Context(), rt, res, pw, at)
		v.PowerDigest, v.Targets, v.Signing = digest, targetViews(pw.Targets), signingViews(signing)
		if v.Existing && digest != "" {
			if v.KeepsApproval, err = svc.KeepsApproval(rt.project, rt.app, req.Picks, req.Acked); err != nil {
				writeAppsErr(w, err)
				return
			}
		}
		writeJSON(w, http.StatusOK, v)
		return
	case "enable":
		e.enable(w, r, rt)
		return
	case "approve":
		e.approve(w, r, rt)
		return
	case "renew":
		e.renew(w, r, rt)
		return
	case appsAcceptOp:
		e.acceptNotNarrowed(w, r, rt)
		return
	case appsAllowGitHubOp:
		e.allowGitHub(w, r, rt)
		return
	case appsAddReposOp:
		e.addRepos(w, r, rt)
		return
	case "reconfirm":
		var req appsConfirmReq
		if !decodeAppsBodyOf(w, r, &req, appsChoicesBodyMax) {
			return
		}
		if err := svc.ReconfirmShown(rt.project, rt.app, req.Picks, req.Acked, req.Params, req.shown(), appsActor); err != nil {
			writeAppsErr(w, err)
			return
		}
	case "disable":
		if !decodeAppsBody(w, r, &struct{}{}) {
			return
		}
		err := svc.Disable(rt.project, rt.app, appsActor)
		if errors.Is(err, apps.ErrOffNotRecorded) {
			log.Printf("apps: %s/%s: %v", rt.project, rt.app, err)
			e.writeCardWith(w, r, rt, http.StatusOK, map[string]any{"warning": appsOffNotRecordedMsg})
			return
		}
		if err != nil {
			writeAppsErr(w, err)
			return
		}
	case "run", "trial":
		if !decodeAppsBody(w, r, &struct{}{}) {
			return
		}
		if e.Sched == nil {
			writeErrCode(w, http.StatusServiceUnavailable, appsUnavailableMsg, "apps_unavailable")
			return
		}
		in, err := e.instance(rt)
		if err != nil {
			writeAppsErr(w, err)
			return
		}
		if rt.op == "run" {
			err = e.Sched.RunNow(in.ID, appsActor)
		} else {
			err = e.Sched.RunTrial(in.ID, appsActor)
		}
		if err != nil {
			writeAppsErr(w, err)
			return
		}
		e.writeCard(w, r, rt, http.StatusAccepted)
		return
	case "ceiling":
		var req struct {
			Month string  `json:"month"`
			USD   float64 `json:"usd"`
		}
		if !decodeAppsBody(w, r, &req) {
			return
		}
		if err := svc.RaiseCeiling(rt.project, rt.app, req.Month, req.USD, appsActor); err != nil {
			writeAppsErr(w, err)
			return
		}
	case "schedule":
		var req struct {
			HHMM string `json:"hhmm"`
		}
		if !decodeAppsBody(w, r, &req) {
			return
		}
		if e.Sched == nil {
			writeErrCode(w, http.StatusServiceUnavailable, appsUnavailableMsg, "apps_unavailable")
			return
		}
		in, err := e.instance(rt)
		if err != nil {
			writeAppsErr(w, err)
			return
		}
		// Under the scheduler's lock, with its quiet-slot note and forget
		// (R16, E1 carry), so the change never runs a slot twice in a day.
		err = e.Sched.Retime(in.ID, func() error {
			_, err := svc.SetScheduleTime(rt.project, rt.app, req.HHMM, appsActor)
			return err
		})
		if err != nil {
			writeAppsErr(w, err)
			return
		}
	case "delete":
		var req struct {
			FactsToken string `json:"facts_token"`
		}
		if !decodeAppsBody(w, r, &req) {
			return
		}
		if err := svc.Delete(rt.project, rt.app, req.FactsToken, appsActor); err != nil {
			writeAppsErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
		return
	}
	e.writeCard(w, r, rt, http.StatusOK)
}

// writeCard answers a POST with the app's card as it is now.
func (e *AppsEngine) writeCard(w http.ResponseWriter, r *http.Request, rt appsRoute, status int) {
	e.writeCardWith(w, r, rt, status, map[string]any{})
}

// writeCardWith is writeCard with more beside the card.
func (e *AppsEngine) writeCardWith(w http.ResponseWriter, r *http.Request, rt appsRoute, status int, more map[string]any) {
	in, err := e.instance(rt)
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	rev := e.projectNow(rt.project).rev
	p, perr := e.project(rt.project)
	more["app"] = e.card(r.Context(), in, p, perr, rev)
	writeJSON(w, status, more)
}

// writeAppsErr answers an engine error (appsErrReply).
func writeAppsErr(w http.ResponseWriter, err error) {
	status, body := appsErrReply(err)
	writeJSON(w, status, body)
}

// appsErrReply maps an engine error to the coded reply the page acts on. The
// engine's errors are words a person reads; anything else is one fixed line
// (the text can name a path), logged.
func appsErrReply(err error) (int, map[string]any) {
	reply := func(status int, msg, code string) (int, map[string]any) {
		return status, map[string]any{"error": msg, "code": code}
	}
	var ref *schedule.Refused
	var need *schedule.SignInNeeded
	var gh *apps.GitHubNeeded
	type code struct {
		target error
		status int
		code   string
	}
	if errors.As(err, &ref) {
		return reply(http.StatusConflict, ref.Reason, "refused")
	}
	if errors.As(err, &need) {
		status, body := reply(http.StatusConflict, need.Text, "sign_in_needed")
		body["source_profile"], body["connections"] = need.SignInProfile, need.Connections
		return status, body
	}
	if errors.As(err, &gh) {
		return reply(http.StatusConflict, gh.Text, "github_needed")
	}
	for _, c := range []code{
		{apps.ErrNoProject, http.StatusNotFound, "project_missing"},
		{apps.ErrNoSuchApp, http.StatusNotFound, "no_such_app"},
		{apps.ErrNoInstance, http.StatusNotFound, "not_on"},
		{apps.ErrNotTrialRun, http.StatusNotFound, "not_trial_run"},
		{apps.ErrNeedsChanged, http.StatusConflict, "needs_changed"},
		{apps.ErrRenewChanged, http.StatusConflict, "needs_changed"},
		{apps.ErrNeedsPick, http.StatusUnprocessableEntity, "needs_pick"},
		{apps.ErrAlreadyEnabled, http.StatusConflict, "already_on"},
		{apps.ErrBadParam, http.StatusUnprocessableEntity, "bad_param"},
		{apps.ErrNotPaused, http.StatusConflict, "not_waiting"},
		{apps.ErrFactsChanged, http.StatusConflict, "facts_changed"},
		{apps.ErrCeilingMismatch, http.StatusConflict, "ceiling_changed"},
		{apps.ErrBadMonth, http.StatusConflict, "bad_month"},
		{apps.ErrNoCeiling, http.StatusConflict, "no_ceiling"},
		{apps.ErrNothingToRaise, http.StatusConflict, "nothing_to_raise"},
		{apps.ErrCeilingAlreadyRaised, http.StatusConflict, "already_raised"},
		{apps.ErrTrialIncomplete, http.StatusConflict, "trial_incomplete"},
		{apps.ErrTrialNotNewest, http.StatusConflict, "trial_outdated"}, // before ErrTrialOutdated: it is one
		{apps.ErrTrialOutdated, http.StatusConflict, "trial_outdated"},
		{apps.ErrApproveReconfirm, http.StatusConflict, "reconfirm_first"},
		{apps.ErrNotInTrial, http.StatusConflict, "not_waiting"},
		{apps.ErrRenewEarly, http.StatusConflict, "renew_early"},
		{permission.ErrNotApproved, http.StatusConflict, "not_approved"},
		{apps.ErrPaused, http.StatusConflict, "paused"},
		{apps.ErrRunning, http.StatusConflict, "busy"},
		{apps.ErrPowerUnknown, http.StatusConflict, "signing_unknown"},
		{apps.ErrBadTime, http.StatusUnprocessableEntity, "bad_time"},
		{apps.ErrTimeFixed, http.StatusConflict, "time_fixed"},
	} {
		if errors.Is(err, c.target) {
			msg := c.target.Error()
			switch c.target {
			case apps.ErrBadParam:
				msg = err.Error() // names the setting the request sent
			case permission.ErrNotApproved: // only a renew ends here: acceptNotNarrowed has words of its own
				msg = "this app has no approval to renew: run a trial, then approve what it did"
			}
			return reply(c.status, msg, c.code)
		}
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		return reply(http.StatusNotFound, apps.ErrNoInstance.Error(), "not_on")
	case errors.Is(err, store.ErrBusy):
		return reply(http.StatusConflict, "this app is running; wait for the run to end", "busy")
	case errors.Is(err, datacompat.ErrNewer):
		return reply(http.StatusConflict, "a newer CuliBox made the apps store, so apps can be looked at but not changed", "read_only")
	case errors.Is(err, apps.ErrStoredChoices):
		log.Printf("apps: %v", err)
		return reply(http.StatusInternalServerError, apps.ErrStoredChoices.Error()+" (the CuliBox log has the reason)", "stored_choices")
	case errors.Is(err, store.ErrRequestChanged):
		return reply(http.StatusConflict, apps.ErrNeedsChanged.Error(), "needs_changed")
	}
	log.Printf("apps: %v", err)
	return reply(http.StatusInternalServerError, appsFailedMsg, "failed")
}

// instance is the project's instance of the route's app (ErrNoInstance).
func (e *AppsEngine) instance(rt appsRoute) (store.Instance, error) {
	in, err := e.Store.FindInstance(rt.project, rt.app)
	if errors.Is(err, store.ErrNotFound) {
		return store.Instance{}, apps.ErrNoInstance
	}
	return in, err
}

func (e *AppsEngine) project(name string) (needs.Project, error) {
	if e.Project == nil {
		return needs.Project{}, apps.ErrNoProject
	}
	return e.Project(name)
}

// ---- views ----

// AppsProblem is one thing in the way of an app, with the fix the card
// offers (a needs.Fix* kind, "reconfirm", "raise_ceiling", appsAcceptOp, or none).
type AppsProblem struct {
	Kind       string `json:"kind"`
	Text       string `json:"text"`
	Fix        string `json:"fix,omitempty"`
	Source     string `json:"source,omitempty"`
	Host       string `json:"host,omitempty"`
	Connection string `json:"connection,omitempty"`
	// RequestID and PowerDigest are what the press of appsAcceptOp posts, with the
	// card's needs hash. The digest is of the app without that limit, and is not the
	// one in the approval.
	RequestID   string `json:"request_id,omitempty"`
	PowerDigest string `json:"power_digest,omitempty"`
	// Permissions are the GitHub permissions that needs.FixAllowGitHub allows, and
	// Rev is what its press posts: the project as this answer has it, and them
	// (allowRev).
	Permissions []string `json:"permissions,omitempty"`
	Rev         string   `json:"rev,omitempty"`
	// Repos are the repositories ("owner/repository") a pause waits for.
	Repos []string `json:"repos,omitempty"`
}

type appSignInView struct {
	Text          string   `json:"text"`
	Fix           string   `json:"fix"`
	SourceProfile string   `json:"source_profile"`
	Slot          string   `json:"slot,omitempty"`
	Until         string   `json:"until,omitempty"`
	Connections   []string `json:"connections"`
}

type appBudgetView struct {
	Month      string  `json:"month"`
	SpentUSD   float64 `json:"spent_usd"`
	CeilingUSD float64 `json:"ceiling_usd"`
	BaseUSD    float64 `json:"base_usd"`
	RaiseToUSD float64 `json:"raise_to_usd"`
	Raised     bool    `json:"raised"`
	// CanRaise: the app is paused at its monthly limit and this month was not
	// raised yet (the raise is once a month).
	CanRaise bool `json:"can_raise"`
}

type appScheduleView struct {
	Cron         string `json:"cron"`    // the line it runs on
	Default      string `json:"default"` // the manifest's
	HHMM         string `json:"hhmm"`    // its time of day, "" when it has none
	TimeEditable bool   `json:"time_editable"`
	Missed       string `json:"missed"`
	Next         string `json:"next,omitempty"` // RFC 3339, host offset
	Zone         string `json:"zone"`           // the host zone's abbreviation at Next
}

type appRunView struct {
	ID         string  `json:"id"`
	Trigger    string  `json:"trigger"`
	State      string  `json:"state"`
	Class      string  `json:"class,omitempty"`
	Reason     string  `json:"reason,omitempty"`
	Slot       string  `json:"slot,omitempty"`
	Created    string  `json:"created"`
	Started    string  `json:"started,omitempty"`
	Ended      string  `json:"ended,omitempty"`
	AppVersion string  `json:"app_version,omitempty"`
	CostUSD    float64 `json:"cost_usd"`
}

// appCard is one instance on the project page (F2 reads it).
type appCard struct {
	App            string `json:"app"`
	Project        string `json:"project"`
	Version        string `json:"version"`
	CatalogVersion string `json:"catalog_version,omitempty"`
	InCatalog      bool   `json:"in_catalog"`
	Summary        string `json:"summary,omitempty"`
	Enabled        bool   `json:"enabled"`
	// State, in the E5 card order: project_missing, off, paused, running,
	// held, approved, ended (its approval ended or was stopped), waiting_approval,
	// trial. StateText is its words.
	State       string `json:"state"`
	StateText   string `json:"state_text"`
	Paused      string `json:"paused,omitempty"`
	PauseReason string `json:"pause_reason,omitempty"`
	Approved    bool   `json:"approved"`
	// Approval is the app's approval record; none: absent.
	Approval *appApprovalView `json:"approval,omitempty"`
	// Signing are the connections that the app signs in to another way now than
	// Approval says; it waits for a confirm then, or soon. None, and off: absent.
	Signing []appSigningView `json:"signing,omitempty"`
	Missed  *appMissedView   `json:"missed,omitempty"`
	// ApproveRun and NeedsHash are what Approve posts (waiting_approval); Renew
	// posts NeedsHash too (approval.renew).
	ApproveRun   string           `json:"approve_run,omitempty"`
	NeedsHash    string           `json:"needs_hash,omitempty"`
	Running      *appRunView      `json:"running,omitempty"`
	LastRun      *appRunView      `json:"last_run,omitempty"`
	LastTrial    *appRunView      `json:"last_trial,omitempty"`
	Problems     []AppsProblem    `json:"problems"`
	SignIn       *appSignInView   `json:"sign_in,omitempty"`
	RunNowLeft   *int             `json:"run_now_left"`
	Budget       *appBudgetView   `json:"budget,omitempty"`
	Schedule     *appScheduleView `json:"schedule,omitempty"`
	OpenFindings *int             `json:"open_findings"`
	// NeedsYou are those of them that only the person can move and has not answered;
	// null when the report or the answers cannot be read.
	NeedsYou    *int   `json:"needs_you"`
	FindingsRun string `json:"findings_run,omitempty"`
	// ReportRun is the newest ended run that kept a report.md (a plain file): the run the card's "Latest report" opens. None: absent.
	ReportRun      string   `json:"report_run,omitempty"`
	SSOConnections []string `json:"sso_connections"`
	// Unattended are the connections its trial or approval, while it holds, opens with the app's own role, so
	// that nobody has to sign in, and how each stands now. None: absent.
	Unattended []apps.OwnRole `json:"unattended,omitempty"`
	// NotStarted is the last run that was asked for, or due, and could not start, when
	// none was since. None, or the app is off or paused: absent.
	NotStarted *appNotStarted `json:"not_started,omitempty"`
}

type appNotStarted struct {
	At      string `json:"at"`
	Slot    string `json:"slot,omitempty"` // as in last_run
	Trigger string `json:"trigger"`
	Text    string `json:"text"`
}

func rfc(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

func runView(r store.Run) *appRunView {
	return &appRunView{ID: r.ID, Trigger: r.Trigger, State: r.State, Class: r.Class, Reason: r.Reason,
		Slot: rfc(r.Slot), Created: rfc(r.CreatedAt), Started: rfc(r.StartedAt), Ended: rfc(r.EndedAt),
		AppVersion: r.AppVersion, CostUSD: r.CostUSD}
}

// list serves GET /api/projects/{p}/apps: the project's instances as cards.
func (e *AppsEngine) list(w http.ResponseWriter, r *http.Request, project string) {
	all, err := e.Store.ListInstances()
	if err != nil {
		log.Printf("apps: listing instances: %v", err)
		writeErrCode(w, http.StatusInternalServerError, "the apps could not be read; the CuliBox log has the reason", "failed")
		return
	}
	e.pruneFindings(all)
	rev := e.projectNow(project).rev
	p, perr := e.project(project)
	cards := []appCard{}
	for _, in := range all {
		if in.Project == project {
			cards = append(cards, e.card(r.Context(), in, p, perr, rev))
		}
	}
	// read_only: nothing can be changed or run (a store a newer CuliBox made
	// has no scheduler): the card draws no button the server would refuse.
	out := map[string]any{"apps": cards, "project_missing": errors.Is(perr, apps.ErrNoProject),
		"vm_off_by_hand": false, "read_only": e.Sched == nil || e.Store.ReadOnly()}
	if off, ok := e.vmOff(r.Context()); !ok {
		return // the client is gone
	} else if off {
		out["vm_off_by_hand"], out["vm_off_text"] = true, AppsVMOffText
	}
	writeJSON(w, http.StatusOK, out)
}

// onIn maps each app ("app/<name>", the Library's key) to the sorted names of
// the projects where it is turned on, from the instances (the Library's On
// cell of an app; an app is never a project pick). A project that no longer
// exists is left out (its card says project_missing). Nil when the engine is
// not there or its store cannot be read.
func (e *AppsEngine) onIn() map[string][]string {
	if !e.available() {
		return nil
	}
	all, err := e.Store.ListInstances()
	if err != nil {
		log.Printf("apps: listing instances for the library: %v", err)
		return nil
	}
	gone := map[string]bool{}
	missing := func(project string) bool {
		if v, ok := gone[project]; ok {
			return v
		}
		_, perr := e.project(project)
		gone[project] = errors.Is(perr, apps.ErrNoProject)
		return gone[project]
	}
	out := map[string][]string{}
	for _, in := range all {
		if in.Enabled && !missing(in.Project) {
			k := "app/" + in.App
			out[k] = append(out[k], in.Project)
		}
	}
	for _, names := range out {
		sort.Strings(names)
	}
	return out
}

// one serves GET /api/projects/{p}/apps/{app}: one card.
func (e *AppsEngine) one(w http.ResponseWriter, r *http.Request, rt appsRoute) {
	e.writeCard(w, r, rt, http.StatusOK)
}

// vmOff is VMOffByHand through the /api/vm-state cache; ok false when the
// client went away first.
func (e *AppsEngine) vmOff(ctx context.Context) (bool, bool) {
	if e.VMOffByHand == nil {
		return false, true
	}
	v, ok := e.vm.get(ctx, func(ctx context.Context) string {
		if e.VMOffByHand(ctx) {
			return "off"
		}
		return ""
	})
	return v == "off", ok
}

// card builds an instance's card. p and perr are its project, read once, and rev is
// the project's revision from just before.
func (e *AppsEngine) card(ctx context.Context, in store.Instance, p needs.Project, perr error, rev string) appCard {
	c := appCard{App: in.App, Project: in.Project, Version: in.Version, Enabled: in.Enabled,
		Paused: in.Paused, Problems: []AppsProblem{}, SSOConnections: []string{}}
	cat := e.Svc.Catalog()
	if cat != nil {
		if a, ok := cat.Get(in.App); ok {
			c.InCatalog, c.CatalogVersion, c.Summary = true, a.Version, a.Manifest.Summary
			c.Schedule = scheduleView(a.Manifest.Schedule, in.ScheduleHHMM, e.loc(), e.now())
		}
	}
	runs, err := e.Store.ListRuns(in.ID, appsRunsDefault)
	if err != nil {
		log.Printf("apps: runs of %s/%s: %v", in.Project, in.App, err)
	}
	if len(runs) > 0 {
		c.LastRun = runView(runs[0])
	}
	c.Missed = missedRun(runs, nil)
	// The trial and the report are of runs that started, however many slots were
	// skipped since.
	started, err := e.Store.ListStartedRuns(in.ID, appsRunsDefault)
	if err != nil {
		log.Printf("apps: started runs of %s/%s: %v", in.Project, in.App, err)
	}
	var trial *store.Run
	for i := range started {
		r := started[i]
		if r.State == store.StateRunning && c.Running == nil {
			c.Running = runView(r)
		}
		if r.Trigger == store.TriggerTrial && trial == nil {
			trial = &started[i]
			c.LastTrial = runView(r)
		}
	}
	e.forgetAbsent(in.ID, started)
	var needsYou []string
	if c.OpenFindings, needsYou, c.FindingsRun = e.findings(in, started); c.OpenFindings != nil {
		c.NeedsYou = e.unanswered(in, needsYou)
	}
	c.ReportRun = e.reportRun(in, started)
	if e.Sched != nil {
		if n, err := e.Sched.RunNowLeft(in.ID); err == nil {
			c.RunNowLeft = &n
		}
		if n, ok := e.Sched.NotStarted(in.ID); ok && in.Enabled && in.Paused == "" {
			c.NotStarted = &appNotStarted{At: rfc(n.At), Slot: rfc(n.Slot.Local()), Trigger: n.Trigger, Text: n.Text}
		}
	}
	if b, err := e.Svc.Budget(in.Project, in.App); err == nil && b.HasCeiling {
		c.Budget = &appBudgetView{Month: b.Month, SpentUSD: b.SpentUSD, CeilingUSD: b.CeilingUSD, BaseUSD: b.BaseUSD,
			RaiseToUSD: b.RaiseToUSD, Raised: b.Raised, CanRaise: in.Paused == apps.PausedBudgetCeiling && !b.Raised}
	}
	if !c.InCatalog {
		c.Problems = append(c.Problems, AppsProblem{Kind: "app_missing",
			Text: "This CuliBox no longer has this app, so it does not run; delete it to remove its data"})
	}
	// The live needs (R12: problems are derived on read, so they clear by
	// themselves) and the E5 gate. The words of a pause are of now too.
	lv := e.Svc.Live(in)
	var added []string
	in.PauseReason, added = apps.PauseNow(in, lv)
	c.PauseReason = in.PauseReason
	if errors.Is(perr, apps.ErrNoProject) {
		c.State = "project_missing"
		c.StateText = "The project of this app no longer exists, so it does not run; delete the app to remove its data"
		return c
	}
	if in.Paused != "" {
		pause := pauseProblem(in, c.Budget)
		pause.Repos = added
		c.Problems = append(c.Problems, pause)
	}
	var record *permission.Power
	if lv.Request != nil {
		record = &lv.Request.Power
		if in.Enabled && recordLive(lv.Request, lv.Now) {
			c.Unattended = e.Svc.OwnRoles(in.App, *record)
		}
		if in.Enabled && lv.PowerKnown {
			c.Signing = signingViews(apps.SigningChanges(lv.Request, lv.Power))
		}
	}
	c.Missed = missedRun(runs, record)
	if c.Approval = approvalView(in, lv); c.Approval != nil && c.Approval.Renew {
		c.NeedsHash = in.NeedsHash
	}
	if p := e.lostProblem(in, lv); p != nil {
		if p.Fix != "" {
			c.NeedsHash = in.NeedsHash
		}
		c.Problems = append(c.Problems, *p)
	}
	switch m, err := apps.ConfirmedManifest(in); {
	case perr != nil:
		log.Printf("apps: project of %s/%s: %v", in.Project, in.App, perr)
		c.Problems = append(c.Problems, AppsProblem{Kind: "project_unreadable",
			Text: "The project of this app could not be read; the CuliBox log has the reason"})
	case err != nil:
		c.Problems = append(c.Problems, AppsProblem{Kind: "stored_choices", Text: apps.ErrStoredChoices.Error()})
	default:
		res, same, err := apps.LiveNeeds(m, p, in)
		if err != nil {
			c.Problems = append(c.Problems, AppsProblem{Kind: "stored_choices", Text: apps.ErrStoredChoices.Error()})
			break
		}
		confirm := in.Paused == apps.PausedNeedReconfirm
		for _, u := range res.Unmet {
			confirm = confirm || u.Fix == needs.FixChooseConnection
			c.Problems = append(c.Problems, unmetProblem(u, rev))
		}
		// Reconfirm takes a drifted instance too: offer it exactly then, once.
		if !confirm && apps.ReconfirmWaits(in, res, same) {
			c.Problems = append(c.Problems, AppsProblem{Kind: "drifted", Text: appsDriftedText, Fix: "reconfirm"})
		}
		c.SSOConnections = e.ssoConns(ctx, in.Project, res, record)
		// Only what was confirmed: a folder nobody confirmed is never named.
		if c.Approval != nil && same {
			c.Approval.PastConversations = pastView(m, res)
		}
	}
	c.SignIn = e.signInView(ctx, in)
	open, why := apps.ApprovalDecision(in, lv)
	c.Approved = open
	// An approved instance that drifted: its state line already says to
	// confirm, so the confirm's problem says the same (the card folds it in).
	if why == apps.ReasonChangedSinceApproval {
		for i := range c.Problems {
			if c.Problems[i].Kind == "drifted" {
				c.Problems[i].Text = why
			}
		}
	}
	switch {
	case !in.Enabled:
		c.State, c.StateText = "off", "Turned off: it does not run until you turn it on again"
	case in.Paused != "":
		c.State, c.StateText = "paused", pauseWords(in)
	case c.Running != nil:
		c.State, c.StateText = "running", "Running now"
		if c.Running.Trigger == store.TriggerTrial {
			c.StateText = "Running its trial"
		}
	case lv.Hold != "":
		c.State, c.StateText = "held", lv.Hold
	case open:
		c.State, c.StateText = "approved", "Approved: it runs on its schedule, and Run now works"
	case why == apps.ReasonNotYet:
		// The clock is wrong, or was: a trial is refused too, and Renew is the way on.
		c.State, c.StateText = "held", why
	case approvalOver(lv.Request, lv.Now):
		c.State, c.StateText = "ended", why
	default:
		c.State, c.StateText = "trial", why
		if trial != nil && trial.State != store.StateRunning {
			if hash, err := e.Svc.Approvable(in.Project, in.App, trial.ID); err == nil {
				c.State, c.StateText = "waiting_approval", "Your trial ran: look at what it did, then approve it"
				c.ApproveRun, c.NeedsHash = trial.ID, hash
			}
		}
	}
	return c
}

// pauseWords are the card's words for a paused instance.
func pauseWords(in store.Instance) string {
	if in.PauseReason != "" {
		return "Paused: " + in.PauseReason
	}
	switch in.Paused {
	case apps.PausedNeedReconfirm:
		return "Paused: confirm what this app asks for now"
	case apps.PausedBudgetCeiling:
		return "Paused: this month's paid-API limit is reached"
	case apps.PausedMigrationFailed:
		return "Paused: its data could not be moved to the new version; it runs again with the next version"
	}
	return "Paused"
}

// appsDriftedText is the card line of an instance whose live needs moved off
// what was confirmed, without a pause.
const appsDriftedText = "This project changed since you confirmed the app: confirm what it asks for now"

// unmetProblem is a need the project does not meet; rev is the project's revision.
func unmetProblem(u needs.Unmet, rev string) AppsProblem {
	p := AppsProblem{Kind: u.Kind, Text: u.Text, Fix: u.Fix, Source: u.Source, Host: u.Host, Connection: u.Connection,
		Permissions: u.Permissions}
	if u.Fix == needs.FixAllowGitHub {
		p.Rev = allowRev(rev, u.Permissions)
	}
	return p
}

func pauseProblem(in store.Instance, b *appBudgetView) AppsProblem {
	pr := AppsProblem{Kind: in.Paused, Text: pauseWords(in)}
	switch in.Paused {
	case apps.PausedNeedReconfirm:
		pr.Fix = "reconfirm"
	case apps.PausedBudgetCeiling:
		if b != nil && b.CanRaise {
			pr.Fix = "raise_ceiling"
		}
	}
	return pr
}

// ssoConns names the connections of res that sign in through IAM Identity
// Center; not those that pw opens with the app's own role.
func (e *AppsEngine) ssoConns(ctx context.Context, project string, res *needs.Resolution, pw *permission.Power) []string {
	out := []string{}
	if e.SSOConns == nil || res == nil {
		return out
	}
	var names []string
	for _, st := range res.Sources {
		if st.On && st.AWS && !slices.Contains(names, st.Connection) && !apps.SignsAsOwnRole(pw, st.Connection) {
			names = append(names, st.Connection)
		}
	}
	if len(names) == 0 {
		return out
	}
	if got := e.SSOConns(ctx, project, names); got != nil {
		out = got
	}
	return out
}

func scheduleView(sch manifest.Schedule, hhmm string, loc *time.Location, now time.Time) *appScheduleView {
	v := &appScheduleView{Cron: schedule.CronLine(sch.Default, hhmm), Default: sch.Default, Missed: sch.Missed}
	if def := apps.ScheduleTime(sch.Default); def != "" {
		v.TimeEditable, v.HHMM = true, def
		if hhmm != "" {
			v.HHMM = hhmm
		}
	}
	if next, err := schedule.NextSlot(sch, hhmm, now, loc); err == nil && !next.IsZero() {
		v.Next, v.Zone = rfc(next.In(loc)), next.In(loc).Format("MST")
	}
	return v
}

// ---- files ----

// openInstanceRoot opens the instance folder through its id (16 hex, never a
// path from the request). A folder that is not there is fs.ErrNotExist.
func (e *AppsEngine) openInstanceRoot(in store.Instance) (*os.Root, error) {
	dir, err := apps.InstanceDir(e.DataDir, in.ID)
	if err != nil {
		return nil, err
	}
	return os.OpenRoot(dir)
}

// readRunFile reads runs/<run>/<step>/<name> under root through the safe
// open (R11): no link followed, a regular file with one hard link, at most
// max bytes (state.ErrTooLarge past it, also when it grew). Run folders are
// host-only: CuliBox copies a step's kept files there itself (keep), so no box
// and no VM writes them. The safe open is still the rule, for a file that was
// damaged or replaced afterwards.
func readRunFile(root *os.Root, run, step, name string, max int64) ([]byte, error) {
	f, err := openRunFile(root, run, step, name, max)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, state.ErrTooLarge
	}
	return b, nil
}

// openRunFile opens runs/<run>/<step>/<name> under root the safe way
// (readRunFile's rules); the caller reads at most max bytes of it.
func openRunFile(root *os.Root, run, step, name string, max int64) (*os.File, error) {
	if !appRunRe.MatchString(run) || !appNameRe.MatchString(step) {
		return nil, fs.ErrNotExist
	}
	return state.OpenPlain(root, filepath.Join("runs", run, step, name), max)
}

// stepIDs are the distinct step ids of a run's rows, last added first.
func stepIDs(rows []store.Step) []string {
	var out []string
	for i := len(rows) - 1; i >= 0; i-- {
		if !slices.Contains(out, rows[i].Step) {
			out = append(out, rows[i].Step)
		}
	}
	return out
}

// reportRun is the newest ended run (of the newest appsFindingsRuns) with a report.md in one of its steps, read the way the run's
// detail reads it (state.OpenPlain: no link, a plain file, within the report cap). "" when there is none or the folder is not there.
func (e *AppsEngine) reportRun(in store.Instance, runs []store.Run) string {
	root, err := e.openInstanceRoot(in)
	if err != nil {
		return ""
	}
	defer root.Close()
	looked := 0
	for _, r := range runs {
		if r.State == store.StateRunning || r.State == store.StateSkipped {
			continue
		}
		if looked++; looked > appsFindingsRuns {
			break
		}
		if e.isAbsent(in.ID, r.ID, absentMD) {
			continue
		}
		if appsRunScanHook != nil {
			appsRunScanHook(r.ID, "report.md")
		}
		steps, err := e.Store.ListSteps(r.ID)
		if err != nil {
			continue
		}
		clean := true // every step answered "not there"
		for _, st := range stepIDs(steps) {
			f, err := state.OpenPlain(root, filepath.Join("runs", r.ID, st, "report.md"), state.MaxReportBytes)
			if err == nil {
				f.Close()
				return r.ID
			}
			clean = clean && errors.Is(err, fs.ErrNotExist)
		}
		if clean {
			e.markAbsent(in.ID, r.ID, absentMD)
		}
	}
	return ""
}

// findings is the open-finding count of the newest report.json among the
// instance's ended runs: the findings not set aside (collapsed false) of its
// findings list (parseReportFindings). No report.json at all is 0; one that
// cannot be read safely or does not follow the contract is unknown (nil).
func (e *AppsEngine) findings(in store.Instance, runs []store.Run) (open *int, needsYou []string, run string) {
	zero := 0
	root, err := e.openInstanceRoot(in)
	if errors.Is(err, fs.ErrNotExist) {
		return &zero, nil, ""
	}
	if err != nil {
		return nil, nil, ""
	}
	defer root.Close()
	looked := 0
	e.findMu.Lock()
	hit, cached := e.findCache[in.ID]
	e.findMu.Unlock()
	for _, r := range runs {
		if r.State == store.StateRunning || r.State == store.StateSkipped {
			continue
		}
		if looked++; looked > appsFindingsRuns {
			break
		}
		// The run parsed before: its file is still there (retention may
		// have removed it), so its count stands (F1 review m3).
		if cached && hit.run == r.ID {
			if fi, err := root.Lstat(filepath.Join("runs", r.ID, hit.step, "report.json")); err == nil && fi.Mode().IsRegular() {
				if hit.bad {
					return nil, nil, r.ID
				}
				n := hit.n
				return &n, hit.needsYou, r.ID
			}
		}
		if e.isAbsent(in.ID, r.ID, absentJSON) {
			continue
		}
		if appsRunScanHook != nil {
			appsRunScanHook(r.ID, "report.json")
		}
		steps, err := e.Store.ListSteps(r.ID)
		if err != nil {
			return nil, nil, r.ID
		}
		for _, st := range stepIDs(steps) {
			b, err := readRunFile(root, r.ID, st, "report.json", appsFindingsMax)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, nil, r.ID
			}
			list, err := parseReportFindings(b)
			hit := findingsHit{run: r.ID, step: st, bad: err != nil}
			if err == nil {
				hit.n, hit.needsYou = openFindingCount(list), findings.NeedsYou(list)
			}
			e.findMu.Lock()
			if e.findCache == nil {
				e.findCache = map[string]findingsHit{}
			}
			e.findCache[in.ID] = hit
			e.findMu.Unlock()
			if hit.bad {
				return nil, nil, r.ID
			}
			return &hit.n, hit.needsYou, r.ID
		}
		e.markAbsent(in.ID, r.ID, absentJSON) // every step said "not there" (any other answer returned above)
	}
	return &zero, nil, ""
}

// unanswered counts those of ids that the person has not answered yet; nil when the
// answers cannot be read.
func (e *AppsEngine) unanswered(in store.Instance, ids []string) *int {
	n, err := e.Store.Unanswered(in.ID, ids)
	if err != nil {
		log.Printf("apps: answers of %s/%s: %v", in.Project, in.App, err)
		return nil
	}
	return &n
}

// pruneFindings drops the cached counts, and what is remembered of runs without a report, of instances no longer there.
func (e *AppsEngine) pruneFindings(all []store.Instance) {
	e.findMu.Lock()
	defer e.findMu.Unlock()
	for id := range e.findCache {
		if !slices.ContainsFunc(all, func(in store.Instance) bool { return in.ID == id }) {
			delete(e.findCache, id)
		}
	}
	e.absentMu.Lock()
	defer e.absentMu.Unlock()
	for id := range e.absent {
		if !slices.ContainsFunc(all, func(in store.Instance) bool { return in.ID == id }) {
			delete(e.absent, id)
		}
	}
}

// appsReportPending: what a report request of a run that is still running is
// told. The runner copies a step's report.md into the run folder in place when
// the step ends, so a read during the run can see half of it. The run's report
// is served once the run has ended, the rule the card's Latest report follows
// too (reportRun).
const appsReportPending = "this run is still running: its report is shown once it has ended"

// report serves GET …/runs/{run}/report.md as text a page cannot run
// (writeLibraryText's headers): the newest step of the run that kept one. Not
// while the run is running (appsReportPending).
func (e *AppsEngine) report(w http.ResponseWriter, rt appsRoute) {
	in, run, ok := e.ownRun(w, rt)
	if !ok {
		return
	}
	if run.State == store.StateRunning {
		writeErrCode(w, http.StatusNotFound, appsReportPending, "no_report")
		return
	}
	steps, err := e.Store.ListSteps(run.ID)
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	root, err := e.openInstanceRoot(in)
	if err == nil {
		defer root.Close()
		for _, st := range stepIDs(steps) {
			f, err := openRunFile(root, run.ID, st, "report.md", state.MaxReportBytes)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				log.Printf("apps: report of run %s: %v", run.ID, err)
				writeErrCode(w, http.StatusUnprocessableEntity, "this run's report could not be read safely (a link, not a plain file, or too large)", "report_unsafe")
				return
			}
			// Streamed, never held whole (F1 review m3): the size was checked
			// at the open, and the copy stops at the cap if the file grew.
			defer f.Close()
			setLibraryTextHeaders(w.Header())
			w.WriteHeader(http.StatusOK)
			if _, err := io.Copy(w, io.LimitReader(f, state.MaxReportBytes)); err != nil {
				log.Printf("apps: sending the report of run %s: %v", run.ID, err)
			}
			return
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		writeAppsErr(w, err)
		return
	}
	writeErrCode(w, http.StatusNotFound, "this run has no report", "no_report")
}

// output serves GET …/runs/{run}/output/{step}: the step's kept
// output.json as text a page cannot run (writeLibraryText's headers), through
// the safe open, at most appsOutputMax (task F4: a map node's output).
func (e *AppsEngine) output(w http.ResponseWriter, rt appsRoute) {
	in, run, ok := e.ownRun(w, rt)
	if !ok {
		return
	}
	root, err := e.openInstanceRoot(in)
	if errors.Is(err, fs.ErrNotExist) {
		writeErrCode(w, http.StatusNotFound, "this step kept no output", "no_output")
		return
	}
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	defer root.Close()
	f, err := openRunFile(root, run.ID, rt.step, "output.json", appsOutputMax)
	if errors.Is(err, fs.ErrNotExist) {
		writeErrCode(w, http.StatusNotFound, "this step kept no output", "no_output")
		return
	}
	if err != nil {
		log.Printf("apps: output of step %s of run %s: %v", rt.step, run.ID, err)
		writeErrCode(w, http.StatusUnprocessableEntity, "this step's output could not be read safely (a link, not a plain file, or too large)", "output_unsafe")
		return
	}
	defer f.Close()
	setLibraryTextHeaders(w.Header())
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, io.LimitReader(f, appsOutputMax)); err != nil {
		log.Printf("apps: sending the output of step %s of run %s: %v", rt.step, run.ID, err)
	}
}

// ownRun is the route's run, only when it belongs to the project's instance
// of the route's app (another project's run is "no such run").
func (e *AppsEngine) ownRun(w http.ResponseWriter, rt appsRoute) (store.Instance, store.Run, bool) {
	in, err := e.instance(rt)
	if err != nil {
		writeAppsErr(w, err)
		return in, store.Run{}, false
	}
	run, err := e.Store.GetRun(rt.run)
	if errors.Is(err, store.ErrNotFound) || (err == nil && run.InstanceID != in.ID) {
		writeErrCode(w, http.StatusNotFound, appsNoRunMsg, "no_run")
		return in, run, false
	}
	if err != nil {
		writeAppsErr(w, err)
		return in, run, false
	}
	return in, run, true
}

// export serves GET …/export: a zip of state.db, feedback.json (the person's
// answers about findings: finding_id, group, answer, at; no actor) and the
// kept reports (state.Export, every file through the safe open).
func (e *AppsEngine) export(w http.ResponseWriter, rt appsRoute) {
	in, err := e.instance(rt)
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	dir, err := apps.InstanceDir(e.DataDir, in.ID)
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	fj, err := e.feedbackJSON(in.ID)
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	lw := &lazyZipWriter{w: w, name: "culibox-app-" + in.App + ".zip"}
	if _, err := state.Export(lw, dir, fj); err != nil {
		log.Printf("apps: export of %s/%s: %v", in.Project, in.App, err)
		if !lw.started {
			writeErrCode(w, http.StatusInternalServerError, "the export could not be made; the CuliBox log has the reason", "failed")
		}
		return
	}
	if !lw.started {
		lw.head()
	}
}

// feedbackJSON is the export's feedback.json: every answer of the instance as
// [{finding_id, group, answer, at}], newest first. The actor is left out: the
// file is for the person's own analysis, not an audit trail.
func (e *AppsEngine) feedbackJSON(instanceID string) (state.ExportFile, error) {
	rows, err := e.Store.FeedbackFor(instanceID, math.MaxInt32)
	if err != nil {
		return state.ExportFile{}, err
	}
	type entry struct {
		FindingID string `json:"finding_id"`
		Group     string `json:"group"`
		Answer    string `json:"answer"`
		At        string `json:"at"`
	}
	out := make([]entry, 0, len(rows))
	for _, f := range rows {
		out = append(out, entry{f.FindingID, f.Group, f.Answer, rfc(f.At)})
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return state.ExportFile{}, err
	}
	return state.ExportFile{Name: "feedback.json", Data: append(b, '\n'), Mod: e.now()}, nil
}

// lazyZipWriter sends the zip headers with the first byte, so an export that
// fails before it can still answer with an error.
type lazyZipWriter struct {
	w       http.ResponseWriter
	name    string
	started bool
}

func (l *lazyZipWriter) head() {
	l.started = true
	h := l.w.Header()
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", `attachment; filename="`+l.name+`"`)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	l.w.WriteHeader(http.StatusOK)
}

func (l *lazyZipWriter) Write(p []byte) (int, error) {
	if !l.started {
		l.head()
	}
	return l.w.Write(p)
}

// deleteFacts serves GET …/delete-facts: the numbers the delete warning shows
// and the token the delete posts back.
func (e *AppsEngine) deleteFacts(w http.ResponseWriter, rt appsRoute) {
	f, token, err := e.Svc.DeleteFacts(rt.project, rt.app)
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": f.Runs, "first_run": rfc(f.FirstRun), "last_run": rfc(f.LastRun),
		"reports": f.Reports, "state_bytes": f.StateBytes, "facts_token": token})
}

// runs serves GET …/runs[?limit=n][&before=run]: the run history, newest
// first, skipped slots included, a page at a time. before is the last run of
// the page before (one of this instance's runs); the reply's next is the
// cursor of the page after, set only when there are more runs (task F4).
func (e *AppsEngine) runs(w http.ResponseWriter, r *http.Request, rt appsRoute) {
	in, err := e.instance(rt)
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	limit := appsRunsDefault
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			writeErr(w, http.StatusBadRequest, "bad limit")
			return
		}
		limit = min(n, appsRunsMax)
	}
	before := r.URL.Query().Get("before")
	if before != "" && !appRunRe.MatchString(before) {
		writeErr(w, http.StatusBadRequest, "bad before")
		return
	}
	// One more than the page: whether there is a page after it.
	var list []store.Run
	if before == "" {
		list, err = e.Store.ListRuns(in.ID, limit+1)
	} else {
		list, err = e.Store.ListRunsBefore(in.ID, before, limit+1)
	}
	if errors.Is(err, store.ErrNotFound) {
		writeErrCode(w, http.StatusNotFound, appsNoRunMsg, "no_run")
		return
	}
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	reply := map[string]any{}
	if len(list) > limit {
		list = list[:limit]
		reply["next"] = list[limit-1].ID
	}
	out := []*appRunView{}
	for _, x := range list {
		out = append(out, runView(x))
	}
	reply["runs"] = out
	writeJSON(w, http.StatusOK, reply)
}

// ---- run detail ----

type appStepView struct {
	Step         string  `json:"step"`
	Attempt      int     `json:"attempt"`
	Kind         string  `json:"kind,omitempty"`
	State        string  `json:"state"`
	Class        string  `json:"class,omitempty"`
	Reason       string  `json:"reason,omitempty"`
	Text         string  `json:"text,omitempty"` // AppsSkippedStepText for a `when` that was false
	CostUSD      float64 `json:"cost_usd"`
	PaidRequests int     `json:"paid_requests"`
	Narrowed     bool    `json:"narrowed"`
	Started      string  `json:"started,omitempty"`
	Ended        string  `json:"ended,omitempty"`
	// CanOpen: the page may offer Open session on this row (F6): the last
	// attempt of a finished agent step that has a conversation id, with the
	// session layer there to open it.
	CanOpen bool `json:"can_open"`
}

type appMapStep struct {
	ID      string   `json:"id"`
	Kind    string   `json:"kind"`
	Inputs  []string `json:"inputs"`
	When    string   `json:"when,omitempty"`
	Sources string   `json:"sources,omitempty"`
	Files   []string `json:"files"`
	// State is the step's last attempt in this run ("" when it has no row).
	State string `json:"state"`
	Class string `json:"class,omitempty"`
	Text  string `json:"text,omitempty"`
}

type appPaidView struct {
	Source         string  `json:"source"`
	Name           string  `json:"name"`
	Requests       int     `json:"requests"`
	ChargedUSD     float64 `json:"charged_usd"`
	USDPerRequest  float64 `json:"usd_per_request"`
	PerRunRequests int     `json:"per_run_requests"`
	PerMonthUSD    float64 `json:"per_month_usd"`
}

// appMintView: Provider is "aws" or "github". A GitHub one has no connection but
// the Owner, and in how many of its repositories the token was good.
type appMintView struct {
	Provider   string `json:"provider"`
	Connection string `json:"connection"`
	Owner      string `json:"owner,omitempty"`
	Repos      int    `json:"repos,omitempty"`
	Outcome    string `json:"outcome"`
	AccountID  string `json:"account_id,omitempty"`
	RoleARN    string `json:"role_arn,omitempty"`
	FullAccess bool   `json:"full_access"`
	Count      int    `json:"count"`
}

// appMeasured is what a run really did next to what the app declares (plan
// §8 A2, F4): the trial card's measurements.
type appMeasured struct {
	HostsReached    map[string]int      `json:"hosts_reached"` // D16 tunnel counts by host
	DeclaredHosts   []string            `json:"declared_hosts"`
	Paid            []appPaidView       `json:"paid"`
	ChargedUSD      float64             `json:"charged_usd"`
	Ledger          *appBudgetView      `json:"ledger,omitempty"` // this month's paid-API money, trials included
	AgentCostUSD    float64             `json:"agent_cost_usd"`
	AgentBudgetUSD  float64             `json:"agent_budget_usd"` // the agent steps' own caps, together
	NotNarrowed     []string            `json:"not_narrowed"`     // steps whose AWS credentials were not limited
	DeclaredActions map[string][]string `json:"declared_actions"` // AWS actions by source
	// Mints are the credentials the run's step principals were minted or
	// refused (broker audit), by connection and outcome; nil when unknown.
	Mints []appMintView `json:"mints"`
	// MintsTruncated: the run's steps had more credential rows than the API
	// reads (appsMintsMax), so Mints counts only the first ones.
	MintsTruncated bool `json:"mints_truncated"`
}

type appRunDetail struct {
	Run       *appRunView   `json:"run"`
	NeedsHash string        `json:"needs_hash,omitempty"`
	Model     string        `json:"model,omitempty"`
	Retries   int           `json:"agent_retries"`
	Check     string        `json:"check_result,omitempty"`
	Steps     []appStepView `json:"steps"`
	Map       []appMapStep  `json:"map"`
	Measured  appMeasured   `json:"measured"`
	HasReport bool          `json:"has_report"`
	// DeclaredIsCurrent: the run ran under the needs the instance has
	// confirmed now, so the declared hosts, actions and caps shown (today's:
	// a run keeps no copy) are the ones it ran with. False: F4 says the
	// declared values are for today's settings (F1 review m6).
	DeclaredIsCurrent bool `json:"declared_is_current"`
}

// runManifest is the manifest the run ran: the confirmed one when the
// versions match, else the catalog's of that version, else nil.
func (e *AppsEngine) runManifest(in store.Instance, run store.Run) *manifest.Manifest {
	if run.AppVersion == in.Version {
		if m, err := apps.ConfirmedManifest(in); err == nil {
			return m
		}
	}
	if cat := e.Svc.Catalog(); cat != nil {
		if a, ok := cat.Get(in.App); ok && a.Version == run.AppVersion {
			return a.Manifest
		}
	}
	return nil
}

// runDetail serves GET …/runs/{run}: the steps, classes, reasons, cost, the
// map and the measurements. Reasons are the runner's words; a recreate
// command lives only in the log (Outcome.Err).
func (e *AppsEngine) runDetail(w http.ResponseWriter, rt appsRoute) {
	in, run, ok := e.ownRun(w, rt)
	if !ok {
		return
	}
	rows, err := e.Store.ListSteps(run.ID)
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	m := e.runManifest(in, run)
	kind := map[string]string{}
	if m != nil {
		for _, st := range m.Steps {
			kind[st.ID] = st.Kind
		}
	}
	// The instance folder is opened once: the conversation check of each step (convKept) and the report check below read it.
	root, rerr := e.openInstanceRoot(in)
	if rerr == nil {
		defer root.Close()
	} else {
		root = nil
	}
	// Open session needs the project's agent account to hold a saved sign-in:
	// the cards' presence check, nothing decrypted. A project that cannot be
	// read offers none (the endpoint refuses it too).
	proj, perr := e.project(in.Project)
	tokened := perr == nil && proj.AccountHasToken
	d := appRunDetail{Run: runView(run), NeedsHash: run.NeedsHash, Model: run.Model, Retries: run.AgentRetries,
		Check: run.CheckResult, Steps: []appStepView{}, Map: []appMapStep{},
		DeclaredIsCurrent: run.NeedsHash != "" && run.NeedsHash == in.NeedsHash}
	last := map[string]store.Step{}
	for _, st := range rows {
		last[st.Step] = st
	}
	for _, st := range rows {
		v := appStepView{Step: st.Step, Attempt: st.Attempt, Kind: kind[st.Step], State: st.State, Class: st.Class,
			Reason: st.Reason, CostUSD: st.CostUSD, PaidRequests: st.PaidRequests, Narrowed: !st.NotNarrowed,
			Started: rfc(st.StartedAt), Ended: rfc(st.EndedAt)}
		if st.State == store.StateSkipped {
			v.Text = AppsSkippedStepText
		}
		// Only the last attempt's conversation is the one the run keeps at the
		// top of the step folder (the endpoint opens that one). A step the
		// manifest does not have is refused by the endpoint too.
		if l, ok := lastAttempt(rows, st.Step); ok && l.Attempt == st.Attempt && (m == nil || v.Kind != "") {
			v.CanOpen = tokened && e.canOpen(st, v.Kind, convKept(root, run.ID, st.Step))
		}
		d.Steps = append(d.Steps, v)
	}
	if m != nil {
		for _, st := range m.Steps {
			ms := appMapStep{ID: st.ID, Kind: st.Kind, Inputs: append([]string{}, st.Inputs...), When: st.When,
				Sources: st.Sources, Files: append([]string{}, st.Files...)}
			if row, ok := last[st.ID]; ok {
				ms.State, ms.Class = row.State, row.Class
				if row.State == store.StateSkipped {
					ms.Text = AppsSkippedStepText
				}
			}
			d.Map = append(d.Map, ms)
		}
	}
	d.Measured = e.measured(in, run, rows, m)
	// A run that is still running offers no report: the runner may be copying
	// one (appsReportPending).
	if root != nil && run.State != store.StateRunning {
		for _, st := range stepIDs(rows) {
			if f, err := state.OpenPlain(root, filepath.Join("runs", run.ID, st, "report.md"), state.MaxReportBytes); err == nil {
				f.Close()
				d.HasReport = true
				break
			}
		}
	}
	writeJSON(w, http.StatusOK, d)
}

func (e *AppsEngine) measured(in store.Instance, run store.Run, rows []store.Step, m *manifest.Manifest) appMeasured {
	ms := appMeasured{HostsReached: map[string]int{}, DeclaredHosts: []string{}, Paid: []appPaidView{},
		NotNarrowed: []string{}, DeclaredActions: map[string][]string{}, AgentCostUSD: run.CostUSD}
	_ = json.Unmarshal([]byte(run.Tunnels), &ms.HostsReached)
	if ms.HostsReached == nil {
		ms.HostsReached = map[string]int{}
	}
	paid := map[string]int{}
	_ = json.Unmarshal([]byte(run.PaidRequests), &paid)
	for _, st := range rows {
		if st.NotNarrowed && !slices.Contains(ms.NotNarrowed, st.Step) {
			ms.NotNarrowed = append(ms.NotNarrowed, st.Step)
		}
	}
	if m != nil {
		var on []string
		_ = json.Unmarshal([]byte(in.SourcesOn), &on)
		hosts := map[string]bool{}
		for _, name := range on {
			src, ok := m.Sources[name]
			if !ok {
				continue
			}
			for _, h := range src.Egress {
				hosts[h] = true
			}
			if src.AWS != nil {
				ms.DeclaredActions[name] = append([]string{}, src.AWS.Actions...)
			}
			if pa := src.PaidAPI; pa != nil {
				n := paid[name]
				usd := math.Round(float64(n)*pa.USDPerRequest*1e6) / 1e6
				ms.Paid = append(ms.Paid, appPaidView{Source: name, Name: pa.Name, Requests: n, ChargedUSD: usd,
					USDPerRequest: pa.USDPerRequest, PerRunRequests: pa.PerRunRequests, PerMonthUSD: pa.PerMonthUSD})
				ms.ChargedUSD += usd
			}
		}
		for _, st := range m.Steps {
			if st.Kind == "agent" {
				ms.AgentBudgetUSD += st.Limits.USD
				for _, h := range needs.AgentHosts {
					hosts[h] = true
				}
			}
		}
		for h := range hosts {
			ms.DeclaredHosts = append(ms.DeclaredHosts, h)
		}
		sort.Strings(ms.DeclaredHosts)
		sort.Slice(ms.Paid, func(i, j int) bool { return ms.Paid[i].Source < ms.Paid[j].Source })
	}
	if b, err := e.Svc.Budget(in.Project, in.App); err == nil && b.HasCeiling {
		ms.Ledger = &appBudgetView{Month: b.Month, SpentUSD: b.SpentUSD, CeilingUSD: b.CeilingUSD, BaseUSD: b.BaseUSD,
			RaiseToUSD: b.RaiseToUSD, Raised: b.Raised, CanRaise: in.Paused == apps.PausedBudgetCeiling && !b.Raised}
	}
	ms.Mints, ms.MintsTruncated = e.mints(in, run, rows)
	return ms
}

// mints are the credential rows of the run's step principals (the session
// ids its step rows recorded, F1 review m4), grouped by connection, outcome
// and full access; nil when unknown. truncated: there were more rows than
// appsMintsMax, and only those were counted.
func (e *AppsEngine) mints(in store.Instance, run store.Run, rows []store.Step) (out []appMintView, truncated bool) {
	if e.StepMints == nil {
		return nil, false
	}
	var sessions []string
	for _, st := range rows {
		if st.Principal != "" && !slices.Contains(sessions, st.Principal) {
			sessions = append(sessions, st.Principal)
		}
	}
	out = []appMintView{}
	if len(sessions) == 0 {
		return out, false
	}
	got, err := e.StepMints(broker.StepActor(in.ID), sessions, appsMintsMax+1)
	if err != nil {
		log.Printf("apps: credentials of run %s: %v", run.ID, err)
		return nil, false
	}
	if len(got) > appsMintsMax {
		got, truncated = got[:appsMintsMax], true
	}
	idx := map[string]int{}
	for _, r := range got {
		full := r.FullAccess != ""
		provider := broker.NormalizeProvider(r.Provider)
		owner := ""
		if provider == broker.ProviderGitHub {
			owner = r.Subject // a GitHub row has no entry: without the owner all of them would be one
		}
		key := fmt.Sprintf("%s|%s|%s|%d|%s|%s|%s|%t", provider, r.Entry, owner, r.Repos, r.Outcome, r.AccountID, r.RoleARN, full)
		if i, ok := idx[key]; ok {
			out[i].Count++
			continue
		}
		idx[key] = len(out)
		out = append(out, appMintView{Provider: provider, Connection: r.Entry, Owner: owner, Repos: r.Repos, Outcome: string(r.Outcome), AccountID: r.AccountID,
			RoleARN: r.RoleARN, FullAccess: full, Count: 1})
	}
	return out, truncated
}

// ---- catalog and preview ----

type appParamView struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Optional bool   `json:"optional"`
	Default  any    `json:"default,omitempty"`
	Label    string `json:"label,omitempty"`
	Value    any    `json:"value,omitempty"` // the instance's stored value
}

type appSourceView struct {
	Name    string       `json:"name"`
	Label   string       `json:"label,omitempty"`
	Actions []string     `json:"aws_actions"`
	Egress  []string     `json:"egress"`
	PaidAPI *appPaidView `json:"paid_api,omitempty"`
	// SkillRuns: the source is records of past skill runs.
	SkillRuns bool `json:"skill_runs,omitempty"`
}

type appCatalogView struct {
	App      string           `json:"app"`
	Version  string           `json:"version"`
	Summary  string           `json:"summary"`
	Schedule *appScheduleView `json:"schedule"`
	Sources  []appSourceView  `json:"sources"`
	Steps    []appMapStep     `json:"steps"`
	Params   []appParamView   `json:"params"`
	// Fits: the projects where the app's needs can be met (apps.Fits), sorted.
	Fits []string `json:"fits"`
}

func paramsView(m *manifest.Manifest, stored string) []appParamView {
	have := map[string]any{}
	_ = json.Unmarshal([]byte(stored), &have)
	out := []appParamView{}
	for name, p := range m.Params {
		out = append(out, appParamView{Name: name, Type: p.Type, Optional: p.Optional, Default: p.Default,
			Label: p.Label, Value: have[name]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func catalogView(name, version string, m *manifest.Manifest, loc *time.Location, now time.Time) appCatalogView {
	v := appCatalogView{App: name, Version: version, Summary: m.Summary, Schedule: scheduleView(m.Schedule, "", loc, now),
		Sources: []appSourceView{}, Steps: []appMapStep{}, Params: paramsView(m, ""), Fits: []string{}}
	for n, src := range m.Sources {
		sv := appSourceView{Name: n, Label: src.Label, Actions: []string{}, Egress: append([]string{}, src.Egress...),
			SkillRuns: src.SkillRuns != nil}
		if src.AWS != nil {
			sv.Actions = append(sv.Actions, src.AWS.Actions...)
		}
		if pa := src.PaidAPI; pa != nil {
			sv.PaidAPI = &appPaidView{Source: n, Name: pa.Name, USDPerRequest: pa.USDPerRequest,
				PerRunRequests: pa.PerRunRequests, PerMonthUSD: pa.PerMonthUSD}
		}
		v.Sources = append(v.Sources, sv)
	}
	sort.Slice(v.Sources, func(i, j int) bool { return v.Sources[i].Name < v.Sources[j].Name })
	for _, st := range m.Steps {
		v.Steps = append(v.Steps, appMapStep{ID: st.ID, Kind: st.Kind, Inputs: append([]string{}, st.Inputs...),
			When: st.When, Sources: st.Sources, Files: append([]string{}, st.Files...)})
	}
	return v
}

type appPreviewSource struct {
	Name        string `json:"name"`
	Label       string `json:"label,omitempty"`
	On          bool   `json:"on"`
	AWS         bool   `json:"aws"`
	Connection  string `json:"connection,omitempty"`
	AccountID   string `json:"account_id,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Narrowed    bool   `json:"narrowed"`
	AckRequired bool   `json:"ack_required"`
	Acked       bool   `json:"acked"`
	// AckFP: the connection's current full-access acknowledgement (its
	// digest, as the Credentials view shows it), when AckRequired: what a
	// tick sends back in acked to count.
	AckFP string `json:"ack_fp,omitempty"`
	// AckWarning: the server's own full-access warning for the connection
	// (needs.FullAccessWarning), when AckRequired. The summary holds the same
	// words; the dialog shows them by the box.
	AckWarning string `json:"ack_warning,omitempty"`
}

type appPick struct {
	Source  string   `json:"source"`
	Options []string `json:"options"`
}

// appPreview is the enable / reconfirm summary (F3 reads it). NeedsHash and
// PowerDigest are what enable or reconfirm posts back, with the same acked
// ticks. PowerDigest is "" when how the app would sign in cannot be read now.
type appPreview struct {
	App         string `json:"app"`
	Version     string `json:"version"`
	NeedsHash   string `json:"needs_hash"`
	PowerDigest string `json:"power_digest"`
	// Targets are who the app would sign in as, on each connection: those of the
	// power PowerDigest is of, and none without it. Signing: as on the card.
	Targets        []appTargetView    `json:"targets"`
	Signing        []appSigningView   `json:"signing,omitempty"`
	Summary        string             `json:"summary"`
	Sources        []appPreviewSource `json:"sources"`
	Picks          []appPick          `json:"picks"`
	Unmet          []AppsProblem      `json:"unmet"`
	Actions        []string           `json:"actions"`
	Hosts          []string           `json:"hosts"`
	Agent          bool               `json:"agent"`
	Params         []appParamView     `json:"params"`
	Schedule       *appScheduleView   `json:"schedule,omitempty"`
	SSOConnections []string           `json:"sso_connections"`
	// Unattended: as on the card, for what would be turned on or confirmed. One that
	// does not work is no reason against the press: its text says what comes after.
	Unattended []apps.OwnRole `json:"unattended,omitempty"`
	// Instance says whether the app is on or waiting in this project.
	Enabled bool   `json:"enabled"`
	Paused  string `json:"paused,omitempty"`
	// Existing: the project has an instance of the app (turned off, when Enabled is false); turning it on again continues it. KeepsApproval:
	// the press goes on with the approval it has; without it the app starts with a trial again (Service.KeepsApproval).
	Existing      bool `json:"existing"`
	KeepsApproval bool `json:"keeps_approval"`
	// Rev is the project as this answer has it: what add-repos posts. GitHub
	// is what the app reads there; absent for an app that reads nothing on GitHub.
	Rev    string            `json:"rev"`
	GitHub *appPreviewGitHub `json:"github,omitempty"`
}

// previewView is the preview reply. It reads (the instance's stored values),
// never writes. pw is the power of res, empty when it is not known; at is the
// project from just before res.
func (e *AppsEngine) previewView(ctx context.Context, rt appsRoute, res *needs.Resolution, pw permission.Power, at projectAt) appPreview {
	v := appPreview{App: rt.app, Rev: at.rev, NeedsHash: res.NeedsHash, Summary: res.Summary, Sources: []appPreviewSource{},
		Picks: []appPick{}, Unmet: []AppsProblem{}, Actions: append([]string{}, res.Actions...),
		Hosts: append([]string{}, res.Hosts...), Agent: res.Agent, Params: []appParamView{}}
	for _, st := range res.Sources {
		ps := appPreviewSource{Name: st.Name, Label: st.Label, On: st.On, AWS: st.AWS,
			Connection: st.Connection, AccountID: st.AccountID, Kind: st.Kind, Narrowed: st.Narrowed,
			AckRequired: st.AckRequired, Acked: st.Acked, AckFP: st.FullAccessAck}
		if st.AckRequired {
			ps.AckWarning = needs.FullAccessWarning(st.Connection)
		}
		v.Sources = append(v.Sources, ps)
	}
	for _, p := range res.Picks {
		v.Picks = append(v.Picks, appPick{Source: p.Source, Options: append([]string{}, p.Options...)})
	}
	for _, u := range res.Unmet {
		v.Unmet = append(v.Unmet, unmetProblem(u, at.rev))
	}
	stored, hhmm := "", ""
	var confirmed store.Instance
	if in, err := e.Store.FindInstance(rt.project, rt.app); err == nil {
		stored, hhmm, v.Enabled, v.Paused = in.Params, in.ScheduleHHMM, in.Enabled, in.Paused
		v.Existing, confirmed = true, in
	}
	if cat := e.Svc.Catalog(); cat != nil {
		if a, ok := cat.Get(rt.app); ok {
			v.Version = a.Version
			v.Params = paramsView(a.Manifest, stored)
			if old, err := apps.ConfirmedManifest(confirmed); err == nil {
				v.Summary = needs.AddWidenedTools(v.Summary, old, a.Manifest)
			}
			v.Schedule = scheduleView(a.Manifest.Schedule, hhmm, e.loc(), e.now())
			if want := gitHubReads(a.Manifest); len(want) > 0 {
				v.GitHub = e.gitHubView(rt.project, res, want, at)
			}
		}
	}
	v.SSOConnections, v.Unattended = e.ssoConns(ctx, rt.project, res, &pw), e.Svc.OwnRoles(rt.app, pw)
	return v
}
