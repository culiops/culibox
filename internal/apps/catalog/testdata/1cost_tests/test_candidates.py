"""The candidates step: findings across weeks, feedback, and the agent's input. Rows are built by hand; the
script runs as a step does (a work folder with in/ and state/), so what is checked is the real output.json."""
import contextlib
import datetime
import json
import os
import subprocess
import sys
import unittest

import helpers
import oc_db
import oc_findings
import oc_rules
from test_rules import Db, END, SERIES, day

D = datetime.timedelta
CANDIDATES_PY = os.path.join(helpers.SCRIPTS_DIR, "candidates.py")
ACCOUNT = "123456789012"
EC2_R1 = "R1|aws|%s|Amazon EC2|us-east-1" % ACCOUNT
GROWTH = [100 * 1.5 ** i for i in range(15)]  # fires R1 (and R2) every week from week 9 on


def fetch_output(period_end, account=ACCOUNT):
    return {"paid": {"aws": 0}, "sources": {"aws": {
        "account": account, "complete_through": period_end.isoformat(), "days_fetched": 0, "backfill_left_days": 0,
        "currencies": ["USD"], "anomalies": 0, "forecast": "skipped", "errors": []}}}


def answer(fid, value, at, group="g", run_id="r1"):
    return {"finding_id": fid, "group": group, "answer": value, "at": at, "run_id": run_id}


class Base(unittest.TestCase):
    def setUp(self):
        stack = contextlib.ExitStack()
        self.addCleanup(stack.close)
        self.root = stack.enter_context(helpers.workdir())
        self.db = Db()
        self.conn = self.db.conn
        self.addCleanup(self.conn.close)

    def step(self, period_end=END, feedback=None, budget=None, fetch="default", today=None, raw_feedback=None):
        """Run candidates.py as a step. Returns (process, output.json or None)."""
        self.conn.commit()
        for sub in ("fetch", "_feedback"):
            folder = os.path.join(self.root, "in", sub)
            if os.path.isdir(folder):
                for name in os.listdir(folder):
                    os.remove(os.path.join(folder, name))
        os.makedirs(os.path.join(self.root, "in", "fetch"), exist_ok=True)
        body = fetch_output(period_end) if fetch == "default" else fetch
        with open(os.path.join(self.root, "in", "fetch", "output.json"), "w") as f:
            json.dump(body, f)
        if raw_feedback is not None:
            os.makedirs(os.path.join(self.root, "in", "_feedback"), exist_ok=True)
            with open(os.path.join(self.root, "in", "_feedback", "feedback.json"), "w") as f:
                f.write(raw_feedback)
        if feedback is not None:
            os.makedirs(os.path.join(self.root, "in", "_feedback"), exist_ok=True)
            with open(os.path.join(self.root, "in", "_feedback", "feedback.json"), "w") as f:
                json.dump({"version": 1, "answers": feedback}, f)
        out_path = os.path.join(self.root, "out", "output.json")
        if os.path.exists(out_path):
            os.remove(out_path)
        env = dict(os.environ)
        env.pop("APP_PARAM_BUDGET_MONTH", None)
        if budget is not None:
            env["APP_PARAM_BUDGET_MONTH"] = str(budget)
        if today is not None:
            env["ONECOST_TODAY"] = today.isoformat()
        proc = subprocess.run([sys.executable, "-B", CANDIDATES_PY], env=env, capture_output=True, text=True, cwd=self.root)
        out = None
        if os.path.exists(out_path):
            with open(out_path) as f:
                out = json.load(f)
        return proc, out

    def ok(self, **kw):
        proc, out = self.step(**kw)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        return out

    def q(self, sql, *args):
        return self.conn.execute(sql, args).fetchall()

    def growth(self):
        """Fifteen weeks of 1.5x growth ending at END, and enough fetched days for every rule."""
        self.db.weeks(GROWTH)
        self.db.fetched(120)

    def r1(self, out, bucket="candidates"):
        got = [c for c in out[bucket] if c["rule"] == "R1"]
        self.assertEqual(len(got), 1, got)
        return got[0]


class PeriodTests(Base):
    def test_period_end_comes_from_fetch(self):
        self.growth()
        # The step's own clock says three days later; the data and the fetch block say END.
        out = self.ok(period_end=END, today=END + D(days=3))
        self.assertEqual(out["period_end"], END.isoformat())
        self.assertEqual(self.r1(out)["key"], EC2_R1)
        self.assertEqual({p for (p,) in self.q("select period_end from finding_hits")}, {END.isoformat()})
        self.assertEqual(self.q("select first_seen, last_seen from findings where key = ?", EC2_R1),
                         [(END.isoformat(), END.isoformat())])

    def test_the_earliest_source_sets_the_period_end(self):
        self.growth()
        body = fetch_output(END)
        other = dict(body["sources"]["aws"], complete_through=(END - D(days=1)).isoformat())
        body["sources"]["other"] = other
        out = self.ok(fetch=body)
        self.assertEqual(out["period_end"], (END - D(days=1)).isoformat())

    def test_no_aws_source_writes_an_empty_output(self):
        for body in ({"sources": {}}, None):
            with self.subTest(body=body):
                if body is None:
                    # no in/fetch at all
                    proc, out = self.step_without_fetch()
                else:
                    proc, out = self.step(fetch=body)
                self.assertEqual(proc.returncode, 0, proc.stderr)
                self.assertEqual(out, {"count": 0, "period_end": None, "candidates": [], "over_cap": [], "quiet": [],
                                       "detail_targets": [], "rules_skipped": [], "open_findings": [], "feedback": [],
                                       "provider_anomalies": [], "history": {}})

    def step_without_fetch(self):
        self.conn.commit()
        folder = os.path.join(self.root, "in", "fetch")
        if os.path.isdir(folder):
            for name in os.listdir(folder):
                os.remove(os.path.join(folder, name))
            os.rmdir(folder)
        proc = subprocess.run([sys.executable, "-B", CANDIDATES_PY], capture_output=True, text=True, cwd=self.root)
        with open(os.path.join(self.root, "out", "output.json")) as f:
            return proc, json.load(f)

    def test_a_bad_period_end_fails_loudly(self):
        proc, out = self.step(fetch={"sources": {"aws": {"account": ACCOUNT, "complete_through": "yesterday"}}})
        self.assertEqual(proc.returncode, 2)
        self.assertIn("complete_through", proc.stderr)
        self.assertIsNone(out)


class LifecycleTests(Base):
    def test_rerun_same_period_is_idempotent(self):
        self.growth()
        first = self.ok()
        second = self.ok()
        third = self.ok()
        self.assertEqual(self.q("select count(*) from finding_hits where period = 'week'"),
                         [(len(first["candidates"]),)])
        self.assertEqual(self.q("select max(c) from (select count(*) c from finding_hits group by key, period, period_end)"), [(1,)])
        self.assertEqual(self.q("select count(*) from findings"), [(len(first["candidates"]),)])
        for out in (first, second, third):
            self.assertEqual(self.r1(out)["week_of_finding"], 1)
        self.assertEqual(self.r1(first)["id"], self.r1(third)["id"])

    def test_week_of_finding_counts_consecutive_hits(self):
        self.growth()
        weeks = []
        for k in (35, 28, 14, 7, 0):  # the week of END - 21 is skipped
            weeks.append(self.r1(self.ok(period_end=END - D(days=k)))["week_of_finding"])
        self.assertEqual(weeks, [1, 2, 1, 2, 3])

    def test_fresh_planned_quiets_this_week_and_still_records_the_hit(self):
        self.growth()
        fid = self.r1(self.ok())["id"]
        at = (END + D(days=1)).isoformat() + "T08:00:00Z"
        out = self.ok(feedback=[answer(fid, "planned", at)])
        self.assertEqual([c["id"] for c in out["quiet"] if c["rule"] == "R1"], [fid])
        self.assertEqual([c for c in out["candidates"] if c["rule"] == "R1"], [])
        self.assertEqual(self.q("select state, quiet_until, last_answer, answered_at from findings where id = ?", fid),
                         [("planned", (END + D(days=29)).isoformat(), "planned", at)])
        self.assertEqual(self.q("select count(*) from finding_hits where key = ?", EC2_R1), [(1,)])
        self.assertEqual(out["count"], len(out["candidates"]) + len(out["over_cap"]))

    def test_planned_quiets_for_four_weeks_then_returns(self):
        self.growth()
        pe0 = END - D(days=35)
        fid = self.r1(self.ok(period_end=pe0))["id"]
        feedback = [answer(fid, "planned", (pe0 + D(days=1)).isoformat() + "T08:00:00Z")]
        for weeks in (1, 2, 3, 4):
            out = self.ok(period_end=pe0 + D(days=7 * weeks), feedback=feedback)
            self.assertEqual(self.r1(out, "quiet")["id"], fid, weeks)
            self.assertEqual([c for c in out["candidates"] if c["rule"] == "R1"], [], weeks)
        out = self.ok(period_end=pe0 + D(days=35), feedback=feedback)
        back = self.r1(out)
        self.assertEqual(back["id"], fid)
        self.assertEqual(back["state"], "planned")
        self.assertEqual(back["last_answer"], "planned")
        self.assertEqual(back["week_of_finding"], 6)
        self.assertEqual([c for c in out["quiet"] if c["rule"] == "R1"], [])

    def test_older_answer_does_not_override_newer(self):
        self.growth()
        fid = self.r1(self.ok())["id"]
        newer, older = "2026-12-20T20:00:00Z", "2026-12-21T01:00:00+07:00"  # the second is earlier in UTC, later as text
        self.assertGreater(older, newer)
        self.assertEqual(oc_findings.apply_feedback(self.conn, [answer(fid, "real", newer), answer(fid, "planned", older)]), 1)
        self.assertEqual(self.q("select state, quiet_until, last_answer, answered_at from findings where id = ?", fid),
                         [("real", None, "real", newer)])
        self.assertEqual(oc_findings.apply_feedback(self.conn, [answer(fid, "false_alarm", older)]), 0)
        self.assertEqual(self.q("select state from findings where id = ?", fid), [("real",)])
        self.assertEqual(oc_findings.apply_feedback(self.conn, [answer(fid, "false_alarm", "2026-12-20T20:00:01Z")]), 1)
        self.assertEqual(self.q("select state, quiet_until from findings where id = ?", fid), [("false_alarm", "2027-01-17")])

    def test_every_answer_is_kept_with_the_verdict_the_person_was_shown(self):
        self.growth()
        first = self.r1(self.ok())
        fid = first["id"]
        self.conn.execute("update findings set verdict = 'report' where id = ?", (fid,))
        early, late = "2026-12-20T20:00:00Z", "2026-12-21T01:00:00Z"
        self.assertEqual(oc_findings.apply_feedback(self.conn, [answer(fid, "planned", early, run_id="run-a"), answer(fid, "real", late, run_id="run-b")]), 1)
        rows = "select answered_at, answer, verdict_shown, rule, run_id from answers where finding_id = ? order by answered_at"
        self.assertEqual(self.q(rows, fid), [(early, "planned", "report", "R1", "run-a"), (late, "real", "report", "R1", "run-b")])
        # the verdict changes, the same snapshot comes again: nothing is added and nothing is rewritten
        self.conn.execute("update findings set verdict = 'likely_noise' where id = ?", (fid,))
        oc_findings.apply_feedback(self.conn, [answer(fid, "planned", early, run_id="run-a"), answer(fid, "real", late, run_id="run-b")])
        self.assertEqual(len(self.q(rows, fid)), 2)
        self.assertEqual(self.q(rows, fid)[1][2], "report")
        # an answer for an id no finding has leaves no row
        oc_findings.apply_feedback(self.conn, [answer("r1-0000000000000000", "real", late)])
        self.assertEqual(self.q("select count(*) from answers"), [(2,)])

    def test_feedback_matches_by_id_and_ignores_what_it_does_not_know(self):
        self.growth()
        fid = self.r1(self.ok())["id"]
        at = "2026-12-21T08:00:00Z"
        junk = [answer("r1-0000000000000000", "real", at), answer(fid, "maybe", at), answer(fid, "real", "not a time"),
                {"finding_id": fid}, "text", answer(EC2_R1, "real", at)]
        self.assertEqual(oc_findings.apply_feedback(self.conn, junk), 0)
        self.assertEqual(self.q("select state, answered_at from findings where id = ?", fid), [("open", None)])
        self.assertEqual(oc_findings.apply_feedback(self.conn, [answer(fid, "real", at)]), 1)

    def test_real_stays_in_candidates_and_clears_the_quiet_window(self):
        self.growth()
        fid = self.r1(self.ok())["id"]
        oc_findings.apply_feedback(self.conn, [answer(fid, "planned", "2026-12-21T08:00:00Z")])
        out = self.ok(feedback=[answer(fid, "real", "2026-12-21T09:00:00Z"), answer(fid, "planned", "2026-12-21T08:00:00Z")])
        self.assertEqual(self.r1(out)["state"], "real")
        self.assertIsNone(self.r1(out)["quiet_until"])

    def test_closed_after_four_quiet_weeks_and_reopen_gets_new_id(self):
        self.growth()
        first = self.r1(self.ok())
        self.conn.execute("update findings set verdict = 'real', cause = 'x', last_answer = 'real',"
                          " answered_at = '2026-12-21T08:00:00Z', state = 'real' where id = ?", (first["id"],))
        oc_findings.record_hits(self.conn, [], END + D(days=28))
        self.assertEqual(self.q("select state from findings where id = ?", first["id"]), [("real",)])
        oc_findings.record_hits(self.conn, [], END + D(days=29))
        self.assertEqual(self.q("select state from findings where id = ?", first["id"]), [("closed",)])
        # An answer to a closed finding finds nothing to change.
        self.assertEqual(oc_findings.apply_feedback(self.conn, [answer(first["id"], "planned", "2026-12-21T09:00:00Z")]), 0)
        later = END + D(days=60)
        oc_findings.record_hits(self.conn, [dict(first, observed=1.0, baseline=0.5, delta=0.5)], later)
        row = self.q("select id, first_seen, last_seen, state, verdict, cause, last_answer, answered_at, quiet_until"
                     " from findings where key = ?", EC2_R1)
        self.assertEqual(len(row), 1)
        self.assertNotEqual(row[0][0], first["id"])
        self.assertEqual(row[0][0], oc_rules.make_id(EC2_R1, later.isoformat()))
        self.assertEqual(row[0][1:], (later.isoformat(), later.isoformat(), "open", None, None, None, None, None))

    def test_a_skipped_stretch_reopens_without_a_run_that_closed_it(self):
        self.growth()
        old = self.r1(self.ok(period_end=END - D(days=35)))
        again = self.r1(self.ok())  # five weeks later, no run between
        self.assertNotEqual(again["id"], old["id"])
        self.assertEqual(again["first_seen"], END.isoformat())
        self.assertEqual(again["week_of_finding"], 1)

    def test_a_firing_finding_keeps_its_id_and_first_seen(self):
        self.growth()
        first = self.r1(self.ok(period_end=END - D(days=7)))
        second = self.r1(self.ok())
        self.assertEqual(second["id"], first["id"])
        self.assertEqual(second["first_seen"], (END - D(days=7)).isoformat())
        self.assertEqual(second["week_of_finding"], 2)

    def test_a_quiet_week_closes_what_stopped_firing(self):
        self.growth()
        self.ok(period_end=END - D(days=35))
        self.conn.execute("update cost_daily set billed = 1, effective = 1")  # nothing rises any more
        for k in (28, 21, 14, 7, 0):
            self.ok(period_end=END - D(days=k))
        self.assertEqual(self.q("select state from findings where key = ?", EC2_R1), [("closed",)])


class OutputTests(Base):
    def test_candidate_shape(self):
        self.growth()
        out = self.ok()
        c = self.r1(out)
        for k in ("key", "id", "rule", "provider", "account", "service", "region", "currency", "observed", "baseline",
                  "delta", "pct", "weekly", "provider_signal", "week_of_finding"):
            self.assertIn(k, c)
        self.assertEqual(len(c["weekly"]), 9)
        self.assertEqual(c["id"], oc_rules.make_id(EC2_R1, END.isoformat()))
        self.assertEqual(out["history"], {"aws/" + ACCOUNT: 120})
        self.assertEqual(sorted(out), sorted(["count", "period_end", "candidates", "over_cap", "quiet", "detail_targets",
                                              "rules_skipped", "open_findings", "feedback", "provider_anomalies", "history"]))

    def test_over_cap_never_dropped(self):
        for i in range(160):
            self.db.weeks([100.0] * 8 + [130.0 + i * 3], service="Svc %03d" % i)
        self.db.fetched(70)
        out = self.ok()
        self.assertEqual(len(out["candidates"]), 150)
        self.assertEqual(len(out["over_cap"]), 10)
        self.assertEqual(out["count"], 160)
        deltas = [abs(c["delta"]) for c in out["candidates"]]
        self.assertEqual(deltas, sorted(deltas, reverse=True))
        self.assertLessEqual(max(abs(c["delta"]) for c in out["over_cap"]), min(deltas))
        keys = {c["key"] for c in out["candidates"] + out["over_cap"]}
        self.assertEqual(len(keys), 160)
        self.assertEqual(self.q("select count(*) from findings"), [(160,)])
        self.assertEqual(self.q("select count(*) from finding_hits"), [(160,)])
        self.assertEqual({k for (k,) in self.q("select key from findings")}, keys)
        self.assertEqual(len(out["detail_targets"]), 5)
        self.assertEqual([t["key"] for t in out["detail_targets"]], [c["key"] for c in out["candidates"][:5]])
        self.assertEqual([t["keys"] for t in out["detail_targets"]], [[t["key"]] for t in out["detail_targets"]])

    def test_over_cap_and_quiet_findings_are_still_hits(self):
        for i in range(155):
            self.db.weeks([100.0] * 8 + [130.0 + i * 3], service="Svc %03d" % i)
        self.db.fetched(70)
        out = self.ok()
        quiet_id = out["candidates"][0]["id"]
        over = out["over_cap"][0]
        out = self.ok(feedback=[answer(quiet_id, "false_alarm", "2026-12-21T08:00:00Z")])
        self.assertEqual([c["id"] for c in out["quiet"]], [quiet_id])
        self.assertEqual(len(out["candidates"]), 150)
        self.assertEqual(len(out["over_cap"]), 4)
        self.assertEqual(out["count"], 154)
        self.assertEqual(self.q("select count(*) from finding_hits where key = ?", over["key"]), [(1,)])
        self.assertEqual(self.q("select count(*) from finding_hits"), [(155,)])

    def test_detail_targets_skip_r4_and_quiet(self):
        self.db.weeks([100.0] * 9)
        self.db.fetched(70)
        out = self.ok(budget=1)  # the month's bill is far over a budget of 1
        r4 = [c for c in out["candidates"] if c["rule"] == "R4"]
        self.assertEqual(len(r4), 1)
        self.assertEqual(len(r4[0]["key"].split("|")), 6)
        self.assertEqual(out["detail_targets"], [])
        self.db.weeks([100.0] * 8 + [400.0], service="Amazon S3")
        out = self.ok(budget=1)
        self.assertEqual([t["service"] for t in out["detail_targets"]], ["Amazon S3"])
        self.assertEqual(out["detail_targets"][0], {"key": "R1|aws|%s|Amazon S3|us-east-1" % ACCOUNT,
                                                    "keys": ["R1|aws|%s|Amazon S3|us-east-1" % ACCOUNT], "provider": "aws",
                                                    "account": ACCOUNT, "service": "Amazon S3", "region": "us-east-1",
                                                    "period_end": END.isoformat()})
        sid = [c["id"] for c in out["candidates"] if c["service"] == "Amazon S3"][0]
        out = self.ok(budget=1, feedback=[answer(sid, "planned", "2026-12-21T08:00:00Z")])
        self.assertEqual(out["detail_targets"], [])

    def test_one_series_firing_two_rules_is_one_target_with_two_keys(self):
        self.growth()  # Amazon EC2 in us-east-1 fires R1 and R2 (R3 needs a quiet baseline, so it cannot join them)
        for i in range(6):
            self.db.weeks([100.0] * 8 + [130.0 + i * 3], service="Svc %02d" % i)
        out = self.ok()
        ec2 = [c for c in out["candidates"] if c["service"] == "Amazon EC2"]
        self.assertEqual({c["rule"] for c in ec2}, {"R1", "R2"})
        targets = out["detail_targets"]
        self.assertEqual(len(targets), 5)
        series = [(t["provider"], t["account"], t["service"], t["region"]) for t in targets]
        self.assertEqual(len(set(series)), 5)  # five distinct series: room is left for four others
        top = targets[0]
        self.assertEqual(top["service"], "Amazon EC2")
        self.assertEqual(top["keys"], [c["key"] for c in sorted(ec2, key=lambda c: (-abs(c["delta"]), c["key"]))])
        self.assertEqual(top["key"], top["keys"][0])
        self.assertEqual(len(top["keys"]), 2)
        for t in targets[1:]:
            self.assertEqual(t["keys"], [t["key"]])

    def test_targets_are_ranked_by_the_series_largest_delta(self):
        # a small series with three rules must not outrank a bigger series with one
        self.growth()
        self.db.weeks([100.0] * 8 + [100000.0], service="Huge")
        out = self.ok()
        self.assertEqual([t["service"] for t in out["detail_targets"]][:2], ["Huge", "Amazon EC2"])

    def test_rules_skipped_pass_through(self):
        self.db.weeks([100.0] * 3)
        self.db.fetched(20)
        out = self.ok()
        self.assertEqual({(s["rule"], s["have_days"], s["need_days"]) for s in out["rules_skipped"]},
                         {("R1", 20, 63), ("R2", 20, 56), ("R3", 20, 97)})
        self.assertEqual(out["count"], 0)

    def test_open_findings_are_the_ones_not_firing_newest_first(self):
        self.growth()
        for i, last in enumerate(("2026-12-10", "2026-12-18", "2026-12-14")):
            self.conn.execute(
                "insert into findings(key, id, rule, provider, account, service, region, currency, first_seen, last_seen)"
                " values (?, ?, 'R1', 'aws', ?, ?, 'us-east-1', 'USD', '2026-11-01', ?)",
                ("R1|aws|%s|Old %d|us-east-1" % (ACCOUNT, i), "r1-old%d" % i, ACCOUNT, "Old %d" % i, last))
        self.conn.execute("insert into findings(key, id, rule, provider, account, service, region, currency, first_seen,"
                          " last_seen, state) values ('R1|aws|%s|Gone|us-east-1', 'r1-gone', 'R1', 'aws', ?, 'Gone',"
                          " 'us-east-1', 'USD', '2026-01-01', '2026-01-08', 'closed')" % ACCOUNT, (ACCOUNT,))
        out = self.ok()
        self.assertEqual([f["service"] for f in out["open_findings"]], ["Old 1", "Old 2", "Old 0"])
        firing = {c["key"] for c in out["candidates"]}
        self.assertTrue(all(f["key"] not in firing for f in out["open_findings"]))

    def test_open_findings_stop_at_100(self):
        self.growth()
        for i in range(120):
            self.conn.execute(
                "insert into findings(key, id, rule, provider, account, service, region, currency, first_seen, last_seen)"
                " values (?, ?, 'R1', 'aws', ?, ?, 'us-east-1', 'USD', '2026-11-01', '2026-12-15')",
                ("R1|aws|%s|Old %d|us-east-1" % (ACCOUNT, i), "r1-old%d" % i, ACCOUNT, "Old %d" % i))
        self.assertEqual(len(self.ok()["open_findings"]), 100)

    def test_feedback_covers_twelve_weeks_with_the_finding_named(self):
        self.growth()
        c = self.r1(self.ok())
        recent = answer(c["id"], "real", "2026-12-21T08:00:00Z", run_id="r9")
        edge = answer("r1-unknown", "planned", (END - D(days=84)).isoformat() + "T00:00:00Z")
        old = answer(c["id"], "planned", (END - D(days=85)).isoformat() + "T23:59:59Z")
        out = self.ok(feedback=[recent, edge, old])
        self.assertEqual([f["finding_id"] for f in out["feedback"]], [c["id"], "r1-unknown"])
        named = out["feedback"][0]
        self.assertEqual((named["key"], named["rule"], named["service"], named["region"]),
                         (EC2_R1, "R1", "Amazon EC2", "us-east-1"))
        self.assertEqual((named["answer"], named["at"], named["run_id"], named["group"]), ("real", recent["at"], "r9", "g"))
        self.assertNotIn("key", out["feedback"][1])

    def test_feedback_stops_at_200(self):
        self.growth()
        rows = [answer("r1-x%d" % i, "real", "2026-12-21T08:00:00Z") for i in range(260)]
        self.assertEqual(len(self.ok(feedback=rows)["feedback"]), 200)

    def test_provider_anomalies_overlap_the_last_14_days(self):
        self.growth()
        causes = [{"Service": "Amazon S3", "Region": "us-east-1"}]
        self.db.weeks([100.0] * 9, service="Amazon S3")
        self.db.anomaly("in", day(10).isoformat(), day(8).isoformat(), causes)
        self.db.anomaly("running", day(3).isoformat(), None, causes)
        self.db.anomaly("ended-before", day(30).isoformat(), day(14).isoformat(), causes)
        self.db.anomaly("future", (END + D(days=2)).isoformat(), None, causes)
        out = self.ok()
        self.assertEqual({a["anomaly_id"] for a in out["provider_anomalies"]}, {"in", "running"})
        self.assertEqual({c["service"] for c in out["candidates"] if c["rule"] == "provider"}, {"Amazon S3"})

    def test_a_malformed_feedback_file_fails_loudly(self):
        self.growth()
        proc, out = self.step(raw_feedback="{")
        self.assertEqual(proc.returncode, 2)
        self.assertIn("feedback", proc.stderr)

    def test_output_stays_under_900_kib(self):
        self.growth()
        for i in range(100):
            self.conn.execute(
                "insert into findings(key, id, rule, provider, account, service, region, currency, first_seen, last_seen,"
                " cause) values (?, ?, 'R1', 'aws', ?, ?, 'us-east-1', 'USD', '2026-11-01', ?, ?)",
                ("R1|aws|%s|Old %03d|us-east-1" % (ACCOUNT, i), "r1-old%03d" % i, ACCOUNT, "Old %03d" % i,
                 "2026-12-%02d" % (1 + i % 20), "c" * 12000))
        rows = [answer("r1-x%d" % i, "real", "2026-12-21T08:00:00Z", group="g" * 1000) for i in range(200)]
        out = self.ok(feedback=rows)
        with open(os.path.join(self.root, "out", "output.json"), "rb") as f:
            self.assertLessEqual(len(f.read()), 900 * 1024)
        self.assertEqual(self.r1(out)["key"], EC2_R1)  # the candidate is never what is cut
        self.assertLess(len(out["open_findings"]), 100)
        self.assertGreater(len(out["open_findings"]), 0)
        self.assertEqual(len(out["feedback"]), 200)  # open_findings alone made room, so the next list is untouched
        newest = [f["last_seen"] for f in out["open_findings"]]
        self.assertEqual(newest, sorted(newest, reverse=True))

    def test_feedback_is_trimmed_after_open_findings(self):
        self.growth()
        rows = [answer("r1-x%d" % i, "real", "2026-12-21T08:00:00Z", group="g" * 6000) for i in range(200)]
        self.conn.execute(
            "insert into findings(key, id, rule, provider, account, service, region, currency, first_seen, last_seen, cause)"
            " values ('R1|aws|%s|Old|us-east-1', 'r1-old', 'R1', 'aws', ?, 'Old', 'us-east-1', 'USD', '2026-11-01',"
            " '2026-12-15', 'c')" % ACCOUNT, (ACCOUNT,))
        out = self.ok(feedback=rows)
        self.assertEqual(out["open_findings"], [])
        self.assertTrue(0 < len(out["feedback"]) < 200)
        self.assertEqual(self.r1(out)["key"], EC2_R1)

    def test_candidates_too_big_to_fit_fail_loudly_and_change_nothing(self):
        for i in range(60):
            self.db.weeks([100.0] * 8 + [400.0], service="S%02d-" % i + "x" * 20000)
        self.db.fetched(70)
        proc, out = self.step()
        self.assertEqual(proc.returncode, 2)
        self.assertIn("too big", proc.stderr)
        self.assertIsNone(out)
        self.assertEqual(self.q("select count(*) from findings"), [(0,)])
        self.assertEqual(self.q("select count(*) from finding_hits"), [(0,)])


class FixRoundTests(Base):
    OTHER = "111122223333"

    def test_only_the_account_fetch_read_is_looked_at(self):
        self.growth()
        self.db.weeks(GROWTH, account=self.OTHER)
        self.db.fetched(120, account=self.OTHER)
        self.db.weeks([100.0] * 9, account=self.OTHER, service="Amazon S3")
        self.db.anomaly("old-acct", day(3).isoformat(), None, [{"Service": "Amazon S3", "Region": "us-east-1"}],
                        account=self.OTHER)
        self.db.anomaly("new-acct", day(3).isoformat(), None, [{"Service": "Amazon EC2", "Region": "us-east-1"}])
        self.conn.execute(
            "insert into findings(key, id, rule, provider, account, service, region, currency, first_seen, last_seen)"
            " values ('R1|aws|%s|Amazon EC2|us-east-1', 'r1-other', 'R1', 'aws', ?, 'Amazon EC2', 'us-east-1', 'USD',"
            " '2026-12-01', '2026-12-13')" % self.OTHER, (self.OTHER,))
        # one skipped rule for the other account: it has too little history
        self.db.fetched(120, account=ACCOUNT)
        self.conn.execute("delete from fetched_days where account = ?", (self.OTHER,))
        before = self.q("select * from findings where account = ?", self.OTHER)
        out = self.ok(budget=1)
        for bucket in ("candidates", "over_cap", "quiet", "rules_skipped", "provider_anomalies", "detail_targets"):
            for item in out[bucket]:
                self.assertNotEqual(item.get("account", ACCOUNT), self.OTHER, (bucket, item))
        self.assertNotIn(self.OTHER, " ".join(c["key"] for c in out["candidates"]))
        self.assertEqual([a["anomaly_id"] for a in out["provider_anomalies"]], ["new-acct"])
        self.assertTrue(out["candidates"])
        self.assertEqual(self.q("select * from findings where account = ?", self.OTHER), before)
        self.assertEqual(self.q("select count(*) from finding_hits where key like ?", "%" + self.OTHER + "%"), [(0,)])

    def test_a_whole_account_candidate_never_takes_a_detail_slot(self):
        for i in range(6):
            self.db.weeks([100.0] * 8 + [400.0 + 10 * i], service="Svc %d" % i)
        self.db.fetched(70)
        self.db.anomaly("nobody", day(2).isoformat(), None, [])  # no root cause: service and region "*"
        out = self.ok()
        star = [c for c in out["candidates"] if c["rule"] == "provider"]
        self.assertEqual([(c["service"], c["region"]) for c in star], [("*", "*")])
        self.assertEqual(max(out["candidates"], key=lambda c: abs(c["delta"]))["rule"], "provider")
        self.assertEqual(len(out["detail_targets"]), 5)
        self.assertTrue(all("*" not in (t["service"], t["region"]) for t in out["detail_targets"]))

    def test_feedback_is_newest_first_whatever_the_snapshot_order(self):
        self.growth()
        rows = [answer("r1-x%d" % i, "real", "2026-12-%02dT08:00:00Z" % (1 + i % 20)) for i in range(260)]
        rows += [answer("r1-newest", "real", "2026-12-25T08:00:00Z")]
        rows.sort(key=lambda a: a["at"])  # oldest first: the opposite of the engine's order
        got = self.ok(feedback=rows)["feedback"]
        self.assertEqual(len(got), 200)
        self.assertEqual(got[0]["finding_id"], "r1-newest")
        ats = [a["at"] for a in got]
        self.assertEqual(ats, sorted(ats, reverse=True))

    def test_an_old_id_does_not_land_on_the_reopened_finding(self):
        self.growth()
        old = self.r1(self.ok(period_end=END - D(days=35)))
        new = self.r1(self.ok())  # reopened: five weeks of silence
        self.assertNotEqual(new["id"], old["id"])
        out = self.ok(feedback=[answer(old["id"], "false_alarm", "2026-12-21T08:00:00Z")])
        self.assertEqual(self.r1(out)["state"], "open")
        self.assertEqual(self.r1(out, "candidates")["id"], new["id"])
        self.assertEqual(self.q("select state, last_answer, quiet_until from findings where id = ?", new["id"]),
                         [("open", None, None)])

    def test_names_with_quotes_and_bars_survive_the_round_trip(self):
        service, region = 'Amazon "Q" | Svc\'s', 'us-"east"|1'
        self.db.weeks([100.0] * 8 + [400.0], service=service, region=region)
        self.db.fetched(70)
        out = self.ok()
        c = self.r1(out)
        self.assertEqual((c["service"], c["region"]), (service, region))
        self.assertEqual(c["key"], 'R1|aws|%s|Amazon "Q" / Svc\'s|us-"east"/1' % ACCOUNT)
        self.assertEqual(self.q("select key, service, region from findings"), [(c["key"], service, region)])
        again = self.ok(feedback=[answer(c["id"], "real", "2026-12-21T08:00:00Z")])
        fb = again["feedback"][0]
        self.assertEqual((fb["key"], fb["service"], fb["region"]), (c["key"], service, region))
        self.assertEqual(out["detail_targets"][0]["service"], service)


class WeekOfFindingTests(Base):
    """Ruling R27: a streak is a run of hits no more than 13 days apart; week N = (period_end - streak start) // 7 + 1.
    An off-cycle run (Run now on another weekday, a catch_up_once run a day late) does not restart the count."""

    KEY = "R1|aws|%s|S|r" % ACCOUNT

    def hits(self, *ends):
        c = {"key": self.KEY, "rule": "R1", "provider": "aws", "account": ACCOUNT, "service": "S", "region": "r",
             "currency": "USD", "observed": 20.0, "baseline": 5.0, "delta": 15.0}
        for pe in ends:
            oc_findings.record_hits(self.conn, [dict(c)], pe)

    def week(self, pe):
        return oc_findings.week_of_finding(self.conn, self.KEY, pe)

    def test_a_run_now_on_another_weekday_does_not_restart_the_count(self):
        sat = [datetime.date(2026, 11, 28) + D(days=7 * i) for i in range(4)]
        self.hits(sat[0], sat[1], sat[2])
        self.assertEqual(self.week(sat[2]), 3)
        self.hits(sat[2] + D(days=2))  # Run now, two days after the weekly run
        self.assertEqual(self.week(sat[2] + D(days=2)), 3)
        self.hits(sat[3])
        self.assertEqual(self.week(sat[3]), 4)

    def test_a_catch_up_run_a_day_late_does_not_restart_the_count(self):
        sat = datetime.date(2026, 11, 28)
        self.hits(sat, sat + D(days=7), sat + D(days=15), sat + D(days=21))  # the third run was a day late
        self.assertEqual(self.week(sat + D(days=15)), 3)
        self.assertEqual(self.week(sat + D(days=21)), 4)

    def test_a_gap_of_more_than_13_days_starts_a_new_streak(self):
        sat = datetime.date(2026, 11, 7)
        self.hits(sat, sat + D(days=7), sat + D(days=28), sat + D(days=35))  # 21 days with no hit
        self.assertEqual(self.week(sat + D(days=35)), 2)
        self.hits(sat + D(days=49))  # 14 days after the last hit: a missed week starts over too
        self.assertEqual(self.week(sat + D(days=49)), 1)

    def test_thirteen_days_apart_is_still_one_streak(self):
        sat = datetime.date(2026, 11, 7)
        self.hits(sat, sat + D(days=13))
        self.assertEqual(self.week(sat + D(days=13)), 2)

    def test_no_hit_at_period_end_is_week_0_and_a_rerun_does_not_grow_it(self):
        sat = datetime.date(2026, 11, 28)
        self.hits(sat, sat + D(days=7))
        self.assertEqual(self.week(sat + D(days=14)), 0)
        self.hits(sat + D(days=7))
        self.assertEqual(self.week(sat + D(days=7)), 2)


class CatchUpTests(Base):
    """R28: a run that stopped catching up leaves a hole in the newest weeks. The rules that read those days must
    not fire on the hole (a missing day reads as zero spend in a baseline week). They need an unbroken run of
    fetched usage days back from period_end (oc_rules.history_days), so the hole skips them, in rules_skipped."""

    def hole(self):
        """$10 a day for 120 days, except days 7..34 (a stopped catch-up kept only the newest 7 days)."""
        for k in range(120):
            if not 7 <= k <= 34:
                self.db.cost(day(k), 10.0)
                self.conn.execute("insert into fetched_days values ('aws', ?, ?, 'usage', 'now')", (ACCOUNT, day(k).isoformat()))

    def gap_fetch(self):
        body = fetch_output(END)
        body["sources"]["aws"]["recent_gap"] = {"first": day(34).isoformat(), "last": day(7).isoformat(), "days": 28,
                                                "reason": "paid request 21 would pass the cap of 20"}
        return body

    def test_no_r1_to_r3_fires_on_the_missing_days_and_each_is_listed_as_skipped(self):
        self.hole()
        out = self.ok(fetch=self.gap_fetch())
        self.assertEqual([c for c in out["candidates"] + out["over_cap"] if c["rule"] in ("R1", "R2", "R3")], [])
        self.assertEqual({(s["rule"], s["have_days"]) for s in out["rules_skipped"]}, {("R1", 7), ("R2", 7), ("R3", 7)})

    def test_the_same_rows_marked_fetched_would_fire_r1(self):
        """The guard above is the history check: with the hole marked fetched, the zero weeks make a false R1."""
        self.hole()
        self.db.fetched(120)
        out = self.ok(fetch=self.gap_fetch())
        self.assertEqual([c["rule"] for c in out["candidates"]], ["R1"])


if __name__ == "__main__":
    unittest.main()
