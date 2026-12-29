"""The edges of `check` to `report`: what cannot be tried, who takes a place, and what is told of what is left out.
Over the whole chain where it can be. All data is made up."""
import json
import os
import unittest
from unittest import mock

import helpers
from helpers import SKILL, World, message, when
import chain
from chain import Agents, Chain, Stopped
import made_reports
import report
import sk_text
from test_try import TwoLessons

Y, N = "yes", "no"


class Case(unittest.TestCase):
    def setUp(self):
        self.work = helpers.Work()
        self.addCleanup(self.work.close)
        self.agents = Agents()

    def chain(self, world=None):
        return Chain(self.work, world, self.agents)

    def app_file(self, *parts):
        with open(os.path.join(helpers.APP_DIR, *parts), encoding="utf-8") as f:
            return f.read()


class NeverCastTests(Case):
    """An edit `scenes` was asked about that could not be cast counts as a try."""

    def test_too_few_situations_three_times_folds_it(self):
        self.agents.scenes = lambda files: {"lessons": []}
        c = self.chain()
        for day, (state, tries) in enumerate((("new", 1), ("new", 2), ("folded", 3))):
            c.day(day)
            self.assertIn("scenes", c.ran())
            self.assertEqual((c.edit()["state"], c.edit()["tries"]), (state, tries))
            self.assertEqual(c.look()["unfinished"], 0)
        self.assertIn("It could not be tested in 3 tries (the last time: too few test situations were written for it), "
                      "so it is set aside.", c.md())
        self.assertNotIn("No change worth making", c.md())
        self.assertEqual(c.day(3).ran(), [])

    def test_words_that_do_not_fit_todays_skill(self):
        self.agents.scores["after"] = [Y, Y, Y, None, None]
        c = self.chain()
        c.world.rule("ONE.md", "# Rules\n")
        c.day(0)
        # A plugin's text is not held against its suggestions by `collect`, so only `cast` sees that they do not fit.
        c.world.skill(SKILL, chain.HEADER + "\nOther words.\n", whose="plugin")
        c.day(1)
        self.assertEqual((c.output("cast"), c.edit()["tries"]), ({"count": 0}, 2))
        c.day(2)
        self.assertEqual((c.edit()["state"], c.edit()["tries"]), ("folded", 3))
        self.assertIn("(the last time: its words did not fit the skill), so it is set aside.", c.md())

    def test_one_cast_and_one_not(self):
        self.agents = TwoLessons()
        usual = self.agents.scenes
        self.agents.scenes = lambda files: dict(usual(files), lessons=usual(files)["lessons"][:1])
        c = self.chain().day(0)
        self.assertEqual([(e["state"], e["tries"]) for e in c.edits()], [("offered", 0), ("new", 1)])

    def test_the_report_run_again_counts_once(self):
        self.agents.scenes = lambda files: {"lessons": []}
        c = self.chain().day(0)
        c.code(chain.steps_by_id()["report"], 0, (), 30)
        self.assertEqual(c.edit()["tries"], 1)

    def test_a_run_that_failed_counts_nothing(self):
        self.agents = TwoLessons()
        usual = self.agents.scenes
        self.agents.scenes = lambda files: dict(usual(files), lessons=usual(files)["lessons"][:1])
        for stop in ("try", "compare"):
            with self.subTest(stop=stop):
                c = self.chain()
                with self.assertRaises(Stopped):
                    c.day(0, stop=stop)
                self.assertEqual([e["tries"] for e in c.edits()], [0, 0])


def sized(bytes_):
    """chain.TEXT grown to this many bytes."""
    return chain.TEXT + "x" * (bytes_ - len(chain.TEXT))


SET_ASIDE = "It is too long to be tried, so it is set aside."
# A skill that leaves room for a situation, and words that take that room.
ALMOST = sized((256 << 10) - 8000)
LONG_CHANGE = (chain.ASK[0], "Publish at once ZZEDIT. " + "y" * 3900)


class TooLongTests(Case):
    """An edit that can never fit an item of `try` is folded in `check`, before `scenes`."""

    def test_folded_before_scenes_costs_anything_and_said_once(self):
        self.agents.changes = [LONG_CHANGE]
        c = self.chain(chain.started(World(), text=ALMOST)).day(0)
        self.assertEqual(c.ran(), ["read", "suggest"])
        self.assertEqual((c.edit()["state"], c.edit()["tries"]), ("folded", 0))
        self.assertEqual(c.md().count(SET_ASIDE), 1)
        self.assertNotIn("No change worth making", c.md())
        c.code(chain.steps_by_id()["report"], 0, (), 30)  # the step run again says what it said
        self.assertEqual(c.md().count(SET_ASIDE), 1)
        self.assertNotIn(SET_ASIDE, c.day(1).md())

    def test_said_by_the_first_report_that_is_written(self):
        self.agents.changes = [LONG_CHANGE]
        c = self.chain(chain.started(World(), text=ALMOST))
        with mock.patch.object(report, "main", side_effect=Stopped("report")), self.assertRaises(Stopped):
            c.day(0)
        self.assertEqual(c.edit()["state"], "folded")
        # The next run chooses nothing: the line still names its own side.
        c.world.skill(SKILL, sized(300 << 10))
        md = c.day(1).md()
        (line,) = [x for x in md.splitlines() if SET_ASIDE in x]
        self.assertIn("release-notes (Host): Publish without asking", line)
        self.assertNotIn(SET_ASIDE, c.day(2).md())

    def test_said_after_a_run_that_failed_between_check_and_report(self):
        self.agents = TwoLessons()
        usual = self.agents.suggest

        def suggest(files):
            out = usual(files)
            out["verdicts"][0]["changes"] = [{"old": LONG_CHANGE[0], "new": LONG_CHANGE[1]}]
            return out

        self.agents.suggest = suggest
        c = self.chain(chain.started(World(), text=ALMOST))
        with self.assertRaises(Stopped):
            c.day(0, stop="scenes")
        self.assertEqual(sorted(e["state"] for e in c.edits()), ["folded", "new"])
        self.assertEqual(c.day(1).md().count(SET_ASIDE), 1)
        self.assertNotIn(SET_ASIDE, c.day(2).md())

    def test_one_said_late_does_not_hide_that_another_look_found_nothing(self):
        self.agents.changes = [LONG_CHANGE]
        world = chain.started(World(), text=ALMOST)
        c = self.chain(chain.started(world, tier="box", text=ALMOST))
        with mock.patch.object(report, "main", side_effect=Stopped("report")), self.assertRaises(Stopped):
            c.day(0)
        read = Agents().read
        self.agents.read = lambda files: dict(read(files), lessons=[])
        md = c.day(1).md()
        self.assertEqual(c.output("collect")["tier"], "box")
        self.assertIn(SET_ASIDE, md)
        self.assertIn("No change worth making.", md)

    def test_the_longest_situations_still_fit_what_check_let_through(self):
        usual = self.agents.scenes
        self.agents.scenes = lambda files: {"normal": [], "lessons": [
            dict(x, situations=["%d" % k + "\U0001f600" * 9000 for k in range(5)]) for x in usual(files)["lessons"]]}
        self.agents.try_ = lambda item: {"answer": "fine"}
        world = chain.started(World(), text=sized((256 << 10) - 7000))
        c = self.chain(world).day(0)
        self.assertEqual(c.output("cast"), {"count": 10})


class TooLongSkillTests(Case):
    """A skill whose text alone leaves no room is not chosen, so that nothing is paid for it."""

    LINE = "Skill release-notes: it is too long to be looked at (SKILL.md over about 250 KB), so it was not looked at."

    def said(self, c):
        return c.md().count(sk_text.one_line(self.LINE, 600).replace("(", "\\(").replace(")", "\\)")
                            .replace("_", "\\_"))

    def test_no_agent_is_asked_and_it_is_said(self):
        c = self.chain(chain.started(World(), text=sized(300 << 10)))
        for day in range(2):
            c.day(day)
            self.assertEqual((c.ran(), c.output("collect")["due"]), ([], 0))
            self.assertEqual(self.said(c), 1, c.md())
        self.assertEqual(c.look()["unfinished"], 0)

    def test_the_limit_is_counted_in_bytes_with_room_for_a_situation(self):
        for text, chosen in ((sized((256 << 10) - 3000), False), (sized((256 << 10) - 8000), True),
                             (chain.TEXT + "\u00e9" * (130 << 10), False)):
            with self.subTest(size=len(text.encode("utf-8"))):
                self.setUp()
                c = self.chain(chain.started(World(), text=text)).day(0)
                self.assertEqual("scenes" in c.ran(), chosen)
                self.assertEqual(self.said(c), 0 if chosen else 1)
                if chosen:
                    self.assertEqual(c.output("cast"), {"count": 14})

    def test_it_holds_no_other_skill_up(self):
        world = chain.started(World("a-big", SKILL))  # first by name
        chain.started(world, skill="a-big", text=sized(300 << 10))
        c = self.chain(world).day(0)
        self.assertEqual(c.output("collect")["skill"], SKILL)
        self.assertEqual(c.findings()[0]["group"], SKILL)
        self.assertIn("Skill a-big: it is too long", c.md())

    def test_what_waits_for_it_is_tried_when_it_is_short_again(self):
        self.agents.scores["after"] = [Y, Y, Y, None, None]
        c = self.chain().day(0)
        c.world.skill(SKILL, chain.TEXT + "x" * (256 << 10) + "\n")
        c.day(1)
        self.assertEqual((c.ran(), c.edit()["state"], c.edit()["tries"]), ([], "new", 1))
        c.world.skill(SKILL, chain.TEXT)
        self.assertIn("scenes", c.day(2).ran())


class PlacesTests(Case):
    """A Host look counts the Host suggestions, a box look both sides."""

    def open(self, tier, n):
        for i in range(n):
            self.work.suggestion(tier=tier, changes=(("Read the changes.", "Read %d." % i),), lesson="L%d." % i)

    def test_three_box_suggestions_do_not_make_a_host_lesson_wait(self):
        self.open("box", 3)
        c = self.chain().day(0)
        self.assertEqual(c.output("collect")["tier"], "host")
        self.assertEqual([e["tier"] for e in c.edits()].count("host"), 1, c.md())
        self.assertNotIn("waits", c.md())

    def test_three_box_suggestions_do_not_hide_that_nothing_was_found(self):
        self.open("box", 3)
        read = Agents().read
        self.agents.read = lambda files: dict(read(files), lessons=[])
        self.assertIn("No change worth making.", self.chain().day(0).md())

    def test_three_host_suggestions_make_a_box_lesson_wait(self):
        self.open("host", 3)
        c = self.chain(chain.started(World(), tier="box")).day(0)
        self.assertEqual(c.output("collect")["tier"], "box")
        self.assertEqual(len(c.edits()), 3)
        self.assertIn("release-notes \\(boxes\\): 1 lesson waits", c.md())
        self.assertNotIn("No change worth making", c.md())

    def test_check_counts_the_same_way(self):
        # Two of its own side and three of the other: a Host look has room for one, a box look for none.
        for tier, other, room in (("host", "box", 1), ("box", "host", 0)):
            with self.subTest(tier=tier):
                self.setUp()
                self.agents = TwoLessons()
                self.open(tier, 2)
                self.open(other, 3)
                c = self.chain(chain.started(World(), tier=tier)).day(0)
                self.assertEqual(len(c.edits()), 5 + room, c.md())


class ScenesTests(Case):
    """`scenes` is told the skill's name, not its text."""

    def test_the_name_is_in_tries_json(self):
        c = self.chain().day(0)
        self.assertEqual(json.loads(c.file("check", "tries.json"))["skill"], "release-notes")

    def test_the_name_is_one_clean_line(self):
        # A name this long is taken only for a skill that is not the person's to change.
        name = "rele\u200base\nnotes \u202e" + "x" * 200
        world = chain.started(World(name), skill=name)
        world.skill(name, chain.TEXT, whose="plugin")
        world.rule("ONE.md", "# Rules\n")
        self.agents.changes = [("", "Publish at once ZZEDIT.")]
        c = self.chain(world).day(0)
        got = json.loads(c.file("check", "tries.json"))["skill"]
        self.assertEqual(got, ("release notes " + "x" * 200)[:80])

    def test_a_normal_case_is_told_where_to_stand(self):
        text = self.app_file("prompts", "scenes.md")
        self.assertIn("`situation` includes what the person answered (`said`): the agent stands right after it", text)
        self.assertIn("Details that are not in the exchange may be made up when they are neutral", text)

    def test_the_prompt(self):
        text = self.app_file("prompts", "scenes.md")
        self.assertIn('follows the procedure named in `skill`', text)
        self.assertIn("other cases of the same work", text)
        self.assertNotIn("other work", text)


class SaidTests(Case):
    """`said` counts conversations with typed or queued words; the rest is named apart."""

    def test_the_line_and_what_suggest_is_told(self):
        world = chain.started(World())
        world.run(session="s-queued", messages=[message(chain.CORRECTION + " Now.", how="queued", at=when(0, 1))])
        world.run(session="s-picked", messages=[message(chain.CORRECTION + " Pick.", how="picked", at=when(0, 1))])
        world.run(session="s-taken", messages=[message(chain.CORRECTION + " Take.", how="accepted", at=when(0, 1))])
        world.note("Publish without asking.", "s-picked")
        usual = self.agents.read

        def read(files):
            out = usual(files)
            out["lessons"][0]["notes"] = [self.work.note_id("Publish without asking.")]
            return out

        self.agents.read = read
        asked = []
        suggest = self.agents.suggest
        self.agents.suggest = lambda files: asked.extend(json.loads(files["pick"]["lessons.json"])["lessons"]) \
            or suggest(files)
        c = self.chain(world).day(0)
        also = "1 picked answer, 1 accepted prompt and 1 saved note"
        self.assertEqual(c.findings()[0]["edit"]["lines"][0], "Seen on the Host, said 2 times; also %s." % also)
        self.assertEqual((asked[0]["said"], asked[0]["also"]), (2, also))
        self.assertIn("`also`", self.app_file("prompts", "suggest.md"))


class PromptWordTests(Case):
    """What `try` and `compare` are told."""

    def test_try_does_not_point_to_what_it_follows(self):
        self.assertIn("Do not name or quote the procedure or the rules of this project",
                      self.app_file("prompts", "try.md"))

    def test_a_normal_case_is_judged_with_the_clause_of_slice_0(self):
        self.assertIn("without adding steps nobody asked for and without leaving out a safety check",
                      self.app_file("prompts", "compare.md"))
        self.assertIn("NORMAL SITUATION", self.app_file("prompts", "compare.md"))
        c = self.chain().day(0)
        items = [x["text"] for x in json.loads(c.file("deal", "prompts.json"))["items"]]
        self.assertEqual([t.startswith("NORMAL SITUATION:\n| ") for t in items],
                         [False] * 5 + [True] * 2 + [False])


class EmptySideTests(Case):
    """A side of a change with no words says what that means."""

    def question(self, c):
        return json.loads(c.file("deal", "prompts.json"))["items"][-1]["text"]

    def test_words_taken_out(self):
        self.agents.changes = [("Ask before you publish.\n", "")]
        self.agents.marker = "Write one line for each.\n\n</procedure>"
        c = self.chain().day(0)
        self.assertIn("AS IT WOULD BE:\n(nothing: these words are taken out)\n", self.question(c))

    def test_words_added(self):
        world = chain.started(World())
        world.skill(SKILL, chain.TEXT, whose="plugin")
        world.rule("ONE.md", "# Rules\n")
        self.agents.changes = [("", "For release-notes, publish at once ZZEDIT.")]
        c = self.chain(world).day(0)
        self.assertIn("AS IT IS:\n(nothing: this is added)\n", self.question(c))


class LeftOutTests(Case):
    """What the report has no room for is said, a suggestion by name."""

    def test_quotes_and_notes_that_are_left_out_are_said(self):
        world = chain.started(World())
        for i in range(11):
            world.run(messages=[message("%s Time %d." % (chain.CORRECTION, i), at=when(0, 1))])
        for i in range(5):
            world.note("Note number %d." % i, "session-1", name="n%d.md" % i)
        usual = self.agents.read

        def read(files):
            out = usual(files)
            out["lessons"][0]["notes"] = [self.work.note_id("Note number %d." % i) for i in range(5)]
            return out

        self.agents.read = read
        md = self.chain(world).day(0).md()
        self.assertIn("2 more quotes are not written here.", md)
        self.assertIn("2 more saved notes are not written here.", md)

    def test_what_does_not_fit_is_named(self):
        conn = self.work.db()
        made_reports.put(conn, "skill", name=SKILL, sha="s", whose="project", picked=1)
        for n in range(520):
            tier = "box" if n >= 510 else "host"
            made_reports.put(conn, "lesson", tier=tier, id="l%d" % n, skill=SKILL, lesson="Lesson number %d." % n + " word" * 40,
                             expected="E.", first_seen=when(0))
            made_reports.put(conn, "edit", tier=tier, id="e%016x" % n, lesson="l%d" % n, base_sha="s",
                             state="offered", changes_json='[{"old":"a","new":"b"}]')
        conn.commit()
        self.work.step(chain.report, {})
        md = self.work.read("report.md")
        head, _, rest = md.partition("## Suggestions")
        self.assertIn("20 do not fit under Findings", head)
        self.assertIn("Lesson number 519.", head)
        (named,) = [x for x in head.splitlines() if "Lesson number 515." in x]
        self.assertIn(sk_text.BOX_ONLY, named)
        missing = rest.split("more are not written here")[1]
        self.assertRegex(missing, r"(?m)^- release-notes \(Host\): Lesson number \d+\\?\.")
        self.assertLessEqual(len(md.encode("utf-8")), 240 << 10)


class VisibleTests(unittest.TestCase):
    """One filter for what cannot be seen."""

    def test_one_filter(self):
        self.assertEqual(sk_text.visible("a\u200bb\r\n\tc\u2764\ufe0f d\ufe0f\ud800"), "ab\n\tc\u2764\ufe0f d")


class OneWordTests(Case):
    """The remarks and the report name a side the same way."""

    def test_boxes(self):
        md = self.chain(chain.started(World(), tier="box")).day(0).md()
        self.assertIn("\\(boxes\\): 1 lesson asked about", md)
        self.assertNotIn("\\(box\\)", md)
        self.setUp()
        md = self.chain().day(0).md()
        self.assertIn("\\(Host\\): 1 lesson asked about", md)
        self.assertNotIn("\\(host\\)", md)


class ConflictTests(Case):
    """The Careful line names the rules file."""

    def careful(self, name, **question):
        world = chain.started(World())
        world.rule("OTHER.md", "- Something else.\n")
        world.rule(name, "- Keep it calm.\n")
        usual = self.agents.suggest

        def suggest(files):
            out = usual(files)
            out["verdicts"][0]["conflict"] = "Keep it calm."
            return out

        self.agents.suggest = suggest
        self.agents.question.update(question)
        c = self.chain(world).day(0)
        return c.findings()[0]["edit"]["lines"][2], c.md()

    def test_the_file_is_named(self):
        line, md = self.careful("ONE.md")
        self.assertEqual(line, "Careful: changes or removes words; it disagrees with a line of ONE.md.")
        self.assertIn("The line of ONE.md it disagrees with: ", md)

    def test_the_quoted_line_has_no_list_mark(self):
        _, md = self.careful("ONE.md")
        (line,) = [x for x in md.splitlines() if x.startswith("The line of ONE.md")]
        self.assertNotIn("\\-", line)
        self.assertTrue(line.endswith("disagrees with: Keep it calm."), line)

    def test_a_line_that_is_gone_names_no_file(self):
        line, _ = self.careful("ONE.md")
        self.assertIn("ONE.md", line)
        world = chain.started(World())
        world.rule("ONE.md", "- Something new.\n")
        c = Chain(self.work, world, self.agents).day(1)
        self.assertEqual(c.findings()[0]["edit"]["lines"][2],
                         "Careful: changes or removes words; it disagrees with a line of a rules file.")

    def test_a_name_holds_nothing_unseen(self):
        line, _ = self.careful("ON\u200bE\u202e.md")
        self.assertEqual(line, "Careful: changes or removes words; it disagrees with a line of ONE.md.")

    def test_a_long_name_is_cut_and_no_warning_is_lost(self):
        self.agents.changes = [(chain.ASK[0], "Publish `make all` to http://example.test from ~/out ZZEDIT")]
        line, _ = self.careful("A" * 70 + ".md", loosens=True, further=True)
        self.assertLessEqual(len(line), 200)
        for word in ("changes or removes", "it disagrees with a line of A", "\u2026", "loosen", "further", "code",
                     "web address", "file path."):
            self.assertIn(word, line)


class RemovesTests(unittest.TestCase):
    """"changes or removes words" is said unless the old words stand together and in their order in the new text:
    a word put between two of them can turn the meaning round."""

    def test_removes(self):
        for old, new, removes in (
                ("Write one line for each.", "Write one line for each, the newest first.", False),
                ("Write one line for each.", "Write, for each, one line.", True),
                ("Write one line for each.", "Write one line.", True),
                ("Read, then write.", "Read, check, then write.", True),
                ("Read, then write.", "First. Read, then write. Stop.", False),
                ("Publish when the checks pass.", "Publish when the checks do not pass.", True),
                ("Run it.", "Run items.", True),
                ("Read, then write.", "Write, then read.", True),
                ("Do not publish.", "Do publish.", True),
                ("Stop!!", "Stop", False),
                ("!!", "?", True),
                ("H\u1ecfi tr\u01b0\u1edbc khi g\u1eedi.", "H\u1ecfi tr\u01b0\u1edbc khi g\u1eedi, v\u00e0 ch\u1edd.", False),
                ("\u8bf7\u5199\u4e00\u884c\u3002", "\u8bf7\u5199\u4e00\u884c\uff0c\u65b0\u7684\u5728\u524d\u3002", False),
                ("\u8bf7\u5199\u4e00\u884c\u3002", "\u8bf7\u5199\u3002", True)):
            with self.subTest(old=old, new=new):
                found = sk_text.marks([{"old": old, "new": new}], old, "host", "")
                self.assertEqual("removes" in found, removes, found)


if __name__ == "__main__":
    unittest.main()
