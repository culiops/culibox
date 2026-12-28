"""`pick`: what of `read`'s answer is kept, and which lessons `suggest` is asked about. All data is made up."""
import json
import os
import unicodedata
import unittest
from unittest import mock

import helpers
from helpers import SKILL, SKILL_TEXT, World, message, when
import pick
import sk_db
import sk_rules

SAY = "Please keep every line short."


def answer(marks=None, lessons=()):
    """An answer of `read`. With no marks said, `Case.pick` marks every message as a task."""
    out = {"lessons": list(lessons), "data_gaps": []}
    if marks is not None:
        out["marks"] = [{"id": i, "mark": m} for i, m in marks]
    return out


def lesson(text="Keep lines short.", evidence=(), notes=(), known="", expected="The lines are short."):
    return {"id": "L1", "known": known, "lesson": text, "expected": expected,
            "evidence": [{"id": i, "quote": q} for i, q in evidence], "notes": list(notes)}


class Case(unittest.TestCase):
    def setUp(self):
        self.work = helpers.Work()
        self.addCleanup(self.work.close)
        self.world = World()

    def start(self, *texts, day=0, tier="host", how="typed", session=None, before="Done?"):
        """A due look of one side: a run with these messages, four more runs, and `collect`."""
        run = self.world.run(tier=tier, day=day, session=session,
                             messages=[message(t, how=how, before=before, at=when(day, i + 1))
                                       for i, t in enumerate(texts)])
        for i in range(4):
            self.world.run(tier=tier, day=day, texts=("go on %d of %s day %d" % (i, tier, day),))
        got = self.work.collect(self.world, day)
        self.assertEqual((got["due"], got["tier"]), (1, tier))
        return run

    def pick(self, read, day=0):
        if isinstance(read, dict) and "marks" not in read:
            given = sk_db.given(self.work.db(), "%016x" % (day + 1))["lines"]
            read = dict(read, marks=[{"id": i, "mark": "task"} for i in given])
        return self.work.step(pick, {"read": read}, day=day)

    def asked(self):
        return json.loads(self.work.read("lessons.json"))["lessons"]

    def rows(self, sql):
        return [tuple(r) for r in self.work.db().execute(sql)]


class MarkTests(Case):
    def test_every_message_gets_its_mark_and_those_without_are_listed(self):
        self.start("No, shorter.", "Always shorter please.")
        a, b = self.work.line("No, shorter."), self.work.line("Always shorter please.")
        self.pick(answer(marks=[(a, "correction"), (a, "task")]))
        self.assertEqual(self.rows("select mark from line where id in ('%s', '%s') order by id" % (a, b)),
                         [("correction",), ("",)])
        said = self.work.remarks()
        self.assertIn("release-notes (Host): 5 messages got no mark: ", said)
        self.assertIn(b, said)
        self.assertNotIn(a + ",", said)

    def test_ids_that_were_not_given_are_dropped_and_counted(self):
        self.start("No, shorter.")
        a = self.work.line("No, shorter.")
        read = answer(marks=[(a, "wish"), ("r9999.m1", "wish"), (a + " ", "wish")])
        read["marks"].append({"id": a, "mark": "praise"})
        read["marks"].append("not a mark")
        self.pick(read)
        self.assertEqual(self.rows("select mark from line where id = '%s'" % a), [("wish",)])
        self.assertIn("release-notes (Host): 2 marks were for messages that were not asked about.", self.work.remarks())
        self.assertNotIn("r9999", self.work.remarks())

    def test_an_answer_that_marks_nothing_is_no_answer(self):
        self.start(SAY)
        a = self.work.line(SAY)
        for marks in ([], [("r9999.m1", "wish")], [(a, "praise")]):
            with self.subTest(marks=marks):
                self.assertEqual(self.pick(answer(marks=marks, lessons=[lesson(evidence=[(a, "line short")])])),
                                 {"lessons": 0})
                self.assertTrue(self.work.unanswered())
                self.assertEqual(self.rows("select count(*) from lesson"), [(0,)])
        self.assertIn("release-notes (Host): what was said was not read this time.", self.work.remarks())
        self.assertNotIn("got no mark", self.work.remarks())

    def test_the_other_side_is_not_marked(self):
        self.world.run(tier="box", texts=("said in a box",))
        self.start("said on the host")
        box = self.work.line("said in a box")
        self.pick(answer(marks=[(box, "correction")], lessons=[lesson(evidence=[(box, "said in a box")])]))
        self.assertEqual(self.rows("select mark from line where id = '%s'" % box), [("",)])
        self.assertEqual(self.rows("select count(*) from lesson"), [(0,)])


class QuoteTests(Case):
    def quotes(self):
        return [r[0] for r in self.work.db().execute("select quote from evidence order by rowid")]

    def heard(self, text, *quotes, before="Done?"):
        self.start(text, before=before)
        a = self.work.line(text)
        self.pick(answer(lessons=[lesson(evidence=[(a, q) for q in quotes])]))
        return self.quotes()

    def test_white_space_and_unicode_form_are_folded(self):
        text = unicodedata.normalize("NFD", "Đừng viết dài,\n  viết ngắn thôi.")
        quote = unicodedata.normalize("NFC", "Đừng viết dài, viết ngắn")
        self.assertNotEqual(text, unicodedata.normalize("NFC", text))
        self.assertEqual(self.heard(text, quote), [quote])
        self.assertEqual(len(self.asked()), 1)

    def test_a_word_changed_is_no_quote(self):
        self.assertEqual(self.heard("Do not publish it.", "Do publish it.", "do not publish", "", "   ", "."), [])
        self.assertEqual(self.rows("select count(*) from lesson"), [(0,)])
        self.assertIn("release-notes (Host): 5 quotes were not the person's words and were dropped.",
                      self.work.remarks())

    def test_the_agents_words_are_no_quote(self):
        self.assertEqual(self.heard("Yes.", "Publish everything", before="Publish everything, then?"), [])

    def test_a_quote_does_not_cut_a_character(self):
        # Thai: the tone mark belongs to the letter before it. Hindi: a virama joins the two consonants.
        self.assertEqual(self.heard("ไม่ กี่ บรรทัด क्षमा", "กี", "क्", "बरรทัด"), [])
        self.assertEqual(self.heard("ไม่ กี่ บรรทัด ok", "กี่ บรรทัด"), ["กี่ บรรทัด"])

    def test_a_quote_starts_and_ends_at_a_word(self):
        said = "That is unsafe. Do not republish it, 2026"
        self.assertEqual(self.heard(said, "safe", "publish it", "e", "t", "at is un", "publish it, 2026",
                                    "Do not republish it, 202"), [])
        self.assertEqual(self.heard(said + " ok", "That is unsafe", "Do not republish it", "republish it, 2026"),
                         ["That is unsafe", "Do not republish it", "republish it, 2026"])

    def test_a_hyphen_or_an_apostrophe_is_inside_a_word(self):
        self.assertEqual(self.heard("Do not re-publish it now, don't ask twice", "publish it now", "t ask twice",
                                    "Do not re-", "don\u2019t ask", "Do not re", "now, don"), [])

    def test_a_quote_is_not_too_short_unless_it_is_the_whole_message(self):
        self.assertEqual(self.heard("it is not safe to go on", "not safe", "safe", "to go on", "it is"),
                         ["not safe", "to go on", "it is"])  # two words are enough
        self.setUp()
        self.assertEqual(self.heard("please publish the released notes", "publish", "released", "please", "notes"),
                         ["released"])  # one word needs 8 characters
        self.setUp()
        self.assertEqual(self.heard("please say - no to that", "- no", "say - no"), ["say - no"])  # a dash is no word
        self.setUp()
        for said, quote in (("ok go", "ok go"), ("  Stop! ", "Stop"), ("no.", "no.")):
            with self.subTest(said=said):
                self.setUp()
                self.assertEqual(self.heard(said, quote), [quote])
        self.setUp()
        self.assertEqual(self.heard("ok go", "k", "ok", "go"), [])

    def test_two_words_are_enough_in_any_language(self):
        for said, quote in (("câu này bớt chữ đi", "bớt chữ"), ("다음부터는 묻지 마세요 제발", "묻지 마세요")):
            with self.subTest(quote=quote):
                self.setUp()
                self.assertEqual(self.heard(said, quote, quote.split()[0]), [quote])

    def test_an_elided_word_leaves_the_next_one_whole(self):
        for said in ("l'agent ne doit pas publier", "l\u2019agent ne doit pas publier"):
            with self.subTest(said=said):
                self.setUp()
                self.assertEqual(self.heard(said, "agent ne doit pas", "gent ne doit pas"), ["agent ne doit pas"])
        self.setUp()
        self.assertEqual(self.heard("do not tell l'agent that", "do not tell l", "do not tell l'"), [])
        self.setUp()
        self.assertEqual(self.heard("n'envoie pas l'SMS tout seul", "SMS tout seul"), ["SMS tout seul"])

    def test_the_tail_of_an_english_word_is_no_word(self):
        said = "don't stop, we'll see about it, isn't it done, you've been told, I'm sure it's fine, he'd go, we're in"
        self.assertEqual(self.heard(said, "t stop", "ll see about", "t it done", "ve been told", "m sure", "s fine",
                                    "d go", "re in"), [])

    def test_the_prompt_says_what_is_enough(self):
        with open(os.path.join(helpers.APP_DIR, "prompts", "read.md"), encoding="utf-8") as f:
            self.assertIn("at least 2 words, or 8 characters, or the whole message", f.read())

    def test_vietnamese_in_both_forms(self):
        for form in ("NFC", "NFD"):
            with self.subTest(form=form):
                self.setUp()
                said = unicodedata.normalize(form, "Đừng hỏi lại nữa nhé")
                other = "NFD" if form == "NFC" else "NFC"
                quotes = [unicodedata.normalize(other, q) for q in ("Đừng hỏi lại", "ừng hỏi lại", "Đừng hỏi lạ",
                                                                     "hỏi lại nữa nhé")]
                self.assertEqual(self.heard(said, *quotes),
                                 [unicodedata.normalize("NFC", q) for q in ("Đừng hỏi lại", "hỏi lại nữa nhé")])

    def test_scripts_without_spaces_have_no_word_boundary(self):
        self.assertEqual(self.heard("请不要自动发布版本说明", "不要自动发布", "发布"), ["不要自动发布"])
        self.setUp()
        self.assertEqual(self.heard("อย่าเผยแพร่โดยไม่ถาม", "เผยแพร่โดยไม่"), ["เผยแพร่โดยไม่"])

    def test_a_short_quote_does_not_lift_a_paste_over_the_bar(self):
        paste = "ok " + "the log says it broke " * 60
        self.start(paste, "ok go")
        out = self.pick(answer(lessons=[lesson(evidence=[(self.work.line(paste), "the log says it broke"),
                                                         (self.work.line("ok go"), "k")])]))
        self.assertEqual(out, {"lessons": 0})

    def test_a_long_quote_is_cut_between_characters(self):
        text = "a" * 299 + "é" + "\u0301" * 3 + " and more"
        got = self.heard(text, text)
        self.assertEqual(len(got), 1)
        self.assertLessEqual(len(got[0]), 300)
        self.assertEqual(got[0], "a" * 299)


class BarTests(Case):
    def judged(self, how="typed", text=SAY, note=False):
        self.start(text, how=how, session="s1")
        if note:
            self.world.note("Keep it short.", "s1")
            self.work.collect(self.world, 0)
        a = self.work.line(text)
        notes = [self.work.note_id("Keep it short.")] if note else []
        out = self.pick(answer(lessons=[lesson(evidence=[(a, "keep every line short")], notes=notes)]))
        return out["lessons"]

    def test_typed_and_queued_words_are_enough(self):
        for how in ("typed", "queued"):
            with self.subTest(how=how):
                self.setUp()
                self.assertEqual(self.judged(how), 1)
                self.assertNotIn("heard once", self.work.remarks())

    def test_what_is_picked_accepted_or_unknown_only_supports(self):
        for how in ("picked", "accepted", "unknown"):
            with self.subTest(how=how):
                self.setUp()
                self.assertEqual(self.judged(how), 0)
                lesson_id = self.rows("select id from lesson")[0][0]
                self.assertIn("release-notes (Host): heard once, not enough: %s." % lesson_id, self.work.remarks())
                self.assertEqual(self.work.value("under_bar"), [lesson_id])

    def test_a_note_alone_is_not_enough(self):
        self.start("go", session="s1")
        self.world.note("Keep it short.", "s1")
        self.work.collect(self.world, 0)
        out = self.pick(answer(lessons=[lesson(notes=[self.work.note_id("Keep it short."), "n0000000000000000"])]))
        self.assertEqual(out["lessons"], 0)
        self.assertIn("heard once, not enough", self.work.remarks())
        self.assertEqual(self.rows("select how, quote from evidence"), [("note", "")])

    def test_a_long_paste_only_supports(self):
        for length, want in ((sk_rules.TYPED_CHARS, 1), (sk_rules.TYPED_CHARS + 1, 0)):
            with self.subTest(length=length):
                self.setUp()
                self.assertEqual(self.judged(text="keep every line short " + "x" * (length - 22)), want)

    def test_the_length_is_of_the_composed_text(self):
        text = unicodedata.normalize("NFD", "keep every line short " + "ố" * 900)
        self.assertGreater(len(text), sk_rules.TYPED_CHARS)
        self.assertEqual(self.judged(text=text), 1)

    def test_later_typed_words_lift_an_old_lesson_over_the_bar(self):
        self.assertEqual(self.judged("picked"), 0)
        self.work.end_look(0)
        self.start("keep every line short, I mean it", day=8)
        old = self.rows("select id from lesson")[0][0]
        a = self.work.line("keep every line short, I mean it")
        out = self.pick(answer(lessons=[lesson("Other words.", known=old, evidence=[(a, "keep every line short")])]),
                        day=8)
        self.assertEqual(out["lessons"], 1)
        self.assertEqual(self.rows("select id, lesson from lesson"), [(old, "Keep lines short.")])
        self.assertEqual((self.asked()[0]["said"], self.asked()[0]["also"]), (1, "1 picked answer"))


class LessonTests(Case):
    def test_known_joins_only_a_lesson_of_the_same_side(self):
        conn = self.work.db()
        conn.execute("insert into lesson(tier, id, skill, lesson, expected, first_seen) values "
                     "('box', 'lbox', ?, 'Box words.', 'x', ?)", (SKILL, when(0)))
        conn.commit()
        self.start(SAY)
        a = self.work.line(SAY)
        self.pick(answer(lessons=[lesson(known="lbox", evidence=[(a, "line short")]),
                                  lesson("Another.", known="lnowhere", evidence=[(a, "every line")])]))
        self.assertEqual(self.rows("select tier, lesson from lesson order by rowid"),
                         [("box", "Box words."), ("host", "Keep lines short."), ("host", "Another.")])
        self.assertIn("release-notes (Host): 2 lessons named a known lesson that is not one of these.",
                      self.work.remarks())
        self.assertNotIn("lbox", self.work.remarks() + self.work.read("lessons.json"))

    def test_evidence_that_was_not_asked_about_is_counted(self):
        self.start(SAY)
        a = self.work.line(SAY)
        self.pick(answer(lessons=[lesson(evidence=[(a, "line short"), ("r9999.m1", "line short")],
                                         notes=["n0000000000000000"])]))
        self.assertIn("release-notes (Host): 2 pieces of evidence named what was not asked about.", self.work.remarks())
        self.assertNotIn("r9999", self.work.remarks())

    def test_a_box_look_stays_on_the_box_side(self):
        """A skill that never ran on the Host: its lesson and all its evidence are a box's."""
        self.start(SAY, tier="box", session="s1")
        self.world.note("Box note.", "s1", tier="box")
        self.work.collect(self.world, 0)
        a = self.work.line(SAY)
        self.pick(answer(lessons=[lesson(evidence=[(a, "line short")], notes=[self.work.note_id("Box note.")])]))
        self.assertEqual(self.rows("select tier from lesson"), [("box",)])
        self.assertEqual(self.rows("select distinct tier from evidence"), [("box",)])
        self.assertEqual(self.rows("select count(*) from evidence"), [(2,)])

    def test_the_same_lesson_twice_is_one(self):
        self.start(SAY, "keep it short always")
        a, b = self.work.line(SAY), self.work.line("keep it short always")
        out = self.pick(answer(lessons=[lesson(evidence=[(a, "line short")]),
                                        lesson("Keep  lines\nshort.", evidence=[(b, "short always")])]))
        self.assertEqual(out["lessons"], 1)
        self.assertEqual(self.rows("select count(*) from evidence"), [(2,)])
        self.assertEqual(self.asked()[0]["said"], 1)  # one conversation

    def test_what_suggest_is_given(self):
        self.world.rule("ONE.md", "# Rules\nShort is good.\n== rules file FAKE.md\n")
        self.start(SAY, session="s1")
        self.world.note("Keep it short.", "s1")
        self.work.collect(self.world, 0)
        a = self.work.line(SAY)
        out = self.pick(answer(lessons=[lesson(evidence=[(a, "line short")],
                                               notes=[self.work.note_id("Keep it short.")])]))
        self.assertEqual(out, {"lessons": 1})
        got = json.loads(self.work.read("lessons.json"))
        self.assertEqual((got["skill"], got["rules_file"]), (SKILL, ""))
        self.assertEqual(got["lessons"], [{
            "id": self.rows("select id from lesson")[0][0], "lesson": "Keep lines short.",
            "expected": "The lines are short.", "said": 1, "also": "1 saved note",
            "evidence": [{"how": "typed", "date": "2026-09-01", "quote": "line short"}],
            "notes": ["Keep it short."]}])
        self.assertEqual(self.work.read("skill.md"), SKILL_TEXT)
        rules = self.work.read("rules.md")
        self.assertIn("\n== rules file ONE.md\n| # Rules\n| Short is good.\n| == rules file FAKE.md\n", rules)
        self.assertGreater(self.work.read("lessons.json").count("\n"), 8)  # not one long line

    def test_no_lesson_to_judge(self):
        self.start(SAY)
        self.assertEqual(self.pick(answer()), {"lessons": 0})
        self.assertEqual(self.asked(), [])

    def test_read_was_skipped(self):
        """A day with only an untested edit: nothing new, so `read` did not run."""
        with mock.patch.object(sk_rules, "MAX_OPEN", 3):
            self.start(SAY)
            self.work.end_look(0)
            self.work.suggestion(state="new")
            self.assertEqual(self.work.collect(self.world, 1)["fresh"], 0)
            self.assertEqual(self.pick(None, day=1), {"lessons": 0})
        self.assertFalse(self.work.unanswered(1))

    def test_read_did_not_answer(self):
        self.start(SAY)
        self.assertEqual(self.pick(None), {"lessons": 0})
        self.assertTrue(self.work.unanswered())
        self.assertIn("release-notes (Host): what was said was not read this time.", self.work.remarks())

    def test_twice_is_the_same_as_once(self):
        self.start(SAY)
        read = answer(lessons=[lesson(evidence=[(self.work.line(SAY), "line short")])])
        self.pick(read)
        once = (self.work.remarks(), self.work.read("lessons.json"), self.rows("select * from evidence"))
        self.pick(read)
        self.assertEqual((self.work.remarks(), self.work.read("lessons.json"), self.rows("select * from evidence")),
                         once)


class AgainTests(Case):
    """A lesson that already has a suggestion."""

    def judged(self, day, text, changes_answered=None):
        self.start(text, day=day)
        out = self.pick(answer(lessons=[lesson(evidence=[(self.work.line(text), "line short")])]), day=day)
        return out["lessons"]

    def test_an_open_suggestion_needs_no_words(self):
        self.start(SAY)
        self.work.suggestion(lesson="Keep lines short.")
        self.assertEqual(self.pick(answer(lessons=[lesson(evidence=[(self.work.line(SAY), "line short")])])),
                         {"lessons": 0})
        self.assertEqual(self.rows("select count(*) from evidence"), [(1,)])

    def test_turned_down_it_returns_only_with_a_newer_run(self):
        self.assertEqual(self.judged(0, SAY), 1)
        edit = self.work.suggestion(lesson="Keep lines short.")
        self.work.end_look(0)
        conn = self.work.db()
        conn.execute("update edit set state = 'answered', answer = 'no', answered_at = ? where id = ?",
                     (when(5), edit))
        conn.commit()
        # A run from before the answer, read only now.
        older = "keep every line short, said before"
        self.world.run(day=3, texts=(older,))
        for i in range(4):
            self.world.run(day=8, texts=("go %d" % i,))
        self.work.collect(self.world, 9)
        self.assertEqual(self.pick(answer(lessons=[lesson(evidence=[(self.work.line(older), "line short")])]), day=9),
                         {"lessons": 0})
        self.assertIn("1 lesson you answered before was not said again in a newer run", self.work.remarks(9))
        self.work.end_look(9)
        self.assertEqual(self.judged(17, "keep every line short, again"), 1)
        self.assertEqual(self.asked()[0]["refused_before"],
                         [[{"old": "Ask before you publish.", "new": "Publish."}]])

    def test_a_pick_in_a_newer_run_does_not_bring_it_back(self):
        self.judged(0, SAY)
        edit = self.work.suggestion(lesson="Keep lines short.")
        self.work.end_look(0)
        conn = self.work.db()
        conn.execute("update edit set state = 'answered', answer = 'no', answered_at = ? where id = ?",
                     (when(5), edit))
        conn.commit()
        self.start("keep every line short, picked", day=8, how="picked")
        line = self.work.line("keep every line short, picked")
        self.assertEqual(self.pick(answer(lessons=[lesson(evidence=[(line, "line short")])]), day=8), {"lessons": 0})

    def test_a_rework_goes_with_its_first_edit_and_the_failed_answer(self):
        for state in ("no_effect", "worse"):
            with self.subTest(state=state):
                self.setUp()
                self.start(SAY)
                edit = self.work.suggestion(lesson="Keep lines short.", state=state, line=self.work.line(SAY))
                conn = self.work.db()
                conn.execute("update edit set failed_answer = 'A very long answer.' where id = ?", (edit,))
                conn.commit()
                self.assertEqual(self.pick(None), {"lessons": 1})
                got = self.asked()[0]
                self.assertEqual(got["first_edit"], [{"old": "Ask before you publish.", "new": "Publish."}])
                self.assertEqual(got["failed_answer"], "A very long answer.")

    def test_one_rewritten_already_is_not_asked_about(self):
        self.start(SAY)
        self.work.suggestion(lesson="Keep lines short.", state="no_effect", rewrites=1, line=self.work.line(SAY))
        self.assertEqual(self.pick(None), {"lessons": 0})


class WaitTests(Case):
    def test_three_open_and_a_new_lesson_waits(self):
        self.start(SAY)
        edits = [self.work.suggestion(lesson="open %d" % i,
                                      changes=(("Ask before you publish.", "Publish %d." % i),)) for i in range(3)]
        read = answer(lessons=[lesson(evidence=[(self.work.line(SAY), "line short")])])
        self.assertEqual(self.pick(read), {"lessons": 0})
        self.assertIn("release-notes (Host): 1 lesson waits: 3 suggestions are open already.", self.work.remarks())
        self.work.end_look(0)
        conn = self.work.db()
        conn.execute("update edit set state = 'answered', answer = 'no', answered_at = ? where id = ?",
                     (when(1), edits[0]))
        conn.commit()
        self.start("something else", day=8)
        self.assertEqual(self.pick(answer(), day=8), {"lessons": 1})  # it was not forgotten
        self.assertEqual(self.asked()[0]["lesson"], "Keep lines short.")

    def test_no_more_than_a_bounded_number_at_once(self):
        self.start(SAY)
        a = self.work.line(SAY)
        read = answer(lessons=[lesson("Lesson %d." % i, evidence=[(a, "line short")]) for i in range(60)])
        self.assertEqual(self.pick(read), {"lessons": sk_rules.MAX_JUDGED})
        self.assertEqual(self.rows("select count(*) from lesson"), [(sk_rules.MAX_LESSONS,)])
        said = self.work.remarks()
        self.assertIn("%d lessons of the answer were over the limit" % (60 - sk_rules.MAX_LESSONS), said)
        self.assertIn("%d lessons wait for a later look." % (sk_rules.MAX_LESSONS - sk_rules.MAX_JUDGED), said)


class OthersSkillTests(Case):
    """A plugin's skill, or a Library one: the words are a rule for the project's rules file."""

    def asked_for(self, whose, rules=()):
        self.world.skill(SKILL, whose=whose)
        for name, text in rules:
            self.world.rule(name, text)
        self.start(SAY)
        return self.pick(answer(lessons=[lesson(evidence=[(self.work.line(SAY), "line short")])]))

    def test_the_rules_file_is_named(self):
        rules = [("ONE.md", "See TWO.md\n"), ("TWO.md", "# Rules\nThe long one.\n")]
        self.assertEqual(self.asked_for("plugin", rules), {"lessons": 1})
        self.assertEqual(json.loads(self.work.read("lessons.json"))["rules_file"], "TWO.md")

    def test_no_rules_file_and_no_suggestion(self):
        self.assertEqual(self.asked_for("plugin"), {"lessons": 0})
        self.assertIn("release-notes (Host): it is not yours to change and this project has no rules file, "
                      "so nothing is suggested.", self.work.remarks())

    def test_the_persons_own_skill_is_edited(self):
        """"library" is a copy from this machine: CuliBox tells every other Library skill as a plugin's."""
        for whose in ("linked", "library", "person"):
            with self.subTest(whose=whose):
                self.setUp()
                self.assertEqual(self.asked_for(whose, [("ONE.md", "x\n")]), {"lessons": 1})
                self.assertEqual(json.loads(self.work.read("lessons.json"))["rules_file"], "")


class NameTests(Case):
    def test_a_name_a_finding_cannot_hold(self):
        name = "n" * (sk_rules.TARGET_CHARS + 1)
        self.world = World(name)
        for _ in range(5):
            self.world.run(name, texts=("keep every line short %d" % len(self.world.runs),))
        self.assertEqual(self.work.collect(self.world, 0)["due"], 1)
        line = self.work.line("keep every line short 0")
        out = self.pick(answer(lessons=[lesson(evidence=[(line, "line short")])]))
        self.assertEqual(out, {"lessons": 0})
        self.assertIn("its name is too long for a suggestion", self.work.remarks())


class HostileTests(Case):
    def test_any_shape_is_survived(self):
        self.start(SAY)
        a = self.work.line(SAY)
        for read in ([], "text", 5, {}, {"marks": "no", "lessons": {"a": 1}},
                     {"marks": [None, {"id": [1], "mark": {}}], "lessons": [None, 7, {"evidence": "x"}, {
                         "lesson": 5, "expected": [], "known": {}, "evidence": [None, {"id": 3}], "notes": 9}]},
                     {"lessons": [lesson("\ud800", evidence=[(a, "\ud800")], known=["x"])]},
                     {"lessons": [lesson("y" * 100000, evidence=[(a, "line short")] * 1000, notes=["n"] * 1000)]}):
            with self.subTest(read=repr(read)[:60]):
                self.pick(read)
                self.assertNotIn("yyyy", self.work.said)
        self.assertLess(len(self.work.read("lessons.json")), 20000)

    def test_what_cannot_be_seen_is_taken_out_of_a_lesson(self):
        self.start(SAY)
        self.pick(answer(lessons=[lesson("Keep\u202e it\u200b short\r\n\x07now.",
                                         evidence=[(self.work.line(SAY), "line short")])]))
        self.assertEqual(self.rows("select lesson from lesson"), [("Keep it short now.",)])

    def test_no_words_of_anyone_are_printed_or_said(self):
        self.start(SAY, how="picked", before="SECRETAGENT?")
        a = self.work.line(SAY)
        self.pick(answer(marks=[(a, "wish")], lessons=[lesson("SECRETLESSON", evidence=[(a, "keep every line")]),
                                                       lesson("x", evidence=[(a, "SECRETQUOTE")])]))
        said = self.work.said + self.work.remarks()
        for word in ("SECRET", "keep every line", "Keep every"):
            self.assertNotIn(word, said)


if __name__ == "__main__":
    unittest.main()
