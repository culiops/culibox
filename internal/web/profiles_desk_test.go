package web

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/desk"
	"github.com/culiops/culibox/internal/store"
)

// Not under /home: on macOS that is a link into /System, which no box gets.
const deskTestPath = "/srv/u/culibox"

// deskPM is a manager with one config profile and the built-in Desk profile
// named "desk", locked to deskTestPath. record counts the RecordProfileName hook.
func deskPM(t *testing.T, fs *fakeStore, record func() error) (*ProfileManager, *[]config.AgentConfig) {
	t.Helper()
	var applied []config.AgentConfig
	seeds := []config.AgentConfig{
		{Name: "claude", Bin: "claude"},
		desk.Profile("desk", "claude", deskTestPath),
	}
	opts := []config.OptionDef{{Key: "model", Label: "Model", Type: config.OptEnum, Choices: []string{"opus", "sonnet"}}}
	pm := NewProfileManager(seeds, opts, "", nil, fs, func(a []config.AgentConfig) { applied = a })
	pm.SetBuiltin([]string{"desk"})
	pm.SetLocked("desk", func(p config.AgentConfig) config.AgentConfig { return desk.Lock(p, deskTestPath) })
	if record != nil {
		pm.SetBeforeSave("desk", record)
	}
	return pm, &applied
}

func deskView(t *testing.T, pm *ProfileManager) ProfileView {
	t.Helper()
	for _, v := range pm.Views() {
		if v.Name == "desk" {
			return v
		}
	}
	t.Fatal("no desk view")
	return ProfileView{}
}

func TestDeskViewIsBuiltinEditableAndLocked(t *testing.T) {
	pm, _ := deskPM(t, newFakeStore(), nil)
	v := deskView(t, pm)
	if !v.Editable || v.Source != ProfileSourceBuiltin || !v.Desk {
		t.Fatalf("view = editable %v source %q desk %v", v.Editable, v.Source, v.Desk)
	}
	want := []string{"default_cwd", "clone_of", "aws", "aws_connections", "github", "tokens", "secrets"}
	if !reflect.DeepEqual(v.Locked, want) {
		t.Fatalf("locked = %v", v.Locked)
	}
	// Boxed by default, not box-only: New session offers Host for Desk too.
	if v.Runtime != config.RuntimeBox || v.DefaultCwd != deskTestPath || v.BoxOnly {
		t.Fatalf("view = %+v", v)
	}
	// Another profile is none of that.
	for _, o := range pm.Views() {
		if o.Name == "claude" && (o.Desk || o.Locked != nil) {
			t.Fatalf("claude marked as Desk: %+v", o)
		}
	}
	// Still builtin and editable once an override is stored.
	p, _ := pm.Get("desk")
	p.Account = ""
	if err := pm.Save(p); err != nil {
		t.Fatal(err)
	}
	if v := deskView(t, pm); !v.Editable || v.Source != ProfileSourceBuiltin {
		t.Fatalf("after override: editable %v source %q", v.Editable, v.Source)
	}
}

func TestDeskSaveRefusesLockedChanges(t *testing.T) {
	const msg = "Desk's folder and credentials are fixed"
	cases := map[string]func(*config.AgentConfig){
		"default_cwd": func(p *config.AgentConfig) { p.DefaultCwd = "/elsewhere" },
		"clone_of":    func(p *config.AgentConfig) { p.CloneOf = "/repo" },
		"tokens":      func(p *config.AgentConfig) { p.Tokens = []string{"t"} },
		"secrets":     func(p *config.AgentConfig) { p.Secrets = []string{"X"} },
		"conns":       func(p *config.AgentConfig) { p.AWSConnections = []string{"c"} },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			fs := newFakeStore()
			pm, _ := deskPM(t, fs, nil)
			p, _ := pm.Get("desk")
			mut(&p)
			err := pm.Save(p)
			if err == nil || !strings.Contains(err.Error(), msg) {
				t.Fatalf("err = %v, want %q", err, msg)
			}
			if _, ok := fs.m["desk"]; ok {
				t.Fatal("a refused save was stored")
			}
		})
	}
}

func TestDeskSaveKeepsEditableChanges(t *testing.T) {
	fs := newFakeStore()
	pm, applied := deskPM(t, fs, nil)
	p, _ := pm.Get("desk")
	p.Account = ""
	p.Options = map[string]any{"model": "opus"}
	p.EgressAllow = []string{"example.com"}
	if err := pm.Save(p); err != nil {
		t.Fatalf("editable change refused: %v", err)
	}
	got, ok := pm.Get("desk")
	if !ok || got.Options["model"] != "opus" || len(got.EgressAllow) != 1 {
		t.Fatalf("not kept: %+v", got)
	}
	if got.Runtime != config.RuntimeBox || got.BoxOnly || got.DefaultCwd != deskTestPath {
		t.Fatalf("locked fields lost: %+v", got)
	}
	var pushed config.AgentConfig
	for _, a := range *applied {
		if a.Name == "desk" {
			pushed = a
		}
	}
	if pushed.Options["model"] != "opus" {
		t.Fatalf("launcher not told: %+v", pushed)
	}
}

// The tier is the user's: a save may move Desk to Host or lock it to the box,
// and either is stored and handed to the launcher as saved.
func TestDeskSaveTakesTheTier(t *testing.T) {
	for name, c := range map[string]struct {
		rt      string
		boxOnly bool
	}{"host": {config.RuntimeHost, false}, "box only": {config.RuntimeBox, true}} {
		t.Run(name, func(t *testing.T) {
			fs := newFakeStore()
			pm, applied := deskPM(t, fs, nil)
			p, _ := pm.Get("desk")
			p.Runtime, p.BoxOnly = c.rt, c.boxOnly
			if err := pm.CheckLocked(p); err != nil {
				t.Fatalf("CheckLocked = %v", err)
			}
			if err := pm.Save(p); err != nil {
				t.Fatalf("tier change refused: %v", err)
			}
			for _, got := range []config.AgentConfig{deskGet(t, pm, "desk"), deskApplied(t, *applied, "desk")} {
				if got.Runtime != c.rt || got.BoxOnly != c.boxOnly || got.DefaultCwd != deskTestPath {
					t.Fatalf("tier not kept: %+v", got)
				}
			}
		})
	}
}

// An override an earlier build stored carries box_only (its save refused one
// without it); it is the user's setting now and is kept, as the docs say: Box
// only stays on until the user turns it off or resets Desk.
func TestDeskMergedKeepsBoxOnlyOfAnOlderOverride(t *testing.T) {
	fs := newFakeStore()
	fs.m["desk"] = config.AgentConfig{Name: "desk", Bin: "claude", Runtime: config.RuntimeBox, BoxOnly: true, DefaultCwd: deskTestPath, Options: map[string]any{"model": "opus"}}
	pm, applied := deskPM(t, fs, nil)
	for _, got := range []config.AgentConfig{deskGet(t, pm, "desk"), deskApplied(t, *applied, "desk")} {
		if !got.BoxOnly || got.Runtime != config.RuntimeBox {
			t.Fatalf("box_only of the older override not kept: %+v", got)
		}
	}
	p := deskGet(t, pm, "desk")
	p.BoxOnly = false
	if err := pm.Save(p); err != nil {
		t.Fatalf("turning Box only off refused: %v", err)
	}
	if deskGet(t, pm, "desk").BoxOnly {
		t.Fatal("Box only still on after the save")
	}
}

func TestDeskMergedForcesLockedFieldsOfAStoredOverride(t *testing.T) {
	fs := newFakeStore()
	// What a rolled-back binary, which treats desk as an ordinary profile, could have stored.
	fs.m["desk"] = config.AgentConfig{
		Name: "desk", Bin: "claude", Runtime: config.RuntimeHost, DefaultCwd: "/elsewhere",
		AWSConnections: []string{"prod"}, Tokens: []string{"t"}, Secrets: []string{"X"}, CloneOf: "/r", Account: "work",
		Options: map[string]any{"model": "opus"},
	}
	pm, applied := deskPM(t, fs, nil)
	for _, got := range []config.AgentConfig{deskGet(t, pm, "desk"), deskApplied(t, *applied, "desk")} {
		if got.DefaultCwd != deskTestPath ||
			got.AWSConnections != nil || got.Tokens != nil || got.Secrets != nil || got.CloneOf != "" {
			t.Fatalf("locked fields not forced: %+v", got)
		}
		if got.Runtime != config.RuntimeHost || got.BoxOnly || got.Account != "work" || got.Options["model"] != "opus" {
			t.Fatalf("editable fields not kept: %+v", got)
		}
	}
	// The stored copy is untouched: merged forces at read, it does not rewrite.
	if fs.m["desk"].Runtime != config.RuntimeHost {
		t.Fatal("merged rewrote the store")
	}
}

func TestDeskLockedFieldsDoNotTouchOtherProfiles(t *testing.T) {
	fs := newFakeStore()
	fs.m["claude"] = config.AgentConfig{Name: "claude", Bin: "claude", Runtime: config.RuntimeHost, Tokens: []string{"t"}}
	pm, _ := deskPM(t, fs, nil)
	got := deskGet(t, pm, "claude")
	if got.Runtime != config.RuntimeHost || len(got.Tokens) != 1 {
		t.Fatalf("claude changed: %+v", got)
	}
}

func TestDeskRemoveResetsAnOverrideButNotTheBuiltIn(t *testing.T) {
	const msg = "Desk is built in and cannot be deleted; use Reset to drop your changes."
	fs := newFakeStore()
	pm, _ := deskPM(t, fs, nil)

	// No override: the built-in itself. Both entry points refuse, with the message.
	if err := pm.Delete("desk"); err == nil || err.Error() != msg || !errors.Is(err, ErrDeskBuiltin) {
		t.Fatalf("Delete with no override = %v", err)
	}
	p := deskGet(t, pm, "desk")
	if err := pm.Remove("desk", profileRev(p)); err == nil || err.Error() != msg {
		t.Fatalf("Remove with no override = %v", err)
	}
	if _, ok := pm.Get("desk"); !ok {
		t.Fatal("the built-in went away")
	}

	// With an override: Remove is Reset, and the built-in is back.
	p.Options = map[string]any{"model": "opus"}
	if err := pm.Save(p); err != nil {
		t.Fatal(err)
	}
	cur := deskGet(t, pm, "desk")
	if err := pm.Remove("desk", profileRev(cur)); err != nil {
		t.Fatalf("Reset refused: %v", err)
	}
	if _, ok := fs.m["desk"]; ok {
		t.Fatal("override not dropped")
	}
	if got := deskGet(t, pm, "desk"); got.Options != nil {
		t.Fatalf("not back to the default: %+v", got)
	}
	// And Delete works the same way for an override.
	if err := pm.Save(p); err != nil {
		t.Fatal(err)
	}
	if err := pm.Delete("desk"); err != nil {
		t.Fatalf("Delete of an override: %v", err)
	}
	// A profile that is not Desk keeps its own ErrNotFound.
	if err := pm.Delete("claude"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Delete claude = %v", err)
	}
}

func TestDeskFirstSaveRecordsTheProfileName(t *testing.T) {
	fs := newFakeStore()
	calls := 0
	pm, _ := deskPM(t, fs, func() error { calls++; return nil })
	p := deskGet(t, pm, "desk")
	p.Options = map[string]any{"model": "opus"}
	if err := pm.Save(p); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("hook ran %d times on the first save", calls)
	}
	// Another profile's save never runs it.
	if err := pm.Save(config.AgentConfig{Name: "other", Bin: "claude"}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("hook ran for another profile (%d)", calls)
	}
}

func TestDeskSaveFailsWhenTheNameCannotBeRecorded(t *testing.T) {
	fs := newFakeStore()
	pm, _ := deskPM(t, fs, func() error { return errors.New("desk.json is damaged") })
	p := deskGet(t, pm, "desk")
	p.Options = map[string]any{"model": "opus"}
	err := pm.Save(p)
	if err == nil || !strings.Contains(err.Error(), "desk.json is damaged") {
		t.Fatalf("err = %v", err)
	}
	if _, ok := fs.m["desk"]; ok {
		t.Fatal("override written although the name was not recorded")
	}
}

func deskGet(t *testing.T, pm *ProfileManager, name string) config.AgentConfig {
	t.Helper()
	p, ok := pm.Get(name)
	if !ok {
		t.Fatalf("no profile %q", name)
	}
	return p
}

func deskApplied(t *testing.T, all []config.AgentConfig, name string) config.AgentConfig {
	t.Helper()
	for _, a := range all {
		if a.Name == name {
			return a
		}
	}
	t.Fatalf("%q not applied", name)
	return config.AgentConfig{}
}

func TestDeskAPIRefusals(t *testing.T) {
	pm, _ := deskPM(t, newFakeStore(), nil)
	s := &Server{Profiles: pm}
	schema := profileSchema()

	// A PUT that adds a secret is refused the same way.
	sp := deskGet(t, pm, "desk")
	srev := profileRev(sp)
	sp.Secrets = []string{"X"}
	sbody, _ := json.Marshal(profileDoc{AgentConfig: sp, Rev: &srev, Schema: &schema})
	if rec := doJSON(t, s.handleProfile, "PUT", "/api/profiles/desk", string(sbody)); rec.Code != 400 ||
		!strings.Contains(rec.Body.String(), "Desk's folder and credentials are fixed") {
		t.Fatalf("PUT with secrets = %d %s", rec.Code, rec.Body)
	}

	// A PUT that moves the folder is told the fields are fixed.
	p := deskGet(t, pm, "desk")
	rev := profileRev(p)
	p.DefaultCwd = "/elsewhere"
	body, _ := json.Marshal(profileDoc{AgentConfig: p, Rev: &rev, Schema: &schema})
	rec := doJSON(t, s.handleProfile, "PUT", "/api/profiles/desk", string(body))
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "Desk's folder and credentials are fixed") {
		t.Fatalf("PUT = %d %s", rec.Code, rec.Body)
	}

	// DELETE of the built-in is a 409 with the Reset message and its own code.
	rec = doJSON(t, s.handleProfile, "DELETE", "/api/profiles/desk?rev="+rev, "")
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "desk_builtin") ||
		!strings.Contains(rec.Body.String(), "Desk is built in and cannot be deleted; use Reset to drop your changes.") {
		t.Fatalf("DELETE = %d %s", rec.Code, rec.Body)
	}

	// A PUT that sets the host tier is taken: the tier is the user's.
	hp := deskGet(t, pm, "desk")
	hp.Runtime = config.RuntimeHost
	hbody, _ := json.Marshal(profileDoc{AgentConfig: hp, Rev: &rev, Schema: &schema})
	if hrec := doJSON(t, s.handleProfile, "PUT", "/api/profiles/desk", string(hbody)); hrec.Code != 200 {
		t.Fatalf("PUT host = %d %s", hrec.Code, hrec.Body)
	}
	if got := deskGet(t, pm, "desk"); got.Runtime != config.RuntimeHost {
		t.Fatalf("host not stored: %+v", got)
	}
}

func TestSaveRefusesAWorkspaceInsideDesksGuides(t *testing.T) {
	pm, _ := deskPM(t, newFakeStore(), nil)
	pm.SetGuidesDir(func() string { return deskTestPath })
	refuse := func(cwd string) {
		t.Helper()
		err := pm.Save(config.AgentConfig{Name: "w", Bin: "claude", Runtime: config.RuntimeBox, DefaultCwd: cwd})
		want := cwd + " is inside Desk's guides folder, which CuliBox replaces; choose another folder."
		if err == nil || err.Error() != want {
			t.Fatalf("Save(%q) = %v, want %q", cwd, err, want)
		}
		if _, ok := pm.Get("w"); ok {
			t.Fatalf("profile with cwd %q was stored", cwd)
		}
	}
	refuse(deskTestPath + "/guides")
	refuse(deskTestPath + "/guides/docs")
	refuse(deskTestPath + "/notes/../guides/docs")
	// A clone profile's folder is its default_cwd too.
	err := pm.Save(config.AgentConfig{Name: "c", Bin: "claude", Runtime: config.RuntimeBox, CloneOf: "/srv/u/repo", DefaultCwd: deskTestPath + "/guides/clone"})
	if err == nil || !strings.Contains(err.Error(), "inside Desk's guides folder") {
		t.Fatalf("clone save = %v", err)
	}
	// Host tier too: the folder is replaced whatever the tier.
	err = pm.Save(config.AgentConfig{Name: "h", Bin: "bash", Runtime: config.RuntimeHost, DefaultCwd: deskTestPath + "/guides"})
	if err == nil || !strings.Contains(err.Error(), "inside Desk's guides folder") {
		t.Fatalf("host save = %v", err)
	}
	// Neighbours are fine, and so is no Desk wired.
	for _, ok := range []string{deskTestPath + "/guides2", deskTestPath + "/notes", "/srv/u/proj"} {
		if err := pm.Save(config.AgentConfig{Name: "ok", Bin: "bash", Runtime: config.RuntimeHost, DefaultCwd: ok}); err != nil {
			t.Fatalf("Save(%q) = %v", ok, err)
		}
	}
	bare := NewProfileManager(nil, nil, "", nil, newFakeStore(), func([]config.AgentConfig) {})
	if err := bare.Save(config.AgentConfig{Name: "w", Bin: "bash", Runtime: config.RuntimeHost, DefaultCwd: deskTestPath + "/guides"}); err != nil {
		t.Fatalf("no Desk wired, got %v", err)
	}
}

// The save check is by identity, as the spawn's is: a symlinked spelling of
// Desk's guides folder (and a path below it that does not exist yet) is refused.
func TestSaveRefusesAnotherSpellingOfDesksGuides(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dp := filepath.Join(root, "culibox")
	if err := os.MkdirAll(filepath.Join(dp, "guides", "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "d")
	if err := os.Symlink(dp, alias); err != nil {
		t.Fatal(err)
	}
	pm, _ := deskPM(t, newFakeStore(), nil)
	pm.SetGuidesDir(func() string { return dp })
	for _, cwd := range []string{filepath.Join(alias, "guides"), filepath.Join(alias, "guides", "docs", "new")} {
		err := pm.Save(config.AgentConfig{Name: "w", Bin: "bash", Runtime: config.RuntimeHost, DefaultCwd: cwd})
		if err == nil || !strings.Contains(err.Error(), "inside Desk's guides folder") {
			t.Fatalf("Save(%q) = %v, want the guides refusal", cwd, err)
		}
	}
	if err := pm.Save(config.AgentConfig{Name: "w", Bin: "bash", Runtime: config.RuntimeHost, DefaultCwd: alias}); err != nil {
		t.Fatalf("Desk's own folder through the link: %v", err)
	}
}
