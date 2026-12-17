package manifest

import "testing"

// ScriptIndex finds the one word of a command that names an app file, the
// word Validate checked as the script: after the tool's allowed options (and
// bash's "-o pipefail"), or after duckdb's -f. The step box rewrites only that
// word to app/<word> (internal/apps/stepbox); every other word is data.
func TestScriptIndex(t *testing.T) {
	cases := []struct {
		argv []string
		want int
	}{
		{[]string{"python3", "scripts/collect.py"}, 1},
		{[]string{"python3", "-u", "-I", "scripts/collect.py", "scripts/not-me.py", "-x"}, 3},
		{[]string{"bash", "-e", "-o", "pipefail", "scripts/run.sh", "arg"}, 4},
		{[]string{"bash", "-o", "pipefail", "-u", "scripts/run.sh"}, 4},
		{[]string{"duckdb", "-json", "-f", "scripts/q.sql", "state/x.duckdb"}, 3},
		{[]string{"duckdb", "state/x.duckdb", "-no-init", "-f", "scripts/q.sql"}, 4},
		// No script word: Validate refuses these, and so does ScriptIndex.
		{[]string{"python3"}, -1},
		{[]string{"python3", "-c", "print(1)"}, -1},
		{[]string{"python3", "-u"}, -1},
		{[]string{"duckdb", "state/x.duckdb"}, -1},
		{[]string{"duckdb", "-f"}, -1},
		{[]string{"node", "scripts/x.js"}, -1},
		{nil, -1},
	}
	for _, c := range cases {
		if got := ScriptIndex(c.argv); got != c.want {
			t.Errorf("ScriptIndex(%q) = %d, want %d", c.argv, got, c.want)
		}
	}
}

// For every command a valid app may carry, the word ScriptIndex names is the
// script file Validate checked: an app file. Checked on the fixture's steps
// and migrate, so the two walks cannot drift for what ships.
func TestScriptIndexMatchesValidatedFixture(t *testing.T) {
	m, files := loadFixture(t)
	if err := Validate(m, files); err != nil {
		t.Fatalf("fixture invalid: %v", err)
	}
	cmds := [][]string{m.State.Migrate}
	for _, s := range m.Steps {
		if len(s.Command) > 0 {
			cmds = append(cmds, s.Command)
		}
	}
	for _, c := range cmds {
		i := ScriptIndex(c)
		if i < 1 {
			t.Fatalf("ScriptIndex(%q) = %d", c, i)
		}
		if _, ok := files[c[i]]; !ok {
			t.Fatalf("ScriptIndex(%q) names %q, not an app file", c, c[i])
		}
	}
}
