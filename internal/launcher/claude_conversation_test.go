package launcher

import (
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/config"
)

const givenID = "0b0e6a1e-1111-4222-8333-444455556666"

func givenArgv(t *testing.T, a config.AgentConfig, spec SpawnSpec) []string {
	t.Helper()
	a.Name, spec.Agent, spec.ConversationID = "p", "p", givenID
	argv, _, err := New([]config.AgentConfig{a}, fakeResolver{}, nil).Build(spec)
	if err != nil {
		t.Fatal(err)
	}
	return argv
}

// The flag comes first, so nothing in the project's arguments can end the
// options before it or take it as a value.
func TestConversationIDInArgv(t *testing.T) {
	for _, args := range [][]string{nil, {"--verbose"}, {"--model", "opus", "--"}, {"--add-dir", "/a"}, {"--", "--resume"}} {
		argv := givenArgv(t, config.AgentConfig{Bin: "claude", Args: append([]string{"--permission-mode", "plan"}, args...)}, SpawnSpec{Runtime: config.RuntimeBox})
		if !slices.Equal(argv[1:3], []string{"--session-id", givenID}) {
			t.Errorf("%q: argv %q", args, argv)
		}
	}
	argv := givenArgv(t, config.AgentConfig{Bin: "/opt/x/claude", Base: config.BaseLogin}, SpawnSpec{Runtime: config.RuntimeHost, Prompt: "say --resume twice"})
	if !strings.Contains(strings.Join(argv, " "), givenID) {
		t.Errorf("login shell: argv %q", argv)
	}
}

// Claude Code refuses to start with an id next to a conversation it is told to
// go on with, and with two ids.
func TestConversationIDNotGiven(t *testing.T) {
	for _, args := range [][]string{
		{"--session-id", "x"}, {"--session-id=x"}, {"--resume"}, {"--resume", "x"}, {"--resume=x"}, {"-r"}, {"-r", "x"}, {"-rx"},
		{"--continue"}, {"-c"}, {"-pc"}, {"--continue=true"}, {"--fork-session"}, {"--from-pr", "12"}, {"--from-pr=12"}, {"--teleport"}, {"--verbose", "-c"},
		{"--desktop"}, {"--cloud"}, {"--cloud=x"}, {"attach", "abc"}, {"mcp", "list"}, // a subcommand is no new conversation
	} {
		if argv := givenArgv(t, config.AgentConfig{Bin: "claude", Args: args}, SpawnSpec{Runtime: config.RuntimeBox}); slices.Contains(argv, givenID) {
			t.Errorf("%q: argv %q", args, argv)
		}
	}
	for name, argv := range map[string][]string{
		"resumed":       givenArgv(t, config.AgentConfig{Bin: "claude"}, SpawnSpec{Resume: "aaaa-1"}),
		"another agent": givenArgv(t, config.AgentConfig{Bin: "codex"}, SpawnSpec{}),
		"a shell":       givenArgv(t, config.AgentConfig{Bin: "bash"}, SpawnSpec{}),
		"extra flags":   givenArgv(t, config.AgentConfig{Bin: "claude"}, SpawnSpec{ExtraArgs: []string{"--continue"}}),
	} {
		if slices.Contains(argv, givenID) {
			t.Errorf("%s: argv %q", name, argv)
		}
	}
}
