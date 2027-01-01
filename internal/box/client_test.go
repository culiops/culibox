package box

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/culiops/culibox/internal/extraca"
)

// fakeDocker writes a shell script standing in for docker: it logs its argv and
// prints the canned output for the subcommand (by first non-flag arg).
func fakeDocker(t *testing.T, outputs map[string]string, exitCodes map[string]int) (bin, log string) {
	t.Helper()
	return fakeDockerStderr(t, outputs, nil, exitCodes)
}

// fakeDockerStderr is fakeDocker with a canned stderr per subcommand, printed
// before the stdout, as docker prints a warning ahead of its answer.
func fakeDockerStderr(t *testing.T, outputs, stderrs map[string]string, exitCodes map[string]int) (bin, log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "argv.log")
	var sb strings.Builder
	sb.WriteString("#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + log + "\n")
	sb.WriteString("sub=''\nfor a in \"$@\"; do case \"$a\" in --host|--config) skip=1;; *) if [ -n \"$skip\" ]; then skip=''; elif [ -z \"$sub\" ]; then sub=$a; fi;; esac; done\n")
	sb.WriteString("case \"$sub\" in\n")
	subs := map[string]bool{}
	for sub := range outputs {
		subs[sub] = true
	}
	for sub := range stderrs {
		subs[sub] = true
	}
	for sub := range subs {
		code := exitCodes[sub]
		sb.WriteString("  " + sub + ") ")
		if e := stderrs[sub]; e != "" {
			sb.WriteString("printf '%s\\n' '" + e + "' >&2; ")
		}
		sb.WriteString("printf '%s' '" + outputs[sub] + "'; exit " + strconv.Itoa(code) + ";;\n")
	}
	sb.WriteString("esac\nexit 0\n")
	bin = filepath.Join(dir, "docker")
	if err := os.WriteFile(bin, []byte(sb.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

func TestInspectDistinguishesMissingRunningStopped(t *testing.T) {
	cases := []struct {
		name         string
		stdout, errs string
		code         int
		want         State
		err          bool
	}{
		{"running", "true", "", 0, StateRunning, false},
		{"stopped", "false", "", 0, StateStopped, false},
		{"missing", "", "Error: No such object: ab-box-x", 1, StateMissing, false},
		// Measured 2026-10-15 on the docker CLI of this host: lowercase.
		{"missing lowercase", "", "error: no such object: ab-box-x", 1, StateMissing, false},
		{"daemon down", "", "Cannot connect to the Docker daemon at unix:///x. Is the docker daemon running?", 1, StateMissing, true},
		// A warning on stderr beside a successful answer must not turn a live
		// box into "stopped": ensure force-removes a stopped one.
		{"running with stderr warning", "true", "WARNING: a deprecated thing", 0, StateRunning, false},
		{"unexpected stdout", "maybe", "", 0, StateMissing, true},
		{"empty stdout", "", "", 0, StateMissing, true},
		{"no such text on stdout only is not missing", "Error: No such object: x", "", 1, StateMissing, true},
	}
	for _, c := range cases {
		bin, _ := fakeDockerStderr(t, map[string]string{"inspect": c.stdout}, map[string]string{"inspect": c.errs}, map[string]int{"inspect": c.code})
		got, err := CLIClient{Bin: bin}.Inspect(context.Background(), "ab-box-x")
		if got != c.want || (err != nil) != c.err {
			t.Fatalf("%s: got (%v, %v), want (%v, err=%v)", c.name, got, err, c.want, c.err)
		}
	}
}

func TestListBoxesParsesNameStateWorkspaceCreated(t *testing.T) {
	out := "ab-box-1\trunning\t/Users/a/proj\t2026-10-15 10:00:00 +0000 UTC\nab-box-2\texited\t/Users/a/other\t2026-10-14 09:00:00 +0000 UTC"
	bin, _ := fakeDocker(t, map[string]string{"ps": out}, nil)
	got, err := CLIClient{Bin: bin}.ListBoxes(context.Background(), LabelInstance)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1].Name != "ab-box-2" || got[1].State != "exited" ||
		got[0].Workspace != "/Users/a/proj" || got[0].Created.IsZero() {
		t.Fatalf("unexpected parse: %+v", got)
	}
}

// Every docker call must carry the endpoint flags. The per-session exec runs
// under a curated env that drops DOCKER_HOST/DOCKER_CONTEXT, so an env-based
// endpoint would send management calls and exec calls to different daemons.
func TestEveryClientCallCarriesTheGlobalArgs(t *testing.T) {
	bin, log := fakeDocker(t, map[string]string{"inspect": "true", "info": `{"runc":{}}`}, nil)
	c := CLIClient{Bin: bin, Args: []string{"--host", "unix:///v/docker.sock", "--config", "/v/docker"}}
	ctx := context.Background()
	_, _ = c.Run(ctx, []string{"run", "-d", "x"})
	_, _ = c.Inspect(ctx, "x")
	_, _, _, _ = c.InspectMounts(ctx, "x")
	_, _ = c.ListByLabel(ctx, "l")
	_, _ = c.ListBoxes(ctx, "l")
	_ = c.Stop(ctx, "x")
	_, _ = c.HasRuntime(ctx, "sysbox-runc")
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 7 {
		t.Fatalf("want 7 docker calls, got %d: %q", len(lines), lines)
	}
	for _, l := range lines {
		if !strings.HasPrefix(l, "--host unix:///v/docker.sock --config /v/docker ") {
			t.Fatalf("call without the endpoint flags first: %q", l)
		}
	}
}

func TestListBoxesParsesTheClaimLabels(t *testing.T) {
	out := "ab-box-1\trunning\t/w/a\t2026-10-15 10:00:00 +0000 UTC\tDEV\t1\t1\t.\n" +
		"ab-box-2\trunning\t/w/b\t2026-10-15 10:00:00 +0000 UTC\tPROD\t\t\t.\n" +
		"ab-box-3\texited\t/w/c\t2026-10-14 09:00:00 +0000 UTC\tPROD\t\t1\t."
	bin, log := fakeDocker(t, map[string]string{"ps": out}, nil)
	got, err := CLIClient{Bin: bin}.ListBoxes(context.Background(), LabelInstance)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Instance != "DEV" || !got[0].Exclusive || !got[0].Claims ||
		got[1].Instance != "PROD" || got[1].Exclusive || got[1].Claims || !got[2].Claims || got[2].Exclusive ||
		got[0].Unreadable || got[1].Unreadable || got[2].Unreadable {
		t.Fatalf("parse: %+v", got)
	}
	b, _ := os.ReadFile(log)
	if !strings.Contains(string(b), "label="+LabelInstance) || strings.Contains(string(b), "label="+LabelInstance+"=") {
		t.Fatalf("the filter must be the label key alone, so every instance is listed: %s", b)
	}
}

// The listing also returns containers agent-box did not create, whose labels can
// hold tabs and newlines. Such a row must be flagged, never read as clean.
func TestParseBoxListFlagsRowsItCannotSplit(t *testing.T) {
	const created = "2026-10-15 10:00:00 +0000 UTC"
	out := strings.Join([]string{
		"ab-box-tab\trunning\t/w/a\tb\t" + created + "\tPROD\t1\t1\t.", // tab inside the workspace
		"ab-box-nl\trunning\t/w/a",                                     // newline inside the workspace...
		"b\t" + created + "\tPROD\t1\t1\t.",                            // ...and the rest of that row
		"ab-box-old\trunning\t/w/c\t" + created + "\tPROD",             // another format
		"ab-box-ok\trunning\t/w/d\t" + created + "\tPROD\t\t\t.",       // empty labels, last row
	}, "\n")
	got := parseBoxList(strings.TrimSpace(out))
	if len(got) != 5 {
		t.Fatalf("rows: %+v", got)
	}
	for i := 0; i < 4; i++ {
		if !got[i].Unreadable {
			t.Errorf("row %d must be unreadable: %+v", i, got[i])
		}
	}
	if got[1].Name != "ab-box-nl" || got[1].State != "running" {
		t.Errorf("a split row keeps its name and state: %+v", got[1])
	}
	if got[2].State == "running" {
		t.Errorf("the tail of a split row must not read as running: %+v", got[2])
	}
	if got[4].Unreadable || got[4].Workspace != "/w/d" || got[4].Instance != "PROD" {
		t.Errorf("a complete row with empty labels: %+v", got[4])
	}
}

// One docker call answers all three questions ensure asks of a box. The CA
// label is the first line and the identity label the second (each empty when the
// box has none, so a line may be blank), then the file identities and the
// workspace in hex, the running flag the fifth; only bind
// mounts count; a stopped or missing box reports no mounts, and the stderr rules
// of Inspect hold unchanged.
func TestInspectMountsReadsStateLabelAndBindsFromOneCall(t *testing.T) {
	cases := []struct {
		name, stdout, errs string
		code               int
		want               State
		mounts             []string
		label              string
		identity           bool
		err                bool
	}{
		{"running", "\n1\n\n\ntrue\nbind|/w\ntmpfs|/tmp\nbind|/home/agent\nvolume|/v\nbind|/opt/agent-bundle", "", 0,
			StateRunning, []string{"/w", "/home/agent", "/opt/agent-bundle"}, "", true, false},
		{"running without the identity label", "\n\n\n\ntrue\nbind|/w", "", 0, StateRunning, []string{"/w"}, "", false, false},
		{"running with CA label", "0123456789ab\n1\n\n\ntrue\nbind|/w\nbind|/etc/ssl/certs/ca-certificates.crt", "", 0,
			StateRunning, []string{"/w", "/etc/ssl/certs/ca-certificates.crt"}, "0123456789ab", true, false},
		{"running no mounts", "\n1\n\n\ntrue", "", 0, StateRunning, nil, "", true, false},
		{"stopped", "\n1\n\n\nfalse\nbind|/w", "", 0, StateStopped, nil, "", true, false},
		{"missing", "", "Error: No such object: ab-box-x", 1, StateMissing, nil, "", false, false},
		{"daemon down", "", "Cannot connect to the Docker daemon", 1, StateMissing, nil, "", false, true},
		{"warning on stderr", "\n1\n\n\ntrue\nbind|/w", "WARNING: a deprecated thing", 0, StateRunning, []string{"/w"}, "", true, false},
		{"unexpected running line", "\n1\n\n\nbind|/w\ntrue", "", 0, StateMissing, nil, "", false, true},
		{"label lines missing", "true\nbind|/w", "", 0, StateMissing, nil, "", false, true},
	}
	for _, c := range cases {
		bin, log := fakeDockerStderr(t, map[string]string{"inspect": c.stdout}, map[string]string{"inspect": c.errs}, map[string]int{"inspect": c.code})
		st, mounts, labels, err := CLIClient{Bin: bin}.InspectMounts(context.Background(), "ab-box-x")
		if st != c.want || (err != nil) != c.err || strings.Join(mounts, ",") != strings.Join(c.mounts, ",") || labels.CA != c.label || labels.Identity != c.identity {
			t.Fatalf("%s: got (%v, %v, %+v, %v), want (%v, %v, %q, identity=%v, err=%v)", c.name, st, mounts, labels, err, c.want, c.mounts, c.label, c.identity, c.err)
		}
		b, _ := os.ReadFile(log)
		if !strings.Contains(string(b), `{{index .Config.Labels "`+extraca.Label+`"}}`) || !strings.Contains(string(b), `{{index .Config.Labels "`+LabelIdentity+`"}}`) || !strings.Contains(string(b), `{{index .Config.Labels "`+LabelFileIDs+`"}}`) || !strings.Contains(string(b), `{{printf "%x" (index .Config.Labels "`+LabelWorkspace+`")}}`) ||
			!strings.Contains(string(b), "{{.State.Running}}{{range .Mounts}}") {
			t.Fatalf("%s: one inspect must ask for labels, state and mounts together: %s", c.name, b)
		}
	}
}

func TestInspectReadsTheFileIDsLabel(t *testing.T) {
	id1, id2 := FileID{Dev: 2049, Ino: 131074}, FileID{Dev: 1, Ino: 2}
	ids := encodeFileIDs([]Mount{
		{Host: "/w/.git/config", Box: "/w/.git/config", ID: &id1, CheckID: true, kind: mountGuard},
		{Host: "/real/c", Box: "/c", ID: &id2, CheckID: true},
	})
	bin, _ := fakeDockerStderr(t, map[string]string{"inspect": "\n1\n" + ids + "\n\ntrue\nbind|/w"}, nil, nil)
	st, mounts, labels, err := CLIClient{Bin: bin}.InspectMounts(context.Background(), "ab-box-x")
	if err != nil || st != StateRunning || strings.Join(mounts, ",") != "/w" || !labels.Identity || labels.FileIDsBad {
		t.Fatalf("got (%v, %v, %+v, %v)", st, mounts, labels, err)
	}
	want := []bornID{
		{Box: "/w/.git/config", Host: "/w/.git/config", ID: FileID{Dev: 2049, Ino: 131074}},
		{Box: "/c", Host: "/real/c", ID: FileID{Dev: 1, Ino: 2}},
	}
	if !reflect.DeepEqual(labels.FileIDs, want) {
		t.Fatalf("got %+v, want %+v", labels.FileIDs, want)
	}
}

func TestInspectMarksAnUnreadableFileIDsLabel(t *testing.T) {
	bin, _ := fakeDockerStderr(t, map[string]string{"inspect": "\n1\n{not json\n\ntrue\nbind|/w"}, nil, nil)
	st, mounts, labels, err := CLIClient{Bin: bin}.InspectMounts(context.Background(), "ab-box-x")
	if err != nil || st != StateRunning || strings.Join(mounts, ",") != "/w" || !labels.Identity {
		t.Fatalf("the state must still be read: (%v, %v, %+v, %v)", st, mounts, labels, err)
	}
	if !labels.FileIDsBad || labels.FileIDs != nil {
		t.Fatalf("an unreadable label must be marked bad and carry no ids: %+v", labels)
	}
}

func TestInspectWithoutFileIDsLabel(t *testing.T) {
	bin, _ := fakeDockerStderr(t, map[string]string{"inspect": "\n1\n\n\ntrue\nbind|/w"}, nil, nil)
	_, _, labels, err := CLIClient{Bin: bin}.InspectMounts(context.Background(), "ab-box-x")
	if err != nil || labels.FileIDs != nil || labels.FileIDsBad {
		t.Fatalf("a box without the label has no ids and is not bad: %+v, %v", labels, err)
	}
}

func TestSeccompActive(t *testing.T) {
	cases := []struct {
		name, out string
		code      int
		want      bool
		wantErr   bool
	}{
		{"builtin", `["name=apparmor","name=seccomp,profile=builtin","name=cgroupns"]`, 0, true, false},
		{"unconfined", `["name=seccomp,profile=unconfined"]`, 0, false, false},
		{"empty", `[]`, 0, false, false},
		{"null", `null`, 0, false, false},
		{"custom profile", `["name=seccomp,profile=/etc/x.json"]`, 0, true, false},
		{"docker fails", ``, 1, false, true},
		{"not json", `oops`, 0, false, true},
	}
	for _, c := range cases {
		bin, _ := fakeDocker(t, map[string]string{"info": c.out}, map[string]int{"info": c.code})
		got, err := CLIClient{Bin: bin}.SeccompActive(context.Background())
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("%s: got (%v, %v), want (%v, err=%v)", c.name, got, err, c.want, c.wantErr)
		}
	}
}

// #334: only a runtime list docker actually printed is a definitive answer. A
// failed call, or an answer that lists no runtime at all (a working daemon
// always lists runc), is an error, so the runtime stays unknown and is asked
// again instead of settling on runc. A CLI warning on stderr does not spoil it.
func TestHasRuntimeIsDefinitiveOnlyOnARuntimeList(t *testing.T) {
	cases := []struct {
		name, out, stderr string
		code              int
		want, wantErr     bool
	}{
		{"sysbox", `{"io.containerd.runc.v2":{"path":"runc"},"runc":{"path":"runc"},"sysbox-runc":{"path":"/usr/bin/sysbox-runc"}}`, "", 0, true, false},
		{"runc only", `{"io.containerd.runc.v2":{"path":"runc"},"runc":{"path":"runc"}}`, "", 0, false, false},
		{"a path naming sysbox is not the runtime", `{"runc":{"path":"/opt/sysbox-runc"}}`, "", 0, false, false},
		{"warning on stderr", `{"runc":{},"sysbox-runc":{}}`, "WARNING: bridge-nf-call-iptables is disabled", 0, true, false},
		{"daemon down", ``, "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?", 1, false, true},
		{"null", `null`, "", 0, false, true},
		{"empty list", `{}`, "", 0, false, true},
		{"nothing", ``, "", 0, false, true},
		{"not json", `oops`, "", 0, false, true},
	}
	for _, c := range cases {
		bin, _ := fakeDockerStderr(t, map[string]string{"info": c.out}, map[string]string{"info": c.stderr}, map[string]int{"info": c.code})
		got, err := CLIClient{Bin: bin}.HasRuntime(context.Background(), "sysbox-runc")
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("%s: got (%v, %v), want (%v, err=%v)", c.name, got, err, c.want, c.wantErr)
		}
	}
}

// The in-box identity check compares stdout line by line: a docker CLI warning
// on stderr beside a successful exec must not shift or pollute those lines.
func TestStdoutIgnoresStderrOnSuccess(t *testing.T) {
	bin, _ := fakeDockerStderr(t, map[string]string{"exec": "10:20\n11:21"},
		map[string]string{"exec": "WARNING: the docker CLI is noisy"}, nil)
	c := CLIClient{Bin: bin}
	args := []string{"exec", "ab-box-x", "/usr/bin/stat", "-c", inBoxStatFormat, "--", "/a", "/b"}
	out, err := c.Stdout(context.Background(), args)
	if err != nil || out != "10:20\n11:21" {
		t.Fatalf("Stdout = %q, %v; want the stdout alone", out, err)
	}
	// Run (CombinedOutput) is unchanged for its other callers: it sees both.
	if out, _ := c.Run(context.Background(), args); !strings.Contains(out, "WARNING") {
		t.Fatalf("Run = %q, want it to keep returning combined output", out)
	}
}

func TestStdoutErrorCarriesStderr(t *testing.T) {
	bin, _ := fakeDockerStderr(t, map[string]string{"exec": ""},
		map[string]string{"exec": "stat: cannot statx"}, map[string]int{"exec": 1})
	_, err := CLIClient{Bin: bin}.Stdout(context.Background(), []string{"exec", "ab-box-x", "/usr/bin/stat"})
	if err == nil || !strings.Contains(err.Error(), "cannot statx") {
		t.Fatalf("err = %v, want the stderr text in the error", err)
	}
}

// BindSource asks docker for the host path of the one mount at a destination:
// the box's own broker directory is told from another box's by it.
func TestBindSourceReadsTheSourceOfTheMountAtADestination(t *testing.T) {
	const out = "bind|/w|/h/w\nbind|/opt/agentbox-broker|/s/broker/b/0123456789ab\ntmpfs|/tmp|\nvolume|/v|/var/lib/docker/v"
	cases := []struct {
		name, dst, stdout, errs string
		code                    int
		want                    string
		err                     bool
	}{
		{"found", "/opt/agentbox-broker", out, "", 0, "/s/broker/b/0123456789ab", false},
		{"other mount", "/w", out, "", 0, "/h/w", false},
		{"absent", "/opt/nothing", out, "", 0, "", false},
		{"a volume is not a bind", "/v", out, "", 0, "", false},
		{"daemon down", "/opt/agentbox-broker", "", "Cannot connect to the Docker daemon", 1, "", true},
	}
	for _, c := range cases {
		bin, log := fakeDockerStderr(t, map[string]string{"inspect": c.stdout}, map[string]string{"inspect": c.errs}, map[string]int{"inspect": c.code})
		got, err := CLIClient{Bin: bin}.BindSource(context.Background(), "ab-box-x", c.dst)
		if got != c.want || (err != nil) != c.err {
			t.Fatalf("%s: got (%q, %v), want (%q, err=%v)", c.name, got, err, c.want, c.err)
		}
		b, _ := os.ReadFile(log)
		if !strings.Contains(string(b), "{{.Source}}") || !strings.HasSuffix(strings.TrimSpace(string(b)), "ab-box-x") {
			t.Fatalf("%s: the inspect must ask for the sources of box ab-box-x: %s", c.name, b)
		}
	}
}

// The workspace label is read in hex, so a path with a newline (or a byte that is
// not UTF-8) comes back exactly and does not shift the lines after it: the
// running flag and the mounts are still read.
func TestInspectReadsTheWorkspaceLabelWhateverItHolds(t *testing.T) {
	for _, ws := range []string{"/w", "/w/new\nline", "/w/\xff\xfe", ""} {
		out := "\n1\n\n" + hex.EncodeToString([]byte(ws)) + "\ntrue\nbind|/w\nbind|/c"
		bin, _ := fakeDockerStderr(t, map[string]string{"inspect": out}, nil, nil)
		st, mounts, labels, err := CLIClient{Bin: bin}.InspectMounts(context.Background(), "ab-box-x")
		if err != nil || st != StateRunning || strings.Join(mounts, ",") != "/w,/c" || labels.Workspace != ws {
			t.Fatalf("workspace %q: got (%v, %v, %q, %v)", ws, st, mounts, labels.Workspace, err)
		}
	}
}

// The template's workspace field is printf "%x" of the label: one line of hex
// for any path, an empty line for none. Checked with text/template, the engine
// docker's --format uses, on the field cut out of the real format.
func TestInspectMountsFormatPrintsTheWorkspaceAsOneLine(t *testing.T) {
	start := strings.Index(inspectMountsFormat, `{{printf "%x"`)
	end := strings.Index(inspectMountsFormat[start:], `")}}`) + len(`")}}`)
	if start < 0 || end < len(`")}}`) {
		t.Fatalf("no workspace field in the format: %s", inspectMountsFormat)
	}
	tpl, err := template.New("ws").Parse(inspectMountsFormat[start : start+end])
	if err != nil {
		t.Fatal(err)
	}
	for _, ws := range []string{"/w", "/w/new\nline", "/w/\xff", ""} {
		var sb strings.Builder
		data := map[string]any{"Config": map[string]any{"Labels": map[string]string{LabelWorkspace: ws}}}
		if err := tpl.Execute(&sb, data); err != nil {
			t.Fatal(err)
		}
		if sb.String() != hex.EncodeToString([]byte(ws)) {
			t.Fatalf("workspace %q printed %q, want its hex", ws, sb.String())
		}
	}
}

// #442: the reused-box mount check reads the box's mount table through its first
// process, so it needs that process's pid and the box's full id, from one
// inspect of the container. Anything but a running box with a pid and a full
// id is an error, never a guess.
func TestInitProcessReadsThePidAndTheFullID(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for _, c := range []struct {
		name, stdout, errs string
		code               int
		pid                int
		err                bool
	}{
		{"running", "true 4242 " + id, "", 0, 4242, false},
		{"running, warning on stderr", "true 4242 " + id, "WARNING: noisy CLI", 0, 4242, false},
		{"stopped", "false 0 " + id, "", 0, 0, true},
		{"pid 0", "true 0 " + id, "", 0, 0, true},
		{"negative pid", "true -1 " + id, "", 0, 0, true},
		{"signed pid", "true +4242 " + id, "", 0, 0, true},
		{"pid not a number", "true x " + id, "", 0, 0, true},
		{"pid over an int", "true 99999999999999999999 " + id, "", 0, 0, true},
		{"short id", "true 4242 " + id[:12], "", 0, 0, true},
		{"uppercase id", "true 4242 " + strings.ToUpper(id), "", 0, 0, true},
		{"extra field", "true 4242 " + id + " x", "", 0, 0, true},
		{"two spaces", "true  4242 " + id, "", 0, 0, true},
		{"nothing", "", "", 0, 0, true},
		{"missing", "", "Error: No such object: ab-box-x", 1, 0, true},
		{"daemon down", "", "Cannot connect to the Docker daemon", 1, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			bin, log := fakeDockerStderr(t, map[string]string{"inspect": c.stdout}, map[string]string{"inspect": c.errs}, map[string]int{"inspect": c.code})
			pid, gotID, err := CLIClient{Bin: bin}.InitProcess(context.Background(), "ab-box-x")
			if (err != nil) != c.err || pid != c.pid {
				t.Fatalf("InitProcess = %d, %q, %v; want pid %d, err=%v", pid, gotID, err, c.pid, c.err)
			}
			if !c.err && gotID != id {
				t.Fatalf("id = %q, want %q", gotID, id)
			}
			if c.err && (pid != 0 || gotID != "") {
				t.Fatalf("a failed read returned %d, %q", pid, gotID)
			}
			b, _ := os.ReadFile(log)
			if want := "inspect --type container --format " + initProcessFormat + " ab-box-x"; strings.TrimSpace(string(b)) != want {
				t.Fatalf("argv = %q, want %q", b, want)
			}
		})
	}
}

// What an exec prints is the box's: an agent can write into the output of a
// program CuliBox runs in its box, without end. The command is ended, and nothing
// of it is an answer or part of the error.
func TestDockerOutputIsBounded(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "docker")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nhead -c 3000000 /dev/zero | tr '\\0' x\nexec sleep 20\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	loud := filepath.Join(dir, "docker-stderr")
	if err := os.WriteFile(loud, []byte("#!/bin/sh\nhead -c 3000000 /dev/zero | tr '\\0' x >&2\nexec sleep 20\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	args := []string{"exec", "ab-box-x", "true"}
	for name, call := range map[string]func(CLIClient, context.Context) (string, error){
		"Run":         func(c CLIClient, ctx context.Context) (string, error) { return c.Run(ctx, args) },
		"RunInput":    func(c CLIClient, ctx context.Context) (string, error) { return c.RunInput(ctx, args, "in") },
		"RunEnv":      func(c CLIClient, ctx context.Context) (string, error) { return c.RunEnv(ctx, args, []string{"A=b"}) },
		"Stdout":      func(c CLIClient, ctx context.Context) (string, error) { return c.Stdout(ctx, args) },
		"StdoutInput": func(c CLIClient, ctx context.Context) (string, error) { return c.StdoutInput(ctx, args, "in") },
	} {
		for stream, b := range map[string]string{"stdout": bin, "stderr": loud} {
			t.Run(name+" "+stream, func(t *testing.T) {
				t.Parallel()
				start := time.Now()
				out, err := call(CLIClient{Bin: b}, context.Background())
				if out != "" || !errors.Is(err, errTooMuchOutput) {
					t.Fatalf("%d bytes, err %.200v", len(out), err)
				}
				if len(err.Error()) > 200 {
					t.Errorf("the error carries %d bytes", len(err.Error()))
				}
				if d := time.Since(start); d > 10*time.Second {
					t.Errorf("it ran on for %v", d)
				}
			})
		}
	}
}

// As much as is allowed is still an answer, whole.
func TestDockerOutputUpToTheLimit(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nhead -c "+strconv.Itoa(maxOutput)+" /dev/zero | tr '\\0' x\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func(context.Context, []string) (string, error){"Run": CLIClient{Bin: bin}.Run, "Stdout": CLIClient{Bin: bin}.Stdout} {
		if out, err := call(context.Background(), []string{"top"}); err != nil || len(out) != maxOutput {
			t.Errorf("%s: %d bytes, %v", name, len(out), err)
		}
	}
}
