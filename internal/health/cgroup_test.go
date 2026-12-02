package health

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func i64(v int64) *int64               { return &v }
func f64(v float64) *float64           { return &v }
func near(a, b float64) bool           { return math.Abs(a-b) < 0.05 }
func pctOf(max int64, p float64) int64 { return int64(float64(max) * p / 100) }

// cappedFiles is a box with a 2 GiB memory cap, 2 CPUs, PSI full avg60 50.
func cappedFiles() cgroupFiles {
	return cgroupFiles{
		"memory.current":  "1073741824\n",
		"memory.max":      "2147483648\n",
		"memory.events":   "low 0\nhigh 0\nmax 12\noom 1\noom_kill 1\noom_group_kill 0\n",
		"memory.pressure": "some avg10=0.00 avg60=0.00 avg300=0.00 total=0\nfull avg10=1.00 avg60=50.00 avg300=20.00 total=123\n",
		"cpu.stat":        "usage_usec 5000000\nuser_usec 4000000\nsystem_usec 1000000\n",
		"cpu.max":         "200000 100000\n",
	}
}

func without(f cgroupFiles, names ...string) cgroupFiles {
	out := cgroupFiles{}
	for k, v := range f {
		out[k] = v
	}
	for _, n := range names {
		delete(out, n)
	}
	return out
}

func with(f cgroupFiles, name, val string) cgroupFiles {
	out := without(f)
	out[name] = val
	return out
}

func TestParseCgroup(t *testing.T) {
	st, why := parseCgroup(cappedFiles())
	if why != "" {
		t.Fatalf("capped: unavailable %q", why)
	}
	if st.MemCurrent != gib || st.MemMax == nil || *st.MemMax != 2*gib {
		t.Errorf("capped memory: %+v", st)
	}
	if st.EventsMax != 12 || st.OOMKill != 1 {
		t.Errorf("events: max %d oom_kill %d, want 12 and 1", st.EventsMax, st.OOMKill)
	}
	if st.PSIFull60 == nil || *st.PSIFull60 != 50 {
		t.Errorf("PSI full avg60 = %v, want 50", st.PSIFull60)
	}
	if st.UsageUsec != 5000000 {
		t.Errorf("usage_usec = %d", st.UsageUsec)
	}
	if st.CPUCap == nil || *st.CPUCap != 2.0 {
		t.Errorf("CPU cap = %v, want 2", st.CPUCap)
	}

	unc := with(with(without(cappedFiles(), "memory.pressure"), "memory.max", "max\n"), "cpu.max", "max 100000\n")
	st, why = parseCgroup(unc)
	if why != "" {
		t.Fatalf("uncapped: unavailable %q", why)
	}
	if st.MemMax != nil || st.CPUCap != nil {
		t.Errorf("uncapped: MemMax %v CPUCap %v, want nil and nil", st.MemMax, st.CPUCap)
	}
	if st.PSIFull60 != nil {
		t.Errorf("missing memory.pressure: PSI = %v, want nil", *st.PSIFull60)
	}
	if st.PSIUnavailable != unavailNoPSI {
		t.Errorf("missing memory.pressure: reason %q, want %q", st.PSIUnavailable, unavailNoPSI)
	}

	// memory.stat is optional: inactive_file read when present and well formed,
	// 0 otherwise (near then uses memory.current, as before).
	st, why = parseCgroup(with(cappedFiles(), "memory.stat", "anon 1000\nfile 9000\ninactive_file 4096\nactive_file 10\n"))
	if why != "" || st.InactiveFile != 4096 {
		t.Errorf("memory.stat: inactive_file %d %q, want 4096", st.InactiveFile, why)
	}
	for name, v := range map[string]string{"garbage": "inactive_file lots\n", "no key": "anon 1\n", "too big": "inactive_file 9999999999999\n"} {
		st, why = parseCgroup(with(cappedFiles(), "memory.stat", v))
		if why != "" || st.InactiveFile != 0 {
			t.Errorf("memory.stat %s: inactive_file %d %q, want 0 and no reason", name, st.InactiveFile, why)
		}
	}

	st, why = parseCgroup(with(cappedFiles(), "cpu.max", "150000 100000\n"))
	if why != "" || st.CPUCap == nil || *st.CPUCap != 1.5 {
		t.Errorf("1.5 CPUs: %v %q", st.CPUCap, why)
	}
	// No cpu controller in the box's cgroup: no cpu.max, no CPU cap enforced.
	st, why = parseCgroup(without(cappedFiles(), "cpu.max"))
	if why != "" || st.CPUCap != nil {
		t.Errorf("no cpu.max: %v %q", st.CPUCap, why)
	}
	st, why = parseCgroup(with(cappedFiles(), "memory.pressure", "garbage\n"))
	if why != "" || st.PSIFull60 != nil || st.PSIUnavailable != unavailPSIUnreadable {
		t.Errorf("malformed pressure: %v %q %q", st.PSIFull60, st.PSIUnavailable, why)
	}

	for name, f := range map[string]cgroupFiles{
		"no memory.current":  without(cappedFiles(), "memory.current"),
		"no memory.max":      without(cappedFiles(), "memory.max"),
		"no memory.events":   without(cappedFiles(), "memory.events"),
		"no cpu.stat":        without(cappedFiles(), "cpu.stat"),
		"bad memory.current": with(cappedFiles(), "memory.current", "lots\n"),
		"negative current":   with(cappedFiles(), "memory.current", "-1\n"),
		"bad memory.max":     with(cappedFiles(), "memory.max", "12x\n"),
		"no usage_usec":      with(cappedFiles(), "cpu.stat", "user_usec 1\n"),
		"bad cpu.max":        with(cappedFiles(), "cpu.max", "200000\n"),
		"zero cpu period":    with(cappedFiles(), "cpu.max", "200000 0\n"),
		"bad events":         with(cappedFiles(), "memory.events", "max twelve\n"),
		"no oom_kill":        with(cappedFiles(), "memory.events", "low 0\nhigh 0\nmax 12\noom 1\n"),
		"no max event":       with(cappedFiles(), "memory.events", "low 0\nhigh 0\noom 1\noom_kill 1\n"),
	} {
		if _, why := parseCgroup(f); why == "" {
			t.Errorf("%s: want an unavailable reason", name)
		}
	}
}

func capStat(pct float64, psi *float64, eventsMax int64) cgroupStat {
	max := 5 * gib
	return cgroupStat{MemCurrent: pctOf(max, pct), MemMax: i64(max), PSIFull60: psi, EventsMax: eventsMax}
}

func TestAtCap(t *testing.T) {
	prev12 := capStat(96, nil, 12)
	cases := []struct {
		name         string
		cur          cgroupStat
		prev         *cgroupStat
		at, measured bool
	}{
		{"incident 99.94 % and PSI 50", capStat(99.94, f64(50), 0), nil, true, true},
		{"96 % and PSI 5", capStat(96, f64(5), 0), nil, false, true},
		{"94 % and PSI 80", capStat(94, f64(80), 0), nil, false, true},
		{"exactly 95 % and PSI 11", capStat(95, f64(11), 0), nil, true, true},
		{"99 % and PSI exactly 10", capStat(99, f64(10), 0), nil, false, true},
		// Measured on Linux (host row H3, 2026-12-01): a box held at 99.9 % of
		// its cap reclaims (memory.events max kept rising) and gets OOM kills,
		// while PSI full avg60 stays near 1, so a rise counts with PSI too.
		{"99.9 % and PSI 1.14, max 12 -> 13", capStat(99.9, f64(1.14), 13), ptrStat(capStat(99, f64(1), 12)), true, true},
		{"96 % and PSI 1, max unchanged", capStat(96, f64(1), 12), ptrStat(capStat(96, f64(1), 12)), false, true},
		{"94 % and PSI 1, max rose", capStat(94, f64(1), 13), ptrStat(capStat(94, f64(1), 12)), false, true},
		{"96 % and PSI 1, max rose, first sample", capStat(96, f64(1), 13), nil, false, true},
		// Page cache is reclaimable: a box whose usage is mostly inactive file
		// cache churns memory.events max while healthy, so near uses the
		// working set (memory.current - inactive_file), as docker stats does.
		{"99 % of it inactive cache, PSI 1, max rose", withInactive(capStat(99, f64(1), 13), 60), ptrStat(capStat(99, f64(1), 12)), false, true},
		{"99 %, 3 % inactive cache, PSI 1, max rose", withInactive(capStat(99, f64(1), 13), 3), ptrStat(capStat(99, f64(1), 12)), true, true},
		{"99 % of it inactive cache, PSI 50", withInactive(capStat(99, f64(50), 0), 60), nil, false, true},
		{"no PSI, 96 %, max 12 -> 13", capStat(96, nil, 13), &prev12, true, false},
		{"no PSI, 96 %, max unchanged", capStat(96, nil, 12), &prev12, false, false},
		{"no PSI, 96 %, first sample", capStat(96, nil, 13), nil, false, false},
		{"no PSI, 90 %, max rose", capStat(90, nil, 13), &prev12, false, false},
		{"no cap, PSI 80", cgroupStat{MemCurrent: 9 * gib, PSIFull60: f64(80)}, nil, false, true},
		{"no cap, no PSI", cgroupStat{MemCurrent: 9 * gib, EventsMax: 13}, &prev12, false, false},
	}
	for _, c := range cases {
		at, measured := atCap(c.cur, c.prev)
		if at != c.at || measured != c.measured {
			t.Errorf("%s: at %v measured %v, want %v %v", c.name, at, measured, c.at, c.measured)
		}
	}
}

func TestBoxFromRestart(t *testing.T) {
	prev := cgroupStat{Pid: 10, MemCurrent: gib, UsageUsec: 9e9, OOMKill: 3}
	cur := cgroupStat{Pid: 10, MemCurrent: gib, UsageUsec: 1e6, OOMKill: 0}
	b := boxFrom("ab-box-1", cur, &prev, time.Second, 4)
	if b.CPUPercent != nil {
		t.Errorf("usage_usec dropped: CPU %v, want nil (measuring)", *b.CPUPercent)
	}
	if !b.Measuring {
		t.Error("usage_usec dropped: want Measuring")
	}
	if b.OOMRose {
		t.Error("oom_kill dropped 3 -> 0: no rise")
	}

	// Same counters going up, but a new init pid: a restarted box whose
	// counters already passed the old ones.
	prev = cgroupStat{Pid: 10, UsageUsec: 1e6, OOMKill: 3}
	cur = cgroupStat{Pid: 20, UsageUsec: 2e6, OOMKill: 5}
	b = boxFrom("ab-box-1", cur, &prev, time.Second, 4)
	if b.CPUPercent != nil || !b.Measuring || b.OOMRose {
		t.Errorf("new pid: CPU %v measuring %v rose %v, want nil true false", b.CPUPercent, b.Measuring, b.OOMRose)
	}
	if b.OOMKills != 5 {
		t.Errorf("OOMKills = %d, want 5 (since the box started)", b.OOMKills)
	}

	// Same box, kills rose: highlighted.
	cur = cgroupStat{Pid: 10, UsageUsec: 2e6, OOMKill: 4}
	b = boxFrom("ab-box-1", cur, &prev, time.Second, 4)
	if !b.OOMRose || b.OOMKills != 4 {
		t.Errorf("same box 3 -> 4: rose %v kills %d", b.OOMRose, b.OOMKills)
	}

	// No PSI, events max rose but the box restarted: not at cap.
	max := 5 * gib
	prev = cgroupStat{Pid: 10, MemCurrent: max, MemMax: i64(max), EventsMax: 1}
	cur = cgroupStat{Pid: 20, MemCurrent: max, MemMax: i64(max), EventsMax: 7}
	if b = boxFrom("ab-box-1", cur, &prev, time.Second, 4); b.AtCap {
		t.Error("restarted box: events max of another start is no rise")
	}
}

func TestBoxCPUBasis(t *testing.T) {
	prev := cgroupStat{UsageUsec: 1e6}
	cur := cgroupStat{UsageUsec: 2e6, CPUCap: f64(2)}
	b := boxFrom("ab-box-1", cur, &prev, time.Second, 6)
	if b.CPUPercent == nil || !near(*b.CPUPercent, 50) || b.CPUOf != CPUOfCap {
		t.Errorf("cap 2: %v of %q, want 50 of cap", b.CPUPercent, b.CPUOf)
	}
	if b.CPUCap == nil || *b.CPUCap != 2 || b.Measuring {
		t.Errorf("cap 2: CPUCap %v measuring %v", b.CPUCap, b.Measuring)
	}

	cur = cgroupStat{UsageUsec: 2e6}
	b = boxFrom("ab-box-1", cur, &prev, time.Second, 6)
	if b.CPUPercent == nil || !near(*b.CPUPercent, 16.7) || b.CPUOf != CPUOfCores || b.Cores != 6 {
		t.Errorf("no cap, 6 cores: %v of %q (%d cores), want 16.7 of cores", b.CPUPercent, b.CPUOf, b.Cores)
	}

	// First sample, or too short a window: absent and measuring, never 0.
	for name, c := range map[string]struct {
		prev *cgroupStat
		wall time.Duration
	}{"first": {nil, time.Second}, "short window": {&prev, 100 * time.Millisecond}} {
		b = boxFrom("ab-box-1", cur, c.prev, c.wall, 6)
		if b.CPUPercent != nil || !b.Measuring {
			t.Errorf("%s: CPU %v measuring %v, want nil and true", name, b.CPUPercent, b.Measuring)
		}
	}

	// A rate never exceeds the whole basis.
	cur = cgroupStat{UsageUsec: 1e6 + 9e6, CPUCap: f64(2)}
	b = boxFrom("ab-box-1", cur, &prev, time.Second, 6)
	if b.CPUPercent == nil || *b.CPUPercent != 100 {
		t.Errorf("over the cap: %v, want 100", b.CPUPercent)
	}
}

func TestBoxFromMemoryAndPressure(t *testing.T) {
	st, why := parseCgroup(cappedFiles())
	if why != "" {
		t.Fatal(why)
	}
	b := boxFrom("ab-box-1", st, nil, time.Second, 4)
	if b.Name != "ab-box-1" || b.MemBytes != gib || b.MemCap == nil || *b.MemCap != 2*gib {
		t.Errorf("memory: %+v", b)
	}
	if b.PSIFullAvg60 == nil || *b.PSIFullAvg60 != 50 || b.PSIUnavailable != "" || !b.PressureMeasured {
		t.Errorf("pressure: %v %q measured %v", b.PSIFullAvg60, b.PSIUnavailable, b.PressureMeasured)
	}
	if b.AtCap {
		t.Error("50 % of the cap is not at the cap")
	}
	if b.OOMKills != 1 || b.OOMRose {
		t.Errorf("first sample: kills %d rose %v, want 1 false", b.OOMKills, b.OOMRose)
	}

	st, _ = parseCgroup(without(cappedFiles(), "memory.pressure"))
	b = boxFrom("ab-box-1", st, nil, time.Second, 4)
	if b.PSIFullAvg60 != nil || b.PSIUnavailable != unavailNoPSI || b.PressureMeasured {
		t.Errorf("no PSI: %v %q measured %v", b.PSIFullAvg60, b.PSIUnavailable, b.PressureMeasured)
	}
}

func TestStatOf(t *testing.T) {
	ref := BoxRef{Name: "ab-box-1", ID: testID('a'), Pid: 4242}
	st, why := statOf(ref, BoxRead{Files: cappedFiles()})
	if why != "" || st.Pid != 4242 {
		t.Errorf("read: pid %d why %q", st.Pid, why)
	}
	if _, why = statOf(ref, BoxRead{Unavailable: unavailNotRunning}); why != unavailNotRunning {
		t.Errorf("reader reason must win: %q", why)
	}
	if _, why = statOf(ref, BoxRead{Files: without(cappedFiles(), "cpu.stat")}); why == "" {
		t.Error("a parse failure must give a reason")
	}
}

func TestBoxJSON(t *testing.T) {
	b := boxFrom("ab-box-1", cgroupStat{MemCurrent: gib}, nil, time.Second, 4)
	raw, err := json.Marshal(Snapshot{Schema: Schema, Boxes: []Box{b}})
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, k := range []string{`"boxes":[`, `"name":"ab-box-1"`, `"mem_bytes":`, `"cpu_of":"cores"`, `"cores":4`,
		`"oom_kills":0`, `"oom_rose":false`, `"at_cap":false`, `"pressure_measured":false`, `"measuring":true`,
		`"psi_unavailable":"pressure not measured"`} {
		if !strings.Contains(s, k) {
			t.Errorf("missing %s in %s", k, s)
		}
	}
	if strings.Contains(s, "cpu_percent") {
		t.Errorf("cpu_percent must be absent while measuring: %s", s)
	}
	b.CPUPercent, b.PSIFullAvg60 = f64(12.5), f64(3)
	raw, _ = json.Marshal(b)
	if !strings.Contains(string(raw), `"cpu_percent":12.5`) || !strings.Contains(string(raw), `"psi_full_avg60":3`) {
		t.Errorf("tags: %s", raw)
	}
}

func ptrStat(s cgroupStat) *cgroupStat { return &s }

// withInactive sets inactive_file to pct % of the 5 GiB cap capStat uses.
func withInactive(s cgroupStat, pct float64) cgroupStat {
	s.InactiveFile = pctOf(5*gib, pct)
	return s
}
