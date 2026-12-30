package launcher

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/datacompat"
)

func TestLauncherGitHubForClones(t *testing.T) {
	g := &config.GitHubBinding{
		Owners:      []config.GitHubOwner{{Owner: "acme", App: "main", Repos: []string{"api"}}},
		Permissions: map[string]string{"contents": "read"},
		EgressAllow: []string{"registry.npmjs.org"},
	}
	l := New([]config.AgentConfig{{Name: "c", Bin: "claude", GitHub: g}, {Name: "plain", Bin: "claude"}}, fakeResolver{}, nil)
	got := l.GitHubFor("c")
	if got == nil || got.Owners[0].Owner != "acme" {
		t.Fatalf("got %+v", got)
	}
	if l.GitHubFor("plain") != nil || l.GitHubFor("missing") != nil {
		t.Fatal("unbound/missing must be nil")
	}
	got.Owners[0].Owner = "mutated"
	got.Owners[0].Repos[0] = "mutated"
	got.Permissions["contents"] = "mutated"
	got.EgressAllow[0] = "mutated"
	again := l.GitHubFor("c")
	if again.Owners[0].Owner != "acme" || again.Owners[0].Repos[0] != "api" || again.Permissions["contents"] != "read" || again.EgressAllow[0] != "registry.npmjs.org" {
		t.Fatalf("GitHubFor must return a deep copy, got %+v", again)
	}
}

func TestLauncherTakesAppPermissionsAway(t *testing.T) {
	g := &config.GitHubBinding{
		Owners:         []config.GitHubOwner{{Owner: "acme", App: "main", Repos: []string{"shop-web"}}},
		AppPermissions: map[string]string{"vulnerability_alerts": "read"},
	}
	l := New([]config.AgentConfig{{Name: "c", Bin: "claude", GitHub: g}}, fakeResolver{}, nil)
	if got := l.GitHubFor("c"); got == nil || got.AppPermissions != nil {
		t.Fatalf("a session's binding holds app permissions: %+v", got)
	}
	stored, ok := l.agent("c")
	if !ok || stored.GitHub.AppPermissions["vulnerability_alerts"] != "read" {
		t.Fatalf("the project lost its app permissions: %+v", stored.GitHub)
	}
	cp := stored.GitHub.Clone()
	if cp.AppPermissions["vulnerability_alerts"] != "read" {
		t.Fatalf("Clone dropped the app permissions: %+v", cp)
	}
	cp.AppPermissions["vulnerability_alerts"] = "mutated"
	if g.AppPermissions["vulnerability_alerts"] != "read" {
		t.Fatal("Clone shares the app permissions map")
	}
}

func TestLauncherEgressForClones(t *testing.T) {
	l := New([]config.AgentConfig{{Name: "c", Bin: "claude", EgressAllow: []string{"pkg.example"}, EgressOpen: true}, {Name: "plain", Bin: "claude"}}, fakeResolver{}, nil)
	allow, open := l.EgressFor("c")
	if !reflect.DeepEqual(allow, []string{"pkg.example"}) || !open {
		t.Fatalf("got %v %v", allow, open)
	}
	allow[0] = "mutated"
	if again, _ := l.EgressFor("c"); again[0] != "pkg.example" {
		t.Fatalf("EgressFor must return a copy, got %v", again)
	}
	for _, name := range []string{"plain", "missing"} {
		if a, o := l.EgressFor(name); a != nil || o {
			t.Fatalf("%s: got %v %v", name, a, o)
		}
	}
}

// #95: a running session's profile policy, or ok=false (fail closed) for a
// profile that is gone. A project saved as Host is not gone: its Box sessions
// run with the empty websites list it has.
func TestLauncherLiveEgressFor(t *testing.T) {
	l := New([]config.AgentConfig{
		{Name: "c", Bin: "claude", Runtime: config.RuntimeBox, EgressAllow: []string{"pkg.example"}, EgressOpen: true},
		{Name: "dflt", Bin: "claude"},
		{Name: "h", Bin: "claude", Runtime: config.RuntimeHost},
		// Only a hand-edited profiles.json holds this: websites are refused on a save as Host.
		{Name: "edited", Bin: "claude", Runtime: config.RuntimeHost, EgressAllow: []string{"pkg.example"}, EgressOpen: true},
		{Name: "odd", Bin: "claude", Runtime: "vm", EgressAllow: []string{"pkg.example"}, EgressOpen: true},
	}, fakeResolver{}, nil)
	allow, open, ok := l.LiveEgressFor("c")
	if !ok || !reflect.DeepEqual(allow, []string{"pkg.example"}) || !open {
		t.Fatalf("c: %v %v %v", allow, open, ok)
	}
	allow[0] = "mutated"
	if again, _, _ := l.LiveEgressFor("c"); again[0] != "pkg.example" {
		t.Fatalf("LiveEgressFor must return a copy, got %v", again)
	}
	if a, o, ok := l.LiveEgressFor("dflt"); !ok || a != nil || o {
		t.Fatalf("a box profile with no policy: %v %v %v", a, o, ok)
	}
	for _, name := range []string{"h", "edited", "odd"} {
		if a, o, ok := l.LiveEgressFor(name); !ok || a != nil || o {
			t.Fatalf("%s: %v %v %v, want an empty policy of its own", name, a, o, ok)
		}
	}
	if a, o, ok := l.LiveEgressFor("missing"); ok || a != nil || o {
		t.Fatalf("missing: %v %v %v, want fail closed", a, o, ok)
	}
	// A profile naming no tier on a host-default instance is not "removed".
	l.SetDefaultRuntime(config.RuntimeHost)
	if a, o, ok := l.LiveEgressFor("dflt"); !ok || a != nil || o {
		t.Fatalf("host-default dflt: %v %v %v", a, o, ok)
	}
	// Renamed: the old name is gone.
	l.SetAgents([]config.AgentConfig{{Name: "c2", Bin: "claude", EgressAllow: []string{"pkg.example"}}})
	if _, _, ok := l.LiveEgressFor("c"); ok {
		t.Fatal("a renamed profile's old name must fail closed")
	}
}

// SavedOnHost is the profile's stored tier, never the instance default: a
// project that names none has not been saved as Host.
func TestLauncherSavedOnHost(t *testing.T) {
	l := New([]config.AgentConfig{
		{Name: "h", Bin: "claude", Runtime: config.RuntimeHost},
		{Name: "b", Bin: "claude", Runtime: config.RuntimeBox},
		{Name: "dflt", Bin: "claude"},
	}, fakeResolver{}, nil)
	l.SetDefaultRuntime(config.RuntimeHost)
	for name, want := range map[string]bool{"h": true, "b": false, "dflt": false, "missing": false} {
		if got := l.SavedOnHost(name); got != want {
			t.Errorf("SavedOnHost(%q) = %v, want %v", name, got, want)
		}
	}
}

// While profiles.json cannot be read, for any reason, the launcher holds
// config.json's projects as they were before the user changed them: none of them
// counts as saved as Host, since the user may have set it to Box since. The ones
// config.json has on Host are those whose saved tier is not known.
func TestLauncherSavedOnHostWhileTheProjectsAreUnread(t *testing.T) {
	for name, parseErr := range map[string]error{
		"a file that reads": nil,
		"a damaged file":    errors.New("invalid character"),
		"a newer file":      fmt.Errorf("%w: profiles.json", datacompat.ErrNewer),
	} {
		l := New([]config.AgentConfig{
			{Name: "h", Bin: "claude", Runtime: config.RuntimeHost},
			{Name: "b", Bin: "claude", Runtime: config.RuntimeBox},
		}, fakeResolver{}, nil)
		l.SetProfilesUnread(parseErr)
		unread := parseErr != nil
		if got := l.SavedOnHost("h"); got == unread {
			t.Errorf("%s: SavedOnHost = %v", name, got)
		}
		if got := l.ProfilesUnread(); got != unread {
			t.Errorf("%s: ProfilesUnread = %v", name, got)
		}
		for agent, want := range map[string]bool{"h": unread, "b": false, "missing": false} {
			if got := l.SavedTierUnknown(agent); got != want {
				t.Errorf("%s: SavedTierUnknown(%q) = %v, want %v", name, agent, got, want)
			}
		}
	}
}
