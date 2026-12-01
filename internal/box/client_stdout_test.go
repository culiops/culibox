package box

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeDockerScript writes an executable stand-in for the docker binary.
func fakeDockerScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// A docker that hangs while a child holds its stdout pipe must still end at the
// caller's deadline (plus WaitDelay), not when the child lets go (#256).
func TestStdoutEndsAtDeadlineWhenChildHoldsPipe(t *testing.T) {
	c := CLIClient{Bin: fakeDockerScript(t, "sleep 6 &\nsleep 6")}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.Stdout(ctx, []string{"system", "df"})
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("Stdout took %v, want about the 300 ms deadline plus WaitDelay", took)
	}
	if err == nil {
		t.Error("want an error after the deadline")
	}
}

// docker exits 0 and prints its answer, but a child keeps the pipe open: the
// answer is good (same rule as Ping and HasRuntime).
func TestStdoutAnswerSurvivesChildHoldingPipe(t *testing.T) {
	c := CLIClient{Bin: fakeDockerScript(t, "sleep 6 &\necho answer")}
	start := time.Now()
	out, err := c.Stdout(context.Background(), []string{"info"})
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("Stdout took %v, want about WaitDelay", took)
	}
	if err != nil || out != "answer" {
		t.Errorf("Stdout = %q, %v; want \"answer\", nil", out, err)
	}
}
