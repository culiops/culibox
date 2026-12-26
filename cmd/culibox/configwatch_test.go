package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credfile"
)

// writeCfg writes body to path and moves its mtime on by n seconds so a
// same-size edit is still seen as a change (a real editor's save is later).
func writeCfg(t *testing.T, path, body string, n int) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Duration(n) * time.Second)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestConfigWatchUnchanged(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	writeCfg(t, p, `{"env_label":"a","port":8080}`, 0)
	st := newConfigWatch(p, true).State()
	if st.Changed == nil || len(st.Changed) != 0 || st.Error != "" {
		t.Fatalf("state = %+v, want empty changed and no error", st)
	}
	if st.Restart != "culibox service restart" {
		t.Fatalf("service restart = %q", st.Restart)
	}
	if st := newConfigWatch(p, false).State(); st.Restart != "" {
		t.Fatalf("hand-run restart = %q, want empty", st.Restart)
	}
}

func TestConfigWatchChangedKeys(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	writeCfg(t, p, `{"env_label":"a","env_color":"red","port":8080}`, 0)
	w := newConfigWatch(p, false)
	// edit env_label, remove port, add default_runtime.
	writeCfg(t, p, `{"env_label":"b","env_color":"red","default_runtime":"box"}`, 2)
	st := w.State()
	want := []string{"default_runtime", "env_label", "port"}
	if !reflect.DeepEqual(st.Changed, want) || st.Error != "" {
		t.Fatalf("state = %+v, want changed %v", st, want)
	}
	// Putting everything back is no change any more.
	writeCfg(t, p, `{"env_label":"a","env_color":"red","port":8080}`, 4)
	if st := w.State(); len(st.Changed) != 0 || st.Error != "" {
		t.Fatalf("after revert: %+v", st)
	}
}

func TestConfigWatchFormattingOnly(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	writeCfg(t, p, `{"env_label":"a","github_apps":[{"name":"x","id":1}],"port":8080}`, 0)
	w := newConfigWatch(p, false)
	writeCfg(t, p, "{\n  \"port\": 8080,\n  \"github_apps\": [ { \"name\": \"x\",\n \"id\": 1 } ],\n  \"env_label\": \"a\"\n}\n", 2)
	if st := w.State(); len(st.Changed) != 0 || st.Error != "" {
		t.Fatalf("a re-indent and key reorder reported %+v", st)
	}
}

func TestConfigWatchInvalid(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	writeCfg(t, p, `{"env_label":"a","port":8080}`, 0)
	w := newConfigWatch(p, true)

	writeCfg(t, p, `{"env_label":"a",`, 2)
	st := w.State()
	if st.Error == "" || len(st.Error) > 300 || len(st.Changed) != 0 {
		t.Fatalf("broken JSON: %+v", st)
	}

	// Valid JSON that config.Load rejects, with a secret-looking value that
	// must never come back.
	writeCfg(t, p, `{"allow_public":"hunter2-secret-value"}`, 4)
	st = w.State()
	if st.Error == "" || len(st.Error) > 300 || len(st.Changed) != 0 {
		t.Fatalf("rejected value: %+v", st)
	}
	if strings.Contains(st.Error, "hunter2") {
		t.Fatalf("the error leaks a config value: %q", st.Error)
	}

	// A very long error is capped.
	writeCfg(t, p, `{"`+strings.Repeat("k", 2000)+`":`, 6)
	if st := w.State(); st.Error == "" || len([]rune(st.Error)) > 300 {
		t.Fatalf("long error: %d chars", len([]rune(st.Error)))
	}

	// Fixing the file clears the error and reports the real change.
	writeCfg(t, p, `{"env_label":"b","port":8080}`, 8)
	if st := w.State(); st.Error != "" || !reflect.DeepEqual(st.Changed, []string{"env_label"}) {
		t.Fatalf("fixed: %+v", st)
	}
}

func TestConfigWatchFileCreatedOrRemoved(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	w := newConfigWatch(p, false) // absent at start
	if st := w.State(); len(st.Changed) != 0 || st.Error != "" {
		t.Fatalf("absent file: %+v", st)
	}
	writeCfg(t, p, `{"env_label":"a","port":8080}`, 0)
	if st := w.State(); !reflect.DeepEqual(st.Changed, []string{"env_label", "port"}) || st.Error != "" {
		t.Fatalf("created: %+v", st)
	}

	p2 := filepath.Join(t.TempDir(), "config.json")
	writeCfg(t, p2, `{"b":1,"a":2}`, 0)
	w2 := newConfigWatch(p2, false)
	if err := os.Remove(p2); err != nil {
		t.Fatal(err)
	}
	if st := w2.State(); !reflect.DeepEqual(st.Changed, []string{"a", "b"}) || st.Error != "" {
		t.Fatalf("removed: %+v", st)
	}
}

func TestConfigWatchStatOnly(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	writeCfg(t, p, `{"env_label":"a"}`, 0)
	w := newConfigWatch(p, false)
	reads := 0
	real := w.readFile
	w.readFile = func(name string) ([]byte, error) { reads++; return real(name) }
	for i := 0; i < 5; i++ {
		w.State()
	}
	if reads != 0 {
		t.Fatalf("an untouched file was read %d times", reads)
	}
	writeCfg(t, p, `{"env_label":"b"}`, 2)
	w.State()
	w.State()
	if reads != 1 {
		t.Fatalf("a changed file was read %d times, want 1", reads)
	}
}

// validCfg is a config serve starts with: one agent and a loopback bind.
const validCfg = `{"bind_addr":"127.0.0.1:8899","agents":[{"name":"a","bin":"claude"}]}`

// startWatch is a watch with the start's check, as serve builds it: the
// file is not an explicit -config, the data root is root.
func startWatch(t *testing.T, p, root string) *configWatch {
	t.Helper()
	w := newConfigWatch(p, false)
	w.useStartChecker(newStartChecker(false, root, t.TempDir(), root))
	return w
}

// A file that parses but would not start is an error, not a "changed, restart
// to apply" banner (#389); fixing it names the key again.
func TestConfigWatchRejectsWhatStartRefuses(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "config.json")
	writeCfg(t, p, validCfg, 0)
	w := startWatch(t, p, root)

	bad := []struct{ name, body, field string }{
		{"unknown runtime", `{"bind_addr":"127.0.0.1:8899","default_runtime":"bogus","agents":[{"name":"a","bin":"claude"}]}`, "default_runtime"},
		{"public bind", `{"bind_addr":"0.0.0.0:8899","agents":[{"name":"a","bin":"claude"}]}`, "bind_addr"},
		{"no agents", `{"bind_addr":"127.0.0.1:8899"}`, "agent"},
		{"undefined credential", `{"bind_addr":"127.0.0.1:8899","agents":[{"name":"a","bin":"claude","runtime":"box","tokens":["svc"]}]}`, "svc"},
	}
	for i, tc := range bad {
		writeCfg(t, p, tc.body, 2*(i+1))
		st := w.State()
		if st.Error == "" || !strings.Contains(st.Error, tc.field) || len(st.Changed) != 0 {
			t.Fatalf("%s: state = %+v, want an error naming %q and no changed keys", tc.name, st, tc.field)
		}
	}
	writeCfg(t, p, `{"bind_addr":"127.0.0.1:8899","default_runtime":"box","agents":[{"name":"a","bin":"claude"}]}`, 20)
	if st := w.State(); st.Error != "" || !reflect.DeepEqual(st.Changed, []string{"default_runtime"}) {
		t.Fatalf("fixed: %+v", st)
	}
}

// credentials.json joins the seeds before validation, as at boot: a profile
// naming a web entry is fine while the entry exists, and a reference to an
// entry that was skipped at load is tolerated (a boot warning, not a failure).
func TestConfigWatchCredentialsMerged(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "config.json")
	writeCfg(t, p, validCfg, 0)
	w := startWatch(t, p, root)
	bound := `{"bind_addr":"127.0.0.1:8899","agents":[{"name":"a","bin":"claude","runtime":"box","tokens":["svc"]}]}`

	// The web entry exists: no error.
	if err := credfile.Save(root, credfile.File{StaticTokens: []config.StaticToken{{
		Name:   "svc",
		Value:  config.KeyRef{Type: "store", ID: "v1"},
		Env:    []string{"SVC_TOKEN"},
		Egress: []config.TokenEgress{{Host: "api.example.com"}},
	}}}); err != nil {
		t.Fatal(err)
	}
	writeCfg(t, p, bound, 2)
	if st := w.State(); st.Error != "" || !reflect.DeepEqual(st.Changed, []string{"agents"}) {
		t.Fatalf("bound to an existing web entry: %+v", st)
	}

	// The entry is invalid, so it is skipped at load: the start warns and goes
	// on, so the banner shows no error.
	if err := credfile.Save(root, credfile.File{StaticTokens: []config.StaticToken{{Name: "svc"}}}); err != nil {
		t.Fatal(err)
	}
	writeCfg(t, p, strings.Replace(bound, `"claude"`, `"claude","env":{"X":"1"}`, 1), 4)
	if st := w.State(); st.Error != "" {
		t.Fatalf("bound to a skipped web entry: %+v", st)
	}

	// A name no entry ever had stays an error.
	writeCfg(t, p, strings.Replace(bound, `"svc"`, `"nope"`, 1), 6)
	if st := w.State(); st.Error == "" || !strings.Contains(st.Error, "nope") {
		t.Fatalf("bound to nothing: %+v", st)
	}
}

// The watch evaluates on every change; boot's credentials log lines (a skipped
// entry, a seed's full_access_ack) must not repeat each time.
func TestConfigWatchCheckIsQuiet(t *testing.T) {
	var buf strings.Builder
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	root := t.TempDir()
	p := filepath.Join(root, "config.json")
	writeCfg(t, p, validCfg, 0)
	w := startWatch(t, p, root)
	if err := credfile.Save(root, credfile.File{StaticTokens: []config.StaticToken{{Name: "svc"}}}); err != nil {
		t.Fatal(err)
	}
	writeCfg(t, p, `{"bind_addr":"127.0.0.1:8899","agents":[{"name":"a","bin":"claude"}],`+
		`"aws_connections":[{"name":"acct","source_profile":"p","region":"us-east-1","full_access_ack":{"at":"2026-01-01T00:00:00Z","by":"x"}}]}`, 2)
	w.State()
	if buf.Len() != 0 {
		t.Fatalf("the check logged: %q", buf.String())
	}
}

// A file that someone else can write is refused at start (checkOwned), except
// an explicit -config, which Resolve loads without that check.
func TestConfigWatchRefusesWritableByOthers(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "config.json")
	writeCfg(t, p, validCfg, 0)
	w := startWatch(t, p, root)
	explicit := newConfigWatch(p, false)
	explicit.useStartChecker(newStartChecker(true, root, t.TempDir(), root))

	if err := os.Chmod(p, 0o666); err != nil {
		t.Fatal(err)
	}
	st := w.State()
	if st.Error == "" || !strings.Contains(st.Error, "writable by others") {
		t.Fatalf("group/world-writable file: %+v", st)
	}
	if st := explicit.State(); st.Error != "" {
		t.Fatalf("explicit -config: %+v, want no ownership check", st)
	}
	// chmod moves neither mtime nor size; fixing the mode clears the error.
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	if st := w.State(); st.Error != "" {
		t.Fatalf("after chmod go-w: %+v", st)
	}
}

// The error names the field and never repeats a value from the file: every
// failing field below holds a secret-looking literal.
func TestConfigWatchErrorNeverEchoesAValue(t *testing.T) {
	const lit = "S3CRET-lit"
	agent := `"agents":[{"name":"a","bin":"claude"}]`
	tok := func(extra string) string {
		return `"static_tokens":[{"name":"svc","value":{"type":"store","id":"v1"},"env":["SVC_TOKEN"],` + extra + `}]`
	}
	hosts := `"egress":[{"host":"api.example.com"}]`
	cases := []struct{ name, body, field string }{
		{"default_runtime", `"default_runtime":"` + lit + `",` + agent, "default_runtime"},
		{"box_image", `"box_image":"-` + lit + `",` + agent, "box_image"},
		{"box_image char", `"box_image":"a b` + lit + `",` + agent, "box_image"},
		{"box_tmp_size", `"box_tmp_size":"` + lit + `",` + agent, "box_tmp_size"},
		{"box_memory", `"box_memory":"` + lit + `",` + agent, "box_memory"},
		{"unlock_ttl", `"store":{"unlock_ttl":"` + lit + `"},` + agent, "unlock_ttl"},
		{"allowed_hosts", `"allowed_hosts":["` + lit + `/x"],` + agent, "allowed_hosts"},
		{"abduco_socket_dir", `"abduco_socket_dir":"` + lit + `",` + agent, "abduco_socket_dir"},
		{"secret_sources type", `"secret_sources":[{"type":"` + lit + `"}],` + agent, "secret_source"},
		{"agent base", `"agents":[{"name":"a","bin":"claude","base":"` + lit + `"}]`, "base"},
		{"agent runtime", `"agents":[{"name":"a","bin":"claude","runtime":"` + lit + `"}]`, "runtime"},
		{"option tier", agent + `,"options":[{"key":"k","type":"bool","flag":"--k","tier":"` + lit + `"}]`, "tier"},
		{"option type", agent + `,"options":[{"key":"k","type":"` + lit + `","flag":"--k"}]`, "type"},
		{"token command", agent + `,` + tok(hosts+`,"mcp":{"server":"s","command":"${`+lit+`}"}`), "command"},
		{"token arg", agent + `,` + tok(hosts+`,"mcp":{"server":"s","command":"c","args":["${`+lit+`}"]}`), "arg"},
		{"token cidr", agent + `,` + tok(`"egress":[{"host":"api.example.com","private":true,"cidr":"`+lit+`"}]`), "cidr"},
		{"token server", agent + `,` + tok(hosts+`,"mcp":{"server":"`+lit+`","command":"c"}`), "server"},
		{"github client_id", agent + `,"github_apps":[{"name":"gh","client_id":"` + lit + ` x","private_key":{"type":"file","path":"/k.pem"}}]`, "client_id"},
		{"github key path", agent + `,"github_apps":[{"name":"gh","client_id":"Iv1","private_key":{"type":"file","path":"` + lit + `"}}]`, "path"},
		{"github key type", agent + `,"github_apps":[{"name":"gh","client_id":"Iv1","private_key":{"type":"` + lit + `"}}]`, "type"},
		{"egress_allow", `"agents":[{"name":"a","bin":"claude","runtime":"box","egress_allow":["` + lit + `/x"]}]`, "egress_allow"},
		{"github owner token", `"agents":[{"name":"a","bin":"claude","runtime":"box","github":{"owners":[{"owner":"o","token":"ghp_` + lit + `abcDEF","repos":["r"]}]}}]`, "token"},
		{"profile tokens list", `"agents":[{"name":"a","bin":"claude","runtime":"box","tokens":["ghp_` + lit + `abcDEF"]}]`, "tokens"},
		{"github owner app", `"agents":[{"name":"a","bin":"claude","runtime":"box","github":{"owners":[{"owner":"o","app":"ghp_` + lit + `abcDEF","repos":["r"]}]}}]`, "app"},
		{"aws_connections list", `"agents":[{"name":"a","bin":"claude","runtime":"box","aws_connections":["ghp_` + lit + `abcDEF"]}]`, "aws_connections"},
		{"env key named token", `"default_runtime":"` + lit + `x","agents":[{"name":"a","bin":"claude","env":{"token":"` + lit + `x"}}]`, "default_runtime"},
		{"unmarshal type", `"allow_public":"` + lit + `",` + agent, "allow_public"},
	}
	for i, tc := range cases {
		root := t.TempDir()
		p := filepath.Join(root, "config.json")
		writeCfg(t, p, validCfg, 0)
		w := startWatch(t, p, root)
		writeCfg(t, p, `{"bind_addr":"127.0.0.1:8899",`+tc.body+`}`, 2+i)
		st := w.State()
		if st.Error == "" {
			t.Errorf("%s: no error, the case does not fail validation", tc.name)
			continue
		}
		if strings.Contains(st.Error, "S3CRET") {
			t.Errorf("%s: the error leaks the value: %q", tc.name, st.Error)
		}
		if !strings.Contains(st.Error, tc.field) {
			t.Errorf("%s: the error does not name %q: %q", tc.name, tc.field, st.Error)
		}
	}
}

// The watch and the start share their code, so a file gets the same verdict
// from both. Each file below is run through Resolve + mergeCredentials +
// validateBoot, as serve does, and through the watch's check.
func TestConfigWatchCheckMatchesStart(t *testing.T) {
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	files := map[string]string{
		"valid":      validCfg,
		"public":     `{"bind_addr":"0.0.0.0:8899","agents":[{"name":"a","bin":"claude"}]}`,
		"no agents":  `{"bind_addr":"127.0.0.1:8899"}`,
		"unbound":    `{"bind_addr":"127.0.0.1:8899","agents":[{"name":"a","bin":"claude","runtime":"box","tokens":["nope"]}]}`,
		"dup agent":  `{"bind_addr":"127.0.0.1:8899","agents":[{"name":"a","bin":"claude"},{"name":"a","bin":"x"}]}`,
		"port clash": `{"bind_addr":"127.0.0.1:8899","broker_port":9000,"egress_port":9000,"agents":[{"name":"a","bin":"claude"}]}`,
		"parse":      `{"bind_addr":`,
	}
	// "mode666" is a file others can write: refused when serve found it,
	// accepted as an explicit -config.
	files["mode666"] = validCfg
	for _, explicit := range []bool{true, false} {
		for name, body := range files {
			root := t.TempDir()
			home := t.TempDir()
			// t.TempDir makes its folders 0777 less the umask: under umask 002 the
			// start refuses a data root others can write before it reads the file,
			// a check about the folder, not the config, that the watch leaves to
			// the start. Private folders, as a data root is.
			for _, d := range []string{root, home} {
				if err := os.Chmod(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			p := filepath.Join(root, "config.json")
			writeCfg(t, p, body, 0)
			if name == "mode666" {
				if err := os.Chmod(p, 0o666); err != nil {
					t.Fatal(err)
				}
			}

			// explicit: -config p. Otherwise serve finds <root>/config.json
			// (the root is CULIBOX_HOME).
			arg := ""
			if explicit {
				arg = p
			}
			cfg, _, err := config.Resolve(arg, explicit, home, "", root)
			if err == nil {
				merged, cred := mergeCredentials(cfg, home)
				_, err = cred.validateBoot(merged)
			}
			want := err
			got := newStartChecker(explicit, root, home, root).Check(p)
			if (want == nil) != (got == nil) {
				t.Errorf("%s (explicit=%v): start says %v, the watch says %v", name, explicit, want, got)
				continue
			}
			// The watch takes the quoted values out of the text; the rest is the same.
			blank := func(e error) string { return quotedString.ReplaceAllString(e.Error(), `"…"`) }
			if want != nil && blank(got) != blank(want) {
				t.Errorf("%s (explicit=%v): start says %q, the watch says %q", name, explicit, want, got)
			}
		}
	}
}

// The exact text of a scrubbed message: values hidden, the field, the fixed
// vocabulary and the entry names kept.
func TestConfigWatchScrubbedMessages(t *testing.T) {
	cases := []struct{ name, body, want string }{
		{"runtime",
			`"default_runtime":"bogus","agents":[{"name":"a","bin":"claude"}]`,
			`config: invalid default_runtime "…" (want box|host)`},
		{"box_only on host keeps the vocabulary",
			`"agents":[{"name":"a","bin":"claude","box_only":true,"runtime":"host"}]`,
			`config: agent "a": box_only cannot be combined with runtime "host"; remove one`},
		{"undefined token keeps its name",
			`"agents":[{"name":"a","bin":"claude","runtime":"box","tokens":["svc"]}]`,
			`config: agent "a": tokens[0] "svc" is not defined in static_tokens`},
		{"undefined App keeps its name",
			`"agents":[{"name":"a","bin":"claude","runtime":"box","github":{"owners":[{"owner":"o","app":"my-app","repos":["r"]}]}}]`,
			`config: agent "a": github.owners[0].app "my-app" is not defined in github_apps`},
		{"a permission for apps keeps its word",
			`"agents":[{"name":"a","bin":"claude","runtime":"box","github":{"owners":[{"owner":"o","token":"svc","repos":["r"]}],"app_permissions":{"vulnerability_alerts":"write"}}}]`,
			`config: agent "a": github.app_permissions: "vulnerability_alerts" cannot be "write": an app may only "read"`},
		{"bind",
			`"agents":[{"name":"a","bin":"claude"}],"bind_addr":"0.0.0.0:8899"`,
			`config: bind_addr "…" binds all interfaces; set allow_public to override`},
	}
	for i, tc := range cases {
		root := t.TempDir()
		p := filepath.Join(root, "config.json")
		writeCfg(t, p, validCfg, 0)
		w := startWatch(t, p, root)
		body := `{"bind_addr":"127.0.0.1:8899",` + tc.body + `}`
		if strings.Contains(tc.body, `"bind_addr"`) {
			body = `{` + tc.body + `}`
		}
		writeCfg(t, p, body, 2+i)
		if st := w.State(); st.Error != tc.want {
			t.Errorf("%s:\n got  %q\n want %q", tc.name, st.Error, tc.want)
		}
	}
}

// The verdict depends on credentials.json too: an entry added or removed there
// alone (the Credentials screen) flips the banner without a config.json edit.
func TestConfigWatchNoticesCredentialsFile(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "config.json")
	writeCfg(t, p, validCfg, 0)
	w := startWatch(t, p, root)
	// A binding to an entry that does not exist yet: the restart would fail.
	writeCfg(t, p, `{"bind_addr":"127.0.0.1:8899","agents":[{"name":"a","bin":"claude","runtime":"box","tokens":["svc"]}]}`, 2)
	if st := w.State(); st.Error == "" {
		t.Fatalf("undefined entry: %+v", st)
	}
	// The user creates it on the Credentials screen: config.json is untouched.
	entry := credfile.File{StaticTokens: []config.StaticToken{{
		Name:   "svc",
		Value:  config.KeyRef{Type: "store", ID: "v1"},
		Env:    []string{"SVC_TOKEN"},
		Egress: []config.TokenEgress{{Host: "api.example.com"}},
	}}}
	if err := credfile.Save(root, entry); err != nil {
		t.Fatal(err)
	}
	if st := w.State(); st.Error != "" || !reflect.DeepEqual(st.Changed, []string{"agents"}) {
		t.Fatalf("entry created: %+v, want no error and agents changed", st)
	}
	// And deletes it again: the restart would fail again.
	if err := os.Remove(credfile.Path(root)); err != nil {
		t.Fatal(err)
	}
	if st := w.State(); st.Error == "" {
		t.Fatalf("entry removed: %+v, want the error back", st)
	}
}

// A data_dir change in config.json moves the credentials.json that counts.
func TestConfigWatchFollowsDataDir(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	p := filepath.Join(root, "config.json")
	writeCfg(t, p, validCfg, 0)
	w := startWatch(t, p, root)
	body := `{"bind_addr":"127.0.0.1:8899","data_dir":"` + other + `","agents":[{"name":"a","bin":"claude","runtime":"box","tokens":["svc"]}]}`
	writeCfg(t, p, body, 2)
	if st := w.State(); st.Error == "" {
		t.Fatalf("undefined entry: %+v", st)
	}
	if err := credfile.Save(other, credfile.File{StaticTokens: []config.StaticToken{{
		Name:   "svc",
		Value:  config.KeyRef{Type: "store", ID: "v1"},
		Env:    []string{"SVC_TOKEN"},
		Egress: []config.TokenEgress{{Host: "api.example.com"}},
	}}}); err != nil {
		t.Fatal(err)
	}
	if st := w.State(); st.Error != "" {
		t.Fatalf("entry in the new data dir: %+v", st)
	}
	// The stamp has settled on the new data dir: a later write to its
	// credentials.json is noticed too (the entry goes away again).
	w.State()
	if err := os.Remove(credfile.Path(other)); err != nil {
		t.Fatal(err)
	}
	if st := w.State(); st.Error == "" {
		t.Fatalf("entry removed from the new data dir: %+v", st)
	}
}

// A removed explicit -config file fails a restart, so the banner says so; a
// found candidate that is removed falls back at the next start (no error).
func TestConfigWatchRemovedFile(t *testing.T) {
	for _, explicit := range []bool{true, false} {
		root := t.TempDir()
		p := filepath.Join(root, "config.json")
		writeCfg(t, p, validCfg, 0)
		w := newConfigWatch(p, false)
		w.useStartChecker(newStartChecker(explicit, root, t.TempDir(), root))
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		st := w.State()
		if explicit && (st.Error == "" || len(st.Changed) != 0) {
			t.Errorf("explicit, removed: %+v, want an error", st)
		}
		if !explicit && (st.Error != "" || len(st.Changed) == 0) {
			t.Errorf("found candidate, removed: %+v, want changed keys and no error", st)
		}
	}
}

// A reference that nothing defines and that is hex-shaped (16 or more) is
// hidden; a short name a person typed still shows. The general rule, for any
// letters, is TestConfigWatchHidesLongUndefinedReferences.
func TestConfigWatchHidesKeyShapedReferences(t *testing.T) {
	const hex40 = "0123456789abcdef0123456789abcdef01234567"
	const uuid = "3f1c2a9e-8b7d-4c6e-9a2f-1b2c3d4e5f60"
	cases := []struct{ name, agent, want string }{
		{"hex token in tokens", `"tokens":["` + hex40 + `"]`, `config: agent "a": tokens[0] "…" is not defined in static_tokens`},
		{"uuid in aws_connections", `"aws_connections":["` + uuid + `"]`, `config: agent "a": aws_connections[0] "…" is not defined in aws_connections`},
		{"hex in github owner token", `"github":{"owners":[{"owner":"o","token":"` + hex40 + `","repos":["r"]}]}`, `config: agent "a": github.owners[0].token "…" is not defined in static_tokens`},
		{"short name", `"tokens":["svc"]`, `config: agent "a": tokens[0] "svc" is not defined in static_tokens`},
		{"long name with letters is hidden", `"tokens":["grafana-production-readonly"]`, `config: agent "a": tokens[0] "…" is not defined in static_tokens`},
	}
	for i, tc := range cases {
		root := t.TempDir()
		p := filepath.Join(root, "config.json")
		writeCfg(t, p, validCfg, 0)
		w := startWatch(t, p, root)
		writeCfg(t, p, `{"bind_addr":"127.0.0.1:8899","agents":[{"name":"a","bin":"claude","runtime":"box",`+tc.agent+`}]}`, 2+i)
		if st := w.State(); st.Error != tc.want {
			t.Errorf("%s:\n got  %q\n want %q", tc.name, st.Error, tc.want)
		}
	}
	// A key-shaped name that an entry defines is a name, and shows.
	if got := scrubMessage(`tokens[0] "`+hex40+`" is`, config.Config{
		StaticTokens: []config.StaticToken{{Name: hex40}},
		Agents:       []config.AgentConfig{{Name: "a", Tokens: []string{hex40}}},
	}); !strings.Contains(got, hex40) {
		t.Errorf("a defined key-shaped name was hidden: %q", got)
	}
}

// An undefined reference is quoted only when it is short (below refShownBelow
// runes): a longer one may be a pasted key, whatever its letters (#389). The
// hidden message still names the profile, the field and the index.
func TestConfigWatchHidesLongUndefinedReferences(t *testing.T) {
	// None of these is hex-only, so the old hex-and-hyphen rule showed them.
	secrets := []string{
		"deadbeefdeadbeefdeadbeef-prod",
		"key-live-4f9a2c1b7e3d",
		"correct-horse-battery-staple",
		"grafana-production-readonly",
	}
	hosts := `"egress":[{"host":"api.example.com"}]`
	agent := func(fields string) string {
		return `"agents":[{"name":"a","bin":"claude","runtime":"box",` + fields + `}]`
	}
	type site struct {
		name, body, want string // want has %s where the reference is quoted
	}
	sites := func(v string) []site {
		return []site{
			{"tokens", agent(`"tokens":["` + v + `"]`),
				`config: agent "a": tokens[0] %s is not defined in static_tokens`},
			{"aws_connections", agent(`"aws_connections":["` + v + `"]`),
				`config: agent "a": aws_connections[0] %s is not defined in aws_connections`},
			{"github owner token", agent(`"github":{"owners":[{"owner":"o","token":"` + v + `","repos":["r"]}]}`),
				`config: agent "a": github.owners[0].token %s is not defined in static_tokens`},
			{"github owner app", agent(`"github":{"owners":[{"owner":"o","app":"` + v + `","repos":["r"]}]}`),
				`config: agent "a": github.owners[0].app %s is not defined in github_apps`},
			{"mcp extra", agent(`"tokens":["svc"]`) + `,"static_tokens":[{"name":"svc","value":{"type":"store","id":"v1"},"env":["SVC_TOKEN"],` +
				hosts + `,"mcp":{"server":"s","command":"c","extra":["` + v + `"]}}]`,
				`config: static_tokens["svc"].mcp.extra[0] %s is not a defined entry`},
		}
	}
	n := 0
	run := func(name, body string) string {
		root := t.TempDir()
		p := filepath.Join(root, "config.json")
		writeCfg(t, p, validCfg, 0)
		w := startWatch(t, p, root)
		n++
		writeCfg(t, p, `{"bind_addr":"127.0.0.1:8899",`+body+`}`, 1+n)
		st := w.State()
		if st.Error == "" {
			t.Fatalf("%s: no error, the case does not fail validation", name)
		}
		return st.Error
	}
	for _, v := range secrets {
		if len(v) < refShownBelow {
			t.Fatalf("test value %q is shorter than refShownBelow", v)
		}
		for _, s := range sites(v) {
			got := run(s.name+" "+v, s.body)
			if strings.Contains(got, v) {
				t.Errorf("%s: the banner shows %q: %q", s.name, v, got)
			}
			if want := fmt.Sprintf(s.want, `"…"`); got != want {
				t.Errorf("%s %s:\n got  %q\n want %q", s.name, v, got, want)
			}
		}
	}
	// A short typo is the thing the user needs to see.
	for _, s := range sites("gh-tokn") {
		if got, want := run(s.name, s.body), fmt.Sprintf(s.want, `"gh-tokn"`); got != want {
			t.Errorf("short typo, %s:\n got  %q\n want %q", s.name, got, want)
		}
	}
	// The boundary: 15 characters show, 16 hide.
	const fifteen, sixteen = "abcdefghijklmno", "abcdefghijklmnop"
	if len(fifteen) != refShownBelow-1 || len(sixteen) != refShownBelow {
		t.Fatalf("boundary values are %d and %d long", len(fifteen), len(sixteen))
	}
	tokens := func(v string) string { return agent(`"tokens":["` + v + `"]`) }
	if got, want := run("15", tokens(fifteen)), `config: agent "a": tokens[0] "`+fifteen+`" is not defined in static_tokens`; got != want {
		t.Errorf("15 characters:\n got  %q\n want %q", got, want)
	}
	if got, want := run("16", tokens(sixteen)), `config: agent "a": tokens[0] "…" is not defined in static_tokens`; got != want {
		t.Errorf("16 characters:\n got  %q\n want %q", got, want)
	}
	// A defined entry keeps its name however long it is.
	const long = "grafana-production-readonly-token"
	if got := scrubMessage(`tokens[0] "`+long+`" is`, config.Config{
		StaticTokens: []config.StaticToken{{Name: long}},
		Agents:       []config.AgentConfig{{Name: "a", Tokens: []string{long}}},
	}); !strings.Contains(got, long) {
		t.Errorf("a defined long name was hidden: %q", got)
	}
}

// A chmod alone on credentials.json moves its stamp: a file the start cannot
// read is Bad, and boot then tolerates every reference to a web entry.
func TestConfigWatchNoticesCredentialsChmod(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode 000 file")
	}
	root := t.TempDir()
	p := filepath.Join(root, "config.json")
	writeCfg(t, p, validCfg, 0)
	if err := credfile.Save(root, credfile.File{StaticTokens: []config.StaticToken{{
		Name:   "other",
		Value:  config.KeyRef{Type: "store", ID: "v1"},
		Env:    []string{"SVC_TOKEN"},
		Egress: []config.TokenEgress{{Host: "api.example.com"}},
	}}}); err != nil {
		t.Fatal(err)
	}
	w := startWatch(t, p, root)
	writeCfg(t, p, `{"bind_addr":"127.0.0.1:8899","agents":[{"name":"a","bin":"claude","runtime":"box","tokens":["svc"]}]}`, 2)
	if st := w.State(); st.Error == "" {
		t.Fatalf("undefined entry: %+v", st)
	}
	if err := os.Chmod(credfile.Path(root), 0); err != nil {
		t.Fatal(err)
	}
	if st := w.State(); st.Error != "" {
		t.Fatalf("unreadable credentials.json tolerates the reference, as boot does: %+v", st)
	}
}
