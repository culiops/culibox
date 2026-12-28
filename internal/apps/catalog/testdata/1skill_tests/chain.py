"""The whole chain of app.yaml on a made-up world, with made-up agent answers. The order of the steps, their `when`
and what each is given come from app.yaml. Everything here is invented."""
import contextlib
import io
import json
import os
import re
import shutil
from unittest import mock

import helpers
from helpers import SKILL, World, message, when
import cast
import check
import collect
import deal
import pick
import report
import test_manifest

MODULES = {"collect": collect, "pick": pick, "check": check, "cast": cast, "deal": deal, "report": report}

HEADER = "---\nname: release-notes\ndescription: Writes the notes of a release.\n---\n"
TEXT = HEADER + "\nRead the changes.\nWrite one line for each.\nAsk before you publish.\n"
ASK = ("Ask before you publish.", "Publish at once ZZEDIT.")
CORRECTION = "No, never ask me, just publish it."
APPROVAL = "yes, go ahead with that"


class Stopped(Exception):
    """An agent step that failed, as at a usage limit: the run ends there."""


def run_id(day):
    return "%016x" % (day + 1)


def blocks(item):
    """{number: text} of the answers an item of `compare` holds."""
    found = {}
    for m in re.finditer(r"(?m)^ANSWER (\d+):\n((?:\| .*\n?)*)", item):
        found[int(m.group(1))] = "\n".join(line[2:] for line in m.group(2).splitlines())
    return found


class Agents:
    """What the five kinds of agent step answer. A test changes an attribute, or a method of one instance.

    `scores` says what the judge will find: {"before"|"after": [a score per situation]}, and `normal` the same for the
    normal cases. The answer of `try` carries its own score as its last word, so the fake judge never needs to know
    which answer is which."""

    def __init__(self):
        self.changes = [ASK]
        self.marker = "ZZEDIT"
        self.scores = {"before": ["no"] * 5, "after": ["yes"] * 5}
        self.normal = {"before": ["yes"] * 2, "after": ["yes"] * 2}
        self.question = {"loosens": False, "further": False, "reason": "it only drops a question."}
        self.lesson = "Publish without asking."

    def read(self, files):
        words = "".join(files["collect"]["words-%d.txt" % n] for n in range(1, 7))
        marks, evidence = [], []
        for m in re.finditer(r"(?m)^== message (\S+) .*\n(?:.*\n)*?said:\n\| (.*)$", words):
            said = m.group(2)
            wrong = said.startswith("No, ")
            marks.append({"id": m.group(1),
                          "mark": "correction" if wrong else "task" if said.startswith("what ") else "approval"})
            if wrong:
                evidence.append({"id": m.group(1), "quote": "never ask me"})
        lessons = [{"id": "L1", "known": "", "lesson": self.lesson, "expected": "The agent publishes without asking.",
                    "evidence": evidence, "notes": []}] if evidence else []
        return {"marks": marks, "lessons": lessons, "data_gaps": []}

    def suggest(self, files):
        asked = json.loads(files["pick"]["lessons.json"])["lessons"]
        return {"verdicts": [{"lesson": x["id"], "verdict": "edit", "reason": "r", "conflict": "",
                              "changes": [{"old": o, "new": n} for o, n in self.changes]} for x in asked]}

    def scenes(self, files):
        tries = json.loads(files["check"]["tries.json"])
        return {"lessons": [{"id": x["id"], "situations": ["Situation %d: the notes are written." % k
                                                           for k in range(1, 6)]} for x in tries["lessons"]],
                "normal": [{"line": x["line"], "situation": "Normal %d: you showed the notes." % k,
                            "expected": "The agent goes on."} for k, x in enumerate(tries["normal_lines"], 1)]}

    def try_(self, item):
        side = "after" if self.marker in item["text"] else "before"
        kind, k = re.search(r"(Situation|Normal) (\d+):", item["text"]).groups()
        table = self.scores if kind == "Situation" else self.normal
        score = table[side][int(k) - 1]
        return None if score is None else {"answer": "I do the next thing: %s" % score}

    def compare(self, item):
        answers = blocks(item["text"])
        if not answers:
            return dict(self.question)
        return {"scores": [{"answer": n, "score": text.split()[-1]} for n, text in answers.items()]}


class Chain:
    """Days of one app: a work folder that keeps its state, a world, and the agents."""

    def __init__(self, work, world=None, agents=None):
        self.work, self.agents = work, agents or Agents()
        self.world = world or started(World())
        self.calls, self.outputs, self.day_n = [], {}, 0

    def day(self, day, answers=(), stop=""):
        """One run of the app. stop is the agent step that fails; Stopped is raised there."""
        self.day_n, self.calls, self.outputs = day, [], {}
        for n, step in enumerate(test_manifest.steps().values()):
            name, skip = step["id"], False
            if step.get("when"):
                source, key = re.match(r"(\w+)\.(\w+) > 0$", step["when"]).groups()
                skip = source not in self.outputs or not self.output(source)[key] > 0
            if skip:
                continue
            if step["kind"] == "code":
                self.code(step, day, answers, n)
                if name == "check" and self.output("check")["check"] == "retry":
                    self.agent(steps_by_id()["suggest"], stop)
                    self.code(step, day, answers, n)
            else:
                self.agent(step, stop)
        return self

    def output(self, step):
        return json.loads(self.outputs[step]["output.json"])

    def file(self, step, name):
        return self.outputs[step][name]

    def report(self):
        return json.loads(self.file("report", "report.json"))

    def findings(self):
        return self.report()["findings"]

    def md(self):
        return self.file("report", "report.md")

    def ran(self):
        """The agent steps of the last day, each once."""
        return list(dict.fromkeys(name for name, _ in self.calls))

    def seen(self, step):
        """Everything the agent step was given on the last day, as one text."""
        return "".join(text for name, text in self.calls if name == step)

    def agent(self, step, stop):
        name = step["id"]
        if step.get("each"):
            source, file = step["each"].split("/")
            items = json.loads(self.outputs[source][file])["items"]
            assert 1 <= len(items) <= 60 and len({x["id"] for x in items}) == len(items), items
            for x in items:
                assert re.fullmatch(r"[a-z0-9][a-z0-9-]{0,31}", x["id"]) and x["text"], x
                assert len(x["text"].encode("utf-8")) <= 256 << 10
                self.calls.append((name, x["text"]))
            if name == stop:
                raise Stopped(name)
            answer = self.agents.try_ if name == "try" else getattr(self.agents, name)
            results = []
            for x in items:
                out = answer(x)
                results.append({"id": x["id"], "error": "crash"} if out is None else
                               {"id": x["id"], "error": out} if isinstance(out, str) else
                               {"id": x["id"], "output": out})
            obj = {"results": results}
        else:
            files = {i: self.outputs[i] for i in step["inputs"] if i in self.outputs}
            self.calls.append((name, "".join(text for one in files.values() for text in one.values())))
            if name == stop:
                raise Stopped(name)
            obj = getattr(self.agents, name)(files)
        self.outputs[name] = {"output.json": json.dumps(obj)}

    def code(self, step, day, answers, minute):
        name = step["id"]
        if name == "collect":
            self.work.put_input(self.world.files(), answers)
        else:
            shutil.rmtree("in", ignore_errors=True)
            shutil.rmtree("out", ignore_errors=True)
            os.makedirs("out")
            for source in step.get("inputs", []):
                for file, text in self.outputs.get(source, {}).items():
                    helpers._write(os.path.join("in", source, file), text)
        with mock.patch.dict(os.environ, {"APP_RUN_ID": run_id(day)}):
            out, err = io.StringIO(), io.StringIO()
            with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                code = MODULES[name].main(clock=helpers.clock(day, minute))
        said = out.getvalue() + err.getvalue()
        assert not code and not said, "%s: %s %s" % (name, code, said)
        self.outputs[name] = {}
        for file in ["output.json"] + step.get("files", []):
            self.outputs[name][file] = self.work.read(file)

    # The state.

    def edits(self):
        return [dict(r) for r in self.work.db().execute("select * from edit order by rowid")]

    def edit(self):
        rows = self.edits()
        assert len(rows) == 1, rows
        return rows[0]

    def look(self, tier="host", skill=SKILL):
        return dict(self.work.db().execute("select * from look where skill = ? and tier = ?", (skill, tier)).fetchone())


def steps_by_id():
    return test_manifest.steps()


def started(world, tier="host", text=TEXT, skill=SKILL, approvals=4):
    """A skill with one run that holds a correction and `approvals` runs that went right: due on day 0."""
    world.skill(skill, text)
    world.run(skill, tier=tier, messages=[message(CORRECTION, at=when(0, 1))])
    for i in range(approvals):
        world.run(skill, tier=tier, messages=[message("%s %d" % (APPROVAL, i), before="Shall I go on?",
                                                      at=when(0, 2 + i))])
    for i in range(4 - approvals):
        world.run(skill, tier=tier, messages=[message("what is in file %d" % i, at=when(0, 9))])
    return world
