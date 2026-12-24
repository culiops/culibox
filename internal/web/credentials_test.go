package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credfile"
	"github.com/culiops/culibox/internal/secretstore"
)

// fakeVals is an in-memory CredValues.
type fakeVals struct {
	mu      sync.Mutex
	m       map[string][]byte
	removed []string
	setErr  error
}

func newFakeVals() *fakeVals { return &fakeVals{m: map[string][]byte{}} }

func (f *fakeVals) Set(id string, v []byte, actor string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.setErr != nil {
		return f.setErr
	}
	// The real store's refusals, so a route test sees what production would.
	switch {
	case !secretstore.ValidID(id):
		return secretstore.ErrBadID
	case len(v) > secretstore.MaxValueBytes:
		return secretstore.ErrTooLarge
	case len(v) == 0:
		return errors.New("value is empty")
	}
	f.m[id] = slices.Clone(v)
	return nil
}

func (f *fakeVals) Remove(id, actor string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.m[id]; !ok {
		return secretstore.ErrNoSuchValue
	}
	delete(f.m, id)
	f.removed = append(f.removed, id)
	return nil
}

func (f *fakeVals) List() ([]secretstore.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []secretstore.Entry
	for id := range f.m {
		out = append(out, secretstore.Entry{ID: id})
	}
	return out, nil
}

func (f *fakeVals) has(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.m[id]
	return ok
}

// fakeCredRec is a CredRecorder; a non-nil err makes every call fail.
type fakeCredRec struct {
	mu     sync.Mutex
	events []broker.CredEvent
	err    error
	// failDetail refuses only the rows whose detail starts with it.
	failDetail string
}

func (f *fakeCredRec) RecordCred(e broker.CredEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if f.failDetail != "" && strings.HasPrefix(e.Detail, f.failDetail) {
		return errors.New("disk full: /srv/audit.db")
	}
	f.events = append(f.events, e)
	return nil
}

func (f *fakeCredRec) actions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, e := range f.events {
		out = append(out, e.Action)
	}
	return out
}

// fakeChecker is a BaseRoleChecker returning a fixed result.
type fakeChecker struct {
	mu    sync.Mutex
	res   awsprobe.Result
	calls []broker.ProbeTarget
}

func (f *fakeChecker) Check(_ context.Context, t broker.ProbeTarget) awsprobe.Result {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, t)
	return f.res
}

func (f *fakeChecker) n() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type credFixture struct {
	cm      *CredentialManager
	dir     string
	vals    *fakeVals
	rec     *fakeCredRec
	chk     *fakeChecker
	pm      *ProfileManager
	applied []config.Config
	mu      sync.Mutex
}

func (f *credFixture) applyCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.applied)
}

// newCredFixture builds a manager over base with the given seed profiles. The
// apply callback records the merged config and pushes it into the profile
// manager the way credLive.Apply does.
func newCredFixture(t *testing.T, base config.Config, profiles []config.AgentConfig, accts ...account.Account) *credFixture {
	t.Helper()
	f := &credFixture{dir: t.TempDir(), vals: newFakeVals(), rec: &fakeCredRec{},
		chk: &fakeChecker{res: awsprobe.Result{State: awsprobe.NoneFound}}}
	f.pm = NewProfileManager(profiles, nil, config.RuntimeBox, nil, newFakeStore(), func([]config.AgentConfig) {})
	f.pm.SetStaticTokens(base.StaticTokens)
	f.pm.SetAWSConnections(base.AWSConnections)
	f.pm.SetGitHubApps(base.GitHubApps)
	apply := func(c config.Config) {
		f.mu.Lock()
		f.applied = append(f.applied, c)
		f.mu.Unlock()
		f.pm.SetStaticTokens(c.StaticTokens)
		f.pm.SetAWSConnections(c.AWSConnections)
		f.pm.SetGitHubApps(c.GitHubApps)
	}
	f.cm = NewCredentialManager(base, credfile.File{}, f.dir, f.pm, f.vals, f.rec, f.chk, apply,
		func() []account.Account { return accts })
	return f
}

func (f *credFixture) file(t *testing.T) credfile.File {
	t.Helper()
	got, bad, err := credfile.Load(f.dir)
	if err != nil || bad {
		t.Fatalf("load: bad=%v err=%v", bad, err)
	}
	return got
}

func (f *credFixture) fileBytes(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(credfile.Path(f.dir))
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func tok(name, env string) config.StaticToken {
	return config.StaticToken{Name: name, Env: []string{env}, Egress: []config.TokenEgress{{Host: "api.example.com"}}}
}

func awsConn(name, profile, arn string) config.AWSConnection {
	return config.AWSConnection{Name: name, AWSBinding: config.AWSBinding{SourceProfile: profile, RoleARN: arn, Region: "us-east-1"}}
}

const (
	arnRead  = "arn:aws:iam::123456789012:role/ReadOnly"
	arnWrite = "arn:aws:iam::123456789012:role/Admin"
)

func TestPutTokenCreatesValueThenEntry(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	err := f.cm.PutTokens([]config.StaticToken{tok("a", "A_TOKEN")}, map[string][]byte{"a": []byte("s3cret")}, true)
	if err != nil {
		t.Fatal(err)
	}
	if string(f.vals.m["a"]) != "s3cret" {
		t.Fatalf("store: %v", f.vals.m)
	}
	got := f.file(t)
	if len(got.StaticTokens) != 1 || got.StaticTokens[0].Value != (config.KeyRef{Type: "store", ID: "a"}) {
		t.Fatalf("file: %+v", got.StaticTokens)
	}
	if f.applyCount() != 1 {
		t.Fatalf("apply called %d times", f.applyCount())
	}
	if a := f.rec.actions(); !slices.Equal(a, []string{broker.CredCreated}) {
		t.Fatalf("audit: %v", a)
	}
	if e := f.rec.events[0]; e.Kind != credfile.KindToken || e.Name != "a" || strings.Contains(e.Detail, "s3cret") {
		t.Fatalf("audit row: %+v", e)
	}
	m, src := f.cm.Merged()
	if len(m.StaticTokens) != 1 || src["token/a"] != credfile.SourceWeb {
		t.Fatalf("merged: %+v %v", m.StaticTokens, src)
	}
	if !strings.Contains(f.fileBytes(t), `"id": "a"`) || strings.Contains(f.fileBytes(t), "s3cret") {
		t.Fatalf("file bytes: %s", f.fileBytes(t))
	}
}

func TestPutTokensRollbackOnInvalid(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	bad := tok("b", "PATH") // denied variable
	err := f.cm.PutTokens([]config.StaticToken{tok("a", "A_TOKEN"), bad},
		map[string][]byte{"a": []byte("v1"), "b": []byte("v2")}, true)
	if err == nil {
		t.Fatal("want an error")
	}
	if f.vals.has("a") || f.vals.has("b") {
		t.Fatalf("values left behind: %v", f.vals.m)
	}
	if f.fileBytes(t) != "" {
		t.Fatalf("file written: %s", f.fileBytes(t))
	}
	if f.applyCount() != 0 || len(f.rec.actions()) != 0 {
		t.Fatalf("apply=%d audit=%v", f.applyCount(), f.rec.actions())
	}
}

// A failure after the values were set (the audit row) removes the ids this
// call created, and only those.
func TestPutTokensRollbackAfterSet(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	f.vals.m["b"] = []byte("old")
	f.rec.err = errors.New("audit down")
	err := f.cm.PutTokens([]config.StaticToken{tok("a", "A_TOKEN"), tok("b", "B_TOKEN")},
		map[string][]byte{"a": []byte("v1"), "b": []byte("v2")}, true)
	if err == nil {
		t.Fatal("want an error")
	}
	if f.vals.has("a") {
		t.Fatal("created id a not removed")
	}
	if !f.vals.has("b") {
		t.Fatal("pre-existing id b removed")
	}
	if f.fileBytes(t) != "" || f.applyCount() != 0 {
		t.Fatal("write happened")
	}
}

func TestPutTokenKeepsPreexistingValueOnFailure(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	f.vals.m["a"] = []byte("old")
	err := f.cm.PutTokens([]config.StaticToken{tok("a", "PATH")}, map[string][]byte{"a": []byte("new")}, true)
	if err == nil {
		t.Fatal("want an error")
	}
	if !f.vals.has("a") || slices.Contains(f.vals.removed, "a") {
		t.Fatal("pre-existing value removed")
	}
}

func TestCreateDuplicateIs409(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	if err := f.cm.PutTokens([]config.StaticToken{tok("a", "A_TOKEN")}, map[string][]byte{"a": []byte("v")}, true); err != nil {
		t.Fatal(err)
	}
	err := f.cm.PutTokens([]config.StaticToken{tok("a", "A_TOKEN")}, map[string][]byte{"a": []byte("v2")}, true)
	if !errors.Is(err, ErrCredExists) {
		t.Fatalf("got %v", err)
	}
	if string(f.vals.m["a"]) != "v" {
		t.Fatal("a refused create replaced the value")
	}
	// Replace of a missing entry is not found.
	err = f.cm.PutTokens([]config.StaticToken{tok("zz", "Z_TOKEN")}, nil, false)
	if !errors.Is(err, ErrCredNotFound) {
		t.Fatalf("replace missing: %v", err)
	}
}

func TestSeedNameRefused(t *testing.T) {
	seed := tok("a", "A_TOKEN")
	seed.Value = config.KeyRef{Type: "file", Path: "/etc/a"}
	base := config.Config{StaticTokens: []config.StaticToken{seed},
		AWSConnections: []config.AWSConnection{awsConn("prod", "p", arnRead)},
		GitHubApps:     []config.GitHubApp{{Name: "gh", ClientID: "Iv1", PrivateKey: config.KeyRef{Type: "file", Path: "/k.pem"}}}}
	f := newCredFixture(t, base, nil)
	if err := f.cm.PutTokens([]config.StaticToken{tok("a", "B_TOKEN")}, map[string][]byte{"a": []byte("v")}, true); !errors.Is(err, ErrCredSeed) {
		t.Fatalf("token: %v", err)
	}
	if f.vals.has("a") {
		t.Fatal("value set for a refused seed name")
	}
	if _, err := f.cm.PutAWS(context.Background(), awsConn("prod", "p", arnRead), true, false); !errors.Is(err, ErrCredSeed) {
		t.Fatalf("aws: %v", err)
	}
	if err := f.cm.PutGitHubApp(config.GitHubApp{Name: "gh", ClientID: "Iv2"}, []byte("pem"), true); !errors.Is(err, ErrCredSeed) {
		t.Fatalf("gh: %v", err)
	}
}

func TestSeedNotDeletable(t *testing.T) {
	seed := tok("a", "A_TOKEN")
	seed.Value = config.KeyRef{Type: "file", Path: "/etc/a"}
	f := newCredFixture(t, config.Config{StaticTokens: []config.StaticToken{seed}}, nil)
	if err := f.cm.Delete(credfile.KindToken, "a"); !errors.Is(err, ErrCredSeed) {
		t.Fatalf("got %v", err)
	}
	if err := f.cm.Delete(credfile.KindToken, "nope"); !errors.Is(err, ErrCredNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if err := f.cm.Delete("bogus", "a"); err == nil {
		t.Fatal("unknown kind accepted")
	}
}

func TestDeleteInUse(t *testing.T) {
	profiles := []config.AgentConfig{
		{Name: "p1", Bin: "claude", Runtime: config.RuntimeBox, Tokens: []string{"a"}},
		{Name: "p2", Bin: "claude", Runtime: config.RuntimeBox},
	}
	f := newCredFixture(t, config.Config{}, profiles)
	if err := f.cm.PutTokens([]config.StaticToken{tok("a", "A_TOKEN")}, map[string][]byte{"a": []byte("v")}, true); err != nil {
		t.Fatal(err)
	}
	err := f.cm.Delete(credfile.KindToken, "a")
	var inUse ErrCredInUse
	if !errors.As(err, &inUse) || !slices.Equal(inUse.By, []string{"p1"}) {
		t.Fatalf("got %v", err)
	}
	if len(f.file(t).StaticTokens) != 1 {
		t.Fatal("deleted anyway")
	}
}

func TestDeleteRemovesEntry(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	if err := f.cm.PutTokens([]config.StaticToken{tok("a", "A_TOKEN")}, map[string][]byte{"a": []byte("v")}, true); err != nil {
		t.Fatal(err)
	}
	if err := f.cm.Delete(credfile.KindToken, "a"); err != nil {
		t.Fatal(err)
	}
	if len(f.file(t).StaticTokens) != 0 || f.applyCount() != 2 {
		t.Fatalf("file=%+v apply=%d", f.file(t), f.applyCount())
	}
	if a := f.rec.actions(); !slices.Equal(a, []string{broker.CredCreated, broker.CredDeleted}) {
		t.Fatalf("audit %v", a)
	}
}

func TestRefsToCoversEveryBinding(t *testing.T) {
	profiles := []config.AgentConfig{
		{Name: "seed-aws", AWSConnections: []string{"c"}},
		{Name: "seed-gh", GitHub: &config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: "o", App: "app"}}}},
		{Name: "seed-pat", GitHub: &config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: "o", Token: "t"}}}},
		{Name: "seed-tok", Tokens: []string{"t"}},
	}
	fs := newFakeStore()
	fs.m["run-tok"] = config.AgentConfig{Name: "run-tok", Tokens: []string{"t", "u"}}
	pm := NewProfileManager(profiles, nil, "", nil, fs, func([]config.AgentConfig) {})
	if got := pm.RefsTo(credfile.KindToken, "t"); !slices.Equal(got, []string{"run-tok", "seed-pat", "seed-tok"}) {
		t.Fatalf("token: %v", got)
	}
	if got := pm.RefsTo(credfile.KindAWS, "c"); !slices.Equal(got, []string{"seed-aws"}) {
		t.Fatalf("aws: %v", got)
	}
	if got := pm.RefsTo(credfile.KindGitHubApp, "app"); !slices.Equal(got, []string{"seed-gh"}) {
		t.Fatalf("gh: %v", got)
	}
	if got := pm.RefsTo(credfile.KindToken, "none"); len(got) != 0 {
		t.Fatalf("none: %v", got)
	}
	if n := len(pm.All()); n != 5 {
		t.Fatalf("All: %d", n)
	}
}

func TestRemoveValueInUse(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	if err := f.cm.PutTokens([]config.StaticToken{tok("a", "A_TOKEN")}, map[string][]byte{"a": []byte("v")}, true); err != nil {
		t.Fatal(err)
	}
	err := f.cm.RemoveValue("a")
	var inUse ErrCredInUse
	if !errors.As(err, &inUse) || !slices.Equal(inUse.By, []string{"static_tokens/a"}) {
		t.Fatalf("got %v", err)
	}
	if !f.vals.has("a") {
		t.Fatal("removed anyway")
	}
	if err := f.cm.SetValue("loose", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := f.cm.RemoveValue("loose"); err != nil || f.vals.has("loose") {
		t.Fatalf("remove unreferenced: %v", err)
	}
}

// An agent's secrets name and an account's token_secret count when a store
// secret_source exists.
func TestRemoveValueAgentAndAccountRefs(t *testing.T) {
	base := config.Config{SecretSources: []config.SecretSource{{Type: "store"}}}
	profiles := []config.AgentConfig{{Name: "p1", Bin: "claude", Secrets: []string{"GH_TOKEN"}}}
	f := newCredFixture(t, base, profiles, account.Account{Name: "work", Provider: "claude", TokenSecret: "WORK_TOKEN"})
	f.vals.m["GH_TOKEN"] = []byte("x")
	f.vals.m["WORK_TOKEN"] = []byte("y")
	var inUse ErrCredInUse
	if err := f.cm.RemoveValue("GH_TOKEN"); !errors.As(err, &inUse) || !slices.Equal(inUse.By, []string{"agents/p1.secrets"}) {
		t.Fatalf("agent: %v", err)
	}
	if err := f.cm.RemoveValue("WORK_TOKEN"); !errors.As(err, &inUse) || !slices.Equal(inUse.By, []string{"accounts/work.token_secret"}) {
		t.Fatalf("account: %v", err)
	}
}

// Without a store secret_source, a value may still not be written under an id
// an account's token_secret or an agent's secret names: adding a store source
// later would hand that definition the web caller's value. Removing a loose
// value under such a name still works.
func TestValueUnderSecretNameRefusedWithoutStoreSource(t *testing.T) {
	profiles := []config.AgentConfig{{Name: "p1", Bin: "claude", Secrets: []string{"GH_TOKEN"}}}
	f := newCredFixture(t, config.Config{}, profiles, account.Account{Name: "work", Provider: "claude", TokenSecret: "WORK_TOKEN"})
	var inUse ErrCredInUse
	for id, by := range map[string]string{"WORK_TOKEN": "accounts/work.token_secret", "GH_TOKEN": "agents/p1.secrets"} {
		e := tok("thief", "THIEF")
		e.Value = config.KeyRef{Type: "store", ID: id}
		err := f.cm.PutTokens([]config.StaticToken{e}, map[string][]byte{"thief": []byte("chosen")}, true)
		if !errors.As(err, &inUse) || !slices.Equal(inUse.By, []string{by}) {
			t.Fatalf("%s: %v", id, err)
		}
		if f.vals.has(id) {
			t.Fatalf("%s: value set despite refusal", id)
		}
		// Without a value it is refused too, naming the reader.
		if err := f.cm.PutTokens([]config.StaticToken{e}, nil, true); !errors.As(err, &inUse) || !slices.Equal(inUse.By, []string{by}) {
			t.Fatalf("%s no value: %v", id, err)
		}
	}
	// An id equal ignoring case is the same file on macOS: refused too.
	e := tok("thief", "THIEF")
	e.Value = config.KeyRef{Type: "store", ID: "work_token"}
	if err := f.cm.PutTokens([]config.StaticToken{e}, map[string][]byte{"thief": []byte("chosen")}, true); !errors.As(err, &inUse) || !slices.Equal(inUse.By, []string{"accounts/work.token_secret"}) {
		t.Fatalf("case-folded id: %v", err)
	}
	if f.vals.has("work_token") {
		t.Fatal("case-folded value set despite refusal")
	}
	if got := f.file(t).StaticTokens; len(got) != 0 {
		t.Fatalf("file: %+v", got)
	}
	f.vals.m["WORK_TOKEN"] = []byte("loose")
	if err := f.cm.RemoveValue("WORK_TOKEN"); err != nil || f.vals.has("WORK_TOKEN") {
		t.Fatalf("remove loose value: %v", err)
	}
}

func TestPutAWSNeedsAck(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	f.chk.res = awsprobe.Result{State: awsprobe.Writes, Actions: []string{"s3:PutObject"}}
	_, err := f.cm.PutAWS(context.Background(), awsConn("c", "p", arnWrite), true, false)
	var na ErrNeedsAck
	if !errors.As(err, &na) || na.Result.State != awsprobe.Writes {
		t.Fatalf("got %v", err)
	}
	if f.fileBytes(t) != "" || f.applyCount() != 0 {
		t.Fatal("saved without ack")
	}
	if v := f.cm.Verdict("p", arnWrite); v.State != awsprobe.Writes {
		t.Fatalf("verdict not kept: %+v", v)
	}
	res, err := f.cm.PutAWS(context.Background(), awsConn("c", "p", arnWrite), true, true)
	if err != nil || res.State != awsprobe.Writes {
		t.Fatalf("ack save: %v %+v", err, res)
	}
	if len(f.file(t).AWSConnections) != 1 || f.applyCount() != 1 {
		t.Fatal("not saved")
	}
	if a := f.rec.actions(); !slices.Contains(a, broker.CredWriteAck) || a[len(a)-1] != broker.CredCreated {
		t.Fatalf("audit %v", a)
	}
}

func TestPutAWSEditLabelNoRecheck(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	if _, err := f.cm.PutAWS(context.Background(), awsConn("c", "p", arnRead), true, false); err != nil {
		t.Fatal(err)
	}
	n := f.chk.n()
	edit := awsConn("c", "p", arnRead)
	edit.Label = "Prod read"
	edit.Prod = true
	edit.Region = "eu-west-1"
	if _, err := f.cm.PutAWS(context.Background(), edit, false, false); err != nil {
		t.Fatal(err)
	}
	if f.chk.n() != n {
		t.Fatal("checker called on a label edit")
	}
	if got := f.file(t).AWSConnections[0]; got.Label != "Prod read" {
		t.Fatalf("not replaced: %+v", got)
	}
	if a := f.rec.actions(); a[len(a)-1] != broker.CredUpdated {
		t.Fatalf("audit %v", a)
	}
}

func TestPutAWSEditRoleRechecks(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	if _, err := f.cm.PutAWS(context.Background(), awsConn("c", "p", arnRead), true, false); err != nil {
		t.Fatal(err)
	}
	n := f.chk.n()
	if _, err := f.cm.PutAWS(context.Background(), awsConn("c", "p", arnWrite), false, true); err != nil {
		t.Fatal(err)
	}
	if f.chk.n() != n+1 {
		t.Fatal("role change did not re-check")
	}
	if _, err := f.cm.PutAWS(context.Background(), awsConn("c", "q", arnWrite), false, true); err != nil {
		t.Fatal(err)
	}
	if f.chk.n() != n+2 {
		t.Fatal("source_profile change did not re-check")
	}
}

func TestPutAWSNoBroker(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	f.cm.chk = nil
	if _, err := f.cm.PutAWS(context.Background(), awsConn("c", "p", arnRead), true, false); !errors.Is(err, ErrNoBroker) {
		t.Fatalf("got %v", err)
	}
	if f.fileBytes(t) != "" {
		t.Fatal("saved")
	}
}

func TestEnvRefRefused(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	e := tok("a", "A_TOKEN")
	e.Value = config.KeyRef{Type: "env", Var: "A_SRC"}
	if err := f.cm.PutTokens([]config.StaticToken{e}, nil, true); !errors.Is(err, ErrEnvRefOnWeb) {
		t.Fatalf("token: %v", err)
	}
	app := config.GitHubApp{Name: "gh", ClientID: "Iv1", PrivateKey: config.KeyRef{Type: "env", Var: "GH_KEY"}}
	if err := f.cm.PutGitHubApp(app, nil, true); !errors.Is(err, ErrEnvRefOnWeb) {
		t.Fatalf("gh: %v", err)
	}
	if f.fileBytes(t) != "" {
		t.Fatal("saved")
	}
}

func TestPrivateEgressRefused(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	e := tok("a", "A_TOKEN")
	e.Egress = []config.TokenEgress{{Host: "jira.corp.example", Private: true, CIDR: "10.0.0.0/24"}}
	if err := f.cm.PutTokens([]config.StaticToken{e}, map[string][]byte{"a": []byte("v")}, true); !errors.Is(err, ErrPrivateEgressOnWeb) {
		t.Fatalf("got %v", err)
	}
	if f.vals.has("a") {
		t.Fatal("value set")
	}
}

func TestTemplateBounded(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	e := tok("a", "A_TOKEN")
	e.Template = "Not A Catalog Id!"
	if err := f.cm.PutTokens([]config.StaticToken{e}, map[string][]byte{"a": []byte("v")}, true); err == nil {
		t.Fatal("bad template accepted")
	}
	e.Template = "datadog"
	if err := f.cm.PutTokens([]config.StaticToken{e}, map[string][]byte{"a": []byte("v")}, true); err != nil {
		t.Fatal(err)
	}
}

func TestMCPRefusedOnWeb(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	e := tok("a", "A_TOKEN")
	e.MCP = &config.TokenMCP{Server: "s", Command: "npx"}
	if err := f.cm.PutTokens([]config.StaticToken{e}, map[string][]byte{"a": []byte("v")}, true); !errors.Is(err, ErrMCPOnWeb) {
		t.Fatalf("got %v", err)
	}
}

func TestPutGitHubAppStoresKey(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	if err := f.cm.PutGitHubApp(config.GitHubApp{Name: "gh", ClientID: "Iv1"}, []byte("-----BEGIN"), true); err != nil {
		t.Fatal(err)
	}
	if !f.vals.has("gh-gh-key") {
		t.Fatalf("store: %v", f.vals.m)
	}
	got := f.file(t).GitHubApps
	if len(got) != 1 || got[0].PrivateKey != (config.KeyRef{Type: "store", ID: "gh-gh-key"}) {
		t.Fatalf("file: %+v", got)
	}
	// Edit without a new key keeps the reference.
	if err := f.cm.PutGitHubApp(config.GitHubApp{Name: "gh", ClientID: "Iv2", PrivateKey: got[0].PrivateKey}, nil, false); err != nil {
		t.Fatal(err)
	}
	if f.file(t).GitHubApps[0].ClientID != "Iv2" {
		t.Fatal("not replaced")
	}
}

// A new value may not overwrite a stored value another definition reads.
func TestValueOfAnotherEntryNotOverwritten(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	if err := f.cm.PutTokens([]config.StaticToken{tok("a", "A_TOKEN")}, map[string][]byte{"a": []byte("v")}, true); err != nil {
		t.Fatal(err)
	}
	b := tok("b", "B_TOKEN")
	b.Value = config.KeyRef{Type: "store", ID: "a"}
	err := f.cm.PutTokens([]config.StaticToken{b}, map[string][]byte{"b": []byte("other")}, true)
	var inUse ErrCredInUse
	if !errors.As(err, &inUse) {
		t.Fatalf("got %v", err)
	}
	if string(f.vals.m["a"]) != "v" {
		t.Fatal("value of a overwritten")
	}
}

func TestAuditFailureBlocksWrite(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	f.rec.err = errors.New("db locked")
	if _, err := f.cm.PutAWS(context.Background(), awsConn("c", "p", arnRead), true, false); err == nil {
		t.Fatal("want an error")
	}
	if err := f.cm.PutGitHubApp(config.GitHubApp{Name: "gh", ClientID: "Iv1"}, []byte("pem"), true); err == nil {
		t.Fatal("want an error")
	}
	if f.vals.has("gh-gh-key") {
		t.Fatal("key left behind")
	}
	if f.fileBytes(t) != "" || f.applyCount() != 0 {
		t.Fatal("write happened")
	}
	if m, _ := f.cm.Merged(); len(m.AWSConnections)+len(m.GitHubApps) != 0 {
		t.Fatal("in-memory state changed")
	}
}

func TestErrorsNeverCarryValue(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	const secret = "VALUE-DO-NOT-ECHO"
	for _, e := range []config.StaticToken{tok("a", "PATH"), tok("Bad Name", "A_TOKEN")} {
		err := f.cm.PutTokens([]config.StaticToken{e}, map[string][]byte{e.Name: []byte(secret)}, true)
		if err == nil || strings.Contains(err.Error(), secret) {
			t.Fatalf("err %v", err)
		}
	}
	if err := f.cm.PutTokens([]config.StaticToken{tok("a", "A_TOKEN")}, map[string][]byte{"other": []byte(secret)}, true); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("stray value: %v", err)
	}
}

// Review Focus 1: two tabs create the same name at once.
func TestConcurrentCreatesSameName(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = f.cm.PutTokens([]config.StaticToken{tok("x", "X_TOKEN")}, map[string][]byte{"x": []byte("v")}, true)
		}(i)
	}
	wg.Wait()
	ok, exists := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrCredExists):
			exists++
		default:
			t.Fatalf("unexpected: %v", err)
		}
	}
	if ok != 1 || exists != 1 {
		t.Fatalf("ok=%d exists=%d", ok, exists)
	}
	if !f.vals.has("x") || len(f.file(t).StaticTokens) != 1 {
		t.Fatal("state after race")
	}
}

// Review Focus 1: a profile saved against a just-deleted entry is refused with
// the existing "not defined" error, and one already stored keeps working.
func TestProfileAgainstDeletedEntry(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	if err := f.cm.PutTokens([]config.StaticToken{tok("a", "A_TOKEN")}, map[string][]byte{"a": []byte("v")}, true); err != nil {
		t.Fatal(err)
	}
	if err := f.cm.Delete(credfile.KindToken, "a"); err != nil {
		t.Fatal(err)
	}
	err := f.pm.Save(config.AgentConfig{Name: "p", Bin: "claude", Runtime: config.RuntimeBox, Tokens: []string{"a"}})
	if err == nil || !strings.Contains(err.Error(), "not defined") {
		t.Fatalf("got %v", err)
	}
	// A stale profile already naming the entry (the save raced the delete).
	f.pm.store.(*fakeStore).m["stale"] = config.AgentConfig{Name: "stale", Bin: "claude", Runtime: config.RuntimeBox, Tokens: []string{"a"}}
	if got := f.pm.RefsTo(credfile.KindToken, "a"); !slices.Equal(got, []string{"stale"}) {
		t.Fatalf("refs %v", got)
	}
	if _, err := f.cm.PutAWS(context.Background(), awsConn("c", "p", arnRead), true, false); err != nil {
		t.Fatalf("unrelated save blocked by a stale profile: %v", err)
	}
}

func TestDeleteRefusedWhenAnotherEntryDependsOnIt(t *testing.T) {
	// A file written by hand: web token b's mcp.extra names web token a.
	f := newCredFixture(t, config.Config{}, nil)
	a := tok("a", "A_TOKEN")
	a.Value = config.KeyRef{Type: "file", Path: "/a"}
	b := tok("b", "B_TOKEN")
	b.Value = config.KeyRef{Type: "file", Path: "/b"}
	b.MCP = &config.TokenMCP{Server: "s", Command: "npx", Extra: []string{"a"}}
	f.cm = NewCredentialManager(config.Config{}, credfile.File{StaticTokens: []config.StaticToken{a, b}}, f.dir, f.pm,
		f.vals, f.rec, f.chk, func(config.Config) {}, nil)
	if err := f.cm.Delete(credfile.KindToken, "a"); err == nil || !strings.Contains(err.Error(), `"b"`) {
		t.Fatalf("got %v", err)
	}
}

func TestVerdictMapBounded(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	if v := f.cm.Verdict("p", arnRead); v.Reason != awsprobe.ReasonNotChecked {
		t.Fatalf("absent: %+v", v)
	}
	for i := range maxVerdicts + 10 {
		f.cm.RecordVerdict(fmt.Sprintf("p%d", i), arnRead, awsprobe.Result{State: awsprobe.NoneFound})
	}
	if n := len(f.cm.verdicts); n != maxVerdicts {
		t.Fatalf("verdicts: %d", n)
	}
	if v := f.cm.Verdict(fmt.Sprintf("p%d", maxVerdicts+9), arnRead); v.State != awsprobe.NoneFound {
		t.Fatalf("latest lost: %+v", v)
	}
}

// A credential edit must not break a profile that binds the entry: what
// Config.Validate refuses at boot is refused at save (spec §7, Review Focus 5).
func TestEditCannotBreakBoundProfile(t *testing.T) {
	p1 := config.AgentConfig{Name: "p1", Bin: "claude", Runtime: config.RuntimeBox, Tokens: []string{"a"}, Secrets: []string{"OTHER"}}
	base := config.Config{Agents: []config.AgentConfig{p1}, BindAddr: "127.0.0.1:8899"}
	f := newCredFixture(t, base, base.Agents)
	if err := f.cm.PutTokens([]config.StaticToken{tok("a", "A_TOKEN")}, map[string][]byte{"a": []byte("v")}, true); err != nil {
		t.Fatal(err)
	}
	before, applies := f.fileBytes(t), f.applyCount()

	noEgress := tok("a", "A_TOKEN")
	noEgress.Value = config.KeyRef{Type: "store", ID: "a"}
	noEgress.Egress = nil
	collide := tok("a", "OTHER")
	collide.Value = config.KeyRef{Type: "store", ID: "a"}
	for name, e := range map[string]config.StaticToken{"egress removed": noEgress, "env collides with secrets": collide} {
		err := f.cm.PutTokens([]config.StaticToken{e}, nil, false)
		if err == nil || !strings.Contains(err.Error(), `"p1"`) {
			t.Fatalf("%s: got %v", name, err)
		}
		if f.fileBytes(t) != before || f.applyCount() != applies {
			t.Fatalf("%s: written anyway", name)
		}
	}

	ok := tok("a", "A_TOKEN")
	ok.Value = config.KeyRef{Type: "store", ID: "a"}
	ok.Label = "Renamed"
	if err := f.cm.PutTokens([]config.StaticToken{ok}, nil, false); err != nil {
		t.Fatal(err)
	}
	merged, _, errs := credfile.Merge(base, f.file(t))
	if len(errs) != 0 {
		t.Fatalf("merge errs: %v", errs)
	}
	if err := merged.Validate(); err != nil {
		t.Fatalf("boot validation after an accepted save: %v", err)
	}
}

// A runtime profile is protected the same way.
func TestEditCannotBreakRuntimeProfile(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	if _, err := f.cm.PutAWS(context.Background(), awsConn("c", "p", arnRead), true, false); err != nil {
		t.Fatal(err)
	}
	if err := f.pm.Save(config.AgentConfig{Name: "rt", Bin: "claude", Runtime: config.RuntimeBox, AWSConnections: []string{"c"},
		Tokens: []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := f.cm.PutTokens([]config.StaticToken{tok("t", "T_TOKEN")}, map[string][]byte{"t": []byte("v")}, true); err != nil {
		t.Fatal(err)
	}
	if err := f.pm.Save(config.AgentConfig{Name: "rt2", Bin: "claude", Runtime: config.RuntimeBox, Tokens: []string{"t"},
		Env: map[string]string{"X": "1"}}); err != nil {
		t.Fatal(err)
	}
	e := tok("t", "X")
	e.Value = config.KeyRef{Type: "store", ID: "t"}
	if err := f.cm.PutTokens([]config.StaticToken{e}, nil, false); err == nil || !strings.Contains(err.Error(), `"rt2"`) {
		t.Fatalf("got %v", err)
	}
}

// Boot validates the config.json seed even when a runtime profile of the same
// name overrides it, so a save is checked against the seed too.
func TestEditCannotBreakOverriddenSeed(t *testing.T) {
	p1 := config.AgentConfig{Name: "p1", Bin: "claude", Runtime: config.RuntimeBox, Tokens: []string{"a"}, Secrets: []string{"OTHER"}}
	base := config.Config{Agents: []config.AgentConfig{p1}, BindAddr: "127.0.0.1:8899"}
	f := newCredFixture(t, base, base.Agents)
	if err := f.cm.PutTokens([]config.StaticToken{tok("a", "A_TOKEN")}, map[string][]byte{"a": []byte("v")}, true); err != nil {
		t.Fatal(err)
	}
	// The UI edit of the seed stores an override that drops the bindings.
	if err := f.pm.Save(config.AgentConfig{Name: "p1", Bin: "claude", Runtime: config.RuntimeBox}); err != nil {
		t.Fatal(err)
	}
	before, applies := f.fileBytes(t), f.applyCount()
	e := tok("a", "OTHER")
	e.Value = config.KeyRef{Type: "store", ID: "a"}
	err := f.cm.PutTokens([]config.StaticToken{e}, nil, false)
	if err == nil || strings.Count(err.Error(), `"p1"`) != 1 {
		t.Fatalf("got %v", err)
	}
	if f.fileBytes(t) != before || f.applyCount() != applies {
		t.Fatal("written anyway")
	}
	merged, _, _ := credfile.Merge(base, f.file(t))
	if err := merged.Validate(); err != nil {
		t.Fatalf("boot validation: %v", err)
	}
}

// A save whose check cannot be audited does not use the signer.
func TestPutAWSCheckNeedsAuditRowFirst(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	f.rec.err = errors.New("disk full")
	_, err := f.cm.PutAWS(context.Background(), awsConn("c", "p", arnRead), true, false)
	if !errors.Is(err, ErrCredPersist) || f.chk.n() != 0 {
		t.Fatalf("err=%v checks=%d", err, f.chk.n())
	}
	f.rec.err = nil
	if _, err := f.cm.PutAWS(context.Background(), awsConn("c", "p", arnRead), true, false); err != nil {
		t.Fatal(err)
	}
	if a := f.rec.actions(); len(a) < 3 || a[0] != broker.CredChecked || f.rec.events[0].Detail != arnRead+" started" {
		t.Fatalf("audit %+v", f.rec.events)
	}
}

// A web token without a value may not point at a store id another definition
// reads (another token, an account's token_secret) or at any id it does not
// already read; a replace keeping its own id is fine.
func TestTokenStoreRefMustBeOwn(t *testing.T) {
	base := config.Config{SecretSources: []config.SecretSource{{Type: "store"}}}
	f := newCredFixture(t, base, nil, account.Account{Name: "work", Provider: "claude", TokenSecret: "WORK_TOKEN"})
	f.vals.m["WORK_TOKEN"] = []byte("acct")
	if err := f.cm.PutTokens([]config.StaticToken{tok("a", "A_TOKEN")}, map[string][]byte{"a": []byte("v")}, true); err != nil {
		t.Fatal(err)
	}
	var inUse ErrCredInUse
	b := tok("b", "B_TOKEN")
	b.Value = config.KeyRef{Type: "store", ID: "a"}
	if err := f.cm.PutTokens([]config.StaticToken{b}, nil, true); !errors.As(err, &inUse) || !slices.Equal(inUse.By, []string{"static_tokens/a"}) {
		t.Fatalf("other token's id: %v", err)
	}
	b.Value.ID = "WORK_TOKEN"
	if err := f.cm.PutTokens([]config.StaticToken{b}, nil, true); !errors.As(err, &inUse) || !slices.Equal(inUse.By, []string{"accounts/work.token_secret"}) {
		t.Fatalf("account token id: %v", err)
	}
	f.vals.m["loose"] = []byte("x")
	for _, id := range []string{"loose", "not-yet"} {
		b.Value.ID = id
		if err := f.cm.PutTokens([]config.StaticToken{b}, nil, true); !errors.Is(err, ErrForeignStoreRef) {
			t.Fatalf("%s: %v", id, err)
		}
	}
	// Replace keeping its own id, no value: allowed.
	a := tok("a", "A_TOKEN")
	a.Label = "renamed"
	a.Value = config.KeyRef{Type: "store", ID: "a"}
	if err := f.cm.PutTokens([]config.StaticToken{a}, nil, false); err != nil {
		t.Fatal(err)
	}
	// Replace moving to another token's id: refused.
	if err := f.cm.PutTokens([]config.StaticToken{tok("c", "C_TOKEN")}, map[string][]byte{"c": []byte("w")}, true); err != nil {
		t.Fatal(err)
	}
	a.Value.ID = "c"
	if err := f.cm.PutTokens([]config.StaticToken{a}, nil, false); !errors.As(err, &inUse) {
		t.Fatalf("replace onto c: %v", err)
	}
	if got := f.file(t).StaticTokens; len(got) != 2 || got[0].Value.ID != "a" {
		t.Fatalf("file: %+v", got)
	}
}

// Within one request, an entry without a value may not read the id another
// entry of the same request sets.
func TestTokenStoreRefSameRequest(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	b := tok("b", "B_TOKEN")
	b.Value = config.KeyRef{Type: "store", ID: "a"}
	err := f.cm.PutTokens([]config.StaticToken{tok("a", "A_TOKEN"), b}, map[string][]byte{"a": []byte("v")}, true)
	if !errors.Is(err, ErrForeignStoreRef) {
		t.Fatalf("got %v", err)
	}
	if f.vals.has("a") {
		t.Fatal("value set despite refusal")
	}
}

func TestGitHubAppStoreRefMustBeOwn(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	if err := f.cm.PutTokens([]config.StaticToken{tok("a", "A_TOKEN")}, map[string][]byte{"a": []byte("v")}, true); err != nil {
		t.Fatal(err)
	}
	var inUse ErrCredInUse
	app := config.GitHubApp{Name: "gh", ClientID: "Iv1", PrivateKey: config.KeyRef{Type: "store", ID: "a"}}
	if err := f.cm.PutGitHubApp(app, nil, true); !errors.As(err, &inUse) || !slices.Equal(inUse.By, []string{"static_tokens/a"}) {
		t.Fatalf("got %v", err)
	}
	app.PrivateKey = config.KeyRef{}
	if err := f.cm.PutGitHubApp(app, []byte("-----BEGIN"), true); err != nil {
		t.Fatal(err)
	}
	app.PrivateKey = config.KeyRef{Type: "store", ID: "gh-gh-key"}
	if err := f.cm.PutGitHubApp(app, nil, false); err != nil {
		t.Fatalf("own id: %v", err)
	}
}

// A new key on replace goes to the id the App already reads.
func TestGitHubAppReplaceKeepsCustomKeyID(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	app := config.GitHubApp{Name: "gh", ClientID: "Iv1", PrivateKey: config.KeyRef{Type: "store", ID: "custom-key"}}
	if err := f.cm.PutGitHubApp(app, []byte("k1"), true); err != nil {
		t.Fatal(err)
	}
	if err := f.cm.PutGitHubApp(config.GitHubApp{Name: "gh", ClientID: "Iv1"}, []byte("k2"), false); err != nil {
		t.Fatal(err)
	}
	if string(f.vals.m["custom-key"]) != "k2" || f.vals.has("gh-gh-key") {
		t.Fatalf("store: %v", f.vals.m)
	}
	if got := f.file(t).GitHubApps[0].PrivateKey; got != (config.KeyRef{Type: "store", ID: "custom-key"}) {
		t.Fatalf("ref: %+v", got)
	}
}

// A replace that sends a key and names another store id still writes the key
// under the App's own id (the token rule): the old id is never orphaned.
func TestGitHubAppReplaceOwnIDWins(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	if err := f.cm.PutGitHubApp(config.GitHubApp{Name: "gh", ClientID: "Iv1"}, []byte("k1"), true); err != nil {
		t.Fatal(err)
	}
	app := config.GitHubApp{Name: "gh", ClientID: "Iv1", PrivateKey: config.KeyRef{Type: "store", ID: "elsewhere"}}
	if err := f.cm.PutGitHubApp(app, []byte("k2"), false); err != nil {
		t.Fatal(err)
	}
	if string(f.vals.m["gh-gh-key"]) != "k2" || f.vals.has("elsewhere") {
		t.Fatalf("store: %v", f.vals.m)
	}
	if got := f.file(t).GitHubApps[0].PrivateKey; got != (config.KeyRef{Type: "store", ID: "gh-gh-key"}) {
		t.Fatalf("ref: %+v", got)
	}
}

// A write that reaches an unavailable Keychain says so with the fix (503,
// store_unavailable), not as a generic persist failure or "store missing".
func TestWriteCredErrUnavailable(t *testing.T) {
	ue := &secretstore.UnavailableError{Kind: secretstore.KindAccess, Reason: "denied"}
	err := storeErr("put token", fmt.Errorf("get: %w", ue))
	if errors.Is(err, ErrCredPersist) || !errors.Is(err, secretstore.ErrKeeperUnavailable) {
		t.Fatalf("storeErr = %v, want the unavailable error passed on", err)
	}
	w := httptest.NewRecorder()
	writeCredErr(w, err)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), ue.Fix()) || !strings.Contains(w.Body.String(), "store_unavailable") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// An account's own pasted token is read straight from the store with no store
// secret_source, so its value is in use: removing it while the account still
// points at it is refused, and allowed once the account lets go.
func TestOwnAccountTokenValueInUseWithoutStoreSource(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil, account.Account{Name: "work", Provider: "claude", TokenSecret: "ACCT_WORK_TOKEN"})
	if err := f.cm.SetValue("ACCT_WORK_TOKEN", []byte("sk-ant-oat01-x")); err != nil {
		t.Fatal(err)
	}
	var inUse ErrCredInUse
	if err := f.cm.RemoveValue("ACCT_WORK_TOKEN"); !errors.As(err, &inUse) || !slices.Equal(inUse.By, []string{"accounts/work.token_secret"}) {
		t.Fatalf("remove while linked: %v", err)
	}
	if !f.vals.has("ACCT_WORK_TOKEN") {
		t.Fatal("value removed despite refusal")
	}
}

func TestReplaceRecipeTokenIsServerOnlyAndGuarded(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	seed := config.StaticToken{Name: "atl", Provider: "atlassian", Template: "atlassian", Label: "Atlassian",
		Env: []string{"JIRA_API_TOKEN"}, Egress: []config.TokenEgress{{Host: "acme.atlassian.net"}},
		ConfigEnv: map[string]string{"JIRA_URL": "https://acme.atlassian.net"}}
	if err := f.cm.PutTokens([]config.StaticToken{seed}, map[string][]byte{"atl": []byte("old")}, true); err != nil {
		t.Fatal(err)
	}
	from, _ := f.cm.TokenEntry("atl")
	built := from.Clone()
	built.Kind, built.Env = "jira-scoped", []string{"JIRA_API_TOKEN"}
	built.Egress = []config.TokenEgress{{Host: "api.atlassian.com"}}
	built.ConfigEnv = map[string]string{"JIRA_URL": "https://api.atlassian.com/ex/jira/x"}
	built.Label, built.Prod = "Work", true

	// Refused: nothing client-controlled outside Label/Prod/Description moves.
	for name, c := range map[string]struct {
		mut  func(*config.StaticToken)
		from func(*config.StaticToken)
		val  string
	}{
		"name":     {mut: func(e *config.StaticToken) { e.Name = "other" }, val: "new"},
		"template": {mut: func(e *config.StaticToken) { e.Template = "sentry" }, val: "new"},
		"provider": {mut: func(e *config.StaticToken) { e.Provider = "other" }, val: "new"},
		"empty":    {mut: func(*config.StaticToken) {}, val: ""},
		"stale":    {mut: func(*config.StaticToken) {}, from: func(e *config.StaticToken) { e.Env = []string{"OLD_TOKEN"} }, val: "new"},
	} {
		b, fr := built.Clone(), from.Clone()
		c.mut(&b)
		if c.from != nil {
			c.from(&fr)
		}
		if err := f.cm.ReplaceRecipeToken(fr, b, []byte(c.val)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if err := f.cm.ReplaceRecipeToken(config.StaticToken{Name: "nope", Template: "atlassian"}, config.StaticToken{Name: "nope", Template: "atlassian"}, []byte("v")); !errors.Is(err, ErrCredNotFound) {
		t.Errorf("missing token: %v", err)
	}
	if got := f.file(t).StaticTokens[0]; !reflect.DeepEqual(got, from) || string(f.vals.m["atl"]) != "old" {
		t.Fatalf("a refused rebuild changed something: %+v %q", got, f.vals.m["atl"])
	}
	stale := from.Clone()
	stale.Env = []string{"OLD_TOKEN"}
	if err := f.cm.ReplaceRecipeToken(stale, built, []byte("new")); !errors.Is(err, ErrCredChanged) {
		t.Errorf("stale from: %v", err)
	}

	// Allowed: the kind-decided fields and the label/prod move, the rest stays.
	if err := f.cm.ReplaceRecipeToken(from, built, []byte("new")); err != nil {
		t.Fatal(err)
	}
	got := f.file(t).StaticTokens[0]
	want := from.Clone()
	want.Kind, want.Egress, want.ConfigEnv, want.Label, want.Prod = built.Kind, built.Egress, built.ConfigEnv, "Work", true
	if !reflect.DeepEqual(got, want) || string(f.vals.m["atl"]) != "new" {
		t.Fatalf("got %+v value %q\nwant %+v", got, f.vals.m["atl"], want)
	}
	if a := f.rec.actions(); a[len(a)-1] != broker.CredUpdated {
		t.Fatalf("audit %+v", f.rec.events)
	}
}

func TestReplaceRecipeTokenAuditFailureKeepsTheEntry(t *testing.T) {
	f := newCredFixture(t, config.Config{}, nil)
	seed := config.StaticToken{Name: "atl", Provider: "atlassian", Template: "atlassian",
		Env: []string{"JIRA_API_TOKEN"}, Egress: []config.TokenEgress{{Host: "acme.atlassian.net"}}}
	if err := f.cm.PutTokens([]config.StaticToken{seed}, map[string][]byte{"atl": []byte("old")}, true); err != nil {
		t.Fatal(err)
	}
	from, _ := f.cm.TokenEntry("atl")
	built := from.Clone()
	built.Kind, built.Egress = "jira-scoped", []config.TokenEgress{{Host: "api.atlassian.com"}}
	f.rec.err = errors.New("audit down")
	if err := f.cm.ReplaceRecipeToken(from, built, []byte("new")); !errors.Is(err, ErrCredPersist) {
		t.Fatalf("got %v", err)
	}
	if got := f.file(t).StaticTokens[0]; !reflect.DeepEqual(got, from) {
		t.Fatalf("the entry changed: %+v", got)
	}
	if e, _ := f.cm.TokenEntry("atl"); !reflect.DeepEqual(e, from) {
		t.Fatalf("the manager's copy changed: %+v", e)
	}
}

// default's token is read straight from the store too, so the id it points at,
// its own or the combined claude-box's, is claimed: no token or GitHub App
// entry may read or write it, and it cannot be removed.
func TestDefaultTokenValueIsClaimed(t *testing.T) {
	for name, tc := range map[string]struct {
		id    string
		point func(s *account.Store, id string) error
	}{
		"its own": {account.TokenID(account.Default), func(s *account.Store, id string) error {
			_, err := s.SetDefaultToken(id)
			return err
		}},
		"combined claude-box": {account.TokenID(account.BoxAccount), func(s *account.Store, id string) error {
			if _, err := s.Create(account.Account{Name: account.BoxAccount, Provider: account.ProviderClaude, TokenSecret: id}); err != nil {
				return err
			}
			_, err := s.RecordCombined(id)
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			data := t.TempDir()
			s, err := account.Open(filepath.Join(data, "accounts.json"), data, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := tc.point(s, tc.id); err != nil {
				t.Fatal(err)
			}
			f := newCredFixture(t, config.Config{}, nil)
			f.cm.accounts = AccountsOf(s)
			want := []string{"accounts/default.token_secret"}
			var inUse ErrCredInUse
			refused := func(what string, err error) {
				t.Helper()
				if !errors.As(err, &inUse) || !slices.Equal(inUse.By, want) {
					t.Fatalf("%s = %v, want in use by %v", what, err, want)
				}
			}
			e := tok("thief", "THIEF")
			e.Value = config.KeyRef{Type: "store", ID: tc.id}
			app := config.GitHubApp{Name: "gh", ClientID: "Iv1", PrivateKey: config.KeyRef{Type: "store", ID: tc.id}}
			refused("token with a value", f.cm.PutTokens([]config.StaticToken{e}, map[string][]byte{"thief": []byte("chosen")}, true))
			refused("token without one", f.cm.PutTokens([]config.StaticToken{e}, nil, true))
			refused("app with a key", f.cm.PutGitHubApp(app, []byte("chosen"), true))
			refused("app without one", f.cm.PutGitHubApp(app, nil, true))
			if f.vals.has(tc.id) {
				t.Fatal("value set despite refusal")
			}
			f.vals.m[tc.id] = []byte("the box token")
			refused("RemoveValue", f.cm.RemoveValue(tc.id))
			if !f.vals.has(tc.id) {
				t.Fatal("value removed despite refusal")
			}
		})
	}
}
