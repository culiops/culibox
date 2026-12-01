//go:build linux

package procinfo

import (
	"os"
	"syscall"
	"testing"
	"time"
)

func TestSampleSelfMatchesRusage(t *testing.T) {
	for end := time.Now().Add(300 * time.Millisecond); time.Now().Before(end); {
	}
	procs, err := Sample()
	if err != nil {
		t.Fatal(err)
	}
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		t.Fatal(err)
	}
	tv := func(v syscall.Timeval) time.Duration {
		return time.Duration(v.Sec)*time.Second + time.Duration(v.Usec)*time.Microsecond
	}
	want := tv(ru.Utime) + tv(ru.Stime)
	for _, p := range procs {
		if p.PID != os.Getpid() {
			continue
		}
		if d := p.CPUTime - want; d < -50*time.Millisecond || d > 50*time.Millisecond {
			t.Errorf("CPUTime %v vs rusage %v", p.CPUTime, want)
		}
		if p.RSS <= 0 {
			t.Errorf("RSS = %d", p.RSS)
		}
		if p.PPID != os.Getppid() {
			t.Errorf("PPID = %d, want %d", p.PPID, os.Getppid())
		}
		if p.StartUnix <= 0 || p.StartUnix > float64(time.Now().Unix())+2 { // btime is whole seconds {
			t.Errorf("StartUnix = %v", p.StartUnix)
		}
		return
	}
	t.Fatalf("own pid %d not in %d processes", os.Getpid(), len(procs))
}
