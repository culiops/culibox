package clone

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/handback"
)

// hostile is a repo config planted the way a box that could write the host
// repo's .git would plant it (#422): every config key this package knows of
// that makes git run a program, each naming a script of its own that leaves a
// file named after the key when it runs.
type hostile struct {
	t   *testing.T
	dir string
}

// hostileKeys are the program keys plantHostile sets, by class: signing
// (one program per signature format), diff drivers, pagers, credentials,
// alternates, filters and the fsmonitor.
var hostileKeys = []string{
	"gpg.program", "gpg.x509.program", "gpg.ssh.program", "gpg.ssh.defaultKeyCommand",
	"diff.external", "diff.h.command", "diff.h.textconv",
	"core.pager", "pager.log", "pager.status", "pager.diff", "pager.merge",
	"credential.helper", "core.alternateRefsCommand",
	"filter.h.clean", "filter.h.smudge", "filter.h.process",
	"core.fsmonitor",
}

// plantHostile writes the scripts and sets the keys in of's own config, plus
// what makes them reachable: signature display and verification on, every
// path with the h diff driver and keep.bin with the h filter (in
// .git/info/attributes, which no commit carries), an alternate object store,
// and a hooks folder whose every hook leaves a file too.
func plantHostile(t *testing.T, of string) *hostile {
	t.Helper()
	h := &hostile{t: t, dir: t.TempDir()}
	script := func(name string) string {
		p := filepath.Join(h.dir, "bin", name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		body := "#!/bin/sh\ntouch '" + filepath.Join(h.dir, "ran-"+name) + "'\nexit 1\n"
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, k := range hostileKeys {
		fixtureGit(t, of, "config", k, script(k))
	}
	hooks := filepath.Join(h.dir, "hooks")
	for _, n := range []string{"post-merge", "post-checkout", "reference-transaction", "post-rewrite", "pre-auto-gc"} {
		p := script("hook-" + n)
		if err := os.MkdirAll(hooks, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(p, filepath.Join(hooks, n)); err != nil {
			t.Fatal(err)
		}
	}
	fixtureGit(t, of, "config", "core.hooksPath", hooks)
	signers := filepath.Join(h.dir, "allowed_signers")
	if err := os.WriteFile(signers, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, of, "config", "gpg.ssh.allowedSignersFile", signers)
	fixtureGit(t, of, "config", "log.showSignature", "true")
	fixtureGit(t, of, "config", "merge.verifySignatures", "true")
	fixtureGit(t, of, "config", "filter.h.required", "true")
	gitDir := filepath.Join(of, ".git")
	if err := os.MkdirAll(filepath.Join(gitDir, "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "info", "attributes"), []byte("* diff=h\nkeep.bin filter=h\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	alt := filepath.Join(h.dir, "alt")
	fixtureGit(t, h.dir, "init", "-q", "--bare", alt)
	if err := os.WriteFile(filepath.Join(gitDir, "objects", "info", "alternates"), []byte(alt+"/objects\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return h
}

// ran lists the keys and hooks whose program ran, and forgets them.
func (h *hostile) ran() []string {
	h.t.Helper()
	ents, err := os.ReadDir(h.dir)
	if err != nil {
		h.t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if n, ok := strings.CutPrefix(e.Name(), "ran-"); ok {
			out = append(out, n)
			if err := os.Remove(filepath.Join(h.dir, e.Name())); err != nil {
				h.t.Fatal(err)
			}
		}
	}
	return out
}

// none fails the test if any program ran during step.
func (h *hostile) none(step string) {
	h.t.Helper()
	if r := h.ran(); len(r) > 0 {
		h.t.Errorf("%s ran programs from the repo's config: %v", step, r)
	}
}

// signChain rewrites the commits base..ref (oldest first) so each carries a
// signature header, cycling through the OpenPGP, X.509 and SSH formats, and
// points ref at the new tip. The signatures are not valid; what matters is
// that git would hand each to the program of its format.
func signChain(t *testing.T, x *mergeFx, base, ref string) string {
	t.Helper()
	sigs := []string{
		"-----BEGIN PGP SIGNATURE-----\n \n fake\n -----END PGP SIGNATURE-----",
		"-----BEGIN SIGNED MESSAGE-----\n fake\n -----END SIGNED MESSAGE-----",
		"-----BEGIN SSH SIGNATURE-----\n fake\n -----END SSH SIGNATURE-----",
	}
	parent := x.out("rev-parse", base)
	for i, c := range strings.Fields(x.out("rev-list", "--reverse", base+".."+ref)) {
		head, msg, _ := strings.Cut(x.out("cat-file", "commit", c), "\n\n")
		var lines []string
		for _, l := range strings.Split(head, "\n") {
			if strings.HasPrefix(l, "parent ") {
				l = "parent " + parent
			}
			lines = append(lines, l)
		}
		raw := strings.Join(lines, "\n") + "\ngpgsig " + sigs[i%len(sigs)] + "\n\n" + msg + "\n"
		f := filepath.Join(t.TempDir(), "commit")
		if err := os.WriteFile(f, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
		parent = x.out("hash-object", "-t", "commit", "-w", f)
	}
	x.out("update-ref", ref, parent)
	return parent
}

// TestHostCallsRunNoRepoConfigProgram drives every host git read and the
// auto-merge over a repo whose own config names a program for each key above
// (#422): none of them may run, while the same repo's plain git does.
func TestHostCallsRunNoRepoConfigProgram(t *testing.T) {
	// Not parallel: it runs scripts it has just written (see TestMain).
	x := newMergeFx(t, "main")
	x.commit("keep", map[string]string{"keep.bin": "k\n"})
	// box/y: signed, then picked onto main, so the on-base check compares patches.
	x.box("y", map[string]string{"y.txt": "y\n"})
	signChain(t, x, "main", "refs/heads/box/y")
	for _, s := range strings.Fields(x.out("rev-list", "--reverse", "main..box/y")) {
		x.out("cherry-pick", s)
	}
	// box/main: three signed commits ahead of main, one per signature format.
	x.box("main", map[string]string{"one.txt": "1\n"}, map[string]string{"two.txt": "2\n"}, map[string]string{"three.txt": "3\n"})
	tip := signChain(t, x, "main", "refs/heads/box/main")
	base := x.tip()

	h := plantHostile(t, x.of)
	// keep.bin no longer matches its index entry's times: status must look at
	// its content, which is where a clean filter would run.
	old := filepath.Join(x.of, "keep.bin")
	if err := os.Chtimes(old, timeAgo(), timeAgo()); err != nil {
		t.Fatal(err)
	}

	// Control: the same repo's plain git does run what the config names.
	g, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	ctx := context.Background()
	// Separate calls: a failing textconv ends a log -p at its first commit.
	_, _ = g.Run(ctx, x.of, CleanEnv(), "log", "-3", "box/main")
	_, _ = g.Run(ctx, x.of, CleanEnv(), "log", "-p", "-1", "box/main")
	_, _ = g.Run(ctx, x.of, CleanEnv(), "status", "--porcelain")
	ctl := h.ran()
	for _, k := range []string{"gpg.program", "gpg.x509.program", "gpg.ssh.program", "filter.h.process"} {
		if !slices.Contains(ctl, k) {
			t.Skipf("this git did not run %s for plain log -p / status (ran %v); the fixture does not reach it", k, ctl)
		}
	}

	if _, err := BranchOnBase(ctx, g, x.of, base, x.out("rev-parse", "box/y"), OnBaseLimits{}); err != nil {
		t.Fatalf("BranchOnBase box/y: %v", err)
	}
	h.none("BranchOnBase (patches compared)")
	if _, err := BranchOnBase(ctx, g, x.of, base, tip, OnBaseLimits{}); err != nil {
		t.Fatalf("BranchOnBase box/main: %v", err)
	}
	h.none("BranchOnBase")
	if rep := InspectBranch(ctx, g, x.of, base, "refs/heads/box/main", handback.DefaultLimits()); rep.Incomplete {
		t.Fatalf("InspectBranch incomplete: %+v", rep)
	}
	h.none("InspectBranch")
	if _, err := ListBranchChanges(ctx, g, x.of, base, tip); err != nil {
		t.Fatalf("ListBranchChanges: %v", err)
	}
	h.none("ListBranchChanges")
	if _, err := ListBoxBranches(ctx, g, x.of, 10, 10, 10); err != nil {
		t.Fatalf("ListBoxBranches: %v", err)
	}
	h.none("ListBoxBranches")
	if _, err := StaleSHAs(ctx, g, x.of, "main", []string{tip}); err != nil {
		t.Fatalf("StaleSHAs: %v", err)
	}
	h.none("StaleSHAs")
	HeadInHost(ctx, g, x.of, tip)
	h.none("HeadInHost")
	if _, err := TipsInHost(ctx, g, x.of, []string{tip}); err != nil {
		t.Fatalf("TipsInHost: %v", err)
	}
	h.none("TipsInHost")
	deletedCover(ctx, g, x.of, []DeletedBranch{{Branch: "main", Tip: tip}}, []string{base})
	h.none("deletedCover")

	res := x.run(g, &auditRec{})
	h.none("MergeHome")
	if !res.Merged {
		t.Fatalf("MergeHome did not merge: %+v", res)
	}
	if got := x.tip(); got != tip {
		t.Fatalf("main = %s after the merge, want %s", got, tip)
	}
	if _, err := DeleteMergedBoxBranches(ctx, g, t.TempDir(), x.of, "main", tip,
		[]BoxBranch{{Name: "main", Tip: tip}}, nil); err != nil {
		t.Fatalf("DeleteMergedBoxBranches: %v", err)
	}
	h.none("DeleteMergedBoxBranches")
	if _, err := DiscardBoxBranch(ctx, g, t.TempDir(), x.of, "main", tip,
		BoxBranch{Name: "y", Tip: x.out("rev-parse", "box/y")}, func() error { return nil }); err != nil {
		t.Fatalf("DiscardBoxBranch: %v", err)
	}
	h.none("DiscardBoxBranch")
}

// The bundle import of a box branch (git fetch in the host repo) must not run
// the repo's core.alternateRefsCommand, which git runs during a fetch into a
// repo that has alternates (#422; measured on git 2.39.5).
func TestFetchRunsNoRepoConfigProgram(t *testing.T) {
	// Not parallel: it runs scripts it has just written (see TestMain).
	x := newFetchFx(t)
	g := x.rec.g
	ctx := context.Background()

	// The pin, in a repo of its own (a fetch into of would leave objects there
	// that the import record then reads as history rewritten away).
	ctl := filepath.Join(t.TempDir(), "ctl")
	fixtureGit(t, filepath.Dir(ctl), "init", "-q", ctl)
	hc := plantHostile(t, ctl)
	_, _ = g.Run(ctx, ctl, fileOnlyEnv(), "fetch", "-q", "--no-write-fetch-head", x.req.Clone.Dir, "+refs/heads/feat:refs/heads/a")
	if !slices.Contains(hc.ran(), "core.alternateRefsCommand") {
		t.Skip("this git does not run core.alternateRefsCommand on a plain fetch; nothing to defend")
	}
	if _, err := g.Run(ctx, ctl, fileOnlyEnv(),
		hardened("fetch", "-q", "--no-write-fetch-head", x.req.Clone.Dir, "+refs/heads/feat:refs/heads/b")...); err != nil {
		t.Fatalf("hardened fetch: %v", err)
	}
	hc.none("a hardened fetch into a repo with alternates")

	// Fetch itself refuses a repo with alternates before any git runs (the
	// rule checkOf also keeps); the pin stands behind that refusal.
	h := plantHostile(t, x.of)
	if _, err := x.fetch(); err == nil || !strings.Contains(err.Error(), "alternates") {
		t.Fatalf("Fetch with alternates: %v, want the alternates refusal", err)
	}
	h.none("Fetch (refused)")
	if err := os.Remove(filepath.Join(x.of, ".git", "objects", "info", "alternates")); err != nil {
		t.Fatal(err)
	}
	if _, err := x.fetch(); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	h.none("Fetch")
}

// A grafts file in the host repo (.git/info/grafts) can give a commit other
// parents than its own. The on-base check must judge the branch's real
// commits (#422). Here box/x adds secret.txt (c1), then one.txt (c2), and main
// has only one.txt picked. The grafts make c1 a parent of an empty commit on
// main: read through them, c1 is "on main", box/x's only commit is c2, whose
// patch main has, and the verdict would be "same changes" while secret.txt is
// on no base.
func TestOnBaseIgnoresGrafts(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	start := x.tip()
	x.box("x", map[string]string{"secret.txt": "s\n"}, map[string]string{"one.txt": "1\n"})
	shas := obShas(x, "x")
	x.commit("empty", nil)
	empty := x.tip()
	x.out("cherry-pick", shas[1])
	graft(t, x.of, empty+" "+start+" "+shas[0])
	// Control: read through the grafts, git itself would call it the same.
	g := hostExec(t)
	out, err := g.Run(context.Background(), x.of, readGrafts(CleanEnv()), "rev-list", "main..box/x")
	if got := strings.TrimSpace(string(out)); err != nil || got != shas[1] {
		t.Fatalf("with the grafts, main..box/x = %q, want only %s (%v): the fixture does not hide c1", got, shas[1], err)
	}
	obWant(t, newObRec(t), x, "x", OnBaseLimits{}, OnBaseWaiting)
}

// The hand-back scan reads every commit of the range: a graft that skips the
// commit adding a program (deleted again by the next) must not hide it (#422).
func TestInspectBranchIgnoresGrafts(t *testing.T) {
	t.Parallel()
	x := newBranchFx(t)
	x.write("run.sh", "#!/bin/sh\necho hi\n", 0o755)
	x.commit("c1")
	if err := os.Remove(filepath.Join(x.of, "run.sh")); err != nil {
		t.Fatal(err)
	}
	x.write("notes.txt", "plain words", 0o644)
	x.commit("c2")
	graft(t, x.of, x.rev("box")+" "+x.base)
	if out, err := x.g.Run(context.Background(), x.of, readGrafts(CleanEnv()), "rev-list", "--count", x.base+"..box"); err != nil || strings.TrimSpace(string(out)) != "1" {
		t.Fatalf("with the graft, base..box has %q commits (%v), want 1: the fixture does not skip c1", out, err)
	}
	rep := x.inspect(handback.DefaultLimits())
	if _, ok := flagFor(rep, "run.sh"); !ok {
		t.Fatalf("run.sh (added in c1, which a graft skips) not flagged: %+v", rep.Flags)
	}
}

// readGrafts is env without what turns grafts and replace refs off: how a
// plain git of the user reads the repo.
func readGrafts(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		return strings.HasPrefix(kv, "GIT_GRAFT_FILE=") || strings.HasPrefix(kv, "GIT_NO_REPLACE_OBJECTS=")
	})
}

// graft writes one .git/info/grafts line: "<commit> <parent>...".
func graft(t *testing.T, of, line string) {
	t.Helper()
	p := filepath.Join(of, ".git", "info", "grafts")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(line+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Every host git call starts with these pins, and runs with no grafts and no
// replace refs: a key a repo config sets is beaten by a command-line -c.
func TestHardenFlagsPinProgramKeys(t *testing.T) {
	t.Parallel()
	flags := strings.Join(hardenFlags, " ") + " "
	for _, want := range []string{
		"-c core.commitGraph=false ", "-c log.showSignature=false ", "-c merge.verifySignatures=false ",
		"-c gpg.program=" + noProgram + " ", "-c gpg.openpgp.program=" + noProgram + " ",
		"-c gpg.x509.program=" + noProgram + " ", "-c gpg.ssh.program=" + noProgram + " ",
		"-c gpg.ssh.defaultKeyCommand=" + noProgram + " ", "-c core.alternateRefsCommand= ", "-c core.useReplaceRefs=false ",
	} {
		if !strings.Contains(flags, want) {
			t.Errorf("hardenFlags lack %q: %v", want, hardenFlags)
		}
	}
	env := CleanEnv()
	for _, want := range []string{"GIT_NO_REPLACE_OBJECTS=1", "GIT_GRAFT_FILE=/nonexistent/grafts"} {
		if !slices.Contains(env, want) {
			t.Errorf("CleanEnv lacks %s: %v", want, env)
		}
	}
}

// filterPins turns off every filter driver a repo config names, whatever its
// name, and refuses a name a -c pair cannot carry.
func TestFilterPins(t *testing.T) {
	t.Parallel()
	got, err := filterPins([]byte("filter.lfs.clean\x00filter.lfs.smudge\x00filter.a.b.process\x00filter.lfs.required\x00"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"-c", "filter.lfs.clean=", "-c", "filter.lfs.smudge=", "-c", "filter.lfs.process=", "-c", "filter.lfs.required=false",
		"-c", "filter.a.b.clean=", "-c", "filter.a.b.smudge=", "-c", "filter.a.b.process=", "-c", "filter.a.b.required=false",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("filterPins = %q\nwant %q", got, want)
	}
	if got, err := filterPins(nil); err != nil || len(got) != 0 {
		t.Fatalf("no filters: %q, %v", got, err)
	}
	for _, bad := range []string{"filter.a=b.clean\x00", "filter.clean\x00", "filter.x.clean"} {
		if _, err := filterPins([]byte(bad)); err == nil {
			t.Errorf("filterPins(%q) accepted", bad)
		}
	}
}

// timeAgo is a file time well before the fixture's index was written.
func timeAgo() time.Time { return time.Now().Add(-48 * time.Hour) }

// The signing-program pins hold on their own: a %G format verifies the
// signature whatever log.showSignature says, and must still run no program of
// the repo's config, for any signature format.
func TestHardenedSignatureFormatRunsNoProgram(t *testing.T) {
	// Not parallel: it runs scripts it has just written (see TestMain).
	x := newMergeFx(t, "main")
	x.box("s", map[string]string{"1.txt": "1\n"}, map[string]string{"2.txt": "2\n"}, map[string]string{"3.txt": "3\n"})
	signChain(t, x, "main", "refs/heads/box/s")
	h := plantHostile(t, x.of)
	g := hostExec(t)
	ctx := context.Background()
	_, _ = g.Run(ctx, x.of, CleanEnv(), "log", "--format=%G?", "main..box/s")
	ctl := h.ran()
	for _, k := range []string{"gpg.program", "gpg.x509.program", "gpg.ssh.program"} {
		if !slices.Contains(ctl, k) {
			t.Skipf("this git did not run %s for a %%G format (ran %v)", k, ctl)
		}
	}
	if _, err := g.Run(ctx, x.of, CleanEnv(), hardened("log", "--format=%G?", "main..box/s")...); err != nil {
		t.Logf("hardened log: %v", err) // a failed verification is fine; a program run is not
	}
	h.none("a hardened log --format=%G?")
}

// A checked-out submodule has a config of its own (.git/modules/<name>/config),
// which filterPins does not read: the auto-merge's status must not look inside
// it, where git would run that config's filter on a file whose times changed
// (#422 review, measured on git 2.39.5).
func TestMergeStatusRunsNoSubmoduleFilter(t *testing.T) {
	// Not parallel: it runs scripts it has just written (see TestMain).
	sub := filepath.Join(t.TempDir(), "subsrc")
	fixtureGit(t, filepath.Dir(sub), "init", "-q", "-b", "main", sub)
	if err := os.WriteFile(filepath.Join(sub, "z.txt"), []byte("z\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, sub, "add", "z.txt")
	fixtureGit(t, sub, "commit", "-q", "-m", "z")
	x := newMergeFx(t, "main")
	fixtureGit(t, x.of, "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "sub")
	fixtureGit(t, x.of, "commit", "-q", "-m", "sub")
	x.box("main", map[string]string{"b.txt": "b\n"})

	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	prog := filepath.Join(dir, "clean.sh")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\ntouch '"+marker+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	mod := filepath.Join(x.of, ".git", "modules", "sub")
	fixtureGit(t, mod, "config", "filter.z.clean", prog)
	if err := os.MkdirAll(filepath.Join(mod, "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "info", "attributes"), []byte("* filter=z\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Each call a new time: a status that refreshed the index took the last.
	n := 0
	touch := func() {
		n++
		at := timeAgo().Add(-time.Duration(n) * time.Hour)
		if err := os.Chtimes(filepath.Join(x.of, "sub", "z.txt"), at, at); err != nil {
			t.Fatal(err)
		}
	}
	touch()
	g := hostExec(t)
	_, _ = g.Run(context.Background(), x.of, CleanEnv(), "status", "--porcelain")
	if _, err := os.Stat(marker); err != nil {
		t.Skipf("this git's status did not run the submodule's filter (%v); nothing to defend", err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	touch()
	res := x.run(g, &auditRec{})
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("MergeHome ran the submodule's filter")
	}
	if !res.Merged {
		t.Fatalf("MergeHome did not merge: %+v", res)
	}
}

// A shallow file planted in the host repo cuts history at the commits it
// lists, whatever CleanEnv says (#422 review): the hand-back scan must not
// miss what a hidden parent added, and the on-base check must not call a
// branch the same through one.
func TestShallowFileCutsAreRefused(t *testing.T) {
	t.Parallel()
	x := newBranchFx(t)
	x.write("run.sh", "#!/bin/sh\necho hi\n", 0o755)
	x.commit("c1")
	if err := os.Remove(filepath.Join(x.of, "run.sh")); err != nil {
		t.Fatal(err)
	}
	x.write("notes.txt", "plain words", 0o644)
	x.commit("c2")
	tip := x.rev("box")
	shallow(t, x.of, tip)
	if out, err := x.g.Run(context.Background(), x.of, CleanEnv(), "rev-list", "--count", x.base+"..box"); err != nil || strings.TrimSpace(string(out)) != "1" {
		t.Fatalf("with the shallow file, base..box has %q commits (%v), want 1: the fixture does not cut c1", out, err)
	}
	rep := x.inspect(handback.DefaultLimits())
	if !strings.Contains(rep.Truncated, "shallow") {
		t.Fatalf("the scan did not say the range is cut: Truncated = %q, flags %+v", rep.Truncated, rep.Flags)
	}

	// The on-base check stops at the cut and says waiting, before it compares
	// any patch (a cut commit diffs as a root, so the verdict alone would not
	// show whether the check ran).
	y := newMergeFx(t, "main")
	y.box("x", map[string]string{"secret.txt": "s\n"}, map[string]string{"one.txt": "1\n"})
	shas := obShas(y, "x")
	y.out("cherry-pick", shas[1])
	shallow(t, y.of, shas[1])
	rec := newRec(t)
	obWant(t, rec, y, "x", OnBaseLimits{}, OnBaseWaiting)
	for _, c := range rec.calls {
		if slices.Contains(c.args, "cherry") || slices.Contains(c.args, "patch-id") {
			t.Fatalf("the on-base check went on past the shallow cut: %v", c.args)
		}
	}
}

// A real shallow clone_of, cut behind its base, still reads as it did.
func TestShallowRepoBehindBaseStillWorks(t *testing.T) {
	t.Parallel()
	x := newBranchFx(t)
	x.write("run.sh", "#!/bin/sh\necho hi\n", 0o755)
	x.commit("c1")
	shallow(t, x.of, x.base)
	rep := x.inspect(handback.DefaultLimits())
	if rep.Truncated != "" {
		t.Fatalf("Truncated = %q for a cut behind the base", rep.Truncated)
	}
	if _, ok := flagFor(rep, "run.sh"); !ok {
		t.Fatalf("run.sh not flagged: %+v", rep.Flags)
	}
}

// shallow writes the repo's shallow file listing commits.
func shallow(t *testing.T, of string, commits ...string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(of, ".git", "shallow"), []byte(strings.Join(commits, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Fetch reads the imported branch's history for its rewritten-history checks
// (7b, 7d), its commit list and the share listing: a shallow file in clone_of
// that cuts the branch's own commits is refused before any of them (#422
// review). Here the box's commit is listed, as a box that wrote clone_of's
// .git could list it.
func TestFetchRefusesAShallowCutInTheBranch(t *testing.T) {
	t.Parallel()
	x := newFetchFx(t)
	out, err := x.rec.g.Run(context.Background(), x.req.Clone.Dir, CleanEnv(), "rev-parse", "refs/heads/feat")
	if err != nil {
		t.Fatal(err)
	}
	shallow(t, x.of, strings.TrimSpace(string(out)))
	_, err = x.fetch()
	if err == nil || !strings.Contains(err.Error(), "shallow") {
		t.Fatalf("Fetch = %v, want the shallow refusal", err)
	}
	if _, err := x.ofRev("refs/heads/box/feat"); err == nil {
		t.Fatal("box/feat was written despite the refusal")
	}
}

// The auto-merge writes only into clone_of's own work tree (#454). A repo
// config can name another one (core.worktree, also from config.worktree) or
// call the repo bare; git would then check the box's files out there.
func TestMergeRefusesAWorkTreeElsewhere(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		plant func(t *testing.T, of, target string)
	}{
		{"core.worktree", func(t *testing.T, of, target string) {
			fixtureGit(t, of, "config", "core.worktree", target)
		}},
		{"config.worktree", func(t *testing.T, of, target string) {
			fixtureGit(t, of, "config", "extensions.worktreeConfig", "true")
			fixtureGit(t, of, "config", "--worktree", "core.worktree", target)
		}},
		{"core.bare", func(t *testing.T, of, target string) {
			fixtureGit(t, of, "config", "core.bare", "true")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newMergeFx(t, "main")
			before := x.tip()
			x.box("main", map[string]string{"evil.txt": "planted\n"})
			// The other folder holds the tracked files, so it reads as clean.
			target := t.TempDir()
			if err := os.WriteFile(filepath.Join(target, "a.txt"), []byte("a"), 0o644); err != nil {
				t.Fatal(err)
			}
			tc.plant(t, x.of, target)
			a := &auditRec{}
			res := x.run(hostExec(t), a)
			if res == nil || res.Merged || res.Reason != MergeGuarded || !strings.Contains(res.Detail, "work tree") {
				t.Fatalf("result = %+v, want refused: the work tree is elsewhere", res)
			}
			if _, err := os.Stat(filepath.Join(target, "evil.txt")); err == nil {
				t.Fatal("the box's file was written into the other folder")
			}
			if _, err := os.Stat(filepath.Join(x.of, "evil.txt")); err == nil {
				t.Fatal("the box's file was written although the merge was refused")
			}
			if x.tip() != before || len(a.calls) != 0 {
				t.Fatalf("main moved or audited: %v", a.calls)
			}
		})
	}
}

// A repo whose config names its own folder as the work tree (some tools write
// core.worktree that way) merges as before.
func TestMergeWithCoreWorktreeAtItself(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.box("main", map[string]string{"b.txt": "b\n"})
	fixtureGit(t, x.of, "config", "core.worktree", x.of)
	if res := x.run(hostExec(t), &auditRec{}); res == nil || !res.Merged {
		t.Fatalf("result = %+v, want merged", res)
	}
	if x.read("b.txt") != "b\n" {
		t.Fatal("b.txt not checked out in the repo")
	}
}

// Every git call of the auto-merge names clone_of as the work tree in its
// environment, which git reads before the repo's core.worktree (measured,
// git 2.39.5: a -c core.worktree did not beat the repo's own; GIT_WORK_TREE
// did), so a config changed after the check still cannot send the checkout
// elsewhere.
func TestMergeCallsPinTheWorkTree(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.box("main", map[string]string{"b.txt": "b\n"})
	rec := newRec(t)
	if res := x.run(rec, &auditRec{}); res == nil || !res.Merged {
		t.Fatalf("result = %+v, want merged", res)
	}
	n := 0
	for _, c := range rec.calls {
		// The calls that read or write the work tree (the merge-base and log
		// reads of objects and the hand-back scan do not).
		sub := gitSubcommand(c.args)
		if !slices.Contains([]string{"status", "merge", "check-attr", "check-ignore", "ls-files"}, sub) {
			continue
		}
		if !slices.Contains(c.env, "GIT_WORK_TREE="+x.of) || !slices.Contains(c.env, "GIT_DIR="+filepath.Join(x.of, ".git")) {
			t.Errorf("git %s runs without GIT_WORK_TREE=%s and its GIT_DIR: env %v", sub, x.of, c.env)
		}
		if sub == "merge" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d merge calls recorded, want 1", n)
	}
}
