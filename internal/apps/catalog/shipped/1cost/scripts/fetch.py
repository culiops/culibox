"""The fetch step: complete days of AWS cost into the state, inside the run's paid-request cap.

Exit 0 on success; exit 2 when the newest days (or the account) could not be
fetched, with the reason on stderr. out/output.json is written in a finally, so
the engine always reads the true count of paid requests: a failed step whose
count cannot be read is charged its whole cap.
"""
import os
import sys
import time

import oc_aws
import oc_db
import oc_io
import oc_paid


def main():
    cap = oc_io.paid_cap("aws")
    if cap is None:
        oc_io.write_output({"sources": {}})
        return 0
    counter = oc_paid.PaidCounter(oc_aws.fetch_cap(cap), deadline=time.monotonic() + oc_paid.STEP_DEADLINE_SECONDS)
    out, code = {}, 0
    try:
        conn = oc_db.connect(os.path.join("state", "state.db"))
        try:
            out["sources"] = {"aws": oc_aws.fetch(conn, counter, oc_io.today_utc(), oc_io.budget_param())}
        finally:
            conn.close()
    except (oc_paid.BudgetStop, oc_paid.AwsError) as e:
        sys.stderr.write("fetch stopped: %s\n" % oc_aws.error_line(e))
        code = 2
    finally:
        out["paid"] = {"aws": counter.used}
        oc_io.write_output(out)
    return code


sys.exit(main())
