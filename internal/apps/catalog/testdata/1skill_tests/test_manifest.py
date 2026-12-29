import os
import re
import unittest

import helpers
from helpers import World
import sk_rules

WORDS = ["words-%d.txt" % n for n in range(1, 7)] + ["known.json"]


def manifest_text():
    with open(os.path.join(helpers.APP_DIR, "app.yaml"), encoding="utf-8") as f:
        return f.read()


def flow(text):
    """One `{ … }` of YAML flow style as Python: maps, lists, and words as strings."""
    tokens = re.findall(r'"[^"]*"|[{}\[\],]|:(?=\s)|[^\s{}\[\],:"](?:[^{}\[\],:]|:(?!\s))*', text)

    def value():
        t = tokens.pop(0)
        if t not in "{[":
            return t.strip().strip('"')
        out = {} if t == "{" else []
        while tokens[0] not in "}]":
            item = value()
            if t == "{":
                assert tokens.pop(0) == ":", text
                out[item] = value()
            else:
                out.append(item)
            if tokens[0] == ",":
                tokens.pop(0)
        tokens.pop(0)
        return out

    return value()


def steps():
    """The steps of app.yaml, each written on one line: a step written any other way fails here."""
    body = manifest_text().split("\nsteps:\n", 1)[1]
    lines = [x for x in body.splitlines() if x.strip() and not x.lstrip().startswith("#")]
    assert all(x.startswith("  - {") and x.endswith("}") for x in lines), "a step is not on one line"
    return {s["id"]: s for s in (flow(x[4:]) for x in lines)}


class ChainTests(unittest.TestCase):
    """The chain of the plan's table. A change of app.yaml has to change this list."""

    def test_the_steps(self):
        got = [(s["id"], s["kind"], s.get("when", ""), s.get("inputs", []), s.get("state", ""), s.get("tools", ""),
                s.get("each", ""), s.get("files", [])) for s in steps().values()]
        self.assertEqual(got, [
            ("collect", "code", "", [], "write", "", "", WORDS),
            ("read", "agent", "collect.fresh > 0", ["collect"], "none", "read", "", []),
            ("pick", "code", "collect.due > 0", ["collect", "read"], "write", "", "",
             ["lessons.json", "skill.md", "rules.md"]),
            ("suggest", "agent", "pick.lessons > 0", ["pick"], "none", "read", "", []),
            ("check", "code", "collect.due > 0", ["pick", "suggest"], "write", "", "", ["tries.json"]),
            ("scenes", "agent", "check.tries > 0", ["check"], "none", "read", "", []),
            ("cast", "code", "check.tries > 0", ["scenes"], "write", "", "", ["prompts.json"]),
            ("try", "agent", "cast.count > 0", ["cast"], "none", "none", "cast/prompts.json", []),
            ("deal", "code", "cast.count > 0", ["try"], "write", "", "", ["prompts.json"]),
            ("compare", "agent", "deal.count > 0", ["deal"], "none", "none", "deal/prompts.json", []),
            ("report", "code", "", ["collect", "compare"], "write", "", "", ["report.md", "report.json"]),
        ])
        self.assertEqual(steps()["check"]["retry_agent"], {"step": "suggest", "max": "1"})
        self.assertEqual([s["sources"] for s in steps().values()], ["runs"] + ["none"] * 10)

    def test_the_money_and_the_time(self):
        got = {i: (float(s["limits"]["usd"]), int(s["limits"]["minutes"]), s["model"])
               for i, s in steps().items() if s["kind"] == "agent"}
        self.assertEqual(got, {"read": (1.0, 15, "sonnet"), "suggest": (0.5, 15, "sonnet"),
                               "scenes": (0.2, 10, "sonnet"), "try": (2.0, 45, "sonnet"),
                               "compare": (0.5, 20, "sonnet")})

    def test_when_it_runs_and_what_it_takes(self):
        text = manifest_text()
        self.assertRegex(text, r"(?m)^app: 1skill$")
        self.assertRegex(text, r"(?m)^notify: needs_you$")
        self.assertRegex(text, r'(?m)^schedule: \{ default: "0 6 \* \* \*", timezone: host, missed: catch_up_once \}$')
        self.assertRegex(text, r"(?m)^  skills: \{ type: skills, label: Skills to watch \}$")
        self.assertRegex(text, r"(?m)^    skill_runs: \{ param: skills \}$")
        for word in ("egress", "aws", "github", "paid_api"):
            self.assertNotIn(word, text)

    def test_every_file_is_there(self):
        for s in steps().values():
            for name in [s.get("prompt"), s.get("output_schema")] + s.get("command", [])[2:]:
                if name:
                    self.assertTrue(os.path.isfile(os.path.join(helpers.APP_DIR, name)), name)


class HiddenTests(unittest.TestCase):
    """`read` and `scenes` judge without seeing the procedure or the edits (spec 5): nothing they are given may hold
    a skill's text, a rules file or an edit. A step sees every declared file of its inputs."""

    # What each may be given: its inputs and their declared files. Add a file here only after looking at what
    # its step writes into it.
    MAY_SEE = {"read": {"collect": WORDS}, "scenes": {"check": ["tries.json"]}}

    def test_what_they_are_given(self):
        all_steps = steps()
        for name, may in self.MAY_SEE.items():
            step = all_steps[name]
            self.assertEqual({i: all_steps[i].get("files", []) for i in step["inputs"]}, may, name)
            self.assertEqual(step["state"], "none", name)
            self.assertNotIn("each", step, name)

    def test_what_collect_writes(self):
        """The files themselves; `check` has its own test of tries.json, when it is built."""
        with helpers.Work() as work:
            world = World()
            world.skill(helpers.SKILL, helpers.SKILL_TEXT + "SKILLWORD\n")
            world.rule("RULES.md", "RULEWORD\n")
            for _ in range(5):
                world.run(texts=("make it shorter",))
            work.collect(world, 0)
            work.suggestion(changes=(("SKILLWORD", "EDITWORD"),), state="new")
            self.assertEqual(work.collect(world, 1)["due"], 1)
            seen = "".join(work.read(n) for n in WORDS + ["output.json"])
            self.assertIn("make it shorter", seen)
            for word in ("SKILLWORD", "RULEWORD", "EDITWORD", "Ask before you publish", "RULES.md"):
                self.assertNotIn(word, seen)


class NeutralTests(unittest.TestCase):
    """The app names no agent, no agent's folder and no command: only that agent's reader knows them."""

    def test_no_agent_is_named(self):
        named = re.compile(r"(?i)claude|anthropic|codex|openai|opencode|gemini|cursor\b|aider|copilot|~/\.|"
                           r"\.agents\b|agents\.md")
        files = [os.path.join(d, f) for d, _, fs in os.walk(helpers.APP_DIR) for f in fs]
        self.assertGreater(len(files), 10)
        for path in files:
            with open(path, encoding="utf-8") as f:
                for n, line in enumerate(f, 1):
                    self.assertIsNone(named.search(line), "%s:%d" % (os.path.relpath(path, helpers.APP_DIR), n))


class LimitTests(unittest.TestCase):
    def test_the_numbers_of_the_plan(self):
        self.assertEqual(
            (sk_rules.NEW_RUNS, sk_rules.LOOK_DAYS, sk_rules.MAX_OPEN, sk_rules.MAX_CHANGES, sk_rules.SITUATIONS,
             sk_rules.NORMAL, sk_rules.KEEP_DAYS, sk_rules.STOP_AFTER, sk_rules.MAX_TRIES),
            (5, 7, 3, 4, 5, 2, 90, 10, 3))


if __name__ == "__main__":
    unittest.main()
