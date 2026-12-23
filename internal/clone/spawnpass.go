package clone

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The spawn pass (#411): at a spawn with auto-return, one container lists the
// clone for the return and then refreshes it, where the pair ran two (the
// listing container, then the refresh container), each a `docker run` of
// about a second and a quarter. It is the refresh container with a listing put
// in front of its script: the same flags, env, mounts and label, so the
// listing runs with the clone read-write, which the box owns anyway, and its
// git still takes no optional lock (listCommands).
//
// Order: the pair returned first and refreshed second. Here the refresh's host
// work (base, record, stale SHAs) runs before the container, and the return's
// host work (HeadInHost per branch, the fetches) after it. That is the same
// outcome because, without merge-home, nothing a return does moves host base:
// a fetch writes only box/<b> and a quarantine ref, and its AppendBase of the
// same host base is a no-op after the refresh's. The listing runs before the
// refresh's fast-forward, as it did, and that fast-forward moves only local
// <base>, to a host commit, which is home already. Merge-home can move host
// base, so it keeps the pair.

// listHeader opens the spawn pass's output: "#culibox-list <rc> <bytes>",
// where rc is the listing's exit status and bytes the full size of the frame
// body (the listing, or its stderr's tail when rc is not 0); the body's first
// min(bytes, maxListBytes) bytes follow, then the refresh report. Only the fixed script prints it, and before any box-made text.
const listHeader = "#culibox-list"

// maxListHeader bounds the header line, its newline included.
const maxListHeader = 64

// maxListErr is how much of a failed listing's stderr the spawn pass sends.
const maxListErr = 1024

var listHeaderRE = regexp.MustCompile(`^` + listHeader + ` (0|[1-9][0-9]{0,2}) (0|[1-9][0-9]{0,15})$`)

// spawnPassScript is the spawn pass's program: listCommands in a subshell under
// set -e into a file on the HOME tmpfs, its stderr into another; the header;
// the frame body, which is the listing's first maxListBytes bytes, or, when the
// listing failed, the last maxListErr bytes of its stderr (git's own words);
// then refreshScript itself, whose report goes last. Both files are removed
// before the refresh runs. Every value is positional, as refreshScript has
// them: $1 is the clone dir. $((n)) turns wc's count into a bare number.
func spawnPassScript() string {
	return "(\nset -e\n" + listCommands + `) > "$HOME/culibox-list" 2> "$HOME/culibox-list-err"
rc=$?
if [ "$rc" -ne 0 ]; then
tail -c ` + strconv.Itoa(maxListErr) + ` "$HOME/culibox-list-err" > "$HOME/culibox-list"
fi
n=$(wc -c < "$HOME/culibox-list")
printf '` + listHeader + ` %s %s\n' "$rc" "$((n))"
head -c ` + strconv.Itoa(maxListBytes) + ` "$HOME/culibox-list"
rm -f "$HOME/culibox-list" "$HOME/culibox-list-err"
` + refreshScript
}

// SpawnPassArgs is the docker argv (after "docker") of the spawn pass:
// RefreshArgs, with spawnPassScript in place of refreshScript.
func SpawnPassArgs(r RefreshRequest, base string, stale []string, name string) []string {
	args := RefreshArgs(r, base, stale, name)
	// ... "--entrypoint", "sh", <image>, "-c", <script>, ...
	i := slices.Index(args, "--entrypoint") + 4
	if i < 4 || i >= len(args) || args[i-1] != "-c" || args[i] != refreshScript {
		panic("clone: RefreshArgs has no script where SpawnPassArgs expects it")
	}
	args[i] = spawnPassScript()
	return args
}

// spawnPassOut is the spawn pass's output, split.
type spawnPassOut struct {
	rc     int    // the listing's exit status
	list   string // the listing, at most maxListBytes
	over   bool   // the listing was longer than maxListBytes
	report []byte // the refresh report, at most maxReportBytes
}

// parseSpawnPass splits the spawn pass's output. ok is false when there is no
// complete, well-formed header or the listing it announces is cut short.
func parseSpawnPass(out []byte) (spawnPassOut, bool) {
	nl := bytes.IndexByte(out[:min(len(out), maxListHeader)], '\n')
	if nl < 0 {
		return spawnPassOut{}, false
	}
	m := listHeaderRE.FindSubmatch(out[:nl])
	if m == nil {
		return spawnPassOut{}, false
	}
	rc, err := strconv.Atoi(string(m[1]))
	if err != nil || rc > 255 {
		return spawnPassOut{}, false
	}
	n, err := strconv.ParseInt(string(m[2]), 10, 64)
	if err != nil {
		return spawnPassOut{}, false
	}
	rest := out[nl+1:]
	k := int(min(n, maxListBytes))
	if len(rest) < k {
		return spawnPassOut{}, false
	}
	report := rest[k:]
	return spawnPassOut{rc: rc, list: string(rest[:k]), over: n > maxListBytes, report: report[:min(len(report), maxReportBytes)]}, true
}

// errListCut is the listing's error when the spawn pass exited 0 without a
// complete frame.
var errListCut = errors.New("the combined listing was cut")

// ReturnAndRefresh is a spawn's return then refresh: Return under a
// returnBudget deadline, then Refresh(ctx, fr), with the same results, but with
// one container where it can (see the spawn pass above). It can when the
// return may run a container (returnPrecheck), the refresh would run its own
// (not skipped, a host base, recorded), and the clone does not merge home.
// Otherwise it runs that pair. The budgets keep the pair's shape: the refresh's
// host work and the container run under ctx, as the refresh container did, and
// the return's budget (> 0) starts when the container has exited, so its
// fetches have all of it.
func ReturnAndRefresh(ctx context.Context, returnBudget time.Duration, g Git, d Docker, rr ReturnRequest, fr RefreshRequest) (ReturnResult, RefreshResult) {
	ret := func(list lister, listedFrom time.Time) ReturnResult {
		bctx, cancel := context.WithTimeout(ctx, returnBudget)
		defer cancel()
		if list == nil {
			return Return(bctx, g, d, rr)
		}
		return returnWith(bctx, g, d, rr, list, listedFrom)
	}
	if rr.Clone.MergeHome || fr.Clone.MergeHome || fr.Skip != "" || returnPrecheck(rr) != "" {
		r := ret(nil, time.Time{})
		return r, Refresh(ctx, g, d, fr)
	}
	var ref RefreshResult
	base, stale, run := refreshPrepare(ctx, g, fr, &ref)
	if !run {
		r := ret(nil, time.Time{})
		refreshFinish(ctx, g, fr, &ref)
		return r, ref
	}

	name := containerName("clonerefresh", fr.Instance)
	out := &capBuffer{max: maxListHeader + maxListBytes + maxReportBytes}
	listedFrom := time.Now()
	err := runContainer(ctx, d, name, SpawnPassArgs(fr, base, stale, name), out)
	po, ok := parseSpawnPass(out.buf.Bytes())
	var listErr error
	switch {
	case !ok && err == nil:
		err = errListCut
		listErr = err
	case !ok:
		listErr = err
	case po.rc != 0:
		// The body is the listing's stderr: git's own words, sanitized by the return.
		listErr = fmt.Errorf("exit status %d", po.rc)
		// The end of stderr carries git's fatal line: keep the end, as the old
		// container error did.
		if words := tailRunes(strings.TrimSpace(po.list), maxErrRunes); words != "" {
			listErr = fmt.Errorf("%w: %s", listErr, words)
		}
	}
	refreshDone(ctx, &ref, base, err, po.report)

	r := ret(func(context.Context) (string, bool, error) {
		return po.list, po.over, listErr
	}, listedFrom)
	refreshFinish(ctx, g, fr, &ref)
	return r, ref
}
