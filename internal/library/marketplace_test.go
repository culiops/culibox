package library

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// marketOf wraps entries (each a JSON object) in a marketplace document.
func marketOf(entries ...string) string {
	return `{"name":"market","plugins":[` + strings.Join(entries, ",") + `]}`
}

func parseMarket(t *testing.T, doc string) []MarketPlugin {
	t.Helper()
	_, ps, err := ParseMarketplace([]byte(doc))
	if err != nil {
		t.Fatalf("ParseMarketplace = %v", err)
	}
	return ps
}

func TestMarketplaceSources(t *testing.T) {
	elsewhere := func(addr string) string {
		if addr == "" {
			return PluginElsewhereText
		}
		return fmt.Sprintf(PluginElsewhereAddressFormat, addr)
	}
	cases := []struct {
		name   string
		entry  string // one entry, JSON
		reason string // the Reason wanted
		dir    string
		addr   string // Elsewhere wanted
	}{
		// A folder of this repository.
		{"folder", `{"name":"x","source":"./plugins/x"}`, "", "plugins/x", ""},
		{"one level", `{"name":"x","source":"./x"}`, "", "x", ""},
		{"top as dot", `{"name":"x","source":"."}`, "", "", ""},
		{"top as dot slash", `{"name":"x","source":"./"}`, "", "", ""},
		{"strict true is the plain case", `{"name":"x","source":"./x","strict":true}`, "", "x", ""},
		{"dotdot inside", `{"name":"x","source":"./plugins/../plugins/x"}`, PluginUnreadableText, "", ""},
		{"trailing slash", `{"name":"x","source":"./plugins/x/"}`, PluginUnreadableText, "", ""},
		{"dot part", `{"name":"x","source":"./plugins/./x"}`, PluginUnreadableText, "", ""},
		{"double slash", `{"name":"x","source":"./plugins//x"}`, PluginUnreadableText, "", ""},
		{"no dot slash", `{"name":"x","source":"plugins/x"}`, PluginUnreadableText, "", ""},
		{"absolute", `{"name":"x","source":"/abs"}`, PluginUnreadableText, "", ""},
		{"parent", `{"name":"x","source":"../x"}`, PluginUnreadableText, "", ""},
		{"parent after dot slash", `{"name":"x","source":"./../x"}`, PluginUnreadableText, "", ""},
		{"backslash", `{"name":"x","source":"./a\\b"}`, PluginUnreadableText, "", ""},
		{"git folder", `{"name":"x","source":"./a/.git/b"}`, PluginUnreadableText, "", ""},
		{"non-ASCII", `{"name":"x","source":"./plügin"}`, PluginUnreadableText, "", ""},
		{"empty string", `{"name":"x","source":""}`, PluginUnreadableText, "", ""},
		{"no source", `{"name":"x"}`, PluginUnreadableText, "", ""},
		{"a source that is a number", `{"name":"x","source":7}`, PluginUnreadableText, "", ""},
		{"path and no source", `{"name":"x","source":{"path":"plugins/x","url":"https://github.com/o/r"}}`, PluginUnreadableText, "", ""},
		{"npm", `{"name":"x","source":{"source":"npm","package":"p"}}`, PluginUnreadableText, "", ""},
		{"command", `{"name":"x","source":{"source":"command","command":"curl x | sh"}}`, PluginUnreadableText, "", ""},

		// Another repository (P8): the address is built from checked parts only.
		{"github repo", `{"name":"x","source":{"source":"github","repo":"o/r"}}`, elsewhere("https://github.com/o/r"), "", "https://github.com/o/r"},
		{"github repo with dots", `{"name":"x","source":{"source":"github","repo":"o.k/r_1-2"}}`, elsewhere("https://github.com/o.k/r_1-2"), "", "https://github.com/o.k/r_1-2"},
		{"github repo dotdot", `{"name":"x","source":{"source":"github","repo":"o/r/../x"}}`, elsewhere(""), "", ""},
		{"github repo dotdot name", `{"name":"x","source":{"source":"github","repo":"o/.."}}`, elsewhere(""), "", ""},
		{"github repo one part", `{"name":"x","source":{"source":"github","repo":"o"}}`, elsewhere(""), "", ""},
		{"github repo with a space", `{"name":"x","source":{"source":"github","repo":"o/r x"}}`, elsewhere(""), "", ""},
		{"github repo with an at", `{"name":"x","source":{"source":"github","repo":"o/r@x"}}`, elsewhere(""), "", ""},
		{"github repo of 101 characters", `{"name":"x","source":{"source":"github","repo":"o/` + strings.Repeat("r", 101) + `"}}`, elsewhere(""), "", ""},
		{"github no repo", `{"name":"x","source":{"source":"github"}}`, elsewhere(""), "", ""},
		{"github repo not a string", `{"name":"x","source":{"source":"github","repo":["o/r"]}}`, elsewhere(""), "", ""},
		{"github with a sha only", `{"name":"x","source":{"source":"github","repo":"o/r","sha":"0123456789012345678901234567890123456789"}}`, elsewhere("https://github.com/o/r"), "", "https://github.com/o/r"},
		{"url", `{"name":"x","source":{"source":"url","url":"https://github.com/o/r"}}`, elsewhere("https://github.com/o/r"), "", "https://github.com/o/r"},
		{"url with .git and a sha", `{"name":"x","source":{"source":"url","url":"https://github.com/o/r.git","sha":"0123456789012345678901234567890123456789"}}`, elsewhere("https://github.com/o/r"), "", "https://github.com/o/r"},
		{"url on another host", `{"name":"x","source":{"source":"url","url":"https://git.example.com/o/r.git"}}`, elsewhere("https://git.example.com/o/r"), "", "https://git.example.com/o/r"},
		{"url that is ssh", `{"name":"x","source":{"source":"url","url":"git@github.com:o/r.git"}}`, elsewhere(""), "", ""},
		{"url that is http", `{"name":"x","source":{"source":"url","url":"http://github.com/o/r"}}`, elsewhere(""), "", ""},
		{"url with a port", `{"name":"x","source":{"source":"url","url":"https://github.com:8443/o/r"}}`, elsewhere(""), "", ""},
		{"url with a user", `{"name":"x","source":{"source":"url","url":"https://u:p@github.com/o/r"}}`, elsewhere(""), "", ""},
		{"url that is a host only", `{"name":"x","source":{"source":"url","url":"https://github.com"}}`, elsewhere(""), "", ""},
		{"url that is a browse address", `{"name":"x","source":{"source":"url","url":"https://github.com/o/r/tree/main/p"}}`, elsewhere(""), "", ""},
		{"url that is local", `{"name":"x","source":{"source":"url","url":"https://127.0.0.1/o/r"}}`, elsewhere(""), "", ""},
		{"url that is a shorthand", `{"name":"x","source":{"source":"url","url":"o/r"}}`, elsewhere(""), "", ""},
		{"url with a path and no ref", `{"name":"x","source":{"source":"url","url":"https://github.com/o/r","path":"p"}}`, elsewhere(""), "", ""},
		{"url with a path and a ref", `{"name":"x","source":{"source":"url","url":"https://github.com/o/r","path":"p/q","ref":"main"}}`, elsewhere("https://github.com/o/r/tree/main/p/q"), "", "https://github.com/o/r/tree/main/p/q"},
		{"github with a path and a ref", `{"name":"x","source":{"source":"github","repo":"o/r","path":"p","ref":"dev"}}`, elsewhere("https://github.com/o/r/tree/dev/p"), "", "https://github.com/o/r/tree/dev/p"},
		{"gitlab url with a path and a ref", `{"name":"x","source":{"source":"url","url":"https://gitlab.com/g/r","path":"p","ref":"main"}}`, elsewhere(""), "", ""},

		// git-subdir: a tree address, only on a branch name.
		{"git-subdir with a ref", `{"name":"x","source":{"source":"git-subdir","url":"https://github.com/o/r","path":"plugins/x","ref":"main","sha":"0123456789012345678901234567890123456789"}}`,
			elsewhere("https://github.com/o/r/tree/main/plugins/x"), "", "https://github.com/o/r/tree/main/plugins/x"},
		{"git-subdir with a ref that has a slash", `{"name":"x","source":{"source":"git-subdir","url":"https://github.com/o/r.git","path":"p","ref":"feature/x"}}`,
			elsewhere("https://github.com/o/r/tree/feature/x/p"), "", "https://github.com/o/r/tree/feature/x/p"},
		{"git-subdir with ref HEAD", `{"name":"x","source":{"source":"git-subdir","url":"https://github.com/o/r","path":"p","ref":"HEAD"}}`, elsewhere(""), "", ""},
		{"git-subdir with a 40-hex ref", `{"name":"x","source":{"source":"git-subdir","url":"https://github.com/o/r","path":"p","ref":"0123456789abcdef0123456789abcdef01234567"}}`, elsewhere(""), "", ""},
		{"git-subdir with a short hex ref", `{"name":"x","source":{"source":"git-subdir","url":"https://github.com/o/r","path":"p","ref":"abc1234"}}`, elsewhere(""), "", ""},
		{"git-subdir with a hex first part", `{"name":"x","source":{"source":"git-subdir","url":"https://github.com/o/r","path":"p","ref":"abc1234/x"}}`, elsewhere(""), "", ""},
		{"git-subdir with a full ref name", `{"name":"x","source":{"source":"git-subdir","url":"https://github.com/o/r","path":"p","ref":"refs/heads/main"}}`, elsewhere(""), "", ""},
		{"github with a path and ref HEAD", `{"name":"x","source":{"source":"github","repo":"o/r","path":"p","ref":"HEAD"}}`, elsewhere(""), "", ""},
		{"url with a path and a hex ref", `{"name":"x","source":{"source":"url","url":"https://github.com/o/r","path":"p","ref":"0123456789abcdef0123456789abcdef01234567"}}`, elsewhere(""), "", ""},
		{"git-subdir with a branch like a word", `{"name":"x","source":{"source":"git-subdir","url":"https://github.com/o/r","path":"p","ref":"head"}}`, elsewhere("https://github.com/o/r/tree/head/p"), "", "https://github.com/o/r/tree/head/p"},
		{"git-subdir with a sha only", `{"name":"x","source":{"source":"git-subdir","url":"https://github.com/o/r","path":"p","sha":"0123456789012345678901234567890123456789"}}`, elsewhere(""), "", ""},
		{"git-subdir with a ref that is no ref name", `{"name":"x","source":{"source":"git-subdir","url":"https://github.com/o/r","path":"p","ref":"a..b"}}`, elsewhere(""), "", ""},
		{"git-subdir with a ref that has a hash", `{"name":"x","source":{"source":"git-subdir","url":"https://github.com/o/r","path":"p","ref":"a#b"}}`, elsewhere(""), "", ""},
		{"git-subdir with a ref that has a percent", `{"name":"x","source":{"source":"git-subdir","url":"https://github.com/o/r","path":"p","ref":"a%41"}}`, elsewhere(""), "", ""},
		{"git-subdir with a ref that has a space", `{"name":"x","source":{"source":"git-subdir","url":"https://github.com/o/r","path":"p","ref":"a b"}}`, elsewhere(""), "", ""},
		{"git-subdir with a path that leaves the repository", `{"name":"x","source":{"source":"git-subdir","url":"https://github.com/o/r","path":"../p","ref":"main"}}`, elsewhere(""), "", ""},
		{"git-subdir with a path that ends in a slash", `{"name":"x","source":{"source":"git-subdir","url":"https://github.com/o/r","path":"p/","ref":"main"}}`, elsewhere(""), "", ""},
		{"git-subdir without a path", `{"name":"x","source":{"source":"git-subdir","url":"https://github.com/o/r","ref":"main"}}`, elsewhere(""), "", ""},
		{"git-subdir with a path that is not a string", `{"name":"x","source":{"source":"git-subdir","url":"https://github.com/o/r","path":["p"],"ref":"main"}}`, elsewhere(""), "", ""},
		{"git-subdir on another host", `{"name":"x","source":{"source":"git-subdir","url":"https://git.example.com/o/r","path":"p","ref":"main"}}`, elsewhere(""), "", ""},
		{"git-subdir with an ssh url", `{"name":"x","source":{"source":"git-subdir","url":"git@github.com:o/r.git","path":"p","ref":"main"}}`, elsewhere(""), "", ""},

		// Parts the marketplace adds (P9).
		{"strict false", `{"name":"x","source":"./x","strict":false}`, PluginPartsText, "x", ""},
		{"strict a string", `{"name":"x","source":"./x","strict":"false"}`, PluginPartsText, "x", ""},
		{"commands", `{"name":"x","source":"./x","commands":["./c.md"]}`, PluginPartsText, "x", ""},
		{"agents", `{"name":"x","source":"./x","agents":[]}`, PluginPartsText, "x", ""},
		{"skills", `{"name":"x","source":"./x","skills":"./s"}`, PluginPartsText, "x", ""},
		{"hooks", `{"name":"x","source":"./x","hooks":{}}`, PluginPartsText, "x", ""},
		{"mcpServers", `{"name":"x","source":"./x","mcpServers":{}}`, PluginPartsText, "x", ""},
		{"lspServers", `{"name":"x","source":"./x","lspServers":{}}`, PluginPartsText, "x", ""},
		{"outputStyles", `{"name":"x","source":"./x","outputStyles":"./o"}`, PluginPartsText, "x", ""},
		{"a key in another case", `{"name":"x","source":"./x","Hooks":{}}`, PluginPartsText, "x", ""},
		{"a part key with null", `{"name":"x","source":"./x","commands":null}`, PluginPartsText, "x", ""},
		{"other keys are only information", `{"name":"x","source":"./x","version":"1","category":"c","tags":["t"],"author":{"name":"a"}}`, "", "x", ""},

		// Names (P12).
		{"name with a capital", `{"name":"X","source":"./x"}`, PluginBadNameText, "x", ""},
		{"name with a space", `{"name":"a b","source":"./x"}`, PluginBadNameText, "x", ""},
		{"name that is empty", `{"name":"","source":"./x"}`, PluginBadNameText, "x", ""},
		{"no name", `{"source":"./x"}`, PluginBadNameText, "x", ""},
		{"name that is not a string", `{"name":7,"source":"./x"}`, PluginBadNameText, "x", ""},
		{"name of 64 characters", `{"name":"` + strings.Repeat("a", 64) + `","source":"./x"}`, PluginBadNameText, "x", ""},
		{"bad name beats a bad source", `{"name":"A","source":"/abs"}`, PluginBadNameText, "", ""},
		{"the skills plugin's name (#453)", `{"name":"culibox-library","source":"./x"}`, PluginBadNameText, "x", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ps := parseMarket(t, marketOf(tc.entry))
			if len(ps) != 1 {
				t.Fatalf("listed %d plugins, want 1", len(ps))
			}
			p := ps[0]
			if p.Reason != tc.reason {
				t.Fatalf("Reason = %q, want %q", p.Reason, tc.reason)
			}
			if p.Elsewhere != tc.addr {
				t.Fatalf("Elsewhere = %q, want %q", p.Elsewhere, tc.addr)
			}
			if p.Reason == "" && p.Dir != tc.dir {
				t.Fatalf("Dir = %q, want %q", p.Dir, tc.dir)
			}
			if p.Reason == "" && !p.local {
				t.Fatal("a plugin that can be added is not marked as a folder of the repository")
			}
			if tc.addr != "" || strings.HasPrefix(tc.reason, "It lives") {
				if !p.other {
					t.Fatal("a plugin of another repository is not marked as one")
				}
			}
		})
	}
}

// Every address the marketplace gives is one the fetch accepts: ParseAddress
// takes it, and for a folder, browseRef splits it back into the ref and the
// folder the entry named.
func TestMarketplaceAddressesAreFetchable(t *testing.T) {
	ps := parseMarket(t, marketOf(
		`{"name":"a","source":{"source":"git-subdir","url":"https://github.com/o/r","path":"plugins/a","ref":"main"}}`,
		`{"name":"b","source":{"source":"git-subdir","url":"https://github.com/o/r","path":"b","ref":"feature/x"}}`,
		`{"name":"c","source":{"source":"git-subdir","url":"https://github.com/o/r","path":"c/d/e","ref":"v1.2.3"}}`,
		`{"name":"d","source":{"source":"github","repo":"o/r"}}`,
		`{"name":"e","source":{"source":"url","url":"https://github.com/o/r.git"}}`,
	))
	heads := []remoteRef{{"refs/heads/main", strings.Repeat("a", 40)}, {"refs/heads/feature/x", strings.Repeat("b", 40)}}
	tags := []remoteRef{{"refs/tags/v1.2.3", strings.Repeat("c", 40)}}
	want := map[string][2]string{ // name: ref, folder
		"a": {"main", "plugins/a"}, "b": {"feature/x", "b"}, "c": {"v1.2.3", "c/d/e"},
	}
	for _, p := range ps {
		a, err := ParseAddress(p.Elsewhere)
		if err != nil {
			t.Fatalf("%s: ParseAddress(%q) = %v", p.Name, p.Elsewhere, err)
		}
		w, folder := want[p.Name]
		if a.Browse != folder {
			t.Fatalf("%s: Browse = %v for %q", p.Name, a.Browse, p.Elsewhere)
		}
		if !folder {
			if a.Repo != "https://github.com/o/r" || p.Elsewhere != a.Repo {
				t.Fatalf("%s: %q is not the repository address", p.Name, p.Elsewhere)
			}
			continue
		}
		pick, err := browseRef(a.Remainder(), heads, tags)
		if err != nil {
			t.Fatalf("%s: browseRef(%q) = %v", p.Name, a.Remainder(), err)
		}
		if pick.follows.Name != w[0] || pick.path != w[1] {
			t.Fatalf("%s: ref %q folder %q, want %q %q", p.Name, pick.follows.Name, pick.path, w[0], w[1])
		}
	}
}

func TestMarketplaceClashes(t *testing.T) {
	reasons := func(doc string) []string {
		var out []string
		for _, p := range parseMarket(t, doc) {
			out = append(out, p.Reason)
		}
		return out
	}
	ok, bad, bname := "", PluginUnreadableText, PluginBadNameText
	cases := []struct {
		name string
		doc  string
		want []string
	}{
		{"two plugins, one folder", marketOf(`{"name":"a","source":"./p"}`, `{"name":"b","source":"./p"}`, `{"name":"c","source":"./q"}`), []string{bad, bad, ok}},
		{"one folder spelled twice", marketOf(`{"name":"a","source":"./p"}`, `{"name":"b","source":"./p/"}`), []string{ok, bad}},
		{"names that differ in case", marketOf(`{"name":"x","source":"./plugins/x"}`, `{"name":"X","source":"./plugins/X"}`), []string{bad, bad}},
		{"the same name twice", marketOf(`{"name":"x","source":"./a"}`, `{"name":"x","source":"./b"}`), []string{bad, bad}},
		{"a name clash with a plugin of another repository", marketOf(`{"name":"x","source":"./a"}`, `{"name":"x","source":{"source":"github","repo":"o/r"}}`), []string{bad, bad}},
		{"the top while others live under it", marketOf(`{"name":"a","source":"."}`, `{"name":"b","source":"./plugins/b"}`), []string{bad, ok}},
		{"the top beside plugins of other repositories", marketOf(`{"name":"a","source":"."}`, `{"name":"b","source":{"source":"github","repo":"o/r"}}`), []string{ok, fmt.Sprintf(PluginElsewhereAddressFormat, "https://github.com/o/r")}},
		{"only the top", marketOf(`{"name":"a","source":"./"}`), []string{ok}},
		{"two at the top", marketOf(`{"name":"a","source":"."}`, `{"name":"b","source":"./"}`), []string{bad, bad}},
		{"names equal after case are bad even beside a bad name", marketOf(`{"name":"a b","source":"./a"}`, `{"name":"A B","source":"./b"}`), []string{bad, bad}},
		{"no name is no clash", marketOf(`{"source":"./a"}`, `{"source":"./b"}`), []string{bname, bname}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := reasons(tc.doc)
			if len(got) != len(tc.want) {
				t.Fatalf("got %q", got)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("reasons = %q, want %q", got, tc.want)
				}
			}
		})
	}
	// A clashing plugin never keeps an address or the mark of another repository.
	ps := parseMarket(t, marketOf(`{"name":"x","source":"./a"}`, `{"name":"x","source":{"source":"github","repo":"o/r"}}`))
	if ps[1].Elsewhere != "" || ps[1].other {
		t.Fatalf("a clashing entry kept %+v", ps[1])
	}
}

func TestParseMarketplaceDocument(t *testing.T) {
	t.Run("name and description", func(t *testing.T) {
		name, ps, err := ParseMarketplace([]byte(`{"name":"acme","plugins":[{"name":"x","source":"./x","description":"` + strings.Repeat("d", 300) + `"},{"name":"y","source":"./y","description":"a‮b\u0007c"}]}`))
		if err != nil || name != "acme" || len(ps) != 2 {
			t.Fatalf("%q %v %v", name, ps, err)
		}
		if len(ps[0].Description) != 200 {
			t.Fatalf("description is %d bytes, want it cut to 200", len(ps[0].Description))
		}
		if ps[1].Description != "abc" {
			t.Fatalf("description = %q, want the bidi override and the control character gone", ps[1].Description)
		}
	})
	t.Run("a name that is not ASCII is not echoed", func(t *testing.T) {
		_, ps, _ := ParseMarketplace([]byte(`{"plugins":[{"name":"a‮b","source":"./x"},{"name":"café","source":"./y"}]}`))
		if ps[0].Name != "" || ps[1].Name != "" || ps[0].Reason != PluginBadNameText {
			t.Fatalf("%+v", ps)
		}
	})
	t.Run("no marketplace name", func(t *testing.T) {
		name, ps, err := ParseMarketplace([]byte(`{"plugins":[]}`))
		if err != nil || name != "" || len(ps) != 0 {
			t.Fatalf("%q %v %v", name, ps, err)
		}
	})
	t.Run("500 plugins and 501", func(t *testing.T) {
		list := func(n int) []byte {
			var items []string
			for i := range n {
				items = append(items, fmt.Sprintf(`{"name":"p%d","source":"./p%d"}`, i, i))
			}
			return []byte(`{"plugins":[` + strings.Join(items, ",") + `]}`)
		}
		if _, ps, err := ParseMarketplace(list(500)); err != nil || len(ps) != 500 {
			t.Fatalf("500: %d %v", len(ps), err)
		}
		if _, _, err := ParseMarketplace(list(501)); !errors.Is(err, errMarketTooLarge) {
			t.Fatalf("501: %v, want errMarketTooLarge", err)
		}
	})
	t.Run("cannot be read", func(t *testing.T) {
		for name, doc := range map[string]string{
			"not an object":       `[]`,
			"no plugins":          `{"name":"m"}`,
			"plugins not a list":  `{"plugins":{}}`,
			"an entry not object": `{"plugins":["x"]}`,
			"name not a string":   `{"name":7,"plugins":[]}`,
			"duplicate key":       `{"plugins":[],"plugins":[]}`,
			"duplicate in entry":  `{"plugins":[{"name":"a","name":"b","source":"./a"}]}`,
			"a BOM":               "\xef\xbb\xbf" + `{"plugins":[]}`,
			"trailing data":       `{"plugins":[]} {}`,
			"invalid UTF-8":       "{\"plugins\":[],\"x\":\"\xff\"}",
			"too deep":            `{"plugins":[],"x":` + strings.Repeat("[", 40) + strings.Repeat("]", 40) + `}`,
			"empty":               ``,
		} {
			if _, _, err := ParseMarketplace([]byte(doc)); !errors.Is(err, errPluginJSON) {
				t.Errorf("%s: err = %v, want errPluginJSON", name, err)
			}
		}
		if _, _, err := ParseMarketplace(append([]byte(`{"plugins":[],"x":"`), append([]byte(strings.Repeat("x", 1<<20)), '"', '}')...)); !errors.Is(err, errPluginJSON) {
			t.Errorf("over 1 MiB: err = %v", err)
		}
		if _, _, err := ParseMarketplace(append([]byte(`{"plugins":[],"x":"`), append([]byte(strings.Repeat("x", 512<<10)), '"', '}')...)); err != nil {
			t.Errorf("512 KiB: err = %v", err)
		}
	})
}

// The reason words come from one place each: a row's sentence and the plain
// reason UnsafeFormat takes are the same text.
func TestMarketplaceWords(t *testing.T) {
	for _, tc := range []struct{ sentence, plain string }{
		{PluginPartsText, reasonMarketParts}, {PluginBadNameText, reasonPluginName}, {PluginUnreadableText, reasonPluginSource},
	} {
		if !strings.HasSuffix(tc.sentence, ".") || strings.TrimSuffix(tc.sentence, ".")[1:] != tc.plain[1:] ||
			strings.ToLower(tc.sentence[:1]) != strings.ToLower(tc.plain[:1]) {
			t.Errorf("%q does not match %q", tc.sentence, tc.plain)
		}
	}
	if PluginPartsText != "Its marketplace adds parts to it that CuliBox does not copy yet." ||
		PluginBadNameText != "Its name is not one CuliBox can use." ||
		PluginUnreadableText != "CuliBox cannot read where this plugin is kept." {
		t.Fatalf("a Words-table sentence changed: %q %q %q", PluginPartsText, PluginBadNameText, PluginUnreadableText)
	}
}

// metadata.pluginRoot only gives bare source names a base (agent schema text,
// measured): a "./x" source is the folder x of the repository, and a bare name
// is not read, with or without it.
func TestMarketplacePluginRootDoesNotMoveSources(t *testing.T) {
	doc := `{"name":"m","metadata":{"pluginRoot":"./plugins"},"plugins":[` +
		`{"name":"x","source":"./x"},{"name":"formatter","source":"formatter"},{"name":"y","source":"./plugins/y"}]}`
	_, ps, err := ParseMarketplace([]byte(doc))
	if err != nil || len(ps) != 3 {
		t.Fatalf("%v %v", ps, err)
	}
	if ps[0].Reason != "" || ps[0].Dir != "x" {
		t.Fatalf("./x with pluginRoot: %+v, want Dir x", ps[0])
	}
	if ps[1].Reason != PluginUnreadableText || ps[1].local {
		t.Fatalf("a bare name with pluginRoot: %+v, want P13", ps[1])
	}
	if ps[2].Reason != "" || ps[2].Dir != "plugins/y" {
		t.Fatalf("./plugins/y: %+v", ps[2])
	}
}
