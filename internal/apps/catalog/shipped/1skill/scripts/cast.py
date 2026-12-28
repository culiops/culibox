"""The step `cast`: pair what `scenes` wrote with the text as it is and as it would be, one item of `try` for each.

For each edit that is still to be tried: up to 5 situations, each with both texts, and up to 2 normal cases with the
changed text. The text as it is answers each normal case once, whatever the number of edits; those items come first.
Both texts are made here, by code: today's SKILL.md, and the same with the edit's changes. For a rule the second is
the skill and the rule beside it, as rules of the project. The ids are counters that say nothing.

A situation counts once, and an edit with fewer than 4 of them is not cast: it could not be scored. Nor is one whose
words do not fit today's skill. Both are kept in the state under "uncast", and `report` counts a try for each. An edit
that does not fit what is left of the list is left out whole and is not counted: it comes first another time.

out/prompts.json is {"items": [{"id", "text"}]}, out/output.json {"count"}. What was cast is kept in the state under
"cast", for `deal` and `report`."""
import os
import sys
import time

import check
import sk_db
import sk_io
import sk_list
import sk_rules
import sk_text
import sk_verdict
from pick import Look, counted, field, items, string

EXPECTED_CHARS = 400


def written(value, limit):
    """A text an agent wrote, without what cannot be seen; "" for none."""
    return sk_text.cut(sk_text.visible(sk_io.text(value)).strip(), limit).strip()


def situations(entry):
    out, seen = [], set()
    for raw in items(field(entry, "situations")):
        text = written(raw, sk_list.SITUATION_CHARS)
        if text and sk_text.fold(text) not in seen and len(out) < sk_rules.SITUATIONS:
            seen.add(sk_text.fold(text))
            out.append(text)
    return out


def normal_cases(look, scenes):
    """[{"line", "text", "expected"}] of the answer, each of a different line that `check` gave."""
    given = {x["line"] for x in check.normal_lines(look)}
    out = []
    for raw in items(field(scenes, "normal")):
        line = string(raw, "line")
        text = written(field(raw, "situation"), sk_list.SITUATION_CHARS)
        expected = written(field(raw, "expected"), EXPECTED_CHARS)
        if line in given and text and expected:  # `check` gives no more lines than are used
            given.discard(line)
            out.append({"line": line, "text": text, "expected": expected})
    return out


def cast(look, scenes):
    """(the items, what they are, the edits that could not be cast). An edit is taken whole or left out."""
    today = sk_db.today_text(look.conn, look.skill)
    answered = {}
    for entry in items(field(scenes, "lessons")):
        answered.setdefault(string(entry, "id"), entry)
    normal = normal_cases(look, scenes)
    out, plan, uncast = [], [], []

    def add(text):
        out.append({"id": "p%d" % (len(out) + 1), "text": text})
        return out[-1]["id"]

    for edit in sk_db.untested(look.conn, look.skill, look.tier):
        cases = situations(answered.get(edit["id"]))
        if len(cases) < sk_rules.MIN_SCORED:
            uncast.append({"id": edit["id"], "why": sk_verdict.FEW})
            look.say("%s: too few situations were written, so it was not tried." % edit["id"])
            continue
        try:
            skill, rule = check.changed(edit, today)
        except (check.Refused, ValueError, KeyError, IndexError, TypeError):
            uncast.append({"id": edit["id"], "why": sk_verdict.WORDS})
            look.say("%s: its words do not fit today's skill, so it was not tried." % edit["id"])
            continue
        size = len(out)
        if not plan:
            for case in normal:
                case["before"] = add(sk_list.attempt(today, case["text"]))
        entry = {"id": edit["id"], "sits": [], "normal": []}
        for text in cases:
            entry["sits"].append({"text": text, "before": add(sk_list.attempt(today, text)),
                                  "after": add(sk_list.attempt(skill, text, rule))})
        for case in normal:
            entry["normal"].append(dict(case, after=add(sk_list.attempt(skill, case["text"], rule))))
        if not today or not sk_list.fits(out):
            del out[size:]
            look.say("%s: the list of this run has no room left, so it was not tried." % edit["id"])
            continue
        plan.append(entry)
    if plan and len(normal) < sk_rules.NORMAL:
        look.say("only %s tried." % counted(len(normal), "normal case is", "normal cases are") if normal else
                 "no normal case is tried: none was written from a run that went right.")
    return out, plan, uncast


def main(clock=time.time):
    app_run = sk_io.app_run()
    scenes = sk_io.read_input("scenes")
    conn = sk_db.connect(os.path.join("state", "state.db"))
    try:
        chosen = sk_db.chosen(conn, app_run)
        out, plan, uncast = [], [], []
        if chosen and chosen["due"]:
            out, plan, uncast = cast(Look(conn, app_run, chosen), scenes)
        sk_db.set_value(conn, app_run, "cast", plan)
        sk_db.set_value(conn, app_run, "uncast", uncast)
        sk_io.write_file("prompts.json", sk_io.to_json({"items": out}))
        sk_io.write_output({"count": len(out)})
        conn.commit()
    finally:
        conn.close()
    return 0


if __name__ == "__main__":
    sys.exit(sk_io.guard("cast", main))
