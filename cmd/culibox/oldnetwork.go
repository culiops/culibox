package main

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/doctor"
	"github.com/culiops/culibox/internal/egress"
)

// oldNetworkEvery is how often CuliBox looks whether a box of an earlier CuliBox
// still needs the docker network boxes had before #491.
const oldNetworkEvery = 30 * time.Second

// oldNetwork keeps the docker network and the gateway listener Linux boxes used
// before #491 for the boxes of an earlier CuliBox that outlived the update, and
// removes both with the last of them. New boxes never use either. To be deleted
// once no supported upgrade starts from such a version.
type oldNetwork struct {
	svc interface {
		Network() string
		ReadyOldNetwork(ctx context.Context) error
		CloseOldNetwork(ctx context.Context) error
	}
	docker    egress.Docker
	hostPorts func() string // the host services such a box may reach; "" or nil = none to name
	said      string        // the last thing logged, so that a pass does not repeat it
}

// pass looks once. settled: no box is left and the network is gone. Docker that
// does not answer settles nothing and changes nothing.
func (o *oldNetwork) pass(ctx context.Context) (settled bool) {
	out, err := o.docker.Run(ctx, []string{"ps", "--filter", "network=" + o.svc.Network(), "--format", "{{.Names}}"})
	if err != nil {
		o.say("egress: could not ask docker whether a box of an earlier CuliBox still runs; asking again: " + err.Error())
		return false
	}
	names := strings.Fields(out)
	if len(names) == 0 {
		if err := o.svc.CloseOldNetwork(ctx); err != nil {
			o.say("egress: the docker network of earlier CuliBoxes is not needed any more, but it could not be removed; trying again: " + err.Error())
			return false
		}
		return true
	}
	if err := o.svc.ReadyOldNetwork(ctx); err != nil {
		o.say("egress: boxes of an earlier CuliBox (" + strings.Join(names, ", ") + ") have no way to the network; trying again: " + err.Error())
		return false
	}
	msg := "egress: boxes of an earlier CuliBox still run on a docker network: " + strings.Join(names, ", ")
	if o.hostPorts != nil {
		if p := o.hostPorts(); p != "" {
			msg += ". Until their sessions end: " + p
		}
	}
	o.say(msg)
	return false
}

func (o *oldNetwork) say(msg string) {
	if msg != o.said {
		log.Print(msg)
		o.said = msg
	}
}

// watch runs pass every `every` until it settles; stop ends it and waits.
func (o *oldNetwork) watch(every time.Duration) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			pctx, end := context.WithTimeout(ctx, bootReadyTimeout)
			settled := o.pass(pctx)
			end()
			if settled {
				return
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// oldBoxHostPorts are the host services a box on a docker network may reach.
func oldBoxHostPorts() string {
	if r := doctor.CheckHostListeners(); r.Status == doctor.Warn {
		return r.Detail
	}
	return ""
}
