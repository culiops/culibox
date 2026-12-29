"""What a month of real use showed: a reading that ran out of time, and suggestions a changed skill closed. Over the
whole chain. All data is made up."""
import json
import re
import unittest

import helpers
from helpers import SKILL, World, message, when
import chain
import report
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

    def test_no_time_is_promised_that_is_not_kept(self):
        # A suggestion to write again makes it due tomorrow, however often it was late.
        c = self.late()
        for day in range(2):
            self.more(c)
            c.day(day)
        c.world.run(messages=[message(chain.CORRECTION, at=when(0, 4))])
        self.agents.suggest = Agents().suggest
        self.agents.scores["after"] = ["no"] * 5
        self.agents.lesson = "Another thing."
        md = c.day(2).md()
        self.assertEqual(c.edit()["state"], "no_effect")
        self.assertIn("files left, so it is looked at again on a later run.", md)
        # A stopped side is not looked at.
        with self.work.db() as conn:
            conn.execute("update look set stopped = ?", (when(2),))
        look = sk_db.chosen(self.work.db(), "%016x" % 3)
        line = report.today_line(self.work.db(), "%016x" % 3, look, 1, [])
        self.assertTrue(line.endswith("The time for reading ran out with 140 conversation files left."), line)

    def test_a_number_that_is_not_known_for_one_side(self):
        world = World()
        world.skill(SKILL, TEXT)
        world.run()
        world.late = {"host": 5, "box": 0}
        self.assertIn("in what was read today: the time for reading ran out.", self.chain(world).day(0).md())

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

    def test_a_skill_that_changes_every_day_does_not_cost_every_day(self):
        """Two lessons take turns: the words of one are changed by hand, and so the other is to be tried again."""
        def text(a, b):
            return HEADER + "\nRead the changes.\nalpha rule v%d\nWrite one line for each.\nbeta rule v%d\n" % (a, b)

        def read(files):
            words = "".join(files["collect"]["words-%d.txt" % n] for n in range(1, 7))
            said = re.findall(r"(?m)^== message (\S+) .*\n(?:.*\n)*?said:\n\| (.*)$", words)
            return {"marks": [{"id": i, "mark": "correction" if x.startswith("No, ") else "approval"} for i, x in said],
                    "lessons": [{"id": k, "known": "", "lesson": "Lesson %s." % k, "expected": "x", "notes": [],
                                 "evidence": [{"id": i, "quote": "never do " + k} for i, x in said if k in x]}
                                for k in ("alpha", "beta") if any(k in x for _, x in said)], "data_gaps": []}

        def suggest(files):
            out = []
            for x in json.loads(files["pick"]["lessons.json"])["lessons"]:
                k = "alpha" if "alpha" in x["lesson"] else "beta"
                old = re.search(r"(?m)^%s rule .*$" % k, files["pick"]["skill.md"]).group(0)
                out.append({"lesson": x["id"], "verdict": "edit", "reason": "r", "conflict": "",
                            "changes": [{"old": old, "new": "ZZEDIT %s for %s" % (k, old[-2:])}]})
            return {"verdicts": out}

        self.agents.read, self.agents.suggest = read, suggest
        world = World()
        world.skill(SKILL, text(0, 0))
        for i, said in enumerate(("No, never do alpha", "No, never do beta", APPROVAL, APPROVAL + " 2", APPROVAL + " 3")):
            world.run(messages=[message(said, at=when(0, 1 + i))])
        c, days = self.chain(world), []
        for day in range(30):
            world.skill(SKILL, text((day + 1) // 2, day // 2))
            if c.day(day).ran():
                days.append(day)
        self.assertLessEqual(len(days), 8, days)
        self.assertEqual(sk_rules.MAX_REOPENED, 2)
        # Said again, it may be suggested again.
        world.skill(SKILL, text(90, 90))
        for i in range(5):
            world.run(day=31, messages=[message("No, never do alpha, I said (%d)" % i, at=when(31, i))])
        self.assertIn("suggest", c.day(31).ran())
        # And its count is from the start: closed once more, it waits for words again.
        world.skill(SKILL, text(91, 90))
        self.work.collect(world, 32)
        waits = self.work.db().execute("select pending from lesson where lesson = 'Lesson alpha.'").fetchone()[0]
        self.assertEqual(waits, 1)

    def test_the_line_does_not_promise_what_will_not_come(self):
        c = self.closed()
        with self.work.db() as conn:
            conn.execute("insert into meta(key, value) select 'reopened ' || tier || ' ' || lesson, ? from edit",
                         (str(sk_rules.MAX_REOPENED),))
        md = c.day(1).md()
        self.assertIn("It is closed: the skill changed and it no longer fits.", md)
        self.assertNotIn("The lesson may be suggested again", md)

    def test_a_lesson_with_another_open_suggestion_does_not_get_a_third(self):
        c = self.chain().day(0)
        first = c.edit()
        with self.work.db() as conn:
            sk_db.write_edit(conn, "host", first["lesson"], [{"old": READ, "new": "Read all."}], first["base_sha"])
            conn.execute("update edit set state = 'offered', offered_at = ? where id <> ?", (when(0), first["id"]))
        c.world.skill(SKILL, self.OTHER)
        self.work.collect(c.world, 1)
        pending = self.work.db().execute("select pending from lesson").fetchone()[0]
        self.assertEqual(([e["state"] for e in c.edits()][0], pending), ("withdrawn", 0))
        # Both gone: now it waits for words.
        c.world.skill(SKILL, HEADER + "\nNothing of it.\n")
        self.work.collect(c.world, 2)
        self.assertEqual(self.work.db().execute("select pending from lesson").fetchone()[0], 1)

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
