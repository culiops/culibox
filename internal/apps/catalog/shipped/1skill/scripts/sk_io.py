"""A step's inputs and output (in/, out/), its run's id, and how it fails.

Everything read here that came from a conversation is data: it goes into out/ files and the state, never into a
file name, stdout, stderr or the words of an error."""
import datetime
import json
import os
import sys

MAX_OUTPUT_BYTES = 900 * 1024
RECORDS = os.path.join("in", "_skill_runs")


def guard(name, main):
    """Run a step. A failure says its kind alone: an error's own words can quote a conversation."""
    try:
        return main() or 0
    except Exception as e:
        sys.stderr.write("%s: it did not finish (%s)\n" % (name, type(e).__name__))
        return 1


def app_run():
    """The id of the app's run (APP_RUN_ID), under which the state keeps what the run decided."""
    value = os.environ.get("APP_RUN_ID", "")
    if not value:
        raise RuntimeError("APP_RUN_ID is not set")
    return value


def text(value):
    """A string of an input, fit to be stored: "" for what is none, and no lone half of a character."""
    return value.encode("utf-8", "replace").decode("utf-8") if isinstance(value, str) else ""


def iso(seconds):
    return datetime.datetime.fromtimestamp(seconds, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def stamp(value):
    """A time of an input as iso() writes it, so that times compare as text; "" for none. The records write a
    time nobody knows as the year 1."""
    try:
        at = datetime.datetime.fromisoformat(value)
        if at.year < 2000:
            return ""
        return iso(at.timestamp())
    except (TypeError, ValueError, OverflowError):
        return ""


def _load(path):
    with open(path, encoding="utf-8") as f:
        return json.load(f)


def read_input(step, name="output.json"):
    """The JSON in in/<step>/<name>, or None when in/<step> is absent: the step was skipped."""
    folder = os.path.join("in", step)
    if not os.path.isdir(folder):
        return None
    return _load(os.path.join(folder, name))


def read_records():
    """in/_skill_runs/index.json; only the step that takes the source has it."""
    return _load(os.path.join(RECORDS, "index.json"))


def read_record_text(kind, n):
    """The body beside the index: kind "skills" (today's SKILL.md) or "rules", n as the index numbers it."""
    with open(os.path.join(RECORDS, kind, "%d.md" % n), encoding="utf-8", errors="replace", newline="") as f:
        return f.read()


def read_feedback():
    """{finding id: (the person's latest answer, when)}; {} when CuliBox gave no answers. The latest by time, and of
    two of the same second the first in CuliBox's list, which is newest first."""
    try:
        data = _load(os.path.join("in", "_feedback", "feedback.json"))
    except FileNotFoundError:
        return {}
    answers = {}
    for a in data.get("answers") or []:
        finding, answer, at = text(a.get("finding_id")), text(a.get("answer")), stamp(a.get("at"))
        if finding and answer and (finding not in answers or at > answers[finding][1]):
            answers[finding] = (answer, at)
    return answers


def write_file(name, content):
    """Write out/<name> whole or not at all; name is the app's own word, never a conversation's."""
    os.makedirs("out", exist_ok=True)
    tmp = os.path.join("out", name + ".tmp")
    with open(tmp, "w", encoding="utf-8", newline="") as f:
        f.write(content)
    os.replace(tmp, os.path.join("out", name))


def to_json(obj):
    return json.dumps(obj, ensure_ascii=False, separators=(",", ":"))


def write_output(obj):
    """Write out/output.json; refuse an object over 900 KiB."""
    data = to_json(obj)
    if len(data.encode("utf-8")) > MAX_OUTPUT_BYTES:
        raise ValueError("the output is over %d bytes" % MAX_OUTPUT_BYTES)
    write_file("output.json", data)
