package apps

import (
	"testing"

	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/permission"
)

// pastRuns is the fixture app with a source of past skill runs, which its
// checker step takes, and the setting that picks the skills.
func pastRuns(t *testing.T) *catalog.Catalog {
	return fixtureCatalog(t, func(y string) string {
		y = replaceOnce(t, y, "state:\n", "  skills:\n    type: skills\n    optional: true\n    label: Skills to watch\nstate:\n")
		y = replaceOnce(t, y, "steps:\n", "  past:\n    label: Past runs\n    skill_runs:\n      param: skills\nsteps:\n")
		return replaceOnce(t, y, "    inputs: [think]\n    sources: none\n", "    inputs: [think]\n    sources: past\n")
	})
}

// A changed folder or account is what a changed connection is: the app, on and
// approved, is paused until the person confirms it, and a confirm does not keep
// the approval. Picking other skills asks nobody.
func TestChangedSkillFolderOrAccountPauses(t *testing.T) {
	for name, change := range map[string]func(r *rig){
		"the folder":  func(r *rig) { r.proj.SkillFolder = "/home/u/other" },
		"the account": func(r *rig) { r.proj.Account = "side" },
		"no folder":   func(r *rig) { r.proj.SkillFolder, r.proj.SkillBoxes = "", false },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, pastRuns(t))
			r.proj.Home, r.proj.SkillFolder, r.proj.SkillBoxes = "/home/u", "/home/u/shop", true
			res, err := r.svc.Preview("proj", "fixture", nil)
			if err != nil {
				t.Fatal(err)
			}
			in, err := r.svc.Enable("proj", "fixture", nil, map[string]any{"skills": []any{"release-notes"}}, res.NeedsHash, "web")
			if err != nil {
				t.Fatal(err)
			}
			r.approve(t, in)
			in = r.get(t, in.ID)
			if err := r.svc.BeforeTrial(in); err != nil || r.get(t, in.ID).Paused != "" {
				t.Fatalf("unchanged: paused %q, %v", r.get(t, in.ID).Paused, err)
			}

			r.pmu.Lock()
			change(r)
			r.pmu.Unlock()
			if ok, why := r.gate()(in); ok || why != ReasonChangedSinceApproval {
				t.Fatalf("gate %v %q", ok, why)
			}
			if live, same, err := r.svc.live(in); err != nil || same || !ReconfirmWaits(in, live, same) {
				t.Fatalf("the card does not offer a confirm: same %v, %v", same, err)
			}
			if err := r.svc.BeforeTrial(in); err != nil {
				t.Fatal(err)
			}
			got := r.get(t, in.ID)
			if got.Paused != PausedNeedReconfirm || got.PauseReason != ReasonProjectChanged {
				t.Fatalf("paused %q %q", got.Paused, got.PauseReason)
			}
			if err := r.svc.ReconfirmShown("proj", "fixture", nil, nil, nil, r.shown(t, nil, nil), "web"); err != nil {
				t.Fatal(err)
			}
			got = r.get(t, in.ID)
			if got.Paused != "" || got.ApprovedHash != "" || got.NeedsHash == in.NeedsHash {
				t.Fatalf("after the confirm: %+v", got)
			}
			if rec := r.latest(t, in.ID); rec.State != permission.Trial {
				t.Fatalf("record %s, want a new trial", rec.State)
			}
		})
	}
}

// A project with no folder cannot run the app: the preview says why and what to
// do, the Library does not offer it there, and turning it on is what it is with
// any other need that is not met: the app is on and its card says what is missing.
func TestSkillRunsWithNoFolderIsUnmet(t *testing.T) {
	r := newRig(t, pastRuns(t))
	app, ok := r.svc.Catalog().Get("fixture")
	if !ok {
		t.Fatal("no fixture app")
	}
	res, err := r.svc.Preview("proj", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Unmet) != 1 || res.Unmet[0].Kind != needs.UnmetFolder || res.Unmet[0].Text != needs.NoFolderText {
		t.Fatalf("unmet %+v", res.Unmet)
	}
	if Fits(app.Manifest, r.proj) {
		t.Error("the Library offers the app for a project with no folder")
	}
	withFolder := r.proj
	withFolder.SkillFolder, withFolder.SkillBoxes = "/home/u/shop", true
	if !Fits(app.Manifest, withFolder) {
		t.Error("the Library does not offer the app for a project with a folder")
	}
	in, err := r.svc.Enable("proj", "fixture", nil, nil, res.NeedsHash, "web")
	if err != nil {
		t.Fatal(err)
	}
	if lv := r.svc.Live(in); !lv.Unmet {
		t.Errorf("live %+v", lv)
	}
}
