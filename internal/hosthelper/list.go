package hosthelper

import (
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// list is agentbox-env --list: the AWS connections, the GitHub binding, then the
// tokens, from the listings in the session's folder. A listing that is not there
// is not an error as long as one is. Each AWS connection also gets its live
// write-window line; a request that fails prints "unknown" and never fails the
// listing.
func list(std IO) int {
	dir := strOr(getenv(std.Environ, "AGENTBOX_DIR"), "/opt/agentbox") // the default is a box's
	file := func(override, name string) string {
		return strOr(getenv(std.Environ, override), dir+"/"+name) // overrides: tests only
	}
	conns, _, err := readList(std, file("AGENTBOX_ENV_AWS_FILE", "aws.json"), "AWS connection list")
	if err != nil {
		return envFail(std, err.Error())
	}
	github, _, err := readList(std, file("AGENTBOX_ENV_GITHUB_FILE", "github.json"), "GitHub list")
	if err != nil {
		return envFail(std, err.Error())
	}
	tokensFile := file("AGENTBOX_ENV_LIST_FILE", "tokens.json")
	tokens, there, err := readList(std, tokensFile, "token list")
	if err != nil {
		return envFail(std, err.Error())
	}
	if !there && conns == nil && github == nil {
		return envFail(std, "cannot read the token list (ENOENT: no such file or directory, open "+quote(tokensFile)+")")
	}

	var sections []string
	if len(conns) > 0 {
		var w window
		if slices.ContainsFunc(conns, writeCapable) { // one request, and only when one can write
			w = fetchWindow(std.Environ)
		}
		sections = append(sections, awsSection(conns, w))
	}
	if len(github) > 0 {
		sections = append(sections, githubSection(github))
	}
	if len(tokens) > 0 {
		sections = append(sections, tokenSection(tokens))
	}
	if len(sections) == 0 {
		io.WriteString(std.Stdout, "no credentials are bound to this session\n")
		return 0
	}
	io.WriteString(std.Stdout, strings.Join(sections, "\n\n")+"\n")
	return 0
}

// readList reads one JSON listing. there is false (and rows nil) for a file that
// does not exist; anything else that is not a list is an error.
func readList(std IO, file, what string) (rows []any, there bool, err error) {
	b, err := os.ReadFile(at(std.Dir, file))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, errors.New("cannot read the " + what + " (" + err.Error() + ")")
	}
	v, ok := parseJSON(string(b))
	if !ok {
		return nil, false, errors.New("cannot read the " + what + " (not valid JSON)")
	}
	rows, ok = v.([]any)
	if !ok {
		return nil, false, errors.New("cannot read the " + what + " (not a list)")
	}
	return rows, true, nil
}

// baseReasonText is the words for a base-role check that said nothing; the same
// table is in agentbox-env.js and awsprobe.ReasonText.
var baseReasonText = map[string]string{
	"sso_expired":     "SSO expired",
	"assume_denied":   "assume-role denied",
	"simulate_denied": "role cannot simulate itself",
	"timeout":         "timed out",
	"error":           "check failed",
	"not_checked":     "not checked",
	"probe_disabled":  "probe disabled",
}

// is reports whether v is the string want.
func is(v any, want string) bool {
	s, ok := v.(string)
	return ok && s == want
}

func writeCapable(conn any) bool {
	b, ok := field(conn, "write_capable").(bool)
	return ok && b
}

func awsSection(conns []any, w window) string {
	blocks := make([]string, len(conns))
	for i, c := range conns {
		// A missing or unknown state (an old CuliBox, a hand-edited file) is
		// unverified, never "no writes".
		access := field(c, "base_access")
		writes, noneFound := is(access, "writes"), is(access, "none_found")

		head := []string{join([]any{field(c, "name")}, "")}
		if l := field(c, "label"); truthy(l) {
			head = append(head, "["+str(l)+"]")
		}
		if truthy(field(c, "prod")) {
			head = append(head, "[prod]")
		}
		if truthy(field(c, "write_capable")) {
			head = append(head, "[write-capable]")
		}
		if writes {
			head = append(head, "[role can write]")
		} else if !noneFound {
			head = append(head, "[base role: unverified]")
		}
		line, open := w.line(c)
		if open {
			head = append(head, "[write window open]")
		}

		direct := is(field(c, "mode"), "sso_direct")
		role := "SSO role directly"
		if !direct {
			arn := strOr(field(c, "role_arn"), "")
			role = "role " + arn[strings.LastIndexByte(arn, '/')+1:]
		}
		lines := []string{strings.Join(head, " "),
			"  account " + str(field(c, "account_id")) + " · " + role + " · region " + str(field(c, "region"))}
		switch {
		case direct && noneFound:
			lines = append(lines, "  read-only: the permission set passed CuliBox's read-only check when this session started")
		case writes:
			if acts := texts(field(c, "base_write_actions")); len(acts) > 0 {
				lines = append(lines, "  base role allows: "+strings.Join(acts, ", "))
			} else {
				lines = append(lines, "  base role allows writes")
			}
		case noneFound:
			lines = append(lines, "  base role: no broad writes found (scoped grants not detected)")
		default:
			reason := "not_checked"
			if is(access, "unverified") {
				reason = strOr(field(c, "base_access_reason"), reason)
			}
			text, ok := baseReasonText[reason]
			if !ok {
				text = "check failed"
			}
			lines = append(lines, "  base role: unverified ("+text+")")
		}
		lines = append(lines, line)
		if d := field(c, "description"); truthy(d) {
			lines = append(lines, "  "+str(d))
		}
		name := str(field(c, "name"))
		lines = append(lines, "  use: aws --profile "+name+` …   terraform: provider "aws" { profile = "`+name+`" }`)
		blocks[i] = strings.Join(lines, "\n")
	}
	return "AWS connections\n" + strings.Join(blocks, "\n\n")
}

// githubSection lists each owner of the GitHub binding: its repos, the
// permissions (write ones first) and how to use it. Never a token or App name.
func githubSection(rows []any) string {
	blocks := make([]string, len(rows))
	for i, r := range rows {
		head, via := str(field(r, "owner")), field(r, "via")
		if truthy(via) {
			head += " [" + str(via) + "]"
		}
		// CuliBox does not narrow a personal access token: never show it the App's
		// permissions.
		allowed := "the token's own (not narrowed by CuliBox)"
		if !is(via, "token") {
			var write, read []string
			perms, _ := field(r, "permissions").(map[string]any)
			for k, v := range perms {
				if is(v, "write") {
					write = append(write, k)
				} else {
					read = append(read, k)
				}
			}
			slices.Sort(write)
			slices.Sort(read)
			var groups []string
			if len(write) > 0 {
				groups = append(groups, "write "+strings.Join(write, ", "))
			}
			if len(read) > 0 {
				groups = append(groups, "read "+strings.Join(read, ", "))
			}
			allowed = strings.Join(groups, " · ")
		}
		blocks[i] = head + "\n  repos: " + strings.Join(texts(field(r, "repos")), ", ") +
			"\n  permissions: " + allowed + "\n  use: git and gh as usual"
	}
	return "GitHub\n" + strings.Join(blocks, "\n\n")
}

func tokenSection(entries []any) string {
	blocks := make([]string, len(entries))
	for i, e := range entries {
		head := []string{join([]any{field(e, "name")}, "")}
		if l := field(e, "label"); truthy(l) {
			head = append(head, "["+str(l)+"]")
		}
		if truthy(field(e, "prod")) {
			head = append(head, "[prod]")
		}
		lines := []string{strings.Join(head, " ")}
		if p := field(e, "provider"); truthy(p) {
			lines = append(lines, "  provider: "+str(p))
		}
		if d := field(e, "description"); truthy(d) {
			lines = append(lines, "  "+str(d))
		}
		env, _ := field(e, "env").([]any)
		lines = append(lines, "  env: "+join(env, " "))
		var config []string
		cfg, _ := field(e, "config_env").(map[string]any)
		for k, v := range cfg {
			config = append(config, k+"="+str(v))
		}
		if len(config) > 0 {
			slices.Sort(config) // CuliBox writes them sorted, so this is the file's order
			lines = append(lines, "  config: "+strings.Join(config, " "))
		}
		var hosts []string
		egress, _ := field(e, "egress").([]any)
		for _, h := range egress {
			host := str(field(h, "host"))
			if p := field(h, "port"); truthy(p) {
				host += ":" + str(p)
			}
			if truthy(field(h, "private")) {
				host += " (private)"
			}
			hosts = append(hosts, host)
		}
		if len(hosts) > 0 {
			lines = append(lines, "  hosts: "+strings.Join(hosts, ", "))
		}
		if m := field(e, "mcp_server"); truthy(m) {
			lines = append(lines, "  mcp: "+str(m))
		}
		blocks[i] = strings.Join(lines, "\n")
	}
	return strings.Join(blocks, "\n\n")
}

// texts is the strings in v, when it is a list.
func texts(v any) []string {
	var out []string
	items, _ := v.([]any)
	for _, x := range items {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// clean strips control characters from a broker string and caps it at 200
// characters (the broker is trusted; this is defence in depth for the terminal).
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if u := utf16.Encode([]rune(s)); len(u) > 200 {
		return string(utf16.Decode(u[:200]))
	}
	return s
}

// --- the live write window ---

const noWindowState = "broker reply had no window state"

// window is the broker's answer about this session's write windows, or why there
// is none.
type window struct {
	reply any
	now   int64
	why   string
}

// fetchWindow asks once, for every connection. It never fails: why is the text
// for "unknown (<why>)".
func fetchWindow(environ []string) window {
	const cannot = "could not reach the CuliBox broker: "
	if noSession(environ) {
		return window{why: cannot + "AGENTBOX_BROKER or AGENTBOX_BROKER_TOKEN is unset"}
	}
	status, text, err := post(environ, "/v1/aws/window", "{}", min(envTimeout(environ), 3*time.Second))
	if err != nil {
		var be *brokerError
		if errors.As(err, &be) && be.kind != tooLarge {
			return window{why: cannot + be.text}
		}
		return window{why: noWindowState}
	}
	reply, _ := parseJSON(text)
	if status != 200 {
		msg, _ := field(reply, "error").(string)
		if msg = clean(msg); msg == "" {
			msg = "broker returned HTTP " + strconv.Itoa(status)
		}
		return window{why: msg}
	}
	now, ok := parseTime(field(reply, "now"))
	if _, rows := field(reply, "connections").([]any); !ok || !rows {
		return window{why: noWindowState}
	}
	return window{reply: reply, now: now}
}

var timeRe = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?(Z|[+-][0-9]{2}:[0-9]{2})$`)

// parseTime reads an RFC 3339 string into ms; ok is false for anything else.
func parseTime(v any) (ms int64, ok bool) {
	s, ok := v.(string)
	if !ok || !timeRe.MatchString(s) {
		return 0, false
	}
	t, err := time.Parse(time.RFC3339, s)
	return t.UnixMilli(), err == nil
}

// rowTime is parseTime for a field that may be missing: ok is false only when it
// is there and is not a time.
func rowTime(row any, key string) (ms int64, set, ok bool) {
	v := field(row, key)
	if _, missing := v.(undefined); missing {
		return 0, false, true
	}
	ms, ok = parseTime(v)
	return ms, true, ok
}

// minutes is ms in minutes, rounded up: an end never reads earlier than it is.
func minutes(ms int64) int64 { return int64(math.Ceil(float64(ms) / 60000)) }

func hhmm(ms int64) string {
	return time.Unix(minutes(ms)*60, 0).UTC().Format("15:04") + " UTC"
}

// line is one connection's `write window:` line, and whether its window is open.
// A write-capable connection the reply does not describe cleanly is "unknown",
// never "none".
func (w window) line(conn any) (text string, open bool) {
	const start = "  write window: "
	if !writeCapable(conn) {
		return start + "none (no write window can be granted on this connection)", false
	}
	if w.why != "" {
		return start + "unknown (" + w.why + ")", false
	}
	const unknown = start + "unknown (" + noWindowState + ")"
	var row any
	if name, ok := field(conn, "name").(string); ok {
		rows, _ := field(w.reply, "connections").([]any)
		if i := slices.IndexFunc(rows, func(r any) bool { return is(field(r, "name"), name) }); i >= 0 {
			row = rows[i]
		}
	}
	isOpen := is(field(row, "window"), "open")
	if !isOpen && !is(field(row, "window"), "none") {
		return unknown, false
	}
	until, hasUntil, ok1 := rowTime(row, "until")
	mints, hasMints, ok2 := rowTime(row, "write_mints_until")
	valid, hasValid, ok3 := rowTime(row, "write_valid_until")
	if !ok1 || !ok2 || !ok3 {
		return unknown, false
	}
	role := ""
	switch r := field(row, "role").(type) {
	case undefined:
	case string:
		role = clean(r)
	default:
		return unknown, false
	}
	// Credentials already issued count only while they are still valid.
	leftover := hasValid && valid > w.now
	if leftover && role == "" {
		return unknown, false
	}
	left := func(t int64) string { return strconv.FormatInt(max(0, minutes(t-w.now)), 10) + " min left" }
	issued := "write credentials already issued (role " + role + ") stay valid until " + hhmm(valid)
	if isOpen {
		if !hasUntil || !hasMints || role == "" {
			return unknown, false
		}
		text = start + "open until " + hhmm(until) + " (" + left(until) + "); new credentials use "
		if w.now <= mints {
			return text + "the write role " + role + " until " + hhmm(mints) + ", then the base role", true
		}
		text += "the base role"
		if leftover {
			text += "; " + issued
		}
		return text, true
	}
	if leftover {
		return start + "none; " + issued + " (" + left(valid) + ")", false
	}
	restarted, ok1 := parseTime(field(w.reply, "restarted_at"))
	hold, ok2 := parseTime(field(w.reply, "restart_hold_until"))
	if ok1 && ok2 && w.now < hold {
		return start + "none; CuliBox restarted at " + hhmm(restarted) +
			", so write credentials this session was given before then may stay valid until " + hhmm(hold) + " at the latest", false
	}
	return start + "none", false
}
