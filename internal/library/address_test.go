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
		var rr *Refusal
		if errors.As(err, &rr) && rr.Code == "bad_address" {
			t.Errorf("2048 bytes refused: %v", err)
		}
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
