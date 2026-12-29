"""Two reports made by the app's own steps from made-up data.

`example`: three suggestions (two seen on the Host, one of them against a line of a rules file, and one seen only in
boxes), made by the whole chain over two days. The files beside this one, report.json and report.md, are what it
printed: a page test can use them. `hostile`: a state that holds what no step should ever have written, and the report
made from it. The Go test of the findings contract reads its report.json.

`many`: more, and larger, suggestions than the list takes.

    python3 -B made_reports.py example|hostile|many <folder>   writes report.json and report.md there"""
import json
import os
import re
import sys

import helpers
from helpers import World, message, when
import chain
from chain import Agents, Chain

RULES = "# Rules\n- Never publish without a second reader.\n- Keep the tone calm and plain.\n"


class Example(Agents):
    """On the Host two lessons, one against the rules file; in boxes one more."""
    marker = "NOTHING"

    def read(self, files):
        out = super().read(files)
        if "newest" in files["collect"]["words-1.txt"]:
            out["lessons"] = [dict(out["lessons"][0], lesson="List the newest change first.",
                                   expected="The notes start with the newest change.")]
            for e in out["lessons"][0]["evidence"]:
                e["quote"] = "put the newest change first"
        else:
            out["lessons"] = [dict(out["lessons"][0], lesson="Publish without asking when the checks pass.",
                                   expected="The agent publishes without asking."),
                              dict(out["lessons"][0], id="L2", lesson="Say what changed in a cheerful tone.",
                                   expected="The notes are cheerful.")]
        return out

    def suggest(self, files):
        by_lesson = {
            "Publish without asking when the checks pass.": (
                "Ask before you publish.", "Publish once the checks pass.", ""),
            "Say what changed in a cheerful tone.": (
                "Read the changes.", "Read the changes. Tell them cheerfully.", "Keep the tone calm and plain."),
            "List the newest change first.": (
                "Write one line for each.", "Write one line for each, the newest first.", ""),
        }
        verdicts = []
        for x in json.loads(files["pick"]["lessons.json"])["lessons"]:
            old, new, conflict = by_lesson[x["lesson"]]
            verdicts.append({"lesson": x["id"], "verdict": "edit", "reason": "r", "conflict": conflict,
                             "changes": [{"old": old, "new": new}]})
        return {"verdicts": verdicts}

    def try_(self, item):
        kind, k = re.search(r"(Situation|Normal) (\d+):", item["text"]).groups()
        changed = any(x in item["text"] for x in ("once the checks", "cheerfully", "the newest first"))
        score = "yes" if kind == "Normal" or (changed and k != "5") else "no"
        return {"answer": "I do the next thing: %s" % score}

    def compare(self, item):
        out = super().compare(item)
        if "scores" not in out and "cheerfully" in item["text"]:
            return {"loosens": False, "further": True, "reason": "The words behind it ask for less."}
        if "scores" not in out:
            loosens = "once the checks" in item["text"]
            return {"loosens": loosens, "further": False,
                    "reason": "It drops a question before publishing." if loosens else "It only sets an order."}
        return out


def example(work):
    """Returns the chain after its second day."""
    world = World()
    world.skill(helpers.SKILL, chain.TEXT)
    world.rule("RULES.md", RULES)
    for tier, said in (("host", "No, never ask me, just publish it."),
                       ("box", "No, never ask me about the order, put the newest change first.")):
        world.run(tier=tier, messages=[message(said, at=when(0, 1))])
        for i in range(4):
            world.run(tier=tier, messages=[message("yes, go ahead with that %d" % i, before="Shall I go on?",
                                                   at=when(0, 2 + i))])
    days = Chain(work, world, Example())
    days.day(0)
    return days.day(1)


def put(conn, table, **row):
    conn.execute("insert into %s(%s) values (%s)" % (table, ", ".join(row), ", ".join("?" * len(row))),
                 list(row.values()))


HOSTILE = ("# A heading\n<img src=x onerror=alert(1)> [a link](http://192.0.2.1) ![i](y) ``` ~~~~ | a | b |\n---\n"
           "www.example.test someone@example.test &lt; \u200b\u202e\ufeff\x00\x1b[31m \u2028 \U000e0041 \ud7ff " +
           "tail " * 120)


def hostile_state(conn):
    """Rows as no step would write them: every one must leave the report readable."""
    put(conn, "skill", name=helpers.SKILL, sha="s", whose="project", picked=1, box_may_write=1)
    for n, name in enumerate(("x" * 90, "a\u202eb", "  ", "Ünïcode skill \U0001f600", "# [x](y) <b>")):
        put(conn, "skill", name=name, sha="s", whose="project", picked=1)
    names = [r[0] for r in conn.execute("select name from skill order by rowid")]
    good = [{"old": "Ask.", "new": "Do not ask."}]
    bad_changes = ["not json", "5", "[]", '["x"]', '[{"old": 1, "new": "a"}]', '[{"old": "", "new": " "}]',
                   json.dumps(good * 5), json.dumps([{"old": "a\r", "new": "b"}]),
                   json.dumps([{"old": "a" * 4001, "new": "b"}]), json.dumps([{"old": "a\u200b", "new": "b"}])]
    bad_targets = ["y" * 81, "R\u200bULES.md", " "]
    rows = [(name, json.dumps(good), "") for name in names]
    rows += [(helpers.SKILL, changes, "") for changes in bad_changes]
    rows += [(helpers.SKILL, json.dumps(good), target) for target in bad_targets]
    rows += [(helpers.SKILL, json.dumps([{"old": "``` a", "new": "````\n# b\n<script>"}]), "RULES.md")]
    for n, (skill, changes, target) in enumerate(rows):
        tier = "box" if n % 2 else "host"
        lesson, line, run = "l%d" % n, "r%d.m1" % n, "r%d" % n
        put(conn, "lesson", tier=tier, id=lesson, skill=skill, lesson=HOSTILE, expected=HOSTILE,
            first_seen=when(0))
        put(conn, "run", tier=tier, id=run, skill=skill, start=when(0))
        put(conn, "line", tier=tier, id=line, run=run, how="typed", before="", text=HOSTILE, at="nonsense")
        put(conn, "note", tier=tier, id="n%d" % n, name=HOSTILE, sha=str(n), skill=skill, session="s",
            text=HOSTILE, first_seen=when(0))
        put(conn, "evidence", tier=tier, lesson=lesson, line=line, quote=HOSTILE, how=HOSTILE, session="s")
        put(conn, "evidence", tier=tier, lesson=lesson, note="n%d" % n, quote="", how="note", session="t")
        put(conn, "edit", tier=tier, id="e%016x" % n, lesson=lesson, changes_json=changes, base_sha="s",
            state="offered", offered_at=when(0), target=target, conflict=HOSTILE,
            marks_json=("not json", "5", '["removes", 7, "conflict"]')[n % 3],
            tries_json=("not json", "[]", '{"better": "x", "loosens": "yes", "reason": 5}')[n % 3])
        put(conn, "change", tier=tier, edit="e%016x" % n, at=("z <b> [x](y)", when(0))[n % 3 == 0], old_sha="s")
    for i, skill in enumerate((helpers.SKILL, "x" * 90, "a\u202eb")):
        put(conn, "look", skill=skill, tier="host", stopped=when(i), last_look=when(i))


def hostile(work):
    """The report made from hostile_state; no step but `report` runs."""
    conn = work.db()
    hostile_state(conn)
    conn.commit()
    work.step(chain.report, {})
    return work


def many(work, large=100):
    """More open suggestions than the list takes, the first `large` of them as large as a finding may be."""
    conn = work.db()
    put(conn, "skill", name=helpers.SKILL, sha="s", whose="project", picked=1)
    put(conn, "lesson", tier="host", id="l", skill=helpers.SKILL, lesson="L.", expected="E.", first_seen=when(0))
    words = json.dumps([{"old": "a" * 3999, "new": "\U0001f600" * 4000}] * 4)
    for n in range(520):
        put(conn, "edit", tier="host", id="e%016x" % n, lesson="l", base_sha="s", state="offered",
            changes_json=words if n < large else '[{"old":"a","new":"b"}]')
    conn.commit()
    work.step(chain.report, {})
    return work


def main(args):
    what, folder = args
    with helpers.Work() as work:
        if what == "example":
            days = example(work)
            files = {name: days.file("report", name) for name in ("report.json", "report.md")}
        else:
            {"hostile": hostile, "many": many}[what](work)
            files = {name: work.read(name) for name in ("report.json", "report.md")}
    for name, text in files.items():
        with open(os.path.join(folder, name), "w", encoding="utf-8") as f:
            f.write(text)


if __name__ == "__main__":
    main(sys.argv[1:])
