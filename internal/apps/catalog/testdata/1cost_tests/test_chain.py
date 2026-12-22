"""The chain tests: the step scripts run in the engine's order by chainrun.py, with the fake aws and a canned agent.

Each test is a whole run (or two). The tests of the harness itself (a tiny app of its own) say where it follows the
engine; the live-mode tests only ever put the fake aws on PATH, so nothing real is called.
"""
import contextlib
import datetime
import json
import os
import re
import shutil
import sqlite3
import stat
import subprocess
import sys
import tempfile
import textwrap
import unittest

import chainrun
import helpers

D = datetime.date
ACCOUNT = "123456789012"
EC2 = "Amazon Elastic Compute Cloud - Compute"
KEY = "R1|aws|%s|%s|us-east-1" % (ACCOUNT, EC2)
DAY1 = D(2026, 12, 21)  # period end 2026-12-19
DAY2 = D(2026, 12, 28)  # period end 2026-12-26
SPIKE = "chain_spike"
FAILED_LINE = "Analysis failed its checks this week"
WEB_TESTDATA = os.path.normpath(os.path.join(helpers.HERE, "..", "..", "..", "..", "web", "testdata"))
EVENT_ID = "aaaaaaaa-1111-4222-8333-bbbbbbbbbbbb"


def finding(c, **over):
    """A well-formed finding for a candidate, with code's own numbers."""
    f = {"key": c["key"], "verdict": "report", "reason": "a clear rise", "priority": "high", "period_end": None,
         "observed": c["observed"], "baseline": c["baseline"], "cause": "A new fleet started on the 13th.",
         "confidence": "medium", "evidence": [{"kind": "candidate", "id": "candidate:" + c["key"]},
                                              {"kind": "cloudtrail", "id": "cloudtrail:" + EVENT_ID}],
         "recommendation": "Check the fleet.", "est": c["delta"]}
    f.update(over)
    return f


def good_answer(**over):
    """A canned answer that covers every candidate with its real numbers."""
    def answer(ctx):
        cands = ctx.input("candidates")
        return {"findings": [finding(c, period_end=cands["period_end"], **over) for c in cands["candidates"]],
                "data_gaps": []}
    return answer


EMPTY = {"findings": [], "data_gaps": []}


class ChainBase(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="1cost-chain-")
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.chain = chainrun.Chain(os.path.join(self.tmp, "w"))

    def go(self, today=DAY1, scenario=SPIKE, canned=None, **kw):
        run = self.chain.run(today=today, scenario=scenario, canned=canned if canned is not None else [EMPTY], **kw)
        self.assertEqual(run.paid_total, len(run.ce_calls()), "the paid count must equal the Cost Explorer calls made")
        return run

    def sql(self, query, *args):
        conn = sqlite3.connect(self.chain.state_path)
        try:
            return conn.execute(query, args).fetchall()
        finally:
            conn.close()

    def report_findings(self, run):
        return run.kept_json("report", "report.json")["findings"]


class FirstRunTests(ChainBase):
    def test_first_run_quiet_account(self):
        run = self.go(scenario="quiet", canned=[EMPTY])
        for step in ("migrate", "fetch", "candidates", "analyze", "verify", "report"):
            self.assertEqual(run.class_of(step), "ok", step)
        # a first paid run is the backfill: the run's cap is 60, not 25
        self.assertEqual(run.step_cap["fetch"], [60])
        self.assertGreater(run.paid_total, 25)
        self.assertEqual(run.kept_json("fetch")["sources"]["aws"]["backfill_left_days"], 0)
        self.assertEqual(run.kept_json("candidates")["count"], 0)
        # nothing to drill into: detail is skipped, left no folder, and paid nothing
        self.assertEqual(run.state_of("detail"), "skipped")
        self.assertIsNone(run.kept("detail"))
        self.assertNotIn("detail", run.paid_by_step)
        md = run.kept("report", "report.md")
        self.assertIn("Nothing needs a look this week.", md)
        self.assertEqual(self.report_findings(run), [])
        self.assertTrue(self.chain.has_ledger("aws"))

    def test_second_run_uses_the_normal_cap_and_asks_for_little(self):
        first = self.go(scenario="quiet", canned=[EMPTY])
        second = self.go(today=DAY2, scenario="quiet", canned=[EMPTY])
        self.assertEqual(second.step_cap["fetch"], [25])
        self.assertLess(second.paid_total, first.paid_total)
        self.assertEqual(second.kept_json("candidates")["count"], 0)
        # the state carries the week before: the second run's period end is a week on, and it fetched a week
        self.assertEqual(second.kept_json("candidates")["period_end"], "2026-12-26")


class SpikeTests(ChainBase):
    def test_spike_week_end_to_end(self):
        run = self.go(canned=[good_answer()])
        cands = run.kept_json("candidates")
        self.assertEqual([c["key"] for c in cands["candidates"]], [KEY])
        self.assertEqual(cands["count"], 1)
        self.assertEqual(run.state_of("detail"), "succeeded")
        self.assertEqual(run.paid_by_step["detail"], {"aws": 1})
        self.assertEqual(run.class_of("analyze"), "ok")
        verdict = run.kept_json("verify")
        self.assertEqual((verdict["check"], verdict["answered"]), ("pass", True))
        self.assertTrue(verdict["results"][0]["verified"], verdict["results"][0]["problems"])
        # the finding is in both files, with code's numbers
        md = run.kept("report", "report.md")
        self.assertIn("280.00 USD", md)
        self.assertIn("A new fleet started on the 13th.", md)
        self.assertNotIn("unverified", md)
        entries = self.report_findings(run)
        self.assertEqual([(e["id"], e["group"], e["collapsed"]) for e in entries], [(cands["candidates"][0]["id"], "r1", False)])
        self.assertEqual([o["id"] for o in entries[0]["options"]], ["real", "planned", "false_alarm"])
        # the state kept the verdict and the report row
        self.assertEqual(self.sql("select verdict, verified from findings where key = ?", KEY), [("report", 1)])
        self.assertEqual(len(self.sql("select run_id from reports")), 1)
        self.assertEqual(self.report_findings(run)[0]["id"], self.sql("select id from findings")[0][0])
        self.assertEqual(run.fail_class, "")

    def test_evidence_ids_without_their_kind_prefix_still_end_verified(self):
        # #470: a real model wrote {"kind": "candidate", "id": "<key>"} with no "candidate:" in front.
        bare = [{"kind": "candidate", "id": KEY}, {"kind": "cloudtrail", "id": EVENT_ID}]
        run = self.go(canned=[good_answer(evidence=bare)])
        verdict = run.kept_json("verify")
        self.assertEqual((verdict["check"], verdict["answered"]), ("pass", True))
        self.assertTrue(verdict["results"][0]["verified"], verdict["results"][0]["problems"])
        self.assertNotIn("unverified", run.kept("report", "report.md"))
        self.assertEqual(self.sql("select verdict, verified from findings where key = ?", KEY), [("report", 1)])

    def test_report_json_matches_the_fixture_the_go_reader_parses(self):
        """internal/web/apps_findings_1cost_test.go parses these two files. They are the harness's own report.json of a
        spike week and of the week after a Planned answer; run with CHAIN_UPDATE_FIXTURES=1 to rewrite them."""
        first = self.go(canned=[good_answer()])
        entry = self.report_findings(first)[0]
        self.chain.answer(entry["id"], entry["group"], "planned", "2026-12-22T09:00:00Z", run_id=first.run_id)
        second = self.go(today=DAY2, canned=[EMPTY])
        for name, run in (("1cost_report_spike.json", first), ("1cost_report_answered.json", second)):
            text = run.kept("report", "report.json")
            self.assertLessEqual(set(re.findall(r"(?<![0-9])[0-9]{12}(?![0-9])", text)), {ACCOUNT})
            path = os.path.join(WEB_TESTDATA, name)
            if os.environ.get("CHAIN_UPDATE_FIXTURES") == "1":
                os.makedirs(WEB_TESTDATA, exist_ok=True)
                with open(path, "w") as f:
                    f.write(text)
            with open(path) as f:
                self.assertEqual(f.read(), text, "%s is stale: run with CHAIN_UPDATE_FIXTURES=1" % name)

    def test_retry_then_check_failed_still_reports_facts(self):
        seen = []

        def forgets_the_candidate(ctx):
            seen.append((ctx.attempt, ctx.message))
            return EMPTY

        run = self.go(canned=[forgets_the_candidate, forgets_the_candidate])
        # the engine asked once more, with the checker's message naming the key it was missing
        self.assertEqual([a for a, _ in seen], [1, 2])
        self.assertEqual(seen[0][1], "")
        self.assertIn(KEY, seen[1][1])
        self.assertEqual(run.retries, 1)
        self.assertEqual(run.kept_json("verify")["check"], "retry")
        self.assertEqual((run.state_of("analyze"), run.class_of("analyze")), ("failed", "check_failed"))
        self.assertEqual(run.fail_class, "check_failed")
        # the refused answer was set aside, not handed on, and the report ran without it
        self.assertIsNone(run.kept("analyze"))
        self.assertTrue(os.path.exists(run.kept_path("analyze", "a2/output.json")))
        self.assertEqual(run.class_of("report"), "ok")
        md = run.kept("report", "report.md")
        self.assertIn(FAILED_LINE, md)
        self.assertIn("280.00 USD", md)
        self.assertNotIn("A new fleet", md)
        self.assertEqual(len(self.report_findings(run)), 1)
        self.assertEqual(self.sql("select verdict from findings where key = ?", KEY), [(None,)])

    def test_shape_failure_gets_one_retry_then_check_failed(self):
        run = self.go(canned=[{"findings": "nope"}, {"findings": [], "data_gaps": "nope"}])
        self.assertEqual(run.attempts["analyze"], 2)
        self.assertEqual(run.class_of("analyze"), "check_failed")
        self.assertIn("shape check", run.ends["analyze"].reason)
        # verify ran (check_failed is usable) and, with no analyze input, says it was not answered
        self.assertEqual(run.kept_json("verify")["answered"], False)
        self.assertIn(FAILED_LINE, run.kept("report", "report.md"))

    def test_a_good_second_attempt_is_used(self):
        run = self.go(canned=[EMPTY, good_answer()])
        self.assertEqual((run.retries, run.attempts["analyze"], run.attempts["verify"]), (1, 2, 2))
        self.assertEqual(run.class_of("analyze"), "ok")
        self.assertEqual(run.kept_json("verify")["check"], "pass")
        self.assertIn("A new fleet started on the 13th.", run.kept("report", "report.md"))
        self.assertEqual(run.fail_class, "")

    def test_lying_agent_marked_unverified(self):
        run = self.go(canned=[good_answer(observed=999.0, est=5000.0)])
        verdict = run.kept_json("verify")
        self.assertEqual(verdict["check"], "pass")
        res = verdict["results"][0]
        self.assertFalse(res["verified"])
        self.assertTrue(any("observed" in p for p in res["problems"]), res["problems"])
        md = run.kept("report", "report.md")
        self.assertIn("This finding is unverified", md)
        self.assertIn("1 unverified", md)
        self.assertIn("280.00 USD", md)  # code's number, not the agent's
        self.assertNotIn("999", md)
        self.assertEqual(self.report_findings(run)[0]["collapsed"], False)
        self.assertEqual(self.sql("select verified from findings where key = ?", KEY), [(0,)])

    def test_agent_crash_skips_verify_and_report(self):
        """The engine's rule, mirrored and not fixed: a crash (not check_failed) of the agent step means the steps
        that take it as input do not run, so no report is kept."""
        run = self.go(canned=[chainrun.Crash("the agent exited with code 1")])
        self.assertEqual((run.state_of("analyze"), run.class_of("analyze")), ("failed", "crash"))
        for step in ("verify", "report"):
            self.assertEqual(run.state_of(step), "not_run", step)
            self.assertIsNone(run.kept(step))
        self.assertEqual(run.fail_step, "analyze")

    def test_agent_timeout_is_not_check_failed_either(self):
        run = self.go(canned=[chainrun.Timeout()])
        self.assertEqual(run.class_of("analyze"), "timeout")
        self.assertEqual(run.state_of("report"), "not_run")


class FeedbackTests(ChainBase):
    def spike_then_answer(self, answer):
        first = self.go(canned=[good_answer()])
        entry = self.report_findings(first)[0]
        self.chain.answer(entry["id"], entry["group"], answer, "2026-12-22T09:00:00Z", run_id=first.run_id)
        return first, entry

    def test_planned_feedback_quiets_next_run(self):
        first, entry = self.spike_then_answer("planned")
        second = self.go(today=DAY2, canned=[EMPTY])
        cands = second.kept_json("candidates")
        # the spike goes on in the data, but the finding is quiet: not a candidate, not drilled into, not analysed
        self.assertEqual((cands["count"], cands["candidates"], cands["detail_targets"]), (0, [], []))
        self.assertEqual([q["key"] for q in cands["quiet"]], [KEY])
        self.assertEqual(cands["quiet"][0]["state"], "planned")
        self.assertEqual(second.state_of("detail"), "skipped")
        self.assertEqual(cands["feedback"][0]["finding_id"], entry["id"])
        self.assertEqual(cands["feedback"][0]["answer"], "planned")
        # it stays visible in the report (collapsed), under its own id
        self.assertEqual([(e["id"], e["collapsed"]) for e in self.report_findings(second)], [(entry["id"], True)])
        self.assertIn("Quiet", second.kept("report", "report.md"))
        # the answer is in the append-only table with the verdict the person was shown
        self.assertEqual(self.sql("select finding_id, answer, verdict_shown, rule, run_id from answers"),
                         [(entry["id"], "planned", "report", "R1", first.run_id)])

    def test_without_the_answer_the_same_week_fires_again(self):
        """The control of the test above: the answer, fed through in/_feedback, is what quiets it."""
        self.go(canned=[good_answer()])
        second = self.go(today=DAY2, canned=[good_answer()])
        cands = second.kept_json("candidates")
        self.assertEqual([c["key"] for c in cands["candidates"]], [KEY])
        self.assertEqual(cands["quiet"], [])
        self.assertEqual(second.state_of("detail"), "succeeded")

    def test_real_feedback_does_not_quiet(self):
        self.spike_then_answer("real")
        second = self.go(today=DAY2, canned=[good_answer()])
        cands = second.kept_json("candidates")
        self.assertEqual([c["key"] for c in cands["candidates"]], [KEY])
        self.assertEqual(cands["candidates"][0]["state"], "real")

    def test_the_snapshot_is_newest_first_and_has_the_engine_shape(self):
        probe = ProbeApp(self.tmp)
        chain = chainrun.Chain(os.path.join(self.tmp, "probe"), app_dir=probe.dir)
        chain.answer("r1-a", "r1", "real", "2026-12-01T00:00:00Z", run_id="a" * 16)
        chain.answer("r1-b", "r1", "planned", "2026-12-03T00:00:00Z", run_id="b" * 16)
        run = chain.run(today=DAY1)
        snap = run.kept_json("probe", "seen.json")["feedback"]
        self.assertEqual(snap["version"], 1)
        self.assertEqual([a["finding_id"] for a in snap["answers"]], ["r1-b", "r1-a"])
        self.assertEqual(sorted(snap["answers"][0]), ["answer", "at", "finding_id", "group", "run_id"])
        # the migration is given no feedback folder
        self.assertFalse(run.kept_json("migrate")["saw"])


class PaidTests(ChainBase):
    def test_paid_count_never_exceeds_cap_over_a_run(self):
        for cap in (6, 10, 16):
            with self.subTest(cap=cap):
                chain = chainrun.Chain(os.path.join(self.tmp, "cap%d" % cap))
                run = chain.run(today=DAY1, scenario=SPIKE, canned=[EMPTY, EMPTY], paid_cap=cap)
                calls = len(run.ce_calls())
                self.assertEqual(run.paid_total, calls)
                self.assertLessEqual(calls, cap)
                fetch, detail = run.paid_by_step["fetch"]["aws"], run.paid_by_step["detail"]["aws"]
                self.assertLessEqual(fetch + detail, cap)
                # detail was given only what fetch left of the run's cap
                self.assertEqual(run.step_cap["detail"], [cap - fetch])
                self.assertEqual(chain.month_requests("2026-12", "aws"), calls)

    def test_the_month_ceiling_shrinks_the_cap_and_then_stops_the_step(self):
        self.chain.charge("2026-12", "aws", 149)  # $1.49 of the $1.50 month
        run = self.go(canned=[EMPTY])
        self.assertEqual(run.step_cap["fetch"], [1])
        # the one request left is detail's reserve (oc_aws.fetch_cap keeps at least 1): fetch spends nothing and stops
        self.assertEqual(run.paid_by_step.get("fetch", {}).get("aws", 0), 0)
        self.assertEqual((run.state_of("fetch"), run.class_of("fetch")), ("failed", "crash"))
        self.assertEqual(self.chain.month_requests("2026-12", "aws"), 149 + run.paid_total)

        chain = chainrun.Chain(os.path.join(self.tmp, "full"))
        chain.charge("2026-12", "aws", 150)
        run = chain.run(today=DAY1, scenario=SPIKE, canned=[EMPTY])
        self.assertEqual((run.state_of("fetch"), run.class_of("fetch")), ("failed", "budget_hit"))
        self.assertEqual(run.ce_calls(), [])  # the step never started
        self.assertEqual(run.state_of("candidates"), "not_run")

    def test_a_failed_fetch_is_charged_what_it_attempted(self):
        with open(os.path.join(chainrun.SCENARIOS, SPIKE + ".json")) as f:
            sc = json.load(f)
        sc["ce_error"] = {"from_call": 1, "stderr": "An error occurred (AccessDenied)", "code": 254}
        run = self.go(scenario=sc, canned=[EMPTY])
        self.assertEqual(run.class_of("fetch"), "crash")
        self.assertEqual(run.exit["fetch"], 2)
        # fetch writes its true count in a finally, so this is a count that WAS readable: what it attempted is charged.
        # (The whole-cap charge for an unreadable count is pinned in HarnessTests.test_a_failed_step_with_no_readable_count...)
        self.assertEqual(run.paid_by_step["fetch"]["aws"], len(run.ce_calls()))
        self.assertEqual(run.state_of("candidates"), "not_run")
        self.assertEqual(self.sql("select count(*) from cost_daily"), [(0,)])  # a failed step commits nothing


class ProbeApp:
    """A one-step app of its own that writes what it sees of its folder, to test the harness against the engine's
    layout rules."""

    def __init__(self, tmp, steps=None, scripts=None, paid=False):
        self.dir = tempfile.mkdtemp(prefix="app-", dir=tmp)
        os.makedirs(os.path.join(self.dir, "scripts"))
        steps = steps or textwrap.dedent("""\
            steps:
              - id: probe
                kind: code
                command: [python3, -B, scripts/probe.py]
                sources: none
                state: write
                files: [seen.json]
            """)
        with open(os.path.join(self.dir, "app.yaml"), "w") as f:
            f.write("app: probe\nversion: 1.0.0\n" + (PAID_SOURCES if paid else "") + steps)
        scripts = scripts or {"migrate.py": MIGRATE, "probe.py": PROBE}
        for name, text in scripts.items():
            with open(os.path.join(self.dir, "scripts", name), "w") as f:
                f.write(text)


PAID_SOURCES = textwrap.dedent("""\
    sources:
      aws:
        label: AWS
        paid_api:
          name: Cost Explorer API
          usd_per_request: 0.01
          per_run_requests: 25
          per_month_usd: 1.50
          backfill_requests: 60
    """)

MIGRATE = """
import json, os
with open("out/output.json", "w") as f:
    json.dump({"saw": os.path.isdir("in/_feedback")}, f)
"""

PROBE = """
import json, os
migrate = {}
with open("in/_feedback/feedback.json") as f:
    fb = json.load(f)
with open("out/seen.json", "w") as f:
    json.dump({"feedback": fb}, f)
with open("out/output.json", "w") as f:
    json.dump({}, f)
"""


class HarnessTests(unittest.TestCase):
    """chainrun against a tiny app: the engine rules the 1cost chain relies on, one at a time."""

    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="1cost-chain-")
        self.addCleanup(shutil.rmtree, self.tmp, True)

    def make(self, steps, scripts, paid=False):
        app = ProbeApp(self.tmp, steps, scripts, paid=paid)
        return chainrun.Chain(os.path.join(tempfile.mkdtemp(dir=self.tmp), "w"), app_dir=app.dir)

    def test_the_folder_is_shaped_like_the_boxs(self):
        steps = textwrap.dedent("""\
            steps:
              - id: one
                kind: code
                command: [python3, -B, scripts/one.py]
                sources: none
                state: write
                files: [extra.txt]
              - id: two
                kind: code
                command: [python3, -B, scripts/two.py]
                inputs: [one]
                sources: none
                state: read
            """)
        one = textwrap.dedent("""\
            import os
            os.makedirs("out", exist_ok=True)
            open("out/output.json", "w").write('{"n": 3}')
            open("out/extra.txt", "w").write("hello")
            open("out/stray.txt", "w").write("not declared")
            open("state/state.db", "ab").write(b"")
            """)
        two = textwrap.dedent("""\
            import json, os
            seen = {"in": sorted(os.listdir("in")), "one": sorted(os.listdir("in/one")),
                    "app": sorted(os.listdir("app")), "cwd_has_state": os.path.isfile("state/state.db"),
                    "env": sorted(k for k in os.environ if k.startswith("APP_"))}
            try:
                open("app/scripts/hack.py", "w")
                seen["app_writable"] = True
            except OSError:
                seen["app_writable"] = False
            try:
                open("in/one/output.json", "w")
                seen["in_writable"] = True
            except OSError:
                seen["in_writable"] = False
            json.dump(seen, open("out/output.json", "w"))
            """)
        migrate = "open('out/output.json', 'w').write('{}')\n"
        chain = self.make(steps, {"one.py": one, "two.py": two, "migrate.py": migrate})
        run = chain.run(today=D(2026, 12, 21))
        seen = run.kept_json("two")
        self.assertEqual(seen["in"], ["_feedback", "one"])
        self.assertEqual(seen["one"], ["extra.txt", "output.json"])  # the declared file and output.json, not stray.txt
        self.assertEqual(seen["app"], ["app.yaml", "scripts"])
        self.assertTrue(seen["cwd_has_state"])
        self.assertEqual(seen["env"], ["APP_RUN_ID"])
        self.assertFalse(seen["app_writable"])
        self.assertFalse(seen["in_writable"])
        self.assertIsNone(run.kept("one", "stray.txt"))

    def test_state_is_committed_only_by_a_successful_write_step(self):
        steps = textwrap.dedent("""\
            steps:
              - id: bad
                kind: code
                command: [python3, -B, scripts/bad.py]
                sources: none
                state: write
              - id: nofile
                kind: code
                command: [python3, -B, scripts/nofile.py]
                sources: none
                state: write
                files: [report.md]
              - id: good
                kind: code
                command: [python3, -B, scripts/good.py]
                sources: none
                state: write
            """)
        write = "import sqlite3, sys\nc = sqlite3.connect('state/state.db')\nc.execute('create table if not exists t(x)')\nc.execute('insert into t values (%d)')\nc.commit()\n"
        scripts = {"bad.py": write % 1 + "sys.exit(1)\n", "nofile.py": write % 2, "good.py": write % 3,
                   "migrate.py": "pass\n"}
        chain = self.make(steps, scripts)
        run = chain.run(today=D(2026, 12, 21))
        self.assertEqual((run.class_of("bad"), run.class_of("nofile"), run.class_of("good")), ("crash", "missing_file", "ok"))
        conn = sqlite3.connect(chain.state_path)
        self.assertEqual(conn.execute("select x from t").fetchall(), [(3,)])
        conn.close()

    def test_a_failed_step_keeps_only_its_output_and_its_dependants_do_not_run(self):
        steps = textwrap.dedent("""\
            steps:
              - id: a
                kind: code
                command: [python3, -B, scripts/a.py]
                sources: none
                state: none
                files: [a.txt]
              - id: b
                kind: code
                command: [python3, -B, scripts/b.py]
                inputs: [a]
                sources: none
                state: none
            """)
        a = "open('out/output.json', 'w').write('{\"why\": 1}')\nopen('out/a.txt', 'w').write('x')\nraise SystemExit(3)\n"
        chain = self.make(steps, {"a.py": a, "b.py": "pass\n", "migrate.py": "pass\n"})
        run = chain.run(today=D(2026, 12, 21))
        self.assertEqual((run.state_of("a"), run.class_of("a")), ("failed", "crash"))
        self.assertEqual(run.kept("a"), '{"why": 1}')
        self.assertIsNone(run.kept("a", "a.txt"))
        self.assertEqual(run.state_of("b"), "not_run")

    def test_when_reads_the_kept_output_and_a_bad_field_breaks_the_contract(self):
        steps = textwrap.dedent("""\
            steps:
              - id: a
                kind: code
                command: [python3, -B, scripts/a.py]
                sources: none
                state: none
              - id: b
                kind: code
                command: [python3, -B, scripts/b.py]
                inputs: [a]
                when: "a.count > 0"
                sources: none
                state: none
              - id: c
                kind: code
                command: [python3, -B, scripts/b.py]
                inputs: [b]
                sources: none
                state: none
            """)
        for output, b_state, c_state in (('{"count": 2}', "succeeded", "succeeded"), ('{"count": 0}', "skipped", "succeeded"),
                                         ('{"count": "two"}', "failed", "not_run"), ('{}', "failed", "not_run")):
            with self.subTest(output=output):
                a = "open('out/output.json', 'w').write(%r)\n" % output
                b = "open('out/output.json', 'w').write('{}')\n"
                chain = chainrun.Chain(tempfile.mkdtemp(dir=self.tmp), app_dir=ProbeApp(self.tmp, steps, {"a.py": a, "b.py": b, "migrate.py": "pass\n"}).dir)
                run = chain.run(today=D(2026, 12, 21))
                self.assertEqual((run.state_of("b"), run.state_of("c")), (b_state, c_state))

    def test_the_migration_runs_once_per_app_version(self):
        steps = "steps:\n  - id: a\n    kind: code\n    command: [python3, -B, scripts/a.py]\n    sources: none\n    state: none\n"
        scripts = {"a.py": "pass\n", "migrate.py": "import os\nopen('state/state.db', 'a').close()\nopen('out/output.json', 'w').write('{}')\nopen('/dev/null')\n"}
        chain = self.make(steps, scripts)
        first = chain.run(today=D(2026, 12, 21))
        second = chain.run(today=D(2026, 12, 22))
        self.assertEqual(first.class_of("migrate"), "ok")
        self.assertNotIn("migrate", second.ends)

    def test_a_failed_migration_runs_nothing_else(self):
        steps = "steps:\n  - id: a\n    kind: code\n    command: [python3, -B, scripts/a.py]\n    sources: none\n    state: none\n"
        chain = self.make(steps, {"a.py": "pass\n", "migrate.py": "raise SystemExit(1)\n"})
        run = chain.run(today=D(2026, 12, 21))
        self.assertEqual(run.class_of("migrate"), "crash")
        self.assertEqual(run.state_of("a"), "not_run")

    # ---- the four engine rules the 1cost chain relies on, one test each (each was a surviving mutation) ----

    PAID_ONE = textwrap.dedent("""\
        steps:
          - id: spend
            kind: code
            command: [python3, -B, scripts/spend.py]
            sources: aws
            state: none
          - id: after
            kind: code
            command: [python3, -B, scripts/after.py]
            inputs: [spend]
            sources: none
            state: none
        """)

    def spend(self, script, cap, **kw):
        chain = self.make(self.PAID_ONE, {"spend.py": script, "after.py": "pass\n", "migrate.py": "pass\n"}, paid=True)
        return chain, chain.run(today=D(2026, 12, 21), paid_cap=cap, **kw)

    def test_a_step_that_reports_more_than_its_cap_is_budget_hit(self):
        """codestep.go settlePaid: a count above the cap is budget_hit (and is still charged, as reported)."""
        script = "import json\njson.dump({'paid': {'aws': 8}}, open('out/output.json', 'w'))\n"
        chain, run = self.spend(script, 5)
        self.assertEqual((run.state_of("spend"), run.class_of("spend")), ("failed", "budget_hit"))
        self.assertIn("over its cap of 5", run.ends["spend"].reason)
        self.assertEqual(run.state_of("after"), "not_run")
        self.assertEqual(run.paid, {"aws": 8})
        # at the cap exactly is fine
        script = "import json\njson.dump({'paid': {'aws': 5}}, open('out/output.json', 'w'))\n"
        _chain, run = self.spend(script, 5)
        self.assertEqual(run.class_of("spend"), "ok")

    def test_a_failed_step_with_no_readable_count_is_charged_its_whole_cap(self):
        """codestep.go settlePaid + readPaid: a step that ended not ok and left no readable count is charged the
        cap it started with (it may have spent all of it); a success with an unreadable count fails closed too."""
        cases = {
            "exit 1, no output.json": ("raise SystemExit(1)\n", "crash"),
            "exit 1, output.json without paid": ("import json\njson.dump({}, open('out/output.json', 'w'))\nraise SystemExit(1)\n", "crash"),
            "exit 1, count is text": ("import json\njson.dump({'paid': {'aws': 'three'}}, open('out/output.json', 'w'))\nraise SystemExit(1)\n", "crash"),
            "exit 0, count is negative": ("import json\njson.dump({'paid': {'aws': -1}}, open('out/output.json', 'w'))\n", "crash"),
            "exit 0, paid is not an object": ("import json\njson.dump({'paid': 3}, open('out/output.json', 'w'))\n", "crash"),
            "exit 0, output.json over 1 MiB": ("import json\njson.dump({'paid': {'aws': 1}, 'pad': 'x' * (1 << 20)}, open('out/output.json', 'w'))\n", "crash"),
        }
        for name, (script, cls) in cases.items():
            with self.subTest(name):
                chain, run = self.spend(script, 7)
                self.assertEqual(run.class_of("spend"), cls)
                self.assertEqual(run.paid_by_step["spend"], {"aws": 7})
                self.assertEqual(chain.month_requests("2026-12", "aws"), 7)
        # the counterpart: a failed step that DID report its count is charged that count, not the cap
        script = "import json\njson.dump({'paid': {'aws': 2}}, open('out/output.json', 'w'))\nraise SystemExit(1)\n"
        _chain, run = self.spend(script, 7)
        self.assertEqual(run.paid_by_step["spend"], {"aws": 2})
        # and a success that reports nothing is charged nothing
        _chain, run = self.spend("pass\n", 7)
        self.assertEqual((run.class_of("spend"), run.paid), ("ok", {}))

    def test_a_state_read_step_never_commits_state(self):
        """verify and analyze are `state: read` steps in the real chain: they get a copy of the state and what they write
        to it is thrown away."""
        steps = textwrap.dedent("""\
            steps:
              - id: writer
                kind: code
                command: [python3, -B, scripts/w.py]
                sources: none
                state: write
              - id: reader
                kind: code
                command: [python3, -B, scripts/r.py]
                inputs: [writer]
                sources: none
                state: read
            """)
        write = "import sqlite3\nc = sqlite3.connect('state/state.db')\nc.execute('create table if not exists t(x)')\nc.execute('insert into t values (%d)')\nc.commit()\n"
        chain = self.make(steps, {"w.py": write % 1, "r.py": write % 2, "migrate.py": "pass\n"})
        run = chain.run(today=D(2026, 12, 21))
        self.assertEqual((run.class_of("writer"), run.class_of("reader")), ("ok", "ok"))
        conn = sqlite3.connect(chain.state_path)
        self.assertEqual(conn.execute("select x from t").fetchall(), [(1,)])
        conn.close()

    def test_a_dependant_does_not_see_an_input_that_has_no_output(self):
        """runner.go step: inputs are filtered to the steps that have output. A skipped step left no folder; an agent
        step whose answer the checker refused (check_failed) left a folder with only a<N>/ in it, and must not show up
        in in/."""
        steps = textwrap.dedent("""\
            steps:
              - id: a
                kind: code
                command: [python3, -B, scripts/a.py]
                sources: none
                state: none
              - id: b
                kind: code
                command: [python3, -B, scripts/b.py]
                inputs: [a]
                when: "a.count > 0"
                sources: none
                state: none
              - id: ag
                kind: agent
                inputs: [a]
                sources: none
                state: read
                prompt: prompts/p.md
                output_schema: schemas/s.json
              - id: v
                kind: code
                command: [python3, -B, scripts/v.py]
                inputs: [ag]
                sources: none
                state: read
                retry_agent:
                  step: ag
                  max: 1
              - id: d
                kind: code
                command: [python3, -B, scripts/d.py]
                inputs: [a, b, ag, v]
                sources: none
                state: none
            """)
        scripts = {"a.py": "import json\njson.dump({'count': 0}, open('out/output.json', 'w'))\n", "b.py": "pass\n", "migrate.py": "pass\n",
                   "v.py": "import json\nx = json.load(open('in/ag/output.json'))['x']\n"
                           "json.dump({'check': 'pass' if x == 'good' else 'fail', 'message': ''}, open('out/output.json', 'w'))\n",
                   "d.py": "import json, os\njson.dump({'in': sorted(os.listdir('in'))}, open('out/output.json', 'w'))\n"}
        app = ProbeApp(self.tmp, steps, scripts)
        os.makedirs(os.path.join(app.dir, "schemas"))
        with open(os.path.join(app.dir, "schemas", "s.json"), "w") as f:
            json.dump({"type": "object", "required": ["x"], "properties": {"x": {"type": "string"}}}, f)
        chain = chainrun.Chain(os.path.join(self.tmp, "w"), app_dir=app.dir)
        run = chain.run(today=D(2026, 12, 21), canned=[{"x": "bad"}])
        self.assertEqual(run.state_of("b"), "skipped")
        self.assertEqual((run.state_of("ag"), run.class_of("ag")), ("failed", "check_failed"))
        self.assertTrue(os.path.isdir(run.kept_path("ag", "a1")), "the refused answer is set aside, so the folder exists")
        self.assertEqual(run.class_of("d"), "ok")
        self.assertEqual(run.kept_json("d")["in"], ["_feedback", "a", "v"])  # no b (skipped), no ag (refused)
        # and an answer that passed IS handed on
        chain2 = chainrun.Chain(os.path.join(self.tmp, "w2"), app_dir=app.dir)
        run2 = chain2.run(today=D(2026, 12, 21), canned=[{"x": "good"}])
        self.assertEqual(run2.kept_json("d")["in"], ["_feedback", "a", "ag", "v"])

    def test_the_agent_schema_check_knows_the_keywords_the_real_schema_uses(self):
        with open(os.path.join(helpers.APP_DIR, "schemas", "analyze.json")) as f:
            schema = json.load(f)
        self.assertIsNone(chainrun.check_schema(EMPTY, schema))
        self.assertIn("no data_gaps", chainrun.check_schema({"findings": []}, schema))
        f = finding({"key": "k", "observed": 1, "baseline": 1, "delta": 1}, period_end="2026-12-19")
        self.assertIsNone(chainrun.check_schema({"findings": [f], "data_gaps": []}, schema))
        for bad in ({"priority": "urgent"}, {"period_end": "19 Dec"}, {"est": -1}, {"observed": True}, {"extra": 1},
                    {"reason": "x" * 501}):
            self.assertIsNotNone(chainrun.check_schema({"findings": [dict(f, **bad)], "data_gaps": []}, schema), bad)


class LiveModeTests(unittest.TestCase):
    """--live with the fake aws on PATH: only argument handling and wiring, nothing real is called."""

    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="1cost-live-", dir="/tmp")
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.bin = os.path.join(self.tmp, "bin")
        os.makedirs(self.bin)
        os.symlink(chainrun.FAKE_AWS, os.path.join(self.bin, "aws"))
        self.log = os.path.join(self.tmp, "aws.log")
        self.scenario = os.path.join(self.tmp, "scenario.json")
        shutil.copyfile(os.path.join(chainrun.SCENARIOS, "quiet.json"), self.scenario)
        self.work = os.path.join(self.tmp, "work")
        self.empty = os.path.join(self.tmp, "empty")
        os.makedirs(self.empty)

    def run_cli(self, *args, profile="chain-test", path=True, work=None, env=None, cwd=None):
        extra, env = env, {k: v for k, v in os.environ.items() if not k.startswith(("AWS_", "ONECOST_", "FAKE_AWS_"))}
        # path=False: a PATH with no aws at all (never the box's real one)
        env["PATH"] = self.bin + os.pathsep + env.get("PATH", "") if path else self.empty
        if profile:
            env["AWS_PROFILE"] = profile
        env.update({"FAKE_AWS_SCENARIO": self.scenario, "FAKE_AWS_LOG": self.log})
        env.update(extra or {})
        argv = [sys.executable, "-B", os.path.join(helpers.HERE, "chainrun.py"), "--live", "--work", work or self.work, *args]
        return subprocess.run(argv, env=env, capture_output=True, text=True, cwd=cwd)

    def calls(self):
        if not os.path.exists(self.log):
            return []
        with open(self.log) as f:
            return [json.loads(line) for line in f]

    def test_it_runs_only_the_named_steps_and_prints_the_paid_count_per_step(self):
        p = self.run_cli("--steps", "fetch,candidates,detail", "--paid-cap", "15")
        self.assertEqual(p.returncode, 0, p.stderr + p.stdout)
        self.assertIn("aws = %s" % os.path.join(self.bin, "aws"), p.stdout)
        self.assertIn("profile = chain-test", p.stdout)
        # fetch's own budget is the cap less a reserve for detail: 15 - 3
        self.assertRegex(p.stdout, r"step fetch: succeeded ok, paid aws=12 \(step cap 15\)")
        self.assertRegex(p.stdout, r"step candidates: succeeded ok")
        self.assertRegex(p.stdout, r"step detail: skipped")
        self.assertIn("paid this run: aws=12", p.stdout)
        for step in ("analyze", "verify", "report"):
            self.assertNotIn("step " + step, p.stdout)
        ce = [c for c in self.calls() if c[0] == "ce"]
        self.assertEqual(len(ce), 12)
        run_dirs = os.listdir(os.path.join(self.work, "instance", "runs"))
        self.assertEqual(len(run_dirs), 1)
        self.assertEqual(sorted(os.listdir(os.path.join(self.work, "instance", "runs", run_dirs[0]))),
                         ["candidates", "fetch", "migrate"])

    def test_a_second_run_in_the_same_folder_uses_the_normal_cap(self):
        self.run_cli("--steps", "fetch", "--paid-cap", "30")
        p = self.run_cli("--steps", "fetch", "--paid-cap", "15")
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertRegex(p.stdout, r"paid aws=\d+ \(step cap 15\)")

    def test_it_refuses_a_work_folder_outside_tmp(self):
        # Every path here is outside /tmp wherever the checkout lives, and none is under the checkout: a folder under
        # the repo is inside /tmp when the repo is (then the live run would start), and a refusal must not leave one.
        base = next((d for d in (os.path.expanduser("~"), "/var/tmp")
                     if os.access(d, os.W_OK) and not (os.path.realpath(d) + os.sep).startswith(os.path.realpath("/tmp") + os.sep)), None)
        if base is None:
            self.skipTest("no writable folder outside /tmp")
        inside = tempfile.mkdtemp(prefix="1cost-live-out-", dir=base)
        self.addCleanup(shutil.rmtree, inside, True)
        link = os.path.join(self.tmp, "link")
        os.symlink(inside, link)
        missing = "/nonexistent-1cost-live-work"
        self.assertFalse(os.path.lexists(missing))
        for bad in (os.path.join(inside, "w"), "/tmp", "/tmpx/w", "/tmp/../var/tmp/1cost-x",
                    os.path.join(link, "w"), missing):
            with self.subTest(work=bad):
                p = self.run_cli("--steps", "fetch", "--paid-cap", "5", work=bad)
                self.assertEqual(p.returncode, 2, p.stdout)
                self.assertIn("under /tmp", p.stderr)
                self.assertEqual(self.calls(), [])
        # A relative folder counts from the folder the command runs in: run it from outside /tmp.
        p = self.run_cli("--steps", "fetch", "--paid-cap", "5", work="relative-work", cwd=inside)
        self.assertEqual(p.returncode, 2, p.stdout)
        self.assertIn("under /tmp", p.stderr)
        self.assertEqual(self.calls(), [])
        self.assertEqual(os.listdir(inside), [])
        self.assertFalse(os.path.lexists(missing))
        self.assertFalse(os.path.lexists(os.path.join(os.getcwd(), "relative-work")))

    def test_it_refuses_what_could_spend_by_accident(self):
        cases = [
            (("--paid-cap", "15"), {}, "--steps"),                                           # no steps named
            (("--steps", "fetch"), {}, "--paid-cap"),                                        # no cap
            (("--steps", "fetch", "--paid-cap", "0"), {}, "--paid-cap"),
            (("--steps", "fetch", "--paid-cap", "31"), {}, "--paid-cap"),                    # above Task 13's stop of 30
            (("--steps", "fetch,analyze", "--paid-cap", "15"), {}, "agent step"),            # never the agent
            (("--steps", "nope", "--paid-cap", "15"), {}, "no step 'nope'"),
            (("--steps", "fetch", "--paid-cap", "15"), {"profile": ""}, "AWS_PROFILE"),      # no default credentials
            (("--steps", "fetch", "--paid-cap", "15"), {"path": False}, "needs an `aws` on PATH"),
            (("--steps", "fetch", "--paid-cap", "15", "--scenario", "quiet"), {}, "--scenario"),
            (("--steps", "fetch", "--paid-cap", "15"), {"env": {"AWS_ACCESS_KEY_ID": "AKIAEXAMPLE"}}, "AWS_ACCESS_KEY_ID"),
            (("--steps", "fetch", "--paid-cap", "15"), {"env": {"AWS_SESSION_TOKEN": "x"}}, "AWS_SESSION_TOKEN"),
        ]
        for args, kw, word in cases:
            with self.subTest(args=args, kw=kw):
                p = self.run_cli(*args, **kw)
                self.assertEqual(p.returncode, 2, p.stdout)
                self.assertIn(word, p.stderr)
                self.assertEqual(self.calls(), [])

    def test_it_refuses_a_work_folder_that_is_not_yours_alone(self):
        shared = os.path.join(self.tmp, "shared")
        os.makedirs(shared)
        os.chmod(shared, 0o777)
        p = self.run_cli("--steps", "fetch", "--paid-cap", "5", work=shared)
        self.assertEqual(p.returncode, 2, p.stdout)
        self.assertIn("not writable by others", p.stderr)
        self.assertEqual(self.calls(), [])

    def test_a_failed_step_prints_no_account_id_and_no_arn(self):
        """An AccessDenied message names the caller's ARN, which holds the real account id: it must not reach the
        output a person pastes into a ledger."""
        with open(self.scenario) as f:
            sc = json.load(f)
        arn = "arn:aws:iam::%s:user/example" % ACCOUNT
        sc["ce_error"] = {"from_call": 1, "code": 254, "stderr": (
            "An error occurred (AccessDeniedException) when calling the GetCostAndUsage operation: User: %s is not "
            "authorized to perform: ce:GetCostAndUsage; account %s, assumed arn:aws:sts::%s:assumed-role/x/y" % (arn, ACCOUNT, ACCOUNT))}
        with open(self.scenario, "w") as f:
            json.dump(sc, f)
        p = self.run_cli("--steps", "fetch", "--paid-cap", "5")
        self.assertEqual(p.returncode, 1, p.stdout + p.stderr)
        self.assertIn("step fetch: failed crash", p.stdout)
        self.assertIn("stderr: ", p.stdout)  # the tail is printed (this is not a vacuous pass) ...
        self.assertIn("AccessDeniedException", p.stdout)
        for text in (p.stdout, p.stderr):  # ... without the id or the ARN
            self.assertNotIn(ACCOUNT, text)
            self.assertNotIn("arn:aws", text)
        self.assertIn("<arn>", p.stdout)

    def test_two_live_passes_on_one_folder_work_under_umask_002(self):
        """The host runs umask 002: the first pass must not leave a folder its own second pass refuses."""
        work = os.path.join(self.tmp, "w002")
        old = os.umask(0o002)
        try:
            first = self.run_cli("--steps", "fetch", "--paid-cap", "15", work=work)
            second = self.run_cli("--steps", "fetch", "--paid-cap", "15", work=work)
        finally:
            os.umask(old)
        self.assertEqual(first.returncode, 0, first.stderr + first.stdout)
        self.assertEqual(second.returncode, 0, second.stderr + second.stdout)
        for dirpath, dirs, _files in os.walk(work):
            for d in [""] + dirs:
                self.assertEqual(os.stat(os.path.join(dirpath, d)).st_mode & 0o777, 0o700, os.path.join(dirpath, d))
        # a folder that is not yours alone is still refused (see the 0777 test): this only stops the harness doing it to itself

    def test_the_stderr_tail_is_redacted_before_it_is_cut(self):
        """An id that starts before the 400-character window must not leave a fragment of digits in it."""
        text = ACCOUNT + "y" * 395  # the window starts inside the id
        self.assertRegex(text[-400:], r"[0-9]{5}")  # cutting first would keep "89012"
        self.assertNotRegex(chainrun.printable_tail(text), r"[0-9]{2,}")
        self.assertEqual(len(chainrun.printable_tail("z" * 1000)), 400)

    def test_redact_replaces_arns_and_long_digit_runs(self):
        for text in ("User: arn:aws:iam::123456789012:user/example is", "arn:aws-cn:sts::123456789012:assumed-role/a/b,", "id 123456789012.",
                     "id 1234567890123456", "x123456789012y"):
            out = chainrun.redact(text)
            self.assertNotRegex(out, r"[0-9]{12}")
            self.assertNotIn("arn:aws", out)
        self.assertEqual(chainrun.redact("exit 2 after 11 requests, 20261219"), "exit 2 after 11 requests, 20261219")

    def test_the_live_output_names_the_work_folders_own_ledger(self):
        p = self.run_cli("--steps", "fetch", "--paid-cap", "15")
        self.assertRegex(p.stdout, r"this work folder's ledger: aws=12 requests in \d{4}-\d{2}")

    def test_the_real_aws_is_only_ever_the_one_on_path(self):
        """No live test may reach a real aws: the fake is first on PATH, and the app is told to use exactly it."""
        p = self.run_cli("--steps", "fetch", "--paid-cap", "5")
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertTrue(self.calls())
        self.assertTrue(all(c[0] in ("ce", "sts", "cloudtrail") for c in self.calls()))


class FixtureHygieneTests(unittest.TestCase):
    def test_scenarios_name_only_the_documentation_account(self):
        for name in os.listdir(chainrun.SCENARIOS):
            with open(os.path.join(chainrun.SCENARIOS, name)) as f:
                text = f.read()
            ids = set(re.findall(r"(?<![0-9])[0-9]{12}(?![0-9])", text))
            self.assertLessEqual(ids, {ACCOUNT}, name)

    def test_the_chain_leaves_no_bytecode_in_the_app(self):
        with tempfile.TemporaryDirectory(prefix="1cost-chain-") as tmp:
            chainrun.Chain(os.path.join(tmp, "w")).run(today=DAY1, scenario="quiet", canned=[EMPTY])
        for dirpath, dirs, _files in os.walk(helpers.APP_DIR):
            self.assertNotIn("__pycache__", dirs, dirpath)


if __name__ == "__main__":
    unittest.main()
