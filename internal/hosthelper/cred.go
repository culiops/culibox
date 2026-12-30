package hosthelper

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"time"
)

// The texts below are the ones in agentbox-cred.js; a test reads the script and
// holds them equal.

// noDefaultGuidance is what the [default] AWS profile answers. That profile is
// there with one connection too, so the text does not count them.
const noDefaultGuidance = "the default AWS profile has no credentials; pick a connection with --profile <name> or AWS_PROFILE; run agentbox-env --list"

// hostPushPointer is the way to a push. The agent reads it on stderr, so it says
// to ask the user, never to run a sign-in itself (see agentbox-cred.js).
const hostPushPointer = "CuliBox uses the user's own GitHub login on Host when this machine has one: ask the user to sign in with gh auth login on this machine, outside this session, then start a new session."

var connNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// credMain is agentbox-cred:
//
//	cred              AWS credential_process: prints the credential JSON
//	cred aws <name>   the same, for one named AWS connection
//	cred aws          the [default] profile of a session with named connections,
//	                  which has none: prints guidance, exits 1, asks no broker
//	cred github-git   git credential helper (`get` only): prints a GitHub token
//	                  for the repo git asks about
func credMain(args []string, std IO) int {
	switch {
	case len(args) > 0 && args[0] == "github-git":
		if len(args) > 1 && args[1] == "get" {
			githubGit(std)
		}
		return 0 // git goes on without a credential, as for any other helper
	case len(args) == 1 && args[0] == "aws":
		return agentboxFail(std, noDefaultGuidance)
	case len(args) > 1 && args[0] == "aws":
		if !connNameRe.MatchString(args[1]) {
			return agentboxFail(std, "bad AWS connection name "+quote(args[1]))
		}
		return awsCredentials(std, quote(struct {
			Name string `json:"name"`
		}{args[1]}))
	}
	return awsCredentials(std, "")
}

// agentboxSay is one line on stderr from the helper itself (cred and gh; the
// env helper has its own prefix).
func agentboxSay(std IO, msg string) { fmt.Fprintf(std.Stderr, "agentbox: %s\n", msg) }

func agentboxFail(std IO, msg string) int {
	agentboxSay(std, msg)
	return 1
}

// awsCredentials serves credential_process. The broker's reply is already the
// JSON the AWS tools read, so it is passed on as it is.
func awsCredentials(std IO, body string) int {
	if noSession(std.Environ) {
		return agentboxFail(std, "not a CuliBox AWS session (AGENTBOX_BROKER / AGENTBOX_BROKER_TOKEN unset)")
	}
	status, text, err := post(std.Environ, "/v1/credentials", body, 10*time.Second)
	if err != nil {
		return agentboxFail(std, err.Error())
	}
	if status != 200 {
		return agentboxFail(std, brokerMessage(text, status))
	}
	io.WriteString(std.Stdout, text)
	return 0
}

// repoRef is the body of a GitHub token request. The broker scopes the token to
// the repo when there is one.
type repoRef struct {
	Owner string `json:"owner"`
	Repo  string `json:"repo,omitempty"`
}

// githubGit answers git's credential protocol. What it does not serve (another
// host, another protocol) it leaves alone in silence, and a refusal goes to
// stderr with nothing on stdout, so git fails as for any missing credential.
func githubGit(std IO) {
	request, ok := readGitRequest(std.Stdin)
	if !ok {
		return
	}
	attrs := map[string]string{}
	for _, line := range strings.Split(request, "\n") {
		if line == "" {
			break
		}
		if k, v, ok := strings.Cut(line, "="); ok && k != "" {
			attrs[k] = v
		}
	}
	if attrs["protocol"] != "https" || attrs["host"] != "github.com" {
		return
	}
	path := strings.TrimRight(strings.TrimSuffix(strings.TrimRight(attrs["path"], "/"), ".git"), "/")
	seg := strings.FieldsFunc(path, func(r rune) bool { return r == '/' })
	if len(seg) < 2 {
		return
	}
	if noSession(std.Environ) {
		agentboxSay(std, "not a CuliBox GitHub session (AGENTBOX_BROKER / AGENTBOX_BROKER_TOKEN unset)")
		return
	}
	token, reply, err := mintGitHub(std.Environ, repoRef{seg[0], seg[1]})
	if err != nil {
		agentboxSay(std, err.Error())
		if _, refused := err.(refusal); refused && getenv(std.Environ, "AGENTBOX_DIR") != "" {
			agentboxSay(std, hostPushPointer)
		}
		return
	}
	fmt.Fprintf(std.Stdout, "username=x-access-token\npassword=%s\n", token)
	if perms := field(reply, "permissions"); truthy(perms) {
		if contents := field(perms, "contents"); contents != any("write") {
			hostPushHint(std, strOr(contents, "none"))
		}
	}
}

// readGitRequest reads up to the blank line that ends a request, or to the end:
// git may keep its side open. A request over the cap is not one (ok false).
func readGitRequest(r io.Reader) (request string, ok bool) {
	var got []byte
	chunk := make([]byte, 64<<10)
	for {
		n, err := r.Read(chunk)
		got = append(got, chunk[:n]...)
		if tooLong(got) {
			return "", false
		}
		if err != nil || bytes.Contains(got, []byte("\n\n")) || bytes.HasPrefix(got, []byte("\n")) {
			return string(got), true
		}
	}
}

// errNoToken is a 200 that carries no token.
var errNoToken = errors.New("broker reply had no token")

// refusal is what the broker said when it answered, but not with a token.
type refusal string

func (r refusal) Error() string { return string(r) }

// mintGitHub asks the broker for a GitHub token. reply is the whole reply, for
// what comes with the token.
func mintGitHub(environ []string, ref repoRef) (token string, reply any, err error) {
	status, text, err := post(environ, "/v1/github/token", quote(ref), 15*time.Second)
	if err != nil {
		return "", nil, err
	}
	if status != 200 {
		return "", nil, refusal(brokerMessage(text, status))
	}
	reply, _ = parseJSON(text)
	if token = strOr(field(reply, "token"), ""); token == "" {
		return "", nil, errNoToken
	}
	return token, reply, nil
}

// hostPushHint says once per Host session that the GitHub binding cannot push.
// The marker in the session's folder is the memory: when it is there the hint was
// shown, and any other error still shows it.
func hostPushHint(std IO, contents string) {
	dir := getenv(std.Environ, "AGENTBOX_DIR")
	if dir == "" {
		return
	}
	f, err := os.OpenFile(at(std.Dir, dir+"/push-hint-shown"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return
	}
	if err == nil {
		f.Close()
	}
	agentboxSay(std, "this project's GitHub binding is read only (contents: "+contents+"), so git push from this Host session fails. "+hostPushPointer)
}
