package doctor

import (
	"context"
	"fmt"
	"strings"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/egress"
)

// On Linux a box has no network (#491): its only way out is its own socket to the
// egress proxy, so there is no host port it could reach and no port of the
// proxy's another account could take. Only a box an earlier CuliBox started, and
// which still runs, has a docker network; for those the two older findings
// (hostlisteners.go, egressport.go) still hold and are said here. macOS has its
// own row for the VM.
const boxNetworkCheck = "box network"

// CheckBoxNetwork is the Linux "box network" row.
func CheckBoxNetwork(c config.Config) Result {
	bin, err := box.LookDocker(c.DockerBin)
	if err != nil {
		return Result{Warn, boxNetworkCheck, "docker not found, so which boxes run is unknown (" + err.Error() + ")"}
	}
	d := box.CLIClient{Bin: bin}
	names := func(ctx context.Context) ([]string, error) {
		out, err := d.Stdout(ctx, []string{"ps", "--filter", "network=" + egress.NetworkName(c.BoxInstance()), "--format", "{{.Names}}"})
		return strings.Fields(out), err
	}
	return checkBoxNetwork(context.Background(), names, CheckHostListeners, func() Result { return CheckEgressPort(c) })
}

func checkBoxNetwork(ctx context.Context, oldBoxes func(context.Context) ([]string, error), hostListeners, egressPort func() Result) Result {
	names, err := oldBoxes(ctx)
	if err != nil {
		return Result{Warn, boxNetworkCheck, fmt.Sprintf("could not ask docker which boxes run (%v), so whether one of an earlier CuliBox still has a network is unknown", err)}
	}
	if len(names) == 0 {
		return Result{Pass, boxNetworkCheck, "boxes have no network; the egress proxy is their only way out"}
	}
	r := Result{Warn, boxNetworkCheck, "started by an earlier CuliBox and still on a docker network: " + strings.Join(names, ", ") +
		". End their sessions; the next session there gets a box without a network"}
	if l := hostListeners(); l.Status != Pass {
		r.Detail += ". Until then: " + l.Detail
	}
	if p := egressPort(); p.Status != Pass {
		r.Detail += ". Also: " + p.Detail
		if p.Status == Fail {
			r.Status = Fail
		}
	}
	return r
}
