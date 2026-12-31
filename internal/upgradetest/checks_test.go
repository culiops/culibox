//go:build upgrade

package upgradetest

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/statusline"
)

func entryOf(data string) *Entry { return &Entry{Type: "file", Data: []byte(data)} }

func TestSessionsRuleAllowsOnlyRemovals(t *testing.T) {
	r := sessionsRule(nil)
	before := entryOf(`{"a":{"x":1},"b":{}}`)
	if err := r.Check(before, entryOf(`{"a":{"x":1}}`)); err != nil {
		t.Fatalf("a removal was refused: %v", err)
	}
	if err := r.Check(before, entryOf(`{}`)); err != nil {
		t.Fatalf("dropping every entry was refused: %v", err)
	}
	if err := r.Check(before, entryOf(`{"a":{"x":2}}`)); err == nil || !strings.Contains(err.Error(), `"a"`) {
		t.Fatalf("a changed entry was allowed: %v", err)
	}
	if err := r.Check(before, entryOf(`{"a":{"x":1},"c":{}}`)); err == nil || !strings.Contains(err.Error(), `"c"`) {
		t.Fatalf("a new entry was allowed: %v", err)
	}
	if err := r.Check(before, entryOf(`not json`)); err == nil {
		t.Fatal("an unparseable sessions.json was allowed")
	}
}

func TestSessionsRuleRewrite(t *testing.T) {
	r := sessionsRule(func(s string) string { return strings.ReplaceAll(s, "/L/", "/N/") })
	before := entryOf(`{"a":{"config_dir":"/L/accounts/x"}}`)
	if err := r.Check(before, entryOf(`{"a":{"config_dir":"/N/accounts/x"}}`)); err != nil {
		t.Fatalf("the root rewrite was refused: %v", err)
	}
	if err := r.Check(before, entryOf(`{"a":{"config_dir":"/Z/accounts/x"}}`)); err == nil {
		t.Fatal("a rewrite to another root was allowed")
	}
}

func TestProjectToKeys(t *testing.T) {
	before := `[{"name":"p","bin":"/b"}]`
	if err := sameProjected(before, `[{"name":"p","bin":"/b","rev":"r1"}]`, nil); err != nil {
		t.Fatalf("a key only vN has was not dropped: %v", err)
	}
	if err := sameProjected(before, `[{"name":"p","bin":"/c"}]`, nil); err == nil || !strings.Contains(err.Error(), "bin") {
		t.Fatalf("a changed value was not reported: %v", err)
	}
	if err := sameProjected(before, `[]`, nil); err == nil {
		t.Fatal("a missing profile was not reported")
	}
	if err := sameProjected(`{"x":"/L/a"}`, `{"x":"/N/a","y":1}`, func(s string) string { return strings.ReplaceAll(s, "/L/", "/N/") }); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
}

func TestContainsAuditRows(t *testing.T) {
	before := []AuditRow{{TS: 1, Kind: "store", Outcome: "init"}, {TS: 2, Kind: "store", Outcome: "value_set"}}
	if missing := missingRows(before, append([]AuditRow{{TS: 3, Kind: "store", Outcome: "x"}}, before...)); len(missing) != 0 {
		t.Fatalf("missing %v", missing)
	}
	if missing := missingRows(before, before[:1]); len(missing) != 1 || missing[0].Outcome != "value_set" {
		t.Fatalf("missing %v", missing)
	}
}

func TestTokensRuleAllowsOnlyLastUsed(t *testing.T) {
	r := tokensRule()
	before := entryOf(`[{"id":"a","name":"upg","created_at":1,"hash":"h"}]`)
	if err := r.Check(before, entryOf(`[{"id":"a","name":"upg","created_at":1,"last_used_at":5,"hash":"h"}]`)); err != nil {
		t.Fatalf("a last_used_at bump was refused: %v", err)
	}
	if err := r.Check(before, entryOf(`[{"id":"a","name":"upg","created_at":1,"hash":"h2"}]`)); err == nil {
		t.Fatal("a changed hash was allowed")
	}
	if err := r.Check(before, entryOf(`[]`)); err == nil {
		t.Fatal("a dropped token was allowed")
	}
	used := entryOf(`[{"id":"a","name":"upg","created_at":1,"last_used_at":5,"hash":"h"}]`)
	if err := r.Check(used, entryOf(`[{"id":"a","name":"upg","created_at":1,"last_used_at":4,"hash":"h"}]`)); err == nil {
		t.Fatal("last_used_at going back was allowed")
	}
}

func TestMoveMapper(t *testing.T) {
	m := MoveMapper(".local/share/agent-box", ".local/share/culibox")
	for in, want := range map[string]string{
		".local/share/agent-box/x/y": ".local/share/culibox/x/y",
		".local/share/agent-box/x":   ".local/share/culibox/x",
		".local/share/agent-box":     ".local/share/agent-box", // ignored: CheckMoved asserts it
		".local/share/agent-boxer/x": ".local/share/agent-boxer/x",
		".claude/projects/a/b.jsonl": ".claude/projects/a/b.jsonl",
		".local/share/culibox/stray": ".local/share/culibox/stray",
	} {
		if got := m(in); got != want {
			t.Errorf("%s -> %s, want %s", in, got, want)
		}
	}
}

func TestSettingsRuleAllowsOnlyRootRewrite(t *testing.T) {
	r := settingsRule(moveRewrite)
	before := entryOf(`{"statusLine":{"type":"command","command":"/h/.local/share/agent-box/bin/s.sh"},"k":1}`)
	if err := r.Check(before, entryOf(`{"statusLine":{"type":"command","command":"/h/.local/share/culibox/bin/s.sh"},"k":1}`)); err != nil {
		t.Fatalf("the root rewrite was refused: %v", err)
	}
	if err := r.Check(before, entryOf(`{"statusLine":{"type":"command","command":"/h/.local/share/culibox/bin/s.sh"},"k":2}`)); err == nil {
		t.Fatal("another change was allowed")
	}
	if err := r.Check(before, entryOf(`{"statusLine":{"type":"command","command":"/z/bin/s.sh"},"k":1}`)); err == nil {
		t.Fatal("a rewrite to another root was allowed")
	}
}

func TestOnboardingRuleAllowsOnlyTheFlag(t *testing.T) {
	r := onboardingRule()
	before := entryOf(`{"userID":"abc","theme":"light"}`)
	if err := r.Check(before, entryOf(`{"userID":"abc","theme":"light","hasCompletedOnboarding":true}`)); err != nil {
		t.Fatalf("the flag was refused: %v", err)
	}
	if err := r.Check(entryOf(`{"userID":"abc"}`), entryOf(`{"userID":"abc","theme":"dark","hasCompletedOnboarding":true}`)); err != nil {
		t.Fatalf("the flag and a seeded theme were refused: %v", err)
	}
	refused := map[string]*Entry{
		"no flag":           entryOf(`{"userID":"abc","theme":"light"}`),
		"a changed key":     entryOf(`{"userID":"x","theme":"light","hasCompletedOnboarding":true}`),
		"a dropped key":     entryOf(`{"userID":"abc","hasCompletedOnboarding":true}`),
		"an added projects": entryOf(`{"userID":"abc","theme":"light","hasCompletedOnboarding":true,"projects":{}}`),
		"a mode change":     {Type: "file", Mode: 0o644, Data: []byte(`{"userID":"abc","theme":"light","hasCompletedOnboarding":true}`)},
	}
	for name, after := range refused {
		if err := r.Check(before, after); err == nil {
			t.Errorf("%s was allowed", name)
		}
	}
	// A theme that was there is never replaced, and a seeded one is only "dark".
	if err := r.Check(entryOf(`{"userID":"abc"}`), entryOf(`{"userID":"abc","theme":"light","hasCompletedOnboarding":true}`)); err == nil {
		t.Error("an added theme other than dark was allowed")
	}
}

func TestOnboardingRuleNewFileIsExactlyTheSeed(t *testing.T) {
	r := onboardingRule()
	seed := `{"hasCompletedOnboarding":true,"theme":"dark"}`
	if err := r.CheckNew(&Entry{Type: "file", Mode: 0o600, Data: []byte(seed)}); err != nil {
		t.Fatalf("the seed was refused: %v", err)
	}
	for name, e := range map[string]*Entry{
		"an extra key":  {Type: "file", Mode: 0o600, Data: []byte(`{"hasCompletedOnboarding":true,"theme":"dark","projects":{}}`)},
		"mode 0644":     {Type: "file", Mode: 0o644, Data: []byte(seed)},
		"a symlink":     {Type: "symlink", Mode: 0o600, Target: "/x"},
		"a directory":   {Type: "dir", Mode: 0o600},
		"no flag":       {Type: "file", Mode: 0o600, Data: []byte(`{"theme":"dark"}`)},
		"not an object": {Type: "file", Mode: 0o600, Data: []byte(`[]`)},
	} {
		if err := r.CheckNew(e); err == nil {
			t.Errorf("%s was allowed", name)
		}
	}
	// Through Diff: a new file with an extra key is reported, the seed is not.
	rules := AllowRules("r", nil)
	const p = "r/accounts/alt/claude/.claude.json"
	good := Snapshot{p: {Type: "file", Mode: 0o600, Data: []byte(seed)}}
	if got := Diff(Snapshot{}, good, DiffOptions{Rules: rules}); len(got) != 0 {
		t.Errorf("the seed was reported: %v", got)
	}
	bad := Snapshot{p: {Type: "file", Mode: 0o600, Data: []byte(`{"hasCompletedOnboarding":true,"theme":"dark","projects":{}}`)}}
	if got := Diff(Snapshot{}, bad, DiffOptions{Rules: rules}); len(got) != 1 {
		t.Errorf("a new file with projects: got %v", got)
	}
}

func TestAllowRulesRefuseUnknownRootChanges(t *testing.T) {
	before := Snapshot{"r/profiles.json": *entryOf("[]"), "r/credentials.json": *entryOf("{}")}
	after := Snapshot{
		"r/profiles.json":    {Type: "file", Data: []byte("[1]"), SHA256: "x"},
		"r/unexpected.json":  *entryOf("{}"),
		"r/last-version":     *entryOf("v2 abc\n"),
		"r/backups":          {Type: "dir"},
		"r/backups/x/a.json": *entryOf("{}"),
	}
	got := strings.Join(Diff(before, after, DiffOptions{Rules: AllowRules("r", nil)}), "\n")
	for _, want := range []string{"r/profiles.json: changed", "r/unexpected.json: new", "r/credentials.json: vanished"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	for _, allowed := range []string{"last-version", "backups"} {
		if strings.Contains(got, allowed) {
			t.Errorf("%s is part A's and checked by backupProblems, not here:\n%s", allowed, got)
		}
	}
}

func TestAllowRulesAllowOnlyTheEmbeddedStatuslineScript(t *testing.T) {
	const p = "r/bin/statusline-ratelimits.sh"
	rules := DiffOptions{Rules: AllowRules("r", nil)}
	old := Entry{Type: "file", Mode: 0o755, Data: []byte("#!/bin/sh\nold\n"), SHA256: "old"}
	cur := Entry{Type: "file", Mode: 0o755, Data: append([]byte(nil), statusline.Script...), SHA256: "cur"}
	if got := Diff(Snapshot{p: old}, Snapshot{p: cur}, rules); len(got) != 0 {
		t.Errorf("a rewrite to this build's script was reported: %v", got)
	}
	// Anything else about this one file, or any other file in bin/, is still a change.
	other := cur
	other.Data = []byte("#!/bin/sh\nevil\n")
	other.SHA256 = "other"
	moded := cur
	moded.Mode = 0o644
	link := Entry{Type: "symlink", Mode: 0o755, Target: "/x"}
	was0644 := old
	was0644.Mode = 0o644
	for name, c := range map[string]struct{ before, after Snapshot }{
		"another content":         {Snapshot{p: old}, Snapshot{p: other}},
		"a mode change":           {Snapshot{p: old}, Snapshot{p: moded}},
		"a symlink in its place":  {Snapshot{p: old}, Snapshot{p: link}},
		"was 0644":                {Snapshot{p: was0644}, Snapshot{p: cur}},
		"was a symlink":           {Snapshot{p: link}, Snapshot{p: cur}}, // mode 0755: only the type check refuses it (macOS)
		"vanished":                {Snapshot{p: old}, Snapshot{}},
		"appeared":                {Snapshot{}, Snapshot{p: cur}},
		"another script":          {Snapshot{"r/bin/other.sh": old}, Snapshot{"r/bin/other.sh": cur}},
		"the name under accounts": {Snapshot{"r/accounts/a/statusline-ratelimits.sh": old}, Snapshot{"r/accounts/a/statusline-ratelimits.sh": cur}},
	} {
		if got := Diff(c.before, c.after, rules); len(got) == 0 {
			t.Errorf("%s was allowed", name)
		}
	}
}

func TestSessionIDsRuleAllowsOnlyGrowth(t *testing.T) {
	r := sessionIDsRule()
	before := entryOf(`{"upg-host":1}`)
	if err := r.Check(before, entryOf(`{"upg-host":1,"upg-secret":1}`)); err != nil {
		t.Fatalf("a counter for a session the test spawned on vN was refused: %v", err)
	}
	if err := r.Check(before, entryOf(`{"upg-host":2}`)); err != nil {
		t.Fatalf("a counter moving forward was refused: %v", err)
	}
	if err := r.Check(before, entryOf(`{"upg-host":1}`)); err != nil {
		t.Fatalf("an unchanged file was refused: %v", err)
	}
	if err := r.Check(before, entryOf(`{"upg-secret":1}`)); err == nil || !strings.Contains(err.Error(), `"upg-host" dropped`) {
		t.Fatalf("a dropped counter was not refused by name (ids could be reissued): %v", err)
	}
	if err := r.Check(entryOf(`{"upg-host":3}`), entryOf(`{"upg-host":2}`)); err == nil || !strings.Contains(err.Error(), `"upg-host" went back 3 -> 2`) {
		t.Fatalf("a counter going back was not refused by name (ids could be reissued): %v", err)
	}
	if err := r.Check(entryOf(`not json`), before); err == nil {
		t.Fatal("an unreadable before file was allowed")
	}
	if err := r.Check(before, entryOf(`{"upg-host":"1"}`)); err == nil {
		t.Fatal("a counter that is not a number was allowed")
	}
	moded := entryOf(`{"upg-host":1}`)
	moded.Mode = 0o644
	if err := r.Check(before, moded); err == nil {
		t.Fatal("a mode change was allowed")
	}
}

func TestAllowRulesAllowTheAppsStore(t *testing.T) {
	rules := DiffOptions{Rules: AllowRules("r", nil)}
	file := func(mode fs.FileMode) Entry { return Entry{Type: "file", Mode: mode, Data: []byte("x")} }
	after := Snapshot{
		"r/apps":             {Type: "dir", Mode: 0o700},
		"r/apps/apps.db":     file(0o600),
		"r/apps/apps.db-wal": file(0o600),
		"r/apps/apps.db-shm": file(0o600),
	}
	if got := Diff(Snapshot{}, after, rules); len(got) != 0 {
		t.Errorf("the apps store was reported: %v", got)
	}
	// Only the folder and the database files are expected.
	for name, snap := range map[string]Snapshot{
		"a file named apps":     {"r/apps": file(0o600)},
		"apps.db as a folder":   {"r/apps": {Type: "dir", Mode: 0o700}, "r/apps/apps.db": {Type: "dir", Mode: 0o700}},
		"an open apps folder":   {"r/apps": {Type: "dir", Mode: 0o755}},
		"an open apps.db":       {"r/apps/apps.db": file(0o644)},
		"an instance folder":    {"r/apps/some-app": {Type: "dir", Mode: 0o700}},
		"a file in an instance": {"r/apps/some-app/state.json": file(0o600)},
		"another file in apps":  {"r/apps/other.db": file(0o600)},
	} {
		if got := Diff(Snapshot{}, snap, rules); len(got) == 0 {
			t.Errorf("%s was allowed", name)
		}
	}
}

func TestAllowRulesAllowTheBrokerWithoutDocker(t *testing.T) {
	rules := DiffOptions{Rules: AllowRules("r", nil)}
	dir := func(mode fs.FileMode) Entry { return Entry{Type: "dir", Mode: mode} }
	secret := func(mode fs.FileMode, size int64, sum string) Entry {
		return Entry{Type: "file", Mode: mode, Size: size, SHA256: sum}
	}
	made := Snapshot{
		"r/broker":        dir(0o700),
		"r/broker/cli":    dir(0o700),
		"r/broker.secret": secret(0o600, 32, "a"),
	}
	if got := Diff(Snapshot{}, made, rules); len(got) != 0 {
		t.Errorf("what the broker makes was reported: %v", got)
	}
	for name, snap := range map[string]Snapshot{
		"an open broker folder":    {"r/broker": dir(0o755)},
		"a file named broker":      {"r/broker": secret(0o700, 32, "a")},
		"an open cli folder":       {"r/broker/cli": dir(0o750)},
		"an open secret":           {"r/broker.secret": secret(0o644, 32, "a")},
		"a short secret":           {"r/broker.secret": secret(0o600, 16, "a")},
		"a folder for the secret":  {"r/broker.secret": dir(0o600)},
		"another file in broker":   {"r/broker/other": secret(0o600, 32, "a")},
		"another folder in broker": {"r/broker/binding-x": dir(0o700)},
		"a file in cli":            {"r/broker/cli/x": secret(0o600, 32, "a")},
	} {
		if got := Diff(Snapshot{}, snap, rules); len(got) == 0 {
			t.Errorf("%s was allowed", name)
		}
	}
	// A secret or a folder that was there is left as it was.
	for name, after := range map[string]Snapshot{
		"the secret rewritten": {"r/broker": dir(0o700), "r/broker/cli": dir(0o700), "r/broker.secret": secret(0o600, 32, "b")},
		"the folder opened":    {"r/broker": dir(0o755), "r/broker/cli": dir(0o700), "r/broker.secret": secret(0o600, 32, "a")},
	} {
		if got := Diff(made, after, rules); len(got) != 1 {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestAllowRulesAllowTheLibraryFolders(t *testing.T) {
	rules := DiffOptions{Rules: AllowRules("r", nil)}
	after := Snapshot{
		"r/library":     {Type: "dir", Mode: 0o700},
		"r/library/tmp": {Type: "dir", Mode: 0o700},
	}
	if got := Diff(Snapshot{}, after, rules); len(got) != 0 {
		t.Errorf("the Library folders were reported: %v", got)
	}
	// Only the two folders are expected: an entry in them, or a file in their
	// place, is still a change.
	for name, snap := range map[string]Snapshot{
		"a file named library": {"r/library": *entryOf("x")},
		"library.json":         {"r/library/library.json": *entryOf("{}")},
		"a file in tmp":        {"r/library/tmp/x": *entryOf("x")},
	} {
		if got := Diff(Snapshot{}, snap, rules); len(got) == 0 {
			t.Errorf("%s was allowed", name)
		}
	}
}

func TestLostDBRowsTakesANewStartMark(t *testing.T) {
	rows := func(mark string, ids ...int64) map[string][]map[string]any {
		m := map[string][]map[string]any{}
		if mark != "" {
			m["start_mark"] = []map[string]any{{"id": int64(1), "mark": mark}}
		}
		for _, id := range ids {
			m["cred_audit"] = append(m["cred_audit"], map[string]any{"id": id})
		}
		return m
	}
	before := rows("a", 1, 2)
	for name, tc := range map[string]struct {
		after map[string][]map[string]any
		lost  int
	}{
		"a new mark":          {rows("b", 1, 2, 3), 0},
		"no mark":             {rows("", 1, 2), 1},
		"an audit row less":   {rows("b", 2), 1},
		"no mark, a row less": {rows("", 1), 2},
	} {
		if got := lostDBRows(before, tc.after); len(got) != tc.lost {
			t.Errorf("%s: %v, want %d lost", name, got, tc.lost)
		}
	}
	if len(before["start_mark"]) != 1 {
		t.Error("the rows before were changed")
	}
}
