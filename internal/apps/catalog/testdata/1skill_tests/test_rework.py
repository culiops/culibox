"""What a month of real use showed: a reading that ran out of time, and suggestions a changed skill closed. Over the
whole chain. All data is made up."""
import json
import unittest

import helpers
from helpers import SKILL, World, message, when
import chain
import sk_db
import sk_rules
from chain import APPROVAL, HEADER, TEXT, Agents, Chain, Stopped

READ = "Read the changes."


def covered(files):
    return {"verdicts": [{"lesson": x["id"], "verdict": "covered", "reason": "r"}
                         for x in json.loads(files["pick"]["lessons.json"])["lessons"]]}


class Case(unittest.TestCase):
    def setUp(self):
        self.work = helpers.Work()
        self.addCleanup(self.work.close)
        self.agents = Agents()

    def chain(self, world=None):
        return Chain(self.work, world, self.agents)

    def more(self, c, n=1, skill=SKILL, tier="host"):
        for i in range(n):
            c.world.run(skill, tier=tier, messages=[message("%s, late %d" % (APPROVAL, len(c.world.runs)), at=when(0, 3))])


class LateTests(Case):
    """The time for reading ran out before all conversations were read."""

    def late(self, left=140):
        self.agents.suggest = covered
        c = self.chain()
        c.world.late = {"host": left}
        return c

    def test_the_report_says_what_was_read_and_what_was_left(self):
        md = self.late().day(0).md()
        self.assertIn("5 runs read. The time for reading ran out with 140 conversation files left, so it is looked at "
                      "again on a later run.", md)
        self.assertNotIn("No change worth making", md)

    def test_one_file_and_an_unknown_number(self):
        self.assertIn("ran out with 1 conversation file left, so", self.late(1).day(0).md())
        self.setUp()
        self.assertIn("The time for reading ran out, so it is looked at again on a later run.", self.late(0).day(0).md())

    def test_it_is_due_again_on_the_next_run_for_one_new_run(self):
        c = self.late().day(0)
        c.world.late = {}
        self.more(c)  # an older one that was in a file that was left
        c.day(1)
        self.assertIn("read", c.ran())
        self.assertIn("1 run read. No change worth making.", c.md())
        # All of it was read: from now on 7 days and 5 runs again.
        self.more(c)
        self.assertEqual(c.day(2).ran(), [])
        self.assertIn("No look was due today.", c.md())

    def test_a_whole_reading_with_nothing_new_ends_it(self):
        c = self.late().day(0)
        c.world.late = {}
        self.assertEqual(c.day(1).ran(), [])
        self.more(c)
        self.assertEqual(c.day(2).ran(), [])

    def test_it_does_not_repeat_for_ever(self):
        c = self.late()
        looked = []
        for day in range(12):
            self.more(c, 5)
            if c.day(day).ran():
                looked.append(day)
        self.assertEqual(looked, [0, 1, 2, 9])
        self.assertEqual(sk_rules.MAX_LATE, 3)

    def test_the_last_of_them_says_when_the_next_one_is(self):
        c = self.late()
        for day in range(3):
            self.more(c)
            c.day(day)
        self.assertIn("The time for reading ran out with 140 conversation files left, 3 looks in a row, so the next look "
                      "waits 7 days.", c.md())
        self.assertNotIn("No change worth making", c.md())

    def test_the_other_side_is_not_late(self):
        c = self.late()
        c.world.late = {"box": 7}
        self.assertIn("5 runs read. No change worth making.", c.day(0).md())
        self.more(c)
        self.assertEqual(c.day(1).ran(), [])

    def test_no_look_due_in_a_part_of_it(self):
        world = World()
        world.skill(SKILL, TEXT)
        world.run()
        world.late = {"host": 30, "box": 4}
        md = self.chain(world).day(0).md()
        self.assertIn("No look was due in what was read today: the time for reading ran out with 34 conversation files "
                      "left.", md)
        self.assertNotIn("No look was due today.", md)

    def test_a_look_that_did_not_end_counts_none(self):
        c = self.late()
        with self.assertRaises(Stopped):
            c.day(0, stop="read")
        self.assertEqual(self.work.db().execute("select count(*) from meta where key like 'late %'").fetchone()[0], 0)

    def test_another_skill_gets_its_turn(self):
        c = self.late()
        chain.started(c.world, skill="other-skill")
        looked = []
        for day in range(4):
            self.more(c)
            self.more(c, skill="other-skill")
            c.day(day)
            looked.append(c.output("collect")["skill"])
        self.assertEqual(sorted(looked[:2]), ["other-skill", SKILL])
        self.assertEqual(sorted(looked[2:]), ["other-skill", SKILL])

    def test_an_index_without_it_or_with_anything_else(self):
        for late in (None, [], {"host": None}, {"host": "3"}, {"other": 2}, {"host": -4}):
            with self.subTest(late=late):
                self.setUp()
                c = self.late()
                c.world.late = late
                self.assertIn("5 runs read.", c.day(0).md())


class ClosedTests(Case):
    """A suggestion that a changed skill closed is told, stays a lesson, and is not one the person ignored."""

    OTHER = HEADER + "\nRead the changes.\nWrite one line for each.\nWait for a yes.\n"
    LINE = ("- release-notes (Host): Publish without asking. It is closed: the skill changed and it no longer fits. The "
            "lesson may be suggested again.")

    def closed(self):
        c = self.chain().day(0)
        self.assertEqual(c.edit()["state"], "offered")
        c.world.skill(SKILL, self.OTHER)
        return c

    def test_one_line_in_one_report(self):
        c = self.closed().day(1)
        self.assertEqual((c.edit()["state"], c.edit()["why"]), ("withdrawn", sk_db.SKILL_CHANGED))
        self.assertIn("## Closed", c.md())
        self.assertIn(self.LINE, c.md())
        self.assertEqual(c.findings(), [])
        self.assertNotIn("## Closed", c.day(2).md())

    def test_it_is_told_by_the_next_report_when_a_run_failed(self):
        c = self.closed()
        self.more(c, 5)
        with self.assertRaises(Stopped):
            c.day(8, stop="read")
        self.assertEqual(c.edit()["state"], "withdrawn")
        self.assertIn(self.LINE, c.day(9).md())

    def test_the_lesson_is_suggested_again_against_todays_text(self):
        c = self.closed().day(1)
        self.agents.changes = [("Wait for a yes.", "Publish at once ZZEDIT.")]
        self.more(c, 5)  # nobody says it again: approvals only
        c.day(8)
        self.assertIn("suggest", c.ran())
        self.assertIn("Wait for a yes.", c.seen("suggest"))
        self.assertEqual([e["state"] for e in c.edits()], ["withdrawn", "offered"])

    def test_the_same_words_again_are_not_told_as_closed(self):
        c = self.closed()
        self.more(c, 5)
        c.world.skill(SKILL, self.OTHER + "Ask before you publish.\nAsk before you publish.\n")  # twice: closed
        original = self.agents.suggest

        def suggest(files):
            c.world.skill(SKILL, TEXT)
            return original(files)

        self.agents.suggest = suggest
        self.agents.changes = [("Wait for a yes.", "Publish at once ZZEDIT.")]
        c.day(8)
        self.assertEqual(c.md().count("It is closed:"), 1)

    def test_it_does_not_count_as_unused(self):
        c = self.chain().day(0)
        texts = [HEADER + "\n%s\nLine %d.\n" % (READ, i) for i in range(sk_rules.STOP_AFTER)]
        for i, text in enumerate(texts):
            c.world.skill(SKILL, text)
            self.work.collect(c.world, i + 1)
            self.work.suggestion(changes=(("Line %d." % i, "New %d." % i),), lesson="Lesson %d." % i, day=i + 1)
        c.world.skill(SKILL, HEADER + "\nNothing of it.\n")
        self.work.collect(c.world, 20)
        self.assertEqual({e["why"] for e in c.edits()}, {sk_db.SKILL_CHANGED})
        self.assertGreater(len(c.edits()), sk_rules.STOP_AFTER)
        self.assertEqual(c.look()["stopped"], "")

    def test_the_other_reasons_are_told_too(self):
        two = (("Read the changes.", "Read every change."), ("Ask before you publish.", "Publish."))
        for name, changes, text, line in (
                ("part", two, TEXT.replace(READ, "Read every change."), "It is closed: part of it is in the skill now."),
                ("gone", (("Ask before you publish.", ""),), self.OTHER,
                 "It is closed: the words it wanted to change are gone.")):
            with self.subTest(name):
                self.setUp()
                c = self.chain()
                self.agents.changes, self.agents.marker = list(changes), "ZZNONE"
                self.work.collect(c.world, 0)
                self.work.suggestion(changes=changes)
                c.world.skill(SKILL, text)
                md = c.day(1).md()
                self.assertIn(line, md)

    def test_words_that_came_into_the_skill_are_told_once(self):
        c = self.chain().day(0)
        c.world.skill(SKILL, TEXT.replace(*chain.ASK))
        md = c.day(1).md()
        self.assertEqual(c.edit()["why"], sk_db.IN_SKILL)
        self.assertIn("## What happened since", md)
        self.assertNotIn("It is closed:", md)

    def test_a_line_of_a_box_text_keeps_its_warning(self):
        c = self.chain()
        c.world.rule("ONE.md", "# Rules\n", box_may_write=True)
        c.day(0)
        c.world.skill(SKILL, self.OTHER)
        self.assertIn(self.LINE + " A box may have written part of the text this was made from.", c.day(1).md())


if __name__ == "__main__":
    unittest.main()
