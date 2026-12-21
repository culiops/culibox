"""Reading a step's inputs and writing its output, in the step folder's layout (in/, out/)."""
import datetime
import json
import os
import re

MAX_OUTPUT_BYTES = 900 * 1024


def read_input(step, name="output.json"):
    """The JSON object a step before this one wrote, or None when in/<step> is absent."""
    folder = os.path.join("in", step)
    if not os.path.isdir(folder):
        return None
    with open(os.path.join(folder, name), encoding="utf-8") as f:
        return json.load(f)


def write_output(obj):
    """Write out/output.json whole or not at all; refuse an object over 900 KiB."""
    data = json.dumps(obj, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
    if len(data) > MAX_OUTPUT_BYTES:
        raise ValueError("output is %d bytes; at most %d are allowed" % (len(data), MAX_OUTPUT_BYTES))
    os.makedirs("out", exist_ok=True)
    tmp = os.path.join("out", "output.json.tmp")
    with open(tmp, "wb") as f:
        f.write(data)
    os.replace(tmp, os.path.join("out", "output.json"))


def today_utc():
    return datetime.datetime.now(datetime.timezone.utc).date()


def paid_cap(source):
    """The per-run cap of paid requests for a source, or None when the source is off.

    A value that is not plain ASCII digits is unreadable and counts as off: for
    money, a cap nobody can read must never mean "no cap"."""
    raw = os.environ.get("APP_PAID_" + source.upper().replace("-", "_") + "_PER_RUN")
    if raw is None or not re.fullmatch(r"[0-9]+", raw):
        return None
    return int(raw)
