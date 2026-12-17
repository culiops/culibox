// Package memhome holds the Claude Code memory primitives CuliBox uses to move
// notes between a host and a boxed agent: project slug and root, a capped
// snapshot of host memory, the managed index block, and note copy.
package memhome

import (
	"os"
	"path/filepath"
	"strings"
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
			return gitfileRoot(dir)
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
	b, err := os.ReadFile(filepath.Join(dir, ".git"))
	if err != nil {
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
	cd, err := os.ReadFile(filepath.Join(p, "commondir"))
	if err != nil {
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
