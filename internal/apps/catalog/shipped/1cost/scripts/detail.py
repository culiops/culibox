"""The detail step: each candidate's usage types and nearby CloudTrail events, inside what is left of the run's cap.

The AWS code is in oc_detail.py. Exit 0 whenever the step could run (a spent cap or one failed call is an errors
line on an item, not a failure); exit 2 when the candidates input is unreadable. out/output.json is written in a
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
    out, code = {"items": items}, 0
    try:
        cands = oc_io.read_input("candidates")
        targets = cands.get("detail_targets") if isinstance(cands, dict) else []
        if not isinstance(targets, list):
            raise ValueError("candidates' detail_targets is not a list")
        if targets:
            conn = oc_db.connect(os.path.join("state", "state.db"))
            try:
                out = oc_detail.detail(conn, counter, targets, items=items)
            finally:
                conn.close()
    except (OSError, ValueError) as e:
        sys.stderr.write("detail stopped: %s\n" % e)
        code = 2
    finally:
        out["paid"] = {"aws": counter.used}
        oc_io.write_output(oc_detail.fit(out))
    return code


sys.exit(main())
