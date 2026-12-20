// Package memhome holds the Claude Code memory primitives CuliBox uses to move
// notes between a host and a boxed agent: project slug and root, a capped
// snapshot of host memory, the managed index block, and note copy.
package memhome

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ClaudeProjectSlug is Claude Code's project-dir name for p: every rune outside
// [A-Za-z0-9] becomes '-'.
func ClaudeProjectSlug(p string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, p)
}

// ClaudeProjectRoot is the directory whose slug Claude Code uses for
// auto-memory when it is started in cwd. Measured 2026-12-17, box image
// 631c1040f998, Claude Code 2.1.345: the main tree, a git worktree of it and a
// subdirectory all use the main tree's slug, and a symlinked spelling uses the
// resolved path. So: resolve symlinks, walk up to the first .git, and for a
// worktree (.git file) follow commondir back to the main tree. No .git: cwd.
func ClaudeProjectRoot(cwd string) string {
	start := filepath.Clean(cwd)
	if r, err := filepath.EvalSymlinks(start); err == nil {
		start = r
	}
	for dir := start; ; {
		fi, err := os.Lstat(filepath.Join(dir, ".git"))
		if err == nil {
			if fi.IsDir() {
				return dir
			}
			// The .git file may name the admin dir through a symlink (#462:
			// /var → /private/var on macOS); resolve it like start above, so
			// the worktree and its main tree get one slug. That Claude Code
			// resolves this case too is inferred (git hands it resolved
			// paths), not measured; the measurement above covers cwd only.
			// Only the result is resolved: resolving commondir before the
			// ".git" name check would drop a main tree whose .git is a link.
			root := gitfileRoot(dir)
			if r, err := filepath.EvalSymlinks(root); err == nil {
				root = r
			}
			return root
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return start
		}
		dir = parent
	}
}

// gitfileRoot resolves the .git file in dir: the main tree when it names a
// worktree admin dir whose commondir is a ".git", else dir itself.
func gitfileRoot(dir string) string {
	b, ok := readSmall(filepath.Join(dir, ".git"))
	if !ok {
		return dir
	}
	line, _, _ := strings.Cut(string(b), "\n")
	p, ok := strings.CutPrefix(strings.TrimSpace(line), "gitdir:")
	if !ok {
		return dir
	}
	p = strings.TrimSpace(p)
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	cd, ok := readSmall(filepath.Join(p, "commondir"))
	if !ok {
		return dir
	}
	common := strings.TrimSpace(string(cd))
	if !filepath.IsAbs(common) {
		common = filepath.Join(p, common)
	}
	common = filepath.Clean(common)
	if filepath.Base(common) != ".git" {
		return dir
	}
	return filepath.Dir(common)
}

const smallMax = 4 << 10

// readSmall reads a regular file of at most 4 KiB without following a symlink
// and without blocking on a FIFO. Anything else is ok=false.
func readSmall(p string) ([]byte, bool) {
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > smallMax {
		return nil, false
	}
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, false
	}
	b, err := io.ReadAll(io.LimitReader(f, smallMax+1))
	if err != nil || len(b) > smallMax {
		return nil, false
	}
	return b, true
}
