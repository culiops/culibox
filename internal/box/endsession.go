package box

import (
	"context"
	"fmt"
)

// startFile, beside a session's pidfile, holds its agent's start time (field 22
// of /proc/<pid>/stat). The two name one process for good: a pid can be given out
// again, not with the same start. It is a file of its own so that an older
// CuliBox, after a rollback, still reads the pidfile. inContainerWrap writes it.
const startFile = ".start"

// endScript ends the agent of a session and prints what is known then: "ended",
// "running", or "unknown" when the record does not prove which process is meant,
// which is then left alone. With force=1 a pid with no start time is good enough.
// Every box's kernel is Linux, so /proc is there on a Mac too.
//
// The record is the home pidfile $2 when it has a start time, else the /tmp one
// $1: an agent that cleans up /tmp must not look as if it had ended. The home
// outlives the container, so its pid alone, as from before start times were kept,
// says nothing. No record at all is an agent of another container, or none.
//
// PATH is fixed first (#430): the box's own has the agent-writable ~/go/bin
// ahead of /usr/bin, and a planted sleep or rm could make this a no-op that says
// it worked. The agent can write both records, so it can point this at another
// process of its box, which it could signal itself, or remove them. Removing the
// box is what ends an agent for sure.
const endScript = `t=$1 h=$2 p= want= now=
say() { echo "$1"; exit 0; }
ended() { rm -f "$t" "$t.start"; say ended; }
record() {
	p= want=
	[ -f "$1" ] || return 1
	{ read -r p < "$1"; } 2>/dev/null
	case $p in ''|*[!0-9]*|0*|???????????*) return 1 ;; esac
	[ "$p" -gt 1 ] || return 1
	[ -f "$1.start" ] && { read -r want < "$1.start"; } 2>/dev/null
	case $want in *[!0-9]*) want= ;; esac
	return 0
}
look() {
	now=
	{ IFS= read -r l < "/proc/$p/stat"; } 2>/dev/null || return 1
	set -- ${l##*") "}
	case $1 in Z|X|x) return 1 ;; esac
	shift 19
	now=$1
}
same() { look && [ "$now" = "$want" ]; }
gone() {
	n=0
	while [ "$n" -lt "$1" ]; do
		same || return 0
		sleep 0.1 2>/dev/null || sleep 1
		n=$((n+1))
	done
	! same
}
if ! record "$h" || [ -z "$want" ]; then
	if ! record "$t"; then
		[ -e "$t" ] || [ -h "$t" ] || ended
		say unknown
	fi
fi
look || ended
if [ -z "$want" ]; then
	[ "$force" = 1 ] || say unknown
	want=$now
fi
same || ended
kill -TERM "$p" 2>/dev/null
gone 20 && ended
kill -KILL "$p" 2>/dev/null
gone 10 && ended
say running`

// endAgent runs endScript for a session of box name. ended says that the agent
// is known not to run any more: the script says so, or the box is not running.
// /bin/sh by absolute path, for the reason the script fixes its PATH, and stdout
// alone is the answer: docker may warn on stderr.
func (m *Manager) endAgent(ctx context.Context, name, sessionID, force string) (ended bool, err error) {
	if name == "" {
		return true, nil
	}
	out, err := m.opts.Client.Stdout(ctx, []string{"exec", name, "/bin/sh", "-c", "PATH=/usr/bin:/bin; force=" + force + "; " + endScript,
		"sh", pidFile(sessionID), homePidArg(sessionID)})
	if err == nil {
		return out == "ended", nil
	}
	if st, ierr := m.opts.Client.Inspect(ctx, name); ierr == nil && st != StateRunning {
		return true, nil
	}
	return false, err
}

// KillSession terminates a session's process INSIDE the box. Signals do not
// cross `docker exec`, so killing the host-side client would leave the agent
// running — with box reuse, a "killed" runaway agent would keep going. A missing
// pid, a process that is gone already or a box that is not running is success:
// this runs on the teardown path and must be idempotent. An error means that the
// agent may still run.
func (m *Manager) KillSession(ctx context.Context, name, sessionID string) error {
	ended, err := m.endAgent(ctx, name, sessionID, "1")
	if err == nil && !ended {
		err = fmt.Errorf("box %s: the agent of session %s is not known to have ended", name, sessionID)
	}
	return err
}

// EndSession ends what is left of a session whose docker client is gone. That
// client's end says nothing of the agent: it is the same when the agent exited,
// and when only the client died and the agent runs on. ended is false, with or
// without an error, when the agent runs on or that cannot be known. Unlike
// KillSession, only a process proven to be the session's own is signalled. It
// takes no lock and asks docker as long as ctx lets it.
func (m *Manager) EndSession(ctx context.Context, name, sessionID string) (ended bool, err error) {
	return m.endAgent(ctx, name, sessionID, "0")
}
