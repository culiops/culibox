package unattended

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/unattended/rafake"
)

const guardARN = iamARN + "policy/agentbox-write-guardrail"
const boundARN = iamARN + "policy/agentbox-workload-boundary"

// oldBoundary is the boundary before it knew of any of this.
const oldBoundary = `{"Statement":[{"Effect":"Allow","Action":"*","Resource":"*"},{"Effect":"Deny","Action":"iam:CreateAccessKey","Resource":"*"}]}`

func appRoleOf(g *rig, app string) (arn, name string) {
	g.t.Helper()
	for a := range g.aws.trust {
		if strings.Contains(a, "agentbox-app-"+app+"-") {
			return a, tfRoleName(a)
		}
	}
	g.t.Fatalf("no role of %s", app)
	return "", ""
}

// Each line of the check fails alone, under its own name and with words that
// name the thing. A wrong account must never pass.
func TestCheckRefuses(t *testing.T) {
	guarded := func(g *rig, role string) {
		g.aws.policies[role] = append(g.aws.policies[role], awsprobe.RolePolicy{ARN: guardARN, Doc: trustTemplate(g.t, "guardrail", false)})
	}
	second := func(g *rig, c config.AWSConnection) {
		c.Name = "second"
		c.Elevate = &config.AWSElevate{RoleARN: iamARN + "role/team-write", AllowIAM: c.Elevate.AllowIAM}
		g.conns = append(g.conns, c)
		g.aws.policies["team-write"] = nil
	}
	for name, c := range map[string]struct {
		change func(g *rig)
		step   string
		words  string
	}{
		"nobody signed in": {func(g *rig) { g.signedIn = false }, StepSignIn, "Sign in"},

		"nothing applied":          {func(g *rig) { g.aws.anchors, g.aws.profiles = nil, nil }, StepAnchor, "region eu-west-1"},
		"anchor disabled":          {func(g *rig) { g.aws.anchors[0].Enabled = false }, StepAnchor, "disabled"},
		"second certificate":       {func(g *rig) { g.aws.anchors[0].Bundle += anotherCert(g.t) }, StepAnchor, "exactly one"},
		"second certificate first": {func(g *rig) { g.aws.anchors[0].Bundle = anotherCert(g.t) + g.aws.anchors[0].Bundle }, StepAnchor, "exactly one"},
		"another certificate":      {func(g *rig) { g.aws.anchors[0].Bundle = anotherCert(g.t) }, StepAnchor, "exactly one"},
		"not a bundle":             {func(g *rig) { g.aws.anchors[0].Bundle = "" }, StepAnchor, "exactly one"},
		"applied in another region": {func(g *rig) {
			g.aws.anchors[0].ARN = strings.Replace(g.aws.anchors[0].ARN, rigRegion, "us-east-1", 1)
		}, StepAnchor, "eu-west-1"},
		"two anchors of that name": {func(g *rig) { g.aws.anchors = append(g.aws.anchors, g.aws.anchors[0]) }, StepAnchor, "2 trust anchors"},
		"anchors not readable":     {func(g *rig) { g.aws.deny["anchors"] = errDenied }, StepAnchor, "ReadOnlyAccess"},

		"only the anchor":    {func(g *rig) { g.aws.profiles = nil }, StepProfile, "not applied completely"},
		"profile disabled":   {func(g *rig) { g.aws.profiles[0].Enabled = false }, StepProfile, "disabled"},
		"profile of an hour": {func(g *rig) { g.aws.profiles[0].Seconds = 3600 }, StepProfile, "3600"},
		"profile with another role": {func(g *rig) {
			g.aws.profiles[0].Roles = append(g.aws.profiles[0].Roles, iamARN+"role/admin")
		}, StepProfile, "role/admin"},
		"two profiles of that name": {func(g *rig) {
			p := g.aws.profiles[0]
			p.ARN = g.aws.arn("profile")
			g.aws.profiles = append(g.aws.profiles, p)
		}, StepProfile, "2 profiles"},
		"profile in another region": {func(g *rig) {
			g.aws.profiles[0].ARN = strings.Replace(g.aws.profiles[0].ARN, rigRegion, "us-east-1", 1)
		}, StepProfile, "eu-west-1"},
		"session policy":           {func(g *rig) { g.aws.profiles[0].SessionPolicy = "{}" }, StepProfile, "a session policy"},
		"managed session policies": {func(g *rig) { g.aws.profiles[0].Policies = []string{"arn:aws:iam::aws:policy/ReadOnlyAccess"} }, StepProfile, "managed session policies"},
		"another mapping":          {func(g *rig) { g.aws.profiles[0].Mappings[0] = "x509Subject/CN" }, StepProfile, "becomes a tag"},
		"own session names":        {func(g *rig) { g.aws.profiles[0].OwnNames = true }, StepProfile, "name its session"},
		"profiles not readable":    {func(g *rig) { g.aws.deny["profiles"] = errDenied }, StepProfile, "ReadOnlyAccess"},

		"an older list": {func(g *rig) { g.apps[0].Actions = reads5 }, StepProfile, "not in the current file"},
		"a new app":     {func(g *rig) { g.app("web", "newapp", reads3, "trial") }, StepRoles, "newapp"},
		"role gone": {func(g *rig) {
			arn, _ := appRoleOf(g, "1cost")
			delete(g.aws.trust, arn)
		}, StepRoles, "1cost"},
		"role not on the profile": {func(g *rig) {
			arn, _ := appRoleOf(g, "idle")
			g.aws.profiles[0].Roles = slices.DeleteFunc(g.aws.profiles[0].Roles, func(r string) bool { return r == arn })
		}, StepRoles, "idle"},
		"extra inline policy": {func(g *rig) {
			_, n := appRoleOf(g, "1cost")
			g.aws.policies[n] = append(g.aws.policies[n], awsprobe.RolePolicy{Doc: `{"Statement":{"Effect":"Allow","Action":"s3:GetObject","Resource":"*"}}`})
		}, StepRoles, "2 policies"},
		"attached policy": {func(g *rig) {
			_, n := appRoleOf(g, "1cost")
			g.aws.policies[n] = append(g.aws.policies[n], awsprobe.RolePolicy{ARN: "arn:aws:iam::aws:policy/ReadOnlyAccess", Doc: "{}"})
		}, StepRoles, "attached"},
		"wider policy": {func(g *rig) {
			_, n := appRoleOf(g, "1cost")
			g.aws.policies[n][0].Doc = strings.Replace(g.aws.policies[n][0].Doc, "ec2:DescribeVolumes", "ec2:*", 1)
		}, StepRoles, "another list"},
		"second trust statement": {func(g *rig) {
			arn, _ := appRoleOf(g, "1cost")
			g.aws.trust[arn] = strings.Replace(g.aws.trust[arn], `"Statement": [`, `"Statement": [{"Effect":"Allow","Principal":{"AWS":"*"},"Action":"sts:AssumeRole"},`, 1)
		}, StepRoles, "another trust"},
		"role with a boundary": {func(g *rig) {
			_, n := appRoleOf(g, "1cost")
			g.aws.bounds[n] = boundARN
		}, StepRoles, "permissions boundary"},
		"role with a path": {func(g *rig) {
			arn, n := appRoleOf(g, "1cost")
			g.aws.trust[iamARN+"role/team/"+n] = g.aws.trust[arn]
			delete(g.aws.trust, arn)
		}, StepRoles, "1cost"},
		"only_from of a private network": {func(g *rig) { onlyFromIs(g, `"10.1.0.0/16","192.168.1.4/32"`) }, StepRoles, "No address there is"},
		"role not readable": {func(g *rig) {
			_, n := appRoleOf(g, "1cost")
			g.aws.deny["policies of "+n] = errDenied
		}, StepRoles, "ReadOnlyAccess"},

		"write role without the denies": {func(g *rig) {
			g.aws.policies["agentbox-agent-write"] = g.aws.policies["agentbox-agent-write"][:1]
		}, StepWindows, applyFile},
		"second connection without them": {func(g *rig) { second(g, sandbox("")) }, StepWindows, "the connection second can still change this: its write role arn:aws:iam::123456789012:role/team-write has no policy that forbids it. " + applyAgentRole},
		"a project's own binding without them": {func(g *rig) {
			second(g, sandbox(""))
			g.conns[1].Name = ""
		}, StepWindows, "a project with its own AWS settings"},
		"write role not there":    {func(g *rig) { second(g, sandbox("")); delete(g.aws.policies, "team-write") }, StepWindows, "does not have"},
		"write role not readable": {func(g *rig) { g.aws.deny["policies of agentbox-agent-write"] = errDenied }, StepWindows, "ReadOnlyAccess"},
		"allow_iam, no guardrail": {func(g *rig) { g.conns[0].Elevate.AllowIAM = true }, StepWindows, "docs/aws/agent-role"},
		"allow_iam, not even the file's policy": {func(g *rig) {
			g.conns[0].Elevate.AllowIAM = true
			g.aws.policies["agentbox-agent-write"] = nil
		}, StepWindows, applyAgentRole},
		"allow_iam, the limit only in an inline policy": {func(g *rig) {
			g.conns[0].Elevate.AllowIAM = true
			g.aws.policies["agentbox-agent-write"] = append(g.aws.policies["agentbox-agent-write"], awsprobe.RolePolicy{Doc: trustTemplate(g.t, "guardrail", false)})
			g.aws.managed[boundARN] = trustTemplate(g.t, "boundary", false)
		}, StepWindows, "limits the roles they make. " + applyAgentRole},
		"allow_iam, the limit in a policy that can be taken off": {func(g *rig) {
			g.conns[0].Elevate.AllowIAM = true
			g.aws.policies["agentbox-agent-write"] = append(g.aws.policies["agentbox-agent-write"], awsprobe.RolePolicy{ARN: iamARN + "policy/team-guard", Doc: trustTemplate(g.t, "guardrail", false)})
			g.aws.managed[boundARN] = trustTemplate(g.t, "boundary", false)
		}, StepWindows, "limits the roles they make. " + applyAgentRole},
		"allow_iam off, one bounded, an old guardrail": {func(g *rig) {
			g.aws.managed[boundARN], g.aws.bounded[boundARN] = trustTemplate(g.t, "boundary", false), true
		}, StepWindows, "older one. " + applyAgentRole},
		"allow_iam, no boundary": {func(g *rig) { g.conns[0].Elevate.AllowIAM = true; guarded(g, "agentbox-agent-write") }, StepWindows, "does not exist. " + applyAgentRole},
		"allow_iam, old boundary": {func(g *rig) {
			g.conns[0].Elevate.AllowIAM = true
			guarded(g, "agentbox-agent-write")
			g.aws.managed[boundARN] = oldBoundary
		}, StepWindows, "older one. " + applyAgentRole},
		"allow_iam off, one bounded": {func(g *rig) {
			guarded(g, "agentbox-agent-write")
			g.aws.managed[boundARN], g.aws.bounded[boundARN] = oldBoundary, true
		}, StepWindows, "older one. " + applyAgentRole},
		"allow_iam on the second connection only": {func(g *rig) {
			b := sandbox("")
			b.Elevate.AllowIAM = true
			second(g, b)
			guarded(g, "team-write")
			guarded(g, "agentbox-agent-write")
			g.aws.managed[boundARN] = oldBoundary
		}, StepWindows, "older one. " + applyAgentRole},
		"bounded, and no write role any more": {func(g *rig) {
			g.conns[0].Elevate = nil
			g.aws.managed[boundARN], g.aws.bounded[boundARN] = oldBoundary, true
		}, StepWindows, "older one. " + applyAgentRole},
		"who is bounded not readable": {func(g *rig) { g.aws.managed[boundARN] = oldBoundary; g.aws.deny["bounded"] = errDenied }, StepWindows, "ReadOnlyAccess"},

		"role of another profile not readable": {func(g *rig) {
			g.aws.profiles = append(g.aws.profiles, Profile{ARN: g.aws.arn("profile"), Name: "ci", Roles: []string{iamARN + "role/ci"}})
			g.aws.deny["ci"] = errDenied
		}, StepOthers, "ReadOnlyAccess"},

		"not spread yet": {func(g *rig) {
			g.served = func(w http.ResponseWriter, _ *http.Request) bool {
				w.Header().Set("Date", g.now.Format(http.TimeFormat))
				w.WriteHeader(http.StatusForbidden)
				return true
			}
		}, StepSessions, "wait a minute"},
		"a session of another role": {func(g *rig) {
			g.who = func(Session) string { return "arn:aws:sts::" + tfTestAcct + ":assumed-role/x/y" }
		}, StepSessions, "another role"},
		"audit log not writable": {func(g *rig) { g.auditErr = errors.New("disk full") }, StepSessions, "audit log"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			g.start("sandbox")
			g.aws.apply(g.view("sandbox").File)
			g.mustPass("sandbox")
			c.change(g)
			r := g.check("sandbox")
			last := r.Steps[len(r.Steps)-1]
			if r.OK || r.Digest != "" || last.OK || last.Name != c.step || !strings.Contains(last.Text, c.words) {
				t.Fatalf("OK %v, digest %q, last step %+v; want %s with %q", r.OK, r.Digest, last, c.step, c.words)
			}
			for _, s := range r.Steps[:len(r.Steps)-1] {
				if !s.OK {
					t.Errorf("a step before it failed: %+v", s)
				}
			}
			g.auditErr = nil
			if err := g.s.TurnOn(context.Background(), "sandbox", "x", nil, "web"); err == nil || g.resigns != 0 {
				t.Errorf("Turn on after a failed check: %v, %d writes", err, g.resigns)
			}
		})
	}
}

// A role that also opens for another app's certificate fails, though its trust
// policy reads right: here AWS itself is asked.
func TestCheckTriesAnotherAppsCertificate(t *testing.T) {
	g := newRig(t)
	g.start("sandbox")
	g.aws.apply(g.view("sandbox").File)
	g.served = func(w http.ResponseWriter, r *http.Request) bool {
		s := g.aws.service(g.now)
		arn := r.URL.Query().Get("roleArn")
		anchor := g.aws.anchors[0].ARN
		s.Roles[arn] = strings.Replace(rafake.TrustPolicy("x", anchor), `"aws:PrincipalTag/x509Subject/CN":"x"`, `"aws:PrincipalTag/x509Subject/CN":["culibox-app-1cost","culibox-app-idle"]`, 1)
		s.ServeHTTP(w, r)
		return true
	}
	r := g.check("sandbox")
	if last := r.Steps[len(r.Steps)-1]; r.OK || last.Name != StepSessions || !strings.Contains(last.Text, "another app's certificate") {
		t.Errorf("%+v", r.Steps)
	}
	// The serials of what was tried are in the audit log.
	if rows := g.rows(ActionTest); len(rows) != 2 || !strings.Contains(rows[0].detail, "certificate ") {
		t.Errorf("rows %+v", rows)
	}
}

// What must not stop a good account.
func TestCheckAccepts(t *testing.T) {
	for name, change := range map[string]func(g *rig){
		"only_from":            func(g *rig) { onlyFromIs(g, `"203.0.113.7/32","10.0.0.0/8"`) },
		"no write role at all": func(g *rig) { g.conns[0].Elevate = nil },
		"a connection of another account": func(g *rig) {
			c := sandbox("prod")
			c.RoleARN, c.Elevate = "arn:aws:iam::111122223333:role/r", &config.AWSElevate{RoleARN: "arn:aws:iam::111122223333:role/w"}
			g.conns = append(g.conns, c)
		},
		"a boundary nobody carries": func(g *rig) { g.aws.managed[boundARN] = oldBoundary },
		"allow_iam, all current": func(g *rig) {
			g.conns[0].Elevate.AllowIAM = true
			g.aws.policies["agentbox-agent-write"] = append(g.aws.policies["agentbox-agent-write"], awsprobe.RolePolicy{ARN: guardARN, Doc: trustTemplate(g.t, "guardrail", false)})
			g.aws.managed[boundARN], g.aws.bounded[boundARN] = trustTemplate(g.t, "boundary", false), true
		},
		"one app only": func(g *rig) { g.apps = g.apps[:1]; g.aws.apply(g.view("sandbox").File) },
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			g.start("sandbox")
			g.aws.apply(g.view("sandbox").File)
			change(g)
			if r := g.check("sandbox"); !r.OK || len(r.Unpinned) != 0 {
				t.Errorf("%+v", r)
			}
		})
	}
}

func onlyFromIs(g *rig, list string) {
	_, n := appRoleOf(g, "1cost")
	g.aws.policies[n][0].Doc = strings.Replace(g.aws.policies[n][0].Doc, `"Resource":"*"`, `"Resource":"*","Condition":{"IpAddress":{"aws:SourceIp":[`+list+`]}}`, 1)
}

// Sentences beside a check that passed. They are part of what is approved.
func TestNotes(t *testing.T) {
	const elsewhere = "111122223333"
	full := func(name, account string) config.AWSConnection {
		return config.AWSConnection{Name: name, AWSBinding: config.AWSBinding{Mode: config.AWSModeSSODirect, SourceProfile: account, Region: rigRegion}, FullAccessAck: &awsprobe.Ack{}}
	}
	for name, c := range map[string]struct {
		change func(g *rig)
		words  []string
	}{
		"only_from": {func(g *rig) { onlyFromIs(g, `"203.0.113.7/32"`) }, []string{"203.0.113.7/32", "not tested"}},
		"full access here": {func(g *rig) {
			g.conns = append(g.conns, full("admin", tfTestAcct), full("far", elsewhere), config.AWSConnection{Name: "asks", AWSBinding: config.AWSBinding{Mode: config.AWSModeSSODirect, SourceProfile: tfTestAcct}})
		}, []string{"The connection admin signs in with your full access to this account"}},
		"full access, unknown": {func(g *rig) { g.conns = append(g.conns, full("admin", "")) }, []string{"admin", "cannot read to which account"}},
		"a second anchor": {func(g *rig) {
			g.aws.anchors = append(g.aws.anchors, TrustAnchor{ARN: g.aws.arn("trust-anchor"), Name: "copy", Enabled: true, Bundle: anotherCert(t) + g.aws.anchors[0].Bundle})
		}, []string{"The trust anchor copy", "also accepts CuliBox's certificate"}},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			g.start("sandbox")
			g.aws.apply(g.view("sandbox").File)
			plain := g.mustPass("sandbox")
			c.change(g)
			r := g.mustPass("sandbox")
			if len(plain.Notes) != 0 || len(r.Notes) != 1 {
				t.Fatalf("%q, then %q", plain.Notes, r.Notes)
			}
			for _, w := range c.words {
				if !strings.Contains(r.Notes[0], w) {
					t.Errorf("%q does not say %q", r.Notes[0], w)
				}
			}
			var not *NotReadyError
			if r.Digest == plain.Digest || !errors.As(g.s.TurnOn(bg, "sandbox", plain.Digest, nil, "web"), &not) {
				t.Error("the approval does not cover it")
			}
			if err := g.s.TurnOn(bg, "sandbox", r.Digest, nil, "web"); err != nil {
				t.Error(err)
			}
		})
	}
}

// A pin counts only when the anchor it names is there, can be read and does not
// hold our certificate.
func TestPinsToOtherAnchors(t *testing.T) {
	g := newRig(t)
	g.start("sandbox")
	g.aws.apply(g.view("sandbox").File)
	ours := g.aws.anchors[0].Bundle
	var listed []string
	add := func(name string, a TrustAnchor) {
		if a.ARN == "" {
			a.ARN = g.aws.arn("trust-anchor")
			a.Name = "anchor-" + name
			g.aws.anchors = append(g.aws.anchors, a)
		}
		arn := iamARN + "role/" + name
		listed = append(listed, arn)
		g.aws.trust[arn] = `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":{"Service":"rolesanywhere.amazonaws.com"},"Action":["sts:AssumeRole","sts:TagSession","sts:SetSourceIdentity"],"Condition":{"ArnEquals":{"aws:SourceArn":"` + a.ARN + `"}}}}`
	}
	add("copy", TrustAnchor{Enabled: true, Bundle: ours})
	add("copy-behind-another", TrustAnchor{Enabled: true, Bundle: anotherCert(t) + ours})
	add("copy-switched-off", TrustAnchor{Bundle: ours})
	add("unreadable", TrustAnchor{Enabled: true, Bundle: "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----\n"})
	add("unknown-kind", TrustAnchor{Enabled: true})
	add("missing", TrustAnchor{ARN: otherAnchor[:len(otherAnchor)-4] + "0999"})
	add("theirs", TrustAnchor{Enabled: true, Bundle: anotherCert(t) + anotherCert(t)})
	add("private-ca", TrustAnchor{Enabled: true, PrivateCA: true})
	add("another-region", TrustAnchor{ARN: strings.Replace(otherAnchor, rigRegion, "us-east-1", 1)})
	g.aws.profiles = append(g.aws.profiles, Profile{ARN: g.aws.arn("profile"), Name: "ci", Enabled: true, Seconds: 3600, Roles: listed})
	r := g.mustPass("sandbox")
	var got []string
	for _, u := range r.Unpinned {
		got = append(got, tfRoleName(u.ARN))
	}
	want := []string{"copy", "copy-behind-another", "copy-switched-off", "missing", "unknown-kind", "unreadable"}
	if !slices.Equal(got, want) {
		t.Errorf("open to us %v, want %v", got, want)
	}
	if len(r.Notes) != 2 { // the two that are on
		t.Errorf("%q", r.Notes)
	}
	// AWS agrees about the first one.
	in := SessionInput{Region: rigRegion, AnchorARN: g.aws.anchors[1].ARN, ProfileARN: g.aws.profiles[1].ARN, RoleARN: listed[0]}
	ca, err := g.s.d.Keys.Load(g.state().ID)
	if err != nil {
		t.Fatal(err)
	}
	if in.Leaf, err = ca.Leaf("1cost", g.now); err != nil {
		t.Fatal(err)
	}
	if _, err := g.s.d.Client.CreateSession(bg, in, g.now); err != nil {
		t.Errorf("the case proves nothing: %v", err)
	}

	g = newRig(t)
	g.start("sandbox")
	g.aws.apply(g.view("sandbox").File)
	g.check("sandbox")
	b, _ := json.Marshal(map[string]any{"id": g.state().ID, "account": tfTestAcct, "region": rigRegion, "trust_anchor_arn": g.aws.anchors[0].ARN, "profile_arn": g.aws.profiles[0].ARN})
	g.aws.deny["anchors"] = errDenied
	if r, err := g.s.Check(bg, "sandbox", string(b)); err != nil || r.OK || r.Steps[len(r.Steps)-1].Name != StepOthers {
		t.Errorf("the other anchors are not known, and it passed: %v, %+v", err, r.Steps)
	}
}

// Roles that other profiles open are listed, each with its reason, and Turn on
// needs a yes for each.
func TestUnpinnedRoles(t *testing.T) {
	g := newRig(t)
	g.start("sandbox")
	g.aws.apply(g.view("sandbox").File)
	open := func(cond string) string {
		return `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":{"Service":"rolesanywhere.amazonaws.com"},"Action":"sts:AssumeRole"` + cond + `}}`
	}
	mine, _ := appRoleOf(g, "1cost")
	theirs := g.aws.arn("trust-anchor")
	g.aws.anchors = append(g.aws.anchors, TrustAnchor{ARN: theirs, Name: "team", Enabled: true, Bundle: anotherCert(t)})
	for name, trust := range map[string]string{
		"plain":     open(""),
		"account":   open(`,"Condition":{"StringEquals":{"aws:SourceAccount":"` + tfTestAcct + `"}}`),
		"subject":   open(`,"Condition":{"StringEquals":{"aws:PrincipalTag/x509Subject/CN":"w"}}`),
		"wildcard":  open(`,"Condition":{"ArnLike":{"aws:SourceArn":"arn:aws:rolesanywhere:*:*:trust-anchor/*"}}`),
		"ifexists":  open(`,"Condition":{"ArnEqualsIfExists":{"aws:SourceArn":"` + otherAnchor + `"}}`),
		"pinned":    open(`,"Condition":{"ArnEquals":{"aws:SourceArn":"` + theirs + `"}}`),
		"unrelated": `{"Statement":{"Effect":"Allow","Principal":{"Service":"ec2.amazonaws.com"},"Action":"sts:AssumeRole"}}`,
	} {
		g.aws.trust[iamARN+"role/"+name] = trust
	}
	var listed []string
	for _, n := range []string{"plain", "account", "subject", "wildcard", "ifexists", "pinned", "unrelated", "not-made-yet"} {
		listed = append(listed, iamARN+"role/"+n)
	}
	g.aws.profiles = append(g.aws.profiles, Profile{ARN: g.aws.arn("profile"), Name: "ci", Enabled: true, Seconds: 3600, Roles: listed},
		Profile{ARN: g.aws.arn("profile"), Name: "off", Roles: []string{listed[0], mine}})
	r := g.mustPass("sandbox")
	var got []string
	for _, u := range r.Unpinned {
		got = append(got, tfRoleName(u.ARN))
		if u.Why == "" || len(u.Profiles) == 0 {
			t.Errorf("%+v says too little", u)
		}
	}
	want := []string{"account", tfRoleName(mine), "ifexists", "not-made-yet", "plain", "subject", "wildcard"}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("unpinned %v, want %v", got, want)
	}
	var all []string
	for _, u := range r.Unpinned {
		all = append(all, u.ARN)
	}
	var not *NotReadyError
	if err := g.s.TurnOn(context.Background(), "sandbox", r.Digest, all[1:], "web"); !errors.As(err, &not) || g.resigns != 0 {
		t.Errorf("one role was not accepted: %v", err)
	}
	if err := g.s.TurnOn(context.Background(), "sandbox", r.Digest, append(all, "arn:aws:iam::"+tfTestAcct+":role/later"), "web"); err != nil {
		t.Fatal(err)
	}
	if st := g.state(); !slices.Equal(st.AcceptedUnpinned, all) {
		t.Errorf("accepted %v, want what was on the list: %v", st.AcceptedUnpinned, all)
	}
}

// A paste says where to look. Everything is still read from AWS.
func TestPaste(t *testing.T) {
	g := newRig(t)
	g.start("sandbox")
	g.aws.apply(g.view("sandbox").File)
	st := g.state()
	paste := func(change func(m map[string]any)) string {
		m := map[string]any{"id": st.ID, "account": tfTestAcct, "region": rigRegion, "trust_anchor_arn": g.aws.anchors[0].ARN,
			"profile_arn": g.aws.profiles[0].ARN, "role_arns": g.aws.profiles[0].Roles}
		change(m)
		b, _ := json.Marshal(m)
		return string(b)
	}
	check := func(text string) Report {
		t.Helper()
		r, err := g.s.Check(context.Background(), "sandbox", text)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	const elsewhere = "111122223333"
	other := func(s string) string { return strings.Replace(s, tfTestAcct, elsewhere, 1) }
	for name, text := range map[string]string{
		"another account":   paste(func(m map[string]any) { m["account"] = elsewhere }),
		"anchor elsewhere":  paste(func(m map[string]any) { m["trust_anchor_arn"] = other(g.aws.anchors[0].ARN) }),
		"profile elsewhere": paste(func(m map[string]any) { m["profile_arn"] = other(g.aws.profiles[0].ARN) }),
		"role elsewhere":    paste(func(m map[string]any) { m["role_arns"] = []string{other(g.aws.profiles[0].Roles[0])} }),
		"another region": paste(func(m map[string]any) {
			m["trust_anchor_arn"] = strings.Replace(g.aws.anchors[0].ARN, rigRegion, "us-east-1", 1)
		}),
		"another partition": paste(func(m map[string]any) {
			m["profile_arn"] = strings.Replace(g.aws.profiles[0].ARN, "arn:aws:", "arn:aws-cn:", 1)
		}),
		"kinds changed round": paste(func(m map[string]any) { m["profile_arn"] = g.aws.anchors[0].ARN }),
		"another setup":       paste(func(m map[string]any) { m["id"] = "ffffffff" }),
		"not the output":      "hello",
	} {
		if r := check(text); r.OK || len(r.Steps) != 1 || r.Digest != "" {
			t.Errorf("%s: %+v", name, r)
		}
	}
	good := paste(func(map[string]any) {})
	quoted, _ := json.Marshal(good)
	for _, text := range []string{good, "\n" + string(quoted) + "\n"} {
		if r := check(text); !r.OK {
			t.Errorf("the right output is refused: %+v", r.Steps)
		}
	}
	// The names cannot be found, the paste can; and Turn on looks there too.
	g.aws.anchors[0].Name, g.aws.profiles[0].Name = "mine", "mine"
	r := check(good)
	if !r.OK {
		t.Fatalf("%+v", r.Steps)
	}
	if err := g.s.TurnOn(context.Background(), "sandbox", r.Digest, nil, "web"); err != nil {
		t.Error(err)
	}
	// It is no way round a read: the anchor holds another certificate, or the
	// profiles cannot be listed.
	keep := g.aws.anchors[0].Bundle
	g.aws.anchors[0].Bundle += anotherCert(t)
	if check(good).OK {
		t.Error("a paste passed an anchor with two certificates")
	}
	g.aws.anchors[0].Bundle = keep
	g.aws.deny["profiles"] = errDenied
	if check(good).OK {
		t.Error("a paste passed though the other profiles are not known")
	}

	// Destroyed and applied again: the paste is of what is gone, so the next check
	// finds the new ones by name.
	for _, gone := range []string{"anchor", "profile"} {
		g := newRig(t)
		g.start("sandbox")
		g.aws.apply(g.view("sandbox").File)
		b, _ := json.Marshal(map[string]any{"id": g.state().ID, "account": tfTestAcct, "region": rigRegion, "trust_anchor_arn": g.aws.anchors[0].ARN, "profile_arn": g.aws.profiles[0].ARN})
		if r, err := g.s.Check(context.Background(), "sandbox", string(b)); err != nil || !r.OK {
			t.Fatalf("%v, %+v", err, r)
		}
		if gone == "anchor" {
			g.aws.anchors, g.aws.profiles = nil, nil
			g.aws.apply(g.view("sandbox").File)
		} else {
			g.aws.profiles[0].ARN = g.aws.arn("profile")
		}
		if g.check("sandbox").OK {
			t.Error("the case changes nothing")
		}
		g.mustPass("sandbox")
	}
}
