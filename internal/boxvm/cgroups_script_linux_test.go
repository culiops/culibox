//go:build linux

package boxvm

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The brief's own check, through BoxCgroups and the host's sh: a pid that is
// not a box (this test process) never lends its cgroup to the asked id, and
// the VM's numbers and the end marker still come back.
func TestBoxCgroupsScriptUnderSh(t *testing.T) {
	skipWithoutGNU(t)
	zeros := strings.Repeat("0", 64)
	out, err := vmWith(t, localSh{}).BoxCgroups(context.Background(), []CgroupRef{{Pid: os.Getpid(), ID: zeros}})
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "box "+zeros+" mismatch\n") && !strings.Contains(out, "box "+zeros+" gone\n") {
		t.Errorf("want a mismatch (or gone) for a pid that is not the box:\n%s", out)
	}
	if strings.Contains(out, "box "+zeros+" begin") {
		t.Errorf("a pid that is not the box lent its cgroup:\n%s", out)
	}
	for _, re := range []string{`(?m)^nproc [1-9][0-9]*$`, `(?m)^MemTotal: +[0-9]+ kB$`, `(?m)^MemAvailable: +[0-9]+ kB$`, `(?m)^done$`} {
		if !regexp.MustCompile(re).MatchString(out) {
			t.Errorf("output lacks %s:\n%s", re, out)
		}
	}
}

// No box: the loop runs zero times and the VM's numbers still come back.
func TestBoxCgroupsScriptNoBoxes(t *testing.T) {
	skipWithoutGNU(t)
	out, err := vmWith(t, localSh{}).BoxCgroups(context.Background(), nil)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Contains(out, "box ") || !regexp.MustCompile(`(?m)^nproc [1-9][0-9]*$`).MatchString(out) || !strings.HasSuffix(out, "done\n") {
		t.Errorf("output:\n%s", out)
	}
}

// cgroupTree is a /proc, a cgroup v2 mount and a docker root under one temp dir,
// for the script with its three fixed roots pointed there. The script text is
// otherwise the production one.
type cgroupTree struct{ root string }

func newCgroupTree(t *testing.T, v2 bool) cgroupTree {
	t.Helper()
	f := cgroupTree{root: t.TempDir()}
	for _, d := range []string{"proc", "cg", "docker"} {
		if err := os.MkdirAll(filepath.Join(f.root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.write(t, "proc/meminfo", "MemTotal:        8000000 kB\nMemFree:  1 kB\nMemAvailable:    6000000 kB\n")
	if v2 {
		f.write(t, "cg/cgroup.controllers", "cpu memory\n")
	}
	return f
}

func (f cgroupTree) write(t *testing.T, rel, body string) {
	t.Helper()
	p := filepath.Join(f.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// cgroup writes the six files of a cgroup, memory.current = tag so a test can
// tell which cgroup was read.
func (f cgroupTree) cgroup(t *testing.T, cg, tag string) {
	t.Helper()
	files := map[string]string{
		"memory.current":  tag + "\n",
		"memory.max":      "max\n",
		"memory.events":   "low 0\nhigh 0\nmax 0\noom 0\noom_kill 0\n",
		"memory.pressure": "some avg10=0.00 avg60=0.00 avg300=0.00 total=0\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n",
		"cpu.stat":        "usage_usec 10\nuser_usec 5\nsystem_usec 5\n",
		"cpu.max":         "max 100000\n",
	}
	for n, b := range files {
		f.write(t, filepath.Join("cg", cg, n), b)
	}
}

func (f cgroupTree) run(t *testing.T, refs []CgroupRef) string {
	t.Helper()
	words := make([]string, len(refs))
	for i, r := range refs {
		words[i] = fmt.Sprintf("%d:%s", r.Pid, r.ID)
	}
	script := strings.Replace(boxCgroupsScript, "@LIST@", strings.Join(words, " "), 1)
	for _, root := range []struct{ line, dir string }{
		{"P=/proc\n", "proc"}, {"G=/sys/fs/cgroup\n", "cg"}, {"K=/var/lib/docker\n", "docker"},
	} {
		if !strings.Contains(script, root.line) {
			t.Fatalf("script lost its fixed root line %q", root.line)
		}
		script = strings.Replace(script, root.line, root.line[:2]+filepath.Join(f.root, root.dir)+"\n", 1)
	}
	out, err := exec.Command("sh", "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	return string(out)
}

// block is what the script printed between `box <id> begin` and `box <id>
// end`, or the one-line answer for that box.
func block(out, id string) string {
	if m := regexp.MustCompile(`(?m)^box ` + id + ` (gone|mismatch|unreadable|nov2)$`).FindStringSubmatch(out); m != nil {
		return m[1]
	}
	i := strings.Index(out, "box "+id+" begin\n")
	j := strings.Index(out, "box "+id+" end\n")
	if i < 0 || j < i {
		return "none"
	}
	return out[i+len("box "+id+" begin\n") : j]
}

func TestBoxCgroupsScriptCutsAtTheContainerScope(t *testing.T) {
	skipWithoutGNU(t)
	f := newCgroupTree(t, true)
	ids := map[string]string{}
	for _, n := range []string{"systemd", "cgroupfs", "child", "deep", "substr", "suffix", "unclean", "relative", "root", "trailing", "hybrid", "other", "gone"} {
		ids[n] = fmt.Sprintf("%064x", len(ids)+1)
	}
	type c struct {
		name, line, want string
	}
	cases := []c{
		// systemd driver: the scope itself.
		{"systemd", "0::/system.slice/docker-" + ids["systemd"] + ".scope", "scope"},
		// cgroupfs driver: the id segment.
		{"cgroupfs", "0::/docker/" + ids["cgroupfs"], "scope"},
		// init moved into a child cgroup: still the scope, never the child.
		{"child", "0::/system.slice/docker-" + ids["child"] + ".scope/init.scope", "scope"},
		{"deep", "0::/docker/" + ids["deep"] + "/a/b/c", "scope"},
		// the id inside a longer segment is not the container's cgroup.
		{"substr", "0::/docker/x" + ids["substr"], "mismatch"},
		{"suffix", "0::/docker/" + ids["suffix"] + "x/" + ids["other"], "mismatch"},
		{"unclean", "0::/docker/../docker/" + ids["unclean"], "mismatch"},
		{"relative", "0::docker/" + ids["relative"], "mismatch"},
		{"root", "0::/", "mismatch"},
		{"trailing", "0::/docker/" + ids["trailing"] + "/", "mismatch"},
		// a hybrid host: v1 lines before the unified one.
		{"hybrid", "12:memory:/x\n1:name=systemd:/y\n0::/docker/" + ids["hybrid"], "scope"},
	}
	var refs []CgroupRef
	for i, cs := range cases {
		pid := 100 + i
		id := ids[cs.name]
		f.write(t, fmt.Sprintf("proc/%d/cgroup", pid), cs.line+"\n")
		refs = append(refs, CgroupRef{Pid: pid, ID: id})
		// Every cgroup the line names gets files, tagged by where they sit,
		// so reading anything but the scope shows.
		cg := strings.TrimPrefix(cs.line[strings.LastIndex(cs.line, "0::")+3:], "/")
		if cs.want == "scope" {
			segs := strings.Split(cg, "/")
			for k := range segs {
				f.cgroup(t, strings.Join(segs[:k+1], "/"), fmt.Sprint(1000+k))
			}
		} else if cg != "" && !strings.Contains(cg, "..") {
			f.cgroup(t, cg, "7")
		}
	}
	refs = append(refs, CgroupRef{Pid: 999, ID: ids["gone"]})
	out := f.run(t, refs)

	scopeTag := map[string]string{
		"systemd": "1001", "cgroupfs": "1001", "child": "1001", "deep": "1001", "hybrid": "1001",
	}
	for _, cs := range cases {
		got := block(out, ids[cs.name])
		switch cs.want {
		case "mismatch":
			if got != "mismatch" {
				t.Errorf("%s: want mismatch, got %q", cs.name, got)
			}
		case "scope":
			want := "file memory.current\n" + scopeTag[cs.name] + "\n"
			if !strings.HasPrefix(got, want) {
				t.Errorf("%s: want the scope's files (memory.current %s), got:\n%s", cs.name, scopeTag[cs.name], got)
			}
			for _, n := range []string{"memory.max", "memory.events", "memory.pressure", "cpu.stat", "cpu.max"} {
				if !strings.Contains(got, "file "+n+"\n") {
					t.Errorf("%s: %s not read:\n%s", cs.name, n, got)
				}
			}
		}
	}
	if got := block(out, ids["gone"]); got != "gone" {
		t.Errorf("a pid without /proc entry: want gone, got %q", got)
	}
	if strings.Contains(out, "cgroupv1") {
		t.Errorf("a v2 mount reported as v1:\n%s", out)
	}
	for _, want := range []string{"MemTotal:        8000000 kB\n", "MemAvailable:    6000000 kB\n", "\ndone\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if !regexp.MustCompile(`(?m)^df [0-9]+ [0-9]+$`).MatchString(out) {
		t.Errorf("no df line for the docker root:\n%s", out)
	}
}

func TestBoxCgroupsScriptReportsCgroupV1(t *testing.T) {
	skipWithoutGNU(t)
	f := newCgroupTree(t, false)
	if err := os.Remove(filepath.Join(f.root, "docker")); err != nil {
		t.Fatal(err)
	}
	out := f.run(t, nil)
	if !strings.HasPrefix(out, "cgroupv1\n") || !strings.HasSuffix(out, "done\n") {
		t.Errorf("want cgroupv1 first and done last:\n%s", out)
	}
	if strings.Contains(out, "\ndf ") {
		t.Errorf("a missing docker root must print no df line:\n%s", out)
	}
}

// A pid gone, a cgroup file that cannot be read and a file with no "0::"
// line are three answers (C1's "box not running", "box cgroup not readable"
// and "needs cgroup v2"), and a box file that cannot be read is absent, not
// empty, as on Linux.
func TestBoxCgroupsScriptTellsWhyAndSkipsUnreadableFiles(t *testing.T) {
	skipWithoutGNU(t)
	f := newCgroupTree(t, true)
	gone, unreadable, nov2, box := fmt.Sprintf("%064x", 1), fmt.Sprintf("%064x", 2), fmt.Sprintf("%064x", 3), fmt.Sprintf("%064x", 4)
	// cat and grep fail on a directory even for root, where chmod 000 would not.
	if err := os.MkdirAll(filepath.Join(f.root, "proc", "11", "cgroup"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.write(t, "proc/12/cgroup", "1:name=systemd:/docker/"+nov2+"\n")
	f.write(t, "proc/13/cgroup", "0::/docker/"+box+"\n")
	f.cgroup(t, "docker/"+box, "5")
	for _, n := range []string{"memory.pressure", "cpu.max"} {
		p := filepath.Join(f.root, "cg", "docker", box, n)
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	out := f.run(t, []CgroupRef{{Pid: 10, ID: gone}, {Pid: 11, ID: unreadable}, {Pid: 12, ID: nov2}, {Pid: 13, ID: box}})
	for id, want := range map[string]string{gone: "gone", unreadable: "unreadable", nov2: "nov2"} {
		if got := block(out, id); got != want {
			t.Errorf("box %s: want %q, got %q\n%s", id[63:], want, got, out)
		}
	}
	got := block(out, box)
	want := "file memory.current\n5\nfile memory.max\nmax\n" +
		"file memory.events\nlow 0\nhigh 0\nmax 0\noom 0\noom_kill 0\n" +
		"file cpu.stat\nusage_usec 10\nuser_usec 5\nsystem_usec 5\n"
	if got != want {
		t.Errorf("an unreadable file must be absent, not empty:\n%s\nwant\n%s", got, want)
	}
}
