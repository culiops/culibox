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
	return r.sweep(ctx, sweepKind{label: LabelStep, what: "step box", runningAge: sweepRunningAge}, false, nil)
}

// SweepOpen is Sweep's mirror for the boxes of "Open session" (LabelOpen, never
// LabelStep, so neither sweep ever lists the other's): the periodic sweep. A
// live open box is removed by its own session at OpenMaxTime, so a running one
// older than twice that has lost its session (CuliBox crashed or was killed); a
// stopped one goes past sweepGrace. The age is what keeps another CuliBox's
// live box out of it when two share the owner label.
func (r *Runner) SweepOpen(ctx context.Context) (int, error) {
	return r.sweep(ctx, sweepKind{label: LabelOpen, what: "open box", runningAge: 2 * OpenMaxTime}, false, nil)
}

// SweepOpenFolders is the boot sweep of open boxes, run after the session layer
// has dropped every open session (none survives a restart): every open box of
// this instance goes, whatever its age, but only one whose id is in ids, the
// open folders of this data root (OpenFolders). DEV and PROD share one docker
// daemon, and env_label may be unset on both (the same owner label), so a box
// whose folder is not here is the other CuliBox's, and a live one of it. A box
// of ours always has its folder: Close removes the box first. No ids, no
// docker call.
func (r *Runner) SweepOpenFolders(ctx context.Context, ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	only := make(map[string]bool, len(ids))
	for _, id := range ids {
		only[NamePrefix+id] = true
	}
	return r.sweep(ctx, sweepKind{label: LabelOpen, what: "open box", runningAge: 2 * OpenMaxTime}, true, only)
}

// sweepKind is what one sweep selects: the label that marks its boxes, how it
// names them in the log, and how old a running one must be to be a leftover.
type sweepKind struct {
	label, what string
	runningAge  time.Duration
}

// only, when not nil, limits the sweep to the box names in it.
func (r *Runner) sweep(ctx context.Context, k sweepKind, all bool, only map[string]bool) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, sweepTimeout)
	defer cancel()
	out := &capWriter{max: maxSweepBytes}
	args := append(slices.Clone(r.opts.DockerArgs), "ps", "-a",
		"--filter", "label="+k.label,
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
		if len(f) != 3 || !IsName(f[0]) || (only != nil && !only[f[0]]) {
			continue
		}
		created, err := time.Parse(psTime, f[2])
		if err != nil {
			continue
		}
		age := now.Sub(created)
		switch f[1] {
		case "created", "exited", "dead":
			if !all && age < sweepGrace {
				continue
			}
		case "running", "paused", "restarting":
			if !all && age < k.runningAge {
				continue
			}
		default: // removing, or a state this build does not know
			continue
		}
		if ctx.Err() != nil {
			break // out of time: the rest wait for the next sweep
		}
		if err := r.remove(ctx, f[0]); err != nil {
			log.Printf("stepbox: removing leftover %s %s: %v", k.what, f[0], err)
			continue
		}
		log.Printf("stepbox: removed leftover %s %s (%s, %s old)", k.what, f[0], f[1], age.Round(time.Second))
		n++
	}
	return n, nil
}
