package unattended

import (
	"bytes"
	"cmp"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/awsscope"
	"github.com/culiops/culibox/internal/config"
)

// The steps of Check, in order.
const (
	StepSignIn   = "sign_in"
	StepAnchor   = "anchor"
	StepProfile  = "profile"
	StepRoles    = "roles"
	StepWindows  = "write_windows"
	StepOthers   = "other_profiles"
	StepSessions = "sessions"
)

// Step is one line of a check, in words: what holds, or what is wrong and what
// to do about it.
type Step struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
	Text string `json:"text"`
}

// UnpinnedRole is a role that CuliBox's certificate could open through a
// profile that is not CuliBox's.
type UnpinnedRole struct {
	ARN      string   `json:"arn"`
	Profiles []string `json:"profiles"`
	Why      string   `json:"why"`
}

// Report is the answer of Check. The first step that fails is the last one.
type Report struct {
	OK       bool           `json:"ok"`
	Steps    []Step         `json:"steps"`
	Unpinned []UnpinnedRole `json:"unpinned,omitempty"` // each needs the person's yes
	// Notes are sentences to show with a check that passed: what it cannot test,
	// and who else can change what it found. The digest covers them.
	Notes []string `json:"notes,omitempty"`
	// Apps and File are what was checked, and what Digest is made of. The page
	// draws these and not the ones of a View, which is of another moment.
	Apps []AppView `json:"apps"`
	File string    `json:"file"`
	// Digest names everything a Turn on after this report approves; "" when the
	// check failed.
	Digest string `json:"digest,omitempty"`
	// Changed: it is on, and this is not what was approved, so Turn on accepts it
	// as it is now. False says that a Turn on would do nothing, or that it is not
	// on.
	Changed bool `json:"changed"`
	// Stops: it is on, the check failed, and the weekly check would stop the apps
	// for what AWS has now. False also when that is not known.
	Stops bool `json:"stops"`
}

// failure is a step that did not pass. unread says that AWS could not be asked,
// which says nothing about what is there.
type failure struct {
	step, text string
	unread     bool
	gone       bool // an ARN that was asked for is not there
	// less: what was found lets nobody do more than was approved, only less. It
	// may be an odd answer of AWS, or be over in an hour. Without a word about
	// it a difference counts as more.
	less bool
}

func (f *failure) onlyLess() *failure { f.less = true; return f }

// stops reports whether the weekly check stops the apps for this: a difference,
// and not a read that failed. For one that is only less it looks a second time.
func (f *failure) stops() bool { return f != nil && !f.unread }

func failed(step, format string, args ...any) *failure {
	return &failure{step: step, text: fmt.Sprintf(format, args...)}
}

// unread puts a failed read into words. What AWS said is reduced to its code:
// the text can name a person and paths of this computer.
func unread(ctx context.Context, step, what string, err error) *failure {
	f := &failure{step: step, unread: true}
	code := awsCode(err)
	switch {
	case ctx.Err() != nil:
		f.text = fmt.Sprintf("Reading %s from AWS took too long. Press Check again.", what)
	case strings.HasPrefix(code, "AccessDenied") || code == "UnauthorizedOperation":
		f.text = fmt.Sprintf("AWS does not let this connection read %s. Its read role needs AWS's ReadOnlyAccess policy; then press Check again.", what)
	case strings.HasPrefix(code, "ExpiredToken"):
		f.text = fmt.Sprintf("The AWS sign-in ended while reading %s. Sign in again, then press Check again.", what)
	case code != "":
		f.text = fmt.Sprintf("AWS could not give %s (%s). Press Check again.", what, printable(code))
	default:
		f.text = fmt.Sprintf("CuliBox could not read %s from AWS. Press Check again.", what)
	}
	return f
}

// expected is what the account should hold. anchor and profile are ARNs to look
// at; "" finds them by the names the file gives them.
type expected struct {
	st    State // the setup: its id, account and region
	conns []config.AWSConnection
	roles []AppRole
	// also are roles that may be missing. One that is there has to be exact too.
	also            []AppRole
	certPEM         string
	anchor, profile string
}

// found is what a check read, as far as a Turn on needs it.
type found struct {
	Anchor, Profile string
	Unpinned        []UnpinnedRole
	Notes           []string
	Noted           Noted
}

func (e expected) where() string { return "account " + e.st.Account + ", region " + e.st.Region }

func (e expected) name() string { return "agentbox-apps-" + e.st.ID }

const applyFile = "Apply the current file, then press Check again."

// readOnly runs every step that only reads: 2 to 6. pass is called for each
// that holds.
func (e expected) readOnly(ctx context.Context, r AccountReader, pass func(step, text string)) (found, *failure) {
	var f found
	var fail *failure
	if f.Anchor, fail = e.checkAnchor(ctx, r); fail != nil {
		return f, fail
	}
	pass(StepAnchor, "The trust anchor holds CuliBox's certificate and no other.")
	profiles, err := r.Profiles(ctx)
	if err != nil {
		return f, unread(ctx, StepProfile, "the Roles Anywhere profiles", err)
	}
	ours, fail := e.checkProfile(profiles)
	if fail != nil {
		return f, fail
	}
	f.Profile = ours.ARN
	pass(StepProfile, "The profile gives 15 minutes and opens only the roles of the file.")
	if f.Noted.From, fail = e.checkRoles(ctx, r, ours, f.Anchor); fail != nil {
		return f, fail
	}
	var from []string
	for _, list := range f.Noted.From {
		from = append(from, list...)
	}
	slices.Sort(from)
	if from = slices.Compact(from); len(from) > 0 {
		f.Notes = append(f.Notes, "The file's only_from lets the apps read only from "+strings.Join(from, ", ")+". CuliBox cannot see which address AWS sees, so this is not tested: if it is wrong, AWS refuses the apps' reads.")
	}
	pass(StepRoles, "Each app's role is exactly the one in the file.")
	if fail := e.checkWindows(ctx, r); fail != nil {
		return f, fail
	}
	pass(StepWindows, "No write window in this account can change any of this.")
	// Every anchor, not only ours: another one with our certificate opens what is
	// pinned to it.
	anchors, err := r.TrustAnchors(ctx)
	if err != nil {
		return f, unread(ctx, StepOthers, "the trust anchors", err)
	}
	twins := e.twins(anchors, f.Anchor)
	if f.Unpinned, fail = e.checkOthers(ctx, r, profiles, ours.ARN, func(arn string) string { return e.passes(arn, f.Anchor, anchors) }); fail != nil {
		return f, fail
	}
	for _, a := range twins {
		f.Noted.Anchors = append(f.Noted.Anchors, a.ARN)
		f.Notes = append(f.Notes, "The trust anchor "+printable(a.Name)+" ("+a.ARN+") also accepts CuliBox's certificate, and the file did not make it. Find out who did, and delete it if nobody needs it.")
	}
	if len(f.Unpinned) == 0 && len(twins) == 0 {
		pass(StepOthers, "No other profile in this region opens a role to CuliBox's certificate.")
	} else if len(f.Unpinned) == 0 {
		pass(StepOthers, "Another trust anchor accepts CuliBox's certificate, but no other profile opens a role to it.")
	} else {
		pass(StepOthers, "Other profiles open roles to CuliBox's certificate. Pin them, or accept each one below.")
	}
	return f, nil
}

// inPlace reports whether a Roles Anywhere ARN is of this kind, and in the
// setup's partition, region and account.
func (st State) inPlace(arn, kind string) bool {
	m := rolesAnywhereRE.FindStringSubmatch(arn)
	return m != nil && m[1] == st.Partition && m[2] == st.Region && m[3] == st.Account && m[4] == kind
}

func (e expected) checkAnchor(ctx context.Context, r AccountReader) (string, *failure) {
	var a TrustAnchor
	if e.anchor != "" {
		var err error
		a, err = r.TrustAnchor(ctx, e.anchor)
		if NotFound(err) {
			f := failed(StepAnchor, "AWS has no trust anchor %s in %s. %s", e.anchor, e.where(), applyFile)
			f.gone = true
			return "", f.onlyLess()
		} else if err != nil {
			return "", unread(ctx, StepAnchor, "the trust anchor", err)
		}
	} else {
		all, err := r.TrustAnchors(ctx)
		if err != nil {
			return "", unread(ctx, StepAnchor, "the trust anchors", err)
		}
		all = slices.DeleteFunc(all, func(a TrustAnchor) bool { return a.Name != e.name() })
		if len(all) == 0 {
			return "", failed(StepAnchor, "There is no trust anchor named %s in %s. Apply the file there, then press Check again.", e.name(), e.where())
		}
		if len(all) > 1 {
			return "", failed(StepAnchor, "There are %d trust anchors named %s in %s. Delete the ones the file did not make, then press Check again.", len(all), e.name(), e.where())
		}
		a = all[0]
	}
	switch {
	case !e.st.inPlace(a.ARN, "trust-anchor"):
		return "", failed(StepAnchor, "The trust anchor is not in %s.", e.where())
	case !a.Enabled:
		return "", failed(StepAnchor, "The trust anchor %s is disabled in AWS. Enable it, then press Check again.", e.name()).onlyLess()
	case !oneCert(a.Bundle, e.certPEM):
		f := failed(StepAnchor, "The trust anchor %s does not hold exactly one certificate, CuliBox's own. Someone may have added another one: look at who changed it in CloudTrail. %s", e.name(), applyFile)
		f.less = strings.TrimSpace(a.Bundle) == ""
		return "", f
	}
	return a.ARN, nil
}

// oneCert reports whether an anchor's bundle is our certificate and not a byte
// more. Only white space may differ.
func oneCert(bundle, ours string) bool {
	bare := func(s string) string { return strings.Join(strings.Fields(s), "") }
	return ours != "" && bare(bundle) == bare(ours)
}

func (e expected) checkProfile(all []Profile) (Profile, *failure) {
	mine := slices.DeleteFunc(slices.Clone(all), func(p Profile) bool {
		if e.profile != "" {
			return p.ARN != e.profile
		}
		return p.Name != e.name()
	})
	if len(mine) == 0 {
		f := failed(StepProfile, "There is no profile named %s in %s: the file was not applied completely. %s", e.name(), e.where(), applyFile)
		f.gone = e.profile != ""
		return Profile{}, f.onlyLess()
	}
	if len(mine) > 1 {
		return Profile{}, failed(StepProfile, "There are %d profiles named %s in %s. Delete the ones the file did not make, then press Check again.", len(mine), e.name(), e.where())
	}
	p := mine[0]
	switch {
	case !e.st.inPlace(p.ARN, "profile"):
		return Profile{}, failed(StepProfile, "The profile is not in %s.", e.where())
	case !p.Enabled:
		return Profile{}, failed(StepProfile, "The profile %s is disabled in AWS. Enable it, then press Check again.", e.name()).onlyLess()
	case p.Seconds != sessionSeconds:
		f := failed(StepProfile, "The profile %s gives sessions of %d seconds, not %d. %s", e.name(), p.Seconds, sessionSeconds, applyFile)
		f.less = p.Seconds < sessionSeconds
		return Profile{}, f
	}
	if what := p.extra(); what != "" {
		return Profile{}, failed(StepProfile, "The profile %s has %s, which the file does not set. Someone changed it after the file made it. %s", e.name(), what, applyFile)
	}
	for _, arn := range p.Roles {
		if !slices.ContainsFunc(slices.Concat(e.roles, e.also), func(r AppRole) bool { return e.st.roleARN(r) == arn }) {
			return Profile{}, failed(StepProfile, "The profile %s opens %s, which is not in the current file. %s", e.name(), arn, applyFile)
		}
	}
	return p, nil
}

// defaultMappings is what AWS gives a new profile (the AWS guide, "Default
// mapping behavior").
var defaultMappings = []string{"x509Issuer/*", "x509SAN/DNS", "x509SAN/Name/*", "x509SAN/URI", "x509Subject/*"}

// extra is what a profile has and the file did not make, "" for nothing. No
// mapping at all is left to the sessions step: without the app's name in the
// tags AWS refuses every one.
func (p Profile) extra() string {
	mappings := slices.Sorted(slices.Values(p.Mappings))
	switch {
	case p.SessionPolicy != "":
		return "a session policy"
	case len(p.Policies) > 0:
		return "managed session policies"
	case len(mappings) > 0 && !slices.Equal(mappings, defaultMappings):
		return "other rules for what of a certificate becomes a tag"
	case p.OwnNames:
		return "the setting that lets a caller name its session"
	}
	return ""
}

// checkRoles compares every app's role with the file. from are the addresses
// that only_from holds each role to, for every role that is there.
func (e expected) checkRoles(ctx context.Context, r AccountReader, ours Profile, anchor string) (from map[string][]string, _ *failure) {
	type answer struct {
		from    []string
		missing bool
		wrong   string
		less    bool
		err     error
	}
	roles := slices.Concat(e.roles, e.also)
	got := make([]answer, len(roles))
	each(len(roles), func(i int) {
		role, a := roles[i], &got[i]
		name := role.Name(e.st.ID)
		have, err := r.Role(ctx, name)
		if NotFound(err) || err == nil && have.ARN != e.st.roleARN(role) || !slices.Contains(ours.Roles, e.st.roleARN(role)) {
			a.missing = true
			return
		}
		policies, polErr := r.RolePolicies(ctx, name)
		if a.err = errors.Join(err, polErr); a.err != nil {
			return
		}
		switch {
		case !trustIs(have.Trust, anchor, role.App):
			a.wrong = "another trust policy"
		case have.Boundary != "":
			a.wrong = "a permissions boundary, which the file does not set"
		case slices.ContainsFunc(policies, func(p awsprobe.RolePolicy) bool { return p.ARN != "" }):
			a.wrong = "a policy attached that the file does not have"
		case len(policies) != 1:
			a.wrong, a.less = fmt.Sprintf("%d policies, not one", len(policies)), len(policies) == 0
		default:
			var same bool
			if a.from, same = readsAre(policies[0].Doc, role.Actions); !same {
				a.wrong = "another list of reads"
			}
		}
	})
	var missing []string
	for i, a := range got {
		if a.err != nil {
			return nil, unread(ctx, StepRoles, "the role "+roles[i].Name(e.st.ID), a.err)
		}
		if a.missing && i < len(e.roles) {
			missing = append(missing, roles[i].App)
		}
	}
	changed := func(i int) *failure {
		return failed(StepRoles, "The role %s of the app %s has %s. Someone changed it after the file made it. %s", roles[i].Name(e.st.ID), roles[i].App, got[i].wrong, applyFile)
	}
	// What gives more comes first: it must not hide behind what gives less.
	for i, a := range got {
		if a.wrong != "" && !a.less {
			return nil, changed(i)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return nil, failed(StepRoles, "AWS has no role with the current reads for: %s. The file that was applied is older or was not applied completely. %s", strings.Join(slices.Compact(missing), ", "), applyFile).onlyLess()
	}
	from = map[string][]string{}
	for i, a := range got {
		if a.missing {
			continue
		}
		if a.wrong != "" {
			return nil, changed(i).onlyLess()
		}
		if len(a.from) > 0 && !slices.ContainsFunc(a.from, public) {
			return nil, failed(StepRoles, "The file's only_from holds the app %s to %s. No address there is one that AWS can see, so AWS would refuse every read. Correct only_from in the file. %s", roles[i].App, strings.Join(a.from, ", "), applyFile).onlyLess()
		}
		from[e.st.roleARN(roles[i])] = a.from
	}
	return from, nil
}

// changed says what of the notes at Turn on does not hold any more. An anchor
// that went away, and a role that was not applied then, are no change.
func (n Noted) changed(st State, now Noted) *failure {
	const accept = ", or press Check and Turn on to accept it as it is."
	for _, arn := range now.Anchors {
		if !slices.Contains(n.Anchors, arn) {
			return failed(StepOthers, "The trust anchor %s accepts CuliBox's certificate, and it did not when this was turned on. Find out who made or enabled it and delete it%s", arn, accept)
		}
	}
	var narrower *failure
	for _, r := range st.Applied {
		arn := st.roleARN(r)
		list, there := now.From[arn]
		less := within(list, n.From[arn])
		if !there || less && within(n.From[arn], list) {
			continue // the same addresses, however they are written
		}
		f := failed(StepRoles, "The app %s could read from %s when this was turned on, and now from %s. Correct only_from in the file and apply it%s", r.App, addresses(n.From[arn]), addresses(list), accept)
		if !less {
			return f
		}
		if narrower == nil {
			narrower = f.onlyLess()
		}
	}
	return narrower
}

func addresses(from []string) string {
	if len(from) == 0 {
		return "any address"
	}
	return strings.Join(from, ", ") + " only"
}

// within reports whether every address of now is one of was. An empty list is
// every address.
func within(now, was []string) bool {
	if len(was) == 0 || len(now) == 0 {
		return len(was) == 0
	}
	return !slices.ContainsFunc(now, func(n string) bool {
		return !slices.ContainsFunc(was, func(w string) bool { return n == w || holdsRange(w, n) })
	})
}

// holdsRange reports whether the address range outer holds inner.
func holdsRange(outer, inner string) bool {
	o, err := addressRange(outer)
	i, innerErr := addressRange(inner)
	return err == nil && innerErr == nil && o.Bits() <= i.Bits() && o.Masked().Contains(i.Addr())
}

func addressRange(s string) (netip.Prefix, error) {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p, nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(a, a.BitLen()), nil
}

// public reports whether an address range can hold an address of the internet:
// the calls come over it, so a range of a private network never matches.
func public(from string) bool {
	p, err := addressRange(from)
	if err != nil {
		return true // not understood: the note says that it is not tested
	}
	for _, private := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "127.0.0.0/8", "169.254.0.0/16", "fc00::/7", "fe80::/10", "::1/128"} {
		n := netip.MustParsePrefix(private)
		if p.Bits() >= n.Bits() && n.Contains(p.Addr()) {
			return false
		}
	}
	return true
}

const (
	guardrailPolicy = "agentbox-write-guardrail"
	boundaryPolicy  = "agentbox-workload-boundary"
	applyAgentRole  = "Run terraform apply in docs/aws/agent-role with its current files, then press Check again. The file on this page does not change that."
)

// checkWindows asks whether a write window of any connection of this account,
// or a workload one of them made, could change what lets the apps in. It judges
// a write role as a grant does (broker.CheckAppTrust), or stricter: a role that
// passes here gets its windows. A role that carries the workload boundary counts
// also when no connection has allow_iam any more: a window may still change that
// workload's code, and no grant looks at it.
func (e expected) checkWindows(ctx context.Context, r AccountReader) *failure {
	type writer struct {
		arn, conn     string
		allowIAM, own bool // own: the file on the page puts a policy on it
		policies      []awsprobe.RolePolicy
		err           error
	}
	var writers []writer
	for _, c := range e.conns {
		if c.Elevate == nil || awsscope.AccountOf(c.Elevate.RoleARN) != e.st.Account || awsscope.PartitionOf(c.Elevate.RoleARN) != e.st.Partition {
			continue
		}
		conn := "the connection " + c.Name
		if c.Name == "" {
			conn = "a project with its own AWS settings"
		}
		i := slices.IndexFunc(writers, func(w writer) bool { return w.arn == c.Elevate.RoleARN })
		if i < 0 {
			i, writers = len(writers), append(writers, writer{arn: c.Elevate.RoleARN, conn: conn})
		}
		writers[i].allowIAM = writers[i].allowIAM || c.Elevate.AllowIAM
		writers[i].own = writers[i].own || c.Name == e.st.Connection
	}
	each(len(writers), func(i int) {
		writers[i].policies, writers[i].err = r.RolePolicies(ctx, tfRoleName(writers[i].arn))
	})

	base := "arn:" + e.st.Partition + ":iam::" + e.st.Account + ":policy/"
	// For each boundary, the lists of policies of which it has to keep one
	// attached. A boundary that is required has to exist; of the others only one
	// that somebody carries counts.
	keep, required := map[string][][]string{base + boundaryPolicy: nil}, map[string]bool{}
	var goods [][]string
	for _, w := range writers {
		if NotFound(w.err) {
			return failed(StepWindows, "%s names the write role %s, which AWS does not have. Take it off the connection, or create it with docs/aws/agent-role.", capital(w.conn), w.arn).onlyLess()
		} else if w.err != nil {
			return unread(ctx, StepWindows, "the policies of the write role "+w.arn, w.err)
		}
		good, _, _ := TrustPolicies(w.policies, e.st.Partition, e.st.Account)
		if len(good) == 0 {
			fix := applyAgentRole
			if w.own && !w.allowIAM {
				fix = applyFile
			}
			return failed(StepWindows, "A write window through %s can still change this: its write role %s has no policy that forbids it. %s", w.conn, w.arn, fix)
		}
		goods = append(goods, good)
		docs := make([]string, len(w.policies))
		for i, p := range w.policies {
			docs[i] = p.Doc
			if arn, ok := awsprobe.BoundaryRequiredARN(docs[i : i+1]); ok {
				if _, seen := keep[arn]; !seen {
					keep[arn] = nil
				}
			}
		}
		if !w.allowIAM {
			continue
		}
		// A window that makes roles acts through them too. One policy has to
		// keep the trust and limit those roles, and the boundary has to keep
		// that same policy.
		var limit []string
		arn, ok := awsprobe.BoundaryRequiredARN(docs)
		if ok {
			limit, _, _ = BoundaryRequired(w.policies, good, arn)
		}
		if len(limit) == 0 {
			return failed(StepWindows, "%s lets agents change IAM, but no policy that stays on its write role %s limits the roles they make. %s", capital(w.conn), w.arn, applyAgentRole)
		}
		keep[arn], required[arn] = append(keep[arn], limit), true
	}
	if len(goods) == 0 {
		// Nothing can write, but an earlier workload may be left. The boundary
		// has to keep the guardrail, the one policy it names.
		goods = [][]string{{base + guardrailPolicy}}
	}
	for _, arn := range sortedKeys(keep) {
		if !required[arn] {
			used, err := r.Bounded(ctx, arn)
			if err != nil && !NotFound(err) {
				return unread(ctx, StepWindows, "who has the boundary "+arn, err)
			}
			if !used {
				continue
			}
		}
		doc, err := r.ManagedPolicyDoc(ctx, arn)
		if NotFound(err) {
			return failed(StepWindows, "Agents may change IAM in this account, but the policy %s, which limits the roles they make, does not exist. %s", arn, applyAgentRole)
		} else if err != nil {
			return unread(ctx, StepWindows, "the policy "+arn, err)
		}
		for _, good := range slices.Concat(goods, keep[arn]) {
			if missing, err := BoundaryKept(awsprobe.RolePolicy{ARN: arn, Doc: doc}, good, e.st.Partition, e.st.Account); err != nil || len(missing) > 0 {
				return failed(StepWindows, "Roles that agents made in this account can still change this: the policy %s or the guardrail is an older one. %s", arn, applyAgentRole)
			}
		}
	}
	return nil
}

// checkOthers lists the roles that our certificate could open through another
// profile. Only this region counts: a session needs a trust anchor and a
// profile of one region, and our certificate is in the anchor of this one.
// passes says why a pin to an anchor does not keep our certificate out.
//
// A role that is on a list but does not exist counts: whoever makes a role of
// that name later decides who opens it.
func (e expected) checkOthers(ctx context.Context, r AccountReader, all []Profile, ours string, passes func(string) string) ([]UnpinnedRole, *failure) {
	listed := map[string][]string{}
	for _, p := range all {
		if p.ARN == ours {
			continue
		}
		for _, arn := range p.Roles {
			listed[arn] = append(listed[arn], printable(p.Name))
		}
	}
	arns := sortedKeys(listed)
	why, errs := make([]string, len(arns)), make([]error, len(arns))
	each(len(arns), func(i int) {
		role, err := r.Role(ctx, tfRoleName(arns[i]))
		switch {
		case NotFound(err) || err == nil && role.ARN != arns[i]:
			why[i] = "the role does not exist, and a new one with this name would be open"
		case err != nil:
			errs[i] = err
		default:
			why[i] = openTo(role.Trust, passes)
		}
	})
	var out []UnpinnedRole
	for i, arn := range arns {
		if errs[i] != nil {
			return nil, unread(ctx, StepOthers, "the role "+arn, errs[i])
		}
		if why[i] != "" {
			slices.Sort(listed[arn])
			out = append(out, UnpinnedRole{ARN: arn, Profiles: slices.Compact(listed[arn]), Why: why[i]})
		}
	}
	return out, nil
}

// twins are the enabled anchors beside ours that accept our certificate, by ARN:
// AWS lists them in no order that it promises, and the digest covers them.
func (e expected) twins(all []TrustAnchor, ours string) []TrustAnchor {
	out := slices.DeleteFunc(slices.Clone(all), func(a TrustAnchor) bool {
		holds, _ := holdsCert(a.Bundle, e.certPEM)
		return a.ARN == ours || !a.Enabled || !holds
	})
	slices.SortFunc(out, func(a, b TrustAnchor) int { return cmp.Compare(a.ARN, b.ARN) })
	return out
}

// passes says why a trust policy that accepts this anchor may accept our
// certificate, "" when it does not. An anchor that is off counts as if it were
// on: whoever turns it on asks nobody here.
func (e expected) passes(arn, ours string, all []TrustAnchor) string {
	if arn == ours {
		return "it accepts CuliBox's own trust anchor"
	}
	if !e.st.inPlace(arn, "trust-anchor") {
		return "" // of another region or account, which no profile here can be used with
	}
	i := slices.IndexFunc(all, func(a TrustAnchor) bool { return a.ARN == arn })
	if i < 0 {
		return "it accepts a trust anchor that does not exist"
	}
	if all[i].PrivateCA {
		return "" // it accepts what that CA signs, and ours is no part of it
	}
	switch holds, readable := holdsCert(all[i].Bundle, e.certPEM); {
	case !readable:
		return "it accepts the trust anchor " + printable(all[i].Name) + ", whose certificates cannot be read"
	case holds:
		return "it accepts the trust anchor " + printable(all[i].Name) + ", which also holds CuliBox's certificate"
	}
	return ""
}

// holdsCert reports whether a bundle has our certificate, or another one for our
// key. readable is false when anything in it is not a certificate.
func holdsCert(bundle, ours string) (holds, readable bool) {
	block, _ := pem.Decode([]byte(ours))
	if block == nil {
		return false, false
	}
	mine, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return false, false
	}
	n := 0
	for rest := strings.TrimSpace(bundle); rest != ""; n++ {
		block, next := pem.Decode([]byte(rest))
		if block == nil || block.Type != certBlock || !strings.HasPrefix(rest, "-----BEGIN") {
			return holds, false
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return holds, false
		}
		holds = holds || bytes.Equal(c.RawSubjectPublicKeyInfo, mine.RawSubjectPublicKeyInfo)
		rest = strings.TrimSpace(string(next))
	}
	return holds, n > 0
}

// each runs f for 0 to n-1, a few at a time: IAM answers from one region, so
// one after another would take seconds for a handful of roles.
func each(n int, f func(i int)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i := range n {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			f(i)
		}()
	}
	wg.Wait()
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func capital(s string) string { return strings.ToUpper(s[:1]) + s[1:] }
