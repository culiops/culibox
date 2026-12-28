package skillruns

import (
	"strings"
	"testing"
	"time"
)

// The credentials are built from pieces, so that no scanner of this repository
// takes a test for a leak.
func TestCleanLeavesCredentialsOut(t *testing.T) {
	a := strings.Repeat("a1B2", 8)
	for name, secret := range map[string]string{
		"a shape secretshape knows": "gh" + "p_" + a,
		"a signed web token":        "ey" + "JhbGciOiJIUzI1NiJ9" + ".ey" + "JzdWIiOiIxMjM0NTY3ODkwIn0." + "c2ln",
		"an assignment":             "pass" + "word=" + "hunter2",
		"a token after a colon":     "To" + "ken: " + "hunter2",
		"a token after an equals":   "API_TO" + "KEN = '" + "hunter2'",
		"a quoted token":            `"to` + `ken": "` + `hunter2"`,
		"a chat token":              "xo" + "xb-" + a,
		"a forge token":             "gl" + "pat-" + a,
		"on a later line":           "look at this\n\npass" + "word=" + "hunter2",
		"value on the next line":    "pass" + "word:\n  " + "hunter2",
		"a token wrapped":           "xo" + "xb-12345\n" + "67890abc",
		"hidden character inside":   "xo\u200bx" + "b-" + a,
		"control character inside":  "pass\x00" + "word=" + "hunter2",
		"split, at a line start":    "see\nxo\u200bx" + "b-" + a,
		"word joined to it":         "x\u200bxo" + "xb-" + a,
		"across the cut":            strings.Repeat("z ", 45) + "xo" + "xb-" + a,
		"beyond the cut":            strings.Repeat("z ", 4000) + "xo" + "xb-" + a,
		"a private key":             "-----BEGIN " + "PRIVATE KEY-----",
		"a bold name":               "**Pass" + "word**: " + "hunter2",
		"a bold name and colon":     "**Pass" + "word:** " + "hunter2",
		"a name in code marks":      "`pass" + "word`: " + "hunter2",
		"a short name":              "pass" + "wd=" + "hunter2",
		"a secret":                  "APP_SEC" + "RET = " + "hunter2",
		"a header":                  "Authori" + "zation: Bearer " + "hunter2",
		"a header in JSON":          `"Authori` + `zation": "Basic ` + `aHVudGVyMg=="`,
		"an address with a login":   "clone https://user:" + "hunter2" + "@example.com/x",
		"an address, password only": "redis://:" + "hunter2" + "@localhost:6379",
		"a token wrapped, indented": "xo" + "xb-12345 \n    " + "67890abc",
	} {
		for _, max := range []int{100, 100000} {
			if text, leftOut := Clean(secret, max); !leftOut || text != "" {
				t.Errorf("%s (max %d): left out %v, text %q", name, max, leftOut, text)
			}
		}
		if text, leftOut := cleanTail(secret+strings.Repeat(" z", 45), 100); !leftOut || text != "" {
			t.Errorf("%s: tail: left out %v, text %q", name, leftOut, text)
		}
	}
}

func TestCleanKeepsWords(t *testing.T) {
	for _, s := range []string{
		"the token is in the vault",
		"raise max_tokens: the answer is cut",
		"a risk-free-tier-of-the-service",
		"two lines\n\tand a tab",
		"the secret is to ask first",
		"Keep it secret: nobody is told",
		"if secret == nil {",
		"the password is in the vault",
		"**Tokens**: 1200 used",
		"see https://example.com:8080/a@b and ssh://git@example.com/x",
		"the Authorization header takes a bearer token",
	} {
		if text, leftOut := Clean(s, 100); leftOut || text != s {
			t.Errorf("Clean(%q) = %q, %v", s, text, leftOut)
		}
	}
}

func TestCleanMasks(t *testing.T) {
	id := "AKIA" + "ABCDEFGHIJKLMNOP"
	if text, leftOut := Clean("the key id is "+id+" ok", 100); leftOut || text != "the key id is [masked:aws-key-id] ok" {
		t.Errorf("got %q, %v", text, leftOut)
	}
	// Masked before the cut: no half of it stays.
	if text, _ := Clean(id+" tail", 8); strings.Contains(text, "AKIA") {
		t.Errorf("half an id: %q", text)
	}
}

func TestCleanRemovesWhatCannotBeSeen(t *testing.T) {
	in := "a\x00b\x1b[31mc\r\nd\u200be\u202ef\u2066g\U000E0041h\u2028i\u3164j\ufe0fk\xffl\u0085m\tn"
	if text, leftOut := Clean(in, 100); leftOut || text != "ab[31mc\ndefghijklm\tn" {
		t.Errorf("got %q, %v", text, leftOut)
	}
}

func TestCleanCutsOnARune(t *testing.T) {
	long := "start" + strings.Repeat("é", 2000) + "end"
	if text, _ := Clean(long, 1500); text != "start"+strings.Repeat("é", 1495) {
		t.Errorf("head: %d bytes", len(text))
	}
	if text, _ := cleanTail(long, 700); text != strings.Repeat("é", 697)+"end" {
		t.Errorf("tail: %d bytes", len(text))
	}
	if text, _ := Clean("  short \n", 700); text != "short" {
		t.Errorf("short: %q", text)
	}
	if text, _ := Clean("short", 0); text != "" {
		t.Errorf("max 0: %q", text)
	}
}

// An emoji keeps the mark that makes it one; anywhere else it cannot be seen.
func TestCleanKeepsAnEmojisMark(t *testing.T) {
	for in, want := range map[string]string{
		"\u26a0\ufe0f ok \u2714\ufe0e":      "\u26a0\ufe0f ok \u2714\ufe0e",
		"a\ufe0fb 1\ufe0f":                  "ab 1",
		"\u26a0\ufe0f\ufe0f\ufe0f":          "\u26a0\ufe0f",
		"\u26a0\u200b\ufe0f":                "\u26a0\ufe0f",
		"a\u2800\ufe0fb":                    "ab",
		"\u26a0\U000E0100 and \u26a0\ufe01": "\u26a0 and \u26a0",
	} {
		if got, _ := Clean(in, 100); got != want {
			t.Errorf("Clean(%+q) = %+q, want %+q", in, got, want)
		}
	}
	// A cut between an emoji and its mark leaves the mark out.
	if got, _ := cleanTail("\u26a0\ufe0f done", 6); got != " done" {
		t.Errorf("tail: %+q", got)
	}
}

// The one value that is no credential: a variable written in capitals, and
// nothing more.
func TestCleanKeepsVariables(t *testing.T) {
	for _, s := range []string{
		"Authori" + "zation: Bearer $TOKEN",
		"curl -H \"Authori" + "zation: Bearer ${API_TOKEN}\" x",
		"-H 'Authori" + "zation: Bearer $TOKEN'",
		`sh -c 'curl -H "Authori` + `zation: Bearer $TOKEN"'`,
		`"Authori` + `zation": "Bearer $TOKEN"`,
		"pass" + "word: \"$DB_PASSWORD\"",
		"pass" + "word=$PASSWORD",
		"access_to" + "ken = \"${TOKEN}\"",
		`{"pass` + `word": "$PW"}`,
		"client_sec" + "ret='$CLIENT_SECRET'",
		"export API_TO" + "KEN=$API_TOKEN\necho done",
		"export API_TO" + "KEN=$API_TOKEN \\\n  cmd",
		"export API_TO" + "KEN=$API_TOKEN\\\n  cmd",
		"set to" + "ken: `$TOKEN`, then go.",
		"(api_" + "key=$KEY) then run",
		`{"pass` + `word": "$PW"},`,
		`[{"pass` + `word": "$PW"}]`,
		`login(pass` + `word="$PW")`,
		"pass" + "word=$PW) done",
		`-d '{"pass` + `word": "$PW"}'`,
		`login(pass` + `word="$PW");`,
		`f(pass` + `word="$PW"), x`,
		`{"pass` + `word": "$PW"};`,
		"(api_" + "key=$KEY); run",
		"pass" + "word=$PW" + strings.Repeat(")", 8),
		"pass" + `word="$PW"` + strings.Repeat("}", 7) + " x",
		"APP_SEC" + "RET=$APP_SECRET;",
	} {
		if text, leftOut := Clean(s, 200); leftOut || text != s {
			t.Errorf("Clean(%q) = %q, %v", s, text, leftOut)
		}
		if !safeText(s) {
			t.Errorf("safeText(%q) is false", s)
		}
	}
}

// Everything else behind a credential's name is a value, however much it looks
// like it stands for one.
func TestCleanLeavesPlaceholderLookalikesOut(t *testing.T) {
	pw, value := "pass"+"word", "Sup3r"+"1x9"
	cases := []string{
		"***" + pw + ":*** " + value,
		pw + ": *** " + value,
		pw + ": ... " + value,
		pw + "=<user> " + value,
		pw + "=xxx," + value,
		pw + "=xxx@" + value,
		pw + "=xxx|" + value,
		pw + "=xxx\\" + value,
		pw + ":\n***\n" + value,
		pw + "=<" + value + ">",
		pw + "={{" + value + "}}",
		pw + "=<" + strings.Repeat("a1B2", 10) + ">",
		pw + ": <your password>",
		pw + ": {{ db_" + pw + " }}",
		pw + ": ...",
		pw + ": ***x",
		pw + ": xxx",
		"**Pass" + "word:** xxx",
		pw + ": $lowercase",
		pw + ": $Uper$ecret1",
		pw + ": ${lower}",
		pw + ": ${PW:-" + value + "}",
		pw + ": $PW-" + value,
		pw + ": $PW." + value,
		pw + ": $PW@" + value,
		pw + ": $PW|" + value,
		pw + ": $PW\\" + value,
		pw + `="$DB_PW"\` + value,
		pw + `="$DB_PW"]` + value,
		pw + `="$DB_PW"}` + value,
		pw + `="$DB_PW"}]` + value,
		pw + `="$DB_PW"},` + value,
		pw + `="$DB_PW",` + value,
		pw + "=$DB_PW," + value,
		pw + "=$DB_PW;" + value,
		pw + "=$DB_PW)" + value,
		pw + "=$DB_PW)]" + value,
		pw + "=$DB_PW}" + value,
		pw + `="$DB_PW"}"` + value,
		pw + "=$DB_PW)(" + value,
		pw + "=$DB_PW" + strings.Repeat(")", 9),
		pw + `="$DB_PW"` + strings.Repeat("}", 8),
		pw + `="$DB_PW".`,
		`{"pass` + `word":"$PW","user":"u"}`,
		`["--pass` + `word=$PW","-q"]`,
		pw + `="$PW ` + value + `"`,
		pw + `=$PW"` + value + `"`,
		pw + `="$PW"` + value,
		pw + `="$PW'` + value,
		pw + ": ${PW" + value,
		pw + ": $OLD\n" + pw + ": " + value,
		"https://user:$TOKEN@example.com/x",
		"Authori" + "zation: Bearer $token",
		"Authori" + "zation: Bearer <token>",
	}
	for _, s := range cases {
		if text, leftOut := Clean(s, 200); !leftOut {
			t.Errorf("Clean(%q) kept %q", s, text)
		}
		if safeText(s) {
			t.Errorf("safeText(%q) is true", s)
		}
	}
}

// The look at a value costs next to nothing beside the rest of the check: a
// box writes what text it likes, a megabyte of colons too.
func TestCleanStaysLinear(t *testing.T) {
	const size = 1 << 20
	took := func(s string) time.Duration {
		start := time.Now()
		Clean(s, 100)
		return time.Since(start)
	}
	plain := took(strings.Repeat("word ", size/5))
	for name, s := range map[string]string{
		"colons":    "$" + strings.Repeat(":", size),
		"equals":    "$" + strings.Repeat(":=", size/2),
		"variables": strings.Repeat("pass"+"word=$A ", size/12),
		"names":     "$" + strings.Repeat("to"+"ken ", size/6),
	} {
		if d := took(s); d > 10*plain+300*time.Millisecond {
			t.Errorf("%s: %v, plain text of the size %v", name, d, plain)
		}
	}
}
