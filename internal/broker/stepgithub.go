package broker

// A code step of an app that reads GitHub asks /v1/github/token for its token, as
// git does in a session, with the step's own bearer. It gets an installation
// token for the repositories and permissions of its grant, or for fewer of the
// repositories when the App does not reach them all. As with AWS (steps.go) the
// step's permission request is asked before a token is made and again before one
// leaves. A GitHub token can be revoked, so none outlives the step: every one is
// listed until the step ends or its approval says no, and one that was made and
// is not handed out is revoked at once.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credfile"
	"github.com/culiops/culibox/internal/ghapp"
	"github.com/culiops/culibox/internal/permission"
)

// StepGitHub is one owner on GitHub whose repositories a step may read, through
// the GitHub App of its project. ClientID is the App's client id as it was
// approved.
type StepGitHub struct {
	Owner, App, ClientID string
	Repos                []string          // bare names
	Permissions          map[string]string // each "read"
}

// connection is the owner as the permission request and StepRefused name it.
func (g StepGitHub) connection() string { return g.target(nil).Connection }

// target is a token for repos as the permission request sees it.
func (g StepGitHub) target(repos []string) permission.Target {
	actions := make([]string, 0, len(g.Permissions))
	for k, v := range g.Permissions {
		actions = append(actions, k+":"+v)
	}
	return permission.GitHubTarget(g.Owner, g.App, g.ClientID, repos, actions)
}

// scope names what a token for repos may do, as the hash of a binding does for a
// session.
func (g StepGitHub) scope(repos []string) string {
	return config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: g.Owner, App: g.App, Repos: repos}}, Permissions: g.Permissions}.Hash()
}

// stepGitHub is the owners of a grant, by their names in lower case, as copies. It
// refuses an owner that the config of a project could not have for an app (its
// name, its repositories, a permission that is not a read), one that is granted
// twice, and one with no App that can be approved: a personal token is not
// limited to what an app was allowed.
func stepGitHub(grants []StepGitHub) (map[string]StepGitHub, error) {
	owners := map[string]StepGitHub{}
	for _, g := range grants {
		if len(g.Permissions) == 0 {
			return nil, fmt.Errorf("GitHub owner %q has no permission", g.Owner)
		}
		b := config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: g.Owner, App: g.App, Repos: g.Repos}}, AppPermissions: g.Permissions}
		if err := b.Validate(); err != nil {
			return nil, fmt.Errorf("GitHub owner %q: %w", g.Owner, err)
		}
		if g.target(g.Repos).Identity == "" {
			return nil, fmt.Errorf("GitHub owner %q names no App that can be approved", g.Owner)
		}
		k := strings.ToLower(g.Owner)
		if _, twice := owners[k]; twice {
			return nil, fmt.Errorf("GitHub owner %q is granted twice", g.Owner)
		}
		var repos []string // each once: GitHub does not tell them apart by letter case
		for _, r := range g.Repos {
			if !hasRepo(repos, r) {
				repos = append(repos, r)
			}
		}
		g.Repos, g.Permissions = repos, maps.Clone(g.Permissions)
		owners[k] = g
	}
	return owners, nil
}

// The kinds of a GitHubGrantError.
const (
	GitHubNotGranted   = "not_granted"   // the App, or its installation, does not have what was asked
	GitHubNotInstalled = "not_installed" // the App is not installed on the owner
)

// GitHubGrantError is why GitHub gave an app step no token for Owner. InstallURL
// is the App's install page, "" when it is not known.
type GitHubGrantError struct {
	Owner, Kind, InstallURL string
	Err                     error
}

func (e *GitHubGrantError) Error() string {
	return "GitHub gave the app no token for " + e.Owner + ": " + e.Err.Error()
}

func (e *GitHubGrantError) Unwrap() error { return e.Err }

// Lasting: the next try gets the same answer, until a person changes something on
// GitHub.
func (e *GitHubGrantError) Lasting() bool { return true }

// credRecorder is what a list of an App's repositories is written through, before
// it is read (*Audit).
type credRecorder interface{ RecordCred(CredEvent) error }

// repoLister is the part of *ghapp.Minter that says what an App reaches.
type repoLister interface {
	Repos(ctx context.Context, app, owner string) (ghapp.RepoList, error)
}

var _ repoLister = (*ghapp.Minter)(nil) // asked for at run time, so a change of it must not go unseen

// stepGitHubTime bounds what one request of a step asks of GitHub, two mints and a
// list of many pages at most, all together: the broker's server stops writing after
// 30 seconds. Not in it is what comes after the last call: two checks of the
// approval and the token's row, a moment each, or up to 5 seconds each while
// something holds the store. The reply can be lost then, which costs the step that
// one request: the token is listed and cached by then, so the next request gets it
// and the end of the step revokes it. Less time here would cut off the list of an
// App with many repositories, and the person would be told that GitHub refused.
const stepGitHubTime = 25 * time.Second

// stepNoGitHubReply is the one 403 text of a step on the GitHub route, whatever the
// reason: also when GitHub is what said no.
const stepNoGitHubReply = "this app step has no live GitHub access from this box"

// whyStepGoneGitHub is on the row of a token that was made for a step which had
// ended, or been refused, by then.
const whyStepGoneGitHub = "the app step ended, or was refused, while GitHub was asked; no token was issued"

// errListUnaudited: the App's repositories were not listed.
var errListUnaudited = errors.New("the list of the App's repositories could not be audited")

// serveStepGitHub answers /v1/github/token for an app step; handled is false when
// sid is no step's. The step is judged first, as for AWS (stepRefusal), then what
// it asks for (an owner of its grant, and one of its repositories when it names
// one), then how often it asks, then its permission request, cached token or not.
// A new token is asked about twice more, before and after its row is written.
func (b *Broker) serveStepGitHub(w http.ResponseWriter, r *http.Request, sid, nonce string, now time.Time) (handled bool) {
	if !stepIDRe.MatchString(sid) {
		return false
	}
	// Not cut off when the box hangs up, or is gone: GitHub may have made the token
	// by then, and one that nobody read cannot be revoked.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), stepGitHubTime)
	defer cancel()
	base := Row{Time: now, SessionID: sid, Tier: TierBox, Provider: ProviderGitHub}
	deny := func(o Outcome, why string) { // base as it is filled by then
		row := base
		row.Outcome, row.Error = o, why
		b.recordDenied(row)
		replyErr(w, http.StatusForbidden, stepNoGitHubReply)
	}
	sp := b.stepOf(sid)
	if sp == nil { // it ended: no session has an id of this form
		deny(OutcomeDeniedSession, whyNoStep)
		return true
	}
	base.Profile, base.Request = sp.actor, sp.approval.RequestID
	if o, why := b.stepRefusal(r, sp, nonce, now); o != "" {
		deny(o, why)
		return true
	}
	req, ok := readGitHubRequest(w, r)
	if !ok {
		return true
	}
	if !config.ValidGitHubOwner(req.Owner) || (req.Repo != "" && !config.ValidGitHubRepo(req.Repo)) {
		deny(OutcomeDeniedScope, "malformed owner or repo")
		return true
	}
	base.Subject = req.Owner // a well-formed login
	g, ok := sp.github[strings.ToLower(req.Owner)]
	if !ok {
		deny(OutcomeDeniedScope, "owner not granted")
		return true
	}
	base.Subject = g.Owner
	if req.Repo != "" && !hasRepo(g.Repos, req.Repo) {
		deny(OutcomeDeniedScope, "repo not granted")
		return true
	}
	tooMany := func(what string, limit int) {
		row := base
		row.Outcome = OutcomeRateLimited
		b.recordDenied(row)
		replyErr(w, http.StatusTooManyRequests, fmt.Sprintf("more than %d credential %s in a minute; slow down", limit, what))
	}
	b.mu.Lock()
	ok = b.allowLocked(sid, bucketStep, now)
	b.mu.Unlock()
	if !ok {
		tooMany("requests", stepRequestsPerMinute)
		return true
	}
	if !b.ghConfigured() {
		replyErr(w, http.StatusServiceUnavailable, "GitHub is not configured on this CuliBox host")
		return true
	}

	conn, key := g.connection(), ghKey{sid, strings.ToLower(g.Owner)}
	repos, missing := b.stepRepos(sp, g)
	asksFor := func() { base.Repos, base.ScopeHash, base.Narrowed = len(repos), g.scope(repos), permission.PerTask }
	asksFor()
	if err := b.allowed(sp, g.target(repos)); err != nil {
		deny(approvalOutcome(err), sanitize(err.Error()))
		return true
	}

	b.mu.Lock()
	// closing, and whether the step goes on, are tested where the mint is registered:
	// what comes after that marks it dead (see serveGitHubToken).
	at := b.now()
	c, hit := b.ghCache[key]
	switch {
	case b.closing:
		b.mu.Unlock()
		replyErr(w, http.StatusServiceUnavailable, boxClosing)
		return true
	case b.stepOf(sid) != sp || !sp.live(at):
		b.mu.Unlock()
		b.stepOver(sp, at)
		deny(OutcomeDeniedSession, whyNoStep)
		return true
	case hit && c.nonce == nonce && c.scopeKey == base.ScopeHash && c.expires.Sub(at) > ghRefreshMargin:
		b.mu.Unlock()
		b.noteUnnarrowed(sp, conn, nil)
		writeGitHubToken(w, c.token, c.expires, maps.Clone(g.Permissions), missing)
		return true
	case !b.allowNamedLocked(sid, bucketGitHubOwner, key.owner, at):
		b.mu.Unlock()
		tooMany("mints", mintsPerMinute)
		return true
	}
	fl := b.ghBeginLocked(sid)
	b.mu.Unlock()
	defer b.ghEnd(sid, fl)

	// gone answers for a step that ended, or was refused, while GitHub was asked.
	gone := func() {
		b.mu.Lock()
		closing := b.closing
		b.mu.Unlock()
		if at := b.now(); !sp.live(at) {
			b.stepOver(sp, at)
		}
		if closing {
			replyErr(w, http.StatusServiceUnavailable, boxClosing)
			return
		}
		b.ghFail(w, base, OutcomeGitHubError, http.StatusForbidden, stepNoGitHubReply, whyStepGoneGitHub)
	}
	mint := func() (ghapp.Minted, error) {
		return b.gh.Mint(ctx, ghapp.MintInput{App: g.App, Owner: g.Owner, ClientID: g.ClientID, AppStep: true,
			Repos: slices.Clone(repos), Permissions: maps.Clone(g.Permissions)})
	}
	m, err := mint()
	if se := (*ghapp.ScopeError)(nil); errors.As(err, &se) {
		// GitHub refuses all of the repositories also when the App does not reach one.
		left, rest, lerr := b.stepReposLeft(ctx, sp, g, repos)
		if lerr != nil {
			b.ghFail(w, base, OutcomeScopeError, http.StatusServiceUnavailable, boxUnaudited, lerr.Error()+": "+sanitize(se.Error()))
			return true
		}
		if len(left) > 0 {
			repos, missing = left, rest
			asksFor()
			if err := b.allowed(sp, g.target(repos)); err != nil {
				deny(approvalOutcome(err), sanitize(err.Error()))
				return true
			}
			b.mu.Lock()
			dead := fl.dead
			slot := !dead && b.allowNamedLocked(sid, bucketGitHubOwner, key.owner, b.now()) // none for a step that was forgotten
			b.mu.Unlock()
			switch {
			case dead:
				gone()
				return true
			case !slot:
				tooMany("mints", mintsPerMinute)
				return true
			}
			m, err = mint()
		}
	}
	if err != nil {
		b.stepMintFailed(w, base, sp, g, err)
		return true
	}

	base.Installation = m.InstallationID
	made, listed := issued{value: m.Value, owner: g.Owner, installation: m.InstallationID, expires: m.ExpiresAt}, false
	defer func() { // every way out of here but the last one, a panic too
		if !listed && made.value != "" {
			b.revokeAsync(sid, []issued{made})
		}
	}()
	if m.Value == "" || !m.ExpiresAt.After(b.now()) {
		made.expires = time.Time{} // not to be relied on: this clock may be the wrong one, and the token good
		b.ghFail(w, base, OutcomeGitHubError, http.StatusBadGateway,
			"GitHub returned an unusable token", "GitHub returned an empty or already-expired token")
		return true
	}
	// Asked again: the approval may have ended, or been stopped, during the mint.
	withheld := func() bool {
		err := b.allowed(sp, g.target(repos))
		if err != nil {
			b.ghFail(w, base, approvalOutcome(err), http.StatusForbidden, stepNoGitHubReply, sanitize(err.Error())+whyApprovalMint)
		}
		return err != nil
	}
	if withheld() {
		return true
	}
	row := base
	row.Outcome, row.Expires = OutcomeMinted, m.ExpiresAt
	if err := b.rec.Record(row); err != nil {
		log.Printf("broker: audit write failed (%v); GitHub token for %s withheld", err, sid) // the row holds identifiers only
		replyErr(w, http.StatusServiceUnavailable, boxUnaudited)
		return true
	}
	if withheld() { // once more: that write can wait seconds for the store
		return true
	}
	b.mu.Lock()
	// One section: a RemoveStep, a refusal or a shutdown that comes after it finds
	// the token listed, and one that came before is seen here.
	if !fl.dead && !b.closing && b.stepOf(sid) == sp && sp.live(b.now()) {
		b.ghIssued[sid] = append(b.ghIssued[sid], made)
		b.ghCache[key] = ghCached{token: m.Value, expires: m.ExpiresAt, nonce: nonce, scopeKey: base.ScopeHash}
		listed = true
	}
	b.mu.Unlock()
	if !listed {
		gone()
		return true
	}
	b.noteUnnarrowed(sp, conn, nil)
	writeGitHubToken(w, m.Value, m.ExpiresAt, maps.Clone(g.Permissions), missing)
	return true
}

// stepRepos is the repositories of g a token is asked for, and those the App did
// not reach when the step last found out. missing is never nil.
func (b *Broker) stepRepos(sp *stepPrincipal, g StepGitHub) (repos, missing []string) {
	b.steps.mu.Lock()
	gone := sp.missing[strings.ToLower(g.Owner)]
	b.steps.mu.Unlock()
	missing, repos = splitRepos(g.Repos, gone)
	return repos, missing
}

// splitRepos is the repositories that are in names, and the others. Neither is nil.
func splitRepos(repos, names []string) (in, out []string) {
	in, out = []string{}, []string{}
	for _, r := range repos {
		if hasRepo(names, r) {
			in = append(in, r)
		} else {
			out = append(out, r)
		}
	}
	return in, out
}

// stepReposLeft is what to ask for after GitHub refused a token for the
// repositories asked: those of g the App reaches now, when one of asked is not
// among them. missing are the others of g, which the step keeps. left is empty when
// no repository is why GitHub refused, or that cannot be known. A list with no
// audit row is not read (errListUnaudited).
func (b *Broker) stepReposLeft(ctx context.Context, sp *stepPrincipal, g StepGitHub, asked []string) (left, missing []string, err error) {
	l, ok := b.gh.(repoLister)
	if !ok {
		return nil, nil, nil
	}
	err = errors.New("nothing to write it with")
	if b.credRec != nil {
		err = b.credRec.RecordCred(CredEvent{Action: CredGitHubReposListed, Kind: credfile.KindGitHubApp, Actor: sp.actor, Detail: g.App + " " + g.Owner})
	}
	if err != nil {
		log.Printf("broker: audit write failed (%v); the repositories of the GitHub App were not listed for %s", err, sp.id)
		return nil, nil, errListUnaudited
	}
	list, err := l.Repos(ctx, g.App, g.Owner)
	switch {
	case err != nil:
		log.Printf("broker: listing the repositories of a GitHub App for %s: %s", sp.id, sanitize(err.Error()))
		return nil, nil, nil
	case list.Truncated: // one that is not in it may be reached all the same
		return nil, nil, nil
	}
	left, missing = splitRepos(g.Repos, list.Names)
	if _, lost := splitRepos(asked, list.Names); len(lost) == 0 || len(left) == 0 {
		return nil, nil, nil
	}
	b.steps.mu.Lock()
	sp.missing[strings.ToLower(g.Owner)] = missing
	b.steps.mu.Unlock()
	return left, missing, nil
}

// stepMintFailed answers a mint that failed. What a person has to change on GitHub
// is kept for the run (StepRefused); the box is not told of it.
func (b *Broker) stepMintFailed(w http.ResponseWriter, base Row, sp *stepPrincipal, g StepGitHub, err error) {
	why, o := &GitHubGrantError{Owner: g.Owner, Err: err}, OutcomeNotInstalled
	var se *ghapp.ScopeError
	switch {
	case errors.Is(err, ghapp.ErrNotInstalled):
		why.Kind = GitHubNotInstalled
		if ni := (*ghapp.NotInstalledError)(nil); errors.As(err, &ni) && ghapp.ValidInstallURL(ni.InstallURL) {
			why.InstallURL = ni.InstallURL
		}
	case errors.As(err, &se):
		why.Kind, o = GitHubNotGranted, OutcomeScopeError
	default:
		b.ghMintFailed(w, base, sp.id, g.Owner, err)
		return
	}
	b.noteUnnarrowed(sp, g.connection(), why)
	b.ghFail(w, base, o, http.StatusForbidden, stepNoGitHubReply, sanitize(why.Error()))
}

// stepOver is called for a request that came after sp's time: the run is told when
// it was the approval that ended, and the tokens of sp are revoked. Never call it
// with a lock held.
func (b *Broker) stepOver(sp *stepPrincipal, now time.Time) {
	if sp.ended(now) {
		b.noteRefused(sp, "", permission.ErrEnded)
	}
	b.revokeStep(sp)
}

// revokeStep takes the GitHub tokens of sp, which goes on, off the list and
// revokes them. It returns at once; the end of the step waits for it (endSteps),
// and tries those that failed once more. Never call it with a lock held.
func (b *Broker) revokeStep(sp *stepPrincipal) {
	if len(sp.github) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	toks := b.forgetGitHubLocked(sp.id)
	if len(toks) == 0 { // always so once b.closing is set: RevokeAllGitHub took them, and nothing is listed after it
		return
	}
	done, earlier := make(chan struct{}), sp.revoking
	sp.revoking = done
	b.revokeWG.Add(1) // see revokeAsync
	go func() {
		defer b.revokeWG.Done()
		defer close(done)
		failed := b.revokeTogether(context.Background(), sp.id, toks)
		b.mu.Lock()
		sp.unrevoked = append(sp.unrevoked, failed...)
		b.mu.Unlock()
		if earlier != nil {
			<-earlier
		}
	}()
}

// revokeTogether is revokeTokens with every call at the same time, so that all of
// them take the time of one (ghTokenTimeout).
func (b *Broker) revokeTogether(ctx context.Context, sid string, toks []issued) (failed []issued) {
	var mu sync.Mutex
	var all sync.WaitGroup
	for _, t := range toks {
		all.Go(func() {
			f := b.revokeTokens(ctx, sid, []issued{t})
			mu.Lock()
			defer mu.Unlock()
			failed = append(failed, f...)
		})
	}
	all.Wait()
	return failed
}

// endingStep is a step that was taken out of the registry, with the GitHub tokens
// that were on the list then.
type endingStep struct {
	sp   *stepPrincipal
	toks []issued
}

// endSteps ends the steps that pick chooses. It returns when the GitHub tokens they
// were given are revoked, or could not be in the time of one call for all of them
// (ghTokenTimeout), so that nothing that starts next runs beside a token that still
// works. Never call it with a lock held.
//
// A step leaves the registry and its tokens leave the list in one section of b.mu.
// Every route forgets an id it does not find (Forget), so a request between the two
// would take the tokens, and nothing here would know of their revoke.
func (b *Broker) endSteps(pick func(*stepPrincipal) bool) {
	var ends []endingStep
	b.mu.Lock()
	b.steps.mu.Lock()
	for id, sp := range b.steps.steps {
		if pick(sp) {
			delete(b.steps.steps, id)
			ends = append(ends, endingStep{sp, b.forgetGitHubLocked(id)})
		}
	}
	b.steps.mu.Unlock()
	if len(ends) > 0 && !b.closing { // as in revokeAsync; at a shutdown the caller alone waits
		b.revokeWG.Add(1)
		defer b.revokeWG.Done()
	}
	b.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), b.ghTokenTimeout)
	defer cancel()
	var all sync.WaitGroup
	for _, e := range ends {
		b.Forget(e.sp.id)
		if len(e.sp.github) == 0 {
			continue
		}
		all.Go(func() { b.revokeTogether(ctx, e.sp.id, e.toks) })
		all.Go(func() { b.revokeAgain(ctx, e.sp) })
	}
	all.Wait()
}

// revokeAgain waits for the revokes that a no began while sp ran (each has its own
// limit), and tries those that failed once more in what is left of ctx.
func (b *Broker) revokeAgain(ctx context.Context, sp *stepPrincipal) {
	b.mu.Lock()
	began := sp.revoking // no other begins: nothing is listed for a step that ended
	b.mu.Unlock()
	if began == nil {
		return
	}
	<-began
	b.mu.Lock()
	failed := sp.unrevoked
	sp.unrevoked = nil
	b.mu.Unlock()
	if ctx.Err() == nil { // else no call would be made, and each has its row
		b.revokeTogether(ctx, sp.id, failed)
	}
}
