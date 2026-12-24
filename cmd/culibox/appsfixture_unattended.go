//go:build appsfixture

package main

// The "unattended" mode of the apps fixture: running without a sign-in, set up
// for real against an AWS account that is made up, and a limit that AWS no longer
// gives. No request leaves this computer.
//
// What was applied in that account is what the files say that lie in the data
// folder: every apps-fixture-applied*.tf is a file of the page as terraform apply
// would use it. While apps-fixture-open-profile exists, somebody else's profile
// opens a role to everyone's certificate.

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/unattended"
	"github.com/culiops/culibox/internal/unattended/rafake"
)

const (
	fxAcct         = "123456789012"
	fxAppliedFiles = "apps-fixture-applied*.tf"
	fxOpenProfile  = "apps-fixture-open-profile"
)

// fxUnattendedList is the world of the "unattended" mode. The kit's config.json
// lists the same connections, which is where the setup reads them.
func fxUnattendedList() []*fxProject {
	main := func() []fxConn { return []fxConn{roConn("ro-main", fxAcct)} }
	direct := func() []fxConn {
		return []fxConn{{name: "sso-full", direct: true, profile: "fx-full", account: "111122223333", full: true}}
	}
	return []*fxProject{
		{name: "fx-alone", conns: main(), seed: "missed"},
		{name: "fx-alone-trial", conns: main(), seed: "trial"},
		{name: "fx-alone-direct", conns: direct(), seed: "missed"},
		{name: "fx-alone-other", conns: []fxConn{roConn("ro-other", fxAcct)}, seed: "approved-quiet"},
		{name: "fx-limit", conns: direct(), seed: "limit"},
		{name: "fx-limit-trial", conns: direct(), seed: "limit-trial"},
	}
}

// lostLimit is a run that got no credential because AWS stopped limiting the
// connection to the app's reads, which its record says AWS does.
func (f *fx) lostLimit(p *fxProject, in store.Instance, trigger string) error {
	q, err := f.st.LatestRequest(in.ID)
	if err != nil {
		return err
	}
	conn := p.conns[0].name
	if err := f.svc.Approvals().Narrowed(q.ID, conn); err != nil {
		return err
	}
	why := "AWS no longer lets CuliBox limit the connection " + conn + " to this app's reads, so it got no access: allow sts:GetScopedCredentials in its permission set again"
	f.run(in, fxRun{trigger: trigger, state: store.StateFailed, class: "need_unmet", at: fxBase.Add(-22 * time.Hour), dur: 20 * time.Second, reason: "step collect: " + why,
		steps: []fxStep{{id: "collect", state: store.StateFailed, class: "need_unmet", reason: why,
			noLimit: store.NoLimit{Connection: conn, Code: "AccessDenied", Lost: true}}}})
	return nil
}

func fxUnattendedDeps(d *unattendedDeps) {
	if !fxIsHome(d.dataDir) {
		return
	}
	aws := fxAWS{d.dataDir}
	d.now = fxNow
	d.keys = unattended.NewFileKeys(d.dataDir)
	d.reader = func(context.Context, config.AWSConnection) (unattended.AccountReader, error) { return aws, nil }
	d.client = unattended.Client{HTTP: &http.Client{Transport: aws}}
	d.caller = func(_ context.Context, _ config.AWSConnection, s unattended.Session) (string, error) {
		return strings.Replace(strings.Replace(s.RoleARN, ":iam:", ":sts:", 1), ":role/", ":assumed-role/", 1) + "/" + s.Serial, nil
	}
}

// fxAWS is the made-up account. It keeps nothing: each question reads the applied
// files again, so a change of one is a change in AWS.
type fxAWS struct{ dir string }

type fxAccount struct {
	anchors  []unattended.TrustAnchor
	profiles []unattended.Profile
	trust    map[string]string // by the role's name
	policies map[string][]awsprobe.RolePolicy
}

func fxRole(name string) string { return "arn:aws:iam::" + fxAcct + ":role/" + name }

func (a fxAWS) read() fxAccount {
	out := fxAccount{trust: map[string]string{}, policies: map[string][]awsprobe.RolePolicy{}}
	files, _ := filepath.Glob(filepath.Join(a.dir, fxAppliedFiles))
	for _, name := range files {
		text, err := os.ReadFile(name)
		if err != nil {
			continue
		}
		f, err := rafake.ReadFile(string(text))
		if err != nil {
			log.Printf("apps fixture: %s: %v", filepath.Base(name), err)
			continue
		}
		arn := func(kind string) string {
			return "arn:aws:rolesanywhere:us-east-1:" + fxAcct + ":" + kind + "/00000000-0000-4000-8000-0000" + f.ID
		}
		title := "agentbox-apps-" + f.ID
		p := unattended.Profile{ARN: arn("profile"), Name: title, Enabled: true, Seconds: 900}
		out.anchors = append(out.anchors, unattended.TrustAnchor{ARN: arn("trust-anchor"), Name: title, Bundle: f.CertPEM, Enabled: true})
		for _, r := range f.Roles {
			p.Roles = append(p.Roles, fxRole(r.Name))
			out.trust[r.Name], _ = f.Trust(arn("trust-anchor"), r.App) // a text that is not whole fails the check of the roles
			out.policies[r.Name] = []awsprobe.RolePolicy{{Doc: r.Policy}}
		}
		out.profiles = append(out.profiles, p)
		if f.WriteRole != "" {
			out.policies[f.WriteRole] = append(out.policies[f.WriteRole], awsprobe.RolePolicy{ARN: f.WritePolicyARN, Doc: f.WritePolicy})
		}
	}
	if _, err := os.Lstat(filepath.Join(a.dir, fxOpenProfile)); err == nil {
		out.profiles = append(out.profiles, unattended.Profile{ARN: "arn:aws:rolesanywhere:us-east-1:" + fxAcct + ":profile/00000000-0000-4000-8000-000000000001",
			Name: "invoice-export", Enabled: true, Seconds: 3600, Roles: []string{fxRole("invoice-export")}})
		out.trust["invoice-export"] = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"Service":"rolesanywhere.amazonaws.com"},` +
			`"Action":["sts:AssumeRole","sts:TagSession","sts:SetSourceIdentity"]}]}`
	}
	return out
}

func (a fxAWS) TrustAnchors(context.Context) ([]unattended.TrustAnchor, error) {
	return a.read().anchors, nil
}

func (a fxAWS) TrustAnchor(_ context.Context, arn string) (unattended.TrustAnchor, error) {
	for _, x := range a.read().anchors {
		if x.ARN == arn {
			return x, nil
		}
	}
	return unattended.TrustAnchor{}, unattended.ErrNotFound
}

func (a fxAWS) Profiles(context.Context) ([]unattended.Profile, error) {
	return a.read().profiles, nil
}

func (a fxAWS) Role(_ context.Context, name string) (unattended.Role, error) {
	if trust, ok := a.read().trust[name]; ok {
		return unattended.Role{ARN: fxRole(name), Trust: trust}, nil
	}
	return unattended.Role{}, unattended.ErrNotFound
}

func (a fxAWS) RolePolicies(_ context.Context, name string) ([]awsprobe.RolePolicy, error) {
	if p, ok := a.read().policies[name]; ok {
		return p, nil
	}
	return nil, unattended.ErrNotFound
}

func (a fxAWS) ManagedPolicyDoc(context.Context, string) (string, error) {
	return "", unattended.ErrNotFound
}

func (a fxAWS) Bounded(context.Context, string) (bool, error) { return false, unattended.ErrNotFound }

// RoundTrip answers for IAM Roles Anywhere.
func (a fxAWS) RoundTrip(r *http.Request) (*http.Response, error) {
	acct := a.read()
	s := &rafake.Service{Region: "us-east-1", Now: fxNow, Anchors: map[string]rafake.Anchor{}, Profiles: map[string]rafake.Profile{}, Roles: map[string]string{}}
	for _, x := range acct.anchors {
		s.Anchors[x.ARN] = rafake.Anchor{CertPEM: x.Bundle}
	}
	for _, p := range acct.profiles {
		s.Profiles[p.ARN] = rafake.Profile{Roles: p.Roles, Seconds: p.Seconds}
	}
	for name, trust := range acct.trust {
		s.Roles[fxRole(name)] = trust
	}
	in := r.Clone(r.Context())
	if in.Host == "" {
		in.Host = r.URL.Host
	}
	if in.Body == nil {
		in.Body = http.NoBody
	}
	w := &fxReply{status: http.StatusOK, head: http.Header{}}
	s.ServeHTTP(w, in)
	return &http.Response{StatusCode: w.status, Status: http.StatusText(w.status), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: w.head, Body: io.NopCloser(&w.body), ContentLength: int64(w.body.Len()), Request: r}, nil
}

type fxReply struct {
	status int
	head   http.Header
	body   bytes.Buffer
}

func (w *fxReply) Header() http.Header         { return w.head }
func (w *fxReply) WriteHeader(status int)      { w.status = status }
func (w *fxReply) Write(b []byte) (int, error) { return w.body.Write(b) }
