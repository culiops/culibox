package main

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/session"
)

// passRec records the hooks' spawn pass (clone.ReturnAndRefresh).
type passRec struct {
	rets      []clone.ReturnRequest
	refs      []clone.RefreshRequest
	ctxs      []context.Context
	budgets   []time.Duration
	retResult clone.ReturnResult
	refResult clone.RefreshResult
}

func withPass(f *refreshFake) *passRec {
	p := &passRec{}
	f.h.retRefresh = func(ctx context.Context, budget time.Duration, _ clone.Git, _ clone.Docker, rr clone.ReturnRequest, fr clone.RefreshRequest) (clone.ReturnResult, clone.RefreshResult) {
		f.mu.Lock()
		defer f.mu.Unlock()
		p.rets, p.refs = append(p.rets, rr), append(p.refs, fr)
		p.ctxs, p.budgets = append(p.ctxs, ctx), append(p.budgets, budget)
		f.order = append(f.order, "pass")
		return p.retResult, p.refResult
	}
	return p
}

func TestNewCloneHooksWiresTheSpawnPass(t *testing.T) {
	h := &cloneHooks{}
	if h.retRefresh != nil {
		t.Fatal("a zero cloneHooks has a spawn pass")
	}
	h, _ = newCloneHooks(nil, t.TempDir(), "", t.TempDir(), "DEV", nil, noClones)
	if h.retRefresh == nil || reflect.ValueOf(h.retRefresh).Pointer() != reflect.ValueOf(clone.ReturnAndRefresh).Pointer() {
		t.Fatal("newCloneHooks does not wire clone.ReturnAndRefresh")
	}
}

// When the spawn return can run, the hooks run the one-container spawn pass
// with the request doReturn would build, under the return budget, and the
// refresh request the pair would; the summary is doReturn's.
func TestCloneRefreshRunsTheSpawnPass(t *testing.T) {
	f := newRefreshFake(t)
	p := withPass(f)
	f.h.dataDir = t.TempDir()
	f.h.env.Home = "/home/u"
	f.h.env.Protected = []box.ProtectedDir{{Path: "/p"}}
	at := time.Date(2026, 12, 7, 1, 2, 3, 0, time.UTC)
	p.retResult = clone.ReturnResult{At: at, Base: "main", Home: []string{"box/feat"}, Warnings: []string{"w"}}
	p.refResult = clone.RefreshResult{Refreshed: true, Base: "main", Branch: "feat", Report: clone.Report{Ahead: 2}}

	dir := cloneDir(t)
	c := config.Clone{Of: "/r", Dir: dir, Profile: "p1"}
	info, release := f.h.Refresh(context.Background(), c, session.RefreshOpts{LiveSession: never, ReturnBudget: time.Minute})
	release()
	if !reflect.DeepEqual(f.order, []string{"pass"}) {
		t.Fatalf("calls = %v, want the spawn pass alone", f.order)
	}
	rr, fr := p.rets[0], p.refs[0]
	if !reflect.DeepEqual(rr.Clone, c) || rr.Mode != clone.ReturnAuto || rr.Overwrite != nil || rr.Image != "img:1" || rr.Instance != "DEV" ||
		rr.TempDir != f.h.dataDir+"/clone-fetch" || rr.Home != "/home/u" || rr.DataDir != f.h.dataDir ||
		!reflect.DeepEqual(rr.Protected, f.h.env.Protected) || rr.MergeAudit == nil {
		t.Errorf("return request = %+v, want doReturn's", rr)
	}
	if want := (clone.RefreshRequest{Clone: c, Image: "img:1", Instance: "DEV", DataDir: f.h.dataDir}); !reflect.DeepEqual(fr, want) {
		t.Errorf("refresh request = %+v, want %+v", fr, want)
	}
	// The pass runs on the refresh's context; the budget is its own, counted
	// from the container's exit (clone.ReturnAndRefresh).
	if p.budgets[0] != time.Minute {
		t.Errorf("budget = %v, want the spawn's return budget", p.budgets[0])
	}
	if _, ok := p.ctxs[0].Deadline(); ok {
		t.Error("the pass's context carries a deadline the spawn did not set (the return budget?)")
	}
	wantRet := returnSummaryOf(session.ReturnOnSpawn, c.Of, nil, p.retResult)
	wantRet.Profile = "p1"
	if info.Return == nil || !reflect.DeepEqual(*info.Return, wantRet) {
		t.Errorf("info.Return = %+v, want %+v", info.Return, wantRet)
	}
	if want := cloneInfoOf(p.refResult, &wantRet); !reflect.DeepEqual(info, want) {
		t.Errorf("info = %+v, want %+v", info, want)
	}

	// Auto-return off: the pass, with a dry return.
	f.order = nil
	_, rel := f.h.Refresh(context.Background(), config.Clone{Of: "/r", Dir: dir, NoAutoReturn: true}, session.RefreshOpts{LiveSession: never, ReturnBudget: time.Minute})
	rel()
	if !reflect.DeepEqual(f.order, []string{"pass"}) || p.rets[1].Mode != clone.ReturnDry {
		t.Errorf("calls = %v, mode = %v; want the pass with a dry return", f.order, p.rets[len(p.rets)-1].Mode)
	}
}

// Where the spawn pass cannot run, the hooks run what they always ran.
func TestCloneRefreshSpawnPassFallbacks(t *testing.T) {
	budget := session.RefreshOpts{LiveSession: never, ReturnBudget: time.Minute}
	for _, tc := range []struct {
		name string
		set  func(t *testing.T, f *refreshFake, c *config.Clone, o *session.RefreshOpts)
		want []string
	}{
		{"merge-home", func(_ *testing.T, _ *refreshFake, c *config.Clone, _ *session.RefreshOpts) { c.MergeHome = true },
			[]string{"ret", "refresh"}},
		{"no return budget", func(_ *testing.T, _ *refreshFake, _ *config.Clone, o *session.RefreshOpts) { o.ReturnBudget = 0 },
			[]string{"refresh"}},
		{"a clone made just now", func(_ *testing.T, _ *refreshFake, _ *config.Clone, o *session.RefreshOpts) { o.Created = true },
			[]string{"refresh"}},
		{"a live session", func(_ *testing.T, _ *refreshFake, _ *config.Clone, o *session.RefreshOpts) {
			o.LiveSession = func() bool { return true }
		}, []string{"refresh"}},
		{"another instance's box", func(_ *testing.T, f *refreshFake, c *config.Clone, _ *session.RefreshOpts) {
			f.boxes = []box.BoxInfo{{Name: "prod-box", State: "running", Workspace: c.Dir, Instance: "PROD"}}
		}, []string{"refresh"}},
		{"a box-owned clone_of", func(t *testing.T, f *refreshFake, c *config.Clone, _ *session.RefreshOpts) {
			c.Of = cloneDir(t)
			if err := f.h.record(c.Of); err != nil {
				t.Fatal(err)
			}
		}, []string{"refresh"}}, // doReturn refuses it: no clone.Return
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRefreshFake(t)
			p := withPass(f)
			c := config.Clone{Of: "/r", Dir: cloneDir(t)}
			o := budget
			tc.set(t, f, &c, &o)
			_, release := f.h.Refresh(context.Background(), c, o)
			release()
			if !slices.Equal(f.order, tc.want) || len(p.rets) != 0 {
				t.Errorf("calls = %v, want %v", f.order, tc.want)
			}
		})
	}
}
