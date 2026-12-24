package web

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/culiops/culibox/internal/config"
)

// GET /api/profiles says where a skill for a Host session goes, from the agent's
// layout; an agent whose layout takes no skills gets no folder at all (#485).
func TestProfilesAPI_HostSkillsComeFromTheLayout(t *testing.T) {
	t.Setenv("HOME", "/home/u")
	pm := NewProfileManager([]config.AgentConfig{
		{Name: "cl", Bin: "/usr/local/bin/claude", Base: config.BaseClean, Runtime: "host"},
		{Name: "sh", Bin: "bash", Runtime: "host"},
		{Name: "other", Bin: "opencode", Runtime: "host"},
	}, nil, "", nil, newFakeStore(), func([]config.AgentConfig) {})
	s := &Server{Profiles: pm}
	rec := httptest.NewRecorder()
	s.handleProfiles(rec, httptest.NewRequest("GET", "/api/profiles", nil))
	var views []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &views); err != nil {
		t.Fatalf("decode: %v: %s", err, rec.Body)
	}
	got := map[string]any{}
	for _, v := range views {
		got[v["name"].(string)] = v["host_skills"]
	}
	want := `{"call":"/\u003cname\u003e","dir":"/home/u/.claude/skills","sub":"skills"}`
	if b, _ := json.Marshal(got["cl"]); string(b) != want {
		t.Errorf("claude host_skills = %s, want %s", b, want)
	}
	for _, name := range []string{"sh", "other"} {
		if v, ok := got[name]; !ok || v != nil {
			t.Errorf("%s: host_skills = %v (listed %v), want none", name, v, ok)
		}
	}
}
