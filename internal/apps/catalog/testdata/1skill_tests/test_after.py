"""What comes after a suggestion: which ones get CuliBox's button (`apply`), one that was undone, one tried again because
the skill changed, and what happened since a change. All data is made up."""
import json
import os
import sqlite3
import unittest
from unittest import mock

import helpers
from helpers import SKILL, World, message, when
import chain
from chain import Agents, Chain, Stopped
import collect
import report
import sk_db
import sk_list
import sk_rules
import sk_text

ASK, NEW_WORDS = chain.ASK
TEXT = chain.TEXT
USED_TEXT = TEXT.replace(ASK, NEW_WORDS)
CHANGED = TEXT + "Say when it is done.\n"
READ = ("Read the changes.", "Read every change.")
UNSCORED = ["yes", "yes", "yes", None, None]
CHANGED_SINCE = "The skill has changed since this was tested."
LEFT_OUT = "Some of what was said since then was left out or could not be read."
MISSED = "A look since then may have missed this lesson."
CAME_IN = "A note about it came in after this change was noted, and may be about the new text:"


def since_part(md):
    """The section "What happened since" of a report.md, "" for none."""
    if "## What happened since\n\n" not in md:
        return ""
    return md.split("## What happened since\n\n")[1].split("\n\n## ")[0].split("\n\nA suggestion is")[0]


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


class BoxLineTests(Case):
    """The line about a box stands beside a suggestion when a box may write its skill or a rules file on the day it is
    shown, whatever it was on the day the suggestion was made."""

    def shown(self, c, day):
        """(the finding's warn, "" for none; whether it has the button) after the run of that day."""
        c.day(day)
        (found,) = c.findings()
        warn = found["edit"].get("warn", "")
        self.assertEqual(sk_text.BOX_TEXT in c.md(), bool(warn))
        return warn, "apply" in found["edit"]

    def test_the_same_text(self):
        c = self.chain().day(0)
        c.world.skill(SKILL, TEXT, box_may_write=True)
        self.assertEqual(self.shown(c, 1), (sk_text.BOX_TEXT, True))

    def test_another_header_and_the_same_body(self):
        c = self.chain().day(0)
        c.world.skill(SKILL, TEXT.replace("Writes the notes", "Writes all notes"), box_may_write=True)
        self.assertEqual(self.shown(c, 1), (sk_text.BOX_TEXT, True))

    def test_another_body_with_the_tries_used_up(self):
        c = self.chain().day(0)
        self.sql("update edit set tries = 2")
        c.world.skill(SKILL, CHANGED, box_may_write=True)
        self.assertEqual(self.shown(c, 1), (sk_text.BOX_TEXT, True))
        self.assertEqual(c.ran(), [])

    def test_a_rules_file_a_box_may_write_that_came_since(self):
        c = self.chain().day(0)
        c.world.rule("ONE.md", "# Rules\n", box_may_write=True)
        self.assertEqual(self.shown(c, 1), (sk_text.BOX_TEXT, True))

    def test_nothing_changed(self):
        c = self.chain().day(0)
        self.assertEqual(self.shown(c, 1), ("", True))

    def test_the_line_stays_when_the_box_may_write_no_more(self):
        c = self.chain().day(0)
        c.world.skill(SKILL, TEXT, box_may_write=True)
        c.day(1)
        c.world.skill(SKILL, TEXT)
        self.assertEqual(self.shown(c, 2), (sk_text.BOX_TEXT, True))

    def test_a_skill_that_is_not_picked_shows_nothing_and_is_not_marked(self):
        self.work.collect(self.world, 0)
        edit = self.work.suggestion()
        del self.world.skills[SKILL]
        self.world.rule("ONE.md", "# Rules\n", box_may_write=True)
        self.work.collect(self.world, 1)
        self.work.step(report, {}, day=1)
        self.assertEqual(self.rows("select box_text from edit where id = ?", edit), [(0,)])

    def test_the_rows_of_what_is_not_offered(self):
        for state in ("new", "worse", "no_effect"):
            with self.subTest(state):
                self.setUp()
                self.work.collect(self.world, 0)
                self.work.suggestion(state=state)
                self.world.skill(SKILL, TEXT, box_may_write=True)
                self.work.collect(self.world, 1)
                self.work.step(report, {}, day=1)
                (row,) = [x for x in self.work.read("report.md").splitlines() if x.startswith("- release-notes (Host): ")]
                self.assertIn(sk_text.BOX_TEXT, row)

    def test_the_rows_of_what_happened_since(self):
        c = self.chain().day(0)
        edit = c.edit()["id"]
        c.world.skill(SKILL, USED_TEXT, box_may_write=True)
        c.day(1, answers=[(edit, "used", when(0, 30))])
        self.assertIn("- release-notes (Host): Publish without asking. %s\n\nChanged" % sk_text.BOX_TEXT, c.md())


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

    def sent_back(self):
        """Offered on day 0, and the skill has another body from day 1 on."""
        c = self.chain().day(0)
        c.world.skill(SKILL, CHANGED)
        return c

    def test_sent_back_and_never_scored_is_offered_again(self):
        for name, spoil in (("too few scores", lambda: self.agents.scores.update(after=UNSCORED)),
                            ("no situations", lambda: setattr(self.agents, "scenes",
                                                              lambda files: {"lessons": [], "normal": []}))):
            with self.subTest(name):
                self.setUp()
                self.agents = Agents()
                c = self.sent_back()
                tested = c.findings()[0]["edit"]["lines"]
                spoil()
                c.day(1)
                self.assertEqual((c.edit()["state"], c.edit()["tries"]), ("new", 2))
                c.day(2)
                self.assertEqual((c.edit()["state"], c.edit()["tries"], c.edit()["base_sha"]),
                                 ("offered", 3, helpers.sha(TEXT)))
                (found,) = c.findings()
                self.assertEqual((found["edit"]["lines"], found["edit"]["apply"]["base"]),
                                 (tested[:2] + [CHANGED_SINCE] + tested[2:], helpers.file_sha(CHANGED)))
                self.assertIn("- " + CHANGED_SINCE, c.md())
                self.assertNotIn("set aside", c.md())
                self.assertEqual(c.day(3).ran(), [])

    def test_a_tested_text_that_is_todays_has_no_line_about_it(self):
        c = self.chain().day(0)
        self.assertNotIn(CHANGED_SINCE, c.findings()[0]["edit"]["lines"])
        c.world.skill(SKILL, CHANGED, read=False)  # not read is not changed
        c.day(1)
        self.assertNotIn(CHANGED_SINCE, c.findings()[0]["edit"]["lines"])

    def test_sent_back_and_grown_too_long_to_try_is_offered_again(self):
        long = "Publish at once ZZEDIT " + "z" * 600 + "."
        self.agents.changes = [(ASK, long)]
        c = self.chain().day(0)
        tested = c.findings()[0]["edit"]["lines"]
        c.world.skill(SKILL, CHANGED + "a" * (sk_list.skill_room() - len(CHANGED) - 100) + "\n")
        c.day(1)
        self.assertEqual((c.edit()["state"], c.edit()["tries"], c.edit()["base_sha"]),
                         ("offered", 3, helpers.sha(TEXT)))
        (found,) = c.findings()
        self.assertEqual(found["edit"]["lines"], tested[:2] + [CHANGED_SINCE] + tested[2:])
        self.assertNotIn("too long to be tried", c.md())
        for day in (2, 3):  # and it is not sent back again for the same text
            self.assertEqual(c.day(day).ran(), [])
            self.assertEqual(c.edit()["state"], "offered")

    def test_one_offered_before_its_text_was_kept_is_offered_again_too(self):
        c = self.sent_back()
        self.sql("delete from meta where key like 'offered %'")  # as a state from before has it
        self.agents.scores["after"] = UNSCORED
        for day in (1, 2):
            c.day(day)
        self.assertEqual((c.edit()["state"], c.edit()["base_sha"]), ("offered", helpers.sha(TEXT)))

    def test_a_retry_that_was_scored_goes_its_usual_way(self):
        for after, state in ((["no"] * 5, "no_effect"), (["yes", "yes", "yes", "no", "no"], "worse")):
            with self.subTest(state):
                self.setUp()
                self.agents = Agents()
                c = self.sent_back()
                self.agents.scores = {"before": ["yes"] * 5 if state == "worse" else ["no"] * 5, "after": after}
                c.day(1)
                self.assertEqual(c.edit()["state"], state)

    def test_rewritten_words_never_scored_are_not_offered(self):
        c = self.sent_back()
        self.agents.scores = {"before": ["no"] * 5, "after": ["no"] * 5}
        c.day(1)
        self.agents.changes = [(ASK, "Publish now ZZEDIT.")]
        self.agents.scores["after"] = UNSCORED
        for day in (2, 3, 4):
            c.day(day)
        self.assertEqual((c.edit()["state"], c.edit()["tries"], c.findings()), ("folded", 3, []))

    def test_undoing_the_suggestion_it_was_written_on_is_no_change(self):
        for name, undone, state in (("undone", True, ("offered", 0)), ("taken out by hand", False, ("new", 1))):
            with self.subTest(name):
                self.setUp()
                first = self.offered(changes=(chain.ASK,))
                self.world.skill(SKILL, USED_TEXT)
                self.work.collect(self.world, 1, answers=[(first, "used", when(0, 30))])
                second = self.work.suggestion(changes=(READ,), lesson="Read all.", day=1)
                self.world.skill(SKILL, TEXT)
                self.work.collect(self.world, 2, answers=[(first, "later", when(1, 30))] if undone else [])
                self.assertEqual(self.rows("select state, tries from edit where id = ?", second), [state])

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

    def test_the_flag_goes_with_its_suggestion(self):
        self.work.collect(self.world, 0)
        self.work.suggestion()
        self.sql("update look set unfinished = 9, last_chosen = ?", when(0))  # not taken for a week
        flags = "select key from meta where key like 'changed %'"
        self.world.skill(SKILL, CHANGED)
        self.work.collect(self.world, 1)
        self.assertEqual(self.rows(flags), [("changed host release-notes",)])
        self.world.skill(SKILL, TEXT.replace(ASK, "Wait."))  # closed: its words are gone
        self.work.collect(self.world, 2)
        self.assertEqual(self.rows(flags), [])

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

    def test_the_text_before_is_one_that_lacked_the_words(self):
        edit = self.offered(changes=(chain.ASK,))
        self.day(1, USED_TEXT)
        self.sql("delete from change")  # as a state from before has it
        more = USED_TEXT + "More.\n"
        self.assertEqual(self.day(2, more, [(edit, "used", when(0, 30))]),
                         [("host", edit, when(0, 30), helpers.sha(TEXT))])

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
        for sha, body in (("old", TEXT), ("new", TEXT.replace(ASK, "Publish."))):
            self.sql("insert into text(sha, skill, first_seen, body) values (?, ?, ?, ?)", sha, SKILL, when(0), body)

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

    def again(self, lesson, run, day=AGAIN, said="never ask me", tier="host", covered=1):
        line = "%s.m%d" % (run, day)
        self.sql("insert into line(tier, id, run, how, before, text, at, covered) "
                 "values (?, ?, ?, 'typed', 'Done?', ?, ?, ?)", tier, line, run, said, when(day), covered)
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
        before = self.runs(3, 117, text_sha="old")   # began before the change
        self.again(lesson, before, day=117)
        self.runs(2, 121, covered=0)                 # no look has read these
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

    def test_a_run_whose_text_is_not_known_is_in_no_count_of_runs_since(self):
        _, lesson = self.changed()
        self.runs(1, 120, text_sha="")
        unknown = self.runs(1, self.AGAIN, text_sha="never-today")
        self.assertEqual(self.since(), "- release-notes (Host): Ask less.\n\nChanged 28 Dec. No run read since.\n\n"
                                       "2 other runs used a text that is not known.")
        # A correction in one of them is no "seen again", and no run with the new words says it was not.
        self.again(lesson, unknown)
        self.runs(3, 120)
        self.assertEqual(self.since(), "- release-notes (Host): Ask less.\n\nChanged 28 Dec. 3 runs read since."
                                       "\n\n2 other runs used a text that is not known.")

    def test_the_text_before_is_old_also_when_it_is_no_longer_kept(self):
        self.changed()
        self.sql("update text set body = '' where sha = 'old'")
        self.runs(1, 120, text_sha="old")
        self.assertIn("1 more run still used the old text.", self.since())

    def test_words_said_before_the_change_are_not_seen_again(self):
        _, lesson = self.changed()
        run = self.runs(1, 120)
        self.again(lesson, run, day=117)  # its time says it was said before
        self.assertEqual(self.since(), "- release-notes (Host): Ask less.\n\nChanged 28 Dec. 1 run read since.")

    def test_a_run_of_which_not_all_reached_the_app_says_nothing_was_not_seen(self):
        for column in ("left_out", "unread"):
            with self.subTest(column):
                self.setUp()
                self.changed()
                self.runs(2, 120)
                self.sql("update run set %s = 1" % column)
                self.runs(1, 120)
                self.assertEqual(self.since(), "- release-notes (Host): Ask less.\n\nChanged 28 Dec. 3 runs read since."
                                               "\n\n" + LEFT_OUT)

    def test_words_of_a_run_that_began_before_are_quoted_as_that(self):
        _, lesson = self.changed()
        self.runs(2, 120)
        self.again(lesson, self.runs(1, 117), day=121)
        self.assertEqual(self.since(), "- release-notes (Host): Ask less.\n\nChanged 28 Dec. 2 runs read since.\n\n"
                                       "Seen again on 31 Dec, in a run with the new text that began before this change "
                                       "was noted:\n\n- the agent had said: Done?\\\n  typed, 2026-12-31: never ask me")

    def test_what_was_said_before_the_suggestion_was_offered_is_not_again(self):
        _, lesson = self.changed()
        self.runs(2, 120)
        self.again(lesson, self.runs(1, 0), day=0)
        self.runs(1, 117)
        self.sql("update run set session = 's-note' where start = ?", when(117))
        self.sql("insert into note(tier, id, name, sha, skill, session, text, first_seen) "
                 "values ('host', 'n', 'n', 'x', ?, 's-note', 'It asked.', ?)", SKILL, when(0))
        self.sql("insert into evidence(tier, lesson, note, quote, how, session) "
                 "values ('host', ?, 'n', '', 'note', 's-note')", lesson)
        self.assertEqual(self.since(), "- release-notes (Host): Ask less.\n\nChanged 28 Dec. 2 runs read since. "
                                       "Not seen again.")
        # Said after the change, by a session that began before the suggestion was offered: nothing quoted or claimed.
        self.again(lesson, self.runs(1, 0), day=121)
        self.assertNotIn("Seen again", self.since())
        self.assertNotIn("Not seen again.", self.since())

    def test_one_quote_the_one_since_the_change_first(self):
        _, lesson = self.changed()
        self.runs(2, 120)
        self.again(lesson, self.runs(1, 117), day=117, said="early words")
        self.again(lesson, self.runs(1, 120), day=121, said="later words")
        since = self.since()
        self.assertIn("Seen again on 31 Dec:", since)
        self.assertNotIn("early words", since)

    def test_left_out_before_the_change_or_with_nothing_to_claim(self):
        _, lesson = self.changed()
        sk = "- release-notes (Host): Ask less.\n\nChanged 28 Dec. "
        self.sql("insert into meta(key, value) values ('missed host ' || ?, ?)", lesson, when(130))
        self.assertEqual(self.since(), sk + "No run read since.")
        self.runs(1, 120)
        self.sql("update meta set value = ? where key like 'missed %'", when(100))
        self.assertEqual(self.since(), sk + "1 run read since. Not seen again.")

    def note(self, lesson, first_seen, session):
        ident = "n%d-%s" % (first_seen, session)
        self.sql("insert into note(tier, id, name, sha, skill, session, text, first_seen) "
                 "values ('host', ?, ?, 'x', ?, ?, 'It asked again.', ?)", ident, ident, SKILL, session, when(first_seen))
        self.sql("insert into evidence(tier, lesson, note, quote, how, session) values ('host', ?, ?, '', 'note', ?)",
                 lesson, ident, session)

    def test_what_a_saved_note_says(self):
        seen = "- release-notes (Host): Ask less.\n\nChanged 28 Dec. 1 run read since."
        nothing = seen + " Not seen again."
        came = seen + "\n\n" + CAME_IN + "\n\n```\nIt asked again.\n```"
        noted = seen + "\n\nA note was saved about it again in a session of 30 Dec:\n\n```\nIt asked again.\n```"
        for name, first_seen, text_sha, said in (
                ("saved before the change", 110, "new", nothing), ("of a run with the words", 122, "new", noted),
                ("of a run with the old text", 122, "old", nothing + "\n\n1 more run still used the old text."),
                ("of a run with a text not known", 122, "", came + "\n\n1 other run used a text that is not known."),
                ("of a session with no run", 122, None, came),
                ("of a session that had the words only after", 122, "both", came),
                ("from before, of a session from before the offer", 100, "offered", nothing)):
            with self.subTest(name):
                self.setUp()
                _, lesson = self.changed()
                self.runs(1, 119 if text_sha in ("old", "") else 120)
                if text_sha == "offered":
                    self.runs(1, 0)
                    self.sql("update run set session = 's-note' where start = ?", when(0))
                elif text_sha == "both":
                    for ident, sha, day in (("first", "old", 117), ("then", "new", 120)):
                        self.sql("insert into run(tier, id, skill, session, start, text_sha) "
                                 "values ('host', ?, ?, 's-note', ?, ?)", ident, SKILL, when(day), sha)
                elif text_sha in ("old", ""):
                    self.sql("update run set start = ?", when(117))
                    self.runs(1, 119)
                    self.sql("insert into run(tier, id, skill, session, start, text_sha, covered) "
                             "values ('host', 'noted', ?, 's-note', ?, ?, 1)", SKILL, when(120), text_sha)
                elif text_sha:
                    self.sql("update run set session = 's-note'")
                self.note(lesson, first_seen, "s-note")
                self.assertEqual(self.since(), said)

    def test_a_box_note_of_a_session_on_the_host(self):
        _, lesson = self.changed(tier="box")
        self.sql("insert into run(tier, id, skill, session, start, text_sha) values ('host', 'h', ?, 's-note', ?, 'new')",
                 SKILL, when(120))
        self.sql("insert into note(tier, id, name, sha, skill, session, text, first_seen) "
                 "values ('box', 'n', 'n', 'x', ?, 's-note', 'It asked again.', ?)", SKILL, when(122))
        self.sql("insert into evidence(tier, lesson, note, quote, how, session) "
                 "values ('box', ?, 'n', '', 'note', 's-note')", lesson)
        self.assertIn("A note was saved about it again in a session of 30 Dec:", self.since())

    def test_words_no_ended_look_has_read_are_not_quoted_and_nothing_says_they_were_not_seen(self):
        _, lesson = self.changed()
        self.runs(2, 120)
        self.again(lesson, self.runs(1, 121, covered=0), day=121, covered=0)
        self.assertEqual(self.since(), "- release-notes (Host): Ask less.\n\nChanged 28 Dec. 2 runs read since.")

    def test_the_days_are_said_to_be_utc(self):
        self.changed()
        self.assertEqual(self.md().count("Days are in UTC."), 1)
        self.assertTrue(self.md().endswith("\n\nDays are in UTC.\n"))

    def test_the_host_and_boxes_apart(self):
        _, host = self.changed()
        _, box = self.changed(tier="box", lesson="Say less.")
        self.runs(2, 120)
        run = self.runs(3, self.AGAIN, tier="box")
        self.again(box, run, said="put it last", tier="box")
        since = self.since()
        self.assertIn("- release-notes (Host): Ask less.\n\nChanged 28 Dec. 2 runs read since. Not seen again.\n\n"
                      "3 runs in boxes used the new text. What was said there is not compared.", since)
        self.assertIn("- release-notes (boxes): Say less. %s\n\nChanged 28 Dec. 3 runs read since. Seen again on "
                      "4 Jan:\n\n- the agent had said: Done?\\\n  typed, 2027-01-04: put it last\n\n"
                      "2 runs on the Host used the new text. What was said there is not compared." % sk_text.BOX_ONLY,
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


class DaysCase(Case):
    """The suggestion of day 0 is in the skill and answered "used" on day 1: "Changed 1 Sep"."""

    def used(self, world=None, tier="host"):
        c = self.chain(world).day(0)
        self.edit = c.edit()["id"]
        c.world.skill(SKILL, USED_TEXT)
        c.day(1, answers=[(self.edit, "used", when(0, 30))])
        self.head = "- release-notes (%s): Publish without asking.%s" % (
            sk_db.SIDES[tier], "" if tier == "host" else " " + sk_text.BOX_ONLY)
        return c

    def runs(self, c, day, n=5, tier="host", correction=False, **more):
        for i in range(n):
            said = chain.CORRECTION + " Again." if correction and i == 0 else "%s %d/%d" % (chain.APPROVAL, day, i)
            c.world.run(day=day, tier=tier, messages=[message(said, at=when(day, i + 1))], **more)

    def assert_since(self, c, *parts):
        self.assertEqual(since_part(c.md()), "\n\n".join((self.head,) + parts))


class SinceTextTests(DaysCase):
    def test_runs_on_any_text_without_the_words_are_on_the_old_one(self):
        c = self.used()
        second = self.work.suggestion(changes=(READ,), lesson="Read all.", day=1)
        both = USED_TEXT.replace(*READ)
        c.world.skill(SKILL, both)
        answers = [(self.edit, "used", when(0, 30)), (second, "used", when(2, 30))]
        c.day(3, answers=answers)
        self.runs(c, 8, 3, text_sha=helpers.sha(TEXT))
        self.runs(c, 8, 2)
        self.runs(c, 8, 1, text_sha="")
        self.runs(c, 8, 1, text_sha="never-today")
        c.day(8, answers=answers)
        counts = ("3 more runs still used the old text.", "2 other runs used a text that is not known.")
        self.assertEqual(since_part(c.md()), "\n\n".join(
            ("- release-notes (Host): Read all.", "Changed 3 Sep. 2 runs read since. Not seen again.") + counts +
            ("- release-notes (Host): Publish without asking.", "Changed 1 Sep. 2 runs read since. Not seen again.")
            + counts))


class SinceDateTests(DaysCase):
    def test_words_taken_out_and_put_back_are_changed_from_then(self):
        c = self.used()
        c.world.skill(SKILL, TEXT)
        c.day(3)
        c.world.skill(SKILL, USED_TEXT)
        c.day(10)
        self.assert_since(c, "Changed 11 Sep. No run read since.")

    def test_used_it_pressed_days_before_the_words_are_there(self):
        c = self.chain().day(0)
        edit = c.edit()["id"]
        answers = [(edit, "used", when(0, 30))]
        c.day(1, answers=answers)
        c.day(4, answers=answers)
        c.world.skill(SKILL, USED_TEXT)
        c.day(5, answers=answers)
        self.assertIn("Changed 6 Sep. No run read since.", c.md())


class SinceSeenTests(DaysCase):
    NOTE = "It asked before publishing again."

    def note_read(self):
        """`read` answers that the saved note is this lesson once more."""
        usual = Agents().read

        def read(files):
            out = usual(files)
            out["lessons"] = [{"id": "L", "known": "", "lesson": self.agents.lesson, "expected": "E.", "evidence": [],
                               "notes": [self.work.note_id(self.NOTE)]}]
            return out

        self.agents.read = read

    def test_a_saved_note_of_a_session_since(self):
        c = self.used()
        self.runs(c, 8, 4)
        self.runs(c, 8, 1, session="s-again")
        c.world.note(self.NOTE, "s-again")
        self.note_read()
        c.day(8)
        self.assert_since(c, "Changed 1 Sep. 5 runs read since.",
                          "A note was saved about it again in a session of 9 Sep:", "```\n%s\n```" % self.NOTE)

    def test_a_new_note_of_a_session_that_began_before(self):
        c = self.used()
        self.runs(c, 8)
        c.world.note(self.NOTE, "session-1")
        self.note_read()
        c.day(8)
        self.assert_since(c, "Changed 1 Sep. 5 runs read since.", CAME_IN, "```\n%s\n```" % self.NOTE)

    def test_a_correction_read_in_a_run_that_did_not_fit_whole(self):
        c = self.used()
        big = [message("y" * 39000 + str(i), at=when(8, 2 + i)) for i in range(7)]
        c.world.run(day=8, messages=[message(chain.CORRECTION + " Again.", at=when(8, 1))] + big)
        self.runs(c, 9, 4)
        c.day(10)
        self.assertEqual(self.rows("select covered from run order by rowid desc limit 5")[-1], (0,))
        self.assert_since(c, "Changed 1 Sep. 4 runs read since. Seen again on 9 Sep:",
                          "- the agent had said: Done?\\\n  typed, 2026-09-09: never ask me")

    def test_a_quote_stays_when_newer_messages_pass_the_cap(self):
        with mock.patch.object(sk_rules, "MAX_LINES", 8):
            c = self.used()
            self.runs(c, 8, correction=True)
            c.day(8)
            self.assertIn("Seen again on 9 Sep:", since_part(c.md()))
            self.runs(c, 9, 12)
            c.day(9)
            self.assert_since(c, "Changed 1 Sep. Seen again on 9 Sep:",
                              "- the agent had said: Done?\\\n  typed, 2026-09-09: never ask me",
                              "Some messages since then are no longer kept.")

    def test_messages_dropped_after_a_look_read_them_are_no_loss(self):
        with mock.patch.object(sk_rules, "MAX_LINES", 8):
            c = self.used()
            self.runs(c, 8)
            c.day(8)
            self.runs(c, 16, 6)
            c.day(16)
            # The newest 8, and the one the suggestion was made from.
            self.assertEqual(self.rows("select count(*) from line"), [(9,)])
            self.assert_since(c, "Changed 1 Sep. 11 runs read since. Not seen again.")

    def test_a_run_that_goes_on_after_a_look_is_not_read_until_the_next_one(self):
        c = self.used()
        self.runs(c, 8)
        c.day(8)
        self.assert_since(c, "Changed 1 Sep. 5 runs read since. Not seen again.")
        c.world.runs[-1]["messages"].append(message(chain.CORRECTION + " Again.", at=when(9, 1)))
        c.day(9)
        self.assert_since(c, "Changed 1 Sep. 4 runs read since. Not seen again.")
        # With that run it takes 4 new ones, not 5, to be due again.
        self.runs(c, 16, 4)
        c.day(16)
        self.assert_since(c, "Changed 1 Sep. 9 runs read since. Seen again on 10 Sep:",
                          "- the agent had said: Done?\\\n  typed, 2026-09-10: never ask me")

    def test_a_run_with_nothing_new_stays_read(self):
        c = self.used()
        self.runs(c, 8)
        c.day(8)
        c.day(9)
        self.assertEqual(self.rows("select count(*) from run where covered = 0"), [(0,)])

    def test_messages_dropped_after_a_look_open_no_run_again(self):
        # The record still holds them, so every collect stores them and drops them again.
        with mock.patch.object(sk_rules, "MAX_LINES", 8):
            c = self.used()
            self.runs(c, 8)
            c.day(9)
            self.runs(c, 16, 6)
            c.day(17)
            for day in (18, 24, 31):
                c.day(day)
                self.assertEqual(self.rows("select count(*) from run where covered = 0"), [(0,)])
                self.assert_since(c, "Changed 1 Sep. 11 runs read since. Not seen again.")

    def test_messages_dropped_unread_say_nothing_was_not_seen(self):
        with mock.patch.object(sk_rules, "MAX_LINES", 8):
            c = self.used()
            self.runs(c, 2, 10, correction=True)
            self.runs(c, 3, 5)
            c.day(8)
            self.assert_since(c, "Changed 1 Sep. 5 runs read since.", "Some messages since then are no longer kept.")


class SinceEarlyTests(DaysCase):
    """The words are pasted on day 1 and said again the same day; the collect of day 2 notes the change."""
    NOTE = SinceSeenTests.NOTE
    note_read = SinceSeenTests.note_read

    def pasted(self, used, correction=True):
        c = self.chain().day(0)
        edit = c.edit()["id"]
        c.world.skill(SKILL, USED_TEXT)
        self.runs(c, 1, 1, correction=correction, session="s-new")
        self.answers = [(edit, "used", when(2))] if used else []
        c.day(2, answers=self.answers)
        self.head = "- release-notes (Host): Publish without asking."
        return c

    def test_the_same_correction_in_a_run_with_the_new_words_before_the_change_was_noted(self):
        for name, used in (("by hand", False), ("used it a day after the paste", True)):
            with self.subTest(name):
                self.setUp()
                c = self.pasted(used)
                self.runs(c, 8)
                c.day(8, answers=self.answers)
                self.assert_since(
                    c, "Changed 3 Sep. 5 runs read since.",
                    "Seen again on 2 Sep, in a run with the new text that began before this change was noted:",
                    "- the agent had said: Done?\\\n  typed, 2026-09-02: never ask me")

    def test_a_note_of_a_session_with_the_new_words_before_the_change_was_noted(self):
        c = self.chain().day(0)
        c.world.skill(SKILL, USED_TEXT)
        self.runs(c, 1, 1, session="s-new")
        c.world.note(self.NOTE, "s-new")
        self.note_read()
        c.day(2)
        self.runs(c, 8)
        c.day(8)
        self.head = "- release-notes (Host): Publish without asking."
        self.assert_since(c, "Changed 3 Sep. 5 runs read since.",
                          "A note was saved about it again in a session of 2 Sep that had the new text, before this "
                          "change was noted:", "```\n%s\n```" % self.NOTE)


    def test_a_note_first_seen_after_it_was_noted_is_not_said_to_be_from_before(self):
        c = self.pasted(False, correction=False)
        c.world.note(self.NOTE, "s-new")
        self.note_read()
        self.runs(c, 8)
        c.day(8)
        self.assert_since(c, "Changed 3 Sep. 5 runs read since.",
                          "A note was saved about it again in a session of 2 Sep that had the new text:",
                          "```\n%s\n```" % self.NOTE)


class SinceMissedTests(DaysCase):
    """`read` can tie a correction to a lesson only when it is given the lesson."""

    def ties_what_it_is_given(self, spoil=lambda lesson: None):
        usual = Agents().read

        def read(files):
            out = usual(files)
            given = [x["id"] for x in json.loads(files["collect"]["known.json"])["lessons"]
                     if x["lesson"] == self.agents.lesson]
            for lesson in out["lessons"]:
                if given:
                    lesson["known"] = given[0]
                    spoil(lesson)
                else:
                    lesson["lesson"] = "Say it again."
            return out

        self.agents.read = read

    def fill(self, n=400, changed=False):
        """Newer lessons than the suggestion's, too many for known.json; changed gives each a change of its own."""
        for i in range(n):
            ident = "lfill%d" % i
            self.sql("insert into lesson(tier, id, skill, lesson, expected, first_seen) values ('host', ?, ?, ?, ?, ?)",
                     ident, SKILL, "Fill %d %s." % (i, "a" * 200), "E.", when(1, 1))
            if changed:
                self.sql("insert into edit(tier, id, lesson, changes_json, base_sha, state) "
                         "values ('host', ?, ?, '[]', '', 'answered')", "efill%d" % i, ident)
                self.sql("insert into change(tier, edit, at, old_sha) values ('host', ?, ?, '')", "efill%d" % i, when(0))

    def mine(self, c):
        """The block of the suggestion of day 0 alone."""
        return since_part(c.md()).split("\n\n- release-notes")[0]

    def test_a_lesson_with_a_change_is_given_first(self):
        c = self.used()
        self.ties_what_it_is_given()
        self.fill()
        self.runs(c, 8, correction=True)
        c.day(8)
        self.assert_since(c, "Changed 1 Sep. 5 runs read since. Seen again on 9 Sep:",
                          "- the agent had said: Done?\\\n  typed, 2026-09-09: never ask me")

    def test_a_change_the_report_no_longer_shows_has_no_first_place(self):
        c = self.used()
        self.fill(changed=True)  # changes of day 0
        self.sql("insert into lesson(tier, id, skill, lesson, expected, first_seen) "
                 "values ('host', 'lnew', ?, 'A new one.', 'E.', ?)", SKILL, when(99))
        given = []

        def read(files):
            given.extend(x["id"] for x in json.loads(files["collect"]["known.json"])["lessons"])
            return Agents().read(files)

        self.agents.read = read
        self.runs(c, 100)
        c.day(100)
        self.assertEqual(given[0], "lnew")

    def test_a_lesson_that_was_left_out_of_any_look_says_nothing_was_not_seen(self):
        c = self.used()
        self.ties_what_it_is_given()
        self.fill(changed=True)
        self.runs(c, 8, correction=True)
        c.day(8)
        said = "\n\n".join((self.head, "Changed 1 Sep. 5 runs read since.", MISSED))
        self.assertEqual(self.mine(c), said)
        for table in ("change", "edit"):
            self.sql("delete from %s where %s like 'efill%%'" % (table, "edit" if table == "change" else "id"))
        self.sql("delete from lesson where id like 'lfill%'")
        self.runs(c, 16)
        c.day(16)  # given this time, and still not said
        self.assertEqual(self.mine(c), "\n\n".join((self.head, "Changed 1 Sep. 10 runs read since.", MISSED)))

    def test_a_change_older_than_the_record_of_what_was_left_out(self):
        for name, many, said in (("lessons that all fit", 0, ["Changed 1 Sep. 5 runs read since. Not seen again."]),
                                 ("more than fit", 400, ["Changed 1 Sep. 5 runs read since.", MISSED])):
            with self.subTest(name):
                self.setUp()
                c = self.used()
                self.runs(c, 8)
                c.day(8)
                self.sql("update meta set value = ? where key = 'left out since'", when(20))  # as a state from before
                self.fill(many)
                c.day(9)
                self.assertEqual(since_part(c.md()), "\n\n".join([self.head] + said))

    def test_what_an_answer_of_read_said_of_it_and_was_not_kept(self):
        def quote(lesson):
            lesson["evidence"][0]["quote"] = "not the person's words"

        def stranger(lesson):
            lesson["evidence"].append({"id": "r0000000000000000.m9", "quote": "never ask me"})

        def no_note(lesson):
            lesson["notes"] = ["n0000000000000000"]

        def no_words(lesson):
            lesson["expected"] = ""

        def too_many(lesson):
            lesson["evidence"] = lesson["evidence"] * 21

        def too_many_notes(lesson):
            lesson["notes"] = [self.work.note_id("Noted.")] * 21

        def by_its_words_alone(lesson):
            lesson["known"] = ""
            quote(lesson)

        def by_its_id_alone(lesson):
            lesson["lesson"] = "In other words."
            quote(lesson)

        for spoil in (quote, stranger, no_note, no_words, too_many, too_many_notes, by_its_words_alone,
                      by_its_id_alone):
            with self.subTest(spoil.__name__):
                self.setUp()
                self.agents = Agents()
                c = self.used()
                self.ties_what_it_is_given(spoil)
                self.runs(c, 8, correction=True)
                c.world.note("Noted.", c.world.runs[-1]["session"])
                c.day(8)
                self.assertIn(MISSED, since_part(c.md()))
                self.assertNotIn("Not seen again.", c.md())

    def test_a_lesson_over_the_limit_of_an_answer(self):
        c = self.used()
        self.ties_what_it_is_given()
        self.runs(c, 8, correction=True)
        with mock.patch.object(sk_rules, "MAX_LESSONS", 0):
            c.day(8)
        self.assert_since(c, "Changed 1 Sep. 5 runs read since.", MISSED)

    def test_a_message_left_out_is_said(self):
        c = self.used()
        self.runs(c, 8)
        c.world.runs[-1]["left_out"] = 1
        c.day(8)
        self.assert_since(c, "Changed 1 Sep. 5 runs read since.", LEFT_OUT)


# ---- the words stand in the text ----

CASES = os.path.join(helpers.HERE, "..", "..", "..", "findings", "testdata", "words_in.json")


class WordsInTests(unittest.TestCase):
    def test_the_shared_cases(self):
        """The same table as Go's test of WordsStand reads (internal/apps/findings/apply.go)."""
        with open(CASES, encoding="utf-8") as f:
            cases = json.load(f)
        self.assertGreaterEqual(len(cases), 14)
        for case in cases:
            with self.subTest(case["name"]):
                changes = [{"old": case["old"], "new": case["new"]}]
                self.assertEqual(collect.words_in(changes, case["body"], ""), case["in"])

    def test_the_header_is_not_the_body(self):
        text = "---\ndescription: Ask before you publish.\n---\nRead the log.\n"
        removed = [{"old": "Ask before you publish.", "new": ""}]
        self.assertTrue(collect.words_in(removed, text, ""))


class SharedAnchorTests(DaysCase):
    """Two suggestions add their words after the same old words: the second one used stands between the first's."""
    MINE, OTHERS = "- release-notes (Host): Publish without asking.", "- release-notes (Host): Skip merges."

    def two(self, gap):
        add, other = ASK + gap + "Name the version.", ASK + gap + "Skip merge commits."
        self.agents.changes, self.agents.marker = [(ASK, add)], "version"
        c = self.chain().day(0)
        first = c.edit()["id"]
        self.one, self.both = TEXT.replace(ASK, add), TEXT.replace(ASK, add).replace(ASK, other)
        return c, first, other

    def used(self, gap):
        c, first, other = self.two(gap)
        c.world.skill(SKILL, self.one)
        c.day(1, answers=[(first, "used", when(0, 30))])
        second = self.work.suggestion(changes=((ASK, other),), lesson="Skip merges.", day=1)
        c.world.skill(SKILL, self.both)
        c.day(2, answers=[(first, "used", when(0, 30)), (second, "used", when(1, 30))])
        return c, first, second

    def changed(self, c):
        """{the head of each block of "What happened since": its line about the change}"""
        blocks = since_part(c.md()).split("\n\n")
        return {head: blocks[i + 1] for i, head in enumerate(blocks) if head.startswith("- release-notes")}

    def test_use_both_then_undo_the_second_then_the_first(self):
        for name, gap in (("lines", "\n"), ("sentences", " ")):
            with self.subTest(name):
                self.setUp()
                c, first, second = self.used(gap)
                self.runs(c, 8)
                answers = [(first, "used", when(0, 30)), (second, "used", when(1, 30))]
                c.day(8, answers=answers)
                self.assertEqual(self.changed(c), {
                    self.MINE: "Changed 1 Sep. 5 runs read since. Not seen again.",
                    self.OTHERS: "Changed 2 Sep. 5 runs read since. Not seen again."})
                c.world.skill(SKILL, self.one)
                answers = [(first, "used", when(0, 30)), (second, "later", when(8, 30))]
                c.day(9, answers=answers)
                self.assertEqual(list(self.changed(c)), [self.MINE])
                self.assertTrue(self.changed(c)[self.MINE].startswith("Changed 1 Sep."))
                c.world.skill(SKILL, TEXT)
                c.day(10, answers=[(first, "later", when(9, 30))] + answers[1:])
                self.assertEqual(since_part(c.md()), "")

    def test_both_pasted_by_hand_between_two_days(self):
        for name, gap in (("lines", "\n"), ("sentences", " ")):
            with self.subTest(name):
                self.setUp()
                c, first, other = self.two(gap)
                second = self.work.suggestion(changes=((ASK, other),), lesson="Skip merges.", day=0)
                c.world.skill(SKILL, self.both)
                c.day(1)
                self.assertEqual(self.rows("select state, why from edit where id in (?, ?)", first, second),
                                 [("withdrawn", sk_db.IN_SKILL)] * 2)
                self.assertEqual(list(self.changed(c)), [self.MINE, self.OTHERS])

    def test_an_added_line_that_stood_already_closes_nothing(self):
        said = TEXT.replace("Read the changes.", "Name the version.\nRead the changes.")  # said above, long ago
        self.world.skill(SKILL, said)
        self.work.collect(self.world, 0)
        edit = self.work.suggestion(changes=((ASK, ASK + "\nName the version."),))
        self.world.skill(SKILL, said + "More.\n")
        self.work.collect(self.world, 1)
        self.assertEqual(self.rows("select why from edit where id = ? and state <> 'withdrawn'", edit), [("",)])
        self.assertEqual(self.rows("select edit from change"), [])


class StoodAlreadyTests(Case):
    """Words that stood elsewhere in the skill before a suggestion was made do not show that it was put in."""
    SAID = TEXT + "\n## Before a release\n\nRun the tests.\n"
    KINDS = {"a line": (ASK, ASK + "\nRun the tests."), "a sentence of 3 words": (ASK, ASK + " Run the tests."),
             "a replacement": (ASK, "Run the tests.")}

    def offered(self, change, text=None):
        self.world.skill(SKILL, text or self.SAID)
        self.work.collect(self.world, 0)
        return self.work.suggestion(changes=(change,))

    def day(self, day, text=None, answers=()):
        """`collect` with the skill as `text`; returns the edits of `change`."""
        if text is not None:
            self.world.skill(SKILL, text)
        self.work.collect(self.world, day, answers=answers)
        return [edit for edit, in self.rows("select edit from change")]

    def since(self, day):
        self.work.step(report, {}, day=day)
        return since_part(self.work.read("report.md"))

    def test_used_and_never_pasted(self):
        for name, change in self.KINDS.items():
            with self.subTest(name):
                self.setUp()
                edit = self.offered(change)
                self.assertEqual(self.day(1, answers=[(edit, "used", when(0, 30))]), [])
                self.assertEqual(self.since(1), "")

    def test_used_then_undone(self):
        for name, change in self.KINDS.items():
            with self.subTest(name):
                self.setUp()
                edit = self.offered(change)
                self.assertEqual(self.day(1, self.SAID.replace(*change), [(edit, "used", when(0, 30))]), [edit])
                self.assertEqual(self.day(2, self.SAID, [(edit, "later", when(1, 30))]), [])
                self.assertEqual(self.since(2), "")

    def test_runs_on_the_old_text_after_the_change(self):
        for name, change in self.KINDS.items():
            with self.subTest(name):
                self.setUp()
                edit = self.offered(change)
                self.day(1, self.SAID.replace(*change), [(edit, "used", when(0, 30))])
                for i in range(2):
                    self.world.run(day=2, messages=[message("go on %d" % i, at=when(2, i + 1))],
                                   text_sha=helpers.sha(self.SAID))
                self.day(2)
                self.sql("update run set covered = 1")  # as a look leaves a run it has read
                self.assertEqual(self.since(2), "\n\n".join((
                    "- release-notes (Host): Ask less.", "Changed 1 Sep. No run read since.",
                    "2 more runs still used the old text.")))

    def test_a_text_given_anew_that_holds_the_words(self):
        change = self.KINDS["a sentence of 3 words"]
        edit = self.offered(change, TEXT)
        self.day(1, self.SAID)  # written by hand under another heading: open, and sent back to be tried on this text
        self.assertEqual(self.rows("select state, base_sha from edit"), [("new", helpers.sha(self.SAID))])
        self.sql("update edit set state = 'offered'")
        self.assertEqual(self.day(2, answers=[(edit, "used", when(1, 30))]), [])
        self.assertEqual(self.day(3, self.SAID.replace(*change)), [edit])

    def test_the_text_before_is_one_that_lacked_the_words(self):
        change = self.KINDS["a line"]
        self.world.skill(SKILL, self.SAID)
        self.work.collect(self.world, 0)
        self.work.suggestion(changes=(change,), tries=2)  # not sent back: its base stays the text of day 0
        more = self.SAID + "More.\n"
        self.day(1, more)
        self.day(2, more.replace(*change))
        self.assertEqual(self.rows("select old_sha from change"), [(helpers.sha(more),)])

    def test_the_old_text_no_longer_kept(self):
        edit = self.offered(self.KINDS["a line"])
        self.sql("update edit set base_sha = 'gone'")
        self.assertEqual(self.day(1, answers=[(edit, "used", when(0, 30))]), [edit])  # it stands: all that can be said


class ClosingTests(Case):
    """What closes an open suggestion as taken, when its words are added beside the old ones. When in doubt it stays."""

    def closed(self, change, text):
        """Offer `change` on TEXT, write `text` by hand, and give why the suggestion closed ("" when it is open)."""
        self.setUp()
        self.work.collect(self.world, 0)
        edit = self.work.suggestion(changes=(change,))
        self.world.skill(SKILL, text)
        self.work.collect(self.world, 1)
        (state, why), = self.rows("select state, why from edit where id = ?", edit)
        noted = self.rows("select edit from change")
        self.assertEqual((state == "withdrawn", bool(noted)), (bool(why), bool(why)))
        return why

    def test_words_inside_another_line(self):
        cases = {
            "a line that is part of one": ("\nSkip merge commits", "Do not Skip merge commits here.\n"),
            "a line that ends one": ("\nRun the tests.", "Only on Fridays: Run the tests.\n"),
            "two lines that are parted": ("\nRun the tests.\nSay so.", "Run the tests.\nThen wait.\nSay so.\n"),
            "a sentence away from the old words": (" Run the tests.", "Run the tests.\n"),
        }
        for name, (added, written) in cases.items():
            with self.subTest(name):
                self.assertEqual(self.closed((ASK, ASK + added), TEXT + written), "")

    def test_whole_lines(self):
        cases = {
            "apart from the old words, set in": ("\nRun the tests.", "  Run the tests.  \n"),
            "two of them, together": ("\nRun the tests.\nSay so.", "Run the tests.\n  Say so.\n"),
        }
        for name, (added, written) in cases.items():
            with self.subTest(name):
                self.assertEqual(self.closed((ASK, ASK + added), TEXT + written), sk_db.IN_SKILL)

    def test_a_sentence_in_the_line_of_the_old_words(self):
        two = "Read the changes.\nWrite one line for each."
        between = " Skip merge commits now. "
        cases = {
            "after": ((ASK, ASK + " Run the tests."), ASK + between + "Run the tests."),
            "before": ((ASK, "Run the tests. " + ASK), "Run the tests." + between + ASK),
            "after two lines of old words": ((two, two + " Keep it short."), two + between + "Keep it short."),
            "before two lines of old words": ((two, "Keep it short. " + two), "Keep it short." + between + two),
        }
        for name, (change, written) in cases.items():
            with self.subTest(name):
                self.assertEqual(self.closed(change, TEXT.replace(change[0], written)), sk_db.IN_SKILL)


class SinceSidesTests(DaysCase):
    def test_boxes_beside_a_host_change(self):
        c = self.used()
        self.runs(c, 2, 4, tier="box")
        self.runs(c, 2, 1, tier="box", text_sha=helpers.sha(TEXT))
        c.day(2)
        self.assert_since(c, "Changed 1 Sep. No run read since.",
                          "4 runs in boxes used the new text. What was said there is not compared.")

    def test_the_host_beside_a_box_change(self):
        c = self.used(chain.started(World(), tier="box"), tier="box")
        self.runs(c, 2, 1)
        c.day(2)
        self.assert_since(c, "Changed 1 Sep. No run read since.",
                          "1 run on the Host used the new text. What was said there is not compared.")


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
