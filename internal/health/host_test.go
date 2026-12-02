package health

import (
	"encoding/binary"
	"encoding/json"
	"runtime"
	"strings"
	"testing"
)

const meminfoOK = `MemTotal:       16384000 kB
MemFree:         1024000 kB
MemAvailable:    8192000 kB
Buffers:          512000 kB
`

func TestParseMeminfo(t *testing.T) {
	total, avail, err := parseMeminfo(meminfoOK)
	if err != nil || total != 16384000*1024 || avail != 8192000*1024 {
		t.Fatalf("got %d %d %v", total, avail, err)
	}
	// An old kernel: no MemAvailable. A fixed reason, never a guess from MemFree.
	_, _, err = parseMeminfo("MemTotal: 1000 kB\nMemFree: 10 kB\n")
	if err == nil || err.Error() != "MemAvailable missing" {
		t.Fatalf("want MemAvailable missing, got %v", err)
	}
	_, _, err = parseMeminfo("MemAvailable: 1000 kB\n")
	if err == nil || err.Error() != "MemTotal missing" {
		t.Fatalf("want MemTotal missing, got %v", err)
	}
	for _, bad := range []string{"", "MemTotal: x kB\nMemAvailable: 1 kB\n", "MemTotal: 1 MB\nMemAvailable: 1 kB\n",
		"MemTotal: 1000 kB\nMemAvailable: -5 kB\n", "MemTotal: 0 kB\nMemAvailable: 0 kB\n"} {
		if _, _, err := parseMeminfo(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
	if _, _, err := parseMeminfo("MemTotal: 100 kB\nMemAvailable: 200 kB\n"); err == nil {
		t.Error("available above total parsed")
	}
}

func TestParseCPULine(t *testing.T) {
	// user nice system idle iowait irq softirq steal guest guest_nice; the
	// double space after "cpu" is what Linux prints for the aggregate line.
	s := "cpu  100 20 30 400 50 5 6 7 8 9\ncpu0 1 2 3 4 5 6 7 8 9 10\nintr 1\n"
	busy, total, err := parseCPULine(s)
	if err != nil {
		t.Fatal(err)
	}
	// total = 100+20+30+400+50+5+6+7 = 618 (guest is already inside user);
	// busy = total - idle - iowait = 618 - 400 - 50 = 168.
	if total != 618 || busy != 168 {
		t.Fatalf("busy=%d total=%d", busy, total)
	}
	if _, _, err := parseCPULine("cpu0 1 2 3 4 5\n"); err == nil {
		t.Error("per-core line taken as the aggregate")
	}
	for _, bad := range []string{"", "cpu\n", "cpu 1 2 3\n", "cpu a b c d e f g h\n", "intr 1 2 3 4 5 6 7 8\n"} {
		if _, _, err := parseCPULine(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
	// A kernel with the five classic fields still works.
	if busy, total, err := parseCPULine("cpu 10 0 10 70 10\n"); err != nil || total != 100 || busy != 20 {
		t.Errorf("short line: %d %d %v", busy, total, err)
	}
}

func TestParseLoadavg(t *testing.T) {
	l, err := parseLoadavg("0.52 1.50 2.25 1/467 12345\n")
	if err != nil || l != [3]float64{0.52, 1.50, 2.25} {
		t.Fatalf("got %v %v", l, err)
	}
	for _, bad := range []string{"", "0.5 1.0\n", "a b c 1/2 3\n", "-1 0 0 1/2 3\n", "NaN 0 0 1/2 3\n"} {
		if _, err := parseLoadavg(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

// loadavgBytes builds the 24-byte struct loadavg { uint32 ldavg[3]; long fscale }
// of arm64 and amd64 macOS: three uint32, 4 bytes of padding, an 8-byte long.
func loadavgBytes(a, b, c uint32, fscale uint64) []byte {
	buf := make([]byte, 24)
	binary.LittleEndian.PutUint32(buf[0:], a)
	binary.LittleEndian.PutUint32(buf[4:], b)
	binary.LittleEndian.PutUint32(buf[8:], c)
	binary.LittleEndian.PutUint64(buf[16:], fscale)
	return buf
}

func TestParseDarwinLoadavg(t *testing.T) {
	l, err := parseDarwinLoadavg(loadavgBytes(2048, 4096, 1024, 2048))
	if err != nil || l != [3]float64{1, 2, 0.5} {
		t.Fatalf("got %v %v", l, err)
	}
	// Padding bytes are not read: garbage there changes nothing.
	b := loadavgBytes(2048, 2048, 2048, 2048)
	copy(b[12:16], []byte{0xff, 0xff, 0xff, 0xff})
	if l, err := parseDarwinLoadavg(b); err != nil || l != [3]float64{1, 1, 1} {
		t.Errorf("padding read: %v %v", l, err)
	}
	for name, bad := range map[string][]byte{
		"nil": nil, "short": make([]byte, 12), "old 16-byte layout": make([]byte, 16),
		"fscale zero": loadavgBytes(1, 2, 3, 0), "fscale huge": loadavgBytes(1, 2, 3, 1<<40),
	} {
		if _, err := parseDarwinLoadavg(bad); err == nil {
			t.Errorf("%s parsed", name)
		}
	}
}

func TestCPUDelta(t *testing.T) {
	if p := cpuDelta(nil, hostRaw{busy: 10, total: 100}); p != nil {
		t.Errorf("first sample gave %v, want nil (measuring)", *p)
	}
	p := cpuDelta(&hostRaw{busy: 10, total: 100}, hostRaw{busy: 30, total: 200})
	if p == nil || *p != 20 {
		t.Fatalf("got %v want 20", p)
	}
	// No ticks passed, or the counters went down: no rate, not 0.
	if p := cpuDelta(&hostRaw{busy: 10, total: 100}, hostRaw{busy: 10, total: 100}); p != nil {
		t.Errorf("no time passed gave %v", *p)
	}
	if p := cpuDelta(&hostRaw{busy: 50, total: 500}, hostRaw{busy: 10, total: 100}); p != nil {
		t.Errorf("backwards counters gave %v", *p)
	}
	// A failed /proc/stat read is stored as a zero hostRaw: it is "no previous
	// reading", never a since-boot average.
	if p := cpuDelta(&hostRaw{}, hostRaw{busy: 500, total: 1000}); p != nil {
		t.Errorf("zero prev gave %v, want nil", *p)
	}
	// busy can never exceed total, but a torn read must not give > 100.
	if p := cpuDelta(&hostRaw{busy: 1, total: 1}, hostRaw{busy: 500, total: 100 + 1}); p == nil || *p != 100 {
		t.Errorf("capped: %v", p)
	}
}

func TestReadHostFirstSampleIsMeasuring(t *testing.T) {
	h, raw := readHost(nil, nil, nil)
	if h.CPUPercent != nil {
		t.Errorf("first sample CPUPercent = %v, want nil", *h.CPUPercent)
	}
	if h.Cores < 1 || h.At.IsZero() || h.Method == "" {
		t.Errorf("host = %+v", h)
	}
	if runtime.GOOS == "linux" {
		if raw.total == 0 || h.Method != hostMethodProc {
			t.Errorf("linux ticks not returned: raw=%+v method=%q", raw, h.Method)
		}
		if h2, _ := readHost(nil, nil, &raw); h2.CPUPercent != nil && (*h2.CPUPercent < 0 || *h2.CPUPercent > 100) {
			t.Errorf("second sample out of range: %v", *h2.CPUPercent)
		}
	} else if raw != (hostRaw{}) {
		t.Errorf("darwin raw = %+v, want zero", raw)
	}
	// darwin: per-process rates sum over the cores, capped at 100.
	if runtime.GOOS == "darwin" {
		hd, _ := readHost(nil, map[int]float64{1: 1e6}, nil)
		if hd.CPUPercent == nil || *hd.CPUPercent != 100 {
			t.Errorf("darwin cap: %v", hd.CPUPercent)
		}
	}
	// Numbers are present or Unavailable says why: never both missing.
	if h.Unavailable == "" && (h.MemTotal == nil || h.MemAvailable == nil || h.Load == nil) {
		t.Errorf("silent gap: %+v", h)
	}
	if h.MemTotal != nil && h.MemAvailable != nil && *h.MemAvailable > *h.MemTotal {
		t.Errorf("available above total: %+v", h)
	}
}

func TestHostJSON(t *testing.T) {
	h := Host{Method: hostMethodProc, Unavailable: "MemAvailable missing"}
	b, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{`"at"`, `"cores"`, `"method"`, `"unavailable":"MemAvailable missing"`} {
		if !strings.Contains(s, want) {
			t.Errorf("%s missing in %s", want, s)
		}
	}
	// Unmeasured numbers are absent, not 0.
	for _, no := range []string{"mem_total", "mem_available", "cpu_percent", `"load"`} {
		if strings.Contains(s, no) {
			t.Errorf("%s present in %s", no, s)
		}
	}
	total, avail, cpu := int64(8), int64(4), 12.5
	h = Host{MemTotal: &total, MemAvailable: &avail, CPUPercent: &cpu, Load: &[3]float64{1, 2, 3}}
	b, _ = json.Marshal(h)
	for _, want := range []string{`"mem_total":8`, `"mem_available":4`, `"cpu_percent":12.5`, `"load":[1,2,3]`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("%s missing in %s", want, b)
		}
	}
}

func TestSumCPU(t *testing.T) {
	if p := sumCPU(nil, 4); p != nil {
		t.Errorf("nil map gave %v, want nil (measuring)", *p)
	}
	// Every pid unknown: no figure, not 0.
	if p := sumCPU(map[int]float64{}, 4); p != nil {
		t.Errorf("empty map gave %v, want nil", *p)
	}
	if p := sumCPU(map[int]float64{1: 100, 2: 60}, 4); p == nil || *p != 40 {
		t.Errorf("got %v want 40", p)
	}
	if p := sumCPU(map[int]float64{1: 1e6}, 4); p == nil || *p != 100 {
		t.Errorf("cap: %v", p)
	}
	if p := sumCPU(map[int]float64{1: 10}, 0); p != nil {
		t.Errorf("no cores gave %v", *p)
	}
}
