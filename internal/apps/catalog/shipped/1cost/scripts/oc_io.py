"""Reading a step's inputs and writing its output, in the step folder's layout (in/, out/)."""
import datetime
import json
import math
import os
import re

MAX_OUTPUT_BYTES = 900 * 1024
# fetch reads days up to its run day minus this: the last one Cost Explorer has complete. The report derives the ledger
# month fetch wrote under (its run day) from the period end with the same number.
FETCH_LAG_DAYS = 2


def read_input(step, name="output.json"):
    """The JSON object a step before this one wrote, or None when in/<step> is absent."""
    folder = os.path.join("in", step)
    if not os.path.isdir(folder):
        return None
    with open(os.path.join(folder, name), encoding="utf-8") as f:
        return json.load(f)


def encode(obj):
    """The bytes write_output would write for this object."""
    return json.dumps(obj, ensure_ascii=False, separators=(",", ":")).encode("utf-8")


def write_output(obj):
    """Write out/output.json whole or not at all; refuse an object over 900 KiB."""
    data = encode(obj)
    if len(data) > MAX_OUTPUT_BYTES:
        raise ValueError("output is %d bytes; at most %d are allowed" % (len(data), MAX_OUTPUT_BYTES))
    os.makedirs("out", exist_ok=True)
    tmp = os.path.join("out", "output.json.tmp")
    with open(tmp, "wb") as f:
        f.write(data)
    os.replace(tmp, os.path.join("out", "output.json"))


def today_utc():
    """Today in UTC. ONECOST_TODAY (YYYY-MM-DD) pins it for tests: the engine's env
    allow-list never passes ONECOST_*, so a real run cannot be told another day."""
    pinned = os.environ.get("ONECOST_TODAY", "")
    if re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}", pinned):
        try:
            return datetime.date.fromisoformat(pinned)
        except ValueError:
            pass
    return datetime.datetime.now(datetime.timezone.utc).date()


def paid_cap(source):
    """The per-run cap of paid requests for a source, or None when the source is off.

    A value that is not plain ASCII digits is unreadable and counts as off: for
    money, a cap nobody can read must never mean "no cap"."""
    raw = os.environ.get("APP_PAID_" + source.upper().replace("-", "_") + "_PER_RUN")
    if raw is None or not re.fullmatch(r"[0-9]+", raw):
        return None
    return int(raw)


def budget_param():
    """The monthly budget param, or None when it is unset or not a positive finite number."""
    try:
        value = float(os.environ.get("APP_PARAM_BUDGET_MONTH", ""))
    except ValueError:
        return None
    return value if math.isfinite(value) and value > 0 else None
