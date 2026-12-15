package web

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
)

// Plugins in 1c's update routes (Library slice 2, Task 11): the same routes with
// the kind plugin, the same gates, the same words.

func gitPlugin(name string, c byte, tag string) library.Entry {
	return library.Entry{Name: name, Kind: library.KindPlugin, Origin: library.OriginAdded,
		Source: library.Source{Type: "git", Repo: "https://github.com/o/r", Path: "plugins/" + name,
			Follows: &library.Follows{Kind: "tag", Name: tag}},
		Version: library.Version{Commit: commitN(c), Tag: tag, Inventory: &library.Inventory{
			Files: []library.FileRec{}, Scripts: []string{}, Extra: []string{},
			Plugin: &library.PluginParts{Hooks: []library.HookRec{{Event: "Stop", Type: "command", Command: "x.sh", Path: "hooks/hooks.json"}}}}},
		Added: &library.Added{At: time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC), By: "web"}}
}

func TestLibraryUpdateRoutesTakeAPlugin(t *testing.T) {
	g, u := newUpdRig(t)
	e := gitPlugin("p", 'b', "v1.0.0")
	e.Update = &library.Update{Candidate: commitN('c'), CandidateTag: "v1.1.0",
		Ready: &library.Version{Commit: commitN('c'), Tag: "v1.1.0"}, Review: true}
	g.lib.entries = []library.Entry{e}
	g.project(t, "infra-prod", config.LibraryPick{Kind: "plugin", Name: "p"})
	u.view = e
	u.viewChange = library.Changes{Text: true, Items: []library.Change{{Kind: library.ChangeNewHook, Key: "Stop", Value: "x.sh", Path: "hooks/hooks.json"}}}
	u.switchRes = e
	u.file = []byte("plugin file")
	u.states["p"] = library.State{State: "none"}

	w := g.call("GET", "/api/library/entries/plugin/p/update", "")
	if w.Code != 200 {
		t.Fatalf("GET update: %d %s", w.Code, w.Body)
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got["items"], []any{map[string]any{"kind": "new_hook", "key": "Stop", "value": "x.sh", "path": "hooks/hooks.json"}}) ||
		!reflect.DeepEqual(got["used_by"], []any{"infra-prod"}) {
		t.Errorf("view = %v", got)
	}
	body := `{"to":"` + commitN('c') + `","review":true}`
	if w := g.call("POST", "/api/library/entries/plugin/p/update", body); w.Code != 200 {
		t.Errorf("POST update: %d %s", w.Code, w.Body)
	}
	if w := g.call("POST", "/api/library/entries/plugin/p/back", `{"to":"`+commitN('a')+`"}`); w.Code != 200 {
		t.Errorf("POST back: %d %s", w.Code, w.Body)
	}
	if w := g.call("POST", "/api/library/entries/plugin/p/declined", `{"to":"`+commitN('c')+`"}`); w.Code != 200 {
		t.Errorf("POST declined: %d %s", w.Code, w.Body)
	}
	g.lib.entries = []library.Entry{e}
	if w := do(g.s.handleLibrarySub, storeReq("GET", "/api/library/entries/plugin/p/file?path=hooks/hooks.json&version="+commitN('b'), "", "", credBearer)); w.Code != 200 || w.Body.String() != "plugin file" {
		t.Errorf("file of the current version: %d %s", w.Code, w.Body)
	}
	want := []library.Kind{library.KindPlugin, library.KindPlugin, library.KindPlugin, library.KindPlugin, library.KindPlugin}
	if !reflect.DeepEqual(u.kinds, want) {
		t.Errorf("the service was asked for kinds %v, want %v", u.kinds, want)
	}
	// An MCP entry still has no update route.
	for _, p := range []string{"update", "back", "declined"} {
		if w := g.call("POST", "/api/library/entries/mcp/p/"+p, body); w.Code != 404 {
			t.Errorf("mcp %s: %d", p, w.Code)
		}
	}
	if len(u.kinds) != len(want) {
		t.Errorf("an mcp request reached the service: %v", u.kinds[len(want):])
	}
}

// The plugin routes keep the gates of the skill routes: the view and the
// ready file are cookie only, the posts are browser only.
func TestLibraryUpdatePluginRoutesKeepTheGates(t *testing.T) {
	g, u := newUpdRig(t)
	e := gitPlugin("p", 'b', "v1.0.0")
	e.Update = &library.Update{Candidate: commitN('c'), Ready: &library.Version{Commit: commitN('c'), Tag: "v1.1.0"}, Review: true}
	u.view = e
	g.lib.entries = []library.Entry{e}
	for name, r := range map[string]*http.Request{
		"view with a token":     storeReq("GET", "/api/library/entries/plugin/p/update", "", "", credBearer),
		"ready file, token":     storeReq("GET", "/api/library/entries/plugin/p/file?path=a&version="+commitN('c'), "", "", credBearer),
		"update with a token":   storeReq("POST", "/api/library/entries/plugin/p/update", `{"to":"`+commitN('c')+`"}`, "", credBearer),
		"back with a token":     storeReq("POST", "/api/library/entries/plugin/p/back", `{"to":"`+commitN('a')+`"}`, "", credBearer),
		"declined with a token": storeReq("POST", "/api/library/entries/plugin/p/declined", `{"to":"`+commitN('c')+`"}`, "", credBearer),
	} {
		if w := do(g.s.handleLibrarySub, r); w.Code != 403 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if len(u.called()) != 0 {
		t.Errorf("a refused request reached the service: %v", u.called())
	}
}

func TestLibraryListCarriesAPluginsUpdateState(t *testing.T) {
	g, u := newUpdRig(t)
	seen := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	offer := gitPlugin("offer", 'b', "v1.1.0")
	offer.Version.Seen, offer.Version.Since = seen, seen.Add(time.Hour)
	offer.Previous = &library.Version{Commit: commitN('a'), Tag: "v1.0.0", Seen: seen.Add(-time.Hour)}
	blocked := gitPlugin("blocked", 'a', "v1.0.0")
	g.lib.entries = []library.Entry{offer, blocked, gitSkill("s", 'a', "v1.0.0")}
	to := library.Version{Commit: commitN('c'), Tag: "v1.2.0", Seen: seen}
	u.states["offer"] = library.State{State: "offer", To: &to, Review: true}
	u.states["blocked"] = library.State{State: "blocked", To: &to, Reason: library.RefusalPluginMoved}
	u.states["s"] = library.State{State: "offer", To: &to}
	list := libListJSON(t, g)
	if upd := list["updates"].(map[string]any); upd["offers"].(float64) != 2 {
		t.Fatalf("updates = %v, want two offers (the plugin and the skill)", upd)
	}
	row := rowOf(t, list, "offer")
	up := row["update"].(map[string]any)
	if up["state"] != "offer" || up["review"] != true || up["to"].(map[string]any)["tag"] != "v1.2.0" {
		t.Errorf("offer update = %v", up)
	}
	if row["previous"].(map[string]any)["commit"] != commitN('a') || row["version"].(map[string]any)["since"] == nil {
		t.Errorf("the plugin row lost its versions: %v", row)
	}
	if row["plugin"] == nil {
		t.Errorf("the plugin row lost its plugin member: %v", row)
	}
	bu := rowOf(t, list, "blocked")["update"].(map[string]any)
	if bu["state"] != "blocked" || bu["reason"] != library.PluginMovedWords {
		t.Errorf("blocked update = %v", bu)
	}
}

// A switch of a plugin answers the plugin's row as it is now, with the plugin's
// hooks, programs and settings of the new version.
func TestLibraryPluginSwitchAnswersTheNewVersionsRow(t *testing.T) {
	g, u := newUpdRig(t)
	e := gitPlugin("p", 'c', "v1.1.0")
	e.Version.Inventory.Plugin.Hooks = []library.HookRec{{Event: "PreToolUse", Type: "command", Command: "deny.sh", Path: "hooks/hooks.json", Approves: true}}
	e.Version.Inventory.Plugin.Programs = []library.ProgramRec{{Kind: "bin", Path: "bin/tool"}}
	e.Version.Inventory.Plugin.Other = []string{"settings.permissions"}
	u.switchRes = e
	u.states["p"] = library.State{State: "none"}
	w := g.call("POST", "/api/library/entries/plugin/p/update", `{"to":"`+commitN('c')+`","review":true}`)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var got struct{ Entry map[string]any }
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	pl, _ := got.Entry["plugin"].(map[string]any)
	if pl == nil || pl["approves"] != true || pl["runs"] != true || !reflect.DeepEqual(pl["hooks"], []any{"PreToolUse"}) ||
		!strings.Contains(w.Body.String(), "bin/tool") {
		t.Fatalf("plugin member = %v", pl)
	}
	if !reflect.DeepEqual(got.Entry["extra"], []any{"settings.permissions"}) {
		t.Errorf("the row does not list the new version's settings: %v", got.Entry["extra"])
	}
}
