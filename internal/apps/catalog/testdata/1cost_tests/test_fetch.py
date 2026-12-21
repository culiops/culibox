import contextlib
import datetime
import json
import os
import subprocess
import sys
import unittest
from unittest import mock

import helpers
import oc_aws
import oc_db
import oc_paid

D = datetime.timedelta
TODAY = datetime.date(2026, 12, 21)
CT = TODAY - D(days=2)  # complete_through
FAKE = os.path.join(helpers.HERE, "fake_aws.py")
SCENARIOS = os.path.join(helpers.HERE, "scenarios")
FETCH_PY = os.path.join(helpers.SCRIPTS_DIR, "fetch.py")
BIG = 200  # a cap that never binds


class Base(unittest.TestCase):
    """A step-shaped work folder, the fake aws, and a scenario file the test may rewrite."""

    def setUp(self):
        stack = contextlib.ExitStack()
        self.addCleanup(stack.close)
        self.root = stack.enter_context(helpers.workdir())
        self.log = os.path.join(self.root, "aws.log")
        env = {"ONECOST_AWS_CLI": FAKE, "FAKE_AWS_SCENARIO": os.path.join(self.root, "scenario.json"),
               "FAKE_AWS_LOG": self.log, "ONECOST_TODAY": TODAY.isoformat()}
        stack.enter_context(mock.patch.dict(os.environ, env))
        stack.enter_context(mock.patch.object(oc_paid, "AWS_CLI", FAKE))
        self.scenario("quiet")
        self.conn = oc_db.connect(os.path.join("state", "state.db"))
        oc_db.migrate(self.conn)
        self.addCleanup(self.conn.close)

    def scenario(self, name, **over):
        with open(os.path.join(SCENARIOS, name + ".json")) as f:
            sc = json.load(f)
        sc.update(over)
        with open(os.environ["FAKE_AWS_SCENARIO"], "w") as f:
            json.dump(sc, f)

    def fetch(self, cap=BIG, today=TODAY, budget=None):
        self.counter = oc_paid.PaidCounter(cap)
        return oc_aws.fetch(self.conn, self.counter, today, budget)

    def calls(self, op=None):
        if not os.path.exists(self.log):
            return []
        with open(self.log) as f:
            argvs = [json.loads(line) for line in f]
        return [a for a in argvs if op is None or a[1] == op]

    def ce(self):
        """(query, start, end) of every get-cost-and-usage call, in order (a page counts again)."""
        out = []
        for a in self.calls("get-cost-and-usage"):
            period = dict(p.split("=") for p in a[a.index("--time-period") + 1].split(","))
            out.append(("usage" if "Type=DIMENSION,Key=REGION" in a else "other", period["Start"], period["End"]))
        return out

    def q(self, sql, *args):
        return self.conn.execute(sql, args).fetchall()

    def run_script(self, cap, budget=None):
        env = dict(os.environ)
        env.pop("APP_PAID_AWS_PER_RUN", None)
        if cap is not None:
            env["APP_PAID_AWS_PER_RUN"] = str(cap)
        if budget is not None:
            env["APP_PARAM_BUDGET_MONTH"] = str(budget)
        proc = subprocess.run([sys.executable, "-B", FETCH_PY], env=env, capture_output=True, text=True, cwd=self.root)
        path = os.path.join(self.root, "out", "output.json")
        out = None
        if os.path.exists(path):
            with open(path) as f:
                out = json.load(f)
        return proc, out


class PlanTests(unittest.TestCase):
    """The window planning is pure: no CLI, no database."""

    def days(self, a, b):
        return {a + D(days=i) for i in range((b - a).days + 1)}

    def all_missing(self):
        return {q: self.days(CT - D(days=395), CT) for q in oc_aws.QUERIES}

    def test_a_first_run_plans_the_recent_gap_then_older_chunks_newest_first(self):
        recent, older = oc_aws.plan(self.all_missing(), CT)
        self.assertEqual(recent, [("usage", CT - D(days=34), CT), ("other", CT - D(days=34), CT)])
        self.assertTrue(older)
        ends = [e for _q, _s, e in older]
        self.assertEqual(ends, sorted(ends, reverse=True))
        for q, s, e in older:
            self.assertLessEqual((e - s).days + 1, 31)
        # usage comes before other for the same chunk
        self.assertEqual([q for q, _s, _e in older[:2]], ["usage", "other"])
        for q in oc_aws.QUERIES:
            covered = set()
            for qq, s, e in recent + older:
                if qq == q:
                    covered |= self.days(s, e)
            self.assertEqual(covered, self.all_missing()[q])

    def test_a_quiet_week_plans_only_the_last_five_days(self):
        missing = oc_aws.missing_days({q: self.days(CT - D(days=395), CT) for q in oc_aws.QUERIES}, CT)
        recent, older = oc_aws.plan(missing, CT)
        self.assertEqual(recent, [("usage", CT - D(days=4), CT), ("other", CT - D(days=4), CT)])
        self.assertEqual(older, [])

    def test_new_days_join_the_restatement_window_in_one_gap(self):
        fetched = {q: self.days(CT - D(days=395), CT - D(days=7)) for q in oc_aws.QUERIES}
        recent, older = oc_aws.plan(oc_aws.missing_days(fetched, CT), CT)
        self.assertEqual(recent[0], ("usage", CT - D(days=6), CT))
        self.assertEqual(older, [])

    def test_an_older_hole_is_backfill_not_the_recent_gap(self):
        fetched = {q: self.days(CT - D(days=395), CT) - self.days(CT - D(days=20), CT - D(days=10)) for q in oc_aws.QUERIES}
        recent, older = oc_aws.plan(oc_aws.missing_days(fetched, CT), CT)
        self.assertEqual(recent[0], ("usage", CT - D(days=4), CT))
        self.assertEqual(older, [("usage", CT - D(days=20), CT - D(days=10)), ("other", CT - D(days=20), CT - D(days=10))])

    def test_the_window_never_reaches_past_395_days_back(self):
        missing = oc_aws.missing_days({}, CT)
        for q in oc_aws.QUERIES:
            self.assertEqual(min(missing[q]), CT - D(days=395))
            self.assertEqual(len(missing[q]), 396)

    def test_fetch_cap_keeps_a_reserve_for_detail(self):
        self.assertEqual([oc_aws.fetch_cap(c) for c in (0, 1, 3, 4, 8, 20, 25, 100)], [0, 1, 3, 3, 6, 15, 20, 95])


class FetchTests(Base):
    def test_first_run_backfills_newest_first_within_cap(self):
        block = self.fetch(cap=8)
        self.assertEqual(self.counter.used, 8)
        ce = self.ce()
        # recent gap first (usage, other), then anomalies, then older chunks newest first
        self.assertEqual(ce[:2], [("usage", "2026-11-15", "2026-12-20"), ("other", "2026-11-15", "2026-12-20")])
        self.assertEqual([c[0] for c in ce[2:]], ["usage", "other", "usage", "other", "usage"])
        starts = [c[1] for c in ce[2:]]
        self.assertEqual(starts[0], starts[1])
        self.assertEqual(starts[2], starts[3])
        self.assertGreater(starts[0], starts[2])
        self.assertGreater(starts[2], starts[4])
        self.assertEqual(len(self.calls("get-anomalies")), 1)
        usage_days = [r[0] for r in self.q("select date from fetched_days where query = 'usage' order by date")]
        self.assertEqual(usage_days[-1], CT.isoformat())
        self.assertEqual(len(usage_days), 35 + 31 * 3)
        self.assertEqual(usage_days, sorted(usage_days))
        first = datetime.date.fromisoformat(usage_days[0])
        self.assertEqual((CT - first).days + 1, len(usage_days))  # one unbroken run ending at complete_through
        self.assertGreater(block["backfill_left_days"], 0)
        self.assertEqual(block["complete_through"], CT.isoformat())
        self.assertEqual(block["account"], "123456789012")
        self.assertEqual(block["currencies"], ["USD"])
        self.assertEqual(block["anomalies"], "ok")
        self.assertEqual(block["forecast"], "skipped")
        self.assertEqual(block["errors"], [])
        self.assertEqual(block["days_fetched"], 35 + 31 * 3)

    def test_the_window_start_is_clamped_to_395_days(self):
        block = self.fetch()
        self.assertEqual(min(c[1] for c in self.ce()), (CT - D(days=395)).isoformat())
        self.assertEqual(max(c[2] for c in self.ce()), (CT + D(days=1)).isoformat())
        self.assertEqual(block["backfill_left_days"], 0)
        self.assertEqual(block["days_fetched"], 396)

    def test_second_run_fetches_only_restatement_and_new_days(self):
        self.fetch()
        before = len(self.calls())
        later = TODAY + D(days=7)
        block = self.fetch(today=later)
        new = self.calls()[before:]
        ce = [a for a in new if a[1] == "get-cost-and-usage"]
        self.assertLessEqual(len(ce), 4)
        self.assertEqual(len(ce), 2)  # usage and other; the anomaly call is the third request
        self.assertEqual(len([a for a in new if a[1] == "get-anomalies"]), 1)
        self.assertEqual(self.counter.used, 3)
        self.assertEqual(block["days_fetched"], 7)
        self.assertEqual(block["backfill_left_days"], 0)
        self.assertEqual(self.ce()[-2:], [("usage", "2026-12-20", "2026-12-27"), ("other", "2026-12-20", "2026-12-27")])

    def test_restated_day_is_updated_not_duplicated(self):
        self.fetch()
        day = (CT - D(days=1)).isoformat()
        restated = [{"service": "Amazon Elastic Compute Cloud - Compute", "region": "us-east-1", "billed": 99.0, "effective": 90.0},
                    {"service": "AWS Lambda", "region": "eu-west-1", "billed": 0.5, "effective": 0.5}]
        self.scenario("quiet", day_overrides={day: {"usage": restated}})
        self.fetch()
        rows = self.q("select service, region, billed, effective from cost_daily where date = ? and record_type = '' order by service", day)
        self.assertEqual(rows, [("AWS Lambda", "eu-west-1", 0.5, 0.5),
                                ("Amazon Elastic Compute Cloud - Compute", "us-east-1", 99.0, 90.0)])  # S3 vanished with the restatement
        self.assertEqual(self.q("select count(*) from cost_daily where date = ?", day), [(3,)])  # 2 usage + 1 Tax
        total = self.q("select count(*) from cost_daily")[0][0]
        self.assertEqual(total, 396 * 4 - 1)
        self.assertEqual(self.q("select count(*) from fetched_days where date = ?", day), [(2,)])

    def test_cap_mid_pages_leaves_days_unfetched(self):
        self.scenario("many_pages")  # 20 groups a page: the 35-day usage chunk is 6 pages
        with self.assertRaises(oc_paid.BudgetStop):
            self.fetch(cap=4)
        self.assertEqual(self.counter.used, 4)
        self.assertEqual(self.q("select count(*) from fetched_days"), [(0,)])
        self.assertEqual(self.q("select count(*) from cost_daily"), [(0,)])
        self.fetch(cap=14)  # usage 6 + other 2 + anomalies 1, then 5 for one older usage chunk (5 pages)
        self.assertEqual(self.q("select count(*) from cost_daily where record_type = '' and date >= ?", (CT - D(days=34)).isoformat()), [(35 * 3,)])
        self.assertEqual(self.q("select count(*) from fetched_days where query = 'usage'"), [(35 + 31,)])
        self.fetch(cap=BIG)
        self.assertEqual(self.q("select count(*) from fetched_days"), [(396 * 2,)])
        self.assertEqual(self.q("select count(*) from cost_daily where record_type = ''"), [(396 * 3,)])
        self.assertEqual(self.q("select count(*) from cost_daily where record_type != ''"), [(396,)])

    def test_cap_mid_pages_of_an_older_chunk_is_a_normal_stop(self):
        self.scenario("many_pages")
        block = self.fetch(cap=12)  # 6 + 2 + 1, then 3 of the 5 pages of an older chunk
        self.assertEqual(self.counter.used, 12)
        self.assertEqual(self.q("select min(date) from fetched_days"), [((CT - D(days=34)).isoformat(),)])
        self.assertEqual(self.q("select count(*) from cost_daily where date < ?", (CT - D(days=34)).isoformat()), [(0,)])
        self.assertEqual(block["errors"], [])
        self.assertEqual(block["backfill_left_days"], 396 - 35)

    def test_more_pages_than_the_page_cap_is_not_stored_and_not_marked(self):
        self.scenario("many_pages", page_groups=2)
        with self.assertRaises(oc_paid.AwsError):
            self.fetch()
        self.assertEqual(self.counter.used, oc_aws.MAX_CE_PAGES)
        self.assertEqual(self.q("select count(*) from fetched_days"), [(0,)])
        self.assertEqual(self.q("select count(*) from cost_daily"), [(0,)])

    def test_a_day_the_answer_does_not_list_is_not_fetched(self):
        skipped = (CT - D(days=2)).isoformat()

        def runner(argv, **kw):
            args = argv[1:]
            if args[0] == "sts":
                body = {"Account": "123456789012"}
            elif args[1] == "get-anomalies":
                body = {"Anomalies": []}
            else:
                period = dict(p.split("=") for p in args[args.index("--time-period") + 1].split(","))
                d, end, results = datetime.date.fromisoformat(period["Start"]), datetime.date.fromisoformat(period["End"]), []
                while d < end:
                    if d.isoformat() != skipped:
                        results.append({"TimePeriod": {"Start": d.isoformat(), "End": (d + D(days=1)).isoformat()}, "Groups": []})
                    d += D(days=1)
                body = {"ResultsByTime": results}
            return subprocess.CompletedProcess(argv, 0, stdout=json.dumps(body).encode(), stderr=b"")

        counter = oc_paid.PaidCounter(3)
        block = oc_aws.fetch(self.conn, counter, TODAY, None, runner)
        self.assertEqual(self.q("select count(*) from fetched_days where date = ?", skipped), [(0,)])
        self.assertEqual(self.q("select count(*) from fetched_days"), [(34 * 2,)])
        self.assertEqual(block["days_fetched"], 34)

    def test_a_day_with_no_groups_is_fetched_with_zero_spend(self):
        self.scenario("quiet", usage=[], other=[])
        block = self.fetch()
        self.assertEqual(self.q("select count(*) from cost_daily"), [(0,)])
        self.assertEqual(self.q("select count(*) from fetched_days"), [(396 * 2,)])
        self.assertEqual(block["days_fetched"], 396)
        self.assertEqual(block["currencies"], [])

    def test_reserve_left_for_detail(self):
        for cap, want in ((20, 15), (8, 6), (3, 3), (4, 3)):
            with self.subTest(cap=cap):
                self.conn.close()
                open(os.path.join("state", "state.db"), "wb").close()
                self.conn = oc_db.connect(os.path.join("state", "state.db"))
                oc_db.migrate(self.conn)
                if os.path.exists(self.log):
                    os.remove(self.log)
                proc, out = self.run_script(cap)
                self.assertEqual(proc.returncode, 0, proc.stderr)
                self.assertEqual(out["paid"], {"aws": want})
                self.assertEqual(len(self.calls("get-cost-and-usage")) + len(self.calls("get-anomalies")), want)

    def test_other_charges_mapped_to_focus_categories(self):
        self.scenario("other_charges")
        self.fetch()
        got = dict(self.q("select distinct record_type, charge_category from cost_daily where record_type != ''"))
        self.assertEqual(got, {
            "Tax": "Tax", "Credit": "Credit", "Refund": "Adjustment", "Fee": "Purchase", "RIFee": "Purchase",
            "SavingsPlanUpfrontFee": "Purchase", "SavingsPlanRecurringFee": "Purchase",
            "SavingsPlanNegation": "Adjustment", "BundledDiscount": "Adjustment"})
        self.assertEqual(self.q("select distinct region from cost_daily where record_type != ''"), [("",)])
        self.assertEqual(self.q("select distinct charge_category, record_type, currency, provider, account from cost_daily where record_type = ''"),
                         [("Usage", "", "USD", "aws", "123456789012")])
        day = CT.isoformat()
        self.assertEqual(self.q("select billed, effective from cost_daily where date = ? and record_type = 'Credit'", day), [(-3.0, -3.0)])
        self.assertEqual(self.q("select billed, effective from cost_daily where date = ? and record_type = ''", day), [(10.0, 9.5)])

    def test_the_currency_is_the_unit_of_the_billed_metric(self):
        self.scenario("quiet", currency="EUR")
        block = self.fetch()
        self.assertEqual(self.q("select distinct currency from cost_daily"), [("EUR",)])
        self.assertEqual(block["currencies"], ["EUR"])

    def test_anomalies_are_stored_and_a_rerun_updates_them(self):
        an = {"AnomalyId": "11111111-2222-3333-4444-555555555555", "AnomalyStartDate": "2026-12-15", "AnomalyEndDate": "2026-12-17",
              "Impact": {"MaxImpact": 30.0, "TotalImpact": 55.5},
              "RootCauses": [{"Service": "Amazon Elastic Compute Cloud - Compute", "Region": "us-east-1", "LinkedAccount": "123456789012"}]}
        self.scenario("quiet", anomalies=[an])
        self.fetch(cap=3)
        rows = self.q("select provider, account, anomaly_id, start, end, impact, root_causes_json from provider_anomalies")
        self.assertEqual(len(rows), 1)
        self.assertEqual(rows[0][:6], ("aws", "123456789012", an["AnomalyId"], "2026-12-15", "2026-12-17", 55.5))
        self.assertEqual(json.loads(rows[0][6]), an["RootCauses"])
        an["Impact"]["TotalImpact"] = 60.0
        self.scenario("quiet", anomalies=[an])
        self.fetch(cap=3)
        self.assertEqual(self.q("select count(*), max(impact) from provider_anomalies"), [(1, 60.0)])

    def test_anomaly_error_does_not_fail_fetch(self):
        self.scenario("quiet", anomalies_error={"stderr": "An error occurred (AccessDeniedException): no ce:GetAnomalies\nsecond line", "code": 254})
        block = self.fetch(cap=BIG)
        self.assertTrue(block["anomalies"].startswith("error: "), block["anomalies"])
        self.assertIn("AccessDeniedException", block["anomalies"])
        self.assertNotIn("\n", block["anomalies"])
        self.assertEqual(block["days_fetched"], 396)
        self.assertEqual(self.counter.used, 2 + 1 + 24)  # the failed call was still counted

    def test_a_forecast_error_is_recorded_and_fetch_goes_on(self):
        self.scenario("quiet", forecast_error={"stderr": "An error occurred (DataUnavailableException): not enough data", "code": 254})
        block = self.fetch(budget=500.0)
        self.assertTrue(block["forecast"].startswith("error: "), block["forecast"])
        self.assertEqual(block["days_fetched"], 396)
        self.assertEqual(self.q("select count(*) from forecasts"), [(0,)])

    def test_forecast_only_with_budget(self):
        block = self.fetch(cap=4)
        self.assertEqual(block["forecast"], "skipped")
        self.assertEqual(self.calls("get-cost-forecast"), [])
        self.assertEqual(self.q("select count(*) from forecasts"), [(0,)])
        block = self.fetch(cap=4, budget=500.0)
        self.assertEqual(block["forecast"], "ok")
        calls = self.calls("get-cost-forecast")
        self.assertEqual(len(calls), 1)
        a = calls[0]
        self.assertEqual(a[a.index("--time-period") + 1], "Start=2026-12-21,End=2027-01-01")
        self.assertEqual(self.q("select provider, account, month, as_of, mean, currency from forecasts"),
                         [("aws", "123456789012", "2026-12", "2026-12-21", 250.0, "USD")])

    def test_forecast_on_the_last_day_of_the_month_still_asks_a_future_end(self):
        self.fetch(cap=4, today=datetime.date(2026, 12, 31), budget=1.0)
        a = self.calls("get-cost-forecast")[0]
        self.assertEqual(a[a.index("--time-period") + 1], "Start=2026-12-31,End=2027-01-01")

    def test_the_ledger_counts_every_request(self):
        self.fetch(cap=5)
        self.assertEqual(self.q("select month, provider, api, requests, usd from api_ledger"), [("2026-12", "aws", "ce", 5, 0.05)])
        self.fetch(cap=2)
        rows = self.q("select requests, usd from api_ledger")
        self.assertEqual(rows[0][0], 7)
        self.assertAlmostEqual(rows[0][1], 0.07)

    def test_the_ledger_counts_requests_of_a_failed_fetch(self):
        self.scenario("quiet", ce_error={"from_call": 2, "stderr": "boom", "code": 254})
        with self.assertRaises(oc_paid.AwsError):
            self.fetch()
        self.assertEqual(self.q("select requests from api_ledger"), [(2,)])

    def test_oldest_chunk_error_is_recorded_and_the_backfill_stops(self):
        self.scenario("quiet", oldest_start=(CT - D(days=100)).isoformat())
        block = self.fetch()
        self.assertEqual(len(block["errors"]), 1)
        self.assertIn("DataUnavailableException", block["errors"][0])
        last = self.ce()[-1]
        self.assertLess(last[1], (CT - D(days=100)).isoformat())  # the failing call is the last one made
        self.assertGreater(block["backfill_left_days"], 0)
        self.assertEqual(self.q("select count(*) from fetched_days where date < ?", (CT - D(days=100)).isoformat()), [(0,)])

    def test_a_malformed_answer_stores_nothing(self):
        def runner(argv, **kw):
            args = argv[1:]
            body = {"Account": "123456789012"} if args[0] == "sts" else {"ResultsByTime": [
                {"TimePeriod": {"Start": CT.isoformat()}, "Groups": [{"Keys": ["only-one"], "Metrics": {}}]}]}
            return subprocess.CompletedProcess(argv, 0, stdout=json.dumps(body).encode(), stderr=b"")

        with self.assertRaises(oc_paid.AwsError):
            oc_aws.fetch(self.conn, oc_paid.PaidCounter(9), TODAY, None, runner)
        self.assertEqual(self.q("select count(*) from fetched_days"), [(0,)])
        self.assertEqual(self.q("select count(*) from cost_daily"), [(0,)])

    def test_account_failure_costs_nothing(self):
        self.scenario("quiet", sts_error={"stderr": "An error occurred (ExpiredToken)", "code": 254})
        with self.assertRaises(oc_paid.AwsError):
            self.fetch()
        self.assertEqual(self.counter.used, 0)
        self.assertEqual(self.calls("get-cost-and-usage"), [])


class ScriptTests(Base):
    def test_recent_window_failure_exits_2_with_count_written(self):
        self.scenario("quiet", ce_error={"from_call": 2, "stderr": "An error occurred (AccessDeniedException): no ce:GetCostAndUsage", "code": 254})
        proc, out = self.run_script(25)
        self.assertEqual(proc.returncode, 2)
        self.assertIn("AccessDeniedException", proc.stderr)
        self.assertEqual(out["paid"], {"aws": 2})
        self.assertNotIn("sources", out)

    def test_cap_reached_in_the_recent_window_exits_2_with_count_written(self):
        proc, out = self.run_script(1)  # reserve 0, one request: the usage query only
        self.assertEqual(proc.returncode, 2)
        self.assertIn("cap", proc.stderr)
        self.assertEqual(out["paid"], {"aws": 1})

    def test_account_failure_exits_2_with_a_zero_count(self):
        self.scenario("quiet", sts_error={"stderr": "An error occurred (ExpiredToken)", "code": 254})
        proc, out = self.run_script(25)
        self.assertEqual(proc.returncode, 2)
        self.assertEqual(out, {"paid": {"aws": 0}})

    def test_a_crash_still_writes_the_count(self):
        self.scenario("quiet", page_groups=1000)
        os.remove(os.path.join("state", "state.db"))  # no database: the connect step fails after nothing was paid
        os.makedirs(os.path.join("state", "state.db"))
        proc, out = self.run_script(25)
        self.assertNotEqual(proc.returncode, 0)
        self.assertEqual(out["paid"], {"aws": 0})

    def test_a_good_run_writes_the_source_block_and_the_count(self):
        proc, out = self.run_script(25)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(out["paid"], {"aws": 20})
        block = out["sources"]["aws"]
        self.assertEqual(sorted(block), ["account", "anomalies", "backfill_left_days", "complete_through", "currencies",
                                         "days_fetched", "errors", "forecast"])
        self.assertEqual(block["complete_through"], CT.isoformat())
        self.assertGreater(block["backfill_left_days"], 0)

    def test_forecast_only_with_budget_through_the_script(self):
        proc, out = self.run_script(6)
        self.assertEqual(out["sources"]["aws"]["forecast"], "skipped")
        proc, out = self.run_script(6, budget="500")
        self.assertEqual(out["sources"]["aws"]["forecast"], "ok")
        self.assertEqual(len(self.calls("get-cost-forecast")), 1)

    def test_an_unreadable_budget_means_no_forecast(self):
        for bad in ("abc", "-5", "nan", "inf", "0"):
            with self.subTest(bad=bad):
                proc, out = self.run_script(3, budget=bad)
                self.assertEqual(proc.returncode, 0, proc.stderr)
                self.assertEqual(out["sources"]["aws"]["forecast"], "skipped")

    def test_source_off_writes_no_aws_block(self):
        proc, out = self.run_script(None)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(out, {"sources": {}})
        self.assertEqual(self.calls(), [])
        proc, out = self.run_script("12x")
        self.assertEqual(out, {"sources": {}})


if __name__ == "__main__":
    unittest.main()
