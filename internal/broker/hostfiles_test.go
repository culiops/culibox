package broker

import (
	"encoding/json"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/config"
)

// hostProgram is a stand-in for the culibox program: `host-helper KIND ARGS`
// runs the Go helper, in this test binary (TestMain). Its path is one a shell
// takes apart when it is not quoted.
func hostProgram(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), awkwardName)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "culibox")
	body := "#!/bin/sh\n[ \"$1\" = host-helper ] || { echo \"not a helper run: $*\" >&2; exit 99; }\n" +
		"export " + helperVar + "=\"$2\" GORACE=atexit_sleep_ms=0\nshift 2\nexec " + shq(exe) + " \"$@\"\n"
	if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// awkwardName is a folder name with everything a missing quote would show.
const awkwardName = `it's "a" $b`

// hostHooks is a Hooks whose host sockets live under root and are served by
// serve (nil: the presenter-echo serveLog).
func hostHooks(t *testing.T, root string, serve func(net.Listener)) Hooks {
	t.Helper()
	hs := newHostSockets(root, "linux")
	if serve == nil {
		serve = (&serveLog{}).serve
	}
	hs.Start(serve)
	t.Cleanup(hs.Close)
	return Hooks{StateRoot: root, EP: Endpoint{Hosts: hs}, Program: hostProgram(t)}
}

// allKinds is a binding with named AWS connections, GitHub and static tokens.
func allKinds() config.Bindings {
	return config.Bindings{AWSConns: twoConns(), GitHub: ghTwoOwners(), Tokens: listingTokens()}
}

// tree lists every path under dir (relative, slash-separated) with its mode.
func tree(t *testing.T, dir string) map[string]fs.FileMode {
	t.Helper()
	out := map[string]fs.FileMode{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = fi.Mode()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// snapshot is every regular file and dir under dir outside skip, with its
// content (files) and mode.
func snapshot(t *testing.T, dir, skip string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == skip {
			return filepath.SkipDir
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		v := fi.Mode().String()
		if fi.Mode().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			v += ":" + string(b)
		}
		out[p] = v
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestHostForWritesOnlyUnderItsDir(t *testing.T) {
	home := shortDir(t)
	t.Setenv("HOME", home)
	for _, d := range []string{".aws", ".config/gh", ".local/share/culibox"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{".aws/config": "[profile sso-acme]\nregion = eu-west-1\n",
		".config/gh/hosts.yml": "github.com:\n  user: me\n", ".gitconfig": "[user]\n  name = me\n"} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root := filepath.Join(home, ".local/share/culibox")
	h := hostHooks(t, root, nil)
	before := snapshot(t, home, root)
	_, dir, err := h.HostFor("s1", allKinds(), nil, "/usr/bin/gh")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "broker", "h", HostDirName("s1")); dir != want {
		t.Fatalf("dir = %s, want %s", dir, want)
	}
	h.ReleaseHost("s1", true)
	if after := snapshot(t, home, root); !maps2Equal(before, after) {
		t.Fatalf("HostFor touched a file outside the state root:\nbefore %v\nafter  %v", before, after)
	}
	// Inside the state root, only broker/h/ was created.
	got := tree(t, root)
	for p := range got {
		if p != "broker" && p != "broker/h" {
			t.Errorf("state root holds %s after the session ended", p)
		}
	}
}

func maps2Equal(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func TestHostForFilesPerKind(t *testing.T) {
	legacy := config.Bindings{AWS: binding()}
	cases := []struct {
		name  string
		bs    config.Bindings
		files []string // regular files and shims, besides the socket
	}{
		{"legacy aws", legacy, []string{"cred", "aws-config", "aws-credentials"}},
		{"aws connections", config.Bindings{AWSConns: twoConns()},
			[]string{"cred", "aws-config", "aws-credentials", "aws.json", "bin/agentbox-env"}},
		{"github", config.Bindings{GitHub: ghTwoOwners()},
			[]string{"cred", "github.json", "bin/agentbox-env", "bin/gh"}},
		{"tokens", config.Bindings{Tokens: listingTokens()},
			[]string{"cred", "tokens.json", "bin/agentbox-env"}},
		{"every kind", allKinds(), []string{"cred", "aws-config", "aws-credentials", "aws.json", "github.json", "tokens.json",
			"bin/agentbox-env", "bin/gh"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := shortDir(t)
			h := hostHooks(t, root, nil)
			h.Program = "/opt/it's culibox/culibox"
			_, dir, err := h.HostFor("s1", c.bs, nil, "")
			if err != nil {
				t.Fatal(err)
			}
			got := tree(t, dir)
			want := map[string]bool{"s": true, "bin": true}
			if c.bs.GitHub != nil {
				want["gh"] = true
			}
			for _, f := range c.files {
				want[f] = true
			}
			for p := range got {
				if !want[p] {
					t.Errorf("unexpected %s", p)
				}
			}
			for p := range want {
				if _, ok := got[p]; !ok {
					t.Errorf("missing %s", p)
				}
			}
			if di, err := os.Stat(dir); err != nil || di.Mode().Perm() != 0o700 {
				t.Fatalf("dir %v %v", di, err)
			}
			for p, m := range got {
				switch {
				case p == "s":
				case p == "bin" || p == "gh":
					if !m.IsDir() || m.Perm() != 0o700 {
						t.Errorf("%s mode %v, want a 0700 dir", p, m)
					}
				case p == "cred" || strings.HasPrefix(p, "bin/"):
					if !m.IsRegular() || m.Perm() != 0o700 {
						t.Errorf("%s mode %v, want 0700", p, m)
					}
					b, _ := os.ReadFile(filepath.Join(dir, p))
					kind := map[string]string{"cred": "cred", "bin/gh": "gh", "bin/agentbox-env": "env"}[p]
					if want := `#!/bin/sh` + "\n" + `exec '/opt/it'\''s culibox/culibox' host-helper ` + kind + ` "$@"` + "\n"; string(b) != want {
						t.Errorf("%s = %q, want %q", p, b, want)
					}
				default:
					if !m.IsRegular() || m.Perm() != 0o600 {
						t.Errorf("%s mode %v, want 0600", p, m)
					}
				}
			}
			if _, ok := got["aws-credentials"]; ok {
				// Empty on purpose: it hides ~/.aws/credentials, which the SDKs read
				// before credential_process.
				if b, err := os.ReadFile(filepath.Join(dir, "aws-credentials")); err != nil || len(b) != 0 {
					t.Errorf("aws-credentials = %q (%v), want empty", b, err)
				}
			}
			if c.bs.AWS != nil {
				b, _ := os.ReadFile(filepath.Join(dir, "aws-config"))
				want := "[profile agentbox]\ncredential_process = /bin/sh '" + dir + "/cred'\nregion = ap-southeast-1\n"
				if string(b) != want {
					t.Errorf("aws-config = %q, want %q", b, want)
				}
			}
			if len(c.bs.AWSConns) > 0 {
				b, _ := os.ReadFile(filepath.Join(dir, "aws-config"))
				want := "[default]\ncredential_process = '" + dir + "/cred' aws\n\n" +
					"[profile acme-prod-read]\ncredential_process = '" + dir + "/cred' aws acme-prod-read\nregion = eu-west-1\n\n" +
					"[profile acme-stg-read]\ncredential_process = '" + dir + "/cred' aws acme-stg-read\nregion = eu-west-1\n"
				if string(b) != want {
					t.Errorf("aws-config = %q, want %q", b, want)
				}
			}
			// The listings are the box's, byte for byte.
			for name, want := range map[string][]byte{AWSListFile: AWSListing(c.bs.AWSConns, nil), TokensFile: TokensListing(c.bs.Tokens)} {
				if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil && string(b) != string(want) {
					t.Errorf("%s = %s, want %s", name, b, want)
				}
			}
		})
	}
}

// A session id is reused: a respawn with fewer kinds leaves no listing or
// shim of the earlier binding behind.
func TestHostForDropsStaleFiles(t *testing.T) {
	root := shortDir(t)
	h := hostHooks(t, root, nil)
	if _, _, err := h.HostFor("s1", allKinds(), nil, ""); err != nil {
		t.Fatal(err)
	}
	h.ReleaseHost("s1", false)
	_, dir, err := h.HostFor("s1", config.Bindings{AWS: binding()}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"aws.json", "github.json", "tokens.json", "bin/gh", "bin/agentbox-env"} {
		if _, err := os.Lstat(filepath.Join(dir, p)); !os.IsNotExist(err) {
			t.Errorf("%s survived a respawn without it (%v)", p, err)
		}
	}
}

func TestHostForEnvHasNoSecretAndExactNames(t *testing.T) {
	t.Setenv("GRAFANA_SA_TOKEN", fakeSecret)
	root := shortDir(t)
	h := hostHooks(t, root, nil)
	env, dir, err := h.HostFor("s1", allKinds(), nil, "/usr/bin/gh")
	if err != nil {
		t.Fatal(err)
	}
	helper := "!'" + dir + "/cred' github-git"
	want := map[string]string{
		"AGENTBOX_BROKER":             "unix://" + dir + "/s",
		"AGENTBOX_DIR":                dir,
		"AWS_CONFIG_FILE":             dir + "/aws-config",
		"AWS_SHARED_CREDENTIALS_FILE": dir + "/aws-credentials",
		"AWS_REGION":                  "eu-west-1",
		"AWS_DEFAULT_REGION":          "eu-west-1",
		"TF_CLI_ARGS_plan":            "-lock=false",
		"GIT_CONFIG_COUNT":            "5",
		"GIT_CONFIG_KEY_0":            "credential.https://github.com.helper",
		"GIT_CONFIG_VALUE_0":          "",
		"GIT_CONFIG_KEY_1":            "credential.https://github.com.helper",
		"GIT_CONFIG_VALUE_1":          helper,
		"GIT_CONFIG_KEY_2":            "credential.https://github.com.useHttpPath",
		"GIT_CONFIG_VALUE_2":          "true",
		"GIT_CONFIG_KEY_3":            "url.https://github.com/.insteadOf",
		"GIT_CONFIG_VALUE_3":          "git@github.com:",
		"GIT_CONFIG_KEY_4":            "url.https://github.com/.insteadOf",
		"GIT_CONFIG_VALUE_4":          "ssh://git@github.com/",
		"GIT_TERMINAL_PROMPT":         "0",
		"GH_CONFIG_DIR":               dir + "/gh",
		"GH_PROMPT_DISABLED":          "1",
		"AGENTBOX_GH_OWNERS":          "culiops,CuliOps2",
		"AGENTBOX_GH_REAL":            "/usr/bin/gh",
	}
	got := map[string]string{}
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			t.Fatalf("bad env entry %q", kv)
		}
		if _, dup := got[k]; dup {
			t.Errorf("%s is set twice", k)
		}
		got[k] = v
		for _, bad := range []string{fakeSecret, staticSecret, "PRIVATE KEY", "GRAFANA_SA_TOKEN", "atlassian.token"} {
			if strings.Contains(v, bad) {
				t.Errorf("%s carries %q", k, bad)
			}
		}
	}
	for k, w := range want {
		if v, ok := got[k]; !ok || v != w {
			t.Errorf("%s = %q (set %v), want %q", k, v, ok, w)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("unexpected %s=%q", k, got[k])
		}
	}
	// One connection: a profile selector, as in a box. No gh: no AGENTBOX_GH_REAL.
	env, _, err = h.HostFor("s2", config.Bindings{AWSConns: twoConns()[:1], GitHub: ghTwoOwners()}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := envHas(env, "AWS_PROFILE"); !ok || v != "acme-prod-read" {
		t.Errorf("AWS_PROFILE = %q (%v)", v, ok)
	}
	if _, ok := envHas(env, "AGENTBOX_GH_REAL"); ok {
		t.Error("AGENTBOX_GH_REAL set without a real gh")
	}
	// Every name HostFor sets is in the strip list, so a profile cannot shadow one.
	strip := h.HostStripEnv(allKinds(), false)
	for k := range want {
		if !slices.Contains(strip, k) {
			t.Errorf("HostStripEnv lacks %s", k)
		}
	}
	// Index 5 is where the clone push rewrite lands after Host's five entries.
	for _, k := range []string{"AWS_PROFILE", TokenEnv, "GH_TOKEN", "GITHUB_TOKEN", "GIT_CONFIG_PARAMETERS",
		"GIT_CONFIG_KEY_5", "GIT_CONFIG_VALUE_5"} {
		if !slices.Contains(strip, k) {
			t.Errorf("HostStripEnv lacks %s", k)
		}
	}
	if s := h.HostStripEnv(config.Bindings{AWSConns: twoConns()}, false); slices.Contains(s, "GH_TOKEN") {
		t.Error("an AWS-only session strips GH_TOKEN")
	}
	// A relative gh would run the shim again: refused.
	if _, _, err := h.HostFor("s3", allKinds(), nil, "gh"); err == nil {
		t.Error("a relative AGENTBOX_GH_REAL was accepted")
	}
}

// A helper that names no program would fail in the session, one command at a
// time, or run some other culibox on its PATH: the start is refused instead, and
// nothing is left behind.
func TestHostForNeedsTheProgramPath(t *testing.T) {
	for _, program := range []string{"", "culibox", "./culibox"} {
		root := shortDir(t)
		h := hostHooks(t, root, nil)
		h.Program = program
		_, _, err := h.HostFor("s1", allKinds(), nil, "")
		if err == nil || err.Error() != "broker: the culibox program path is not known" {
			t.Errorf("Program %q: err = %v", program, err)
		}
		if held := h.EP.Hosts.held(); len(held) != 0 {
			t.Errorf("Program %q: a refused start holds its socket: %v", program, held)
		}
		if got := tree(t, root); len(got) != 0 {
			t.Errorf("Program %q: a refused start left %v", program, got)
		}
	}
}

func TestShq(t *testing.T) {
	if got, want := shq(`it's a b`), `'it'\''s a b'`; got != want {
		t.Fatalf("shq = %s, want %s", got, want)
	}
	if out, err := exec.Command("sh", "-c", "printf %s "+shq(awkwardName)).Output(); err != nil || string(out) != awkwardName {
		t.Fatalf("sh read shq back as %q (%v)", out, err)
	}
}

// hostRun is what a tool in a Host session gets: env is HostFor's, on a PATH
// that holds nothing, so no helper can lean on a node (or on anything else)
// there. argv[0] is a path.
func hostRun(t *testing.T, stdin string, env []string, argv ...string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append([]string{"PATH=" + t.TempDir(), "HOME=" + t.TempDir(), TokenEnv + "=sess-tok"}, env...)
	return runToEnd(t, cmd, t.TempDir(), stdin)
}

// sdkCommand is the credential_process of a profile the way the Go SDK reads it
// out of aws-config (Terraform does): it takes a value that is one quoted word
// out of its quotes.
func sdkCommand(t *testing.T, dir, profile string) string {
	t.Helper()
	sc, err := awsconfig.LoadSharedConfigProfile(t.Context(), profile, func(o *awsconfig.LoadSharedConfigOptions) {
		o.ConfigFiles, o.CredentialsFiles = []string{dir + "/aws-config"}, []string{dir + "/aws-credentials"}
	})
	if err != nil {
		t.Fatal(err)
	}
	return sc.CredentialProcess
}

// #360 D7 replaced: every helper of a Host session runs from the culibox
// program. Here with nothing on PATH, and with the session's folder and the
// program each at a path with a space, both quotes and a dollar.
func TestHostHelpersRunFromTheProgram(t *testing.T) {
	root := filepath.Join(shortDir(t), awkwardName)
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	h := hostHooks(t, root, fakeHostBroker(t))
	gh := fakeGh(t, "0")
	bs := allKinds()
	env, dir, err := h.HostFor("s1", bs, nil, gh)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dir, awkwardName) || !strings.Contains(h.Program, awkwardName) {
		t.Fatalf("dir %s, program %s: not the paths this test is about", dir, h.Program)
	}
	t.Run("agentbox-env", func(t *testing.T) {
		out, stderr, code := hostRun(t, "in\n", env, dir+"/bin/agentbox-env", "grafana-cloud", "--", "/bin/sh", "-c",
			`read x; printf '%s|%s|%s' "$x" "$FAKE_VALUE" "$0"`, `a "b" $c`)
		if code != 0 || out != `in|value of grafana-cloud|a "b" $c` {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		out, stderr, code = hostRun(t, "", env, dir+"/bin/agentbox-env", "--list")
		if code != 0 || !strings.Contains(out, "grafana-cloud") || !strings.Contains(out, "acme-prod-read") || !strings.Contains(out, "CuliOps2") {
			t.Fatalf("--list: code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
	t.Run("gh", func(t *testing.T) {
		out, stderr, code := hostRun(t, "", env, dir+"/bin/gh", "-R", "CuliOps2/agent-box", "pr", "list", "--search", "a b")
		if code != 0 || out != "TOKEN=ghs_host_CuliOps2\nARGV=-R CuliOps2/agent-box pr list --search a b\n" {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
	t.Run("git", func(t *testing.T) {
		git, err := exec.LookPath("git")
		if err != nil {
			t.Skip("git not installed")
		}
		out, stderr, code := hostRun(t, "protocol=https\nhost=github.com\npath=culiops/agent-box.git\n\n",
			append([]string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}, env...), git, "credential", "fill")
		if code != 0 || !strings.Contains(out, "password=ghs_host_culiops\n") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
	aws := func(t *testing.T, env []string, dir, profile, want string) {
		t.Helper()
		// The Go SDK runs it with sh -c, the aws CLI splits it as a shell would and
		// runs the first word.
		out, stderr, code := hostRun(t, "", env, "/bin/sh", "-c", sdkCommand(t, dir, profile))
		var creds struct{ AccessKeyID string }
		if err := json.Unmarshal([]byte(out), &creds); code != 0 || err != nil || creds.AccessKeyID != want {
			t.Fatalf("SDK, %s: code=%d out=%q stderr=%q", profile, code, out, stderr)
		}
		cli, err := exec.LookPath("aws")
		if err != nil {
			return
		}
		out, stderr, code = hostRun(t, "", append([]string{"AWS_EC2_METADATA_DISABLED=true"}, env...), cli,
			"configure", "export-credentials", "--format", "process", "--profile", profile)
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("aws CLI, %s: code=%d out=%q stderr=%q", profile, code, out, stderr)
		}
	}
	t.Run("aws, a named connection", func(t *testing.T) {
		aws(t, env, dir, "acme-prod-read", "AKIAHOST-acme-prod-read")
	})
	t.Run("aws, no default", func(t *testing.T) {
		_, stderr, code := hostRun(t, "", env, "/bin/sh", "-c", sdkCommand(t, dir, "default"))
		if code != 1 || !strings.Contains(stderr, "pick a connection") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})
	t.Run("aws, the unnamed binding", func(t *testing.T) {
		env, dir, err := h.HostFor("s2", config.Bindings{AWS: binding()}, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		aws(t, env, dir, "agentbox", "AKIAHOST-")
	})
	t.Run("an MCP server", func(t *testing.T) { hostMCPAnswers(t, h, "s1", env) })
}

// hostMCPDoc is a session's mcp.json as the session layer writes it: the server
// runs under the folder's bin/agentbox-env. (The fake server is named by its
// path; a real one is found on the session PATH.)
func hostMCPDoc(t *testing.T, dir string) []byte {
	t.Helper()
	server := filepath.Join(t.TempDir(), "mcp-grafana")
	if err := os.WriteFile(server, []byte("#!/bin/sh\nread line\necho \"$line with $FAKE_VALUE\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	doc, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"grafana": map[string]any{
		"type": "stdio", "command": dir + "/bin/agentbox-env", "args": []string{"grafana-cloud", "--", server}}}})
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// hostMCPAnswers starts the server the way an agent does, from the session's
// mcp.json (written here when the folder has none), and exchanges one line.
func hostMCPAnswers(t *testing.T, h Hooks, id string, env []string) {
	t.Helper()
	dir := filepath.Join(h.StateRoot, hostRel(id))
	if _, err := os.Stat(filepath.Join(dir, HostMCPFile)); os.IsNotExist(err) {
		if _, err := h.WriteHostMCP(id, hostMCPDoc(t, dir)); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, HostMCPFile))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		MCPServers map[string]struct {
			Command string
			Args    []string
		}
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	s := doc.MCPServers["grafana"]
	out, stderr, code := hostRun(t, `{"jsonrpc":"2.0"}`+"\n", env, append([]string{s.Command}, s.Args...)...)
	if code != 0 || out != `{"jsonrpc":"2.0"} with value of grafana-cloud`+"\n" {
		t.Fatalf("MCP server: code=%d out=%q stderr=%q", code, out, stderr)
	}
}

// oldHostDir makes the folder of a Host session the way v0.87.1 left it, with
// every kind of binding: three node scripts, two shims that run them, and an
// aws-config that names one. It returns the env that session still has.
func oldHostDir(t *testing.T, root, id string) (dir string, env []string) {
	t.Helper()
	dir = filepath.Join(root, "broker", "h", HostDirName(id))
	for _, d := range []string{"bin", "gh"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	bs := allKinds()
	for name, body := range map[string]string{
		"agentbox-cred.js": "process.exit(9); // as an older release wrote it\n",
		"agentbox-env.js":  "process.exit(9);\n",
		"agentbox-gh.js":   "process.exit(9);\n",
		"aws-config": "[default]\ncredential_process = node '" + dir + "/agentbox-cred.js' aws\n\n" +
			"[profile acme-prod-read]\ncredential_process = node '" + dir + "/agentbox-cred.js' aws acme-prod-read\nregion = eu-west-1\n",
		"aws-credentials": "",
		"aws.json":        string(AWSListing(bs.AWSConns, nil)),
		"github.json":     string(GitHubListing(*bs.GitHub)),
		"tokens.json":     string(TokensListing(bs.Tokens)),
		"mcp.json":        string(hostMCPDoc(t, dir)),
		"push-hint-shown": "",
		"gh/hosts.yml":    "github.com:\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, script := range map[string]string{"agentbox-env": "agentbox-env.js", "gh": "agentbox-gh.js"} {
		if err := os.WriteFile(filepath.Join(dir, "bin", name), []byte("#!/bin/sh\nexec node '"+dir+"/"+script+"' \"$@\"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return dir, []string{"AGENTBOX_BROKER=unix://" + dir + "/s", "AGENTBOX_DIR=" + dir,
		"AWS_CONFIG_FILE=" + dir + "/aws-config", "AWS_REGION=eu-west-1", "AWS_DEFAULT_REGION=eu-west-1",
		"AWS_SHARED_CREDENTIALS_FILE=" + dir + "/aws-credentials", "TF_CLI_ARGS_plan=-lock=false",
		"GIT_CONFIG_COUNT=5", "GIT_CONFIG_KEY_0=credential.https://github.com.helper", "GIT_CONFIG_VALUE_0=",
		"GIT_CONFIG_KEY_1=credential.https://github.com.helper", "GIT_CONFIG_VALUE_1=!node '" + dir + "/agentbox-cred.js' github-git",
		"GIT_CONFIG_KEY_2=credential.https://github.com.useHttpPath", "GIT_CONFIG_VALUE_2=true",
		"GIT_CONFIG_KEY_3=url.https://github.com/.insteadOf", "GIT_CONFIG_VALUE_3=git@github.com:",
		"GIT_CONFIG_KEY_4=url.https://github.com/.insteadOf", "GIT_CONFIG_VALUE_4=ssh://git@github.com/",
		"GIT_TERMINAL_PROMPT=0", "GH_CONFIG_DIR=" + dir + "/gh", "GH_PROMPT_DISABLED=1",
		"AGENTBOX_GH_OWNERS=culiops,CuliOps2", "AGENTBOX_GH_REAL=" + fakeGh(t, "0")}
}

// A Host session open during the upgrade from v0.87.1: its env is the old one
// for as long as it runs, so everything that env names must still work once
// CuliBox has found the session again (HostFor).
func TestHostForKeepsAnOpenSessionWorking(t *testing.T) {
	root := shortDir(t)
	dir, env := oldHostDir(t, root, "s1")
	h := hostHooks(t, root, fakeHostBroker(t))
	again := func(t *testing.T) {
		t.Helper()
		if _, got, err := h.HostFor("s1", allKinds(), nil, ""); err != nil || got != dir {
			t.Fatalf("HostFor = %s, %v; want %s", got, err, dir)
		}
	}
	again(t)
	files := func(t *testing.T) {
		t.Helper()
		got := tree(t, dir)
		for _, gone := range []string{"agentbox-env.js", "agentbox-gh.js"} {
			if _, ok := got[gone]; ok {
				t.Errorf("%s is still there", gone)
			}
		}
		// git's command is in the running session's env: that script stays, current.
		if b, _ := os.ReadFile(filepath.Join(dir, "agentbox-cred.js")); string(b) != string(clientScript) || got["agentbox-cred.js"] != 0o600 {
			t.Errorf("agentbox-cred.js (mode %v) is not the current script: %q", got["agentbox-cred.js"], b)
		}
		for name, kind := range map[string]string{"cred": "cred", "bin/agentbox-env": "env", "bin/gh": "gh"} {
			if b, _ := os.ReadFile(filepath.Join(dir, name)); string(b) != "#!/bin/sh\nexec "+shq(h.Program)+" host-helper "+kind+" \"$@\"\n" {
				t.Errorf("%s = %q", name, b)
			}
		}
		for _, kept := range []string{"mcp.json", "push-hint-shown", "gh/hosts.yml"} {
			if _, ok := got[kept]; !ok {
				t.Errorf("%s of the running session is gone", kept)
			}
		}
	}
	files(t)

	const gitAsks = "protocol=https\nhost=github.com\npath=culiops/agent-box.git\n\n"
	t.Run("agentbox-env", func(t *testing.T) {
		out, stderr, code := hostRun(t, "", env, dir+"/bin/agentbox-env", "grafana-cloud", "--", "/bin/sh", "-c", `printf %s "$FAKE_VALUE"`)
		if code != 0 || out != "value of grafana-cloud" {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
	t.Run("gh", func(t *testing.T) {
		out, stderr, code := hostRun(t, "", env, dir+"/bin/gh", "pr", "list")
		if code != 0 || out != "TOKEN=ghs_host_culiops\nARGV=pr list\n" {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
	t.Run("aws", func(t *testing.T) {
		out, stderr, code := hostRun(t, "", env, "/bin/sh", "-c", sdkCommand(t, dir, "acme-prod-read"))
		if code != 0 || !strings.Contains(out, "AKIAHOST-acme-prod-read") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
	t.Run("an MCP server", func(t *testing.T) { hostMCPAnswers(t, h, "s1", env) })
	// This session had node on its PATH: without one it had no bindings.
	t.Run("node commands it already has", func(t *testing.T) {
		needNode(t)
		env := append(slices.Clone(env), "PATH="+os.Getenv("PATH"))
		out, stderr, code := hostRun(t, gitAsks, env, "/bin/sh", "-c", "node '"+dir+"/agentbox-cred.js' github-git get")
		if code != 0 || out != "username=x-access-token\npassword=ghs_host_culiops\n" {
			t.Fatalf("git's helper: code=%d out=%q stderr=%q", code, out, stderr)
		}
		// A program that read aws-config before the upgrade and asks again.
		out, stderr, code = hostRun(t, "", env, "/bin/sh", "-c", "node '"+dir+"/agentbox-cred.js' aws acme-prod-read")
		if code != 0 || !strings.Contains(out, "AKIAHOST-acme-prod-read") {
			t.Fatalf("aws: code=%d out=%q stderr=%q", code, out, stderr)
		}
		git, err := exec.LookPath("git")
		if err != nil {
			t.Skip("git not installed")
		}
		out, stderr, code = hostRun(t, gitAsks, append([]string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}, env...), git, "credential", "fill")
		if code != 0 || !strings.Contains(out, "password=ghs_host_culiops\n") {
			t.Fatalf("git: code=%d out=%q stderr=%q", code, out, stderr)
		}
	})

	// CuliBox restarts once more: the same.
	h.ReleaseHost("s1", false)
	again(t)
	files(t)
	// A session started after the upgrade never gets a script.
	_, d2, err := h.HostFor("s2", allKinds(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	for p := range tree(t, d2) {
		if strings.HasSuffix(p, ".js") {
			t.Errorf("a new session's folder has %s", p)
		}
	}
}

// A link planted at a name HostFor writes is replaced, never written through or
// left to be run.
func TestHostForReplacesPlantedLinks(t *testing.T) {
	for _, name := range []string{"cred", "agentbox-cred.js", "agentbox-env.js", "agentbox-gh.js", "bin/agentbox-env", "bin/gh", "aws-config"} {
		for _, target := range []string{"there", "missing"} {
			t.Run(name+", target "+target, func(t *testing.T) {
				root := shortDir(t)
				h := hostHooks(t, root, nil)
				dir := filepath.Join(root, "broker", "h", HostDirName("s1"))
				if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o700); err != nil {
					t.Fatal(err)
				}
				outside := filepath.Join(root, "outside")
				if target == "there" {
					if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink(outside, filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
				if _, _, err := h.HostFor("s1", allKinds(), nil, ""); err != nil {
					t.Fatal(err)
				}
				if b, err := os.ReadFile(outside); target == "there" && string(b) != "keep" || target == "missing" && !os.IsNotExist(err) {
					t.Errorf("the link's target was written: %q, %v", b, err)
				}
				fi, err := os.Lstat(filepath.Join(dir, name))
				if name == "agentbox-env.js" || name == "agentbox-gh.js" {
					if !os.IsNotExist(err) {
						t.Errorf("%s is still there: %v, %v", name, fi, err)
					}
				} else if err != nil || !fi.Mode().IsRegular() {
					t.Errorf("%s is not a file of its own: %v, %v", name, fi, err)
				}
				if b, err := os.ReadFile(filepath.Join(dir, "agentbox-cred.js")); err == nil && string(b) != string(clientScript) {
					t.Errorf("agentbox-cred.js = %q", b)
				}
			})
		}
	}
}

// What cannot be replaced by a file refuses the start: a link where a folder
// belongs (what is behind it stays as it is) and a folder where a shim belongs.
func TestHostForRefusesAPlantedFolder(t *testing.T) {
	for _, name := range []string{"bin", "gh", "cred"} {
		t.Run(name, func(t *testing.T) {
			root := shortDir(t)
			h := hostHooks(t, root, nil)
			dir := filepath.Join(root, "broker", "h", HostDirName("s1"))
			outside := filepath.Join(root, "outside")
			for _, d := range []string{dir, outside} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			var err error
			if name == "cred" {
				err = os.Mkdir(filepath.Join(dir, name), 0o700)
			} else {
				err = os.Symlink(outside, filepath.Join(dir, name))
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := h.HostFor("s1", allKinds(), nil, ""); err == nil {
				t.Error("the start was not refused")
			}
			if got := tree(t, outside); len(got) != 0 {
				t.Errorf("written behind the link: %v", got)
			}
			if held := h.EP.Hosts.held(); len(held) != 0 {
				t.Errorf("a refused start holds its socket: %v", held)
			}
		})
	}
}

func TestHostSSHRemoteRewrittenToHTTPS(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := shortDir(t)
	h := hostHooks(t, root, nil)
	env, _, err := h.HostFor("s1", config.Bindings{GitHub: ghTwoOwners()}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []string{"git@github.com:o/r.git", "ssh://git@github.com/o/r.git"} {
		cmd := exec.Command("git", "ls-remote", "--get-url", in)
		cmd.Dir = t.TempDir()
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=/dev/null"}, env...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git ls-remote --get-url %s: %v", in, err)
		}
		if got := strings.TrimSpace(string(out)); got != "https://github.com/o/r.git" {
			t.Errorf("%s -> %s, want https://github.com/o/r.git", in, got)
		}
	}
}

func TestReleaseHostRemovesDir(t *testing.T) {
	root := shortDir(t)
	h := hostHooks(t, root, nil)
	_, dir, err := h.HostFor("s1", allKinds(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	// Daemon shutdown: the socket closes, the files stay for the reattach.
	h.ReleaseHost("s1", false)
	if _, err := os.Lstat(filepath.Join(dir, "s")); !os.IsNotExist(err) {
		t.Fatalf("socket still there after release: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "aws-config")); err != nil {
		t.Fatalf("files gone after a keep release: %v", err)
	}
	// Two references: the first end keeps the dir, the last removes it.
	for range 2 {
		if _, _, err := h.HostFor("s1", allKinds(), nil, ""); err != nil {
			t.Fatal(err)
		}
	}
	h.ReleaseHost("s1", true)
	if _, err := os.Stat(filepath.Join(dir, "s")); err != nil {
		t.Fatalf("a held session lost its socket dir: %v", err)
	}
	h.ReleaseHost("s1", true)
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("dir still there after the session ended: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "broker", "h")); err != nil {
		t.Fatalf("broker/h went with the session: %v", err)
	}
	// Ending a session never seen is a no-op.
	h.ReleaseHost("nope", true)
}

func TestSweepHostDirsKeepsLive(t *testing.T) {
	root := shortDir(t)
	h := hostHooks(t, root, nil)
	_, d1, err := h.HostFor("s1", allKinds(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	_, d2, err := h.HostFor("s2", allKinds(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	h.ReleaseHost("s1", false) // reattached below by keep only
	hostsDir := filepath.Join(root, "broker", "h")
	stale := filepath.Join(hostsDir, HostDirName("gone"))
	if err := os.MkdirAll(filepath.Join(stale, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "aws-config"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(hostsDir, "not-ours")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.SweepHostDirs([]string{"s1"})
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Errorf("stale dir survived the sweep: %v", err)
	}
	for _, d := range []string{d1, d2, other} {
		if _, err := os.Lstat(d); err != nil {
			t.Errorf("%s was swept: %v", d, err)
		}
	}
	// No broker/h at all: nothing to do.
	hostHooks(t, shortDir(t), nil).SweepHostDirs(nil)
}

// On a machine without a box layer no write window opens, so a Host session's
// aws.json says no window can be granted, at its start and at a refresh: an
// agent must not ask for what the page does not offer. The session's binding is
// not changed.
func TestHostAWSListingWithoutWindows(t *testing.T) {
	for _, noWindows := range []bool{true, false} {
		root := shortDir(t)
		h := hostHooks(t, root, nil)
		h.EP.NoWindows = noWindows
		bs := config.Bindings{AWSConns: twoConns()}
		_, dir, err := h.HostFor("s1", bs, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		check := func(when string) {
			t.Helper()
			b, err := os.ReadFile(filepath.Join(dir, AWSListFile))
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(b), `"write_capable":true`); got == noWindows {
				t.Errorf("no windows %v, %s: %s", noWindows, when, b)
			}
		}
		check("at the start")
		base := map[string]awsprobe.Result{"acme-prod-read": {State: awsprobe.Writes, Actions: []string{"s3:PutObject"},
			CheckedAt: time.Date(2026, 11, 23, 8, 0, 0, 0, time.UTC)}}
		if err := h.WriteAWSListing(bs, base); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, AWSListFile)); !strings.Contains(string(b), "s3:PutObject") {
			t.Errorf("no windows %v: not refreshed: %s", noWindows, b)
		}
		check("after a refresh")
		if bs.AWSConns[0].Elevate == nil {
			t.Fatal("the session's binding lost its write role")
		}
	}
}

func TestWriteAWSListingRefreshesHostDirs(t *testing.T) {
	root := shortDir(t)
	h := hostHooks(t, root, nil)
	bs := config.Bindings{AWSConns: twoConns()}
	other := config.Bindings{AWSConns: twoConns()[:1]}
	_, d1, err := h.HostFor("s1", bs, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	_, d2, err := h.HostFor("s2", other, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	base := map[string]awsprobe.Result{"acme-prod-read": {State: awsprobe.Writes, Actions: []string{"s3:PutObject"},
		CheckedAt: time.Date(2026, 11, 23, 8, 0, 0, 0, time.UTC)}}
	// Only Host sessions hold this binding: no binding dir, and that is fine.
	if err := h.WriteAWSListing(bs, base); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(d1, AWSListFile)); string(b) != string(AWSListing(bs.AWSConns, base)) {
		t.Errorf("host aws.json not refreshed: %s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(d2, AWSListFile)); string(b) != string(AWSListing(other.AWSConns, nil)) {
		t.Errorf("another binding's host aws.json changed: %s", b)
	}
	// aws.json only: a Host folder has no script to refresh.
	for p := range tree(t, d1) {
		if strings.HasSuffix(p, ".js") {
			t.Errorf("the refresh wrote %s into a Host folder", p)
		}
	}
	// With a box on the same binding, its dir is refreshed too.
	bdir, err := EnsureBindingDirWith(root, bs, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bdir, "agentbox-env.js"), []byte("// old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base["acme-stg-read"] = awsprobe.Result{State: awsprobe.NoneFound}
	if err := h.WriteAWSListing(bs, base); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{d1, bdir} {
		if b, _ := os.ReadFile(filepath.Join(d, AWSListFile)); string(b) != string(AWSListing(bs.AWSConns, base)) {
			t.Errorf("%s/aws.json not refreshed: %s", d, b)
		}
	}
	// The box's script too, as without a Host session (WriteAWSListing).
	if b, _ := os.ReadFile(filepath.Join(bdir, "agentbox-env.js")); string(b) != string(envScript) {
		t.Errorf("the box's agentbox-env.js was not refreshed: %q", b)
	}
	// An ended session's dir is not recreated.
	h.ReleaseHost("s1", true)
	if err := h.WriteAWSListing(bs, base); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(d1); !os.IsNotExist(err) {
		t.Errorf("an ended session's dir came back: %v", err)
	}
	// No box and no Host session: the box's error, unchanged.
	if err := h.WriteAWSListing(config.Bindings{AWSConns: twoConns()[1:]}, nil); err == nil {
		t.Error("no dir at all, no error")
	}
}

// fakeHostBroker serves a host socket the way the broker answers a Host
// session: AWS credentials AKIAHOST-<connection>, a GitHub token per owner, and
// a value per token entry, in FAKE_VALUE.
func fakeHostBroker(t *testing.T) func(net.Listener) {
	return func(l net.Listener) {
		mux := http.NewServeMux()
		mux.HandleFunc("/v1/credentials", func(w http.ResponseWriter, r *http.Request) {
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(map[string]any{"Version": 1, "AccessKeyId": "AKIAHOST-" + body["name"], "SecretAccessKey": "s", "SessionToken": "t"})
		})
		mux.HandleFunc("/v1/static/token", func(w http.ResponseWriter, r *http.Request) {
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(map[string]any{"value": "value of " + body["name"], "env": []string{"FAKE_VALUE"}})
		})
		mux.HandleFunc("/v1/github/token", func(w http.ResponseWriter, r *http.Request) {
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(map[string]string{"token": "ghs_host_" + body["owner"], "expires_at": "2027-01-15T08:15:00Z"})
		})
		srv := &http.Server{Handler: mux, BaseContext: BaseContext}
		go srv.Serve(l)
		t.Cleanup(func() { srv.Close() })
	}
}

// The user's ~/.aws/credentials comes before credential_process in the SDKs'
// order: a [default] or a section named like a connection would silently
// replace the broker. A Host session points the SDKs at its own empty file.
func TestHostUserAWSCredentialsDoNotWin(t *testing.T) {
	home := shortDir(t)
	if err := os.MkdirAll(filepath.Join(home, ".aws"), 0o700); err != nil {
		t.Fatal(err)
	}
	creds := "[default]\naws_access_key_id = AKIAUSERDEFAULT\naws_secret_access_key = u\n\n" +
		"[acme-prod-read]\naws_access_key_id = AKIAUSERCONN\naws_secret_access_key = u\n"
	if err := os.WriteFile(filepath.Join(home, ".aws", "credentials"), []byte(creds), 0o600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, ".local", "share", "culibox")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	h := hostHooks(t, root, fakeHostBroker(t))
	for _, bs := range []config.Bindings{{AWS: binding()}, {AWSConns: twoConns()}} {
		env, dir, err := h.HostFor("s-"+bs.Hash(), bs, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		if v, ok := envHas(env, "AWS_SHARED_CREDENTIALS_FILE"); !ok || v != dir+"/aws-credentials" || strings.HasPrefix(v, filepath.Join(home, ".aws")) {
			t.Fatalf("AWS_SHARED_CREDENTIALS_FILE = %q (set %v), want %s/aws-credentials", v, ok, dir)
		}
	}
	if _, err := exec.LookPath("aws"); err != nil {
		t.Skip("aws CLI not installed: only the env was checked")
	}
	env, _, err := h.HostFor("s-conns", config.Bindings{AWSConns: twoConns()}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		cmd := exec.Command("aws", append([]string{"configure", "export-credentials", "--format", "process"}, args...)...)
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, TokenEnv + "=sess-tok",
			"AWS_EC2_METADATA_DISABLED=true"}, env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := run("--profile", "acme-prod-read")
	if err != nil || !strings.Contains(out, "AKIAHOST") || strings.Contains(out, "AKIAUSER") {
		t.Fatalf("named connection: %v\n%s", err, out)
	}
	// Several connections and no AWS_PROFILE: [default] is CuliBox's guidance
	// profile, never the user's static key.
	if out, _ := run(); strings.Contains(out, "AKIAUSER") {
		t.Fatalf("[default] resolved to the user's key:\n%s", out)
	}
}

// git asks every credential.helper in config order (system, global, local,
// env) until one answers: a user's osxkeychain/store/manager would answer for
// github.com before the broker. Host resets the github.com helper list first.
func TestHostGitHelperResetsUserHelpers(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	h := hostHooks(t, shortDir(t), fakeHostBroker(t))
	env, _, err := h.HostFor("s1", config.Bindings{GitHub: ghTwoOwners()}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	const userHelper = "!f() { echo username=me; echo password=USER-TOKEN; }; f"
	for _, key := range []string{"credential.helper", "credential.https://github.com.helper"} {
		global := filepath.Join(t.TempDir(), "gitconfig")
		if out, err := exec.Command("git", "config", "--file", global, key, userHelper).CombinedOutput(); err != nil {
			t.Fatalf("git config: %v %s", err, out)
		}
		fill := func(extra ...string) string {
			cmd := exec.Command("git", "credential", "fill")
			cmd.Dir = t.TempDir()
			cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1",
				"GIT_CONFIG_GLOBAL=" + global, "GIT_TERMINAL_PROMPT=0"}, extra...)
			cmd.Stdin = strings.NewReader("protocol=https\nhost=github.com\npath=culiops/agent-box.git\n\n")
			out, _ := cmd.CombinedOutput()
			return string(out)
		}
		// The competing helper does answer without the Host env: the test can fail.
		if out := fill(); !strings.Contains(out, "password=USER-TOKEN") {
			t.Fatalf("%s: the user's helper did not answer on its own:\n%s", key, out)
		}
		out := fill(append([]string{TokenEnv + "=sess-tok"}, env...)...)
		if !strings.Contains(out, "password=ghs_host_culiops") || strings.Contains(out, "USER-TOKEN") {
			t.Errorf("%s: git credential fill on Host gave:\n%s", key, out)
		}
	}
}

func TestWriteHostMCP(t *testing.T) {
	root := shortDir(t)
	h := hostHooks(t, root, nil)
	_, dir, err := h.HostFor("s1", allKinds(), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := h.WriteHostMCP("s1", []byte(`{"mcpServers":{}}`)); err != nil || got != filepath.Join(dir, "mcp.json") {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "mcp.json")
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mcp.json: %v, %v", fi, err)
	}
	if b, _ := os.ReadFile(p); string(b) != `{"mcpServers":{}}` {
		t.Fatalf("mcp.json = %q", b)
	}
	// A symlink planted at the name is replaced, never written through.
	outside := filepath.Join(root, "outside")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, p); err != nil {
		t.Fatal(err)
	}
	if _, err := h.WriteHostMCP("s1", []byte("new")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Fatalf("the write went through a symlink: %q", b)
	}
	// The session's own re-attach runs HostFor again: the config its running
	// agent was started with stays.
	h.ReleaseHost("s1", false)
	if _, _, err := h.HostFor("s1", allKinds(), nil, ""); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "new" {
		t.Fatalf("mcp.json after HostFor = %q, %v", b, err)
	}
	// The dir's end takes it along.
	h.ReleaseHost("s1", true)
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		t.Fatalf("mcp.json outlived its dir: %v", err)
	}
}

func TestWriteHostMCPNeedsItsDir(t *testing.T) {
	h := hostHooks(t, shortDir(t), nil)
	if _, err := h.WriteHostMCP("nobody", []byte("{}")); err == nil {
		t.Fatal("wrote an MCP config for a session with no dir")
	}
}

// #375: only a Host session that takes AWS from this machine's login keeps the
// user's AWS names; every other bound Host session strips them as before.
func TestHostStripEnvPerKind(t *testing.T) {
	h := Hooks{}
	awsNames := []string{"AWS_PROFILE", "AWS_ACCESS_KEY_ID", "AWS_CONFIG_FILE", "TF_CLI_ARGS_plan"}
	always := []string{"AGENTBOX_BROKER", TokenEnv, HostDirEnv, GHRealEnv}
	has := func(s []string, names ...string) bool {
		for _, n := range names {
			if !slices.Contains(s, n) {
				return false
			}
		}
		return true
	}
	hasAny := func(s []string, names ...string) bool {
		for _, n := range names {
			if slices.Contains(s, n) {
				return true
			}
		}
		return false
	}
	for name, bs := range map[string]config.Bindings{
		"github only": {GitHub: ghTwoOwners()},
		"aws only":    {AWSConns: twoConns()},
		"tokens only": {Tokens: []config.StaticToken{{Name: "t"}}},
	} {
		s := h.HostStripEnv(bs, false)
		if !has(s, awsNames...) || !has(s, always...) {
			t.Errorf("%s, keepAWS=false: strip %v lacks an AWS or always name", name, s)
		}
		if got := slices.Contains(s, "GH_TOKEN"); got != (bs.GitHub != nil) {
			t.Errorf("%s: GH_TOKEN stripped = %v", name, got)
		}
	}
	s := h.HostStripEnv(config.Bindings{GitHub: ghTwoOwners()}, true)
	if hasAny(s, awsNames...) || hasAny(s, StaticCredEnv...) || !slices.Contains(s, "GH_TOKEN") || !has(s, always...) {
		t.Errorf("keepAWS with GitHub bound: strip = %v", s)
	}
	s = h.HostStripEnv(config.Bindings{Tokens: []config.StaticToken{{Name: "t"}}}, true)
	if hasAny(s, awsNames...) || slices.Contains(s, "GH_TOKEN") || !has(s, always...) {
		t.Errorf("keepAWS, tokens only: strip = %v", s)
	}
	// The box list is unchanged.
	want := append(slices.Clone(StaticCredEnv), "AWS_CONFIG_FILE", "AWS_PROFILE", "AWS_DEFAULT_PROFILE",
		"AWS_REGION", "AWS_DEFAULT_REGION", "AGENTBOX_BROKER", TokenEnv, "TF_CLI_ARGS_plan")
	got := StripEnv()
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("StripEnv = %v, want %v", got, want)
	}
}
