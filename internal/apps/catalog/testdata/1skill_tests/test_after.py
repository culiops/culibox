"""What comes after a suggestion: which ones get CuliBox's button (`apply`), one that was undone, one tried again because
the skill changed, and what happened since a change. All data is made up."""
import json
import os
import sqlite3
import unittest

import helpers
from helpers import SKILL, World, message, when
import chain
from chain import Agents, Chain, Stopped
import collect
import report
import sk_db
import sk_text

ASK, NEW_WORDS = chain.ASK
TEXT = chain.TEXT
USED_TEXT = TEXT.replace(ASK, NEW_WORDS)
CHANGED = TEXT + "Say when it is done.\n"
READ = ("Read the changes.", "Read every change.")


class Case(unittest.TestCase):
    def setUp(self):
        self.work = helpers.Work()
        self.addCleanup(self.work.close)
        self.agents = Agents()
        self.world = World()
        self.world.skill(SKILL, TEXT)

    def chain(self, world=None):
        return Chain(self.work, world, self.agents)

    def sql(self, statement, *args):
        conn = self.work.db()
        conn.execute(statement, args)
        conn.commit()

    def rows(self, statement, *args):
        return [tuple(r) for r in self.work.db().execute(statement, args)]


# ---- [Use this] ----

class ApplyTests(Case):
    def apply_of(self, text=TEXT, whose="project", tier="host", target="", changes=(chain.ASK,), marks=None, **skill):
        """The `apply` of the one finding, for a suggestion written on a day with nothing due."""
        self.setUp()
        self.world.skill(SKILL, text, whose=whose, **skill)
        self.work.collect(self.world, 0)
        edit = self.work.suggestion(tier=tier, target=target, changes=changes)
        if marks is not None:
            self.sql("update edit set marks_json = ? where id = ?", json.dumps(marks), edit)
        self.work.step(report, {})
        (found,) = json.loads(self.work.read("report.json"))["findings"]
        return found["edit"].get("apply")

    def button(self, text=TEXT, whose="project"):
        return {"skill": SKILL, "whose": whose, "base": helpers.file_sha(text)}

    def test_a_host_suggestion_for_ones_own_skill(self):
        for whose in ("project", "person"):
            with self.subTest(whose=whose):
                self.assertEqual(self.apply_of(whose=whose), self.button(whose=whose))

    def test_not_from_a_box_look(self):
        self.assertIsNone(self.apply_of(tier="box"))

    def test_not_for_a_rules_file(self):
        self.assertIsNone(self.apply_of(target="RULES.md"))

    def test_not_for_a_skill_that_is_not_ones_own(self):
        for whose in ("linked", "library", "plugin", "", "invented"):
            with self.subTest(whose=whose):
                self.assertIsNone(self.apply_of(whose=whose))

    def test_not_with_a_mark_the_edit_was_written_with(self):
        for mark, button in (("code", None), ("address", None), ("path", None), ("removes", self.button()),
                             ("conflict", self.button())):
            with self.subTest(mark=mark):
                self.assertEqual(self.apply_of(marks=[mark]), button)

    def test_not_for_words_that_are_marked_in_todays_text(self):
        for name, new in (("code", "Publish with `make`."), ("address", "Publish at example.com."),
                          ("path", "Publish from ~/out.")):
            with self.subTest(name):
                self.assertIsNone(self.apply_of(changes=((ASK, new),)))
        # The words were plain text when the edit was written; now they stand in a block of code.
        self.assertIsNone(self.apply_of(text=TEXT.replace(ASK, "```\n%s\n```" % ASK)))

    def test_not_without_a_digest_of_the_file(self):
        for digest in ("", None, "a" * 63, "a" * 65, "A" * 64, "g" * 64, "a" * 64 + "\n", 7):
            with self.subTest(digest=digest):
                self.assertIsNone(self.apply_of(digest=digest))
        self.assertIsNone(self.apply_of(read=False))

    def test_only_when_the_old_words_are_there_once(self):
        for text in (TEXT.replace(ASK, "Publish."), TEXT + ASK + "\n"):
            with self.subTest(text=text[-30:]):
                self.assertIsNone(self.apply_of(text=text))

    def test_not_for_words_with_no_old_ones(self):
        for changes in ((("", "Keep it short."),), (chain.ASK, ("  ", " - "))):
            with self.subTest(changes=changes):
                # Two spaces stand once in the body: only that they are blank keeps them out.
                self.assertIsNone(self.apply_of(text=TEXT.replace("Write one", "Write  one"), changes=changes))

    def test_only_for_words_of_the_body(self):
        self.assertIsNone(self.apply_of(changes=(("Writes the notes of a release.", "Writes release notes."),)))

    def test_not_when_todays_text_would_make_the_words_run(self):
        change = (("the topic", "$ARGUMENTS"),)
        plain, beside = TEXT + "Say the topic\n", TEXT + "Say this!the topic\n"
        self.assertEqual(self.apply_of(text=plain, changes=change), self.button(plain))
        self.assertIsNone(self.apply_of(text=beside, changes=change))

    def test_not_for_a_skill_that_runs_a_command_while_it_loads(self):
        for name, text in (("in a line", TEXT + "Now: !`git status`\n"),
                           ("in a block", TEXT + "```!\ngit status\n```\n"),
                           ("in the header", TEXT.replace("of a release.", "of !`git tag`."))):
            with self.subTest(name):
                self.assertIsNone(self.apply_of(text=text))
                # It is suggested all the same, to be copied.
                (found,) = json.loads(self.work.read("report.json"))["findings"]
                self.assertEqual(found["edit"]["changes"], [{"old": ASK, "new": NEW_WORDS}])
        # Before or after: one that runs now is as much a reason as one the edit would make.
        self.assertIsNone(self.apply_of(text=TEXT + "Say !`git status` now\n",
                                        changes=(("`git status` now", "the status now"),)))
        shown = TEXT + "```\ngit status\n```\n"  # code that is only shown
        self.assertEqual(self.apply_of(text=shown), self.button(shown))

    def test_a_box_that_claims_a_host_session(self):
        world = chain.started(World(), tier="box")
        world.run(tier="host", session="session-1", messages=[message("What is this?", at=when(0, 1))])
        c = self.chain(world).day(0)
        (found,) = c.findings()
        self.assertEqual(found["edit"]["warn"], sk_text.BOX_ONLY)
        self.assertNotIn("apply", found["edit"])

    def test_beside_the_line_that_a_box_may_have_written_the_text(self):
        world = chain.started(World())
        world.rule("ONE.md", "# Rules\n", box_may_write=True)
        (found,) = self.chain(world).day(0).findings()
        self.assertEqual((found["edit"]["warn"], found["edit"]["apply"]), (sk_text.BOX_TEXT, self.button()))

    def test_a_suggestion_of_an_earlier_day_has_todays_digest(self):
        c = self.chain().day(0)
        header = TEXT.replace("Writes the notes", "Writes all notes")
        c.world.skill(SKILL, header)
        c.day(1)
        self.assertEqual(c.ran(), [])
        self.assertEqual(c.findings()[0]["edit"]["apply"], self.button(header))


class WhoseTests(Case):
    """A digest alone could lead from the project's skill to the person's of the same name."""

    def offered(self):
        c = self.chain().day(0)
        self.assertEqual(c.findings()[0]["edit"]["apply"]["whose"], "project")
        return c

    def apply(self, c):
        (found,) = c.findings()
        return found["edit"].get("apply")

    def button(self, text, whose):
        return {"skill": SKILL, "whose": whose, "base": helpers.file_sha(text)}

    def test_not_when_it_is_anothers_and_another_text(self):
        for whose, button in (("person", None), ("project", self.button(CHANGED, "project"))):
            with self.subTest(whose=whose):
                self.setUp()
                c = self.offered()
                self.sql("update edit set tries = 2")  # not tried again
                c.world.skill(SKILL, CHANGED, whose=whose)
                c.day(1)
                self.assertEqual(self.apply(c), button)

    def test_on_the_very_text_it_was_tried_on(self):
        c = self.offered()
        c.world.skill(SKILL, TEXT, whose="person")
        c.day(1)
        self.assertEqual(self.apply(c), self.button(TEXT, "person"))

    def test_once_tried_on_the_others_text(self):
        self.agents.scores["after"] = ["yes", "yes", "yes", None, None]
        c = self.chain().day(0)  # written for the project's skill, not offered yet
        self.agents.scores["after"] = ["yes"] * 5
        c.world.skill(SKILL, CHANGED, whose="person")
        c.day(1)
        self.assertEqual(self.apply(c), self.button(CHANGED, "person"))
        later = CHANGED.replace("Writes the notes", "Writes all notes")  # not tried again
        c.world.skill(SKILL, later, whose="person")
        c.day(2)
        self.assertEqual(self.apply(c), self.button(later, "person"))

    def test_not_after_a_try_that_never_came(self):
        c = self.offered()
        c.world.skill(SKILL, CHANGED, whose="person")
        with self.assertRaises(Stopped):
            c.day(1, stop="try")  # sent back to be tried, and not tried
        edit = c.edit()["id"]
        c.day(2, answers=[(edit, "used", when(1, 30))])
        c.day(3, answers=[(edit, "later", when(2, 30))])
        self.assertEqual(c.edit()["state"], "offered")
        self.assertIsNone(self.apply(c))


# ---- undone ----

class UndoneTests(Case):
    def used(self):
        """Day 0 offers a suggestion; on day 1 it is in the skill and answered "used"."""
        c = self.chain().day(0)
        edit = c.edit()["id"]
        c.world.skill(SKILL, USED_TEXT)
        c.day(1, answers=[(edit, "used", when(0, 30))])
        self.assertEqual((c.edit()["state"], c.findings()), ("answered", []))
        c.world.skill(SKILL, TEXT)
        return c, edit

    def test_later_after_used_opens_it_again(self):
        c, edit = self.used()
        c.day(2, answers=[(edit, "later", when(1, 30))])
        self.assertEqual((c.edit()["state"], c.edit()["answer"], c.edit()["answered_at"], c.ran()),
                         ("offered", "", "", []))
        (found,) = c.findings()
        self.assertEqual((found["id"], found["edit"]["apply"]["base"]), (edit, helpers.file_sha(TEXT)))
        # And it can be used again.
        c.world.skill(SKILL, USED_TEXT)
        c.day(3, answers=[(edit, "used", when(2, 30))])
        self.assertEqual((c.edit()["state"], c.edit()["answer"]), ("answered", "used"))

    def test_the_time_decides_not_the_place_in_the_list(self):
        for name, answers, state in (
                ("an older later", [("later", when(0, 10))], "answered"),
                # CuliBox holds one answer a suggestion: in the same second too, "later" has replaced "used".
                ("the same second", [("later", when(0, 30))], "offered"),
                ("newest last", [("used", when(0, 30)), ("later", when(1, 30))], "offered"),
                ("newest first", [("later", when(1, 30)), ("used", when(0, 30))], "offered"),
                ("oldest first", [("later", when(0, 10)), ("used", when(0, 30))], "answered")):
            with self.subTest(name):
                self.setUp()
                c, edit = self.used()
                c.day(2, answers=[(edit, answer, at) for answer, at in answers])
                self.assertEqual(c.edit()["state"], state)

    def test_later_alone_changes_nothing(self):
        c = self.chain().day(0)
        first = c.edit()
        c.day(1, answers=[(first["id"], "later", when(0, 30))])
        self.assertEqual(c.edit(), first)

    def test_later_after_not_useful_changes_nothing(self):
        c = self.chain().day(0)
        edit = c.edit()["id"]
        c.day(1, answers=[(edit, "no", when(0, 30))])
        c.day(2, answers=[(edit, "later", when(1, 30))])
        self.assertEqual((c.edit()["state"], c.edit()["answer"]), ("answered", "no"))


# ---- tried again ----

class TryAgainTests(Case):
    def offered(self, text=TEXT, **more):
        """A suggestion offered on day 0, tried on `text`, with nothing else to do; returns its id."""
        self.world.skill(SKILL, text)
        self.work.collect(self.world, 0)
        return self.work.suggestion(**more)

    def next_day(self, text, day=1, **skill):
        """`collect` with the skill as `text`; returns (state, base_sha, tries) of each suggestion."""
        self.world.skill(SKILL, text, **skill)
        self.work.collect(self.world, day)
        return self.rows("select state, base_sha, tries from edit order by rowid")

    def test_a_changed_body_is_tried_again_once(self):
        c = self.chain().day(0)
        c.world.skill(SKILL, CHANGED)
        c.day(1)
        self.assertEqual(c.ran(), ["scenes", "try", "compare"])
        self.assertIn("Say when it is done.", c.seen("try"))
        self.assertEqual((c.edit()["state"], c.edit()["base_sha"], c.edit()["tries"]),
                         ("offered", helpers.sha(CHANGED), 1))
        self.assertEqual(c.findings()[0]["edit"]["apply"]["base"], helpers.file_sha(CHANGED))
        self.assertEqual(c.day(2).ran(), [])

    def test_it_is_new_until_it_is_tried(self):
        c = self.chain().day(0)
        c.world.skill(SKILL, CHANGED)
        with self.assertRaises(Stopped):
            c.day(1, stop="try")
        self.assertEqual((c.edit()["state"], c.edit()["base_sha"], c.edit()["tries"]),
                         ("new", helpers.sha(CHANGED), 1))

    def test_tried_later_than_written_the_base_is_the_text_tried_on(self):
        self.agents.scores["after"] = ["yes", "yes", "yes", None, None]
        c = self.chain().day(0)
        self.assertEqual((c.edit()["state"], c.edit()["base_sha"]), ("new", helpers.sha(TEXT)))
        self.agents.scores["after"] = ["yes"] * 5
        c.world.skill(SKILL, CHANGED)
        c.day(1)
        self.assertEqual((c.edit()["state"], c.edit()["base_sha"]), ("offered", helpers.sha(CHANGED)))
        self.assertEqual(c.day(2).ran(), [])

    def test_sent_back_is_said_as_it_is(self):
        self.offered()
        self.sql("update edit set tries_json = '{}'")
        self.next_day(CHANGED)
        self.work.step(report, {}, day=1)
        md = self.work.read("report.md")
        self.assertIn("The skill changed since it was tested, so it is to be tried again.", md)
        self.assertNotIn("It is not tested yet.", md)

    def test_a_changed_header_or_spacing_is_no_change(self):
        for name, text in (("header", TEXT.replace("Writes the notes", "Writes all notes")),
                           ("spacing", TEXT.replace("Read the changes.\n", "Read the  changes.\n\n"))):
            with self.subTest(name):
                self.setUp()
                self.offered()
                self.assertEqual(self.next_day(text), [("offered", helpers.sha(TEXT), 0)])

    def two(self):
        first = self.offered(changes=(chain.ASK,))
        second = self.work.suggestion(changes=(READ,), lesson="Read all.")
        return first, second

    def test_another_suggestion_that_was_used_is_no_change(self):
        for name, answers in (("used", True), ("in the skill, not answered", False)):
            with self.subTest(name):
                self.setUp()
                first, _ = self.two()
                self.world.skill(SKILL, USED_TEXT)
                self.work.collect(self.world, 1, answers=[(first, "used", when(0, 30))] if answers else [])
                self.assertEqual(self.rows("select state, base_sha, tries from edit where id <> ?", first),
                                 [("offered", helpers.sha(TEXT), 0)])

    def test_more_than_the_used_suggestion_is_a_change(self):
        for name, text in (("and another line", USED_TEXT + "Say when it is done.\n"), ("only another line", CHANGED)):
            with self.subTest(name):
                self.setUp()
                first, _ = self.two()
                self.world.skill(SKILL, text)
                self.work.collect(self.world, 1, answers=[(first, "used", when(0, 30))])
                self.assertEqual(self.rows("select state, base_sha, tries from edit where id <> ?", first),
                                 [("new", helpers.sha(text), 1)])

    def test_used_suggestions_that_stand_on_each_other(self):
        first, _ = self.two()
        self.world.skill(SKILL, USED_TEXT)
        self.work.collect(self.world, 1, answers=[(first, "used", when(0, 30))])
        third = self.work.suggestion(changes=((NEW_WORDS, "Publish right away."),), lesson="Sooner.", day=1)
        self.world.skill(SKILL, TEXT.replace(ASK, "Publish right away."))
        self.work.collect(self.world, 2, answers=[(third, "used", when(1, 30)), (first, "used", when(0, 30))])
        self.assertEqual(self.rows("select state, tries from edit where id not in (?, ?)", first, third),
                         [("offered", 0)])

    def test_a_skill_that_changes_every_day(self):
        c = self.chain().day(0)
        tried, text = [], TEXT
        for day in range(1, 7):
            text += "Line of day %d.\n" % day
            c.world.skill(SKILL, text)
            c.day(day)
            if "try" in c.ran():
                tried.append(day)
        self.assertEqual(tried, [1, 2])
        self.assertEqual((c.edit()["state"], c.edit()["tries"]), ("offered", 2))
        self.assertEqual(c.findings()[0]["edit"]["apply"]["base"], helpers.file_sha(text))

    def test_an_old_text_that_is_no_longer_kept_counts_as_changed(self):
        self.offered()
        self.next_day(TEXT.replace("Writes the notes", "Writes all notes"), digest="")
        self.sql("update edit set base_sha = 'gone'")
        self.assertEqual(self.next_day(TEXT, day=2), [("new", helpers.sha(TEXT), 1)])

    def test_what_is_left_as_it_is(self):
        cases = [
            ("no_effect", dict(state="no_effect"), CHANGED),
            ("worse", dict(state="worse"), CHANGED),
            ("a rule", dict(target="RULES.md"), CHANGED),
            ("tries used up", dict(tries=2), CHANGED),
            ("too long to be tried", {}, TEXT + "x " * (140 << 10)),
            ("the words are in the header now", {}, TEXT.replace(ASK, "").replace("of a release.", "of a release. " + ASK)),
        ]
        for name, more, text in cases:
            with self.subTest(name):
                self.setUp()
                self.offered(**more)
                before = self.rows("select state, base_sha, tries from edit")
                self.assertEqual(self.next_day(text), before)

    def test_a_stopped_look_keeps_its_suggestion(self):
        self.offered()
        self.sql("update look set stopped = ?", when(0))
        self.assertEqual(self.next_day(CHANGED), [("offered", helpers.sha(TEXT), 0)])

    def test_old_words_gone_is_closed_as_before(self):
        self.offered()
        self.next_day(TEXT.replace(ASK, "Wait."))
        self.assertEqual(self.rows("select state, why from edit"), [("withdrawn", sk_db.SKILL_CHANGED)])


class GoesFirstTests(Case):
    def test_the_look_with_a_suggestion_sent_back_goes_first_once(self):
        self.world.skill("zz-skill", TEXT)
        self.work.collect(self.world, 0)
        self.work.suggestion(skill="zz-skill")
        self.sql("update look set last_chosen = ?", when(0))
        for _ in range(5):
            self.world.run()  # SKILL is due, and has never been looked at
        self.world.skill("zz-skill", CHANGED)
        self.assertEqual(self.work.collect(self.world, 1)["skill"], "zz-skill")
        # It did not get to its end: from now on it takes its turn like the others.
        self.assertEqual(self.work.collect(self.world, 2)["skill"], SKILL)

    def test_without_a_change_the_one_that_waited_goes(self):
        self.world.skill("zz-skill", TEXT)
        self.work.collect(self.world, 0)
        self.work.suggestion(skill="zz-skill", state="new")
        self.sql("update look set last_chosen = ?", when(0))
        for _ in range(5):
            self.world.run()
        self.assertEqual(self.work.collect(self.world, 1)["skill"], SKILL)


# ---- in the skill ----

class ChangeNoteTests(Case):
    BOTH = (chain.ASK, READ)

    def offered(self, **more):
        self.work.collect(self.world, 0)
        return self.work.suggestion(**more)

    def day(self, day, text=None, answers=()):
        """`collect` with the skill as `text`; returns the rows of `change`."""
        if text is not None:
            self.world.skill(SKILL, text)
        self.work.collect(self.world, day, answers=answers)
        return self.rows("select tier, edit, at, old_sha from change order by rowid")

    def test_by_hand(self):
        edit = self.offered(changes=(chain.ASK,))
        self.assertEqual(self.day(1), [])
        noted = [("host", edit, when(2), helpers.sha(TEXT))]
        self.assertEqual(self.day(2, USED_TEXT), noted)
        self.assertEqual(self.day(3, USED_TEXT + "More.\n"), noted)

    def test_the_time_of_the_answer(self):
        edit = self.offered(changes=(chain.ASK,))
        self.assertEqual(self.day(1, USED_TEXT, [(edit, "used", when(0, 30))]),
                         [("host", edit, when(0, 30), helpers.sha(TEXT))])

    def test_a_box_suggestion_too(self):
        edit = self.offered(changes=(chain.ASK,), tier="box")
        self.assertEqual(self.day(1, USED_TEXT), [("box", edit, when(1), helpers.sha(TEXT))])

    def test_the_text_before_is_the_one_of_the_day_before(self):
        edit = self.offered(changes=(chain.ASK,), tries=2)  # not sent back: its base stays the text of day 0
        self.day(1, CHANGED)
        self.assertEqual(self.day(2, CHANGED.replace(ASK, NEW_WORDS)), [("host", edit, when(2), helpers.sha(CHANGED))])

    def test_first_seen_with_the_words_already_there_the_day_before(self):
        edit = self.offered(changes=(chain.ASK,), offered=False)
        self.day(1, USED_TEXT)
        self.sql("update edit set offered_at = ?", when(0))  # as a state from before has it
        self.assertEqual(self.day(2), [("host", edit, when(2), helpers.sha(TEXT))])

    def test_no_row(self):
        cases = [
            ("used it without the words", dict(changes=(chain.ASK,)), None, True),
            ("used it with half of them", dict(changes=self.BOTH), USED_TEXT, True),
            ("half by hand", dict(changes=self.BOTH), USED_TEXT, False),
            ("never shown", dict(changes=(chain.ASK,), state="new"), USED_TEXT, False),
            ("a rule", dict(changes=(chain.ASK,), target="RULES.md"), USED_TEXT, True),
            ("a removal nobody said was taken", dict(changes=(("Ask before you publish.\n", ""),)),
             TEXT.replace(ASK + "\n", ""), False),
            ("a removal not made", dict(changes=(("Ask before you publish.\n", ""),)), None, True),
        ]
        for name, more, text, used in cases:
            with self.subTest(name):
                self.setUp()
                edit = self.offered(**more)
                self.assertEqual(self.day(1, text, [(edit, "used", when(0, 30))] if used else []), [])

    def test_a_removal_that_was_used(self):
        edit = self.offered(changes=((ASK + "\n", ""),))
        removed = TEXT.replace(ASK + "\n", "")
        noted = [("host", edit, when(0, 30), helpers.sha(TEXT))]
        self.assertEqual(self.day(1, removed, [(edit, "used", when(0, 30))]), noted)
        self.assertEqual(self.day(2), noted)
        self.assertEqual(self.day(3, TEXT), [])

    def test_the_row_goes_with_the_words(self):
        edit = self.offered(changes=self.BOTH)
        both = USED_TEXT.replace(*READ)
        self.assertEqual(len(self.day(1, both, [(edit, "used", when(0, 30))])), 1)
        self.assertEqual(self.day(2, USED_TEXT), [])

    def test_a_skill_that_was_not_read_keeps_its_row(self):
        self.offered(changes=(chain.ASK,))
        noted = self.day(1, USED_TEXT)
        self.world.skill(SKILL, read=False)
        self.assertEqual(self.day(2), noted)

    def test_a_row_stays_when_the_old_text_is_no_longer_kept(self):
        self.offered(changes=(chain.ASK,))
        noted = self.day(1, USED_TEXT)
        self.sql("update edit set base_sha = 'gone'")
        self.assertEqual(self.day(2), noted)


# ---- what happened since ----

class SinceTests(Case):
    CHANGED_ON, AGAIN = 118, 125  # 28 December and 4 January

    def setUp(self):
        super().setUp()
        self.work.collect(self.world, 0)

    def changed(self, tier="host", day=CHANGED_ON, **more):
        """A suggestion whose words are in the skill since `day`; returns (its id, its lesson's)."""
        edit = self.work.suggestion(tier=tier, **more)
        self.sql("update edit set state = 'answered', answer = 'used' where id = ? and tier = ?", edit, tier)
        self.sql("insert into change(tier, edit, at, old_sha) values (?, ?, ?, 'old')", tier, edit, when(day))
        return edit, self.rows("select lesson from edit where id = ? and tier = ?", edit, tier)[0][0]

    def runs(self, n, day, tier="host", text_sha="new", covered=1, skill=SKILL):
        for _ in range(n):
            self.seq = getattr(self, "seq", 0) + 1
            self.sql("insert into run(tier, id, skill, start, text_sha, covered) values (?, ?, ?, ?, ?, ?)",
                     tier, "r%d" % self.seq, skill, when(day), text_sha, covered)
        return "r%d" % self.seq

    def again(self, lesson, run, day=AGAIN, said="never ask me", tier="host"):
        line = "%s.m%d" % (run, day)
        self.sql("insert into line(tier, id, run, how, before, text, at) values (?, ?, ?, 'typed', 'Done?', ?, ?)",
                 tier, line, run, said, when(day))
        self.sql("insert into evidence(tier, lesson, line, quote, how, session) values (?, ?, ?, ?, 'typed', 's')",
                 tier, lesson, line, said)

    def md(self, day=130):
        self.work.step(report, {}, day=day)
        return self.work.read("report.md")

    def since(self, day=130):
        md = self.md(day)
        return md.split("## What happened since\n\n")[1].split("\n\n## ")[0].split("\n\nA suggestion is")[0]

    def test_no_run_read(self):
        self.changed()
        self.assertEqual(self.since(), "- release-notes (Host): Ask less.\n\nChanged 28 Dec. No run read since.")

    def test_not_seen_again(self):
        _, lesson = self.changed()
        self.runs(12, 120)
        before = self.runs(3, 117)                   # began before the change
        self.again(lesson, before, day=117)
        unread = self.runs(2, 121, covered=0)        # no look has read these
        self.again(lesson, unread, day=121)
        self.runs(1, 120, tier="box")
        self.runs(1, 120, skill="other")
        self.assertEqual(self.since(), "- release-notes (Host): Ask less.\n\n"
                                       "Changed 28 Dec. 12 runs read since. Not seen again.")

    def test_seen_again_with_the_newest_words(self):
        _, lesson = self.changed()
        self.runs(11, 120)
        run = self.runs(1, self.AGAIN)
        self.again(lesson, run, day=self.AGAIN, said="never ask me")
        self.again(lesson, self.runs(0, 0), day=self.AGAIN - 1, said="an older time")
        self.assertEqual(self.since(), "- release-notes (Host): Ask less.\n\n"
                                       "Changed 28 Dec. 12 runs read since. Seen again on 4 Jan:\n\n"
                                       "- the agent had said: Done?\\\n  typed, 2027-01-04: never ask me")

    def test_runs_of_the_old_text_count_in_neither_number(self):
        _, lesson = self.changed()
        self.runs(1, 120)
        old = self.runs(2, self.AGAIN, text_sha="old")
        self.again(lesson, old)
        self.assertEqual(self.since(), "- release-notes (Host): Ask less.\n\n"
                                       "Changed 28 Dec. 1 run read since. Not seen again.\n\n"
                                       "2 more runs still used the old text.")

    def test_only_runs_of_the_old_text(self):
        self.changed()
        self.runs(1, 120, text_sha="old")
        self.assertTrue(self.since().endswith("Changed 28 Dec. No run read since.\n\n"
                                              "1 more run still used the old text."))

    def test_without_an_old_text_every_run_counts(self):
        self.changed()
        self.sql("update change set old_sha = ''")
        self.runs(2, 120, text_sha="")
        self.assertIn("2 runs read since. Not seen again.", self.since())
        self.assertNotIn("old text", self.since())

    def test_the_host_and_boxes_apart(self):
        _, host = self.changed()
        _, box = self.changed(tier="box", lesson="Say less.")
        self.runs(2, 120)
        run = self.runs(3, self.AGAIN, tier="box")
        self.again(box, run, said="put it last", tier="box")
        since = self.since()
        self.assertIn("- release-notes (Host): Ask less.\n\nChanged 28 Dec. 2 runs read since. Not seen again.", since)
        self.assertIn("- release-notes (boxes): Say less. %s\n\nChanged 28 Dec. 3 runs read since. Seen again on "
                      "4 Jan:\n\n- the agent had said: Done?\\\n  typed, 2027-01-04: put it last" % sk_text.BOX_ONLY,
                      since)

    def test_what_a_person_wrote_is_only_text(self):
        _, lesson = self.changed(lesson="# <b> [x](y)")
        self.again(lesson, self.runs(1, self.AGAIN), said="<img src=x> [a](http://192.0.2.1)")
        since = self.since()
        self.assertIn("\\<img src=x\\> \\[a\\]\\(http\\://192.0.2.1\\)", since)
        self.assertIn("\\# \\<b\\> \\[x\\]\\(y\\)", since)

    def test_the_last_90_days_of_the_picked_skills(self):
        self.changed()
        self.assertIn("## What happened since", self.md(self.CHANGED_ON + 89))
        self.assertNotIn("## What happened since", self.md(self.CHANGED_ON + 91))
        self.sql("update skill set picked = 0")
        self.assertNotIn("## What happened since", self.md())

    def test_nothing_changed_no_section(self):
        self.work.suggestion()
        self.assertNotIn("What happened since", self.md())

    def test_it_stands_right_after_the_suggestions(self):
        self.changed()
        self.work.suggestion(changes=((ASK, "Publish."),), lesson="Open.")
        self.work.suggestion(state="new", changes=(READ,), lesson="Untried.")
        headings = [x for x in self.md().splitlines() if x.startswith("## ")]
        self.assertEqual(headings, ["## Suggestions", "## What happened since", "## Not tested yet"])


class SinceOverTheDaysTests(Case):
    def test_from_use_this_to_seen_again(self):
        c = self.chain().day(0)
        edit = c.edit()["id"]
        c.world.skill(SKILL, USED_TEXT)
        c.day(1, answers=[(edit, "used", when(0, 30))])
        self.assertIn("Changed 1 Sep. No run read since.", c.md())
        for i in range(5):
            text = chain.CORRECTION + " Again." if i == 0 else "%s %d" % (chain.APPROVAL, i)
            c.world.run(day=8, messages=[message(text, at=when(8, i))])
        self.agents.changes = [("Read the changes.", "Publish without asking. Read the changes.")]
        c.day(8, answers=[(edit, "used", when(0, 30))])
        self.assertIn("read", c.ran())
        self.assertIn("Changed 1 Sep. 5 runs read since. Seen again on 9 Sep:\n\n- the agent had said: Done?\\\n"
                      "  typed, 2026-09-09: never ask me", c.md())


# ---- a state from slice 1 ----

class OldStateTests(Case):
    def test_it_opens(self):
        path = os.path.join("state", "state.db")
        os.remove(path)
        conn = sqlite3.connect(path)
        with open(os.path.join(helpers.HERE, "state_slice1.sql"), encoding="utf-8") as f:
            conn.executescript(f.read())
        put = conn.execute
        put("insert into skill(name, sha, whose, picked) values (?, ?, 'project', 1)", (SKILL, helpers.sha(TEXT)))
        put("insert into text(sha, skill, first_seen, body) values (?, ?, ?, ?)",
            (helpers.sha(TEXT), SKILL, when(0), TEXT))
        put("insert into look(skill, tier) values (?, 'host')", (SKILL,))
        for n, (change, state, answer) in enumerate(((chain.ASK, "answered", "used"), (READ, "offered", ""))):
            put("insert into lesson(tier, id, skill, lesson, expected, first_seen) values ('host', ?, ?, ?, 'E.', ?)",
                ("l%d" % n, SKILL, "Lesson %d." % n, when(0)))
            put("insert into edit(tier, id, lesson, changes_json, base_sha, state, answer, answered_at, offered_at) "
                "values ('host', ?, ?, ?, ?, ?, ?, ?, ?)",
                ("e%d" % n, "l%d" % n, json.dumps([{"old": change[0], "new": change[1]}]), helpers.sha(TEXT), state,
                 answer, when(0, 30) if answer else "", when(0)))
        conn.commit()
        conn.close()
        self.world.skill(SKILL, USED_TEXT)
        self.work.collect(self.world, 1)  # with no migration before it: the version of the app is the same
        self.work.step(report, {}, day=1)
        (found,) = json.loads(self.work.read("report.json"))["findings"]
        # Whose the skill was when this one was offered is not known, and the text is another one.
        self.assertEqual((found["id"], "apply" in found["edit"]), ("e1", False))
        self.assertIn("## What happened since\n\n- release-notes (Host): Lesson 0.\n\nChanged 1 Sep. No run read since.",
                      self.work.read("report.md"))
        self.world.skill(SKILL, TEXT)  # the very text it was tried on
        self.work.collect(self.world, 2)
        self.work.step(report, {}, day=2)
        (found,) = json.loads(self.work.read("report.json"))["findings"]
        self.assertEqual(found["edit"]["apply"], {"skill": SKILL, "whose": "project", "base": helpers.file_sha(TEXT)})


if __name__ == "__main__":
    unittest.main()
