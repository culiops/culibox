package stepbox

import (
	"context"
	"io"
	"log"
	"slices"
	"strings"
	"time"
)

const (
	// sweepGrace is how old a stopped step box must be before a sweep removes
	// it. --rm removes a box that ran; a stopped one is a box that never
	// started (its client killed between create and start, or CuliBox stopped),
	// and nobody is left to start it once it is this old.
	sweepGrace = 2 * time.Minute
	// sweepRunningAge is how old a running step box must be before a sweep
	// removes it (R5): twice the longest step limit. A live step is removed by
	// its own run at its limit, so a box this old has lost its runner (CuliBox
	// crashed or was killed mid-step).
	sweepRunningAge = 2 * MaxStepTime
	// sweepTimeout bounds one whole sweep, the listing and every removal;
	// maxSweepBytes its listing (rows past either wait for the next sweep).
	sweepTimeout  = 2 * time.Minute
	maxSweepBytes = 1 << 20

	// psFormat is the sweep's docker ps --format; psTime the layout of
	// {{.CreatedAt}}.
	psFormat = "{{.Names}}\t{{.State}}\t{{.CreatedAt}}"
	psTime   = "2006-01-02 15:04:05 -0700 MST"
)

// Sweep removes the step boxes this CuliBox instance left behind (the
// internal/gitview sweep pattern, R5): only boxes with LabelStep and this
// instance's LabelOwner, named exactly as newName makes them; stopped ones older
// than sweepGrace, and running ones older than twice the longest step limit,
// because DEV and PROD share one docker daemon here and a crash mid-step leaves
// a running box nobody removes. Young boxes, other names and rows it cannot
// read are kept. One deadline bounds the whole sweep. It returns how many it
// removed (a removal that failed is not counted).
func (r *Runner) Sweep(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, sweepTimeout)
	defer cancel()
	out := &capWriter{max: maxSweepBytes}
	args := append(slices.Clone(r.opts.DockerArgs), "ps", "-a",
		"--filter", "label="+LabelStep,
		"--filter", "label="+LabelOwner+"="+r.opts.Instance,
		"--filter", "name=^"+NamePrefix,
		"--format", psFormat)
	if err := r.opts.Docker.Run(ctx, args, nil, nil, out, io.Discard); err != nil && !out.cut {
		return 0, err
	}
	now := r.opts.Now()
	// Only whole lines: a capped listing ends mid-row.
	text := string(out.b)
	if i := strings.LastIndexByte(text, '\n'); i >= 0 {
		text = text[:i]
	} else {
		text = ""
	}
	n := 0
	for _, line := range strings.Split(text, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 3 || !IsName(f[0]) {
			continue
		}
		created, err := time.Parse(psTime, f[2])
		if err != nil {
			continue
		}
		age := now.Sub(created)
		switch f[1] {
		case "created", "exited", "dead":
			if age < sweepGrace {
				continue
			}
		case "running", "paused", "restarting":
			if age < sweepRunningAge {
				continue
			}
		default: // removing, or a state this build does not know
			continue
		}
		if ctx.Err() != nil {
			break // out of time: the rest wait for the next sweep
		}
		if err := r.remove(ctx, f[0]); err != nil {
			log.Printf("stepbox: removing leftover step box %s: %v", f[0], err)
			continue
		}
		log.Printf("stepbox: removed leftover step box %s (%s, %s old)", f[0], f[1], age.Round(time.Second))
		n++
	}
	return n, nil
}
