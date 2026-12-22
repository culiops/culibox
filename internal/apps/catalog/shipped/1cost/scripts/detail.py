"""The detail step: each candidate's usage types and nearby CloudTrail events, inside what is left of the run's cap.

The AWS code is in oc_detail.py. Exit 0 whenever the step could run (a spent cap or one failed call is an errors
line on an item, not a failure); exit 2 when the candidates input is unreadable. Any other exception (a bug, a broken
state file) also exits 0 with the items built so far: detail only enriches the report, and a failed detail step would
take analyze, verify and the report with it (the engine does not run a step whose input failed). out/output.json is written in a
finally, so the engine always reads the true count of paid requests: a failed step whose count cannot be read is
charged its whole cap. With the source off nothing runs and no count is written.
"""
import os
import sys
import time

import oc_db
import oc_detail
import oc_io
import oc_paid


def main():
    cap = oc_io.paid_cap("aws")
    if cap is None:
        oc_io.write_output({"items": []})
        return 0
    counter = oc_paid.PaidCounter(cap, deadline=time.monotonic() + oc_paid.STEP_DEADLINE_SECONDS)
    items = []  # filled by detail(): if it raises, what was built is still written
    out = {"items": items}
    try:
        try:
            cands = oc_io.read_input("candidates")
            targets = cands.get("detail_targets") if isinstance(cands, dict) else []
            if not isinstance(targets, list):
                raise ValueError("candidates' detail_targets is not a list")
        except (OSError, ValueError) as e:
            sys.stderr.write("detail stopped: %s\n" % e)
            return 2
        if targets:
            conn = oc_db.connect(os.path.join("state", "state.db"))
            try:
                out = oc_detail.detail(conn, counter, targets, items=items)
            finally:
                conn.close()
    except Exception as e:  # noqa: BLE001 - not SystemExit: see the module docstring
        sys.stderr.write("detail ended early (%s); the items built so far are kept\n" % type(e).__name__)
        out = {"items": items}
    finally:
        out["paid"] = {"aws": counter.used}
        oc_io.write_output(oc_detail.fit(out))
    return 0


sys.exit(main())
