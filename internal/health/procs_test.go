package health

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/procinfo"
)

const topListOut = `PID                 PPID                STAT                RSS                 ELAPSED             TIME                COMMAND
4242                4200                Ss                  1024                01:02:03            00:00:01            bash
4250                4242                Sl                  4718592             1-02:03:04          00:10:00            Web Content
4260                4242                D                   2048                00:05               00:00:00            git
`

func TestParseDockerTop(t *testing.T) {
	rows, err := parseDockerTop(topListOut)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %+v", rows)
	}
	b := rows[0]
	if b.PID != 4242 || b.PPID != 4200 || b.State != "S" || b.RSS != 1024*1024 || b.Comm != "bash" ||
		b.Elapsed != time.Hour+2*time.Minute+3*time.Second || b.CPU != time.Second {
		t.Errorf("row 0 = %+v", b)
	}
	if rows[1].Comm != "Web Content" || rows[1].Elapsed != 26*time.Hour+3*time.Minute+4*time.Second || rows[1].CPU != 10*time.Minute {
		t.Errorf("row 1 = %+v", rows[1])
	}
	if rows[2].State != "D" || rows[2].Elapsed != 5*time.Second {
		t.Errorf("row 2 = %+v", rows[2])
	}

	small, err := parseDockerTop("PID RSS COMMAND\n7 300 chromium\n8 100 sh\n")
	if err != nil || len(small) != 2 || small[0].Comm != "chromium" || small[0].RSS != 300*1024 {
		t.Errorf("pid,rss,comm = %+v, %v", small, err)
	}
}

// Anything but the columns asked for is refused whole: a CMD column (args)
// must never be read as part of a name.
func TestParseDockerTopRefuses(t *testing.T) {
	for name, out := range map[string]string{
		"cmd column":     "PID RSS COMMAND CMD\n7 300 sh sh --token=PLANTED\n",
		"default ps":     "UID PID PPID C STIME TTY TIME CMD\nroot 7 1 0 10:00 ? 00:00:00 sh --token=PLANTED\n",
		"no comm last":   "PID COMMAND RSS\n7 sh 300\n",
		"dup column":     "PID RSS RSS COMMAND\n7 1 2 sh\n",
		"no pid":         "RSS COMMAND\n300 sh\n",
		"loose etime":    "PID RSS ELAPSED COMMAND\n7 300 +5 sh\n",
		"hex time":       "PID RSS TIME COMMAND\n7 300 0x10:00 sh\n",
		"exponent time":  "PID RSS TIME COMMAND\n7 300 1e3:00 sh\n",
		"fraction time":  "PID RSS TIME COMMAND\n7 300 00:01.5 sh\n",
		"days w/o hours": "PID RSS ELAPSED COMMAND\n7 300 1-03:21 sh\n",
		"bad pid":        "PID RSS COMMAND\n-7 300 sh\n",
		"bad rss":        "PID RSS COMMAND\n7 3e2 sh\n",
		"bad stat":       "PID STAT RSS COMMAND\n7 1 300 sh\n",
		"no comm":        "PID RSS COMMAND\n7 300\n",
		"empty":          "",
	} {
		if rows, err := parseDockerTop(out); err == nil {
			t.Errorf("%s: accepted %+v", name, rows)
		}
	}
	if rows, err := parseDockerTop("PID RSS COMMAND\n"); err != nil || len(rows) != 0 {
		t.Errorf("header only = %+v, %v; want no rows, no error", rows, err)
	}
}

func TestTopArgsNamesOnly(t *testing.T) {
	for _, a := range [][]string{topArgs("ab-box-1"), topBiggestArgs("ab-box-1")} {
		if a[0] != "top" || a[1] != "ab-box-1" || a[2] != "-o" || !strings.HasSuffix(a[3], ",comm") || len(a) != 4 {
			t.Errorf("argv %q", a)
		}
	}
	if got := strings.Join(topArgs("b"), " "); got != "top b -o pid,ppid,stat,rss,etime,time,comm" {
		t.Errorf("topArgs = %q", got)
	}
	if got := strings.Join(topBiggestArgs("b"), " "); got != "top b -o pid,rss,comm" {
		t.Errorf("topBiggestArgs = %q", got)
	}
}

func TestHostProcListTree(t *testing.T) {
	at := time.Unix(10_000, 0)
	procs := []procinfo.Proc{
		{PID: 104, PPID: 101, Comm: "git", State: 'D', RSS: 4 << 20, StartUnix: 9_990},
		{PID: 100, PPID: 1, Comm: "abduco", State: 'S', RSS: 1 << 20, StartUnix: 9_000},
		{PID: 103, PPID: 102, Comm: "terraform", State: 'R', RSS: -1, StartUnix: 9_900},
		{PID: 101, PPID: 100, Comm: "claude", State: 'S', RSS: 300 << 20, StartUnix: 9_000},
		{PID: 102, PPID: 101, Comm: "bash", State: 'S', RSS: 3 << 20, StartUnix: 9_500},
		{PID: 999, PPID: 1, Comm: "other", RSS: 1},
	}
	l := hostProcList(newProcIndex(procs), 100, nil, 4, at)
	var got []string
	for _, r := range l.Procs {
		got = append(got, fmt.Sprintf("%s/%d", r.Comm, r.Depth))
	}
	if want := "abduco/0 claude/1 bash/2 terraform/3 git/2"; strings.Join(got, " ") != want {
		t.Errorf("order/depth = %q, want %q", strings.Join(got, " "), want)
	}
	if !l.Measuring || l.Boxed || l.Truncated != 0 || !l.At.Equal(at) {
		t.Errorf("list = %+v, want measuring (no rates), not boxed", l)
	}
	tf := l.Procs[3]
	if tf.RSS != nil {
		t.Errorf("terraform RSS = %d, want unknown (nil), never 0", *tf.RSS)
	}
	git := l.Procs[4]
	if git.State != "D" || git.AgeSec != 10 || git.PPID != 101 || git.RSS == nil || *git.RSS != 4<<20 || git.CPUPercent != nil {
		t.Errorf("git row = %+v", git)
	}

	// With rates: a percent of the whole host, a process without one has none.
	pct := map[int]float64{100: 4, 101: 200}
	l = hostProcList(newProcIndex(procs), 100, pct, 4, at)
	if l.Measuring || l.Procs[0].CPUPercent == nil || *l.Procs[0].CPUPercent != 1 || *l.Procs[1].CPUPercent != 50 || l.Procs[2].CPUPercent != nil {
		t.Errorf("rates: %+v", l.Procs)
	}

	// 400 processes: 300 rows, 100 cut.
	big := []procinfo.Proc{{PID: 1000, PPID: 1, Comm: "abduco", RSS: 1}}
	for i := 1; i < 400; i++ {
		big = append(big, procinfo.Proc{PID: 1000 + i, PPID: 1000, Comm: "sh", RSS: 1})
	}
	l = hostProcList(newProcIndex(big), 1000, nil, 4, at)
	if len(l.Procs) != 300 || l.Truncated != 100 {
		t.Errorf("400 processes: %d rows, truncated %d; want 300, 100", len(l.Procs), l.Truncated)
	}

	l = hostProcList(newProcIndex(procs), 77, nil, 4, at)
	if l.Unavailable == "" || len(l.Procs) != 0 {
		t.Errorf("a session process not in the table: %+v", l)
	}
}

func TestBoxProcListBiggestFirst(t *testing.T) {
	at := time.Unix(10_000, 0)
	rows, err := parseDockerTop(topListOut)
	if err != nil {
		t.Fatal(err)
	}
	l := boxProcList(rows, nil, 0, 2, at)
	if !l.Measuring || !l.Boxed {
		t.Errorf("first list: %+v, want measuring and boxed", l)
	}
	var order []string
	for _, r := range l.Procs {
		order = append(order, r.Comm)
		if r.CPUPercent != nil {
			t.Errorf("%s: CPU on the first list", r.Comm)
		}
	}
	if strings.Join(order, ",") != "Web Content,git,bash" {
		t.Errorf("order = %v, want biggest RSS first", order)
	}
	if l.Procs[0].AgeSec != 26*3600+3*60+4 || l.Procs[0].PPID != 4242 || l.Procs[0].Depth != 0 {
		t.Errorf("row = %+v", l.Procs[0])
	}

	// 5 s later: Web Content used 5 s more CPU of a 2-CPU box = 50 %.
	next := []topRow{
		{PID: 4250, PPID: 4242, State: "R", RSS: 1, Elapsed: rows[1].Elapsed + 5*time.Second, CPU: rows[1].CPU + 5*time.Second, Comm: "Web Content"},
		{PID: 4242, PPID: 4200, State: "S", RSS: 2, Elapsed: rows[0].Elapsed + 5*time.Second, CPU: rows[0].CPU, Comm: "bash"},
		// the same pid, but a new process (started 1 s ago): not the old one's base
		{PID: 4260, PPID: 4242, State: "S", RSS: 3, Elapsed: time.Second, CPU: 0, Comm: "git"},
		// one that is older than the window yet missing before: unknown
		{PID: 4270, PPID: 4242, State: "S", RSS: 4, Elapsed: time.Hour, CPU: time.Second, Comm: "make"},
	}
	l = boxProcList(next, rows, 5*time.Second, 2, at.Add(5*time.Second))
	by := map[string]ProcRow{}
	for _, r := range l.Procs {
		by[r.Comm] = r
	}
	if l.Measuring {
		t.Error("second list still measuring")
	}
	if c := by["Web Content"].CPUPercent; c == nil || *c != 50 {
		t.Errorf("Web Content CPU = %v, want 50", c)
	}
	if c := by["bash"].CPUPercent; c == nil || *c != 0 {
		t.Errorf("bash CPU = %v, want 0", c)
	}
	if c := by["git"].CPUPercent; c == nil || *c != 0 {
		t.Errorf("new git CPU = %v, want 0 (its whole CPU time in the window)", c)
	}
	if c := by["make"].CPUPercent; c != nil {
		t.Errorf("make CPU = %v, want unknown", *c)
	}

	many := make([]topRow, 350)
	for i := range many {
		many[i] = topRow{PID: i + 1, RSS: int64(i), Comm: "sh"}
	}
	l = boxProcList(many, nil, 0, 2, at)
	if len(l.Procs) != 300 || l.Truncated != 50 || *l.Procs[0].RSS != 349 {
		t.Errorf("350 rows: %d shown, %d cut, first %d", len(l.Procs), l.Truncated, *l.Procs[0].RSS)
	}
}
