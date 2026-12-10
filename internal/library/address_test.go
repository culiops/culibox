package library

import (
	"errors"
	"strings"
	"testing"
)

func refusal(t *testing.T, err error) *Refusal {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) {
		t.Fatalf("err = %v (%T), want a *Refusal", err, err)
	}
	return r
}

func TestParseAddressRefusesSecrets(t *testing.T) {
	cases := []struct{ name, addr, secret string }{
		{"user and password", "https://zzuser:zzpass@github.com/o/r", "zzpass"},
		{"user only", "https://zzuser@github.com/o/r", "zzuser"},
		{"token query", "https://github.com/o/r?token=zzabc", "zzabc"},
		{"api_key query", "https://mcp.x.com/mcp?api_key=zz1", "zz1"},
		{"token shaped segment", "https://mcp.x.com/ghp_" + strings.Repeat("a1", 18), "ghp_"},
		{"token in fragment", "https://mcp.x.com/#access_token=zza", "zza"},
		{"encoded token shape", "https://mcp.x.com/ghp%5F" + strings.Repeat("a1", 18), "a1a1a1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ParseAddress(c.addr)
			r := refusal(t, err)
			if r.Code != "secret_in_address" {
				t.Errorf("code = %q, want secret_in_address", r.Code)
			}
			if r.Text != SecretInAddressText {
				t.Errorf("text = %q, want %q", r.Text, SecretInAddressText)
			}
			if strings.Contains(r.Text, c.secret) || strings.Contains(r.Error(), c.secret) {
				t.Errorf("text %q carries the secret %q", r.Text, c.secret)
			}
		})
	}
	if SecretInAddressText != "This address carries a password or a token. Remove it and try again." {
		t.Errorf("[Q4] text changed: %q", SecretInAddressText)
	}
}

func TestParseAddressReach(t *testing.T) {
	cases := []struct{ name, addr, text string }{
		{"http", "http://example.com/", "uses http; a box connects over https only"},
		{"port", "https://example.com:8443/x", "example.com uses port 8443; a box connects on port 443 only"},
		{"ip literal", "https://10.0.0.1/", "10.0.0.1 is a local or IP address; a box cannot reach it"},
		{"localhost", "https://localhost/", "localhost is a local or IP address; a box cannot reach it"},
		{"single label", "https://intranet/", "intranet is a local or IP address; a box cannot reach it"},
		{"ipv6", "https://[::1]/", "::1 is a local or IP address; a box cannot reach it"},
		{"ftp", "ftp://x.com", "its url is not valid"},
		{"space in host", "https://exa mple.com", "its url is not valid"},
		{"space in path", "https://example.com/a b", "its url is not valid"},
		{"no host", "https:///x", "its url is not valid"},
		{"port with zero", "https://example.com:0443/", "its url is not valid"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ParseAddress(c.addr)
			r := refusal(t, err)
			if r.Code != "reach" || r.Text != c.text {
				t.Errorf("got %q %q, want reach %q", r.Code, r.Text, c.text)
			}
		})
	}
}

// An explicit 443 and an upper-case scheme are fine.
func TestParseAddressAcceptsPlain(t *testing.T) {
	a, err := ParseAddress("  HTTPS://Mcp.Example-KB.com.:443/mcp  ")
	if err != nil {
		t.Fatal(err)
	}
	if a.Host != "mcp.example-kb.com" || a.Browse || a.Raw != "HTTPS://Mcp.Example-KB.com.:443/mcp" {
		t.Errorf("a = %+v", a)
	}
}

func TestParseAddressBadAddress(t *testing.T) {
	for name, addr := range map[string]string{
		"empty":    "   ",
		"too long": "https://example.com/" + strings.Repeat("a", 2040),
		"control":  "https://example.com/\x01",
	} {
		_, err := ParseAddress(addr)
		r := refusal(t, err)
		if name == "control" {
			if r.Code != "reach" {
				t.Errorf("%s: code %q", name, r.Code)
			}
			continue
		}
		if r.Code != "bad_address" || r.Text != AddressNotValidText {
			t.Errorf("%s: got %q %q", name, r.Code, r.Text)
		}
	}
	// 2048 bytes exactly is allowed.
	pad := 2048 - len("https://example.com/")
	if _, err := ParseAddress("https://example.com/" + strings.Repeat("a", pad)); err != nil {
		t.Errorf("2048 bytes refused: %v", err)
	}
}

func TestParseAddressBrowseForms(t *testing.T) {
	t.Run("github nested path", func(t *testing.T) {
		a, err := ParseAddress("https://github.com/acme/tools/tree/main/skills/pre-flight/")
		if err != nil {
			t.Fatal(err)
		}
		if !a.Browse || a.Host != "github.com" || a.Repo != "https://github.com/acme/tools" ||
			a.Ref != "main" || a.Path != "skills/pre-flight" {
			t.Errorf("a = %+v", a)
		}
		if a.Remainder() != "main/skills/pre-flight" {
			t.Errorf("Remainder = %q", a.Remainder())
		}
	})
	t.Run("github ref with slash stays whole in Remainder", func(t *testing.T) {
		a, err := ParseAddress("https://github.com/acme/tools/tree/feature/x/skills/a")
		if err != nil {
			t.Fatal(err)
		}
		if !a.Browse || a.Remainder() != "feature/x/skills/a" {
			t.Errorf("a = %+v", a)
		}
	})
	t.Run("github tree with a ref only", func(t *testing.T) {
		a, err := ParseAddress("https://github.com/acme/tools/tree/v1.2.0")
		if err != nil {
			t.Fatal(err)
		}
		if !a.Browse || a.Ref != "v1.2.0" || a.Path != "" {
			t.Errorf("a = %+v", a)
		}
	})
	t.Run("gitlab", func(t *testing.T) {
		a, err := ParseAddress("https://gitlab.com/grp/sub/repo/-/tree/dev/a/b")
		if err != nil {
			t.Fatal(err)
		}
		if !a.Browse || a.Host != "gitlab.com" || a.Repo != "https://gitlab.com/grp/sub/repo" ||
			a.Ref != "dev" || a.Path != "a/b" {
			t.Errorf("a = %+v", a)
		}
	})
	t.Run("repo url with .git", func(t *testing.T) {
		a, err := ParseAddress("https://github.com/acme/tools.git")
		if err != nil {
			t.Fatal(err)
		}
		if a.Browse || a.Repo != "https://github.com/acme/tools" {
			t.Errorf("a = %+v", a)
		}
	})
	t.Run("browse url with .git repo", func(t *testing.T) {
		a, err := ParseAddress("https://github.com/acme/tools.git/tree/main/s")
		if err != nil {
			t.Fatal(err)
		}
		if !a.Browse || a.Repo != "https://github.com/acme/tools" {
			t.Errorf("a = %+v", a)
		}
	})
	t.Run("blob is not a browse form", func(t *testing.T) {
		a, err := ParseAddress("https://github.com/acme/tools/blob/main/skills/a/SKILL.md")
		if err != nil {
			t.Fatal(err)
		}
		if a.Browse || a.Ref != "" || a.Path != "" {
			t.Errorf("a = %+v", a)
		}
	})
	t.Run("gitlab without the dash is not a browse form", func(t *testing.T) {
		a, err := ParseAddress("https://gitlab.com/grp/repo/tree/main/a")
		if err != nil {
			t.Fatal(err)
		}
		if a.Browse {
			t.Errorf("a = %+v", a)
		}
	})
	t.Run("other host stays plain", func(t *testing.T) {
		a, err := ParseAddress("https://git.example.com/acme/tools/tree/main/a")
		if err != nil {
			t.Fatal(err)
		}
		if a.Browse || a.Host != "git.example.com" {
			t.Errorf("a = %+v", a)
		}
	})
	t.Run("github.com form on gitlab host stays plain", func(t *testing.T) {
		a, err := ParseAddress("https://gitlab.com/acme/tools/tree/main/a")
		if err != nil {
			t.Fatal(err)
		}
		if a.Browse {
			t.Errorf("a = %+v", a)
		}
	})
	t.Run("encoded segment is decoded", func(t *testing.T) {
		a, err := ParseAddress("https://github.com/acme/tools/tree/main/my%20skill")
		if err != nil {
			t.Fatal(err)
		}
		if a.Path != "my skill" {
			t.Errorf("a = %+v", a)
		}
	})
}

func TestParseAddressPathEscapes(t *testing.T) {
	cases := map[string]string{
		"dot dot":             "https://github.com/o/r/tree/main/a/../b",
		"leading dot dot":     "https://github.com/o/r/tree/main/../b",
		"upper .GIT":          "https://github.com/o/r/tree/main/.GIT/x",
		"mixed .Git":          "https://github.com/o/r/tree/main/a/.Git",
		"encoded dot dot":     "https://github.com/o/r/tree/main/%2e%2e/b",
		"encoded mixed":       "https://github.com/o/r/tree/main/a/%2E./b",
		"encoded .git":        "https://github.com/o/r/tree/main/%2egit/x",
		"encoded slash":       "https://github.com/o/r/tree/main/a%2F..%2Fb",
		"backslash":           "https://github.com/o/r/tree/main/a%5Cb",
		"raw backslash":       "https://github.com/o/r/tree/main/a\\b",
		"nul":                 "https://github.com/o/r/tree/main/a%00b",
		"absolute":            "https://github.com/o/r/tree/main/%2Fetc",
		"trailing encoded /":  "https://github.com/o/r/tree/main/a%2F",
		"double encoded /":    "https://github.com/o/r/tree/main/a%2F%2Fb",
		".git with space":     "https://github.com/o/r/tree/main/.git%20/x",
		".git with dot":       "https://github.com/o/r/tree/main/.git./x",
		".git with dots":      "https://github.com/o/r/tree/main/.git.../x",
		"zero width in .git":  "https://github.com/o/r/tree/main/.g%E2%80%8Cit/x",
		"bidi override":       "https://github.com/o/r/tree/main/a%E2%80%AEb",
		"C1 control":          "https://github.com/o/r/tree/main/%C2%85",
		"raw non-ASCII":       "https://github.com/o/r/tree/main/caf\u00e9",
		"non-ASCII in ref":    "https://gitlab.com/g/r/-/tree/m%C3%A9/a",
		"dot component":       "https://github.com/o/r/tree/main/a/./b",
		"gitlab dot dot":      "https://gitlab.com/g/r/-/tree/main/%2e%2e/x",
		"ref is dot dot":      "https://github.com/o/r/tree/../x",
		"gitlab .git in path": "https://gitlab.com/g/r/-/tree/main/.git/hooks",
	}
	for name, addr := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseAddress(addr)
			r := refusal(t, err)
			if r.Code != "bad_address" || r.Text != AddressNotValidText {
				t.Errorf("got %q %q", r.Code, r.Text)
			}
		})
	}
	// A name that only looks close is fine.
	for _, addr := range []string{
		"https://github.com/o/r/tree/main/.github/skills/a",
		"https://github.com/o/r/tree/main/my.gitx/a",
	} {
		if _, err := ParseAddress(addr); err != nil {
			t.Errorf("%s refused: %v", addr, err)
		}
	}
}

// ".." is refused as a component, not as a substring.
func TestParseAddressDotDotIsAComponent(t *testing.T) {
	a, err := ParseAddress("https://github.com/o/r/tree/main/skills/v1..2")
	if err != nil || a.Path != "skills/v1..2" {
		t.Errorf("v1..2: %+v, %v", a, err)
	}
	if _, err := ParseAddress("https://github.com/o/r/tree/main/skills/..x/a"); err != nil {
		t.Errorf("..x refused: %v", err)
	}
	if _, err := ParseAddress("https://github.com/o/r/tree/main/skills/.."); err == nil {
		t.Error("a .. component was accepted")
	}
}

// ".git" is trimmed from the repository segment only; the host never changes.
func TestParseAddressRepoKeepsHost(t *testing.T) {
	cases := []struct{ addr, repo string }{
		{"https://github.com.git", "https://github.com.git"},
		{"https://github.com.git/", "https://github.com.git"},
		{"https://example.com.git/o/r.GIT", "https://example.com.git/o/r"},
		{"https://github.com/o/r.Git", "https://github.com/o/r"},
		{"https://github.com/o/.git", "https://github.com/o/.git"},
		{"https://git.example.com/o/r.git/", "https://git.example.com/o/r"},
		{"https://gitlab.com/g/s/r.git/-/tree/main/a", "https://gitlab.com/g/s/r"},
	}
	for _, c := range cases {
		a, err := ParseAddress(c.addr)
		if err != nil {
			t.Errorf("%s: %v", c.addr, err)
			continue
		}
		if a.Repo != c.repo {
			t.Errorf("%s: Repo = %q, want %q", c.addr, a.Repo, c.repo)
		}
		if !strings.HasPrefix(a.Repo, "https://"+a.Host) || strings.TrimPrefix(a.Repo, "https://"+a.Host) != "" && !strings.HasPrefix(strings.TrimPrefix(a.Repo, "https://"+a.Host), "/") {
			t.Errorf("%s: Repo %q does not keep host %q", c.addr, a.Repo, a.Host)
		}
	}
	// A name that ends in .git is a host name (a two-label name), kept whole.
	for _, addr := range []string{"https://localhost.git", "https://1.2.3.4.git/", "https://github.com.git"} {
		a, err := ParseAddress(addr)
		if err != nil {
			t.Errorf("%s: %v", addr, err)
			continue
		}
		if !strings.HasSuffix(a.Host, ".git") || a.Repo != "https://"+a.Host {
			t.Errorf("%s: Host %q Repo %q", addr, a.Host, a.Repo)
		}
	}
}

func parseErr(addr string) error { _, err := ParseAddress(addr); return err }

// A token hidden behind percent-encoding is seen part by part; a part that does
// not decode is refused, never a pass; text that merely fails to parse once
// decoded is not a secret.
func TestParseAddressDecodedParts(t *testing.T) {
	tok := "ghp_" + strings.Repeat("a1", 18)
	enc := "ghp%5F" + strings.Repeat("a1", 18)
	secrets := map[string]string{
		"bad escape then encoded token in query": "https://mcp.x.com/mcp?x=%zz&q=" + enc,
		"encoded token in query value":           "https://mcp.x.com/mcp?q=" + enc,
		"encoded token in fragment":              "https://mcp.x.com/mcp#" + enc,
		"encoded token in path":                  "https://mcp.x.com/" + enc,
		"encoded token after a bad percent":      "https://mcp.x.com/50%25-off/" + enc,
		"encoded token on github":                "https://github.com/o/" + enc,
		"plain token on github":                  "https://github.com/o/" + tok,
		"plain token on gitlab, browse":          "https://gitlab.com/g/r/-/tree/main/" + tok,
	}
	for name, addr := range secrets {
		t.Run(name, func(t *testing.T) {
			r := refusal(t, parseErr(addr))
			if r.Code != "secret_in_address" {
				t.Errorf("code = %q, want secret_in_address", r.Code)
			}
		})
	}
	invalid := map[string]string{
		"bad escape in query":    "https://mcp.x.com/mcp?x=%zz",
		"bad escape in path":     "https://mcp.x.com/a%zz",
		"bad escape in fragment": "https://mcp.x.com/mcp#a%zz",
		"nul in query":           "https://mcp.x.com/mcp?x=%00",
	}
	for name, addr := range invalid {
		t.Run(name, func(t *testing.T) {
			err := parseErr(addr)
			r := refusal(t, err)
			if r.Code == "secret_in_address" {
				t.Errorf("a part that does not decode was called a secret: %+v", r)
			}
		})
	}
	// Decoded text that no longer parses as a url is not a secret.
	if _, err := ParseAddress("https://github.com/o/r/tree/main/50%25-off"); err != nil {
		t.Errorf("50%%-off refused: %v", err)
	}
	r := refusal(t, parseErr("https://[fe80::1%25eth0]/"))
	if r.Code != "reach" {
		t.Errorf("zone literal: %+v", r)
	}
}

// On github.com and gitlab.com a normal repository or folder name is not a
// secret; every other host keeps the generic check.
func TestParseAddressGitHostsKeepNormalNames(t *testing.T) {
	for _, addr := range []string{
		"https://github.com/SomeOrg/Claude-Skills-Collection2025",
		"https://github.com/SomeOrg/Claude-Skills-Collection2025/tree/main/skills/My-Awesome-Skill-Pack-2024",
		"https://gitlab.com/SomeOrg/Claude-Skills-Collection2025/-/tree/main/skills/My-Awesome-Skill-Pack-2024",
	} {
		if _, err := ParseAddress(addr); err != nil {
			t.Errorf("%s refused: %v", addr, err)
		}
	}
	for _, addr := range []string{
		"https://git.example.com/SomeOrg/Claude-Skills-Collection2025/tree/main/skills/My-Awesome-Skill-Pack-2024",
		"https://mcp.example.com/s/Ab3dEf7hIj9kLm2nOp4qRs6tUv",
	} {
		r := refusal(t, parseErr(addr))
		if r.Code != "secret_in_address" {
			t.Errorf("%s: code %q", addr, r.Code)
		}
	}
	// Userinfo, query and fragment checks still apply on github.com.
	for _, addr := range []string{"https://u@github.com/o/r", "https://github.com/o/r?token=a", "https://github.com/o/r#access_token=a"} {
		if r := refusal(t, parseErr(addr)); r.Code != "secret_in_address" {
			t.Errorf("%s: code %q", addr, r.Code)
		}
	}
}

// Each refusal is a fresh value: a caller may change it without touching the next.
func TestParseAddressRefusalsAreFresh(t *testing.T) {
	_, e1 := ParseAddress("https://u@github.com/o/r")
	_, e2 := ParseAddress("https://u@github.com/o/r")
	if e1 == e2 {
		t.Error("the same *Refusal was returned twice")
	}
	_, n1 := ParseAddress(" ")
	_, n2 := ParseAddress(" ")
	if n1 == n2 {
		t.Error("the same not-valid *Refusal was returned twice")
	}
}

// An address is ASCII only (security review L3): a raw non-ASCII byte in the
// host, path or query is refused with the not-valid words before any request;
// an international host is typed as punycode, which still works.
func TestParseAddressRefusesNonASCII(t *testing.T) {
	for name, addr := range map[string]string{
		"path":         "https://example.com/café/mcp",
		"query":        "https://example.com/mcp?x=é",
		"host":         "https://b\u00FCcher.example/mcp",
		"bidi":         "https://example.com/mcp\u202E/x",
		"zero width":   "https://example.com/m\u200Bcp",
		"c1 control":   "https://example.com/m\u0085cp",
		"tag char":     "https://example.com/\U000E0041",
		"raw 0xff":     "https://example.com/\xff",
		"fragment":     "https://example.com/mcp#é",
		"github skill": "https://github.com/o/r/tree/main/skills/café",
	} {
		_, err := ParseAddress(addr)
		r := refusal(t, err)
		if r.Code != "bad_address" || r.Text != AddressNotValidText {
			t.Errorf("%s: got %q %q", name, r.Code, r.Text)
		}
	}
	a, err := ParseAddress("https://xn--bcher-kva.example/mcp")
	if err != nil {
		t.Fatalf("punycode host refused: %v", err)
	}
	if a.Host != "xn--bcher-kva.example" {
		t.Errorf("host = %q", a.Host)
	}
}
