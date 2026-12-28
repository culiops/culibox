package web

import (
	"strings"
	"testing"
)

// An update waits for a confirm only because a step may now do more: the summary
// of the confirm names that step.
func TestAppsPreviewNamesAWidenedStep(t *testing.T) {
	at := func(version, tools string) func(string) string {
		return func(y string) string {
			y = strings.Replace(y, "version: 1.0.0", "version: "+version, 1)
			return strings.Replace(y, "  - id: think\n    kind: agent\n", "  - id: think\n    kind: agent\n"+tools, 1)
		}
	}
	g := newAppsRigOf(t, appsFixtureWith(t, at("1.0.0", "    tools: none\n")))
	const line = "the agent step think may now read files (before: no tool)"
	if got := g.preview("proj").Summary; strings.Contains(got, "may now") {
		t.Errorf("before the app is on: %q", got)
	}
	in := g.enable("proj")
	g.e.Svc.SetCatalog(appsFixtureWith(t, at("1.1.0", "    tools: read\n")))
	if err := g.e.Svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	if now, err := g.st.GetInstance(in.ID); err != nil || now.Paused != "need_reconfirm" {
		t.Fatalf("paused %q, %v", now.Paused, err)
	}
	if got := g.preview("proj").Summary; !strings.HasSuffix(got, " · "+line) {
		t.Errorf("the confirm's summary does not name the step: %q", got)
	}
}
