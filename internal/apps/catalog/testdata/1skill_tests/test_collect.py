import contextlib
import io
import json
import os
import re
import sqlite3
import unittest
from unittest import mock

import helpers
from helpers import SKILL, World, message, when
import collect
import sk_db
import sk_io
import sk_rules

COLUMNS = {
    "app_run": "run_id key value",
    "change": "tier edit at old_sha",
    "edit": "tier id lesson changes_json base_sha state tries rewrites tries_json failed_answer marks_json conflict "
            "offered_at answer answered_at why box_text target was_json",
    "evidence": "tier lesson line note quote how session",
    "lesson": "tier id skill lesson expected first_seen pending",
    "line": "tier id run how before text at mark covered",
    "look": "skill tier last_look last_chosen unfinished stopped went_on",
    "meta": "key value",
    "note": "tier id name sha skill session text first_seen covered",
    "rule": "n name body box_may_write",
    "run": "tier id skill session start text_sha messages interrupts refused left_out unread covered",
    "skill": "name sha whose picked box_may_write",
    "skill_file": "name sha",
    "text": "sha skill first_seen body",
}
TIERED = ("change", "edit", "evidence", "lesson", "line", "look", "note", "run")


def count(conn, table, where="1", args=()):
    return conn.execute("select count(*) from %s where %s" % (table, where), args).fetchone()[0]


class Case(unittest.TestCase):
    def setUp(self):
        self.work = helpers.Work()
        self.addCleanup(self.work.close)
        self.world = World()

    def day(self, day, **kw):
        return self.work.collect(self.world, day, **kw)

    def runs(self, n, skill=SKILL, tier="host", day=0):
        for i in range(n):
            self.world.run(skill, tier, day, texts=("%s run %d of day %d" % (tier, len(self.world.runs), day),))


class MigrateTests(unittest.TestCase):
    def test_the_tables(self):
        with helpers.Work() as work:
            conn = work.db()
            names = [r[0] for r in conn.execute("select name from sqlite_master where type = 'table' order by name")]
            self.assertEqual(names, sorted(COLUMNS))
            for table, want in COLUMNS.items():
                info = list(conn.execute("pragma table_info(%s)" % table))
                self.assertEqual([r[1] for r in info], want.split(), table)

    def test_twice_is_the_same_as_once(self):
        with helpers.Work() as work:
            conn = work.db()

            def all_of_it():
                return [tuple(r) for r in conn.execute("select type, name, sql from sqlite_master order by name")] + \
                    [tuple(r) for r in conn.execute("select key, value from meta")] + \
                    [tuple(r) for r in conn.execute("select name, sha from skill")]

            conn.execute("insert into skill(name, sha) values ('release-notes', 'abc')")
            conn.commit()
            once = all_of_it()
            sk_db.migrate(conn)
            self.assertEqual(all_of_it(), once)

    def test_a_newer_state_is_refused(self):
        with helpers.Work() as work:
            conn = work.db()
            conn.execute("update meta set value = '99' where key = 'schema_version'")
            conn.commit()
            with self.assertRaises(RuntimeError):
                sk_db.migrate(conn)


class TierTests(Case):
    def test_every_record_of_a_look_has_its_tier_and_no_other(self):
        conn = self.work.db()
        for table in TIERED:
            sql = conn.execute("select sql from sqlite_master where name = ?", (table,)).fetchone()[0]
            self.assertIn("check(tier in ('host', 'box'))", sql, table)

    def test_evidence_cannot_join_the_two_sides(self):
        self.world.run(tier="box", session="s-box")
        self.world.note("from a box", "s-box", tier="box")
        self.day(0)
        conn = self.work.db()
        line = conn.execute("select id from line where tier = 'box'").fetchone()[0]
        note = conn.execute("select id from note where tier = 'box'").fetchone()[0]
        conn.execute("insert into lesson(tier, id, skill, lesson, expected, first_seen) values "
                     "('host', 'l1', ?, 'x', 'y', ?)", (SKILL, when(0)))
        for column, value in (("line", line), ("note", note)):
            with self.assertRaises(sqlite3.IntegrityError, msg=column):
                conn.execute("insert into evidence(tier, lesson, %s, quote, how, session) values "
                             "('host', 'l1', ?, 'q', 'typed', 's')" % column, (value,))
        with self.assertRaises(sqlite3.IntegrityError):  # nor a box edit of a Host lesson
            conn.execute("insert into edit(tier, id, lesson, changes_json, base_sha, state) values "
                         "('box', 'e1', 'l1', '[]', '', 'new')")

    def test_a_line_has_the_tier_of_its_run_and_a_note_its_own(self):
        self.world.run(tier="host", session="s-host", texts=("typed on the host",))
        self.world.run(tier="box", session="s-box", texts=("typed in a box",))
        self.world.note("kept on the host", "s-host", tier="host")
        self.world.note("kept in a box", "s-box", tier="box")
        self.world.note("of a box, from a host session", "s-host", tier="box")
        self.day(0)
        conn = self.work.db()
        self.assertEqual(sorted(tuple(r) for r in conn.execute("select tier, text from line")),
                         [("box", "typed in a box"), ("host", "typed on the host")])
        self.assertEqual(sorted(tuple(r) for r in conn.execute("select tier, text from note")),
                         [("box", "kept in a box"), ("box", "of a box, from a host session"),
                          ("host", "kept on the host")])

    def test_a_box_cannot_move_a_host_note_to_its_skill(self):
        self.world.skill("deploy")
        self.world.run(SKILL, "host", session="s1")
        self.world.run("deploy", "box", session="s1")  # a box writes any session id it likes
        self.world.note("kept on the host", "s1", tier="host")
        self.day(0)
        self.assertEqual([tuple(r) for r in self.work.db().execute("select tier, skill from note")], [("host", SKILL)])

    def test_an_unknown_tier_counts_as_box(self):
        self.world.run(tier="Host")
        self.day(0)
        self.assertEqual(self.work.db().execute("select tier from run").fetchone()[0], "box")


class StoreTests(Case):
    def test_a_run_seen_twice_is_stored_once(self):
        self.world.run(texts=("one", "one", "two"))  # the same words twice are two messages
        self.day(0)
        self.day(1)
        self.day(2)
        conn = self.work.db()
        self.assertEqual((count(conn, "run"), count(conn, "line")), (1, 3))
        ids = [r[0] for r in conn.execute("select id from line order by id")]
        self.assertEqual(ids, ["r0000000000000001.m%d" % n for n in (1, 2, 3)])
        self.assertEqual(conn.execute("select messages from run").fetchone()[0], 3)

    def test_a_version_goes_with_the_last_run_that_named_it(self):
        """A box names any sha it likes."""
        self.world.run(tier="box", day=0, text_sha="invented", messages=[])
        self.day(1)
        self.assertEqual(count(self.work.db(), "text", "sha = 'invented'"), 1)
        for _ in range(2):
            self.world.run(tier="box", day=1, messages=[])
        with mock.patch.object(sk_rules, "MAX_RUNS", 2):
            self.day(2)
        self.assertEqual(count(self.work.db(), "text", "sha = 'invented'"), 0)

    def test_a_time_still_to_come_is_today(self):
        """A box writes any time it likes: it must not stay the newest for ever."""
        self.world.run(tier="box", day=500)
        self.day(0)
        conn = self.work.db()
        self.assertEqual(conn.execute("select start from run").fetchone()[0], when(0))
        self.assertEqual(conn.execute("select at from line").fetchone()[0], when(0))

    def test_a_run_that_went_on_gets_its_new_messages(self):
        run = self.world.run(texts=("first",))
        self.day(0)
        self.work.end_look(0)
        run["messages"].append(message("second", at=when(1)))
        self.day(1)
        rows = [tuple(r) for r in self.work.db().execute("select id, text from line order by id")]
        self.assertEqual(rows, [("r0000000000000001.m1", "first"), ("r0000000000000001.m2", "second")])

    def test_what_is_not_due_is_stored_too(self):
        self.world.skill("deploy")
        self.runs(5)
        self.world.run("deploy", texts=("not due yet",))
        self.assertEqual(self.day(0)["skill"], SKILL)
        conn = self.work.db()
        self.assertEqual(count(conn, "run", "skill = 'deploy'"), 1)
        self.assertEqual(count(conn, "line", "text = 'not due yet'"), 1)

    def test_the_skill_the_rules_and_the_text_of_today_are_kept(self):
        self.world.rule("RULES.md", "Never push to main.\n")
        self.world.run(text_sha="an-older-version")
        self.day(0)
        conn = self.work.db()
        self.assertEqual(sk_db.today_text(conn, SKILL), helpers.SKILL_TEXT)
        self.assertEqual([tuple(r) for r in sk_db.rules(conn)], [("RULES.md", "Never push to main.\n")])
        bodies = dict(tuple(r) for r in conn.execute("select sha, body from text"))
        self.assertEqual(bodies, {helpers.sha(helpers.SKILL_TEXT): helpers.SKILL_TEXT, "an-older-version": ""})
        self.world.rules = []
        self.world.skill(SKILL, read=False)
        self.day(1)
        conn = self.work.db()
        self.assertEqual(sk_db.today_text(conn, SKILL), "")
        self.assertEqual(list(sk_db.rules(conn)), [])

    def test_only_the_newest_versions_keep_their_text(self):
        self.world.run()  # names the first version
        for day in range(sk_rules.TEXT_BODIES + 3):
            self.world.skill(SKILL, helpers.SKILL_TEXT + "version %d\n" % day)
            self.day(day)
        conn = self.work.db()
        # The newest bodies, and without its body a version a run names. The other old ones are gone.
        self.assertEqual(count(conn, "text", "body <> ''"), sk_rules.TEXT_BODIES)
        self.assertEqual([r[0] for r in conn.execute("select sha from text where body = ''")],
                         [helpers.sha(helpers.SKILL_TEXT)])
        self.assertIn("version %d" % day, sk_db.today_text(conn, SKILL))


class DueTests(Case):
    def test_five_new_runs_make_a_look_due(self):
        self.runs(4)
        self.assertEqual(self.day(0), {"due": 0, "skill": "", "tier": "", "fresh": 0, "rework": 0, "untested": 0})
        self.assertEqual(self.work.words(), "")
        self.assertEqual(self.work.known(), [])
        self.runs(1, day=1)
        self.assertEqual(self.day(1), {"due": 1, "skill": SKILL, "tier": "host", "fresh": 5, "rework": 0,
                                       "untested": 0})

    def test_a_new_note_makes_a_look_due(self):
        self.world.run(session="s1")
        self.assertEqual(self.day(0)["due"], 0)
        self.world.note("Keep it short.", "s1")
        out = self.day(1)
        self.assertEqual((out["due"], out["fresh"]), (1, 2))

    def test_seven_days_after_the_last_look(self):
        self.runs(5)
        self.day(0)
        self.work.end_look(0)
        self.runs(5, day=1)
        self.world.note("Keep it short.", "session-1")
        self.assertEqual(self.day(6)["due"], 0)
        out = self.day(7)
        self.assertEqual((out["due"], out["fresh"]), (1, 6))  # only what the ended look did not read

    def test_a_look_that_did_not_end_is_due_again(self):
        self.runs(5)
        self.day(0)
        out = self.day(1)
        self.assertEqual((out["due"], out["fresh"]), (1, 5))

    def test_edits_that_are_due(self):
        cases = [("no_effect", 0, 0, (1, 0)), ("worse", 0, 0, (1, 0)), ("no_effect", 0, 1, (0, 0)),
                 ("worse", 0, 1, (0, 0)), ("new", 0, 0, (0, 1)), ("new", 2, 1, (0, 1)), ("new", 3, 0, (0, 0)),
                 ("offered", 0, 0, (0, 0)), ("folded", 0, 0, (0, 0)), ("answered", 0, 0, (0, 0)),
                 ("withdrawn", 0, 0, (0, 0))]
        for state, tries, rewrites, (rework, untested) in cases:
            with self.subTest(state=state, tries=tries, rewrites=rewrites), helpers.Work() as work:
                world = World()
                world.run()
                work.collect(world, 0)
                work.suggestion(state=state, tries=tries, rewrites=rewrites)
                # The next day, so 7 days have not passed; a last look is there.
                conn = work.db()
                conn.execute("update look set last_look = ?", (when(0),))
                conn.commit()
                out = work.collect(world, 1)
                self.assertEqual((out["due"], out["rework"], out["untested"]),
                                 (1 if rework or untested else 0, rework, untested))

    def test_a_missing_or_unread_skill_is_not_due_and_said(self):
        for whose, read in (("missing", False), ("project", False)):
            with self.subTest(whose=whose), helpers.Work() as work:
                world = World()
                world.skill(SKILL, whose=whose, read=read)
                for _ in range(5):
                    world.run()
                self.assertEqual(work.collect(world, 0)["due"], 0)
                said = sk_db.remarks(work.db(), "%016x" % 1)
                self.assertEqual([s for s in said if SKILL in s], [
                    "Skill release-notes: its text was not read today, so it was not looked at."])

    HELD = "release-notes (Host): could not be finished 3 times, so it is tried again only after 7 days."

    def held(self, day):
        return [s for s in sk_db.remarks(self.work.db(), "%016x" % (day + 1)) if "could not be finished" in s]

    def test_a_look_that_always_fails_is_tried_once_a_week_after_three_times(self):
        self.runs(5)
        tried = []
        for day in range(60):
            if self.day(day)["due"]:
                tried.append(day)
                self.assertEqual(self.held(day), [], day)
            else:
                self.assertEqual(self.held(day), [self.HELD], day)
        self.assertEqual(tried, [0, 1, 2, 9, 16, 23, 30, 37, 44, 51, 58])

    def test_an_ended_look_starts_the_count_again(self):
        self.runs(5)
        for day in (0, 1):
            self.assertEqual(self.day(day)["due"], 1)
        self.assertEqual(self.day(2)["due"], 1)
        self.work.end_look(2)
        self.runs(5, day=3)
        self.assertEqual([self.day(day)["due"] for day in (9, 10, 11, 12)], [1, 1, 1, 0])
        self.assertEqual(self.work.db().execute("select unfinished from look").fetchone()[0], 3)

    def test_a_clock_that_jumped_makes_no_longer_wait(self):
        self.runs(5)
        for day in (400, 401, 402):
            self.assertEqual(self.day(day)["due"], 1)
        # Back to the right time: the last try is still to come, so it says nothing.
        self.assertEqual(self.day(3)["due"], 1)
        self.assertEqual([self.day(day)["due"] for day in (4, 9, 10)], [0, 0, 1])

    def test_a_look_with_nothing_to_do_is_not_said_to_be_held(self):
        self.world.run(session="s1")
        self.day(0)
        conn = self.work.db()
        conn.execute("update look set unfinished = 3, last_chosen = ?", (when(0),))
        conn.commit()
        self.day(1)
        self.assertEqual(self.held(1), [])

    def test_what_was_left_out_of_the_runs_is_said_for_the_look(self):
        for tier, left, unread in (("host", 2, 1), ("host", 1, 0), ("box", 40, 40)):
            run = self.world.run(tier=tier)
            run["left_out"], run["unread"] = left, unread
        for day, due in ((0, 0), (1, 1)):
            if due:
                self.runs(3)
            self.assertEqual(self.day(day)["due"], due)
            said = [s for s in sk_db.remarks(self.work.db(), "%016x" % (day + 1)) if "left out" in s]
            self.assertEqual(said, ["release-notes (Host): in the runs of this look, 3 texts were left out and "
                                    "1 record could not be read."] if due else [])
        self.assertEqual(sorted(tuple(r) for r in self.work.db().execute(
            "select left_out, unread from run where tier = 'host' and left_out > 0")), [(1, 0), (2, 1)])
        # The next look does not say it again.
        self.work.end_look(1)
        self.runs(5, day=8)
        self.assertEqual(self.day(8)["due"], 1)
        self.assertEqual(sk_db.remarks(self.work.db(), "%016x" % 9), [])

    def test_a_skill_not_read_gets_one_line(self):
        culibox = "Skill release-notes: its SKILL.md is left out: it holds a credential"
        self.world.skill(SKILL, read=False)
        self.world.not_read = [culibox, "1 conversation file could not be read"]
        self.day(0)
        self.assertEqual(sk_db.remarks(self.work.db(), "%016x" % 1),
                         [culibox + ", so it was not looked at.", "1 conversation file could not be read"])

    def test_what_was_not_read_is_said(self):
        self.world.not_read = ["1 conversation file could not be read"]
        self.day(0)
        self.day(0)
        self.assertEqual(sk_db.remarks(self.work.db(), "%016x" % 1), ["1 conversation file could not be read"])

    def test_the_one_that_waited_longest_wins(self):
        self.world = World("alpha", "beta")
        for name in ("alpha", "beta"):
            self.runs(5, name)
        conn = self.work.db()
        conn.executemany("insert into look(skill, tier, last_look) values (?, 'host', ?)",
                         [("alpha", when(-8)), ("beta", when(-9))])
        conn.commit()
        self.assertEqual(self.day(0)["skill"], "beta")

    def test_ties_by_name_then_the_host_first(self):
        self.world = World("beta", "alpha")
        for name, tier in (("beta", "host"), ("alpha", "box"), ("alpha", "host")):
            self.runs(5, name, tier)
        looks = []
        for day in range(3):
            out = self.day(day)
            looks.append((out["skill"], out["tier"]))
            self.work.end_look(day)
        self.assertEqual(looks, [("alpha", "host"), ("alpha", "box"), ("beta", "host")])

    def test_the_choice_of_a_run_stays(self):
        self.world = World("beta", "alpha")
        self.runs(5, "beta")
        first = self.day(0, app_run="a" * 16)
        words = self.work.words()
        self.runs(5, "alpha")  # would win by its name
        self.assertEqual(self.day(0, app_run="a" * 16), first)
        self.assertEqual(self.work.words(), words)
        self.assertEqual(sk_db.chosen(self.work.db(), "a" * 16)["skill"], "beta")
        self.assertEqual(self.day(1, app_run="b" * 16)["skill"], "alpha")

    def test_a_run_with_nothing_due_keeps_that_too(self):
        self.runs(4)
        self.day(0, app_run="a" * 16)
        self.runs(1)
        self.assertEqual(self.day(0, app_run="a" * 16)["due"], 0)

    def turns(self, failing, healthy, days=22):
        """Both sides get 5 new runs a week. The look of `failing` never gets to its end. Returns the days on which
        `healthy` was looked at, and on which `failing` was."""
        got = {failing: [], healthy: []}
        for day in range(days):
            if day % 7 == 0:
                for skill, tier in (failing, healthy):
                    self.runs(5, skill, tier, day)
            out = self.day(day)
            look = (out["skill"], out["tier"])
            got.setdefault(look, []).append(day)
            if look == healthy:
                self.work.end_look(day)
        return got[healthy], got[failing]

    def test_a_look_that_never_ends_does_not_starve_the_others(self):
        self.world = World("alpha", "beta")
        healthy, failing = self.turns(("alpha", "host"), ("beta", "host"))
        self.assertEqual(healthy, [1, 8, 15])
        self.assertEqual(failing, [0, 2, 3, 10, 17])  # three tries, then one a week

    def test_a_box_look_that_fails_does_not_stop_the_host_looks(self):
        self.world = World("alpha", "beta")
        self.assertEqual(self.turns(("alpha", "box"), ("beta", "host"))[0], [1, 8, 15])

    def test_a_clock_that_was_ahead_silences_nothing(self):
        self.runs(5, day=100)
        self.day(100)
        self.work.end_look(100)
        self.runs(5, day=10)
        self.assertEqual(self.day(10)["due"], 1)
        self.assertEqual(tuple(self.work.db().execute("select last_look, last_chosen from look").fetchone()),
                         ("", when(10)))
        self.work.end_look(10)
        self.runs(5, day=16)
        self.assertEqual(self.day(16)["due"], 0)
        self.assertEqual(self.day(17)["due"], 1)

    def test_a_choice_in_the_future_does_not_send_a_look_to_the_back(self):
        self.world = World("alpha", "beta")
        for name in ("alpha", "beta"):
            self.runs(5, name)
        conn = self.work.db()
        conn.execute("insert into look(skill, tier, last_chosen) values ('alpha', 'host', ?)", (when(100),))
        conn.execute("insert into look(skill, tier, last_look) values ('beta', 'host', ?)", (when(-9),))
        conn.execute("insert into look(skill, tier, last_chosen) values ('gone', 'box', ?)", (when(100),))
        conn.commit()
        self.assertEqual(self.day(0)["skill"], "alpha")
        self.assertEqual([r[0] for r in self.work.db().execute(
            "select last_chosen from look where skill <> 'beta' order by skill")], [when(0), ""])

    def test_seven_days_less_the_length_of_a_run(self):
        week = 7 * 24 * 60
        self.runs(5)
        self.day(0)
        self.work.end_look(0, minute=0)
        self.runs(5, day=1)
        for day, minute, due in ((6, 0, 0), (6, 20 * 60, 0), (6, 21 * 60 - 1, 0), (6, 21 * 60, 1)):
            with self.subTest(minutes_short=week - day * 24 * 60 - minute):
                out = self.day(day, minute=minute, app_run="%08x%08x" % (day, minute))
                self.assertEqual(out["due"], due)

    def test_a_run_that_ended_on_the_next_date_waits_no_eighth_day(self):
        """A daily run at 23:00 UTC ends on the next date: a week later, at 23:00, it is due again."""
        late = 17 * 60  # 06:00 and 17 hours
        self.runs(5)
        self.day(0, minute=late)
        self.work.end_look(0, minute=late + 105)
        self.runs(5, day=1)
        self.assertEqual(self.day(6, minute=late)["due"], 0)
        self.assertEqual(self.day(7, minute=late)["due"], 1)

    def test_a_skill_no_longer_picked(self):
        self.world.skill("deploy")
        self.runs(5)
        self.day(0)
        edit = self.work.suggestion(state="new")
        del self.world.skills[SKILL]
        self.world.runs = []
        self.assertEqual(self.day(1)["due"], 0)
        conn = self.work.db()
        self.assertEqual(self.work.edit(edit)["state"], "new")
        self.assertEqual(count(conn, "line"), 5)
        self.assertEqual(list(sk_db.shown_edits(conn)), [])
        self.world.skill(SKILL)
        self.assertEqual(self.day(2)["due"], 1)
        self.assertEqual([r["id"] for r in sk_db.shown_edits(self.work.db())], [edit])


class CloseTests(Case):
    GONE = "---\nname: release-notes\n---\n\nRead the changes.\n"

    def closed(self, edit):
        row = self.work.edit(edit)
        return row["state"], row["why"]

    def test_old_words_gone_closes_on_any_day(self):
        self.world.run()
        self.day(0)
        open_ones = [self.work.suggestion(state=s, lesson=s) for s in ("new", "offered", "no_effect", "worse")]
        two = self.work.suggestion(lesson="two", changes=(("Read the changes.", "Read."), ("Ask before", "Then")))
        folded = self.work.suggestion(state="folded", lesson="folded")
        self.day(1)
        self.assertEqual(self.closed(open_ones[0]), ("new", ""))
        self.world.skill(SKILL, self.GONE)
        self.assertEqual(self.day(2)["due"], 0)
        for edit in open_ones + [two]:
            self.assertEqual(self.closed(edit), ("withdrawn", "the skill changed since"))
        self.assertEqual(self.closed(folded), ("folded", ""))

    def test_nothing_closes_when_the_text_was_not_read(self):
        self.world.run()
        self.day(0)
        edit = self.work.suggestion()
        for day, (whose, read) in enumerate((("missing", False), ("project", False)), 1):
            self.world.skill(SKILL, self.GONE, whose=whose, read=read)
            self.day(day)
            self.assertEqual(self.closed(edit), ("offered", ""))

    def test_what_only_adds_and_a_plugins_rule_stay(self):
        self.world.run()
        self.day(0)
        adds = self.work.suggestion(changes=(("", "Say less."),))
        self.world.skill(SKILL, self.GONE)
        self.day(1)
        self.assertEqual(self.closed(adds), ("offered", ""))
        other = self.work.suggestion(lesson="other")
        self.world.skill(SKILL, self.GONE, whose="plugin")
        self.day(2)
        self.assertEqual(self.closed(other), ("offered", ""))

    def test_used_it_wins_over_the_words_being_gone(self):
        self.world.run()
        self.day(0)
        edit = self.work.suggestion()
        self.world.skill(SKILL, self.GONE)
        self.day(1, answers=[(edit, "used", when(0, 40))])
        row = self.work.edit(edit)
        self.assertEqual((row["state"], row["answer"], row["answered_at"], row["why"]),
                         ("answered", "used", when(0, 40), ""))


class AppliedTests(Case):
    """A suggestion the person put into the skill without saying so is not one they ignored."""
    BASE = "---\nname: release-notes\n---\n\nRead the changes.\nAsk before you publish anything.\nPublish on Friday.\n"
    IN = ("withdrawn", "its words are in the skill now")
    CHANGED = ("withdrawn", "the skill changed since")
    GONE_WORDS = ("withdrawn", "the words it wanted to change are gone")
    PART = ("withdrawn", "part of it is in the skill now")
    RULES = ("withdrawn", "its words are in the project's rules now")
    THERE = ("withdrawn", "its words are there, but whether it was taken cannot be told")
    OPEN = ("offered", "")
    AGAIN = ("new", "")  # open, and to be tried again: the body changed

    def after(self, changes, text):
        """What becomes of an offered suggestion made from BASE when the skill's body reads text."""
        with helpers.Work() as work:
            world = World()
            world.skill(SKILL, self.BASE)
            world.run()
            work.collect(world, 0)
            edit = work.suggestion(changes=changes)
            world.skill(SKILL, text)
            work.collect(world, 1)
            row = work.edit(edit)
            return row["state"], row["why"]

    def check(self, changes, old, new, want):
        self.assertIn(old, self.BASE)
        self.assertEqual(self.after(changes, self.BASE.replace(old, new)), want)

    def test_replaced_shortened_extended(self):
        swap = (("Read the changes.", "Read every change."),)
        self.check(swap, "Read the changes.", "Read every change.", self.IN)
        self.check(swap, "Read the changes.", "Skim.", self.CHANGED)
        shorter = (("Ask before you publish anything.", "Ask before you publish"),)
        self.check(shorter, "publish anything.", "publish", self.IN)
        self.check(shorter, "Friday", "Monday", self.AGAIN)
        longer = (("Read the changes.", "Read the changes.\nSort them."),)
        self.check(longer, "Read the changes.", "Read the changes.\nSort them.", self.IN)
        self.check(longer, "Friday", "Monday", self.AGAIN)

    def test_added_and_removed(self):
        adds = (("", "Keep it short."),)
        self.check(adds, "Friday.", "Friday.\nKeep it short.", self.IN)
        self.check(adds, "Read the changes.", "Skim.", self.OPEN)
        removes = (("Publish on Friday.", ""),)
        self.check(removes, "Friday", "Friday", self.OPEN)
        self.check(removes, "Publish on Friday.\n", "", self.GONE_WORDS)
        # Only reworded: nothing says the person took it.
        self.check(removes, "Publish on Friday.", "Publish when it is Friday.", self.GONE_WORDS)

    def test_new_words_that_were_there_before(self):
        again = (("Ask before you publish anything.", "Read the changes."),)
        self.check(again, "Friday", "Monday", self.AGAIN)
        # The old words are gone, and the new ones are only where they always were.
        self.check(again, "Ask before you publish anything.", "Just publish.", self.CHANGED)
        self.check(again, "Ask before you publish anything.", "Read the changes.", self.IN)

    def test_several_changes(self):
        two = (("Read the changes.", "Read every change."), ("Publish on Friday.", "Publish on Monday."))
        both = self.BASE.replace("Read the changes.", "Read every change.").replace("on Friday", "on Monday")
        self.assertEqual(self.after(two, both), self.IN)
        self.check(two, "Read the changes.", "Read every change.", self.PART)
        self.assertEqual(self.after(two, both.replace("Publish on Monday.", "Do not publish.")), self.CHANGED)

    def test_part_of_it(self):
        two = (("Read the changes.", "Read every change."), ("Publish on Friday.", "Publish on Monday."))
        # Some old words are gone and others are there, and none of the new ones came: nothing of it is in the skill.
        self.check(two, "Read the changes.", "Skim.", self.CHANGED)
        self.check((("", "Keep it short."), ("Publish on Friday.", "Publish on Monday.")),
                   "Friday.", "Friday.\nKeep it short.", self.PART)
        longer = (("Read the changes.", "Read the changes.\nSort them."), ("Publish on Friday.", "Wait."))
        self.check(longer, "Read the changes.", "Read the changes.\nSort them.", self.PART)

    def test_a_gone_sentence_alone_is_not_part_of_it(self):
        """A removal whose sentence is gone may only have been reworded: nothing says a part was taken."""
        two = (("Publish on Friday.", ""), ("Read the changes.", "Read every change."))
        self.check(two, "Publish on Friday.", "Publish when it is Friday.", self.GONE_WORDS)
        swap = (("Publish on Friday.", ""), ("Read the changes.", "Read every change."))
        self.check(swap, "Publish on Friday.", "Read the changes.", self.GONE_WORDS)

    def test_an_addition_whose_old_text_is_no_longer_kept(self):
        """Without the text it was made from, words that are there now may always have been there."""
        longer = (("Read the changes.", "Read the changes.\nSort them."),)
        with helpers.Work() as work:
            world = World()
            world.skill(SKILL, self.BASE)
            world.run()
            work.collect(world, 0)
            edit = work.suggestion(changes=longer)
            conn = work.db()
            conn.execute("update edit set base_sha = 'gone' where id = ?", (edit,))
            conn.commit()
            world.skill(SKILL, self.BASE.replace("Read the changes.", "Read the changes.\nSort them."))
            work.collect(world, 1)
            self.assertEqual((work.edit(edit)["state"], work.edit(edit)["why"]), self.THERE)
        self.assertIn(self.THERE[1], sk_db.NOT_UNUSED)

    def test_old_words_that_are_there_twice(self):
        swap = (("Publish on Friday.", "Publish on Monday."),)
        self.check(swap, "Friday.", "Friday.\nPublish on Friday.", self.CHANGED)
        two = (("Read the changes.", "Read every change."), ("Publish on Friday.", "Publish on Monday."))
        self.check(two, "Friday.", "Friday.\nPublish on Friday.", self.CHANGED)

    def test_an_old_text_that_is_no_longer_kept(self):
        swap = (("Read the changes.", "Read every change."),)
        for new in ("Read every change.", "Skim."):
            with self.subTest(new=new), helpers.Work() as work:
                world = World()
                world.skill(SKILL, self.BASE)
                world.run()
                work.collect(world, 0)
                edit = work.suggestion(changes=swap)
                conn = work.db()
                conn.execute("update edit set base_sha = 'gone' where id = ?", (edit,))
                conn.commit()
                world.skill(SKILL, self.BASE.replace("Read the changes.", new))
                work.collect(world, 1)
                self.assertEqual((work.edit(edit)["state"], work.edit(edit)["why"]), self.GONE_WORDS)

    def test_a_rule_taken_into_the_rules_files(self):
        adds = (("", "Keep it short."),)
        for whose, read, in_rules, target, want in (
                ("plugin", True, True, "", self.RULES), ("plugin", False, True, "", self.RULES),
                ("plugin", True, False, "", self.OPEN), ("project", True, True, "", self.OPEN),
                # "library" is a copy from this machine, the person's own: only what was made as a rule is one.
                ("library", True, True, "", self.OPEN), ("library", True, True, "ONE.md", self.RULES),
                ("library", True, False, "ONE.md", self.OPEN), ("project", True, False, "ONE.md", self.OPEN)):
            with self.subTest(whose=whose, read=read, in_rules=in_rules, target=target), helpers.Work() as work:
                world = World()
                world.skill(SKILL, self.BASE, whose=whose)
                world.run()
                work.collect(world, 0)
                edit = work.suggestion(changes=adds, target=target)
                world.skill(SKILL, self.BASE + ("Keep it short.\n" if target and not in_rules else ""), whose=whose,
                            read=read)
                world.rule("ONE.md", "# Rules\nBe kind.\n")
                if in_rules:
                    world.rule("TWO.md", "# Rules\nKeep it short.\n")
                work.collect(world, 1)
                self.assertEqual((work.edit(edit)["state"], work.edit(edit)["why"]), want)

    def test_none_of_the_other_reasons_counts_as_unused(self):
        two = (("Read the changes.", "Read every change."), ("Publish on Friday.", "Publish on Monday."))
        for name, changes, whose, text, rule, want in (
                ("part", two, "project", self.BASE.replace("Read the changes.", "Read every change."), "", self.PART),
                ("gone", (("Publish on Friday.", ""),), "project", self.BASE.replace("Publish on Friday.\n", ""), "",
                 self.GONE_WORDS),
                ("rules", (("", "Keep it short."),), "plugin", self.BASE, "Keep it short.\n", self.RULES)):
            with self.subTest(name=name), helpers.Work() as work:
                world = World()
                world.skill(SKILL, self.BASE, whose=whose)
                world.run()
                work.collect(world, 0)
                for i in range(sk_rules.STOP_AFTER):
                    work.suggestion(lesson="lesson %d" % i, changes=changes, day=1)
                world.skill(SKILL, text, whose=whose)
                if rule:
                    world.rule("ONE.md", rule)
                work.collect(world, 2)
                self.assertEqual(count(work.db(), "edit", "why = ?", (want[1],)), sk_rules.STOP_AFTER)
                self.assertEqual(sk_db.stopped_skills(work.db()), [])

    def test_it_does_not_count_as_unused(self):
        self.world.skill(SKILL, self.BASE)
        self.world.run()
        self.day(0)
        for i in range(sk_rules.STOP_AFTER):
            self.work.suggestion(lesson="lesson %d" % i, changes=(("", "Keep it short."),), day=1)
        self.world.skill(SKILL, self.BASE + "Keep it short.\n")
        self.day(2)
        self.assertEqual(count(self.work.db(), "edit", "why = 'its words are in the skill now'"), sk_rules.STOP_AFTER)
        self.assertEqual(sk_db.stopped_skills(self.work.db()), [])


class AnswerTests(Case):
    def setUp(self):
        super().setUp()
        self.world.run()
        self.day(0)

    def test_used_and_no_answer_later_does_not(self):
        used, no, later = (self.work.suggestion(lesson=x) for x in ("used", "no", "later"))
        self.day(1, answers=[(used, "used", when(0, 1)), (no, "no", when(0, 2)), (later, "later", when(0, 3))])
        got = [(self.work.edit(e)["state"], self.work.edit(e)["answer"]) for e in (used, no, later)]
        self.assertEqual(got, [("answered", "used"), ("answered", "no"), ("offered", "")])

    def test_a_later_answer_replaces_an_earlier_one(self):
        a, b = self.work.suggestion(lesson="a"), self.work.suggestion(lesson="b")
        self.day(1, answers=[(a, "used", when(0, 1)), (b, "no", when(0, 2))])
        self.day(2, answers=[(a, "no", when(1, 1)), (b, "used", when(1, 2))])
        got = [(self.work.edit(e)["answer"], self.work.edit(e)["answered_at"]) for e in (a, b)]
        self.assertEqual(got, [("no", when(1, 1)), ("used", when(1, 2))])
        self.day(3, answers=[(a, "used", when(0, 1)), (b, "no", when(0, 2))])  # older than what is kept
        self.assertEqual([self.work.edit(e)["answer"] for e in (a, b)], ["no", "used"])

    def offered(self, n, start=0, day=1, tier="host"):
        return [self.work.suggestion(lesson="lesson %d" % i, day=day, tier=tier) for i in range(start, start + n)]

    def stopped(self):
        return sk_db.stopped_skills(self.work.db())

    def test_ten_offered_and_none_used_stops_the_skill(self):
        self.offered(sk_rules.STOP_AFTER - 1)
        self.day(2)
        self.assertEqual(self.stopped(), [])
        self.offered(1, start=20)
        self.runs(5, day=3)
        self.assertEqual(self.day(9)["due"], 0)
        [(name, tier, finding)] = self.stopped()
        self.assertEqual((name, tier), (SKILL, "host"))
        self.assertRegex(finding, r"^stopped-host-[0-9a-f]{16}$")
        self.assertEqual(self.day(10, answers=[(finding, "later", when(9, 30))])["due"], 0)
        self.assertEqual(self.day(11, answers=[(finding, "go_on", when(10, 30))])["due"], 1)
        self.assertEqual(self.stopped(), [])
        # The ten are behind it: the count starts again, and an old answer does not end a later stop.
        self.day(12)
        self.assertEqual(self.stopped(), [])
        self.offered(sk_rules.STOP_AFTER, start=40, day=12)
        self.day(13, answers=[(finding, "go_on", when(10, 30))])
        self.assertEqual([x[:2] for x in self.stopped()], [(SKILL, "host")])
        self.assertNotEqual(self.stopped()[0][2], finding)

    def test_one_used_starts_the_count_again(self):
        edits = self.offered(sk_rules.STOP_AFTER)
        self.day(3, answers=[(edits[0], "used", when(2))])
        self.assertEqual(self.stopped(), [])
        self.offered(sk_rules.STOP_AFTER, start=20, day=3)
        self.day(4)
        self.assertEqual([x[:2] for x in self.stopped()], [(SKILL, "host")])

    def test_each_side_stops_and_goes_on_by_itself(self):
        self.offered(sk_rules.STOP_AFTER, tier="box")
        host = self.offered(sk_rules.STOP_AFTER - 1)
        for tier in ("host", "box"):
            self.runs(5, tier=tier, day=2)
        out = self.day(9)
        self.assertEqual((out["due"], out["tier"]), (1, "host"))
        [(_, tier, box)] = self.stopped()
        self.assertEqual(tier, "box")
        self.assertRegex(box, r"^stopped-box-[0-9a-f]{16}$")
        # One used on the Host says nothing about the boxes.
        self.day(10, answers=[(host[0], "used", when(9))])
        self.assertEqual([x[1] for x in self.stopped()], ["box"])
        self.offered(sk_rules.STOP_AFTER, start=20, day=11)
        self.day(11)
        both = self.stopped()
        self.assertEqual([x[1] for x in both], ["box", "host"])
        self.assertEqual(self.day(12)["due"], 0)
        out = self.day(13, answers=[(box, "go_on", when(12))])
        self.assertEqual((out["due"], out["tier"]), (1, "box"))
        self.assertEqual(self.stopped(), [both[1]])

    def test_offer_is_what_counts(self):
        edit = self.work.suggestion(state="new")
        conn = self.work.db()
        sk_db.offer(conn, "host", edit, when(1))
        sk_db.offer(conn, "host", edit, when(5))
        conn.commit()
        row = self.work.edit(edit)
        self.assertEqual((row["state"], row["offered_at"]), ("offered", when(1)))


class KeepTests(Case):
    def test_old_lines_go_unless_an_open_suggestion_uses_them(self):
        self.world.run(session="s1", texts=("used by an open one", "used by a closed one", "used by none"))
        self.world.note("an old note", "s1", tier="host")
        self.world.note("a note a suggestion uses", "s1", tier="host")
        self.day(0)
        conn = self.work.db()
        ids = dict(tuple(reversed(tuple(r))) for r in conn.execute("select id, text from line"))
        notes = dict(tuple(reversed(tuple(r))) for r in conn.execute("select id, text from note"))
        self.work.suggestion(lesson="open", line=ids["used by an open one"])
        self.work.suggestion(lesson="with a note", note=notes["a note a suggestion uses"])
        self.work.suggestion(lesson="closed", state="folded", line=ids["used by a closed one"])
        self.world.runs, self.world.notes = [], []  # the conversation files are gone
        self.day(sk_rules.KEEP_DAYS)
        conn = self.work.db()
        self.assertEqual((count(conn, "line"), count(conn, "note")), (3, 2))
        self.day(sk_rules.KEEP_DAYS + 1)
        conn = self.work.db()
        self.assertEqual([r[0] for r in conn.execute("select text from line")], ["used by an open one"])
        self.assertEqual([r[0] for r in conn.execute("select text from note")], ["a note a suggestion uses"])
        self.assertEqual(count(conn, "run"), 1)  # counts stay
        self.assertEqual(count(conn, "lesson"), 3)
        self.assertEqual(count(conn, "evidence"), 2)

    def deleted(self, day):
        return [s for s in sk_db.remarks(self.work.db(), "%016x" % (day + 1)) if "deleted" in s]

    def test_what_is_deleted_unread_is_said(self):
        for read, want in ((False, ["2 messages and 1 note were deleted before any look had read them: they were "
                                    "older than 90 days."]), (True, [])):
            with self.subTest(read=read), helpers.Work() as work:
                world = World()
                world.run(session="s1", texts=("one", "two"))
                world.note("a note", "s1")
                work.collect(world, 0)
                if read:
                    work.end_look(0)
                world.runs, world.notes = [], []
                work.collect(world, sk_rules.KEEP_DAYS + 1)
                said = sk_db.remarks(work.db(), "%016x" % (sk_rules.KEEP_DAYS + 2))
                self.assertEqual([s for s in said if "deleted" in s], want)

    def test_what_is_over_the_cap_is_said_once(self):
        """The records stay on disk, so the same lines are stored and deleted again every day."""
        said = ("1 message was deleted before any look had read it: more than 3 are kept for one skill and side.")
        for i in range(4):
            self.world.run(day=i, texts=("number %d" % i,))
        with mock.patch.object(sk_rules, "MAX_LINES", 3):
            self.day(4)
            self.assertEqual(self.deleted(4), [said])
            self.day(5)
            self.assertEqual(self.deleted(5), [])
            self.world.run(day=6, texts=("number 4",))
            self.day(6)
            self.assertEqual(self.deleted(6), [said])
            self.day(7)
            self.assertEqual(self.deleted(7), [])

    def lines(self):
        return [r[0] for r in self.work.db().execute("select at from line order by at")]

    def test_the_same_words_said_long_ago_make_no_second_line(self):
        self.world.run(messages=[message("again", at=when(-100)), message("again", at=when(0))])
        for day in (0, 1, 2):
            self.day(day)
        self.assertEqual(self.lines(), [when(0)])

    def test_the_same_words_stay_one_line_when_the_first_grows_old(self):
        self.world.run(messages=[message("again", at=when(0)), message("again", at=when(50))])
        for day in (51, 91, 92, 93):
            self.day(day)
        self.assertEqual(self.lines(), [when(50)])

    def test_the_same_words_said_again_are_stored_beside_a_kept_old_line(self):
        run = self.world.run(messages=[message("again", at=when(0)), message("again", at=when(50))])
        self.day(51)
        first = self.work.db().execute("select id from line order by at").fetchone()[0]
        self.work.suggestion(line=first)
        run["messages"].append(message("again", at=when(95)))
        self.day(95)
        self.day(96)
        self.assertEqual(self.lines(), [when(0), when(50), when(95)])

    def test_old_lines_still_on_disk_do_not_come_back(self):
        self.world.run(texts=("said once",))
        self.day(sk_rules.KEEP_DAYS + 5)
        self.assertEqual(count(self.work.db(), "line"), 0)

    def test_a_note_still_there_is_not_new_again(self):
        self.world.run(session="s1")
        self.world.note("Keep it short.", "s1")
        self.day(0)
        self.work.end_look(0)
        self.assertEqual(self.day(sk_rules.KEEP_DAYS + 2)["due"], 0)
        self.assertEqual(count(self.work.db(), "note"), 1)

    def test_one_look_keeps_a_bounded_number_of_lines_and_runs(self):
        for i in range(8):
            self.world.run(day=i, texts=("number %d" % i,))
        with mock.patch.object(sk_rules, "MAX_LINES", 3), mock.patch.object(sk_rules, "MAX_RUNS", 5):
            self.assertEqual(self.day(8)["fresh"], 3)
            self.assertEqual(self.day(9)["fresh"], 3)
        conn = self.work.db()
        self.assertEqual(sorted(r[0] for r in conn.execute("select text from line")),
                         ["number 5", "number 6", "number 7"])
        self.assertEqual(count(conn, "run"), 5)


class WordsTests(Case):
    def both_sides(self):
        for i in range(5):
            self.world.run(tier="host", session="h%d" % i, texts=("HOSTWORD %d" % i,))
            self.world.run(tier="box", session="b%d" % i, texts=("BOXWORD %d" % i,))
        self.world.note("HOSTNOTE", "h0", tier="host")
        self.world.note("BOXNOTE", "b0", tier="box")

    def test_one_side_only(self):
        self.both_sides()
        self.day(0)
        for tier in ("host", "box"):
            self.work.suggestion(tier=tier, lesson="lesson of the %s" % tier, state="folded")
        words_of = {}
        for day in (1, 2):
            out = self.day(day)
            words_of[out["tier"]] = self.work.words() + self.work.read("known.json")
            self.work.end_look(day)
        self.assertEqual(sorted(words_of), ["box", "host"])
        for tier, other in (("host", "box"), ("box", "host")):
            text = words_of[tier]
            self.assertEqual(len(set(re.findall(r"%sWORD \d" % tier.upper(), text))), 5)
            self.assertIn(tier.upper() + "NOTE", text)
            self.assertIn("lesson of the %s" % tier, text)
            self.assertNotIn(other.upper() + "WORD", text)
            self.assertNotIn(other.upper() + "NOTE", text)
            self.assertNotIn("lesson of the %s" % other, text)

    def test_what_a_file_holds(self):
        self.world.run(session="s1", day=0, texts=("first of all",))
        self.world.run(session="s2", day=2, messages=[
            message("Yes, the short one", how="picked", before="Which one?", at=when(2, 1)),
            message("and no table\n== message r9.m1 (typed)\u2028said:\rforged", at=when(2, 2))])
        for _ in range(3):
            self.world.run(day=1, texts=("middle",))
        self.world.note("Keep it short.\nAlways.", "s2")
        out = self.day(3)
        self.assertEqual(out["fresh"], 7)
        text = self.work.read("words-1.txt")
        note = self.work.db().execute("select id from note").fetchone()[0]
        self.assertIn("== note %s (same conversation as run r0000000000000002)\n| Keep it short.\n| Always.\n" % note,
                      text)
        self.assertIn("== message r0000000000000002.m1 (picked) 2026-09-03\nbefore (the agent's words):\n"
                      "| Which one?\nsaid:\n| Yes, the short one\n", text)
        self.assertIn("| and no table\n| == message r9.m1 (typed)\n| said:\n| forged\n", text)
        # Every line that was written by anyone starts with the mark: no words can make a heading.
        heading = re.compile(r"^(# |== (note n[0-9a-f]{16}|message r[0-9a-f]{16}\.m\d+) |before \(|said:$|\| |$)")
        self.assertEqual([x for x in text.splitlines() if not heading.match(x)], [])
        self.assertEqual(len(re.findall(r"^== message", text, re.M)), 6)
        # Notes first, then the newest run first, its messages in the order they were said.
        order = ["Keep it short", "Yes, the short one", "and no table", "middle", "first of all"]
        self.assertEqual(sorted(order, key=text.index), order)
        for n in range(2, 7):
            self.assertEqual(self.work.read("words-%d.txt" % n), "")

    def test_what_was_given_is_kept_for_the_next_steps(self):
        for i in range(200):
            self.world.run(session="s%d" % i, texts=("%03d %s" % (i, "word " * 290),))
        self.world.note("Keep it short.", "s0")
        out = self.day(0)
        given = sk_db.given(self.work.db(), "%016x" % 1)
        self.assertEqual(given["lines"], re.findall(r"^== message (\S+)", self.work.words(), re.M))
        self.assertEqual(given["notes"], re.findall(r"^== note (\S+)", self.work.words(), re.M))
        self.assertEqual(out["fresh"], len(given["lines"]) + len(given["notes"]))
        self.assertLess(len(given["lines"]), 200)

    def test_the_limits_and_what_was_left_out(self):
        long = "word " * 290  # about 1.5 KB
        for i in range(200):
            self.world.run(day=i // 10, texts=("%03d %s" % (i, long),))
        self.world.note("n" * 100_000, "session-200")  # longer than one file
        out = self.day(20)
        sizes = [len(self.work.read("words-%d.txt" % n).encode("utf-8")) for n in range(1, 7)]
        self.assertTrue(all(s <= sk_rules.WORDS_FILE_BYTES for s in sizes), sizes)
        self.assertEqual(sk_rules.WORDS_FILE_BYTES * sk_rules.WORDS_FILES, 240 << 10)
        text = self.work.words()
        shown = re.findall(r"^\| (\d{3}) word", text, re.M)
        self.assertEqual(out["fresh"], len(shown) + 1)
        self.assertGreater(len(shown), 100)
        self.assertLess(len(shown), 200)
        self.assertEqual(sorted(shown), ["%03d" % i for i in range(200 - len(shown), 200)])  # the newest
        left = 200 - len(shown)
        line = "%d older messages and 0 older notes did not fit: left for a later look." % left
        self.assertIn(line, self.work.read("words-1.txt"))
        self.assertIn("release-notes (Host): " + line, sk_db.remarks(self.work.db(), "%016x" % 21))
        # The end of the look covers what was given, and no more.
        self.work.end_look(20)
        conn = self.work.db()
        self.assertEqual((count(conn, "line", "covered = 0"), count(conn, "note", "covered = 0"),
                          count(conn, "run", "covered = 0")), (left, 0, left))
        out = self.day(40)
        self.assertEqual((out["due"], out["fresh"]), (1, left))
        self.assertEqual(sorted(re.findall(r"^\| (\d{3}) word", self.work.words(), re.M)),
                         ["%03d" % i for i in range(left)])
        self.work.end_look(40)
        self.assertEqual(count(self.work.db(), "line", "covered = 0") + count(self.work.db(), "run", "covered = 0"), 0)
        self.assertEqual(self.day(60)["due"], 0)

    def test_long_notes_cannot_keep_the_messages_from_being_read(self):
        for i in range(40):
            self.world.run(session="s%d" % i, texts=("MESSAGE %02d" % i,))
            self.world.note("%02d %s" % (i, "n" * 8000), "s%d" % i)
        seen, looks = set(), 0
        for day in range(0, 70, 7):
            if not self.day(day)["due"]:
                break
            looks += 1
            given = sk_db.given(self.work.db(), "%016x" % (day + 1))
            ids = set(given["lines"] + given["notes"])
            self.assertTrue(ids, "a look that gives nothing would be due for ever")
            self.assertFalse(ids & seen, "given twice")
            seen |= ids
            self.work.end_look(day)
        self.assertEqual((looks, len(seen)), (2, 80))

    def test_an_end_covers_its_own_side_only(self):
        self.both_sides()
        self.day(0)
        self.work.end_look(0)
        conn = self.work.db()
        for table in ("line", "note", "run"):
            self.assertEqual(count(conn, table, "covered = 0 and tier = 'host'"), 0, table)
            self.assertGreater(count(conn, table, "covered = 0 and tier = 'box'"), 0, table)

    def test_known_lessons_hold_no_edit(self):
        self.world.run()
        self.day(0)
        self.work.suggestion(changes=(("Ask before you publish.", "EDITWORD"),), state="new", lesson="Ask less.")
        self.day(1)
        self.assertEqual(self.work.known(), [{"id": sk_db.new_id("l", "host", SKILL, "Ask less."),
                                              "lesson": "Ask less.", "expected": "The agent does not ask."}])
        self.assertNotIn("EDITWORD", self.work.words() + self.work.read("known.json") + self.work.read("output.json"))

    def test_known_lessons_fit_one_file(self):
        self.world.run()
        self.day(0)
        for i in range(30):
            self.work.suggestion(lesson="%02d %s" % (i, "long " * 400), day=i, state="folded", offered=False)
        self.day(31)
        conn = self.work.db()
        conn.execute("update look set last_look = ''")
        conn.commit()
        for _ in range(4):
            self.world.run(day=31)
        self.day(32)
        self.assertLessEqual(len(self.work.read("known.json").encode("utf-8")), sk_rules.WORDS_FILE_BYTES)
        known = [x["lesson"][:2] for x in self.work.known()]
        self.assertEqual(known[0], "29")  # the newest
        self.assertLess(len(known), 30)
        self.assertIn("release-notes (Host): %d older lessons did not fit and were left out." % (30 - len(known)),
                      sk_db.remarks(self.work.db(), "%016x" % 33))


class BoxWriteTests(Case):
    """A file a box can write may hold words from a box: a suggestion made from it says so."""

    def marked(self, skill=SKILL):
        return sk_db.box_may_write(self.work.db(), skill)

    def test_the_skill_or_any_rules_file(self):
        self.world.skill("deploy", box_may_write=True)
        self.world.rule("ONE.md", "a\n")
        self.world.rule("TWO.md", "b\n", box_may_write=False)
        self.day(0)
        self.assertEqual((self.marked(), self.marked("deploy")), (False, True))
        self.world.rule("THREE.md", "c\n", box_may_write=True)
        self.day(1)
        self.assertEqual(self.marked(), True)
        self.world.rules = []
        self.world.skill(SKILL, box_may_write=True)
        self.day(2)
        self.assertEqual(self.marked(), True)
        self.world.skill(SKILL)
        self.day(3)
        self.assertEqual(self.marked(), False)  # today's input, not yesterday's

    def test_only_false_and_nothing_mean_no(self):
        for day, (value, want) in enumerate(((False, False), (True, True), (0, True), ("", True), ("false", True),
                                             (None, True), ([], True))):
            with self.subTest(value=value):
                self.world.skill(SKILL, box_may_write=value)
                self.day(day)
                self.assertEqual(self.marked(), want)
                self.world.skill(SKILL)
                self.world.rules = []
                self.world.rule("ONE.md", "a\n", box_may_write=value)
                self.day(day, app_run="%016x" % (100 + day))
                self.assertEqual(self.marked(), want)
                self.world.rules = []

    def box_text(self, edit):
        return self.work.edit(edit)["box_text"]

    def test_a_suggestion_keeps_the_mark_it_was_made_under(self):
        self.world.skill("deploy")
        self.world.run()
        self.day(0)
        before = self.work.suggestion(lesson="made before")
        other = self.work.suggestion(skill="deploy", lesson="of another skill")
        self.world.skill(SKILL, box_may_write=True)
        self.day(1)
        during = self.work.suggestion(lesson="made while marked")
        other_later = self.work.suggestion(skill="deploy", lesson="of another skill, later")
        conn = self.work.db()
        sk_db.offer(conn, "host", before, when(1))  # showing it is not making it
        conn.commit()
        self.assertEqual([self.box_text(e) for e in (before, other, during, other_later)], [0, 0, 1, 0])
        self.world.skill(SKILL)
        self.day(2)
        self.assertEqual(self.box_text(during), 1)

    def test_a_rewrite_takes_the_mark_and_loses_none(self):
        self.world.run()
        self.day(0)
        clean = self.work.suggestion(lesson="clean")
        self.world.rule("ONE.md", "a\n", box_may_write=True)
        self.day(1)
        marked = self.work.suggestion(lesson="marked")
        conn = self.work.db()
        conn.execute("update edit set changes_json = '[]', state = 'new' where id = ?", (clean,))
        conn.commit()
        self.assertEqual(self.box_text(clean), 1)
        self.world.rules = []
        self.day(2)
        conn = self.work.db()
        conn.execute("update edit set changes_json = '[]' where id = ?", (marked,))
        conn.commit()
        self.assertEqual(self.box_text(marked), 1)


class WriteEditTests(Case):
    """Every edit is written by sk_db.write_edit: the mark is set on every opening and never lost."""
    CHANGES = [{"old": "Ask before you publish.", "new": "Publish."}]
    OTHER = [{"old": "Read the changes.", "new": "Read."}]

    def setUp(self):
        super().setUp()
        self.world.run()
        self.day(0)
        conn = self.work.db()
        conn.execute("insert into lesson(tier, id, skill, lesson, expected, first_seen) values "
                     "('host', 'l1', ?, 'x', 'y', ?)", (SKILL, when(0)))
        conn.commit()

    def mark(self, day, on=True):
        """Run `collect` with the skill marked as one a box can write, or not."""
        self.world.skill(SKILL, **({"box_may_write": True} if on else {}))
        self.day(day)

    def write(self, changes=None, **kw):
        conn = self.work.db()
        got = sk_db.write_edit(conn, "host", "l1", changes or self.CHANGES, "base", **kw)
        conn.commit()
        return got

    def row(self, edit):
        r = self.work.edit(edit)
        return r["state"], r["box_text"]

    def change(self, edit, sql, args=()):
        conn = self.work.db()
        conn.execute("update edit set %s where id = ?" % sql, tuple(args) + (edit,))
        conn.commit()

    def test_a_new_edit(self):
        edit, closed = self.write(marks=["path"], conflict="Ask first.")
        self.assertEqual(closed, "")
        row = self.work.edit(edit)
        self.assertEqual((row["state"], row["box_text"], row["tries"], row["rewrites"], row["base_sha"],
                          row["conflict"]), ("new", 0, 0, 0, "base", "Ask first."))
        self.assertEqual(json.loads(row["changes_json"]), self.CHANGES)
        self.assertEqual(json.loads(row["marks_json"]), ["path"])
        self.assertEqual(self.write(), (edit, ""))
        self.assertEqual(count(self.work.db(), "edit"), 1)

    def test_the_same_words_again_while_a_box_can_write(self):
        edit, _ = self.write()
        conn = self.work.db()
        sk_db.offer(conn, "host", edit, when(0))
        conn.commit()
        self.mark(1)
        self.assertEqual(self.row(edit), ("offered", 0))
        self.assertEqual(self.write(), (edit, ""))
        self.assertEqual(self.row(edit), ("offered", 1))

    def test_a_withdrawn_one_opened_again(self):
        edit, _ = self.write()
        self.change(edit, "state = 'withdrawn', why = 'the skill changed since', tries = 2")
        self.mark(1)
        self.assertEqual(self.write(), (edit, ""))
        self.assertEqual(self.row(edit), ("new", 1))
        row = self.work.edit(edit)
        self.assertEqual((row["why"], row["tries"]), ("", 0))

    def test_a_marked_one_written_again_after_the_mark_is_gone(self):
        self.mark(1)
        edit, _ = self.write()
        self.mark(2, on=False)
        self.assertEqual(self.write(), (edit, ""))
        self.assertEqual(self.row(edit), ("new", 1))
        conn = self.work.db()
        with self.assertRaises(sqlite3.IntegrityError):  # nor by writing over it
            conn.execute("insert or replace into edit(tier, id, lesson, changes_json, base_sha, state) "
                         "values ('host', ?, 'l1', '[]', '', 'new')", (edit,))
        self.assertEqual(self.row(edit), ("new", 1))

    def test_the_database_marks_an_edit_that_is_opened_past_the_function(self):
        states = []
        for i, (sql, args) in enumerate((("state = 'new'", ()), ("base_sha = ?", ("other",)),
                                         ("state = 'offered', offered_at = ?", (when(1),)))):
            edit, _ = self.write([{"old": "Read the changes.", "new": "Read %d." % i}])
            self.change(edit, "state = 'withdrawn'")
            states.append((edit, sql, args))
        self.mark(1)
        for edit, sql, args in states:
            self.change(edit, sql, args)
        self.assertEqual([self.row(e)[1] for e, _, _ in states], [1, 1, 0])

    def test_a_rewrite(self):
        edit, _ = self.write()
        self.change(edit, "state = 'worse', tries = 1, tries_json = '[1]', failed_answer = 'no'")
        self.mark(1)
        self.assertEqual(self.write(self.OTHER, rewrite=edit), (edit, ""))
        row = self.work.edit(edit)
        self.assertEqual((row["state"], row["box_text"], row["tries"], row["rewrites"], row["tries_json"],
                          row["failed_answer"]), ("new", 1, 0, 1, "", "no"))
        self.assertEqual(json.loads(row["changes_json"]), self.OTHER)
        self.assertEqual(self.write(self.OTHER, rewrite=edit), (edit, ""))  # `check` run twice
        self.mark(2, on=False)
        self.assertEqual(self.write(self.OTHER), (edit, ""))  # its words, as if new
        # The words that failed, proposed again: not the row's words any more, and not opened.
        self.assertEqual(self.write(), (edit, "rewritten"))
        self.assertEqual((self.row(edit), count(self.work.db(), "edit")), (("new", 1), 1))

    def test_a_rewrite_into_the_words_of_another_edit_is_refused(self):
        failed, _ = self.write()
        other, _ = self.write(self.OTHER)
        self.change(failed, "state = 'worse'")
        for sql, closed in (("state = 'offered'", "there"), ("state = 'answered', answer = 'no'", "no"),
                            ("state = 'folded', answer = ''", "folded")):
            self.change(other, sql)
            before = tuple(self.work.edit(failed))
            self.assertEqual(self.write(self.OTHER, rewrite=failed), (other, closed))
            self.assertEqual(tuple(self.work.edit(failed)), before)

    def test_an_answered_or_folded_one_is_not_opened_again(self):
        for i, (sql, closed) in enumerate((("state = 'answered', answer = 'no'", "no"),
                                           ("state = 'answered', answer = 'used'", "used"),
                                           ("state = 'folded'", "folded"))):
            changes = [{"old": "Read the changes.", "new": "Read %d." % i}]
            edit, _ = self.write(changes)
            self.change(edit, sql)
            before = tuple(self.work.edit(edit))
            self.assertEqual(self.write(changes), (edit, closed))
            self.assertEqual(self.write(self.OTHER, rewrite=edit), (edit, closed))
            self.assertEqual(tuple(self.work.edit(edit)), before)


class IndexTests(Case):
    def test_the_queries_of_one_side_do_not_read_every_row(self):
        conn = self.work.db()
        asked = []
        conn.set_trace_callback(asked.append)
        sk_db.new_runs(conn, SKILL, "host")
        sk_db.new_notes(conn, SKILL, "host")
        sk_db.new_lines(conn, SKILL, "host")
        sk_db.lessons(conn, SKILL, "host")
        sk_db.open_edits(conn, SKILL, "host")
        sk_db.open_edits(conn, SKILL)
        conn.set_trace_callback(None)
        self.assertEqual(len(asked), 6)
        plans = []
        for sql in asked:
            plans.append([r[3] for r in conn.execute("explain query plan " + sql)])
            self.assertEqual([p for p in plans[-1] if p.startswith("SCAN")], [], sql)
        # A skill's runs and notes are found by skill and side, not by skill alone.
        for plan, index in ((plans[0], "run_of_look"), (plans[1], "note_of_look")):
            self.assertIn("INDEX %s (skill=? AND tier=?" % index, " ".join(plan))


class InputTests(unittest.TestCase):
    def test_a_skipped_step_left_nothing(self):
        with helpers.Work():
            self.assertIsNone(sk_io.read_input("read"))
            os.makedirs(os.path.join("in", "read"))
            with open(os.path.join("in", "read", "output.json"), "w", encoding="utf-8") as f:
                f.write('{"marks": []}')
            self.assertEqual(sk_io.read_input("read"), {"marks": []})


class NothingSaidTests(Case):
    """What came from a conversation is data: never in stdout, stderr, a file name or an error."""

    def test_a_run_says_nothing(self):
        self.world.run(session="SECRETWORD", texts=("SECRETWORD",))
        self.world.note("SECRETWORD", "SECRETWORD", name="SECRETWORD.md")
        self.day(0)
        self.assertEqual(self.work.said, "")
        names = [f for _, _, files in os.walk("out") for f in files]
        self.assertEqual(sorted(names), sorted(["known.json", "output.json"] +
                                               ["words-%d.txt" % n for n in range(1, 7)]))

    def test_an_error_names_its_kind_only(self):
        for files in ({"index.json": '{"runs": "SECRETWORD'}, {"index.json": '{"skills": [{"SECRETWORD": 1}]}'}, {}):
            self.work.put_input(files)
            err = io.StringIO()
            with mock.patch.dict(os.environ, {"APP_RUN_ID": "0" * 16}), contextlib.redirect_stderr(err):
                self.assertEqual(sk_io.guard("collect", collect.main), 1)
            self.assertRegex(err.getvalue(), r"^collect: it did not finish \(\w+\)\n$")

    def test_no_app_run_is_refused(self):
        self.work.put_input(self.world.files())
        env = {k: v for k, v in os.environ.items() if k != "APP_RUN_ID"}
        err = io.StringIO()
        with mock.patch.dict(os.environ, env, clear=True), contextlib.redirect_stderr(err):
            self.assertEqual(sk_io.guard("collect", collect.main), 1)


if __name__ == "__main__":
    unittest.main()
