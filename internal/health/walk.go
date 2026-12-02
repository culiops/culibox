package health

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// skipKind says why walkTree did not (fully) measure an entry.
type skipKind int

const (
	// skipUnreadable: an entry or directory that could not be read.
	skipUnreadable skipKind = iota
	// skipMount: a directory on another filesystem, not entered.
	skipMount
)

// walkTree walks root without following symlinks and without crossing into
// another filesystem. For each entry it calls add with the path relative to
// root and the bytes allocated on disk (st_blocks x 512, so a sparse file
// counts what it occupies). A file with several hard links is added once per
// (device, inode), tracked in seen. Entries that cannot be read, and
// directories on another filesystem, are reported through skip with their
// relative path; the caller uses the path only to pick a category and never
// keeps it. It returns ctx.Err() as soon as ctx is done.
//
// The root itself is not resolved: a root that is a symlink is a leaf.
func walkTree(ctx context.Context, root string, seen map[[2]uint64]bool,
	add func(rel string, isDir bool, blocks int64), skip func(rel string, kind skipKind)) error {
	rootFi, err := os.Lstat(root)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		skip(".", skipUnreadable)
		return nil
	}
	rootDev, ok := devOf(rootFi)
	if !ok {
		skip(".", skipUnreadable)
		return nil
	}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			rel = "."
		}
		if werr != nil {
			if errors.Is(werr, fs.ErrNotExist) {
				return nil // deleted while the walk ran: gone, not unreadable
			}
			// A directory that could not be listed (its own size was
			// already added when it was first visited), or an entry that
			// could not be read.
			skip(rel, skipUnreadable)
			return nil
		}
		fi, lerr := os.Lstat(path)
		if lerr != nil {
			if errors.Is(lerr, fs.ErrNotExist) {
				// Deleted between the listing and the Lstat (the folder is
				// live: temp files, lock files, rotated logs).
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			skip(rel, skipUnreadable)
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			skip(rel, skipUnreadable)
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		isDir := fi.IsDir()
		if isDir && uint64(st.Dev) != rootDev {
			skip(rel, skipMount)
			return fs.SkipDir
		}
		if !isDir && uint64(st.Nlink) > 1 {
			key := [2]uint64{uint64(st.Dev), uint64(st.Ino)}
			if seen[key] {
				return nil
			}
			seen[key] = true
		}
		add(rel, isDir, st.Blocks)
		return nil
	})
	if err != nil {
		return err
	}
	return ctx.Err()
}

func devOf(fi fs.FileInfo) (uint64, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(st.Dev), true
}

// resolveRoot follows symlinks of the folder itself (the VM state root on
// macOS is the data folder symlink-resolved); nothing below it is followed.
func resolveRoot(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// MeasureDataDir sums the data folder per fixed category in one walk. The
// result holds every category of CategoryKeys except clones, in that order,
// and is never nil. extraDB lists database files that live outside root
// (analytics.db_path and its -wal and -shm); they are added to databases. A
// listed file that does not exist is skipped, one that cannot be read counts
// as unreadable. partial is true when ctx ended first: the bytes are then
// what was measured so far.
func MeasureDataDir(ctx context.Context, root string, extraDB []string) (cats []Category, partial bool) {
	root = resolveRoot(root)
	by := map[string]*Category{}
	for _, k := range CategoryKeys {
		if k != "clones" {
			by[k] = &Category{Key: k}
		}
	}
	seen := map[[2]uint64]bool{}
	err := walkTree(ctx, root, seen,
		func(rel string, isDir bool, blocks int64) {
			by[categoryOfRel(rel, isDir)].Bytes += blocks * 512
		},
		func(rel string, kind skipKind) {
			c := by[categoryOfRel(rel, true)]
			if kind == skipMount {
				c.Mounts++
			} else {
				c.Unreadable++
			}
		})
	partial = err != nil
	if err == nil {
		addExtraDB(root, extraDB, seen, by["databases"])
	}
	cats = make([]Category, 0, len(by))
	for _, k := range CategoryKeys {
		if c, ok := by[k]; ok {
			cats = append(cats, *c)
		}
	}
	return cats, partial
}

// addExtraDB adds database files outside root to c. Files inside root are
// already in the walk.
func addExtraDB(root string, files []string, seen map[[2]uint64]bool, c *Category) {
	for _, f := range files {
		// The folder resolved as root is (MeasureDataDir), so a file inside
		// root reached through a link (macOS /var is /private/var) is seen
		// as inside and counted once.
		f = filepath.Clean(f)
		f = filepath.Join(resolveRoot(filepath.Dir(f)), filepath.Base(f))
		if inside(root, f) {
			continue
		}
		fi, err := os.Lstat(f)
		if os.IsNotExist(err) {
			continue
		}
		var st *syscall.Stat_t
		if err == nil {
			st, _ = fi.Sys().(*syscall.Stat_t)
		}
		if st == nil {
			c.Unreadable++
			continue
		}
		if uint64(st.Nlink) > 1 {
			key := [2]uint64{uint64(st.Dev), uint64(st.Ino)}
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		c.Bytes += st.Blocks * 512
	}
}

// inside reports whether p is dir or below it (lexically).
func inside(dir, p string) bool {
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}

// MeasureClones sums the clone folders into one category: Key "clones", Count
// the number of folders after de-duplication (a folder listed twice, or
// inside another listed folder, is one), Bytes their total allocated size.
// A folder that no longer exists adds nothing and is not "unreadable".
// partial is true when ctx ended first.
func MeasureClones(ctx context.Context, dirs []string) (Category, bool) {
	dirs = dedupeDirs(dirs)
	c := Category{Key: "clones", Count: len(dirs)}
	seen := map[[2]uint64]bool{}
	for _, d := range dirs {
		if _, err := os.Lstat(d); os.IsNotExist(err) {
			continue
		}
		err := walkTree(ctx, resolveRoot(d), seen,
			func(rel string, isDir bool, blocks int64) { c.Bytes += blocks * 512 },
			func(rel string, kind skipKind) {
				if kind == skipMount {
					c.Mounts++
				} else {
					c.Unreadable++
				}
			})
		if err != nil {
			return c, true
		}
	}
	return c, false
}

// dedupeDirs cleans the paths, drops duplicates and any path inside another
// listed path, and returns the rest sorted.
func dedupeDirs(dirs []string) []string {
	uniq := map[string]bool{}
	for _, d := range dirs {
		if d == "" {
			continue
		}
		uniq[filepath.Clean(d)] = true
	}
	out := make([]string, 0, len(uniq))
	for d := range uniq {
		nested := false
		for e := range uniq {
			if e != d && inside(e, d) {
				nested = true
				break
			}
		}
		if !nested {
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out
}
