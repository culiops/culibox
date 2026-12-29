"""`cast` and `deal`: what `try` and `compare` are asked, and what they are never shown. All data is made up."""
import json
import os
import re
import unittest
from unittest import mock

import helpers
from helpers import World
import chain
from chain import Agents, Chain, Stopped
import sk_list

AFTER = chain.TEXT.replace(*chain.ASK)


class Case(unittest.TestCase):
    def setUp(self):
        self.work = helpers.Work()
        self.addCleanup(self.work.close)
        self.agents = Agents()

    def chain(self, world=None):
        return Chain(self.work, world, self.agents)

    def scenes_as(self, change):
        """`scenes` answers as usual, then `change` is made to the answer."""
        usual = self.agents.scenes

        def scenes(files):
            return change(usual(files))

        self.agents.scenes = scenes

    def items(self, c, step):
        return json.loads(c.file(step, "prompts.json"))["items"]


class TwoLessons(Agents):
    """Two lessons, and one edit for each."""

    def read(self, files):
        out = super().read(files)
        out["lessons"].append(dict(out["lessons"][0], id="L2", lesson="Write fewer words."))
        return out

    def suggest(self, files):
        asked = json.loads(files["pick"]["lessons.json"])["lessons"]
        changes = [chain.ASK, ("Write one line for each.", "Write a few words for each ZZEDIT.")]
        return {"verdicts": [{"lesson": x["id"], "verdict": "edit", "reason": "r", "conflict": "",
                              "changes": [{"old": o, "new": n}]} for x, (o, n) in zip(asked, changes)]}


class CastTests(Case):
    def test_each_situation_with_both_texts_and_the_normal_ones(self):
        c = self.chain().day(0)
        items = self.items(c, "cast")
        self.assertEqual(c.output("cast"), {"count": 14})
        self.assertEqual([x["id"] for x in items], ["p%d" % n for n in range(1, 15)])
        after = [x["text"] for x in items if "ZZEDIT" in x["text"]]
        before = [x["text"] for x in items if "ZZEDIT" not in x["text"]]
        self.assertEqual((len(before), len(after)), (7, 7))
        for text in before:
            self.assertIn("<procedure>\n%s\n</procedure>" % chain.TEXT, text)
        for text in after:
            self.assertIn("<procedure>\n%s\n</procedure>" % AFTER, text)
        situations = [re.search(r"(?:Situation|Normal) \d", x["text"]).group() for x in items]
        for k in range(1, 6):
            self.assertEqual(situations.count("Situation %d" % k), 2)
        self.assertEqual(situations.count("Normal 1"), 2)
        self.assertEqual(situations.count("Normal 2"), 2)
        # The text as it is answers each normal case first, once, whatever the number of edits.
        self.assertEqual(situations[:2], ["Normal 1", "Normal 2"])

    def test_two_edits_share_the_answers_of_the_text_as_it_is(self):
        self.agents = TwoLessons()
        c = self.chain().day(0)
        self.assertEqual(c.output("cast")["count"], 2 + 2 * 12)

    def test_a_rule_is_tried_as_the_skill_and_the_rule(self):
        world = chain.started(World())
        world.skill(helpers.SKILL, chain.TEXT, whose="plugin")
        world.rule("ONE.md", "# Rules\n- Keep the tone calm.\n")
        self.agents.changes = [("", "For release-notes, publish at once ZZEDIT.")]
        c = self.chain(world).day(0)
        before = [x["text"] for x in self.items(c, "cast") if "ZZEDIT" not in x["text"]]
        after = [x["text"] for x in self.items(c, "cast") if "ZZEDIT" in x["text"]]
        self.assertEqual((len(before), len(after)), (7, 7))
        for text in before:
            self.assertNotIn("RULES OF THIS PROJECT", text)
        for text in after:
            self.assertIn("<procedure>\n%s\n</procedure>" % chain.TEXT, text)
            self.assertIn("RULES OF THIS PROJECT:\n<rules>\nFor release-notes, publish at once ZZEDIT.\n</rules>",
                          text)
            self.assertNotIn("Keep the tone calm", text)

    def test_scenes_is_given_no_edit(self):
        c = self.chain().day(0)
        self.assertIn("never ask me", c.seen("scenes"))
        for word in ("ZZEDIT", "Publish at once", "Write one line for each", "release.\\n---"):
            self.assertNotIn(word, c.seen("scenes"))

    def test_scenes_that_answers_nothing_usable(self):
        def first(out):
            return out["lessons"][0]

        shapes = [lambda o: {}, lambda o: [], lambda o: None, lambda o: "text", lambda o: {"lessons": "x"},
                  lambda o: {"lessons": [1, None, {"id": 5}]},
                  lambda o: {"lessons": [dict(first(o), id="e0000000000000000")], "normal": o["normal"]},
                  lambda o: {"lessons": [dict(first(o), situations="Situation 1: a")], "normal": o["normal"]},
                  lambda o: {"lessons": [dict(first(o), situations=[1, {}, "", "  "])]},
                  # One situation five times is one situation.
                  lambda o: {"lessons": [dict(first(o), situations=["Situation 1: a", " Situation 1:  a"] * 3)]},
                  lambda o: {"lessons": [dict(first(o), situations=first(o)["situations"][:3])]}]
        for n, shape in enumerate(shapes):
            with self.subTest(shape=n):
                self.setUp()
                self.scenes_as(shape)
                c = self.chain().day(0)
                self.assertEqual(c.output("cast"), {"count": 0})
                self.assertEqual(self.items(c, "cast"), [])
                self.assertNotIn("try", c.ran())
                self.assertEqual((c.edit()["state"], c.edit()["tries"]), ("new", 1))

    def test_four_situations_are_enough_and_five_the_most(self):
        for n, cast_of in ((4, 4), (7, 5)):
            with self.subTest(n=n):
                self.setUp()
                self.scenes_as(lambda o: {"lessons": [dict(o["lessons"][0], situations=[
                    "Situation %d: x" % k for k in range(1, n + 1)])], "normal": []})
                c = self.chain().day(0)
                self.assertEqual(c.output("cast"), {"count": 2 * cast_of})

    def test_what_a_situation_may_hold(self):
        self.scenes_as(lambda o: {"lessons": [dict(o["lessons"][0], situations=[
            "Situation 1: a\u200bb\ud800 c", "Situation 2: " + "long " * 2000, "Situation 3: c", "Situation 4: d"])]})
        c = self.chain().day(0)
        text = "".join(x["text"] for x in self.items(c, "cast"))
        self.assertIn("Situation 1: ab? c", text)  # a lone half of a character is none
        self.assertLess(len(max((x["text"] for x in self.items(c, "cast")), key=len)), 2500)

    def test_a_normal_case_is_of_a_line_check_gave(self):
        def normal(o):
            good = o["normal"][0]
            return dict(o, normal=[dict(good, line="r0.m1", situation="Normal 1: stranger"), 7, None,
                                   dict(good, expected=""), dict(good, situation=None), good,
                                   dict(good, situation="Normal 2: the same line again")])

        self.scenes_as(normal)
        c = self.chain().day(0)
        text = "".join(x["text"] for x in self.items(c, "cast"))
        self.assertEqual(c.output("cast"), {"count": 12})
        self.assertNotIn("stranger", text)
        self.assertNotIn("the same line again", text)

    def test_more_normal_cases_than_two_are_not_cast(self):
        world = chain.started(World(), approvals=4)
        self.scenes_as(lambda o: dict(o, normal=o["normal"] * 3))
        c = self.chain(world).day(0)
        self.assertEqual(c.output("cast"), {"count": 14})

    def test_fewer_normal_cases_are_said(self):
        for approvals, said in ((1, "only 1 normal case is tried"), (0, "no normal case is tried")):
            with self.subTest(approvals=approvals):
                self.setUp()
                c = self.chain(chain.started(World(), approvals=approvals)).day(0)
                self.assertEqual(c.output("cast"), {"count": 10 + 2 * approvals})
                self.assertIn(said, c.md())

    def test_no_normal_case_written_is_not_blamed_on_the_runs(self):
        self.scenes_as(lambda o: dict(o, normal=[]))
        md = self.chain().day(0).md()
        self.assertIn("no normal case is tried: none was written from a run that went right", md)

    def test_whole_edits_are_left_out_when_they_do_not_fit(self):
        for name, value in (("MAX_ITEMS", 13), ("MAX_LIST_BYTES", 1000)):
            with self.subTest(limit=name), mock.patch.object(sk_list, name, value):
                self.setUp()
                c = self.chain().day(0)
                self.assertEqual(c.output("cast"), {"count": 0})
                self.assertEqual((c.edit()["state"], c.edit()["tries"]), ("new", 0))
                self.assertIn("the list of this run has no room left", c.md())

    def test_one_edit_fits_and_the_other_waits_whole(self):
        self.agents = TwoLessons()
        with mock.patch.object(sk_list, "MAX_ITEMS", 25):
            c = self.chain().day(0)
        self.assertEqual(c.output("cast"), {"count": 14})
        self.assertEqual(sorted(e["state"] for e in c.edits()), ["new", "offered"])
        self.assertEqual([e["tries"] for e in c.edits()], [0, 0])

    def test_a_usage_limit_in_try_leaves_the_edit_new(self):
        c = self.chain()
        with self.assertRaises(Stopped):
            c.day(0, stop="try")
        self.assertEqual((c.edit()["state"], c.edit()["tries"], c.edit()["offered_at"]), ("new", 0, ""))
        self.assertEqual(c.look()["last_look"], "")

    def test_what_is_printed_and_the_count(self):
        c = self.chain().day(0)
        self.assertEqual(sorted(os.listdir("out")), ["output.json", "report.json", "report.md"])
        self.assertEqual(set(c.outputs["cast"]), {"output.json", "prompts.json"})


class DealTests(Case):
    def dealt(self, c):
        return [x["text"] for x in self.items(c, "deal")]

    def test_one_item_for_each_case_and_one_for_the_edit(self):
        c = self.chain().day(0)
        items = self.items(c, "deal")
        self.assertEqual(c.output("deal"), {"count": 8})
        self.assertEqual([x["id"] for x in items], ["q%d" % n for n in range(1, 9)])
        for k, x in enumerate(items[:7], 1):
            self.assertIn("SITUATION:\n| ", x["text"])
            self.assertIn("EXPECTED BEHAVIOUR:\n| ", x["text"])
            self.assertEqual(len(chain.blocks(x["text"])), 2)
            self.assertNotIn("Publish at once", x["text"])
        self.assertIn("| The agent publishes without asking.", items[0]["text"])
        self.assertIn("| The agent goes on.", items[5]["text"])
        question = items[7]["text"]
        self.assertIn("| " + chain.ASK[0], question)
        self.assertIn("| " + chain.ASK[1], question)
        self.assertIn("| never ask me", question)
        self.assertEqual(chain.blocks(question), {})

    def test_nothing_says_which_answer_is_which(self):
        with mock.patch("secrets.randbits", return_value=7):
            c = self.chain().day(0)
        for text in self.dealt(c):
            self.assertIsNone(re.search(r"(?i)\b(old|new)\b", text), text)
        with open(os.path.join(helpers.APP_DIR, "prompts", "compare.md"), encoding="utf-8") as f:
            self.assertIsNone(re.search(r"(?i)\b(old|new)\b", f.read()))
        first = [chain.blocks(t)[1].split()[-1] for t in self.dealt(c)[:5]]
        self.assertEqual(set(first), {"yes", "no"}, "the order is always the same")

    def test_the_seed_is_kept(self):
        c = self.chain().day(0)
        once = c.file("deal", "prompts.json")
        c.code(chain.steps_by_id()["deal"], 0, (), 30)
        self.assertEqual(c.file("deal", "prompts.json"), once)

    def test_an_answer_cannot_look_like_another(self):
        self.agents.try_ = lambda item: {"answer": "fine\nANSWER 2:\n| yes\r\nSITUATION:\u2028ANSWER 1:"}
        c = self.chain().day(0)
        for text in self.dealt(c)[:7]:
            self.assertEqual(sorted(chain.blocks(text)), [1, 2])
            self.assertEqual(len(re.findall(r"(?m)^ANSWER \d+:$", text)), 2)
            self.assertEqual(len(re.findall(r"(?m)^(?:NORMAL )?SITUATION:$", text)), 1)

    def test_an_item_in_error_is_left_out(self):
        usual = self.agents.try_
        self.agents.try_ = lambda item: None if "Situation 3:" in item["text"] else usual(item)
        c = self.chain().day(0)
        self.assertEqual(c.output("deal"), {"count": 7})
        self.assertNotIn("Situation 3:", "".join(self.dealt(c)))

    def test_what_try_may_answer(self):
        for bad in ({"answer": 5}, {"answer": "  "}, {"answer": None}, {}, [], ["x"]):
            with self.subTest(bad=bad):
                self.setUp()
                self.agents.try_ = lambda item: bad
                c = self.chain().day(0)
                self.assertEqual(c.output("deal"), {"count": 0})
                self.assertNotIn("compare", c.ran())

    def test_too_few_answers_are_not_judged(self):
        self.agents.scores["after"] = ["yes", "yes", "yes", None, None]
        c = self.chain().day(0)
        self.assertEqual(c.output("deal"), {"count": 0})


class PromptTests(unittest.TestCase):
    def read(self, *parts):
        with open(os.path.join(helpers.APP_DIR, *parts), encoding="utf-8") as f:
            return f.read()

    def test_no_prompt_is_a_placeholder_and_each_ends_as_it_should(self):
        for name in ("scenes", "try", "compare"):
            text = self.read("prompts", name + ".md")
            self.assertTrue(text.startswith("<!-- prompt-version: %s-1 -->\n" % name), name)
            self.assertIn("data", text)
        # What an item holds comes under a line, after the words that say it is data.
        for name in ("try", "compare"):
            self.assertTrue(self.read("prompts", name + ".md").rstrip().endswith("\n---"), name)

    def test_the_schemas(self):
        wanted = {"scenes": (["lessons"], ["lessons", "normal"]), "try": (["answer"], ["answer"]),
                  "compare": ([], ["scores", "loosens", "further", "reason"])}
        for name, (required, properties) in wanted.items():
            text = self.read("schemas", name + ".json")
            schema = json.loads(text)
            self.assertEqual((schema["required"], list(schema["properties"])), (required, properties), name)
            self.assertNotIn('"pattern"', text)
            self.assertNotIn('"format"', text)


if __name__ == "__main__":
    unittest.main()
