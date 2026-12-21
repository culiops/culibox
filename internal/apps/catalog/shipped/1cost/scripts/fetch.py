"""The fetch step: complete days of AWS cost into the state, inside the run's paid-request cap.

Exit 0 on success; exit 2 when the newest days (or the account) could not be
fetched, with the reason on stderr. out/output.json is written in a finally, so
the engine always reads the true count of paid requests: a failed step whose
count cannot be read is charged its whole cap.
"""
import math
import os
import sys

import oc_aws
import oc_db
import oc_io
import oc_paid


def _budget():
    """The monthly budget param, or None when it is unset or not a positive finite number."""
    try:
        value = float(os.environ.get("APP_PARAM_BUDGET_MONTH", ""))
    except ValueError:
        return None
    return value if math.isfinite(value) and value > 0 else None


def main():
    cap = oc_io.paid_cap("aws")
    if cap is None:
        oc_io.write_output({"sources": {}})
        return 0
    counter = oc_paid.PaidCounter(oc_aws.fetch_cap(cap))
    out, code = {}, 0
    try:
        conn = oc_db.connect(os.path.join("state", "state.db"))
        try:
            out["sources"] = {"aws": oc_aws.fetch(conn, counter, oc_io.today_utc(), _budget())}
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
