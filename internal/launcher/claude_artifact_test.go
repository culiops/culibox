package launcher

import (
	"slices"
	"testing"

	"github.com/culiops/culibox/internal/config"
)

func TestArtifactOff(t *testing.T) {
	cases := []struct {
		name  string
		bin   string
		boxed bool
		have  string
		want  string
	}{
		{"Claude Code in a box", "/usr/bin/claude", true, "", "1"},
		{"on the host", "/usr/bin/claude", false, "", ""},
		{"a shell in a box", "/bin/zsh", true, "", ""},
		{"the project's own value", "/usr/bin/claude", true, "0", "0"},
	}
	for _, c := range cases {
		env := map[string]string{}
		if c.have != "" {
			env[ArtifactOffEnv] = c.have
		}
		artifactOff(c.bin, c.boxed, env)
		if env[ArtifactOffEnv] != c.want {
			t.Errorf("%s: %q, want %q", c.name, env[ArtifactOffEnv], c.want)
		}
	}
	if ArtifactOffEnv != "CLAUDE_CODE_DISABLE_ARTIFACT" {
		t.Errorf("the name is %q", ArtifactOffEnv)
	}
}

// The whole way: what Build hands a box, and a Host session.
func TestBuildTurnsArtifactsOffInABox(t *testing.T) {
	fakeClaudeOnPath(t) // a Host session's program is looked up here, and CI has no Claude Code
	for _, runtime := range []string{config.RuntimeBox, config.RuntimeHost} {
		l := boxedLauncher(t, []config.AgentConfig{{Name: "claude", Bin: "claude"}})
		_, env, err := l.Build(SpawnSpec{Agent: "claude", Runtime: runtime})
		if err != nil {
			t.Fatal(err)
		}
		if got, want := slices.Contains(env, ArtifactOffEnv+"=1"), runtime == config.RuntimeBox; got != want {
			t.Errorf("%s: set %v, want %v", runtime, got, want)
		}
	}
	l := boxedLauncher(t, []config.AgentConfig{{Name: "claude", Bin: "claude", Env: map[string]string{ArtifactOffEnv: "0"}}})
	_, env, err := l.Build(SpawnSpec{Agent: "claude", Runtime: config.RuntimeBox})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(env, ArtifactOffEnv+"=0") || slices.Contains(env, ArtifactOffEnv+"=1") {
		t.Errorf("the project's own value did not stay: %q", env)
	}
}
