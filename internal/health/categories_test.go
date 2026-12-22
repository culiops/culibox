package health

import "testing"

func TestCategoryOf(t *testing.T) {
	cases := []struct {
		name  string
		isDir bool
		want  string
	}{
		{"boxstate", true, "boxstate.other"},
		{"accounts", true, "accounts"},
		{"accounts.json", false, "accounts"},
		{"bundle", true, "bundle"},
		{"bundle.imports", false, "bundle"},
		{"store", true, "store"},
		{"audit.db", false, "databases"},
		{"audit.db-wal", false, "databases"},
		{"audit.db-shm", false, "databases"},
		{"analytics.db", false, "databases"},
		{"analytics.db-wal", false, "databases"},
		{"analytics.db-shm", false, "databases"},
		{"backups", true, "backups"},
		{"config.json.bak", false, "backups"},
		{"x.pre-upgrade", false, "backups"},
		{"accounts.json.pre-v2", false, "backups"},
		{"service.log", false, "logs"},
		{"service.log.1", false, "logs"},
		{"vm", true, "vm"},
		{"docker", true, "vm"},
		{"clone-bases", true, "clone"},
		{"clone-fetch", true, "clone"},
		{"handback", true, "clone"},
		{"config.json", false, "other"},
		{"something-new", true, "other"},
		{"vm", false, "other"},
		{"notes.bak", true, "other"},
	}
	for _, c := range cases {
		if got := categoryOf(c.name, c.isDir); got != c.want {
			t.Errorf("categoryOf(%q, dir=%v) = %q, want %q", c.name, c.isDir, got, c.want)
		}
	}
}

func TestBoxstateKey(t *testing.T) {
	cases := map[string]string{
		"ab-box-1a2b":    "boxstate.homes",
		".conversations": "boxstate.conversations",
		".kept":          "boxstate.kept",
		".lastused":      "boxstate.other",
		".boxout":        "boxstate.other",
		"anything":       "boxstate.other",
	}
	for in, want := range cases {
		if got := boxstateKey(in); got != want {
			t.Errorf("boxstateKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCategoryOfRelUsesTopLevelOnly(t *testing.T) {
	cases := []struct {
		rel   string
		isDir bool
		want  string
	}{
		{".", true, "other"},
		{"boxstate/ab-box-1/.claude/x", false, "boxstate.homes"},
		{"boxstate/.kept/y", false, "boxstate.kept"},
		{"boxstate", true, "boxstate.other"},
		{"store/old.bak", false, "store"},
		{"backups/a", false, "backups"},
		{"vm/disk.img", false, "vm"},
		{"docker", true, "vm"},
	}
	for _, c := range cases {
		if got := categoryOfRel(c.rel, c.isDir); got != c.want {
			t.Errorf("categoryOfRel(%q) = %q, want %q", c.rel, got, c.want)
		}
	}
}

func TestCategoryOfLibrary(t *testing.T) {
	for _, name := range []string{"library", "library-sessions", "tools"} {
		if got := categoryOf(name, true); got != "bundle" {
			t.Errorf("categoryOf(%q, dir) = %q, want bundle", name, got)
		}
		if got := categoryOfRel(name+"/versions/skill/x/files/SKILL.md", false); got != "bundle" {
			t.Errorf("categoryOfRel under %q = %q, want bundle", name, got)
		}
	}
	if got := categoryOf("library", false); got != "other" {
		t.Errorf("a file named library = %q, want other", got)
	}
}
