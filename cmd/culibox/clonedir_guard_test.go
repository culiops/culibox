package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Nothing may delete a clone dir: it can hold work not yet home (spec §5.2
// "never stranded"). These are every RemoveAll in product code and why none
// reaches a clone. A new one fails here until someone shows it cannot, or makes
// it refuse while clone.ReadReturnState reports branches not home.
var removeAllSites = map[string]int{
	"internal/bundle/bundle.go":            4, // bundle staging dirs, and the imports temp dir and its replaced final dir
	"internal/bundle/importsfs.go":         1, // the imports temp dir, under the bundle root
	"internal/bundle/gc.go":                1, // a condemned bundle or imports dir: a direct child of the bundle root, exact generated name
	"internal/web/fsops.go":                1, // the file tree's user-confirmed delete (a person's action, not cleanup)
	"internal/box/boxout.go":               1, // box output dirs under the state root
	"internal/box/reclaim.go":              3, // a box's home and out dirs under the state root (one call in a loop over those two paths), and one of four fixed cache paths inside a home through an os.Root, never through a symlink (two calls: the retry after the chmod walk)
	"internal/box/keptview.go":             2, // the user's forget of a kept folder: one validated kept name (or its numbered clash copy) under boxstate/.kept/<key>/home or clash/<box>, removed from a parent reached one descriptor at a time, never through a link (two calls: the retry after the chmod walk)
	"internal/clone/create.go":             1, // the temp dir a new clone is built in, before it is renamed into place
	"internal/doctor/doctor.go":            1, // doctor's throwaway probe dir
	"internal/boxvm/host.go":               1, // the os.MkdirTemp folder a `colima version` query ran in, made by that call (#368)
	"internal/clone/lazyprobe.go":          1, // the GIT_NO_LAZY_FETCH probe's own new temp dir (MkdirTemp), never a clone dir
	"internal/upgradebackup/copy.go":       1, // a leftover backups/.tmp-* dir, through an os.Root on the data root: only upgrade-backup copies of small files, never a clone dir (clone-dirs is copied as a file)
	"internal/upgradebackup/retention.go":  1, // a pruned backups/<name> dir by retention, through an os.Root on the data root; the dir holds copies, never a clone dir
	"internal/desk/guides.go":              2, // Desk's guides folder only: an entry the shipped guide set no longer has, and a directory where a guide file belongs, each removed through an os.Root on <desk>/guides, never through a link. No clone dir can be there: ProfileManager.checkGuidesCwd refuses, at save, any profile (clone or not) whose default_cwd is <desk>/guides or inside it; Manager.Spawn refuses, for every profile and tier, a workspace that is <desk>/guides or inside it (deskFolder in internal/session/desk.go, desk.GuidesWorkspaceError, pinned by TestSpawnRefusesDeskGuidesWorkspace), also through a symlink
	"internal/secretstore/store.go":        1, // the secret store's own dir
	"internal/broker/hostfiles.go":         1, // a Host session's own dir, broker/h/<12 hex> under the state root, through an os.Root on it; only 12-hex names, never a clone dir
	"internal/selfupgrade/install.go":      1, // the upgrade's own work dir, made by MkdirTemp beside the binary in this run (.<binary>-upgrade-<random>), removed on every return
	"internal/selfupgrade/installfiles.go": 1, // a stale upgrade work dir beside the binary: exact .<binary>-upgrade- prefix, Lstat a real directory (never a link), older than 24 h
	"cmd/culibox/appswire.go":              1, // sweepAppFolders: an app instance folder <data>/apps/<16 hex> that has no instance row (a delete that stopped after the row went), the name regex-checked and Lstat a real folder, removed through an os.Root on <data>/apps, never a link followed; host-only app data, never a clone dir
	"cmd/culibox/librarywire.go":           1, // the boot clear of <data>/library/tmp: only fetch-* and found-* children, by their own name, through an os.Root on that folder (Lstat a real folder, never a link); leftovers of an earlier fetch, never a clone dir
	"internal/library/store.go":            1, // one helper, removeRel: library version folders under <data>/library (versions/<kind>/<name>, and one version's versions/<kind>/<name>/<commit> that PlaceVersion replaces or that pruneVersions and the boot sweep find unreferenced), through an os.Root on it, from a validated entry name and commit or a child name read from that folder, its parents Lstat real folders; never a clone dir
	"internal/library/gitfetch.go":         1, // a skill fetch's own folders (fetch-*, found-*), each made by os.MkdirTemp in this call under <data>/library/tmp and removed through an os.Root on that folder by its base name, never a clone dir
	"internal/library/sessions.go":         1, // one helper, removeIn, through an os.Root on <state>/library-host-sessions (a Host session's folder or a temp folder, .tmp-*, by name, hostsessions.go), on <state>/library-sessions or on one <box> folder in it (a validated ab-box-<12 hex> name, Lstat a real folder, never a link): a session's folder (a validated session id), a temp folder its write made (.tmp-<id>-<16 hex>), a skill copy in that temp folder, or, in the boot Sweep, a child of a box folder read from disk; all CuliBox's own copies, never a clone dir
	"internal/memhome/snapshot.go":         1, // SyncSnapshot drops an entry of the host-memory snapshot that is no longer kept, through an os.Root on <state>/boxstate/.host-memory/<key> (a folder CuliBox made for the snapshot, never a clone dir or a box-written path)
	"internal/apps/instances.go":           1, // Service.Delete (removeInstanceDir): the entries of an app instance's folder <data>/apps/<16 hex id>, the id regex-checked before the path is built, each by its own name through an os.Root on that folder, opened from an os.Root on <data>/apps (Lstat a real folder, never a link; the opened folder must be the same file), the store marker kept until the rest is gone; only after the audit row and the row delete; host-only app data (state, runs, reports), never a clone dir
	"internal/apps/retention.go":           1, // SweepRetention: one run folder runs/<16 hex id> of an app instance, past the retention days, through an os.Root on the instance folder <data>/apps/<16 hex id> (both ids regex-checked), never a link followed; never a running or kept run; host-only app run outputs, never a clone dir
	"internal/apps/state/state.go":         2, // Commit's own work dir (os.MkdirTemp(instanceDir, ".commit-*") made in this call, removed on return), and sweepTemps: only children of an instance folder named .commit-* or .tmp-state-* that a crashed run left; app state copies, never a clone dir
	"internal/apps/stepbox/stepbox.go":     1, // removeRel: a step folder <data>/boxstate/.appsteps/<run>/<step> or a run folder .appsteps/<run>, both built from regex-checked ids (16 hex run id, manifest step id), removed through an os.Root on boxstate so a planted link is removed, never followed; step box working copies, never a clone dir
	"internal/library/service.go":          1, // one helper, removeRel, through an os.Root on <data>/library, never a clone dir. Its callers: a staged check's folder (staging/<32 hex id>, generated here); the fetch's own found-* folder (a direct child of the TmpRoot the service was given, which must lie inside the library and not be versions/ or staging/); and Sweep's orphan pass (staging/<one name read from the staging folder on disk>, a single path part, so it cannot leave staging/)
	"internal/unattended/keys_file.go":     1, // Delete of a signing key: the entries of <data>/unattended/<8 hex id> except state.json and connection, each by its own name through an os.Root on that folder (the id regex-checked, the folder Lstat a real one and still the same when opened), never through a link; CuliBox's own key files, never a clone dir
	"internal/toolstore/store.go":          1, // one helper, removeTree, through an os.Root on <data>/tools: a child of tmp/ (a job's own folder, or a version Remove has just renamed there from store/<arch>/<entry>/<vid>, its parts validated), never through a link; downloaded tools only, never a clone dir
}

func TestNothingRemovesACloneDir(t *testing.T) {
	root := filepath.Join("..", "..")
	got := map[string]int{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// .git, .worktrees and .superpowers hold no product code; vendor is not ours.
			if n := d.Name(); p != root && (strings.HasPrefix(n, ".") || n == "vendor") {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		// A selector, not only a call: RemoveAll handed on as a func value
		// deletes just the same.
		ast.Inspect(f, func(n ast.Node) bool {
			if s, ok := n.(*ast.SelectorExpr); ok && s.Sel.Name == "RemoveAll" {
				got[rel]++
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var diffs []string
	for k, n := range got {
		if removeAllSites[k] != n {
			diffs = append(diffs, fmt.Sprintf("  %q: found %d, pinned %d", k, n, removeAllSites[k]))
		}
	}
	for k, n := range removeAllSites {
		if _, ok := got[k]; !ok {
			diffs = append(diffs, fmt.Sprintf("  %q: found 0, pinned %d (stale entry)", k, n))
		}
	}
	if len(diffs) > 0 {
		sort.Strings(diffs)
		t.Fatalf("RemoveAll sites changed. Nothing may delete a clone dir (it can hold work not yet home); "+
			"show the new one cannot reach a clone, or make it refuse while clone.ReadReturnState reports "+
			"branches not home, then pin it with its reason:\n%s", strings.Join(diffs, "\n"))
	}
}
