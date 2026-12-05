package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

const testRef = "ghcr.io/culiops/culibox@sha256:0000000000000000000000000000000000000000000000000000000000000000"

func TestRunPrintsVerifiedRef(t *testing.T) {
	var out, errb bytes.Buffer
	var verified string
	rc := run(context.Background(),
		func(context.Context) (string, error) { return testRef, nil },
		func(_ context.Context, ref string) error { verified = ref; return nil },
		&out, &errb)
	if rc != 0 {
		t.Fatalf("rc = %d, want 0 (stderr %q)", rc, errb.String())
	}
	if out.String() != testRef+"\n" {
		t.Errorf("stdout = %q, want the ref and a newline", out.String())
	}
	if verified != testRef {
		t.Errorf("verify got %q, want the resolved ref", verified)
	}
}

func TestRunResolveFails(t *testing.T) {
	var out, errb bytes.Buffer
	called := false
	rc := run(context.Background(),
		func(context.Context) (string, error) { return "", errors.New("no such tag") },
		func(context.Context, string) error { called = true; return nil },
		&out, &errb)
	if rc != 1 {
		t.Fatalf("rc = %d, want 1", rc)
	}
	if called {
		t.Error("verify must not run when nothing resolved")
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want empty (release.yml captures it)", out.String())
	}
	if !strings.Contains(errb.String(), "no such tag") {
		t.Errorf("stderr = %q, want the resolve error", errb.String())
	}
}

func TestRunUnverifiedFails(t *testing.T) {
	var out, errb bytes.Buffer
	rc := run(context.Background(),
		func(context.Context) (string, error) { return testRef, nil },
		func(context.Context, string) error { return errors.New("no attestation found") },
		&out, &errb)
	if rc != 1 {
		t.Fatalf("rc = %d, want 1", rc)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want empty (release.yml captures it with ref=$(...))", out.String())
	}
	for _, want := range []string{testRef, "build provenance", "no attestation found"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("stderr = %q, lacks %q", errb.String(), want)
		}
	}
}
