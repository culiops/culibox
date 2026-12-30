package broker

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/config"
)

// A box that outlives CuliBox may still hold the write credentials it was given,
// and write windows are in memory only. So for minElevatedRemaining after a start
// the folder of such a box is held (WriteHold), unless the audit log can say that
// there was nothing to hold: RestartClear.
//
// The log is believed only while it is the one the last run wrote to the end.
// Each start puts a new random mark in the store and in a file beside it: a store
// that was deleted, emptied or put back from an earlier run has another one, or
// none. What the answer rests on is written through to the disk before it takes
// effect (execDurable), so a power cut does not take it back either.

// markFile is the file beside the store that holds the mark of the last start.
const markFile = "audit.mark"

const startMarkSchema = `
CREATE TABLE IF NOT EXISTS start_mark (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  mark TEXT NOT NULL,
  hold_until INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_credential_write ON credential_audit(expires) WHERE elevated = 1;
`

// RestartClear reports whether the record shows that no session, whoever it was,
// can still hold write credentials from before this start. why says what stands
// against it, for the log; "" goes with clear and with nothing else. Every answer
// that cannot be had is a no.
//
// Ask it once per start, before EndOpenWindows (which closes the open windows in
// the record) and before the first credential is handed out: it also makes the
// record count for the next start.
func (a *Audit) RestartClear(now time.Time) (clear bool, why string) {
	until, why := a.heldFromBefore(now)
	if err := a.newStartMark(until); err != nil {
		// The old mark would vouch at the next start for a run it knows nothing of.
		if rerr := os.Remove(a.markPath()); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			log.Printf("broker: audit: the mark of an earlier start stays: %v", rerr)
		}
		if why == "" {
			why = fmt.Sprintf("the mark of this start could not be written: %v", err)
		}
	}
	return why == "", why
}

// heldFromBefore is why the record does not clear this start, "" when it does,
// and until when write credentials from before it may be valid (zero with "").
func (a *Audit) heldFromBefore(now time.Time) (until time.Time, why string) {
	until = time.Unix(now.Unix()+1, 0).Add(minElevatedRemaining) // the store keeps whole seconds: never less than the hold
	var mark string
	var held int64
	err := a.db.QueryRow(`SELECT mark, hold_until FROM start_mark WHERE id = 1`).Scan(&mark, &held)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return until, fmt.Sprintf("the audit log cannot be read: %v", err)
	}
	beside, err := a.readMark()
	switch {
	case err != nil:
		return until, fmt.Sprintf("the mark beside the audit log cannot be read: %v", err)
	case mark == "" || beside == "":
		return until, "there is no mark of the last start in the audit log or beside it"
	case mark != beside:
		return until, "the audit log is not the one of the last start (another mark)"
	}

	// Two clocks: AWS says when a credential ends, this machine when it was made.
	// Either of them alone would let go too early on a machine whose clock is off.
	// Only a credential that was made has an end, whatever a later build calls it.
	var window, cred bool
	var last int64
	margin := now.Add(-dropHoldSkew).Unix()
	err = a.db.QueryRow(`SELECT
		EXISTS(SELECT 1 FROM approval_audit a WHERE action IN ('granted','extended') AND until > ?
			AND NOT EXISTS (SELECT 1 FROM approval_audit b WHERE b.session_id = a.session_id AND b.id > a.id AND b.action IN ('dropped','expired','ended'))),
		EXISTS(SELECT 1 FROM credential_audit WHERE elevated = 1 AND expires > ?)
			OR EXISTS(SELECT 1 FROM credential_audit WHERE elevated = 1 AND outcome = ? AND ts > ?),
		MAX(COALESCE((SELECT MAX(ts) FROM approval_audit), 0), COALESCE((SELECT MAX(ts) FROM credential_audit), 0))`,
		margin, margin, string(OutcomeMinted), now.Add(-minElevatedRemaining).Unix()).Scan(&window, &cred, &last)
	switch {
	case err != nil:
		return until, fmt.Sprintf("the audit log cannot be read: %v", err)
	case last > now.Unix():
		return until, "the audit log has rows from after now, so the clock was set back"
	case window:
		return until, "a write window was open"
	case cred:
		return until, "a write credential that was handed out may still be valid"
	case held > now.Unix():
		// What was before that start is over when its hold is; what came since is
		// in the rows above. A clock that was ahead then does not make it longer.
		if h := time.Unix(held, 0); h.Before(until) {
			until = h
		}
		return until, "the hold of an earlier restart is not over"
	}
	return time.Time{}, ""
}

// newStartMark makes the record count for the next start: the store first, so
// that a stop in between leaves two marks that differ.
func (a *Audit) newStartMark(holdUntil time.Time) error {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	mark := hex.EncodeToString(b)
	var held int64
	if !holdUntil.IsZero() {
		held = holdUntil.Unix()
	}
	if err := a.execDurable(`INSERT OR REPLACE INTO start_mark (id, mark, hold_until) VALUES (1, ?, ?)`, mark, held); err != nil {
		return err
	}
	return config.WriteFileAtomic(a.markPath(), []byte(mark+"\n"))
}

func (a *Audit) markPath() string { return filepath.Join(filepath.Dir(a.path), markFile) }

// readMark is the mark beside the store, "" when there is none.
func (a *Audit) readMark() (string, error) {
	fi, err := os.Lstat(a.markPath())
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() || fi.Size() > 1024 {
		return "", errors.New("not a file CuliBox wrote")
	}
	b, err := os.ReadFile(a.markPath())
	return strings.TrimSpace(string(b)), err
}

// execDurable is one write that a power cut must not take back: it is on the disk
// when this returns. The other rows of the log may lose the last ones then.
func (a *Audit) execDurable(query string, args ...any) error {
	ctx := context.Background()
	conn, err := a.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	// fullfsync is for macOS, where a plain fsync stops at the drive's cache;
	// elsewhere it does nothing.
	if _, err := conn.ExecContext(ctx, `PRAGMA synchronous=FULL; PRAGMA fullfsync=ON`); err != nil {
		return err
	}
	defer conn.ExecContext(ctx, `PRAGMA synchronous=NORMAL; PRAGMA fullfsync=OFF`) //nolint:errcheck // OpenAudit's setting; the other one is only slower
	_, err = conn.ExecContext(ctx, query, args...)
	return err
}

// exec writes one row, through to the disk when a restart is judged from it.
func (a *Audit) exec(judged bool, query string, args ...any) error {
	if judged {
		return a.execDurable(query, args...)
	}
	_, err := a.db.Exec(query, args...)
	return err
}
