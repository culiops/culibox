package doctor

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestBoxNetworkRow(t *testing.T) {
	names := func(n []string, err error) func(context.Context) ([]string, error) {
		return func(context.Context) ([]string, error) { return n, err }
	}
	quiet := func() Result { return Result{Pass, "x", "nothing"} }
	ports := func() Result { return Result{Warn, "x", "TCP ports 22 listen on all addresses"} }
	taken := func() Result { return Result{Fail, "x", "another account (uid 7) has a socket"} }
	never := func() Result { t.Error("looked at the host without an old box"); return Result{} }

	r := checkBoxNetwork(context.Background(), names(nil, nil), never, never)
	if r != (Result{Pass, "box network", "boxes have no network; the egress proxy is their only way out"}) {
		t.Errorf("%+v", r)
	}
	r = checkBoxNetwork(context.Background(), names(nil, errors.New("docker is away")), never, never)
	if r.Status != Warn || !strings.Contains(r.Detail, "docker is away") {
		t.Errorf("%+v", r)
	}
	old := names([]string{"ab-box-1", "ab-box-2"}, nil)
	r = checkBoxNetwork(context.Background(), old, ports, quiet)
	for _, want := range []string{"ab-box-1, ab-box-2", "earlier CuliBox", "End their sessions", "TCP ports 22"} {
		if r.Status != Warn || !strings.Contains(r.Detail, want) {
			t.Errorf("%+v, want %q", r, want)
		}
	}
	if r = checkBoxNetwork(context.Background(), old, quiet, quiet); r.Status != Warn || strings.Contains(r.Detail, "nothing") {
		t.Errorf("%+v", r)
	}
	if r = checkBoxNetwork(context.Background(), old, quiet, taken); r.Status != Fail || !strings.Contains(r.Detail, "uid 7") {
		t.Errorf("%+v", r)
	}
}
