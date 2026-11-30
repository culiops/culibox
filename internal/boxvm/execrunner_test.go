package boxvm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The laptop's failed start (#368) printed its real error on the last line;
// the first line said only "starting colima".
const laptopStart = `time="2026-11-25T10:00:00+07:00" level=info msg="starting colima [profile=agent-box]"
time="2026-11-25T10:00:00+07:00" level=info msg="runtime: docker"
Using the existing instance ` + "`colima-agent-box`" + `
Resize instance colima-agent-box's disk from 100GiB to 0B
time="2026-11-25T10:00:01+07:00" level=fatal msg="disk shrinking is not supported"
`

func TestColimaErrLinesPicksTheFatalAndErrorLines(t *testing.T) {
	for name, c := range map[string]struct{ out, want string }{
		"fatal last": {laptopStart, `level=fatal msg="disk shrinking is not supported"`},
		"error and fatal": {"level=info msg=a\nlevel=error msg=\"b\"\nlevel=fatal msg=\"c\"\n",
			`level=error msg="b"; level=fatal msg="c"`},
		"tty form":    {"INFO[0000] starting\nFATA[0001] error starting vm: boom\n", "FATA[0001] error starting vm: boom"},
		"none":        {"first\nsecond\n", "first"},
		"empty":       {"", ""},
		"capped at 3": {"level=error 1\nlevel=error 2\nlevel=error 3\nlevel=error 4\n", "level=error 1; level=error 2; level=error 3"},
	} {
		t.Run(name, func(t *testing.T) {
			got := colimaErrLines(c.out)
			if !strings.Contains(got, c.want) || (c.want == "" && got != "") {
				t.Fatalf("got %q, want it to hold %q", got, c.want)
			}
			if name == "fatal last" && strings.Contains(got, "starting colima") {
				t.Fatalf("the info line must not be the reason: %q", got)
			}
		})
	}
}

func TestExecRunnerNamesTheDiskShrinkRefusal(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out.txt")
	if err := os.WriteFile(out, []byte(laptopStart), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "colima")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ncat \""+out+"\"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := ExecRunner{}.Run(context.Background(), nil, bin, "start", "--profile", Profile)
	if !errors.Is(err, ErrVMDiskShrink) {
		t.Fatalf("err = %v, want ErrVMDiskShrink", err)
	}
	if !strings.Contains(err.Error(), "disk shrinking is not supported") || !strings.Contains(err.Error(), "box setup -recreate") {
		t.Fatalf("err = %v", err)
	}
	// Any other failure keeps its own reason and no recreate advice.
	if err := os.WriteFile(out, []byte("level=fatal msg=\"something else\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = ExecRunner{}.Run(context.Background(), nil, bin, "start")
	if err == nil || errors.Is(err, ErrVMDiskShrink) || !strings.Contains(err.Error(), "something else") {
		t.Fatalf("err = %v", err)
	}
}
