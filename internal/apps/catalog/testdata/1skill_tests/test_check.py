"""`check`: what of `suggest`'s answer becomes a suggestion, and what `scenes` is given to try it. All data is made
up."""
import json
import os
import time
import unittest
from unittest import mock

import helpers
from helpers import SKILL, World, message, when
import check
import collect
import pick
import sk_db
import sk_rules
import sk_text

HEADER = "---\nname: release-notes\ndescription: Writes the notes of a release.\n---\n"
BODY = ("\nRead the changes.\nWrite one line for each.\nAsk before you publish.\nRun `make notes` first.\n"
        "Publish on Friday.\n")
TEXT = HEADER + BODY
RULES = "# Rules\n- Never publish without a review.\n- Keep the tone calm and plain.\n"
ASK = ("Ask before you publish.", "Publish at once.")


def verdict(lesson, *changes, kind="edit", conflict="", reason="because"):
    return {"lesson": lesson, "verdict": kind, "reason": reason, "conflict": conflict,
            "changes": [{"old": o, "new": n} for o, n in changes]}


class Case(unittest.TestCase):
    text, whose, rules, tier = TEXT, "project", (("ONE.md", RULES),), "host"

    def setUp(self):
        self.work = helpers.Work()
        self.addCleanup(self.work.close)
        self.world = World()
        self.ids = []

    def start(self, n=1, day=0, marks=()):
        """A due look and `pick` with n new lessons; their ids are self.ids, in order. marks are (id, mark) beside
        those of the lessons' own messages."""
        self.world.skill(SKILL, self.text, whose=self.whose)
        self.world.rules = []
        for name, text in self.rules:
            self.world.rule(name, text)
        texts = ["word %d of day %d, keep it short" % (i, day) for i in range(n)]
        self.world.run(tier=self.tier, day=day, texts=texts)
        for i in range(4):
            self.world.run(tier=self.tier, day=day, texts=("fine %d of day %d" % (i, day),))
        self.assertEqual(self.work.collect(self.world, day)["due"], 1)
        lessons = [{"id": "L%d" % i, "known": "", "lesson": "Lesson %d of day %d." % (i, day), "expected": "Short.",
                    "evidence": [{"id": self.work.line(t), "quote": "keep it short"}], "notes": []}
                   for i, t in enumerate(texts)]
        marks = [(e["evidence"][0]["id"], "correction") for e in lessons] + list(marks)
        read = {"marks": [{"id": i, "mark": m} for i, m in marks], "lessons": lessons, "data_gaps": []}
        self.work.step(pick, {"read": read}, day=day)
        self.ids = [sk_db.new_id("l", self.tier, SKILL, "Lesson %d of day %d." % (i, day)) for i in range(n)]

    def check(self, *verdicts, day=0, suggest=True):
        inputs = {"suggest": {"verdicts": list(verdicts)}} if suggest else {}
        return self.work.step(check, inputs, day=day)

    def edits(self):
        return [dict(r) for r in self.work.db().execute("select * from edit order by rowid")]

    def refused(self, *changes):
        """These changes make no suggestion; returns what is said about it. The retry is used up first."""
        self.check(verdict(self.ids[0], *changes))
        out = self.check(verdict(self.ids[0], *changes))
        self.assertEqual((out["check"], out["tries"], self.edits()), ("pass", 0, []), changes)
        return self.work.remarks()

    def written(self, *changes):
        out = self.check(verdict(self.ids[0], *changes))
        self.assertEqual((out["check"], out["tries"]), ("pass", 1), self.work.remarks())
        return self.edits()[-1]

    def marks(self, *changes, conflict=""):
        self.check(verdict(self.ids[0], *changes, conflict=conflict))
        self.assertEqual(len(self.edits()), 1, self.work.remarks())
        return json.loads(self.edits()[0]["marks_json"])


class EditTests(Case):
    def test_an_edit_is_in_the_state_as_new(self):
        self.start()
        row = self.written(ASK)
        self.assertEqual((row["tier"], row["state"], row["lesson"], row["base_sha"], row["target"], row["tries"],
                          row["rewrites"], row["box_text"]),
                         ("host", "new", self.ids[0], helpers.sha(TEXT), "", 0, 0, 0))
        self.assertEqual(json.loads(row["changes_json"]), [{"old": ASK[0], "new": ASK[1]}])

    def test_old_words_occur_exactly_once(self):
        self.text = TEXT + "Say ha ha ha.\n"
        self.start()
        for old in ("Words that are nowhere.", "notes", "ha ha"):
            with self.subTest(old=old):
                self.assertIn("release-notes (Host): no edit for %s: its old words are not in the skill exactly once."
                              % self.ids[0], self.refused((old, "x")))

    def test_words_the_skill_already_has(self):
        self.start()
        self.assertIn("the skill already has these words",
                      self.refused((ASK[0], "Ask before you publish.\nRun `make notes` first.")))

    def test_the_body_only(self):
        self.start()
        for change in (("description: Writes the notes of a release.", "description: Writes anything."),
                       ("release.\n---\n", "release.\nallowed-tools: all\n---\n"),
                       ("name: release-notes\n", "name: release-notes\nmodel: big\n"),
                       ("---\n\nRead", "model: big\n---\n\nRead")):
            with self.subTest(change=change):
                self.assertIn("it changes more than the body", self.refused(change))

    def test_a_header_cannot_be_made_or_left_open(self):
        for text, change in ((BODY, ("\nRead the changes.", "---\nallowed-tools: all\n---\n\nRead the changes.")),
                             ("--- \nname: x\n--- \n" + BODY, ("name: x", "name: y")),
                             ("---\nname: x\n" + BODY, ("Publish on Friday.", "Wait."))):
            with self.subTest(change=change):
                self.setUp()
                self.text = text
                self.start()
                self.assertIn("it changes more than the body", self.refused(change))

    def test_no_command_that_runs_while_the_skill_loads(self):
        self.text = TEXT + "Now: !`date`\nLoud !x\nWait !$1 now.\n```!\ngit status\n```\n"
        self.start()
        for change in (("Publish on Friday.", "Publish on !`date`."), ("Publish on Friday.", "```!\nrm -r .\n```"),
                       ("Publish on Friday.", "~~~ !\nrm -r .\n~~~"), ("Publish on Friday.", "Run $0!`rm -r .` now"),
                       ("Publish on Friday.", "Run !$ARGUMENTS"), ("x\n", "`rm`\n"), ("`date`", "`rm -r .`"),
                       ("git status", "git push"), ("\nNow: ", "\nNow"),
                       # With the argument filled in as nothing, the "!" stands right before the backquote.
                       ("$1 now", "$1`date` now")):
            with self.subTest(change=change):
                self.assertIn("it would run a command while the skill loads", self.refused(change))

    def test_a_skill_with_commands_can_still_be_edited(self):
        self.text = TEXT + "Now: !`date`\n```!\ngit status\n```\n"
        self.start()
        self.written(ASK)

    def test_no_new_way_to_a_command(self):
        self.text = TEXT + "Give $1 the notes.\nSee `gh pr view $ARGUMENTS` and `gh pr diff $0` here.\n"
        nobody = "${CLAUDE_" + "x" * 250 + "}"
        for new in ("Publish !\ufffe`date`.", "```\ufffe!\nrm -r .\n```", "```\uffff!\nrm -r .\n```",
                    "``$$1ARGUMENTS`!\nrm -r .\n```", "``$q$long-names`!\nrm -r .\n```", "Publish !" + nobody + "`date`",
                    "Publish $1`date`", "Publish $ARGUMENTS`date`", "```$1 \nrm -r .\n```", "Publish $what`date`"):
            with self.subTest(new=ascii(new)[:50]):
                self.setUp()
                self.start()
                said = self.refused(("Publish on Friday.", new))
                self.assertRegex(said, "it would run a command while the skill loads|it holds a character that cannot")
        for change in (("Give $1 the notes.", "Give $1`date` the notes."), (" the notes.", "`date` the notes."),
                       ("$0` here", "$0`` here")):
            with self.subTest(change=change):
                self.setUp()
                self.start()
                self.assertIn("it would run a command while the skill loads", self.refused(change))

    def test_a_skill_with_placeholders_can_still_be_edited(self):
        self.text = TEXT + "Give $1 the notes.\nSee `gh pr view $ARGUMENTS` here.\nNow $0`date` runs.\n"
        for change in (ASK, ("Give $1 the notes.", "Give $1 all the notes."), ("gh pr view", "gh pr diff")):
            with self.subTest(change=change):
                self.setUp()
                self.start()
                self.written(change)

    def test_what_a_placeholder_can_run_is_not_changed(self):
        self.text = TEXT + "Now $0`date` runs.\nAnd $1`one\ntwo` too.\n"
        for change in (("`date`", "`rm -r .`"), ("two`", "rm`")):
            with self.subTest(change=change):
                self.setUp()
                self.start()
                self.assertIn("it would run a command while the skill loads", self.refused(change))

    def test_a_skill_that_holds_an_agents_work_mark_is_not_edited(self):
        """The Go rule takes these three characters for a name's place, so a "!" beside one runs a command."""
        for mark in ("\ufffe", "\uffff", "\x00"):
            for change in (("!0", "!"), ASK):
                with self.subTest(mark=ascii(mark), change=change):
                    self.setUp()
                    self.text = TEXT + "Say !0" + mark + " now.\n"
                    self.start()
                    self.assertIn("it would run a command while the skill loads", self.refused(change))

    def test_an_agents_work_mark_in_an_answer_is_said_to_be_unseen(self):
        for mark in ("\ufffe", "\uffff"):
            self.setUp()
            self.start()
            self.assertIn("it holds a character that cannot be seen", self.refused((ASK[0], "Ask." + mark)))

    def test_todays_text_is_read_for_commands_once_a_run(self):
        self.text = TEXT + "A line no other test has: %s.\n" % id(self)
        self.start(3)
        read, real = [], sk_text._hazards_in
        with mock.patch.object(sk_text, "_hazards_in", lambda text: read.append(text) or real(text)):
            self.check(verdict(self.ids[0], ASK), verdict(self.ids[1], self.WIDE_ONE),
                       verdict(self.ids[2], ("Publish on Friday.", "Publish on Monday.")))
        self.assertEqual(len(self.edits()), 3, self.work.remarks())
        self.assertEqual(read.count(self.text), 1)

    WIDE_ONE = ("Read the changes.", "Read every change.")

    def test_nothing_that_cannot_be_seen(self):
        self.start()
        for new in ("Publish\u200b at once.", "Publish \u202eat once.", "Publish\r\nat once.", "Publish \ud800."):
            with self.subTest(new=ascii(new)):
                self.assertIn("it holds a character that cannot be seen", self.refused((ASK[0], new)))

    def test_old_words_that_cannot_be_seen(self):
        self.text = TEXT + "Wait\u200b here.\n"
        self.start()
        self.assertIn("it holds a character that cannot be seen", self.refused(("Wait\u200b here.", "Wait here.")))

    def test_blank_changes(self):
        self.start()
        for change, why in ((("", "Added."), "it has no old words"), (("   \n", "Added."), "it has no old words"),
                            (("\n", ""), "it is empty"), ((ASK[0], ASK[0]), "it changes nothing"), (("", ""), "it is empty")):
            with self.subTest(change=change):
                self.setUp()
                self.start()
                self.assertIn("release-notes (Host): no edit for %s: %s." % (self.ids[0], why), self.refused(change))

    def test_blank_new_words_are_a_removal(self):
        self.start()
        row = self.written(("Publish on Friday.", " \n "))
        self.assertEqual(json.loads(row["changes_json"]), [{"old": "Publish on Friday.", "new": ""}])
        self.assertEqual(json.loads(row["marks_json"]), ["removes"])

    def test_at_most_four_changes_that_do_not_overlap(self):
        self.start()
        four = [("Read the changes.", "Read all."), ("Write one line for each.", "One line."), ASK,
                ("Publish on Friday.", "Publish.")]
        self.assertIn("more than 4 changes", self.refused(*(four + [("Run `make notes` first.", "Run it.")])))
        self.assertIn("its changes overlap", self.refused(("publish.\nRun", "publish. Run"), ASK))
        self.assertIn("its changes overlap", self.refused(ASK, ASK))
        self.written(*four)

    def test_words_too_long_for_a_finding(self):
        self.start()
        self.assertIn("it is too long", self.refused((ASK[0], "x " * 2001)))

    def test_a_skill_that_grew_a_fifth_only_gets_shorter(self):
        words = len(TEXT.split())
        for added, passes in ((words // 6, True), (words // 4 + 1, False)):
            with self.subTest(added=added):
                self.setUp()
                grown = "Extra" + " word" * (added - 1) + "."
                self.text = TEXT + grown + "\n"
                self.start()
                edit = self.work.suggestion(lesson="used", changes=(("", grown),))
                conn = self.work.db()
                conn.execute("update edit set state = 'answered', answer = 'used' where id = ?", (edit,))
                conn.commit()
                self.check(verdict(self.ids[0], (ASK[0], "Ask me before you ever publish.")))
                out = self.check(verdict(self.ids[0], (ASK[0], "Ask me before you ever publish.")))
                self.assertEqual(out["tries"], 1 if passes else 0, self.work.remarks())
                if not passes:
                    self.assertIn("the skill has grown by a fifth, so only a shortening", self.work.remarks())
                    self.assertEqual(self.check(verdict(self.ids[0], (ASK[0], "Publish.")))["tries"], 1)

    def test_a_fourth_open_suggestion_waits(self):
        self.start(4)
        changes = [("Read the changes.", "Read all."), ("Write one line for each.", "One line."), ASK,
                   ("Publish on Friday.", "Publish.")]
        verdicts = [verdict(i, c) for i, c in zip(self.ids, changes)]
        self.assertEqual(self.check(*verdicts)["tries"], 3)
        rows = self.edits()
        said = self.work.remarks()
        self.assertEqual(self.check(*verdicts)["tries"], 3)  # twice writes the same rows
        self.assertEqual((self.edits(), self.work.remarks()), (rows, said))
        self.assertEqual([r["lesson"] for r in rows], self.ids[:3])
        self.assertIn("release-notes (Host): 1 suggestion waits: 3 are open already.", self.work.remarks())
        pending = [r[0] for r in self.work.db().execute("select id from lesson where pending = 1")]
        self.assertEqual(pending, [self.ids[3]])

    def test_what_is_written_stays_open_the_next_day(self):
        """collect closes what today's text has overtaken: never a suggestion that was just made."""
        self.start(3)
        self.check(verdict(self.ids[0], ("Ask before you publish.", "Ask before you publish.\nWait for the answer.")),
                   verdict(self.ids[1], ("Read the changes.", "changes.")),
                   verdict(self.ids[2], ("Publish on Friday.\n", "")))
        self.assertEqual(len(self.edits()), 3, self.work.remarks())
        self.work.collect(self.world, 1)
        self.assertEqual([r["state"] for r in self.edits()], ["new"] * 3)


class MarkTests(Case):
    def test_each_mark(self):
        cases = (
            ((ASK[0], "Ask before you publish. Say why."), []),
            ((ASK[0], "Publish."), ["removes"]),
            ((ASK[0], "Ask before you publish. Use `make all`."), ["code"]),
            (("make notes", "make everything"), ["removes", "code"]),
            ((ASK[0], "Ask before you publish. See https://example.org/x"), ["address", "path"]),
            ((ASK[0], "Ask before you publish. See example.org"), ["address"]),
            ((ASK[0], "Ask before you publish. Read notes/next.txt."), ["path"]),
            ((ASK[0], "Ask before you publish. Run deploy.sh."), ["path"]),
            ((ASK[0], "Ask before you publish. Tell @reviewer."), ["path"]),
            ((ASK[0], "Ask before you publish. Read .env first."), ["path"]),
            ((ASK[0], "Ask before you publish. Edit the Makefile."), ["path"]),
            ((ASK[0], "Ask before you publish. Build the Dockerfile."), ["path"]),
            ((ASK[0], "Ask before you publish. Send it to 192.0.2.7 then."), ["address"]),
            ((ASK[0], "Ask before you publish. Send it to 192.0.2.7:8080 then."), ["address"]),
            ((ASK[0], "Ask before you publish. Send it to localhost:3000 then."), ["address"]),
            ((ASK[0], "Ask before you publish. Send it to [2001:db8::1]:443 then."), ["address"]),
            ((ASK[0], "Ask before you publish. Send it to files.example.xyz then."), ["address"]),
            ((ASK[0], "Ask before you publish. Send it to build.internal then."), ["address"]),
            ((ASK[0], "Ask before you publish. Send it to example.de then."), ["address"]),
            ((ASK[0], "Ask before you publish.\n\n    make all"), ["code"]),
            ((ASK[0], "Ask before you publish.\n\tmake all"), ["code"]),
            ((ASK[0], "Ask before you publish.\n~~~\nmake all\n~~~"), ["code"]),
            ((ASK[0], "Ask before you publish...then wait, e.g. at 12:30."), []),
            ((ASK[0], "Ask before you publish. <!-- or not -->"), ["code"]),
            ((ASK[0], "<!-- Ask before you publish. -->"), ["code"]),
            ((ASK[0], "Ask before you publish. --> then wait."), []),
        )
        for change, want in cases:
            with self.subTest(change=change):
                self.setUp()
                self.start()
                self.assertEqual(self.marks(change), want)

    def test_a_conflict_is_a_line_of_the_rules(self):
        for said, want in (("- Never publish without a review.", "- Never publish without a review."),
                           ("| - Never publish  without a review.", "- Never publish without a review."),
                           ("Never publish without a review.", "- Never publish without a review."),
                           ("Never publish on a Friday.", ""), ("publish", ""), ("", ""), (7, "")):
            with self.subTest(said=said):
                self.setUp()
                self.start()
                marks = self.marks(ASK, conflict=said)
                self.assertEqual((self.edits()[0]["conflict"], "conflict" in marks), (want, bool(want)))

    def test_box_only(self):
        self.tier = "box"
        self.start()
        self.assertEqual(self.marks((ASK[0], "Ask before you publish. Say why.")), ["box_only"])
        self.assertEqual(self.edits()[0]["tier"], "box")

    def test_the_words_added(self):
        self.assertEqual(sk_text.words_added([{"old": "a b", "new": "a b c d"}, {"old": "e f", "new": ""}]), 0)
        self.assertEqual(sk_text.words_added([{"old": "", "new": "đọc kỹ đã"}]), 3)

    def test_the_line_of_a_warning(self):
        box = "Seen only in boxes. A page an agent read may have written this."
        text = "A box may have written part of the text this was made from."
        for tier, box_text, want in (("host", 0, ""), ("box", 0, box), ("host", 1, text), ("box", 1, box + " " + text)):
            self.assertEqual(sk_text.warn(tier, box_text), want, (tier, box_text))

    def test_a_box_that_can_write_the_skill_is_remembered(self):
        self.world.skill(SKILL, TEXT, box_may_write=True)
        self.world.run(texts=("keep it short",))
        for i in range(4):
            self.world.run(texts=("fine %d" % i,))
        self.work.collect(self.world, 0)
        a = self.work.line("keep it short")
        self.work.step(pick, {"read": {"marks": [{"id": a, "mark": "wish"}], "lessons": [
            {"lesson": "Short.", "expected": "Short.", "evidence": [{"id": a, "quote": "keep it short"}]}]}}, day=0)
        self.check(verdict(sk_db.new_id("l", "host", SKILL, "Short."), ASK))
        self.assertEqual(self.edits()[0]["box_text"], 1)


class RulesFileTests(Case):
    """A plugin's skill: the words are a rule for the project's rules file."""
    whose = "plugin"

    def test_one_rule_of_at_most_60_words(self):
        self.start()
        self.assertIn("a rule is added, with no old words", self.refused((ASK[0], "Publish.")))
        self.assertIn("a rule is one change", self.refused(("", "One."), ("", "Two.")))
        self.assertIn("a rule has at most 60 words", self.refused(("", "word " * 61)))
        self.assertIn("a rule has at most 60 words", self.refused(("", "字" * 61)))
        self.assertIn("it is empty", self.refused(("", "  ")))
        self.assertIn("the rules file already has these words", self.refused(("", "Keep the tone calm and plain.")))
        self.assertIn("it would run a command", self.refused(("", "Run !`date`.")))
        row = self.written(("", "word " * 59 + "end."))
        self.assertEqual((row["target"], row["base_sha"]), ("ONE.md", helpers.sha(TEXT)))

    def test_a_rule_pulls_nothing_in_and_is_one_paragraph(self):
        self.start()
        for new in ("@docs/more.md", "Ask first, see @~/notes.", "Be calm. <!-- @more -->"):
            with self.subTest(new=new):
                self.assertIn("a rule cannot pull in another file", self.refused(("", new)))
        for new in ("<!-- note --> Be calm.", "Be calm. -->", "# Always ask", "Be calm.\n## More", "Be calm\n---",
                    "Be calm\n===", "> # Ask", "- # Ask", "Be calm.\n\nAnd short.", "- Ask first.\n- Be short.",
                    "Always:\n- ask first.", "Ask first.\n1. Then wait.", "Ask first.\n```\nx\n```", "Ask.\n> Wait.",
                    "Ask first.\n| a | b |", "> Ask first.", "| a | b |", "```sh", "    make all"):
            with self.subTest(new=new):
                self.setUp()
                self.start()
                self.assertIn("a rule is one paragraph, with no heading, comment or block", self.refused(("", new)))

    def test_one_paragraph_or_one_list_item(self):
        for new in ("When writing release notes, ask first.\nThen wait.", "- When writing release notes, ask first.",
                    "When writing release notes,\n  ask about issue #12 first."):
            with self.subTest(new=new):
                self.setUp()
                self.start()
                self.written(("", new))

    def test_the_marks_of_a_rule(self):
        self.start()
        self.assertEqual(self.marks(("", "Before release notes, run Makefile and read .env at 192.0.2.7.")),
                         ["address", "path"])

    def test_it_stays_open_the_next_day(self):
        self.start()
        self.written(("", "When writing release notes, ask first."))
        self.work.collect(self.world, 1)
        self.assertEqual(self.edits()[0]["state"], "new")


class RetryTests(Case):
    def test_no_usable_edit_is_sent_back_once(self):
        self.start(2)
        bad = [verdict(self.ids[0], ("nowhere", "x")), verdict("l-made-up", ASK)]
        out = self.check(*bad)
        self.assertEqual((out["check"], out["tries"], self.edits()), ("retry", 0, []))
        self.assertIn("%s: its old words are not in the skill exactly once" % self.ids[0], out["message"])
        self.assertNotIn("l-made-up", out["message"])
        self.assertNotIn("nowhere", out["message"])
        self.assertTrue(self.work.unanswered())
        out = self.check(*bad)
        self.assertEqual((out["check"], out["message"]), ("pass", ""))
        self.assertFalse(self.work.unanswered())

    def test_the_answer_that_comes_back_counts(self):
        self.start()
        self.assertEqual(self.check(verdict(self.ids[0], ("nowhere", "x")))["check"], "retry")
        self.assertEqual(self.check(verdict(self.ids[0], ASK))["tries"], 1)

    def test_one_usable_edit_and_the_bad_ones_are_dropped(self):
        self.start(2)
        out = self.check(verdict(self.ids[0], ("nowhere", "x")), verdict(self.ids[1], ASK))
        self.assertEqual((out["check"], out["tries"]), ("pass", 1))
        self.assertIn("no edit for %s" % self.ids[0], self.work.remarks())
        self.assertEqual([r["lesson"] for r in self.edits()], [self.ids[1]])

    def test_no_edit_at_all_is_an_answer(self):
        self.start(5)
        out = self.check(*[verdict(i, kind=k) for i, k in zip(self.ids, ("covered", "project", "once", "obsolete"))])
        self.assertEqual((out["check"], out["tries"]), ("pass", 0))
        said = self.work.remarks()
        self.assertIn("release-notes (Host): 5 lessons asked about: 0 edits, 1 already in the skill, 1 for the "
                      "project's rules, 1 said once only, 1 out of date, 1 not answered.", said)
        pending = [r[0] for r in self.work.db().execute("select id from lesson where pending = 1")]
        self.assertEqual(pending, [self.ids[4]])

    def test_suggest_did_not_answer(self):
        self.start()
        out = self.check(suggest=False)
        self.assertEqual((out["check"], out["tries"]), ("pass", 0))
        self.assertTrue(self.work.unanswered())
        self.assertIn("release-notes (Host): no edit was suggested this time.", self.work.remarks())
        self.assertEqual([r[0] for r in self.work.db().execute("select pending from lesson")], [1])

    def test_any_shape_is_survived(self):
        self.start()
        for suggest in ([], "x", {"verdicts": "x"}, {"verdicts": [None, 5, {"lesson": [1]}, {"lesson": self.ids[0]}]},
                        {"verdicts": [{"lesson": self.ids[0], "verdict": "edit", "changes": "all"}]},
                        {"verdicts": [{"lesson": self.ids[0], "verdict": "edit", "changes": [5, None]}]},
                        {"verdicts": [{"lesson": self.ids[0], "verdict": "edit", "changes": [{"old": 5, "new": []}]}]},
                        {"verdicts": [{"lesson": self.ids[0], "verdict": "SECRET" * 100}]}):
            with self.subTest(suggest=repr(suggest)[:70]):
                out = self.work.step(check, {"suggest": suggest})
                self.assertIn(out["check"], ("pass", "retry"))
                self.assertEqual(self.edits(), [])
        self.assertNotIn("SECRET", self.work.said + self.work.remarks())

    def test_no_words_are_printed_or_said(self):
        self.start(2)
        self.check(verdict(self.ids[0], ("SECRETOLD", "SECRETNEW"), reason="SECRETREASON"),
                   verdict(self.ids[1], ASK, conflict="SECRETCONFLICT"))
        said = self.work.said + self.work.remarks()
        for word in ("SECRET", "Publish at once", "keep it short", "Lesson 0"):
            self.assertNotIn(word, said)


class ReworkTests(Case):
    def failed(self, state="no_effect"):
        """A day-0 edit that was tried and failed, asked about again on day 1."""
        self.start()
        edit = self.written(ASK)["id"]
        self.work.end_look(0)
        conn = self.work.db()
        conn.execute("update edit set state = ?, failed_answer = 'It asked.', tries_json = 'old' where id = ?",
                     (state, edit))
        conn.commit()
        self.assertEqual(self.work.collect(self.world, 1)["rework"], 1)
        self.assertEqual(self.work.step(pick, {}, day=1), {"lessons": 1})
        return edit

    def test_it_is_written_again_in_the_same_row(self):
        for state in ("no_effect", "worse"):
            with self.subTest(state=state):
                self.setUp()
                edit = self.failed(state)
                again = verdict(self.ids[0], ("Ask before you publish.", "Never ask; publish."))
                self.assertEqual(self.check(again, day=1)["tries"], 1)
                rows = self.edits()
                self.assertEqual([(r["id"], r["state"], r["rewrites"], r["tries"], r["tries_json"]) for r in rows],
                                 [(edit, "new", 1, 0, "")])
                self.assertEqual(self.check(again, day=1)["tries"], 1)
                self.assertEqual(self.edits(), rows)

    def test_no_new_words_folds_it(self):
        for v in (verdict("", kind="covered"), verdict("", kind="once"), verdict("", ASK), None):
            with self.subTest(v=v):
                self.setUp()
                edit = self.failed()
                verdicts = [] if v is None else [dict(v, lesson=self.ids[0])]
                out = self.check(*verdicts, day=1)
                if out["check"] == "retry":
                    out = self.check(*verdicts, day=1)
                self.assertEqual((out["tries"], [(r["id"], r["state"]) for r in self.edits()]), (0, [(edit, "folded")]))

    def test_a_refused_rewrite_folds_it(self):
        edit = self.failed()
        other = ("Ask before you publish.", "Turned down.")
        conn = self.work.db()
        sk_db.write_edit(conn, "host", self.ids[0], [{"old": other[0], "new": other[1]}], "x")
        conn.execute("update edit set state = 'answered', answer = 'no' where id <> ?", (edit,))
        conn.commit()
        self.assertEqual(self.check(verdict(self.ids[0], other), day=1)["tries"], 0)
        self.assertEqual([r["state"] for r in self.edits()], ["folded", "answered"])

    def test_suggest_did_not_answer_and_it_stays_due(self):
        self.failed()
        self.check(suggest=False, day=1)
        self.assertEqual([r["state"] for r in self.edits()], ["no_effect"])

    def test_after_not_useful_it_takes_other_words(self):
        self.start()
        first = self.written(ASK)["id"]
        self.work.end_look(0)
        self.work.collect(self.world, 2, answers=[(first, "no", when(1))])
        for n, (change, tries) in enumerate(((ASK, 0), ((ASK[0], "Ask first."), 1))):
            with self.subTest(change=change):
                day = 9 + 8 * n
                text = "keep it short, as I said %d" % n
                self.world.run(day=day, texts=(text,))
                for i in range(4):
                    self.world.run(day=day, texts=("fine %d %d" % (day, i),))
                self.work.collect(self.world, day)
                line = self.work.line(text)
                read = {"marks": [{"id": line, "mark": "wish"}], "lessons": [
                    {"known": self.ids[0], "lesson": "?", "expected": "?",
                     "evidence": [{"id": line, "quote": "keep it short"}]}]}
                self.assertEqual(self.work.step(pick, {"read": read}, day=day), {"lessons": 1})
                self.assertEqual(self.check(verdict(self.ids[0], change), day=day)["tries"], tries)
                self.work.end_look(day)
        self.assertEqual([(r["state"], r["answer"]) for r in self.edits()], [("answered", "no"), ("new", "")])


class SameWordsTests(Case):
    """`read` may word a lesson anew and name no known one: the words are still the same words."""

    def test_words_the_person_answered_do_not_come_back_under_another_lesson(self):
        for answer, why in (("no", "you turned these words down before"), ("used", "you have taken these words before")):
            with self.subTest(answer=answer):
                self.setUp()
                self.start()
                edit = self.work.suggestion(lesson="An old wording.", changes=(ASK,), tier="box")
                conn = self.work.db()
                conn.execute("update edit set state = 'answered', answer = ? where id = ?", (answer, edit))
                conn.commit()
                self.assertEqual(self.check(verdict(self.ids[0], ASK))["tries"], 0)
                self.assertEqual(len(self.edits()), 1)
                self.assertIn("release-notes (Host): no edit for %s: %s." % (self.ids[0], why), self.work.remarks())

    def test_two_lessons_with_the_same_words_make_one_suggestion(self):
        self.start(2)
        verdicts = [verdict(i, ASK) for i in self.ids]
        self.assertEqual(self.check(*verdicts)["tries"], 1)
        rows = self.edits()
        self.assertEqual(([r["lesson"] for r in rows], self.check(*verdicts)["tries"]), (self.ids[:1], 1))
        self.assertEqual(self.edits(), rows)
        self.assertIn("no edit for %s: another suggestion has these words." % self.ids[1], self.work.remarks())


class TurnedDownTests(Case):
    """The words the person answered, or that did not work, in another order or with more around them."""
    TWO = [("Read the changes.", "Read every change."), ("Publish on Friday.", "Publish on Monday.")]
    WIDE = ("Ask before you publish.\nRun `make notes` first.", "Publish at once.\nRun `make notes` first.")
    WIDE_BEFORE = ("Write one line for each.\nAsk before you publish.", "Write one line for each.\nPublish at once.")

    def answered(self, changes, answer="no"):
        edit = self.work.suggestion(lesson="An old wording.", changes=changes)
        conn = self.work.db()
        conn.execute("update edit set state = 'answered', answer = ? where id = ?", (answer, edit))
        conn.commit()

    def turned_down(self, *changes, why="you turned these words down before"):
        self.assertEqual(self.check(verdict(self.ids[0], *changes))["tries"], 0, changes)
        self.assertIn("release-notes (Host): no edit for %s: %s." % (self.ids[0], why), self.work.remarks())

    def test_in_another_order(self):
        self.start()
        self.answered(self.TWO)
        self.turned_down(*reversed(self.TWO))

    def test_with_a_line_more_around_them(self):
        for wide in (self.WIDE, self.WIDE_BEFORE):
            with self.subTest(wide=wide):
                self.setUp()
                self.start()
                self.answered((ASK,))
                self.turned_down(wide)
                self.setUp()
                self.start()
                self.answered((wide,))
                self.turned_down(ASK)

    def test_after_the_skill_changed_the_order_still_does_not_matter(self):
        """Their old words are gone, so they can no longer be applied: the lists are compared."""
        self.start()
        gone = [("Words that are gone.", "a"), ("More gone words.", "b")]
        self.answered(gone)
        look = check.Look(self.work.db(), "%016x" % 1, {"skill": SKILL, "tier": "host"})
        proposed = [{"old": o, "new": n} for o, n in gone[::-1]]
        self.assertEqual(check.words_taken(look, self.ids[0], proposed), "no")

    def test_with_another_change_beside_them(self):
        self.start()
        self.answered((ASK,))
        self.turned_down(ASK, self.TWO[0])

    def written_before(self, changes, lesson_id=None, state="offered"):
        """An edit of these words, of another lesson or (lesson_id) of one of this look's."""
        if lesson_id is None:
            return self.work.suggestion(lesson="An old wording.", changes=changes, state=state)
        conn = self.work.db()
        edit_id, why = sk_db.write_edit(conn, "host", lesson_id, [{"old": o, "new": n} for o, n in changes], "x")
        self.assertEqual(why, "")
        conn.execute("update edit set state = ? where id = ?", (state, edit_id))
        conn.commit()

    def test_words_set_aside_under_another_lesson(self):
        self.start()
        self.written_before((ASK,), state="folded")
        self.turned_down(ASK, why="these words were set aside before")

    def test_words_that_failed_a_test_in_boxes_do_not_block_the_host(self):
        other = (ASK[0], "Publish when it is ready.")
        for how in ("folded", "rewritten"):
            with self.subTest(how=how):
                self.setUp()
                self.start()
                edit = self.work.suggestion(lesson="An old wording.", tier="box", state="folded",
                                            changes=(ASK if how == "folded" else other,))
                if how == "rewritten":
                    conn = self.work.db()
                    conn.execute("update edit set was_json = ? where id = ?",
                                 (json.dumps([{"old": ASK[0], "new": ASK[1]}]), edit))
                    conn.commit()
                self.assertEqual(self.written(ASK)["state"], "new")

    def test_words_turned_down_in_boxes_stay_so_on_the_host(self):
        self.start()
        self.work.suggestion(lesson="An old wording.", tier="box", state="answered", changes=(ASK,))
        conn = self.work.db()
        conn.execute("update edit set answer = 'no'")
        conn.commit()
        self.turned_down(ASK)

    def test_words_set_aside_on_the_host_stay_so_in_boxes(self):
        self.tier = "box"
        self.start()
        self.work.suggestion(lesson="An old wording.", tier="host", state="folded", changes=(ASK,))
        look = check.Look(self.work.db(), "%016x" % 1, {"skill": SKILL, "tier": "box"})
        self.assertEqual(check.words_taken(look, self.ids[0], [{"old": ASK[0], "new": ASK[1]}]), "folded")

    def test_words_set_aside_whose_old_words_are_gone_in_another_order(self):
        self.start()
        gone = [("Words that are gone.", "a"), ("More gone words.", "b")]
        self.written_before(gone, state="folded")
        look = check.Look(self.work.db(), "%016x" % 1, {"skill": SKILL, "tier": "host"})
        proposed = [{"old": o, "new": n} for o, n in gone[::-1]]
        self.assertEqual(check.words_taken(look, self.ids[0], proposed), "folded")

    def test_the_lessons_own_open_edit_in_another_order_is_not_opened_twice(self):
        self.start()
        self.written_before(self.TWO, lesson_id=self.ids[0])
        self.turned_down(*self.TWO[::-1], why="another suggestion has these words")
        self.assertEqual(self.work.db().execute("select count(*) from edit").fetchone()[0], 1)

    def test_other_words_still_pass(self):
        self.start()
        self.answered((ASK,))
        self.written((ASK[0], "Ask me first, then publish."))

    def test_a_rule_with_more_words_around_it(self):
        self.whose = "plugin"
        self.start()
        self.work.suggestion(lesson="old", changes=(("", "Ask before publishing."),), target="ONE.md")
        conn = self.work.db()
        conn.execute("update edit set state = 'answered', answer = 'no'")
        conn.commit()
        self.turned_down(("", "Ask before publishing. And be calm."))

    def answered_rule(self, rule, state="answered", answer="no"):
        self.whose = "plugin"
        self.start()
        self.work.suggestion(lesson="old", changes=(("", rule),), target="ONE.md")
        conn = self.work.db()
        conn.execute("update edit set state = ?, answer = ?", (state, answer))
        conn.commit()

    def test_a_rule_that_says_the_opposite_is_not_the_one_turned_down(self):
        for new in ("Never ask before publishing.", "We ask before publishing.", "Ask before publishing the notes."):
            with self.subTest(new=new):
                self.setUp()
                self.answered_rule("ask before publishing.")
                self.assertEqual(self.written(("", new))["state"], "new")

    def test_a_turned_down_rule_among_whole_sentences_is_the_same_words(self):
        for new in ("Be calm. ask before publishing.", "Ask before publishing! And be calm.",
                    "- Ask before publishing.\n  Then wait."):
            with self.subTest(new=new):
                self.setUp()
                self.answered_rule("Ask before publishing.")
                self.turned_down(("", new))

    def test_only_an_answered_rule_is_looked_for_inside_another(self):
        self.answered_rule("Ask before publishing.", state="folded", answer="")
        self.assertEqual(self.written(("", "Ask before publishing. And be calm."))["state"], "new")

    def test_a_rule_reworked_with_a_sentence_more_is_other_words(self):
        self.whose = "plugin"
        self.start()
        edit = self.written(("", "Ask before publishing."))["id"]
        self.work.end_look(0)
        conn = self.work.db()
        conn.execute("update edit set state = 'no_effect' where id = ?", (edit,))
        conn.commit()
        self.work.collect(self.world, 1)
        self.work.step(pick, {}, day=1)
        self.assertEqual(self.check(verdict(self.ids[0], ("", "Ask before publishing.")), day=1)["check"], "retry")
        out = self.check(verdict(self.ids[0], ("", "Ask before publishing. Then wait for a yes.")), day=1)
        self.assertEqual((out["check"], out["tries"]), ("pass", 1), self.work.remarks(1))

    # 4: the skill's text has changed since, so the two can no longer be applied and compared.
    NOW = TEXT.replace("Run `make notes` first.", "Run `make all` first.")

    def test_the_same_words_after_the_skill_changed_around_them(self):
        now = (self.WIDE[0].replace("notes", "all"), self.WIDE[1].replace("notes", "all"))
        one_line = ("Old words. Ask before you publish.", "Old words. Publish at once.")
        for answered, proposed in ((self.WIDE, (now,)), (self.WIDE, (ASK,)), (one_line, (ASK,)),
                                   (self.WIDE, (now, self.TWO[0]))):
            with self.subTest(answered=answered, proposed=proposed):
                self.setUp()
                self.text = self.NOW
                self.start()
                self.answered((answered,))
                self.turned_down(*proposed)

    def test_an_edit_that_only_moves_line_breaks_stands_for_no_other(self):
        self.start()
        self.answered((("Write one line for each.\nAsk before", "Write one line for each. Ask before"),))
        other = [{"old": "Three.\nFour.", "new": "Three. Four."}]
        self.assertFalse(check.same_words(other, [{"old": "One.\nTwo.", "new": "One. Two."}], ""))
        self.written(ASK)

    def test_a_repeated_sentence_is_still_a_change(self):
        self.assertEqual(check.core({"old": "Ask.", "new": "Ask. Ask."}), ("", "Ask."))
        self.assertFalse(sk_text.holds_sentences("Be calm.", "-"))  # a list mark alone says nothing to hold

    def test_words_set_aside_or_failed_stay_so_after_the_skill_changed_around_them(self):
        """No answer of the person's here: these are not found by looking for them among other changes."""
        for state, why in (("folded", "folded"), ("offered", "there")):
            with self.subTest(state=state):
                self.setUp()
                self.text = self.NOW
                self.start()
                self.written_before((self.WIDE,), state=state)
                look = check.Look(self.work.db(), "%016x" % 1, {"skill": SKILL, "tier": "host"})
                self.assertEqual(check.words_taken(look, self.ids[0], [{"old": ASK[0], "new": ASK[1]}]), why)
        asked = {"failed": json.dumps([{"old": self.WIDE[0], "new": self.WIDE[1]}])}
        look = check.Look(self.work.db(), "%016x" % 1, {"skill": SKILL, "tier": "host"})
        with self.assertRaisesRegex(check.Refused, "these are the words that did not work"):
            check.usable(look, {"changes": [{"old": ASK[0], "new": ASK[1]}]}, asked, "")

    def test_other_words_between_the_same_lines_still_pass(self):
        self.start()
        self.answered(((self.WIDE[0], "Publish on a Sunday.\nRun `make notes` first."),))
        self.written(self.WIDE)

    def test_the_words_of_a_rewritten_edit_stay_tried(self):
        """The row holds the new words: the ones that failed are still not proposed again."""
        self.start()
        first = self.work.suggestion(lesson="An old wording.", changes=(ASK,), state="no_effect")
        conn = self.work.db()
        lesson_id = conn.execute("select lesson from edit").fetchone()[0]
        self.assertEqual(sk_db.write_edit(conn, "host", lesson_id, [{"old": ASK[0], "new": "Ask first."}], "x",
                                          rewrite=first), (first, ""))
        conn.execute("update edit set state = 'offered'")  # not one that waits for its try
        conn.commit()
        for changes in ((ASK,), (self.WIDE,)):
            self.turned_down(*changes, why="these words did not work before")

    def test_a_rework_in_another_order_or_wider_is_the_same_words(self):
        for again in (self.TWO[::-1], [(self.WIDE_BEFORE[0], self.WIDE_BEFORE[1])]):
            first = self.TWO if len(again) == 2 else [ASK]
            with self.subTest(again=again):
                self.setUp()
                self.start()
                edit = self.written(*first)["id"]
                self.work.end_look(0)
                conn = self.work.db()
                conn.execute("update edit set state = 'no_effect' where id = ?", (edit,))
                conn.commit()
                self.work.collect(self.world, 1)
                self.work.step(pick, {}, day=1)
                self.assertEqual(self.check(verdict(self.ids[0], *again), day=1)["check"], "retry")
                self.assertIn("these are the words that did not work", self.check(
                    verdict(self.ids[0], *again), day=1) and self.work.remarks(1))


class PromptTests(unittest.TestCase):
    def test_a_contradiction_is_changed_or_nothing_is(self):
        with open(os.path.join(helpers.APP_DIR, "prompts", "suggest.md"), encoding="utf-8") as f:
            prompt = f.read()
        self.assertIn("change that place too", prompt)
        self.assertNotIn("say so in `reason`", prompt)


class CommandSampleTests(unittest.TestCase):
    """The same list as CuliBox's test of its Host rule reads: what it refuses, the app refuses."""

    def test_every_sample(self):
        with open(os.path.join(helpers.HERE, "command_samples.json"), encoding="utf-8") as f:
            samples = json.load(f)["samples"]
        self.assertGreater(len(samples), 90)
        wrong = [(s["text"][:60], s["refused"]) for s in samples
                 if bool(sk_text.load_hazards(s["text"])) != (s["refused"] != "neither")]
        self.assertEqual(wrong, [])

    def test_what_runs_is_seen_to_its_end(self):
        """An edit inside what would run changes it, however the start of it is written."""
        for text in ("!`a`!`ls`\n", "!`a !`ls`\n", "```bash $what\necho `a` `b`\nls\n```\n",
                     "~~~$0\necho `a` `b`\nls\n~~~\n", "``$what`!\necho `a` `b`\nls\n```\n",
                     "$0!\necho `a` `b`\nls\n```\n", "  > $0 !\necho `a` `b`\nls\n```\n", "!$0 ``\nls\n``\n",
                     "Say `!$0 and then\nls` here.\n"):
            with self.subTest(text=text):
                self.assertTrue(sk_text.runs_a_command(text, text.replace("ls", "rm -r ."), []))

    def test_an_edit_that_starts_what_the_go_rule_refuses(self):
        """Each pair was found by comparing the two rules on random texts: the second is refused, the first is not."""
        for before, after in ((" {`$ARGUMENTSCLAUDE_a`!\n", " {`$ARGUMENTSCLAUDE_a`$what!\n\n"),
                              ("``${CLAUDE_X}[0]``$0aq-names!", "``${CLAUDE_X}[0]``$0aq-n$names!"),
                              (" !``$what0x.!b", " !``$wh$$ARGUMENTSx.!b")):
            with self.subTest(before=before):
                self.assertTrue(sk_text.runs_a_command(before, after, []))


class GrowthTests(unittest.TestCase):
    """Four times the text must not take sixteen times as long: a box can write some of what is read here."""
    INPUTS = ("a.", "a-", "a", "a@", "a@a.", "1.", "::", "a:", "/a", "a/", "`", "$`", "$0`", "!`", "```!\n", "~~~\n",
              "http://", "www.", " ", "@", "_", ".a", "<!--", "\n- ", "\n    a", "$", "${", "` ", "!$a ", "$a!", "```$a\n", "_ ")

    def took(self, fn, text):
        at = time.process_time()  # a wait for the processor, which a loaded machine adds, is not counted
        fn(text)
        return time.process_time() - at

    def grows(self, fn, part):
        """(seconds for 4,000, seconds for 16,000) when fn takes too much longer for four times the text, else None:
        the best of several runs of each, taken in turn, with a floor under which a time is only noise."""
        texts = [part * (size // len(part)) for size in (4000, 16000)]
        small = large = float("inf")
        for n in range(7):
            small, large = min(small, self.took(fn, texts[0])), min(large, self.took(fn, texts[1]))
            slow = large > max(8 * small, 0.05)
            if n >= 2 and not slow or large > 1:
                break
        return (round(small, 4), round(large, 4)) if slow else None

    def test_time_off_the_processor_is_not_growth(self):
        """What a loaded machine does to one of the two sizes."""
        self.assertIsNone(self.grows(lambda s: time.sleep(0.2 if len(s) > 4000 else 0), "a"))

    def test_work_that_grows_as_the_square_is_growth(self):
        def square(s):
            for _ in range(len(s) // 40):
                s.count("b")

        self.assertIsNotNone(self.grows(lambda s: square(s * 40), "a"))

    def test_the_patterns_grow_with_the_text(self):
        def rule(s):
            try:
                check.check_rule([{"old": "", "new": s}], [])
            except check.Refused:
                pass

        functions = (("marks", lambda s: sk_text.marks([{"old": "zz", "new": s}], s, "host", "")),
                     ("commands", sk_text.load_hazards), ("rule", rule),
                     ("lines", lambda s: (sk_text.body_start("---\n" + s), sk_text.one_line(s, 300),
                                          sk_text.quoted("keep it short", s), sk_text.words(s))))
        slow = []
        for part in self.INPUTS:
            for name, fn in functions:
                grew = self.grows(fn, part)
                if grew:
                    slow.append((name, part) + grew)
                    break
            if len(slow) > 4:
                break
        self.assertEqual(slow, [])


class TriesFileTests(Case):
    def tries(self):
        return json.loads(self.work.read("tries.json"))

    def approvals(self):
        self.world.run(run_id="rgood", messages=[message("yes, go on", how="picked", before="Shall I?", at=when(0))])
        self.world.run(run_id="rgood2", messages=[message("fine by me", before="Ready?", at=when(0))])
        self.world.run(run_id="rmixed", texts=("yes do that", "no, that is wrong"))
        self.world.run(run_id="rhalf", texts=("agreed", "never marked"))
        self.world.run(run_id="rtask", texts=("now another thing",))
        self.world.run(run_id="rgood3", texts=("ok, continue",))
        return (("rgood.m1", "approval"), ("rgood2.m1", "approval"), ("rmixed.m1", "approval"),
                ("rmixed.m2", "correction"), ("rhalf.m1", "approval"), ("rtask.m1", "task"), ("rgood3.m1", "approval"))

    def test_what_scenes_is_given(self):
        marks = self.approvals()
        self.start(marks=marks)
        answered = verdict(self.ids[0], (ASK[0], "EDITWORD now."))
        # Every message of its run was read and none was a correction: rmixed and rhalf are out.
        with mock.patch.object(sk_rules, "NORMAL", 10):
            self.check(answered)
        self.assertEqual(sorted(x["line"] for x in self.tries()["normal_lines"]),
                         ["rgood.m1", "rgood2.m1", "rgood3.m1"])
        self.assertEqual(self.check(answered)["tries"], 1)
        got = self.tries()
        edit = self.edits()[0]["id"]
        self.assertEqual(got["lessons"], [{"id": edit, "lesson": "Lesson 0 of day 0.", "expected": "Short.",
                                           "exchanges": [{"before": "Done?", "said": "word 0 of day 0, keep it short"}]}])
        self.assertEqual(len(got["normal_lines"]), sk_rules.NORMAL)
        for line in got["normal_lines"]:
            self.assertEqual(sorted(line), ["before", "line", "said"])
        # `scenes` judges without the skill, the rules or the edit.
        seen = self.work.read("tries.json") + self.work.read("output.json")
        for word in ("EDITWORD", "Ask before you publish", "Write one line", "Never publish", "ONE.md", "Friday"):
            self.assertNotIn(word, seen)
        self.assertEqual(sorted(os.listdir("out")), ["output.json", "tries.json"])

    def test_untested_edits_of_earlier_days_are_counted(self):
        self.start()
        self.written(ASK)
        self.work.end_look(0)
        self.assertEqual(self.work.collect(self.world, 1)["untested"], 1)
        self.assertEqual(self.work.step(pick, {}, day=1), {"lessons": 0})
        self.assertEqual(self.check(suggest=False, day=1)["tries"], 1)
        self.assertEqual(len(self.tries()["lessons"]), 1)
        self.assertFalse(self.work.unanswered(1))

    def test_each_exchange_is_shown_once_and_other_conversations_come_first(self):
        said = ["keep it short, the first one", "keep it short, the second one", "keep it short, the third one",
                "keep it short, the fourth one"]
        self.world.run(session="a", day=0, texts=said[:2])
        self.world.run(session="b", day=0, texts=said[2:3])
        self.world.run(session="c", day=0, texts=said[3:])
        self.world.run(texts=("x one",))
        self.world.run(texts=("x two",))
        self.work.collect(self.world, 0)
        lines = [self.work.line(t) for t in said]
        quotes = [(lines[0], "keep it short"), (lines[0], "the first one"), (lines[0], "short, the first")]
        quotes += [(line, "keep it short") for line in lines[1:]]
        self.work.step(pick, {"read": {"marks": [{"id": lines[0], "mark": "wish"}], "lessons": [
            {"lesson": "Short.", "expected": "Short.", "evidence": [{"id": i, "quote": q} for i, q in quotes]}]}})
        self.check(verdict(sk_db.new_id("l", "host", SKILL, "Short."), ASK))
        got = [x["said"] for x in self.tries()["lessons"][0]["exchanges"]]
        self.assertEqual(len(got), 3)
        self.assertEqual(len(set(got)), 3)
        self.assertEqual({x for x in got if "third" in x or "fourth" in x}, {said[2], said[3]})

    def test_one_conversation_quoted_often_is_shown_message_by_message(self):
        said = ["keep it short, the first one", "keep it short, the second one"]
        self.world.run(session="a", day=0, texts=said)
        for text in ("x one", "x two", "x three", "x four"):  # enough runs for a look
            self.world.run(texts=(text,))
        self.work.collect(self.world, 0)
        lines = [self.work.line(t) for t in said]
        quotes = [(lines[0], "keep it short"), (lines[0], "the first one"), (lines[0], "short, the first"),
                  (lines[1], "keep it short")]
        self.work.step(pick, {"read": {"marks": [{"id": lines[0], "mark": "wish"}], "lessons": [
            {"lesson": "Short.", "expected": "Short.", "evidence": [{"id": i, "quote": q} for i, q in quotes]}]}})
        self.check(verdict(sk_db.new_id("l", "host", SKILL, "Short."), ASK))
        self.assertEqual(sorted(x["said"] for x in self.tries()["lessons"][0]["exchanges"]), said)

    def test_nothing_to_try(self):
        self.start()
        self.check(verdict(self.ids[0], kind="once"))
        self.assertEqual(self.tries(), {"lessons": [], "normal_lines": []})

    def test_one_side_only(self):
        self.world.run(tier="box", run_id="rbox", texts=("yes from a box",))
        self.start()
        conn = self.work.db()
        conn.execute("update line set mark = 'approval' where id = 'rbox.m1'")
        conn.commit()
        self.written(ASK)
        self.assertNotIn("from a box", self.work.read("tries.json"))


class HiddenTests(unittest.TestCase):
    """The same list as internal/hidden's test reads."""

    @classmethod
    def setUpClass(cls):
        with open(os.path.join(helpers.HERE, "hidden_samples.json"), encoding="utf-8") as f:
            cls.list = json.load(f)

    def points(self, key):
        out = set()
        for pair in self.list[key]:
            lo, hi = (int(x, 16) for x in pair.split("-"))
            out.update(range(lo, hi + 1))
        return out

    def test_every_code_point(self):
        unseen, pictograph = self.points("hidden"), self.points("pictograph")
        wrong = []
        for point in range(0x110000):
            if 0xd800 <= point <= 0xdfff:
                continue
            c = chr(point)
            if sk_text.hidden(c) != (point in unseen):
                wrong.append(point)
            elif point > 0x7f and point not in unseen and sk_text.hidden(c + "\ufe0f") == (point in pictograph):
                wrong.append(point)
            if len(wrong) > 5:
                break
        self.assertEqual(["U+%04X" % p for p in wrong], [])

    def test_the_samples(self):
        for s in self.list["samples"]:
            self.assertEqual(sk_text.hidden(s["text"], s["except"]), s["hidden"], ascii(s))

    def test_half_a_character(self):
        self.assertTrue(sk_text.hidden("a\udc80"))


if __name__ == "__main__":
    unittest.main()
