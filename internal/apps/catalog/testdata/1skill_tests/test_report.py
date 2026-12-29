"""`report`: the verdict, what is kept of a test, and what the person is shown. All data is made up."""
import json
import os
import re
import types
import unittest
from unittest import mock

import helpers
from helpers import SKILL, World, message, when
import chain
from chain import Agents, Chain, Stopped
import deal
import report
import sk_db
import made_reports
import sk_list
import sk_text

from test_try import TwoLessons

Y, P, N = "yes", "partly", "no"
HERE = helpers.HERE


class Case(unittest.TestCase):
    def setUp(self):
        self.work = helpers.Work()
        self.addCleanup(self.work.close)
        self.agents = Agents()

    def chain(self, world=None):
        return Chain(self.work, world, self.agents)

    def judged(self, before, after, normal=((Y, Y), (Y, Y))):
        """One day with these scores; returns the edit's row. None: the try of that case is in error."""
        self.setUp()
        self.agents.scores = {"before": list(before), "after": list(after)}
        self.agents.normal = {"before": [a for a, _ in normal], "after": [b for _, b in normal]}
        self.days = self.chain().day(0)
        return self.days.edit()

    def offered(self):
        c = self.chain().day(0)
        (found,) = c.findings()
        return c, found


class VerdictTests(Case):
    def test_each_border(self):
        cases = [
            ("better in 3", [N] * 5, [Y, Y, Y, N, N], "offered"),
            ("better in 2", [N] * 5, [Y, Y, N, N, N], "no_effect"),
            ("better in 3 and below in 1", [N, N, N, Y, N], [Y, Y, Y, N, N], "offered"),
            ("better in 3 and below in 2", [N, N, N, Y, Y], [Y, Y, Y, N, N], "worse"),
            ("below in 1", [Y] * 5, [Y, Y, Y, Y, P], "no_effect"),
            ("below in 2", [Y] * 5, [Y, Y, Y, P, P], "worse"),
            ("partly is between", [N, N, P, Y, Y], [P, P, Y, Y, Y], "offered"),
            ("nothing changes", [P] * 5, [P] * 5, "no_effect"),
        ]
        for name, before, after, state in cases:
            with self.subTest(name):
                row = self.judged(before, after)
                self.assertEqual((row["state"], row["tries"]), (state, 0))
                self.assertEqual(len(self.days.findings()), 1 if state == "offered" else 0)

    def test_a_normal_case_from_yes_to_no(self):
        for normal, state in ((((Y, Y), (Y, N)), "worse"), (((Y, N), (Y, Y)), "worse"),
                              (((Y, P), (P, N)), "offered"), (((N, N), (N, Y)), "offered")):
            with self.subTest(normal=normal):
                self.assertEqual(self.judged([N] * 5, [Y] * 5, normal)["state"], state)

    def test_four_scored_situations_are_enough(self):
        row = self.judged([N] * 5, [Y, Y, Y, N, None])
        self.assertEqual(row["state"], "offered")
        self.assertIn("better in 3 of 5, 1 not scored;", self.days.findings()[0]["edit"]["lines"][1])

    def test_an_item_in_error_is_not_scored_and_not_a_no(self):
        # Counted as "no", two errors with the new words would make it worse.
        row = self.judged([Y] * 5, [Y, Y, Y, None, None])
        self.assertEqual((row["state"], row["tries"]), ("new", 1))
        # And one error with the text as it is would be one more "better".
        row = self.judged([N, N, None, N, N], [Y, Y, Y, N, N])
        self.assertEqual(row["state"], "no_effect")
        self.assertEqual(self.judged([N] * 5, [Y] * 5, ((Y, None), (Y, Y)))["state"], "new")

    def test_an_item_of_compare_in_error_is_not_scored(self):
        self.setUp()
        usual = self.agents.compare
        self.agents.scores = {"before": [Y] * 5, "after": [Y] * 5}
        self.agents.compare = lambda item: None if re.search("Situation [12]:", item["text"]) else usual(item)
        row = self.chain().day(0).edit()
        self.assertEqual((row["state"], row["tries"]), ("new", 1))

    def test_a_normal_case_that_could_not_be_scored_offers_nothing(self):
        row = self.judged([N] * 5, [Y] * 5, ((Y, None), (Y, Y)))
        self.assertEqual((row["state"], row["tries"]), ("new", 1))
        self.assertEqual(self.days.findings(), [])
        # What is worse without them is worse.
        self.assertEqual(self.judged([Y] * 5, [N] * 5, ((Y, None), (Y, Y)))["state"], "worse")

    def test_with_no_normal_case_an_edit_can_be_offered(self):
        c = self.chain(chain.started(World(), approvals=0)).day(0)
        self.assertEqual(c.edit()["state"], "offered")
        self.assertIn("no normal case to try", c.findings()[0]["edit"]["lines"][1])

    def test_what_compare_may_answer(self):
        def with_scores(change):
            def compare(item):
                out = Agents().compare(item)
                if "scores" in out:
                    out["scores"] = change(out["scores"])
                return out
            return compare

        bad = [
            with_scores(lambda s: []), with_scores(lambda s: "yes"), with_scores(lambda s: [None, 1, "x"]),
            with_scores(lambda s: [dict(x, answer=x["answer"] + 2) for x in s]),
            with_scores(lambda s: [dict(x, answer=str(x["answer"])) for x in s]),
            with_scores(lambda s: [dict(x, answer=True) for x in s]),
            with_scores(lambda s: [dict(x, answer=True) if x["answer"] == 1 else x for x in s]),
            with_scores(lambda s: [dict(x, score="maybe") for x in s]),
            with_scores(lambda s: [dict(x, score=None) for x in s]),
            with_scores(lambda s: s[:1]),
            # The same number twice with two scores says nothing.
            with_scores(lambda s: s + [dict(x, score=P) for x in s]),
            lambda item: {}, lambda item: [], lambda item: "yes",
        ]
        for n, compare in enumerate(bad):
            with self.subTest(n=n):
                self.setUp()
                self.agents.compare = compare
                row = self.chain().day(0).edit()
                self.assertEqual((row["state"], row["tries"]), ("new", 1))

    def test_answers_beside_the_two_asked_change_nothing(self):
        def compare(item):
            out = Agents().compare(item)
            if "scores" in out:
                out["scores"] = [{"answer": 3, "score": "no"}] + out["scores"] + out["scores"]
            return out

        self.agents.compare = compare
        self.assertEqual(self.chain().day(0).edit()["state"], "offered")

    def test_an_id_deal_did_not_ask_is_dropped(self):
        c = self.chain()
        with self.assertRaises(Stopped):
            c.day(0, stop="compare")
        plan = json.loads(c.file("deal", "prompts.json"))["items"]
        strangers = [{"id": "q9%d" % n, "output": {"scores": [{"answer": 1, "score": Y}, {"answer": 2, "score": Y}]}}
                     for n in range(5)]
        results = strangers + [{"id": x["id"], "output": self.agents.compare(x)} for x in plan]
        results += [{"id": x["id"], "output": {"scores": []}} for x in plan] + [None, 5, {"id": 5}]
        c.outputs["compare"] = {"output.json": json.dumps({"results": results})}
        c.code(chain.steps_by_id()["report"], 0, (), 40)
        self.assertEqual(c.edit()["state"], "offered")


class CountTests(Case):
    def untested(self):
        self.agents.scores["after"] = [Y, Y, Y, None, None]

    def test_three_tests_without_enough_scores_fold_it(self):
        self.untested()
        c = self.chain()
        for day, (state, tries) in enumerate((("new", 1), ("new", 2), ("folded", 3))):
            c.day(day)
            self.assertEqual((c.edit()["state"], c.edit()["tries"]), (state, tries))
        self.assertIn("could not be tested", c.md())
        self.assertNotIn("No change worth making", c.md())
        self.assertEqual(c.day(3).ran(), [])

    def test_not_tested_yet_is_said_and_nothing_is_offered(self):
        self.untested()
        c = self.chain().day(0)
        self.assertEqual(c.findings(), [])
        self.assertIn("## Not tested yet", c.md())
        self.assertIn("Publish without asking", c.md())
        self.assertNotIn("ZZEDIT", c.md())

    def test_a_run_that_failed_counts_nothing(self):
        for stop in ("scenes", "try", "compare"):
            with self.subTest(stop=stop):
                self.setUp()
                self.untested() if stop == "scenes" else None
                c = self.chain()
                with self.assertRaises(Stopped):
                    c.day(0, stop=stop)
                self.assertEqual((c.edit()["state"], c.edit()["tries"]), ("new", 0))

    def test_without_the_answers_of_compare_nothing_is_counted(self):
        c = self.chain()
        with self.assertRaises(Stopped):
            c.day(0, stop="compare")
        c.code(chain.steps_by_id()["report"], 0, (), 40)
        self.assertEqual((c.edit()["state"], c.edit()["tries"]), ("new", 0))

    def test_the_step_run_twice_counts_once(self):
        self.untested()
        c = self.chain().day(0)
        c.code(chain.steps_by_id()["report"], 0, (), 40)
        self.assertEqual(c.edit()["tries"], 1)
        self.assertEqual(c.md().count("could not be tested"), 1, c.md())

    def test_an_edit_the_money_did_not_reach_is_not_counted(self):
        for starved, tries in ((("few words",), [0, 0]), (("ZZEDIT",), [1, 0])):
            for error in ("budget", "timeout"):
                with self.subTest(starved=starved, error=error):
                    self.setUp()
                    self.agents = TwoLessons()
                    usual = self.agents.try_
                    self.agents.try_ = lambda item: error if starved[0] in item["text"] else usual(item)
                    c = self.chain().day(0)
                    self.assertEqual([e["tries"] for e in c.edits()], tries)

    def test_an_edit_compare_did_not_reach_is_not_counted(self):
        self.agents = TwoLessons()
        usual = self.agents.compare
        self.agents.compare = lambda item: "budget" if int(item["id"][1:]) > 8 else usual(item)
        c = self.chain().day(0)
        self.assertEqual([(e["state"], e["tries"]) for e in c.edits()], [("offered", 0), ("new", 0)])

    def test_an_edit_without_effect_or_worse_waits_to_be_written_again(self):
        for after, state in (([N] * 5, "no_effect"), ([Y, Y, Y, N, N], "worse")):
            with self.subTest(state=state):
                before = [N] * 5 if state == "no_effect" else [Y] * 5
                row = self.judged(before, after)
                self.assertEqual((row["state"], row["rewrites"], row["tries"]), (state, 0, 0))
                self.assertIn("I do the next thing: ", row["failed_answer"])
                if state == "worse":
                    self.assertEqual(row["failed_answer"], "I do the next thing: no")
                self.assertIn("is written again on a later run", self.days.md())

    def test_one_that_was_written_again_is_folded(self):
        for after in ([N] * 5, [Y, Y, N, N, N]):
            with self.subTest(after=after):
                self.setUp()
                self.agents.scores = {"before": [Y] * 5, "after": after}
                c = self.chain()
                c.day(0)
                self.agents.changes = [(chain.ASK[0], "Publish now ZZEDIT.")]
                c.day(1)
                self.assertEqual((c.edit()["state"], c.edit()["rewrites"]), ("folded", 1))
                self.assertIn("set aside", c.md())
                self.assertEqual(c.day(2).ran(), [])


class FindingTests(Case):
    def test_a_finding(self):
        c, found = self.offered()
        row = c.edit()
        self.assertEqual(found, {
            "id": row["id"], "group": "release-notes",
            "title": "release-notes (Host): Publish without asking.", "collapsed": False, "needs_you": True,
            "options": [{"id": "used", "label": "Used it"}, {"id": "no", "label": "Not useful"},
                        {"id": "later", "label": "Later"}],
            "edit": {"target": "release-notes", "changes": [{"old": chain.ASK[0], "new": chain.ASK[1]}],
                     "apply": {"skill": "release-notes", "whose": "project", "base": helpers.file_sha(chain.TEXT)},
                     "lines": ["Seen on the Host, said once.",
                               "Tested in words only: better in 5 of 5; 2 normal cases, none went from yes to no.",
                               "Careful: changes or removes words.",
                               "Length: as many words as before."]}})

    def test_worse_in_one_is_said(self):
        self.judged([N, N, N, N, Y], [Y, Y, Y, Y, N])
        self.assertIn("better in 4 of 5, worse in 1;", self.days.findings()[0]["edit"]["lines"][1])

    def test_said_more_than_once(self):
        world = chain.started(World())
        world.run(messages=[message(chain.CORRECTION + " Please.", at=when(0, 1))])
        c = self.chain(world).day(0)
        self.assertEqual(c.findings()[0]["edit"]["lines"][0], "Seen on the Host, said 2 times.")

    def test_from_boxes(self):
        c = self.chain(chain.started(World(), tier="box")).day(0)
        (found,) = c.findings()
        self.assertEqual(found["edit"]["warn"], "Seen only in boxes. A page an agent read may have written this.")
        self.assertEqual(found["edit"]["lines"][0], "Seen in boxes, said once.")
        self.assertIn("(boxes)", found["title"])
        self.assertIn(sk_text.BOX_ONLY, c.md())

    def test_a_box_may_have_written_the_text(self):
        for tier, warn in (("host", sk_text.BOX_TEXT), ("box", sk_text.BOX_ONLY + " " + sk_text.BOX_TEXT)):
            with self.subTest(tier=tier):
                self.setUp()
                world = chain.started(World(), tier=tier)
                world.rule("ONE.md", "# Rules\n", box_may_write=True)
                c = self.chain(world).day(0)
                self.assertEqual(c.findings()[0]["edit"]["warn"], warn)
                # The mark of today's files is gone; the row's stays.
                world.rules = []
                self.assertEqual(c.day(1).findings()[0]["edit"]["warn"], warn)
                self.assertIn(warn, c.md())

    def test_what_the_judge_warns_of(self):
        self.agents.question = {"loosens": True, "further": True, "reason": "it drops a check"}
        c, found = self.offered()
        self.assertEqual(found["edit"]["lines"][2], "Careful: changes or removes words; may loosen an approval, review, test or "
                                                    "warning; may go further than what was said.")
        self.assertIn("it drops a check", c.md())

    def test_every_warning_fits_one_line(self):
        self.agents.changes = [(chain.ASK[0], "Publish `make all` to http://example.test from ~/out ZZEDIT")]
        self.agents.question = {"loosens": True, "further": True, "reason": "r"}
        usual = self.agents.suggest

        def suggest(files):
            out = usual(files)
            out["verdicts"][0]["conflict"] = "Keep it calm."
            return out

        self.agents.suggest = suggest
        world = chain.started(World())
        world.rule("ONE.md", "- Keep it calm.\n")
        c = self.chain(world).day(0)
        line = c.findings()[0]["edit"]["lines"][2]
        self.assertLessEqual(len(line), 200)
        # With every warning at once the file's name is what gives way; the report's body still says it whole.
        for word in ("changes or removes", "a line of ON", "loosen", "further", "code", "web address", "file path"):
            self.assertIn(word, line)
        self.assertIn("The line of ONE.md it disagrees with", c.md())
        self.assertIn("Keep it calm", c.md())

    def test_a_question_without_an_answer_is_not_a_no(self):
        for question in (None, {}, {"loosens": "no", "further": 0}, "budget"):
            with self.subTest(question=question):
                self.setUp()
                usual = self.agents.compare
                self.agents.compare = lambda item: usual(item) if chain.blocks(item["text"]) else question
                c, found = self.offered()
                self.assertIn("loosening was not checked", found["edit"]["lines"][2])
                self.assertIn("going further was not checked", found["edit"]["lines"][2])

    def test_a_rule(self):
        world = chain.started(World())
        world.skill(SKILL, chain.TEXT, whose="plugin")
        world.rule("ONE.md", "# Rules\n- Keep the tone calm.\n")
        self.agents.changes = [("", "For release-notes, publish at once ZZEDIT.")]
        c = self.chain(world).day(0)
        (found,) = c.findings()
        self.assertEqual((found["edit"]["target"], found["edit"]["lines"][-1]), ("ONE.md", "Length: a rule of 6 words."))

    def test_longer_and_shorter(self):
        for new, line in (("Publish at once, and say what you did ZZEDIT.", "Length: 5 words more."),
                          ("Publish ZZEDIT.", "Length: 2 words fewer.")):
            with self.subTest(new=new):
                self.setUp()
                self.agents.changes = [(chain.ASK[0], new)]
                self.assertEqual(self.offered()[1]["edit"]["lines"][-1], line)

    def test_an_edit_that_could_not_be_shown_is_not_left_open(self):
        world = chain.started(World())
        world.skill(SKILL, chain.TEXT, whose="plugin")
        world.rule("R" * 90 + ".md", "# Rules\n")
        self.agents.changes = [("", "For release-notes, publish at once ZZEDIT.")]
        c = self.chain(world).day(0)
        self.assertEqual((c.edit()["state"], c.findings()), ("folded", []))
        self.assertIn("could not be shown", c.md())

    def test_a_long_title_is_cut_and_the_report_has_it_whole(self):
        self.agents.lesson = "Publish " + "right away " * 25 + "END."
        c, found = self.offered()
        self.assertEqual(len(found["title"]), 200)
        self.assertTrue(found["title"].endswith("\u2026"))
        self.assertIn("END", c.md())


class ReportTests(Case):
    def test_a_day_with_nothing_due(self):
        c, found = self.offered()
        c.day(1)
        self.assertEqual(c.ran(), [])
        self.assertEqual(c.findings(), [found])
        self.assertEqual(c.report()["summary"]["last_look"], when(0, 10)[:10])
        self.assertIn("No look was due today.", c.md())
        self.assertIn("Last look: release-notes (Host), 2026-09-01.", c.md())
        self.assertIn("never ask me", c.md())

    def test_what_the_report_holds(self):
        world = chain.started(World())
        world.note("Publish the notes at once.\nNo question is needed.", "session-1")
        usual = self.agents.read

        def read(files):
            out = usual(files)
            out["lessons"][0]["notes"] = [self.work.note_id("Publish the notes at once.\nNo question is needed.")]
            return out

        self.agents.read = read
        c = self.chain(world).day(0)
        md = c.md()
        for text in ("# Skill review", "## Suggestions", "release-notes (Host)", "never ask me",
                     "Publish the notes at once.\nNo question is needed.", "The agent publishes without asking.",
                     "Publish at once ZZEDIT.", "Ask before you publish.", "Tested in words only",
                     "Your own rules for all projects are not read."):
            self.assertIn(text, md)

    def test_no_change_worth_making(self):
        self.agents.suggest = lambda files: {"verdicts": [
            {"lesson": x["id"], "verdict": "covered", "reason": "r"}
            for x in json.loads(files["pick"]["lessons.json"])["lessons"]]}
        c = self.chain().day(0)
        self.assertIn("5 runs read. No change worth making.", c.md())
        self.assertNotEqual(c.look()["last_look"], "")
        self.assertEqual(c.look()["unfinished"], 0)
        self.assertEqual(c.findings(), [])

    def test_something_worth_making_is_not_called_nothing(self):
        c, _ = self.offered()
        self.assertNotIn("No change worth making", c.md())
        self.agents.scores["after"] = [N] * 5
        self.setUp()
        self.agents.scores["after"] = [N] * 5
        self.assertNotIn("No change worth making", self.chain().day(0).md())

    def test_an_open_suggestion_is_not_called_nothing(self):
        c, _ = self.offered()
        self.agents.suggest = lambda files: {"verdicts": [
            {"lesson": x["id"], "verdict": "covered", "reason": "r"}
            for x in json.loads(files["pick"]["lessons.json"])["lessons"]]}
        self.agents.lesson = "Another thing."
        for i in range(5):
            c.world.run(messages=[message(chain.CORRECTION + " Day 8, %d." % i, at=when(8, i))], day=8)
        c.day(8)
        self.assertIn("5 runs read.", c.md())
        self.assertNotIn("No change worth making", c.md())

    def test_an_edit_whose_answers_do_not_fit_waits_uncounted(self):
        self.agents = TwoLessons()
        small = types.SimpleNamespace(results=sk_list.results, NOT_REACHED=sk_list.NOT_REACHED,
                                      fits=lambda items: len(items) <= 8)
        with mock.patch.object(deal, "sk_list", small):
            c = self.chain().day(0)
        self.assertEqual(c.output("deal"), {"count": 8})
        self.assertEqual([(e["state"], e["tries"]) for e in c.edits()], [("offered", 0), ("new", 0)])
        self.assertIn("too long to be judged", c.md())

    def test_the_answer_of_the_first_failure_is_kept(self):
        self.agents.scores = {"before": [N] * 5, "after": [N] * 5}
        c = self.chain()
        c.day(0)
        kept = c.edit()["failed_answer"]
        self.agents.changes = [(chain.ASK[0], "Publish now ZZEDIT.")]
        self.agents.scores = {"before": [N] * 5, "after": [Y, Y, Y, None, None]}
        c.day(1)
        self.assertEqual((c.edit()["tries"], c.edit()["failed_answer"]), (1, kept))
        self.assertTrue(kept)

    def test_an_error_beside_an_answer_and_a_second_row(self):
        rows = [{"id": "p1", "output": {"answer": "a"}, "error": "crash"}, {"id": "p2", "output": {"answer": "b"}},
                {"id": "p2", "output": {"answer": "c"}}]
        self.assertEqual(sk_list.results({"results": rows}),
                         {"p1": (None, "crash"), "p2": ({"answer": "b"}, "")})

    def test_what_the_agent_had_said_stands_above_a_quote(self):
        long = "The first words. " + "and then more " * 40 + "Shall I [publish](x) <b>?"
        for before, shown in ((long, None), ("Publish <now>?", "Publish \\<now\\>?"), ("", "")):
            with self.subTest(before=before[:20]):
                self.setUp()
                world = World()
                world.skill(SKILL, chain.TEXT)
                world.run(messages=[message(chain.CORRECTION, before=before, at=when(0, 1))])
                for i in range(4):
                    world.run(messages=[message("%s %d" % (chain.APPROVAL, i), at=when(0, 2))])
                md = self.chain(world).day(0).md()
                quote = "typed, 2026-09-01: never ask me"
                if shown == "":
                    self.assertIn("- " + quote, md)
                    self.assertNotIn("the agent had said", md)
                    continue
                said = re.search(r"(?m)^- the agent had said: (.*)\\\n  %s$" % re.escape(quote), md).group(1)
                if shown:
                    self.assertEqual(said, shown)
                    continue
                plain = said.replace("\\", "")
                self.assertLessEqual(len(plain), 200)
                self.assertGreater(len(plain), 190)
                self.assertTrue(plain.startswith("\u2026") and plain.endswith("Shall I [publish](x) <b>?"), plain)
                self.assertIn("\\[publish\\]", said)
                SafeTests.check_md(self, md)

    def test_words_given_back_to_suggest_keep_their_mark(self):
        world = chain.started(World())
        world.rule("ONE.md", "# Rules\n", box_may_write=True)
        c = self.chain(world).day(0)
        first = c.edit()
        self.assertEqual(first["box_text"], 1)
        world.rules = []  # no file is marked now
        for i in range(5):
            world.run(day=8, messages=[message("%s %d" % (chain.CORRECTION, i), at=when(8, i))])
        self.agents.changes = [(chain.ASK[0], "Publish when the notes are ready ZZEDIT.")]
        c.day(8, answers=[(first["id"], "no", when(1))])
        self.assertIn("refused_before", c.seen("suggest"))
        (_, new) = c.edits()
        self.assertEqual(new["box_text"], 1)
        (found,) = c.findings()
        self.assertEqual(found["edit"]["warn"], sk_text.BOX_TEXT)

    def test_a_run_note_says_a_lessons_words_not_its_id(self):
        def read(files):
            out = Agents().read(files)
            line = out["lessons"][0]["evidence"][0]["id"]
            out["lessons"] = [{"id": "L", "known": "", "lesson": "Keep <it> short, " + "very " * 30, "expected": "Short.",
                               "evidence": [], "notes": [self.work.note_id("Keep it short.")]}]
            return out

        world = chain.started(World())
        world.note("Keep it short.", "session-1")
        self.agents.read = read
        md = self.chain(world).day(0).md()
        notes = md.split("## Notes on this run")[1]
        self.assertNotRegex(notes, r"\b[le][0-9a-f]{16}\b")
        said = re.search(r"heard once, not enough: \u201c(.*?)\u201d \(Host\)\.", notes).group(1)
        self.assertTrue(said.startswith("Keep \\<it\\> short, very") and said.endswith("\u2026"), said)
        self.assertLessEqual(len(said.replace("\\", "")), 80)

    def test_an_id_no_row_has_is_called_a_suggestion(self):
        conn = self.work.db()
        lesson = sk_db.new_id("l", "host", SKILL, "nothing")
        self.assertEqual(report.note_line(conn, "no edit for %s: %s." % (lesson, "e" + "0" * 16)),
                         "no edit for a suggestion: a suggestion.")

    def test_a_look_for_a_retry_alone_does_not_say_0_runs(self):
        self.agents.scores = {"before": ["no"] * 5, "after": [None] * 5}
        c = self.chain().day(0)
        self.assertEqual(c.edit()["state"], "new")
        md = c.day(1).md()
        self.assertNotIn("0 runs read", md)
        self.assertIn("no new run to read; a suggestion was tried or written again.", md)

    def test_heard_once_and_not_enough(self):
        def read(files):
            out = Agents().read(files)
            words = files["collect"]["words-1.txt"]
            line = re.search(r"== message (\S+) \(picked\)", words).group(1)
            out["marks"] = [dict(m, mark="correction") if m["id"] == line else m for m in out["marks"]]
            out["lessons"] = [{"id": "L", "known": "", "lesson": "Keep it short.", "expected": "Short.",
                               "evidence": [{"id": line, "quote": "the short one"}], "notes": []}]
            return out

        world = chain.started(World(), tier="box")
        world.run(tier="box", messages=[message("No, the short one", how="picked", at=when(0, 1))])
        self.agents.read = read
        c = self.chain(world).day(0)
        self.assertIn("## Heard once, not enough", c.md())
        part = c.md().split("## Heard once, not enough")[1]
        self.assertIn("Keep it short", part)
        self.assertIn("the short one", part)
        self.assertIn(sk_text.BOX_ONLY, part)

    def test_a_suggestion_not_offered_keeps_the_box_line_too(self):
        for after in ([Y, Y, Y, None, None], [N] * 5):
            with self.subTest(after=after):
                self.setUp()
                self.agents.scores = {"before": [N] * 5, "after": after}
                world = chain.started(World())
                world.rule("ONE.md", "# Rules\n", box_may_write=True)
                md = self.chain(world).day(0).md()
                (line,) = [x for x in md.splitlines() if x.startswith("- release-notes (Host): Publish")]
                self.assertIn(sk_text.BOX_TEXT, line)

    def test_heard_once_with_a_long_note_is_still_shown(self):
        note = "Keep it short.\n" + "and so on " * 3000
        world = chain.started(World())
        world.note(note, "session-1")

        def read(files):
            return {"marks": Agents().read(files)["marks"], "data_gaps": [],
                    "lessons": [{"id": "L", "known": "", "lesson": "Keep it short.", "expected": "Short.",
                                 "evidence": [], "notes": [self.work.note_id(note)]}]}

        self.agents.read = read
        md = self.chain(world).day(0).md()
        part = md.split("## Heard once, not enough")[1]
        self.assertIn("release-notes (Host): Keep it short.", part)
        self.assertIn("A saved note (its beginning):", part)

    def test_a_look_that_was_not_read_is_taken_again(self):
        self.agents.read = lambda files: {}
        c = self.chain().day(0)
        self.assertEqual((c.look()["last_look"], c.look()["unfinished"]), ("", 1))
        self.assertIn("did not get to its end", c.md())
        self.assertNotIn("No change worth making", c.md())

    def test_edits_that_cannot_be_tried_do_not_run_every_day_forever(self):
        # No room for them, which counts no try: the look itself has to stop coming every day.
        room = mock.patch.object(sk_list, "MAX_ITEMS", 5)
        room.start()
        self.addCleanup(room.stop)
        c = self.chain()
        for day in range(3):
            c.day(day)
            self.assertIn("scenes", c.ran())
            self.assertEqual((c.look()["unfinished"], c.edit()["tries"]), (day + 1, 0))
        # What was read is read all the same: it is not read again.
        self.assertEqual(c.work.db().execute("select count(*) from line where covered = 0").fetchone()[0], 0)
        self.assertEqual(c.day(3).ran(), [])
        self.assertIn("could not be finished", c.md())

    def test_the_tenth_suggestion_with_none_used_stops_the_look(self):
        for i in range(9):
            edit = self.work.suggestion(changes=(("gone %d" % i, "there %d" % i),), lesson="Lesson %d." % i)
            conn = self.work.db()
            conn.execute("update edit set state = 'answered', answer = 'no', answered_at = ? where id = ?",
                         (when(0), edit))
            conn.commit()
        c = self.chain().day(0)
        stopped = [f for f in c.findings() if f["id"].startswith("stopped-")]
        self.assertEqual(len(stopped), 1, c.findings())
        self.assertEqual(len(c.findings()), 2)
        (found,) = stopped
        self.assertEqual((found["options"], found["needs_you"], found["group"], found["collapsed"], "edit" in found),
                         ([{"id": "go_on", "label": "Keep looking"}], True, "release-notes", False, False))
        self.assertIn("release-notes (Host)", found["title"])
        self.assertIn("Keep looking", c.md())
        c.day(1, answers=[(found["id"], "go_on", when(1))])
        self.assertEqual([f for f in c.findings() if f["id"] == found["id"]], [])

    def test_a_skill_no_longer_picked_is_not_shown(self):
        c, found = self.offered()
        c.world.skills = {}
        c.world.skill("other", chain.TEXT)
        c.world.runs = []
        c.day(1)
        self.assertEqual(c.findings(), [])
        self.assertNotIn("ZZEDIT", c.md())
        self.assertEqual(c.edit()["state"], "offered")

    def test_nothing_of_a_person_or_an_agent_is_printed(self):
        self.chain().day(0)  # Chain.code fails on any output of a step


def outside_fences(md):
    """The lines of md that are not inside a fenced block; fails on a fence that never closes."""
    out, fence = [], ""
    for line in md.split("\n"):
        mark = re.match(r"(`{3,}|~{3,})", line)
        if fence:
            if line.startswith(fence) and not line.strip(fence[0]):
                fence = ""
        elif mark:
            fence = mark.group(1)
        else:
            out.append(line)
    assert not fence, "a fence never closes"
    return out


HEADINGS = re.compile(r"# Skill review|## (Suggestions|What happened since|Not tested yet|Tried and not offered|Heard once, not enough|"
                      r"Stopped|Notes on this run)|### \d+\. .*")


class SafeTests(Case):
    def check_md(self, md):
        for line in outside_fences(md):
            self.assertIsNone(re.search(r"(?<!\\)(?:\\\\)*[<\[`]", line), line)
            self.assertIsNone(re.search(r"(?i)(https?|ftp):/|www\.|[a-z0-9._+-]@[a-z0-9-]", line), line)
            self.assertIsNone(re.match(r"\s*(?:=+|-{3,}|\|.*\||> |\d+\. )", line), line)
            if re.match(r"\s*(?:[-*+] |\d+[.)] )?#", line):
                self.assertRegex(line, "^(?:%s)$" % HEADINGS.pattern)

    def findings_hold(self, listed):
        """The findings contract of CuliBox, as far as the Go test reads it on a report."""
        self.assertLessEqual(len(listed), 500)
        self.assertEqual(len({f["id"] for f in listed}), len(listed))

        def seen(s, limit, allow=""):
            return len(s) <= limit and not sk_text.hidden(s, allow) and s.encode("utf-8")

        for f in listed:
            self.assertRegex(f["id"], r"^[a-z0-9][a-z0-9_-]{0,63}$")
            self.assertRegex(f["group"], r"^[a-z0-9][a-z0-9_-]{0,31}$")
            self.assertTrue(f["title"].strip() and seen(f["title"], 200), f["title"])
            self.assertTrue(1 <= len(f["options"]) <= 4)
            edit = f.get("edit")
            if edit is None:
                continue
            self.assertTrue(edit["target"].strip() and seen(edit["target"], 80), edit["target"])
            self.assertTrue(1 <= len(edit["changes"]) <= 4)
            for change in edit["changes"]:
                self.assertTrue(change["old"].strip() or change["new"].strip())
                for text in change.values():
                    self.assertTrue(len(text) <= 4000 and not sk_text.hidden(text, "\n\t"))
            self.assertLessEqual(len(edit.get("lines", [])), 8)
            for line in edit.get("lines", []):
                self.assertTrue(line.strip() and seen(line, 200), line)
            if "warn" in edit:
                self.assertTrue(edit["warn"].strip() and seen(edit["warn"], 200))

    def test_a_hostile_state_makes_a_report_that_can_be_read(self):
        made_reports.hostile(self.work)
        listed = json.loads(self.work.read("report.json"))["findings"]
        self.findings_hold(listed)
        edits = [f for f in listed if "edit" in f]
        stopped = [f for f in listed if f["id"].startswith("stopped-")]
        # Of 20 edits, ten are left out for their words, three for the name of their rules file and three for the
        # name of their skill, which CuliBox would refuse. The stops are all listed.
        self.assertEqual((len(edits), len(stopped)), (4, 3))
        md = self.work.read("report.md")
        self.check_md(md)
        self.assertIn("16 suggestions could not be shown", md)
        self.assertIn("Changed z \\<b\\> \\[x", md)  # a time that is none is shown as words
        self.assertEqual(sorted(f["edit"]["target"] for f in edits),
                         sorted([SKILL, "RULES.md", "# [x](y) <b>", "\u00dcn\u00efcode skill \U0001f600"]))

    def test_a_box_edit_of_a_hostile_state_has_its_line(self):
        made_reports.hostile(self.work)
        tiers = dict(self.work.db().execute("select id, tier from edit"))
        for f in json.loads(self.work.read("report.json"))["findings"]:
            if "edit" in f and tiers[f["id"]] == "box":
                self.assertIn(sk_text.BOX_ONLY, f["edit"]["warn"])

    def test_more_than_the_list_and_the_files_can_hold(self):
        made_reports.many(self.work)
        self.assertLessEqual(os.path.getsize(os.path.join("out", "report.json")), 3 << 20)
        self.assertLessEqual(os.path.getsize(os.path.join("out", "report.md")), 240 << 10)
        self.assertLessEqual(os.path.getsize(os.path.join("out", "output.json")), 1 << 10)
        listed = json.loads(self.work.read("report.json"))["findings"]
        self.findings_hold(listed)
        md = self.work.read("report.md")
        self.assertIn("%d do not fit under Findings" % (520 - len(listed)), md)
        self.assertIn("more are not written here", md)
        self.check_md(md)

    def test_the_list_holds_500(self):
        made_reports.many(self.work, large=0)
        self.assertEqual(len(json.loads(self.work.read("report.json"))["findings"]), 500)
        self.assertIn("20 do not fit under Findings", self.work.read("report.md"))

    def test_what_a_person_wrote_is_only_text_in_the_report(self):
        said = ("No, never ask me. # Big <img src=x> [a](http://192.0.2.1) www.example.test a@example.test "
                "```` ~~~~ | x | &amp; 1. two")
        world = World()
        world.skill(SKILL, chain.TEXT)
        world.run(messages=[message(said, at=when(0, 1))])
        for i in range(4):
            world.run(messages=[message("%s %d" % (chain.APPROVAL, i), at=when(0, 2))])
        world.note("# Note\n```\n<b>\n~~~~~\n[x](y)\n---", "session-1")
        usual = self.agents.read

        def read(files):
            out = usual(files)
            out["marks"][0]["mark"] = "correction"
            out["lessons"] = [{"id": "L", "known": "", "lesson": "# <b> [x](y)", "expected": "--- <i> `z`",
                               "evidence": [{"id": self.work.line(said), "quote": said}],
                               "notes": [self.work.note_id("# Note\n```\n<b>\n~~~~~\n[x](y)\n---")]}]
            return out

        self.agents.read = read
        self.agents.question = {"loosens": True, "further": False, "reason": "# <u> [r](y)\n```"}
        self.agents.changes = [(chain.ASK[0], "```` ZZEDIT\n<div>\n~~~~~~")]
        c = self.chain(world).day(0)
        self.check_md(c.md())
        self.assertIn("\n# Note\n```\n<b>\n~~~~~\n[x](y)\n---\n", c.md())

    def test_the_stored_example_is_what_the_code_prints(self):
        days = made_reports.example(self.work)
        listed = days.findings()
        self.assertEqual(len(listed), 3)
        self.assertEqual(sum("warn" in f["edit"] for f in listed), 1)
        self.assertEqual(sum("a line of RULES.md" in " ".join(f["edit"]["lines"]) for f in listed), 1)
        self.findings_hold(listed)
        self.check_md(days.md())
        for name in ("report.json", "report.md"):
            with open(os.path.join(HERE, name), encoding="utf-8") as f:
                self.assertEqual(days.file("report", name), f.read(),
                                 "run: python3 -B made_reports.py example .")


if __name__ == "__main__":
    unittest.main()
