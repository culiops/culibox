package procinfo

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestParseStat(t *testing.T) {
	// fields: 1 pid, 2 comm, 3 state, 4 ppid, 14 utime, 15 stime, 22 starttime, 24 rss
	line := "4242 ((a) b)) S 17 1 1 0 -1 4194560 100 0 0 0 150 50 0 0 20 0 1 0 5000 1000000 300 18446744073709551615"
	p, err := parseStat(line, 1_700_000_000, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if p.PID != 4242 || p.PPID != 17 || p.Comm != "(a) b)" || p.State != 'S' {
		t.Fatalf("got %+v", p)
	}
	if want := 2 * time.Second; p.CPUTime != want {
		t.Fatalf("CPUTime = %v, want %v", p.CPUTime, want)
	}
	if want := int64(300 * 4096); p.RSS != want {
		t.Fatalf("RSS = %d, want %d", p.RSS, want)
	}
	if want := 1_700_000_050.0; p.StartUnix != want {
		t.Fatalf("StartUnix = %v, want %v", p.StartUnix, want)
	}
}

func TestParseStatMalformed(t *testing.T) {
	for _, line := range []string{"", "1 (x) S 1 2", "no parens at all", "x (y) S 1 1 1 0 -1 0 0 0 0 0 1 1 0 0 20 0 1 0 5 1 3"} {
		if _, err := parseStat(line, 0, 4096); err == nil {
			t.Errorf("parseStat(%q): want error", line)
		}
	}
}

func TestParseBtime(t *testing.T) {
	got, err := parseBtime("cpu  1 2 3\nbtime 1700000000\nprocesses 5\n")
	if err != nil || got != 1700000000 {
		t.Fatalf("got %d, %v", got, err)
	}
	if _, err := parseBtime("cpu 1 2 3\n"); err == nil {
		t.Fatal("missing btime: want error")
	}
}

func TestParsePsTime(t *testing.T) {
	ok := []struct {
		in   string
		want time.Duration
	}{
		{"0:01.23", 1230 * time.Millisecond},
		{"123:45.67", 123*time.Minute + 45*time.Second + 670*time.Millisecond},
		{"01:02:03", time.Hour + 2*time.Minute + 3*time.Second},
		{"2-01:02:03", 49*time.Hour + 2*time.Minute + 3*time.Second},
		{"0:00", 0},
	}
	for _, c := range ok {
		got, err := ParsePsTime(c.in)
		if err != nil || got != c.want {
			t.Errorf("ParsePsTime(%q) = %v, %v; want %v", c.in, got, err, c.want)
		}
	}
	for _, in := range []string{"", "1:2:3:4", "abc", "1:xx", "-1:00", "x-01:02:03", "5"} {
		if got, err := ParsePsTime(in); err == nil {
			t.Errorf("ParsePsTime(%q) = %v, want error", in, got)
		}
	}
}

func TestParsePs(t *testing.T) {
	out := "    1  2048  0:01.23 Ss\n" +
		"  garbage line\n" +
		" 4321 100000 12:34.50 U+\n" +
		"  77   -5 0:00.00 S\n" + // malformed: negative rss
		"  99     8 2-01:02:03 R<s\n" +
		"  88     8 bad:time S\n" +
		"  55     8 0:01.00 S extra\n"
	m, err := parsePs(out)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m[55]; ok {
		t.Error("row with a 5th column must be skipped")
	}
	if len(m) != 3 {
		t.Fatalf("rows = %d (%v), want 3", len(m), m)
	}
	if r := m[1]; r.RSS != 2048*1024 || r.CPU != 1230*time.Millisecond || r.State != 'S' {
		t.Errorf("pid 1: %+v", r)
	}
	if r := m[4321]; r.RSS != 100000*1024 || r.State != 'U' {
		t.Errorf("pid 4321: %+v", r)
	}
	if r := m[99]; r.State != 'R' || r.CPU != 49*time.Hour+2*time.Minute+3*time.Second {
		t.Errorf("pid 99: %+v", r)
	}
	if _, err := parsePs("\n  \n"); err == nil {
		t.Error("no rows: want error")
	}
}

func TestDarwinState(t *testing.T) {
	cases := []struct {
		kinfo, ps, want byte
	}{
		{'R', 'U', 'D'}, // uninterruptible wait wins
		{'S', 'U', 'D'},
		{'S', 'S', 'S'},
		{'R', 'R', 'R'},
		{'Z', 'S', 'Z'}, // kinfo state otherwise
		{'T', 'T', 'T'},
		{'S', 0, 'S'}, // no ps row
	}
	for _, c := range cases {
		if got := darwinState(c.kinfo, c.ps); got != c.want {
			t.Errorf("darwinState(%c, %c) = %c, want %c", c.kinfo, c.ps, got, c.want)
		}
	}
	for stat, want := range map[int8]byte{2: 'R', 3: 'S', 4: 'T', 5: 'Z', 1: 'S', 0: 'S', 9: 'S'} {
		if got := kinfoState(stat); got != want {
			t.Errorf("kinfoState(%d) = %c, want %c", stat, got, want)
		}
	}
}

func TestSampleNeverReadsArgs(t *testing.T) {
	for _, f := range []string{"sample.go", "sample_linux.go", "sample_darwin.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range []string{"cmdline", "environ", "procargs"} {
			if strings.Contains(string(b), w) {
				t.Errorf("%s mentions %q", f, w)
			}
		}
	}
}
