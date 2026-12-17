package web

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/config"
)

// A project that still has an app instance cannot be deleted: the guard the
// apps service provides runs before the audit row and the delete, and the API
// answers 409 with words that send the person to the project's apps.
func TestProjectDeleteRefusedWhileInstanceExists(t *testing.T) {
	pm := NewProfileManager(nil, nil, "", nil, newFakeStore(), func([]config.AgentConfig) {})
	s := &Server{Profiles: pm}
	rec := httptest.NewRecorder()
	s.handleProfiles(rec, httptest.NewRequest("POST", "/api/profiles",
		strings.NewReader(`{"name":"myclaude","bin":"claude","base":"clean"}`)))
	if rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}

	has := map[string]bool{"myclaude": true}
	pm.SetDeleteGuard(func(name string) error {
		if has[name] {
			return apps.ErrProjectHasApps
		}
		return nil
	})

	p, _ := pm.Get("myclaude")
	if err := pm.Remove("myclaude", profileRev(p)); !errors.Is(err, apps.ErrProjectHasApps) {
		t.Fatalf("Remove err = %v, want ErrProjectHasApps", err)
	}
	rec = deleteProfile(s, "myclaude")
	if rec.Code != 409 || apiCode(t, rec) != "project_has_apps" {
		t.Fatalf("delete code %d body %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "delete the project's apps first") || strings.Contains(strings.ToLower(body), "profile") {
		t.Errorf("message: %s", body)
	}
	if _, ok := pm.Get("myclaude"); !ok {
		t.Fatal("the project was deleted anyway")
	}

	// Once its apps are gone, the delete goes through.
	has["myclaude"] = false
	if rec = deleteProfile(s, "myclaude"); rec.Code != 204 {
		t.Fatalf("delete after apps are gone: %d %s", rec.Code, rec.Body)
	}
}

// A guard that cannot answer refuses: a project is not deleted on a guess.
func TestProjectDeleteGuardErrorRefuses(t *testing.T) {
	pm := NewProfileManager(nil, nil, "", nil, newFakeStore(), func([]config.AgentConfig) {})
	s := &Server{Profiles: pm}
	if rec := postProfile(s, `{"name":"myclaude","bin":"claude","base":"clean"}`); rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	pm.SetDeleteGuard(func(string) error { return errors.New("apps store unreadable") })
	if rec := deleteProfile(s, "myclaude"); rec.Code != 500 {
		t.Fatalf("delete code %d body %s", rec.Code, rec.Body)
	}
	if _, ok := pm.Get("myclaude"); !ok {
		t.Fatal("the project was deleted although the guard failed")
	}
}

// Reverting an edited config seed is not deleting the project: the seed (and so
// the project with its apps) stays, so the guard does not refuse it. A project
// that is not a seed is still refused.
func TestProjectDeleteGuardLetsASeedRevertPass(t *testing.T) {
	seed := config.AgentConfig{Name: "bash", Bin: "bash"}
	pm := NewProfileManager([]config.AgentConfig{seed}, nil, "", nil, newFakeStore(), func([]config.AgentConfig) {})
	pm.SetDeleteGuard(func(string) error { return apps.ErrProjectHasApps })

	edited, _ := pm.Get("bash")
	edited.Env = map[string]string{"APP_NOTE": "edited"}
	if err := pm.Save(edited); err != nil {
		t.Fatalf("save override: %v", err)
	}
	cur, _ := pm.Get("bash")
	if err := pm.Remove("bash", profileRev(cur)); err != nil {
		t.Fatalf("reverting the seed override was refused: %v", err)
	}
	back, ok := pm.Get("bash")
	if !ok || back.Env != nil {
		t.Fatalf("seed not back to its config: %+v ok=%v", back, ok)
	}
}
