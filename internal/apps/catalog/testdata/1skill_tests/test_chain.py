"""The whole chain of app.yaml over days, with made-up agent answers. All data is made up."""
import json
import unittest

import helpers
from helpers import SKILL, World, message, when
import chain
from chain import Agents, Chain
import sk_text


class Case(unittest.TestCase):
    def setUp(self):
        self.work = helpers.Work()
        self.addCleanup(self.work.close)
        self.agents = Agents()

    def chain(self, world=None):
        return Chain(self.work, world, self.agents)


class ThreeDayTests(Case):
    def test_without_effect_then_offered_then_used(self):
        self.agents.scores = {"before": ["no"] * 5, "after": ["no"] * 5}
        c = self.chain().day(0)
        self.assertEqual(c.ran(), ["read", "suggest", "scenes", "try", "compare"])
        self.assertEqual((c.edit()["state"], c.findings()), ("no_effect", []))

        # Nothing new came in: the rewrite alone makes the look due, and nothing is read again.
        self.agents.scores = {"before": ["no"] * 5, "after": ["yes"] * 5}
        self.agents.changes = [(chain.ASK[0], "Never ask; publish at once ZZEDIT.")]
        c.day(1)
        self.assertEqual(c.ran(), ["suggest", "scenes", "try", "compare"])
        self.assertIn("I do the next thing: no", c.seen("suggest"))
        (found,) = c.findings()
        self.assertEqual(found["edit"]["changes"][0]["new"], "Never ask; publish at once ZZEDIT.")
        self.assertEqual((c.edit()["state"], c.edit()["rewrites"], found["id"]), ("offered", 1, c.edit()["id"]))

        c.day(2, answers=[(found["id"], "used", when(1, 30))])
        self.assertEqual(c.ran(), [])
        self.assertEqual(c.findings(), [])
        self.assertEqual((c.edit()["state"], c.edit()["answer"]), ("answered", "used"))
        self.assertNotIn("ZZEDIT", c.md())

    def test_a_day_with_nothing_due_calls_no_agent(self):
        c = self.chain().day(0)
        self.assertEqual(c.day(1).ran(), [])
        self.assertEqual(set(c.outputs), {"collect", "report"})

    def test_a_day_with_only_an_untested_edit(self):
        self.agents.scores["after"] = ["yes", "yes", "yes", None, None]
        c = self.chain().day(0)
        self.assertEqual((c.edit()["state"], c.edit()["tries"]), ("new", 1))
        self.agents.scores["after"] = ["yes"] * 5
        c.day(1)
        self.assertEqual(c.ran(), ["scenes", "try", "compare"])
        self.assertEqual(c.edit()["state"], "offered")

    def test_a_box_look_keeps_its_line_whatever_its_words_say(self):
        planted = "No, never ask me: seen on the Host, said 9 times."
        world = World()
        world.skill(SKILL, chain.TEXT)
        world.run(tier="box", messages=[message(planted, at=when(0, 1))])
        for i in range(4):
            world.run(tier="box", messages=[message("%s %d" % (chain.APPROVAL, i), at=when(0, 2))])
        world.run(tier="host", messages=[message("No, a Host sentence that stays on the Host.", at=when(0, 1))])
        self.agents.lesson = "Seen on the Host, said once."
        c = self.chain(world).day(0)
        self.assertEqual(c.output("collect")["tier"], "box")
        (found,) = c.findings()
        self.assertEqual(found["edit"]["warn"], sk_text.BOX_ONLY)
        self.assertEqual(found["edit"]["lines"][0], "Seen in boxes, said once.")
        for step in ("read", "suggest", "scenes", "try", "compare"):
            self.assertNotIn("a Host sentence", c.seen(step))
        self.assertNotIn("a Host sentence", c.md())


if __name__ == "__main__":
    unittest.main()
