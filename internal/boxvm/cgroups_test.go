package boxvm

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	idA = strings.Repeat("a", 64)
	idB = strings.Repeat("0123456789abcdef", 4)
)

func TestBoxCgroupsRefusesBadInput(t *testing.T) {
	for name, refs := range map[string][]CgroupRef{
		"path in id":      {{Pid: 7, ID: "../x"}},
		"63 hex":          {{Pid: 7, ID: idA[:63]}},
		"65 hex":          {{Pid: 7, ID: idA + "a"}},
		"upper-case hex":  {{Pid: 7, ID: strings.ToUpper(idA)}},
		"shell in id":     {{Pid: 7, ID: idA[:60] + "$(x)"}},
		"pid 0":           {{Pid: 0, ID: idA}},
		"negative pid":    {{Pid: -3, ID: idA}},
		"one bad of two":  {{Pid: 7, ID: idA}, {Pid: 8, ID: "x"}},
		"newline in id":   {{Pid: 7, ID: idA[:63] + "\n"}},
		"space in id":     {{Pid: 7, ID: idA[:63] + " "}},
		"bad pid of many": {{Pid: 7, ID: idA}, {Pid: 0, ID: idB}},
	} {
		t.Run(name, func(t *testing.T) {
			r := &sshRunner{out: "done\n"}
			v := vmWith(t, r)
			r.argv = nil
			if _, err := v.BoxCgroups(context.Background(), refs); err == nil {
				t.Fatal("want a refusal")
			}
			if len(r.argv) != 0 {
				t.Fatalf("bad input must never reach the VM, got %q", r.argv)
			}
		})
	}
}

// listedWords pulls the words after `for w in` out of a BoxCgroups script.
func listedWords(t *testing.T, script string) []string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^for w in (.*); do$`).FindStringSubmatch(script)
	if m == nil {
		t.Fatalf("no `for w in <words>; do` line in the script:\n%s", script)
	}
	return strings.Fields(m[1])
}

func TestBoxCgroupsArgv(t *testing.T) {
	r := &sshRunner{out: "nproc 4\ndone\n"}
	v := vmWith(t, r)
	r.argv, r.envs = nil, nil
	refs := []CgroupRef{{Pid: 4242, ID: idA}, {Pid: 17, ID: idB}}
	out, err := v.BoxCgroups(context.Background(), refs)
	if err != nil || out != "nproc 4\ndone\n" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	if len(r.argv) != 1 {
		t.Fatalf("want exactly one VM exec for all boxes, got %d", len(r.argv))
	}
	a := r.argv[0]
	if len(a) != 7 || !slices.Equal(a[:6], []string{"ssh", "--profile", "agent-box", "--", "sh", "-c"}) {
		t.Fatalf("argv = %q, want ssh --profile agent-box -- sh -c <one script>", a)
	}
	if !slices.Equal(r.envs[0], v.env()) {
		t.Fatalf("ssh env = %v, want the pinned env", r.envs[0])
	}
	script := a[6]
	for _, w := range []string{"4242:" + idA, "17:" + idB} {
		if n := strings.Count(script, w); n != 1 {
			t.Errorf("word %q appears %d times, want once", w, n)
		}
	}
	if got := listedWords(t, script); !slices.Equal(got, []string{"4242:" + idA, "17:" + idB}) {
		t.Errorf("listed words = %q", got)
	}
	// Nothing else is substituted: the script is the fixed text with only the
	// list filled in.
	if want := strings.Replace(boxCgroupsScript, "@LIST@", "4242:"+idA+" 17:"+idB, 1); script != want {
		t.Errorf("script is not the fixed text with only @LIST@ filled in:\n%s", script)
	}
	if strings.Contains(script, "@") {
		t.Errorf("a placeholder survived:\n%s", script)
	}
}

// With no box, the script still runs for the VM's own numbers (the health
// page's box VM line on a Mac with no boxed session).
func TestBoxCgroupsNoBoxesStillAsksForTheVM(t *testing.T) {
	r := &sshRunner{out: "done\n"}
	v := vmWith(t, r)
	r.argv = nil
	if _, err := v.BoxCgroups(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if len(r.argv) != 1 {
		t.Fatalf("want one VM exec, got %d", len(r.argv))
	}
	if got := listedWords(t, r.argv[0][6]); len(got) != 0 {
		t.Fatalf("no box, no words; got %q", got)
	}
}

func TestBoxCgroupsRunnerError(t *testing.T) {
	r := &sshRunner{out: "partial", err: context.DeadlineExceeded}
	v := vmWith(t, r)
	if _, err := v.BoxCgroups(context.Background(), []CgroupRef{{Pid: 1, ID: idA}}); err == nil {
		t.Fatal("a failed colima ssh must be an error")
	}
}
