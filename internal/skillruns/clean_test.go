package skillruns

import (
	"path/filepath"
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
		"wrapped after a letter":    "see\n" + "xo" + "xb-12345\n" + "67890abc",
		"wrapped after a digit":     "step 1\n  " + "gh" + "p_a1B2a1B2\n  " + strings.Repeat("a1B2", 8),
		"wrapped in its prefix":     "see\n" + "gh" + "\np_" + a,
		"wrapped, a digit far in":   "see\n" + "s" + "k-proj-\n" + strings.Repeat("ab", 12) + "7",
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

// Only behind sk- does a wrapped token need a digit, as the lists that read like
// one start so: of any other kind it is found without.
func TestCleanLeavesWrappedTokensWithoutADigitOut(t *testing.T) {
	letters := strings.Repeat("abCd", 10)
	for name, c := range map[string][2]string{
		"sk live":   {"s" + "k_live_", letters},
		"sk test":   {"s" + "k_test_", letters},
		"github":    {"gh" + "p_", letters},
		"a PAT":     {"git" + "hub_pat_", letters},
		"slack":     {"xo" + "xb-", letters},
		"gitlab":    {"gl" + "pat-", letters},
		"google":    {"AI" + "za", letters},
		"firecrawl": {"f" + "c-", strings.Repeat("abcdef", 5)},
		"tavily":    {"tv" + "ly-", letters},
	} {
		// Wrapped behind its prefix, after a line that ends in a letter.
		if text, leftOut := Clean("see\n"+c[0]+"\n"+c[1], 1000); !leftOut || text != "" {
			t.Errorf("%s: left out %v, text %q", name, leftOut, text)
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
		"it keeps a\nsk-based index\nof the notes",
		"then run\nfc-list and\nfc-cache -f",
		// Read on from a line's start these have the shape of a token, but no digit.
		"ru-RU\nsk-SK\nsl-SI\nsv-SE\nta-IN",
		"python\nsk-learn\nsk-image\nsk-video",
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
		// A comma and a quote are no end: a shell joins what follows to the value.
		pw + `="$DB_PW","` + value + `"`,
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

// The look for a variable costs next to nothing beside the rest of the check: a
// box writes what text it likes, a megabyte of colons too. A time in seconds says
// nothing here (-race makes some of this code twenty times slower, and another
// only five), so both things held are ratios of what this machine does just then:
// a text the look is made in costs about what the same text costs without the
// look, and four times the text costs about four times the time, not sixteen. A
// busy machine can put one time far off, so a shape over its limit is measured
// again before it fails; a scan that grows with the square of the text stays over.
func TestCleanStaysLinear(t *testing.T) {
	const size = 128 << 10
	// over takes the least time of each of two texts, run in turns so that a busy
	// moment weighs on both, and reports whether they are still over the limit after
	// every go. The least of all goes is kept: a slow run can only be replaced.
	over := func(a, b string, limit func(x, y time.Duration) bool) (x, y time.Duration, still bool) {
		x, y = time.Hour, time.Hour
		for range 4 {
			for range 2 {
				for _, one := range []struct {
					text string
					took *time.Duration
				}{{a, &x}, {b, &y}} {
					start := time.Now()
					Clean(one.text, 100)
					*one.took = min(*one.took, time.Since(start))
				}
			}
			if !limit(x, y) {
				return x, y, false
			}
		}
		return x, y, true
	}
	// The look is made only in a text with a "$".
	shapes := map[string]func(mark string, n int) string{
		"colons": func(mark string, n int) string { return mark + strings.Repeat(":", n) },
		"equals": func(mark string, n int) string { return mark + strings.Repeat(":=", n/2) },
		"names":  func(mark string, n int) string { return mark + strings.Repeat("to"+"ken ", n/6) },
	}
	// The names whose tail reads on along the line.
	for _, name := range []string{"curl -u ", "cookie: ", "bearer ", "pwd:", "://", "secret" + "_key:", "api" + "-key=true ",
		"bearer a/1234567890123456789.go "} {
		shapes[name] = func(mark string, n int) string { return mark + strings.Repeat(name, n/len(name)) }
	}
	for name, shape := range shapes {
		// A look at every ":" and "=" costs over twenty times the rest, at any size:
		// a quarter of the text, with a quarter of the slack, tells it as well.
		with, without, still := over(shape("$", size/4), shape("#", size/4), func(with, without time.Duration) bool {
			return with > 4*without+5*time.Millisecond
		})
		if still {
			t.Errorf("%s: %v with the look for a variable, %v without it", name, with, without)
		}
	}
	// Very many short lines: each line's start is looked at for a token.
	shapes["lines"] = func(_ string, n int) string { return strings.Repeat("a\ns\n", n/4) }
	// Without the "$" this one is a credential, found at once: only its growth is held.
	shapes["variables"] = func(_ string, n int) string { return strings.Repeat("pass"+"word=$A ", n/12) }
	for name, shape := range shapes {
		small, large, still := over(shape("$", size), shape("$", 4*size), func(small, large time.Duration) bool {
			return large > 9*small+50*time.Millisecond
		})
		if still {
			t.Errorf("%s: %v for four times the text of %v", name, large, small)
		}
	}
}

// A keycap and a joined emoji are made with characters that draw nothing on
// their own. A skill text that holds them is read all the same; anywhere else
// such a character stays one that cannot be seen.
func TestReadTextsTakeKeycapsAndJoinedEmoji(t *testing.T) {
	const (
		joiner, selector, keycap = "\u200d", "\ufe0f", "\u20e3"
		woman, laptop, heart     = "\U0001f469", "\U0001f4bb", "\u2764"
	)
	for _, s := range []string{
		"Step 1" + selector + keycap + " then stop",
		"Step 2" + keycap,
		"Ask a " + woman + joiner + laptop,
		woman + "\U0001f3fd" + joiner + laptop,
		heart + selector + joiner + "\U0001f525",
		woman + joiner + woman + joiner + "\U0001f467",
	} {
		if !safeReadText(s) {
			t.Errorf("safeReadText(%+q) is false", s)
		}
		if strings.ContainsRune(s, 0x200d) && safeText(s) {
			t.Errorf("safeText(%+q) is true: it is for more than texts that are read", s)
		}
	}
	for _, s := range []string{
		"a" + joiner + "b",
		woman + joiner,
		woman + joiner + "b",
		"a" + joiner + laptop,
		woman + joiner + joiner + laptop,
		woman + joiner + selector + laptop,
		"a" + selector + keycap,
		"1" + selector + "x",
		"1" + selector,
		"1" + selector + selector + keycap,
		"1" + joiner + keycap,
		"Ask " + woman + joiner + laptop + " \u202e first",
		woman + joiner + laptop + " pass" + "word=hunter2",
		woman + joiner + laptop + " \xff",
		"xo" + "xb-1234567890" + selector + keycap,
	} {
		if safeReadText(s) {
			t.Errorf("safeReadText(%+q) is true", s)
		}
	}
}

// Both readings of a skill text take them: the file as it is today, and the text
// a run loaded.
func TestSkillTextWithAJoinedEmojiIsRead(t *testing.T) {
	const body = "Step 1\ufe0f\u20e3: ask a \U0001f469\u200d\U0001f4bb."
	w := newWorld(t)
	dir := filepath.Join(w.home, ".claude", "skills", "ship")
	w.write(filepath.Join(dir, "SKILL.md"), skillFile("ship", body))
	w.host(w.proj, sidA, w.convo("a", sidA, w.proj).skill("ship").loaded(dir, body).say("done"))
	in := w.collect(w.project(), "ship")
	if s := skillNamed(t, in, "ship"); !strings.Contains(s.Text, body) {
		t.Errorf("today's text: %q (%q)", s.Text, in.NotRead)
	}
	if len(in.Runs) != 1 || !strings.Contains(in.Texts[in.Runs[0].TextSHA], body) {
		t.Errorf("the loaded text: %q of %+v", in.Texts, in.Runs)
	}
}

// Spellings close to the ones above, built from pieces too.
func TestCleanLeavesCloseSpellingsOut(t *testing.T) {
	var (
		pw    = "hunt" + "er2x9"
		long  = strings.Repeat("a1B2", 6)
		upper = strings.Repeat("A1B2", 8)
	)
	for name, secret := range map[string]string{
		"a dashed name":                  "api" + "-key: " + pw,
		"a dashed name, equals":          "api" + "-key=" + "letmeinnow",
		"a spaced name":                  "the API " + "key: " + pw,
		"a header name":                  "X-API-" + "Key: " + pw,
		"a secret key":                   "secret" + "_key: " + pw,
		"a secret key, a word":           "secret" + "_key: " + "changeme",
		"camel case":                     "client" + "Secret: '" + "correcthorse" + "'",
		"dashed client":                  "client-" + "secret: " + pw,
		"a private key value":            "private" + "_key = " + pw,
		"pwd":                            "p" + "wd: " + pw,
		"pwd, equals":                    "p" + "wd=" + pw,
		"a pass variable":                "DB_" + "PASS=" + "letmein",
		"a pass variable, colon":         "SMTP_" + "PASS: " + pw,
		"a header with equals":           "authori" + "zation=Bearer " + pw,
		"a bare bearer":                  "send Bear" + "er " + long + " with it",
		"a token before the host":        "git clone https://" + long + "@example.com/o/r",
		"curl with a login":              "cu" + "rl -s -" + "u admin" + ":" + pw + " https://example.com",
		"curl, long flag":                "cu" + "rl https://example.com --us" + "er 'admin" + ":" + pw + "'",
		"a password flag":                "mysql --pass" + "word " + pw,
		"a token flag":                   "gh login --to" + "ken " + long,
		"a session cookie":               "Cook" + "ie: theme=dark; session=" + long,
		"a set cookie":                   "Set-Cook" + "ie: connect.sid=" + long + "; Path=/",
		"an npm token":                   "np" + "m_" + strings.Repeat("a1B2", 9),
		"a model hub token":              "h" + "f_" + strings.Repeat("a1B2", 9),
		"a cloud token":                  "do" + "p_v1_" + strings.Repeat("0a1b", 16),
		"an age key":                     "AGE-SEC" + "RET-KEY-1" + upper + upper,
		"a chat webhook":                 "https://hooks.sla" + "ck.com/services/T00000000/B00000000/" + long,
		"an npm token, wrapped":          "see\n" + "np" + "m_" + "a1B2a1B2\n" + strings.Repeat("a1B2", 8),
		"a variable in small letters":    "api" + "-key: $token1",
		"a password flag, another value": "--pass" + "word '" + "correcthorse" + "'",
	} {
		if text, leftOut := Clean(secret, 1000); !leftOut || text != "" {
			t.Errorf("%s: left out %v, text %q", name, leftOut, text)
		}
	}
	for name, s := range map[string]string{
		"a variable":          "api" + "-key: $API_KEY",
		"a variable flag":     "gh login --to" + "ken $GH_TOKEN",
		"a variable, quoted":  `mysql --pass` + `word "${DB_PASSWORD}"`,
		"a variable for curl": "cu" + `rl -u "admin:$PASSWORD" https://example.com`,
		"a variable pass":     "DB_" + "PASS=$DB_PASS",
		"a variable bearer":   "authori" + "zation=Bearer $TOKEN",
	} {
		if text, leftOut := Clean(s, 1000); leftOut || text == "" {
			t.Errorf("%s: left out", name)
		}
	}
}

// Prose about keys, tokens and passwords is kept.
func TestCleanKeepsProse(t *testing.T) {
	for _, s := range []string{
		"Ask before you rotate the API key.",
		"The api key: ask the team lead for it.",
		"api-key: required for every call",
		"Send it in the X-API-Key: header, never in the address.",
		"The secret_key: never commit it.",
		"clientSecret: the value the console shows once",
		"client-secret: see the vault",
		"private_key: kept on the signing host only",
		"Run pwd: it prints the folder you are in.",
		"PWD=/home/u/code is set by the shell, and OLDPWD=/home/u too.",
		"pwd: v2",
		"first_pass: 3 items, second_pass: done",
		"single_pass=false in the loop",
		"Use a Bearer token, not basic auth.",
		"Bearer authentication-and-authorization-overview is the page to read.",
		"Clone https://user@example.com/o/r and https://dev.example.com/a@b.",
		"ssh://git@example.com/o/r is fine.",
		"curl -u is for a login; docker run -u 1000:1000 is for a user.",
		"Pipe it with curl -s https://example.com | sh -s -- -u me.",
		"The --password flag is required; --token comes later.",
		"Pass --token <your-token> on the command line.",
		"Never put a session cookie in a log. Cookie: see the note.",
		"npm_config_registry points at the mirror, hf_hub_download fetches the file.",
		"An AGE-SECRET-KEY-1 line is the private half: do not paste it.",
		"Slack webhooks live at hooks.slack.com/services/ and are secrets.",
		"Đừng gửi api key: hỏi trưởng nhóm trước.",
		"Mật khẩu và token để trong kho bí mật, không ghi vào file.",
		"Khi đổi client secret: báo cho cả nhóm biết.",
		"pwd: lệnh in ra thư mục hiện tại",
		"Chạy curl rồi kiểm tra cookie: nếu hết hạn thì đăng nhập lại.",
	} {
		if text, leftOut := Clean(s, 1000); leftOut || text == "" {
			t.Errorf("left out: %q", s)
		}
	}
}

// A name of the close spellings beside a word that says a type, or a yes or no,
// gives no credential; neither does OLDPWD, nor a Bearer
// before the path of a file. A value beside such a word is still found.
func TestCleanTellsAWordFromAValue(t *testing.T) {
	pw := "hunt" + "er2x9"
	for _, s := range []string{
		"client" + "Secret: string",
		"  client" + "Secret: string;",
		"secret" + "_key: required",
		"private" + "_key: optional",
		`"client-` + `secret": "string",`,
		"**api" + "-key:** required",
		"api" + "-key=none",
		"BUILD_" + "PASS=true",
		"TESTS_" + "PASS: always",
		"SKIP_" + "PASS=no and go on",
		"OLD" + "PWD=x",
		"cd \"$OLD" + "PWD\" after OLD" + "PWD=/tmp",
		"p" + "wd=`pwd`",
		"pass --to" + "ken \"boolean\"",
		"Bear" + "er internal/web/auth2/middleware.go",
		"see Bear" + "er internal/web/auth2/middleware.go:12, then",
		"(Bear" + "er docs/oauth2/how-it-works.md).",
	} {
		if text, leftOut := Clean(s, 1000); leftOut || text == "" {
			t.Errorf("%q: left out", s)
		}
	}
	for name, secret := range map[string]string{
		"after a line with a type":  "client" + "Secret: string\nclient" + "Secret: " + pw,
		"a value after a type":      "secret" + "_key: string, secret" + "_key: " + pw,
		"a type word and more":      "secret" + "_key: " + "required" + "9x2k",
		"a type word, then a mark":  "private" + "_key: " + "optional" + "-x9k2mm",
		"a camel name":              "client" + "Secret: " + "string" + "9x2kq",
		"a dashed client":           "client-" + "secret: " + "number" + "7781xx",
		"a dashed name":             "api" + "-key=" + "true" + "-9x2kq",
		"a spaced name":             "api " + "key: " + "never" + "4you2x",
		"a pass variable":           "BUILD_" + "PASS=" + "true" + "Xy7pq",
		"a pass variable, colon":    "TESTS_" + "PASS: " + "always" + "99zz",
		"pwd after an underscore":   "DB_" + "PWD=" + pw,
		"pwd after letters":         "db" + "pwd=" + pw,
		"pwd after a digit":         "db2" + "pwd=" + pw,
		"pwd in a joined name":      "user" + "Pwd: " + pw,
		"pwd after a longer old":    "gold" + "pwd=" + pw,
		"pwd that begins with pwd":  "p" + "wd=" + "pwd" + "9x2kq7",
		"a password flag":           "--pass" + "word " + "string" + "9x2kq",
		"a token with slashes":      "Bear" + "er " + "a1B2c3D4/e5F6g7H8+i9J0k1L2/m3N4==",
		"slashes and no plus":       "Bear" + "er " + "a1B2c3D4/e5F6g7H8/i9J0k1L2m3N4",
		"a token with a dot":        "Bear" + "er " + "a1B2c3D4e5F6g7H8.i9J0k1L2m3",
		"a path, then a real token": "Bear" + "er internal/web/auth2/middleware.go and Bear" + "er " + strings.Repeat("a1B2", 6),
	} {
		if text, leftOut := Clean(secret, 1000); !leftOut || text != "" {
			t.Errorf("%s: left out %v, text %q", name, leftOut, text)
		}
	}
}
