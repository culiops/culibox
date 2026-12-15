package bundle

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// pluginTree writes a host plugins/ dir the way Claude Code leaves it: the four
// entries a box needs, plus the ones it must never see.
func pluginTree(t *testing.T, src string) {
	t.Helper()
	pdir := filepath.Join(src, "plugins")
	for _, d := range []string{"cache/official/demo/1.0.0", "marketplaces/official", "data/demo-official", "store"} {
		if err := os.MkdirAll(filepath.Join(pdir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"installed_plugins.json", "known_marketplaces.json", "plugin-catalog-cache.json", "plugin-directory-cache-v2.json"} {
		if err := os.WriteFile(filepath.Join(pdir, f), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func settingsOf(t *testing.T, b *Built) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(b.Dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func sourceWithEnabledPlugins(t *testing.T) string {
	t.Helper()
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "settings.json"),
		[]byte(`{"model":"opus","enabledPlugins":{"superpowers@official":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return src
}

// Measured 2026-10-19: enabledPlugins WITHOUT the plugin mounts makes the box
// git-clone the official marketplace and install unpinned plugins from GitHub.
// A bundle mounts no plugin set (Library slice 2), so the key never reaches a
// box, whatever the host's set is, and the set never moves the bundle hash:
// whole, broken, refused for a credential, or fixed again.
func TestHostPluginSetNeverReachesTheBundle(t *testing.T) {
	src := sourceWithEnabledPlugins(t)
	pluginTree(t, src)
	mk := func() *Built {
		m, err := New(Options{Source: src, Root: rootFor(t, src), MCPFile: src + "/../.claude.json", Prober: fakeProber{}})
		if err != nil {
			t.Fatal(err)
		}
		b, err := m.Ensure()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	check := func(state string, b *Built, want string) {
		t.Helper()
		s := settingsOf(t, b)
		if _, ok := s["enabledPlugins"]; ok {
			t.Errorf("%s: enabledPlugins reached the bundle: %v", state, s)
		}
		if s["model"] != "opus" {
			t.Errorf("%s: only enabledPlugins is stripped; the rest of the settings stay: %v", state, s)
		}
		for _, d := range b.Lock.Dropped {
			if d.Name == "enabledPlugins" || d.Kind == "plugins" {
				t.Errorf("%s: no drop row for the host's plugins: %+v", state, d)
			}
		}
		if want != "" && b.Hash != want {
			t.Errorf("%s: the host plugin set moved the bundle hash: %s -> %s", state, want, b.Hash)
		}
	}
	whole := mk()
	check("whole", whole, "")
	if err := os.RemoveAll(filepath.Join(src, "plugins", "marketplaces")); err != nil {
		t.Fatal(err)
	}
	check("broken", mk(), whole.Hash)
	if err := os.MkdirAll(filepath.Join(src, "plugins", "marketplaces", "official"), 0o700); err != nil {
		t.Fatal(err)
	}
	check("fixed", mk(), whole.Hash)
	writePluginFile(t, src, "known_marketplaces.json", `{"m":{"url":"https://tok@github.com/o/r"}}`)
	check("credentialed", mk(), whole.Hash)
}

// writePluginFile writes under src/plugins, creating parents.
func writePluginFile(t *testing.T, src, rel, content string) {
	t.Helper()
	p := filepath.Join(src, "plugins", rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The rule, stated exactly, for a URL in a json file: ANY non-empty userinfo is
// a credential for every scheme, except ssh and git+ssh with no password (there
// git@ is just the account name). scp-style git@github.com:o/r.git has no
// scheme, so it is never userinfo. An @ after the first / ? or # is not userinfo.
func TestHasURLCredentialsRule(t *testing.T) {
	for _, c := range []struct {
		in   string
		want bool
	}{
		{"url = https://tok@github.com/o/r", true},
		{"url = http://tok@github.com/o/r", true},
		{"url = HTTPS://user:pw@github.com/o/r.git", true},
		{`{"url":"https://tok@github.com/o/r"}`, true},
		{"git+https://tok@h/o/r", true},
		{"ftp://u@h/o/r", true},
		{"git://u@h/o/r", true},
		{"ssh://git:pw@host/o/r", true},
		{"git+ssh://git:pw@host/o/r", true},
		{"ssh://git@host/o/r", false},
		{"git+ssh://git@host/o/r", false},
		{"git@github.com:o/r.git", false},
		{"https://github.com/o/r", false},
		{"https://github.com/o/r?e=a@b", false},
		{"https://github.com/o/r#a@b", false},
		{"https://github.com/o/blob/x@y", false},
		{"https://@github.com/o/r", false},
	} {
		if got := hasURLCredentials([]byte(c.in)); got != c.want {
			t.Errorf("hasURLCredentials(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

// jsonHasURLCredentials is the R7 rule a copied plugin's .json files and its
// marketplace row are held to: a credentialed url in the raw bytes, in a
// decoded string (json escapes), in an object key or in either of two
// duplicate keys is found, and a file that is not valid json cannot be
// vouched for. (These documents were the plugin snapshot's credential tests
// before the trim; the rule they pin is still the copy's.)
func TestJSONHasURLCredentialsRefuses(t *testing.T) {
	for _, c := range []struct{ name, doc string }{
		{"https", `{"m":{"source":{"url":"https://tok@github.com/o/private-marketplace"}}}`},
		{"git+https", `{"m":{"source":{"url":"git+https://tok@h/r"}}}`},
		{"ftp", `{"m":{"source":{"url":"ftp://u@h/r"}}}`},
		{"escaped slashes", `{"m":{"url":"https:\/\/tok@host/r"}}`},
		{"unicode escaped slashes", `{"m":{"url":"https:\u002f\u002ftok@host/r"}}`},
		{"unicode escaped scheme", `{"m":{"url":"\u0068ttps://tok@host/r"}}`},
		{"unicode escaped at", `{"m":{"url":"https://tok\u0040host/r"}}`},
		{"url as an object key", `{"https://tok@host/r":true}`},
		{"nested in an array", `{"a":[{"b":["x","git+https://u:p@h/r"]}]}`},
		{"not valid json", `{"m":{"url":"https://github.com/o/r"`},
		{"not json at all", `https://github.com/o/r`},
		{"credential first", `{"m":{"url":"https://tok@host/r","url":"https://host/r"}}`},
		{"credential last", `{"m":{"url":"https://host/r","url":"https://tok@host/r"}}`},
		{"escaped credential first", `{"m":{"url":"https:\/\/tok@host/r","url":"https://host/r"}}`},
		{"top-level duplicate", `{"u":"https://tok@h/r","u":"https://h/r"}`},
	} {
		if !jsonHasURLCredentials([]byte(c.doc)) {
			t.Errorf("%s: %s not refused", c.name, c.doc)
		}
	}
}

// Credential-free urls, escaped or not, pass.
func TestJSONHasURLCredentialsAllows(t *testing.T) {
	for _, url := range []string{"git@github.com:o/r.git", "https://github.com/o/r", "ssh://git@github.com/o/r"} {
		if doc := `{"m":{"source":{"url":"` + url + `"}}}`; jsonHasURLCredentials([]byte(doc)) {
			t.Errorf("%s refused", doc)
		}
	}
	if doc := `{"m":{"url":"https:\/\/github.com\/o\/r","ssh":"ssh://git\u0040h/o/r","n":3,"b":null}}`; jsonHasURLCredentials([]byte(doc)) {
		t.Errorf("%s refused", doc)
	}
}

// linkStaysInEntry (the plugin copy's rule for a link, through
// LinkStaysInEntry): a link is kept only when it is relative, every step of
// it resolved lexically from the link's folder stays inside its own entry
// (rel's first element), and no step before the last is itself a link. (The
// link table of the plugin snapshot's symlink test, checked on the rule.)
func TestLinkStaysInEntry(t *testing.T) {
	src := t.TempDir()
	pluginTree(t, src)
	outside := t.TempDir()
	writePluginFile(t, src, "cache/official/demo/1.0.0/CLAUDE.md", "# plugin")
	writePluginFile(t, src, "cache/official/demo/1.0.0/sub/x.txt", "x")
	writePluginFile(t, src, "marketplaces/official/m.txt", "m")
	links := []struct {
		rel, target string
		stays       bool
	}{
		{"official/link", outside, false},                                    // absolute, to a secret
		{"abs", "/home/user/.claude/plugins/cache/x", false},                 // absolute
		{"official/demo/1.0.0/AGENTS.md", "CLAUDE.md", true},                 // the real tree's one link
		{"official/demo/1.0.0/up", "../../demo/1.0.0/sub/x.txt", true},       // relative, in entry
		{"official/demo/1.0.0/hop", "../../..", true},                        // resolves to cache/ itself
		{"official/demo/1.0.0/escape", "../../../../plugins/cache", false},   // climbs out of cache
		{"official/other-entry", "../../marketplaces/official/m.txt", false}, // into another entry
		{"official/demo/1.0.0/toroot", "../../../..", false},                 // the plugins dir itself
		{"official/demo/1.0.0/chained", "hop/../../x", false},                // lexically in cache; via hop it climbs out
	}
	for _, l := range links {
		if err := os.Symlink(l.target, filepath.Join(src, "plugins", "cache", l.rel)); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(filepath.Join(src, "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, l := range links {
		if got := LinkStaysInEntry(root, "cache/"+l.rel, l.target); got != l.stays {
			t.Errorf("%s -> %q: stays = %v, want %v", l.rel, l.target, got, l.stays)
		}
	}
	if LinkStaysInEntry(root, "cache/official/none", "") {
		t.Error("an empty target stays")
	}
}
