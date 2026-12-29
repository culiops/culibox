package secretshape

import (
	"bytes"
	"strings"
	"testing"
)

func TestFind(t *testing.T) {
	alnum := func(n int) string { return strings.Repeat("aB3", n)[:n] }
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"pem openssh", "-----BEGIN OPENSSH PRIVATE KEY-----", "pem-private-key"},
		{"pem rsa", "x\n-----BEGIN RSA PRIVATE KEY-----\nabc", "pem-private-key"},
		{"github classic", "ghp_" + alnum(36), "token"},
		{"github pat", "github_pat_11ABCDEFG0abcdefghij_klmnop", "token"},
		{"slack", "xoxb-1-2-abcdefghij", "token"},
		{"gitlab", "glpat-" + alnum(20), "token"},
		{"anthropic", "sk-ant-api03-" + alnum(24), "token"},
		{"google", "AIza" + alnum(35), "token"},
		{"token in text", "key is ghp_" + alnum(36) + " ok", "token"},
		{"jwt", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.c2lnbmF0dXJl", "jwt"},
		{"aws secret", "aws_secret_access_key = abc/DEF+123", "secret-assignment"},
		{"json SecretAccessKey", `"SecretAccessKey": "x"`, "secret-assignment"},
		{"json refresh_token", `"refresh_token":"x"`, "secret-assignment"},
		{"password yaml", "password: hunter2", "secret-assignment"},
		{"api_key", "api_key=1", "secret-assignment"},
		{"apikey upper", "APIKEY=abc", "secret-assignment"},
		{"session token", "aws_session_token=FwoGZXIv", "secret-assignment"},
		{"client_secret", `client_secret: "s3"`, "secret-assignment"},
		{"access_token", `"access_token" : "t"`, "secret-assignment"},
		{"SessionToken", `"SessionToken":"x"`, "secret-assignment"},

		{"akia alone", "AKIAIOSFODNN7EXAMPLE", ""},
		{"asia in json", `"accessKeyId":"ASIAXXXXXXXXXXXXXXXX"`, ""},
		{"empty password", "password:", ""},
		{"empty quoted password", `password: ""`, ""},
		{"password then newline", "password:\nnext line", ""},
		{"prose", "The quick brown fox jumps over the lazy dog.", ""},
		{"risk-free prose", "risk-free-tier-limits-apply", ""},
		{"zeros", string(make([]byte, 4096)), ""},
	}
	for _, c := range cases {
		got, ok := Find([]byte(c.in))
		if c.want == "" {
			if ok || got != "" {
				t.Errorf("%s: got (%q,%v), want no hit", c.name, got, ok)
			}
			continue
		}
		if !ok || got != c.want {
			t.Errorf("%s: got (%q,%v), want %q", c.name, got, ok, c.want)
		}
	}
	if _, ok := Find(bytes.Repeat([]byte{0}, 10)); ok {
		t.Error("zeros hit")
	}
}

// TokenAt looks for a stem first: no shape of the rule may be lost to that.
func TestTokenAt(t *testing.T) {
	long := strings.Repeat("a1B2", 10)
	for _, s := range []string{
		"s" + "k-" + long[:16], "s" + "k_live_" + long[:16], "s" + "k_test_" + long[:16],
		"gh" + "p_" + long[:30], "gh" + "o_" + long[:30], "gh" + "u_" + long[:30], "gh" + "s_" + long[:30], "gh" + "r_" + long[:30],
		"git" + "hub_pat_" + long[:20], "xo" + "xa-" + long[:10], "xo" + "xs-" + long[:10],
		"gl" + "pat-" + long[:20], "AI" + "za" + long[:35], "f" + "c-" + strings.Repeat("0a", 12), "tv" + "ly-" + long[:16],
	} {
		if got := TokenAt([]byte(s + " and more")); string(got) != s {
			t.Errorf("TokenAt(%q) = %q", s, got)
		}
		if got := TokenAt([]byte(" " + s)); got != nil {
			t.Errorf("behind a space %q: %q", s, got)
		}
		if got := TokenAt([]byte(s[:len(s)-1])); got != nil {
			t.Errorf("a byte short %q: %q", s, got)
		}
	}
	for _, s := range []string{"", "s", "gh", "sk-SK", "plain words here and there"} {
		if got := TokenAt([]byte(s)); got != nil {
			t.Errorf("TokenAt(%q) = %q", s, got)
		}
	}
}
