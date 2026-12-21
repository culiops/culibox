import contextlib
import datetime
import json
import os
import runpy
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

    def test_sizes_cut_the_windows_into_pieces_newest_first(self):
        recent, older = oc_aws.plan(self.all_missing(), CT, {"usage": 17}, {"usage": 10, "other": 31})
        self.assertEqual(recent, [("usage", CT - D(days=16), CT), ("other", CT - D(days=34), CT), ("usage", CT - D(days=33), CT - D(days=17)), ("usage", CT - D(days=34), CT - D(days=34))])
        usage = [c for c in older if c[0] == "usage"]
        self.assertTrue(all((e - s).days + 1 <= 10 for _q, s, e in usage))
        ends = [e for _q, _s, e in older]
        self.assertEqual(ends, sorted(ends, reverse=True))

    def test_a_floor_keeps_the_wanted_window_inside_what_cost_explorer_keeps(self):
        floor = CT - D(days=200)
        missing = oc_aws.missing_days({}, CT, floor)
        for q in oc_aws.QUERIES:
            self.assertEqual(min(missing[q]), floor)

    def test_the_window_never_reaches_past_395_days_back(self):
        missing = oc_aws.missing_days({}, CT)
        for q in oc_aws.QUERIES:
            self.assertEqual(min(missing[q]), CT - D(days=395))
            self.assertEqual(len(missing[q]), 396)

    def test_fetch_cap_keeps_a_reserve_for_detail(self):
        # at least 1 is always kept: the engine refuses to start a step handed a cap of 0 (codestep.go attempt)
        self.assertEqual([oc_aws.fetch_cap(c) for c in (0, 1, 2, 3, 4, 8, 20, 25, 100)], [0, 0, 1, 2, 3, 6, 15, 20, 95])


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

    def test_a_one_day_walk_that_is_still_too_big_fails_and_stores_nothing(self):
        usage = [{"service": "Service %02d" % n, "region": "us-east-1", "billed": 1.0, "effective": 1.0} for n in range(12)]
        self.scenario("many_pages", usage=usage, page_groups=1)  # one day is 12 pages: over the limit
        with self.assertRaises(oc_paid.AwsError):
            self.fetch()
        self.assertEqual(self.counter.used, 6 * oc_aws.MAX_CE_PAGES)  # 35, 17, 8, 4, 2, 1 days
        self.assertEqual(self.q("select count(*) from fetched_days"), [(0,)])
        self.assertEqual(self.q("select count(*) from cost_daily"), [(0,)])
        self.assertEqual(self.q("select value from meta where key = 'ce_chunk_days_recent_usage'"), [("1",)])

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
        for cap, want in ((20, 15), (8, 6), (3, 2), (4, 3)):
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


def clock_of(*values):
    """A monotonic clock that returns the given values in turn, then the last one for ever."""
    seq = list(values)
    return lambda: seq.pop(0) if len(seq) > 1 else seq[0]


class AdaptiveTests(Base):
    """A query that needs too many pages is asked for in smaller pieces, and the size is remembered."""

    def seed(self, key, value):
        self.conn.execute("insert or replace into meta(key, value) values (?, ?)", (key, value))
        self.conn.commit()

    def meta(self, key):
        r = self.q("select value from meta where key = ?", key)
        return r[0][0] if r else None

    def seven(self):
        self.scenario("many_pages", page_groups=7)  # 3 usage rows a day: 35 days = 15 pages, 17 days = 8 pages
        for q in oc_aws.QUERIES:
            self.seed("ce_chunk_days_recent_" + q, "7")

    def test_a_recent_walk_that_needs_15_pages_shrinks_to_17_and_finishes_in_the_run(self):
        self.scenario("many_pages", page_groups=7)
        block = self.fetch(cap=32)
        self.assertEqual(self.counter.used, 32)  # usage 10 wasted + 8 + 8, other 5, anomalies 1
        self.assertEqual(self.meta("ce_chunk_days_recent_usage"), "17")
        self.assertIsNone(self.meta("ce_chunk_days_recent_other"))
        recent = (CT - D(days=34)).isoformat()
        self.assertEqual(self.q("select count(*) from fetched_days where query = 'usage' and date >= ?", recent), [(35,)])
        self.assertEqual(self.q("select count(*) from fetched_days where query = 'other' and date >= ?", recent), [(35,)])
        self.assertEqual(self.q("select count(*) from cost_daily where record_type = ''"), [(35 * 3,)])
        self.assertEqual(block["errors"], [])
        self.assertEqual(block["days_fetched"], 35)

    def test_the_learned_recent_size_is_used_by_the_next_run(self):
        self.scenario("many_pages", page_groups=7)
        self.fetch(cap=32)
        before = len(self.ce())
        self.fetch(cap=40, today=TODAY + D(days=25))  # 25 new days: asked for as 17 + 8, not as one walk of 25
        walks = []  # every page is a call: keep one entry per walk
        for c in self.ce()[before:]:
            if c[0] == "usage" and c not in walks:
                walks.append(c)
        lengths = [(datetime.date.fromisoformat(c[2]) - datetime.date.fromisoformat(c[1])).days for c in walks[:2]]
        self.assertEqual(lengths, [17, 8])

    def test_a_recent_shrink_stops_when_fewer_than_a_walk_of_requests_are_left(self):
        self.scenario("many_pages", page_groups=7)
        with self.assertRaises(oc_paid.BudgetStop):
            self.fetch(cap=15)  # 10 wasted, 5 left
        self.assertEqual(self.counter.used, 10)
        self.assertEqual(self.meta("ce_chunk_days_recent_usage"), "17")
        self.assertEqual(self.q("select count(*) from fetched_days"), [(0,)])

    def test_an_older_chunk_over_the_limit_shrinks_and_the_backfill_continues_next_run(self):
        self.seven()
        block = self.fetch(cap=60)
        self.assertEqual(block["errors"], [])
        self.assertEqual(self.meta("ce_chunk_days_usage"), "15")
        self.assertEqual(self.meta("ce_chunk_days_other"), "15")
        edge = (CT - D(days=34)).isoformat()
        self.assertGreater(self.q("select count(*) from fetched_days where query = 'usage' and date < ?", edge)[0][0], 0)
        left = block["backfill_left_days"]
        block = self.fetch(cap=30)
        self.assertEqual(block["errors"], [])
        self.assertLess(block["backfill_left_days"], left)

    def test_a_budget_stop_in_the_middle_of_an_older_walk_halves_the_older_size(self):
        self.seven()
        block = self.fetch(cap=26)  # recent 15 + 5 + anomalies 1 = 21, then 5 pages of a 14-page older walk
        self.assertEqual(self.counter.used, 26)
        self.assertEqual(self.meta("ce_chunk_days_usage"), "15")
        self.assertEqual(block["errors"], [])
        self.assertEqual(self.q("select count(*) from fetched_days where date < ?", (CT - D(days=34)).isoformat()), [(0,)])

    def test_a_budget_stop_before_any_page_does_not_halve_anything(self):
        self.seven()
        self.fetch(cap=21)
        self.assertIsNone(self.meta("ce_chunk_days_usage"))

    def test_sizes_only_shrink(self):
        self.seven()
        self.seed("ce_chunk_days_usage", "9")
        self.fetch(cap=26)  # the stop would halve 31 to 15: the size stays 9
        self.assertEqual(self.meta("ce_chunk_days_usage"), "9")

    def test_an_unreadable_size_means_the_default(self):
        for bad in ("0", "-3", "abc", "36", "9999", " 7"):
            self.seed("ce_chunk_days_recent_usage", bad)
            self.assertEqual(oc_aws._sizes(self.conn, "recent")["usage"], 35, bad)

    def test_the_twelve_minute_stop_in_the_recent_window_keeps_what_was_stored_and_names_the_gap(self):
        block = oc_aws.fetch(self.conn, oc_paid.PaidCounter(BIG), TODAY, None, clock=clock_of(0, 1, 721))
        self.assertEqual(len(self.ce()), 1)  # the usage walk started in time, the other one did not
        self.assertEqual(self.q("select count(*) from fetched_days where query = 'usage'"), [(35,)])
        self.assertEqual(block["recent_gap"]["days"], 35)  # the other-charges query is missing for all 35 days
        self.assertIn("minutes", block["recent_gap"]["reason"])

    def test_the_twelve_minute_stop_before_any_recent_chunk_fails_the_step(self):
        with self.assertRaises(oc_paid.BudgetStop):
            oc_aws.fetch(self.conn, oc_paid.PaidCounter(BIG), TODAY, None, clock=clock_of(0, 721))
        self.assertEqual(self.ce(), [])

    def test_the_twelve_minute_stop_in_the_backfill_ends_it_quietly(self):
        counter = oc_paid.PaidCounter(BIG)
        block = oc_aws.fetch(self.conn, counter, TODAY, None, clock=clock_of(0, 1, 2, 3, 721))
        self.assertEqual(counter.used, 3)  # usage, other, anomalies
        self.assertEqual(block["errors"], [])
        self.assertEqual(block["backfill_left_days"], 396 - 35)

    def test_exactly_twelve_minutes_still_starts_a_walk(self):
        counter = oc_paid.PaidCounter(3)
        oc_aws.fetch(self.conn, counter, TODAY, None, clock=clock_of(0, 720, 720, 720, 720))
        self.assertEqual(counter.used, 3)

    def test_no_anomaly_or_forecast_walk_starts_after_the_stop(self):
        counter = oc_paid.PaidCounter(BIG)
        block = oc_aws.fetch(self.conn, counter, TODAY, 500.0, clock=clock_of(0, 1, 2, 721))
        self.assertEqual(counter.used, 2)
        self.assertTrue(block["anomalies"].startswith("error: "))
        self.assertTrue(block["forecast"].startswith("error: "))

    def late_after(self, calls, now):
        """A runner that moves the deadline clock to `now` once it has made `calls` calls."""
        seen = [0]

        def runner(argv, **kw):
            seen[0] += 1
            if seen[0] >= calls:
                self.now[0] = now
            return subprocess.run(argv, **kw)
        return runner

    def test_both_scripts_use_the_step_deadline(self):
        """fetch.py: a deadline already past stops the first paid request, exit 2, the true count written."""
        with mock.patch.dict(os.environ, {"APP_PAID_AWS_PER_RUN": "40"}), \
                mock.patch.object(oc_paid, "STEP_DEADLINE_SECONDS", -1), \
                self.assertRaises(SystemExit) as ex:
            runpy.run_path(FETCH_PY, run_name="__main__")
        self.assertEqual(ex.exception.code, 2)
        with open(os.path.join(self.root, "out", "output.json")) as f:
            self.assertEqual(json.load(f)["paid"], {"aws": 0})
        self.assertEqual(self.ce(), [])

    def test_a_walk_in_the_recent_window_is_refused_mid_walk_past_the_step_deadline(self):
        self.scenario("many_pages")
        self.now = [0]
        counter = oc_paid.PaidCounter(BIG, deadline=780, clock=lambda: self.now[0])
        runner = self.late_after(3, 1000)  # sts, page 1, page 2 are made; page 3 is refused
        with self.assertRaises(oc_paid.TimeStop):
            oc_aws.fetch(self.conn, counter, TODAY, None, runner=runner)
        self.assertEqual(counter.used, 2)
        self.assertEqual(len(self.ce()), 2)
        self.assertEqual(self.q("select count(*) from cost_daily"), [(0,)])
        self.assertEqual(self.q("select requests from api_ledger"), [(2,)])

    def test_a_deadline_stop_in_an_older_walk_ends_the_backfill_and_keeps_the_chunk_size(self):
        self.scenario("quiet", page_groups=40)
        self.now = [0]
        counter = oc_paid.PaidCounter(BIG, deadline=780, clock=lambda: self.now[0])
        # sts, recent usage (3 pages), recent other, anomalies, then page 1 of the first older walk is the 7th call
        block = oc_aws.fetch(self.conn, counter, TODAY, None, runner=self.late_after(7, 1000))
        self.assertEqual(counter.used, 6)
        self.assertEqual(block["errors"], [])
        self.assertIsNone(self.meta("ce_chunk_days_usage"))  # a spent clock says nothing about the chunk's size

    def services(self, n):
        return [{"service": "Service %02d" % i, "region": "us-east-1", "billed": 1.0, "effective": 1.0} for i in range(n)]

    def with_hole(self, day):
        """A fully fetched account, then one day forgotten."""
        self.fetch()
        with self.conn:
            self.conn.execute("delete from fetched_days where date = ?", (day.isoformat(),))

    def test_an_older_one_day_walk_that_never_fits_ends_the_backfill_with_exit_0_and_moves_the_floor(self):
        bad = CT - D(days=100)
        self.with_hole(bad)
        ct_usage = [{"service": "AWS Lambda", "region": "eu-west-1", "billed": 77.0, "effective": 77.0}]
        self.scenario("quiet", page_groups=4, day_overrides={bad.isoformat(): {"usage": self.services(48)}, CT.isoformat(): {"usage": ct_usage}})
        proc, out = self.run_script(40)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        block = out["sources"]["aws"]
        self.assertEqual(len(block["errors"]), 1)
        self.assertIn(bad.isoformat(), block["errors"][0])
        self.assertEqual(self.q("select value from meta where key = 'ce_backfill_floor'"), [((bad + D(days=1)).isoformat(),)])
        self.assertEqual(self.q("select billed from cost_daily where date = ? and record_type = ''", CT.isoformat()), [(77.0,)])  # committed

    def test_an_older_one_day_walk_inside_the_recent_window_only_records_the_error(self):
        bad = CT - D(days=20)
        self.with_hole(bad)
        self.scenario("quiet", page_groups=4, day_overrides={bad.isoformat(): {"usage": self.services(48)}})
        block = self.fetch()
        self.assertEqual(len(block["errors"]), 1)
        self.assertEqual(self.q("select count(*) from meta where key = 'ce_backfill_floor'"), [(0,)])

    def test_a_one_day_walk_in_the_recent_window_still_fails_the_step(self):
        self.scenario("quiet", page_groups=4, day_overrides={CT.isoformat(): {"usage": self.services(48)}})
        self.seed("ce_chunk_days_recent_usage", "1")
        proc, out = self.run_script(40)
        self.assertEqual(proc.returncode, 2)

    def test_a_validation_error_on_a_hole_inside_the_recent_window_sets_no_floor(self):
        hole = CT - D(days=20)
        self.fetch()
        with self.conn:
            self.conn.execute("delete from fetched_days where date between ? and ?", (hole.isoformat(), (CT - D(days=10)).isoformat()))
        self.scenario("quiet", oldest_start=(CT - D(days=9)).isoformat(), oldest_stderr="An error occurred (ValidationException): bad")
        block = self.fetch()
        self.assertEqual(len(block["errors"]), 1)
        self.assertIsNone(self.meta("ce_backfill_floor"))
        self.assertEqual(block["backfill_left_days"], 11)  # the hole is planned again next run

    def test_a_stored_floor_inside_the_recent_window_or_in_the_future_is_ignored_and_named(self):
        for floor in (TODAY + D(days=30), CT - D(days=33)):
            with self.subTest(floor=floor):
                self.seed("ce_backfill_floor", floor.isoformat())
                block = self.fetch()
                self.assertEqual(block["days_fetched"], 396)
                self.assertEqual(len(block["errors"]), 1)
                self.assertIn(floor.isoformat(), block["errors"][0])
                self.assertIsNone(self.meta("ce_backfill_floor"))  # cleared, so it cannot bite once time catches up
                self.conn.execute("delete from fetched_days")
                self.conn.commit()

    def test_a_stored_floor_on_the_edge_of_the_recent_window_is_kept(self):
        self.seed("ce_backfill_floor", (CT - D(days=34)).isoformat())
        block = self.fetch()
        self.assertEqual(block["errors"], [])
        self.assertEqual(block["backfill_left_days"], 0)
        self.assertEqual(self.q("select min(date) from fetched_days"), [((CT - D(days=34)).isoformat(),)])

    def test_after_a_shrink_the_queued_chunks_of_that_query_are_walked_at_the_new_size(self):
        self.seven()
        self.fetch(cap=100)
        wide = [c for c in self.ce() if c[0] == "usage" and (datetime.date.fromisoformat(c[2]) - datetime.date.fromisoformat(c[1])).days == 31]
        self.assertEqual(len(wide), oc_aws.MAX_CE_PAGES)  # one wasted 31-day walk; the second queued chunk was cut to 15 days first

    def oldest_only(self, stderr):
        first = CT - D(days=395)
        self.scenario("quiet", oldest_start=(first + D(days=1)).isoformat(), oldest_stderr=stderr)
        return first

    def test_a_validation_error_on_the_oldest_chunk_sets_the_floor(self):
        first = self.oldest_only("An error occurred (ValidationException) when calling the GetCostAndUsage operation: Start date is too old")
        block = self.fetch()
        self.assertEqual(len(block["errors"]), 1)
        self.assertIn("ValidationException", block["errors"][0])
        floor = first + D(days=20)  # the oldest piece is 361 mod 31 = 20 days: first..first+19, so the floor is the day after
        self.assertEqual(self.meta("ce_backfill_floor"), floor.isoformat())
        before = len(self.ce())
        counter = oc_paid.PaidCounter(BIG)
        block = oc_aws.fetch(self.conn, counter, TODAY, None)
        self.assertEqual(block["errors"], [])
        self.assertEqual(block["backfill_left_days"], 0)
        self.assertEqual(counter.used, 3)
        self.assertGreaterEqual(min(c[1] for c in self.ce()[before:]), floor.isoformat())

    def test_a_throttling_error_on_the_oldest_chunk_sets_no_floor(self):
        self.oldest_only("An error occurred (ThrottlingException) when calling the GetCostAndUsage operation: Rate exceeded")
        block = self.fetch()
        self.assertEqual(len(block["errors"]), 1)
        self.assertIsNone(self.meta("ce_backfill_floor"))

    def test_a_validation_error_on_a_chunk_that_is_not_the_oldest_sets_no_floor(self):
        self.scenario("quiet", oldest_start=(CT - D(days=100)).isoformat(), oldest_stderr="An error occurred (ValidationException): bad")
        block = self.fetch()
        self.assertEqual(len(block["errors"]), 1)
        self.assertIsNone(self.meta("ce_backfill_floor"))

    def test_both_halves_of_a_day_split_across_pages_are_stored(self):
        def page(*services):
            groups = [{"Keys": [s, "us-east-1"], "Metrics": {"UnblendedCost": {"Amount": "1.5", "Unit": "USD"},
                                                              "AmortizedCost": {"Amount": "1.25", "Unit": "USD"}}} for s in services]
            return {"ResultsByTime": [{"TimePeriod": {"Start": CT.isoformat(), "End": TODAY.isoformat()}, "Groups": groups}]}

        rows, listed = oc_aws._parse_chunk([page("Amazon Simple Storage Service"), page("AWS Lambda", "Amazon DynamoDB")], "usage", CT, CT)
        self.assertEqual(sorted(r[1] for r in rows), ["AWS Lambda", "Amazon DynamoDB", "Amazon Simple Storage Service"])
        self.assertEqual(listed, {CT})
        oc_aws._store_chunk(self.conn, "123456789012", "usage", rows, listed, "2026-12-21T00:00:00Z")
        self.assertEqual(self.q("select count(*) from cost_daily where date = ?", CT.isoformat()), [(3,)])

    def test_a_day_that_straddles_two_pages_keeps_every_row(self):
        self.scenario("many_pages", page_groups=2)  # 3 rows a day: day 2 starts on one page and ends on the next
        for q in oc_aws.QUERIES:
            self.seed("ce_chunk_days_recent_" + q, "3")
        self.fetch(cap=BIG - 100)
        recent = (CT - D(days=34)).isoformat()
        for r in self.q("select date, count(*) from cost_daily where record_type = '' and date >= ? group by date", recent):
            self.assertEqual(r[1], 3, r[0])
        self.assertEqual(self.q("select count(distinct date) from cost_daily where record_type = '' and date >= ?", recent), [(35,)])


class CatchUpTests(Base):
    """R28: after a long pause the newest gap may need more requests than one run's cap. Every complete chunk is
    kept, the run succeeds with the gap named, and the next runs carry on from where it stopped."""

    def engine_run(self, cap, today):
        """One fetch as the engine sees it: a failed step's state is thrown away (codestep.go keeps state only on
        success). Returns (block or None, the exception or None)."""
        import sqlite3
        self.conn.commit()
        snap = sqlite3.connect(":memory:")
        self.conn.backup(snap)
        try:
            return self.fetch(cap=cap, today=today), None
        except (oc_paid.BudgetStop, oc_paid.AwsError) as e:
            self.conn.commit()
            snap.backup(self.conn)
            return None, e
        finally:
            snap.close()

    def test_a_five_week_pause_with_a_cap_of_20_catches_up_and_never_fails_for_ever(self):
        # the reviewer's outage: 3 usage rows a day at 7 groups a page, so 35 days of usage are 15 pages
        self.scenario("many_pages", page_groups=7)
        self.fetch(cap=55)  # the first paid run (backfill_requests 60 -> fetch 55) learns the recent size
        t = TODAY
        for w in range(1, 4):
            t = TODAY + D(days=7 * w)
            block, err = self.engine_run(20, t)
            self.assertIsNone(err)
        resumed = t + D(days=35)  # an expired sign-in or a paused app: five weekly runs missed
        blocks = []
        for w in range(4):
            block, err = self.engine_run(20, resumed + D(days=7 * w))
            self.assertIsNone(err, "run %d after the pause failed: %s" % (w, err))
            self.assertLessEqual(self.counter.used, 20)
            blocks.append(block)
        first = blocks[0]
        ct = resumed - D(days=2)
        self.assertIsNotNone(first["recent_gap"])  # the cap stopped the catch-up: the gap is named
        self.assertGreater(first["recent_gap"]["days"], 0)
        self.assertLessEqual(first["recent_gap"]["last"], ct.isoformat())
        self.assertGreaterEqual(first["recent_gap"]["first"], (ct - D(days=34)).isoformat())
        self.assertIn(first["recent_gap"]["reason"].split()[0], ("paid", "the", "step"))
        # the newest days were kept even though the run stopped
        self.assertEqual(self.q("select count(*) from fetched_days where query = 'usage' and date = ?", ct.isoformat()), [(1,)])
        # the next run fills the hole the stop left (as an older hole, newest first) and names no gap
        self.assertIsNone(blocks[1]["recent_gap"])
        newest = resumed + D(days=7 * 3) - D(days=2)
        want = (newest - (t - D(days=2) - D(days=34))).days + 1  # from before the pause to the newest day, no hole
        for q in oc_aws.QUERIES:
            self.assertEqual(self.q("select count(*) from fetched_days where query = ? and date between ? and ?",
                                    q, (t - D(days=2) - D(days=34)).isoformat(), newest.isoformat()), [(want,)], q)
        # and the year's backfill keeps shrinking: each run after the pause makes progress
        lefts = [b["backfill_left_days"] for b in blocks]
        self.assertEqual(lefts, sorted(lefts, reverse=True))
        self.assertLess(lefts[-1], lefts[0])

    def test_a_stop_after_the_newest_chunk_keeps_it_and_names_the_rest(self):
        self.scenario("many_pages", page_groups=7)
        for q in oc_aws.QUERIES:
            self.conn.execute("insert into meta(key, value) values (?, '17')", ("ce_chunk_days_recent_" + q,))
        self.conn.commit()
        block = self.fetch(cap=12)  # usage newest 17 days = 8 pages, other newest 17 days = 3 pages, then the cap
        self.assertEqual(self.counter.used, 12)
        self.assertEqual(self.q("select min(date), max(date), count(*) from fetched_days where query = 'usage'"),
                         [((CT - D(days=16)).isoformat(), CT.isoformat(), 17)])
        gap = block["recent_gap"]
        self.assertEqual((gap["first"], gap["last"], gap["days"]), ((CT - D(days=34)).isoformat(), (CT - D(days=17)).isoformat(), 18))
        self.assertIn("cap", gap["reason"])
        self.assertEqual(block["days_fetched"], 17)
        self.assertEqual(block["backfill_left_days"], 396 - 17)
        # a stopped walk stores nothing: only complete chunks were written
        self.assertEqual(self.q("select count(*) from cost_daily where record_type = '' and date < ?", (CT - D(days=16)).isoformat()), [(0,)])

    def test_a_run_that_stores_no_chunk_at_all_still_fails(self):
        self.scenario("many_pages")
        with self.assertRaises(oc_paid.BudgetStop):
            self.fetch(cap=4)  # the newest usage walk needs 6 pages
        self.assertEqual(self.q("select count(*) from fetched_days"), [(0,)])

    def test_a_caught_up_run_names_no_gap(self):
        block = self.fetch()
        self.assertIsNone(block["recent_gap"])

    def test_a_stop_between_the_usage_and_the_credit_walk_gives_no_budget_alarm(self):
        """The re-review's N1 repro: usage 10 a day and a credit of -9 a day (the real bill is 1 a day), a six-week
        pause, then a run whose cap stores usage and stops before the credit walk. R4 must not see 10 a day."""
        import oc_rules
        self.scenario("quiet", page_groups=7,
                      usage=[{"service": "Amazon Elastic Compute Cloud - Compute", "region": "us-east-1", "billed": 10.0, "effective": 10.0}],
                      other=[{"record_type": "Credit", "service": "Amazon Elastic Compute Cloud - Compute", "billed": -9.0, "effective": -9.0}])
        t0 = datetime.date(2027, 1, 4)
        self.fetch(cap=BIG, today=t0)
        block = self.fetch(cap=7, today=t0 + D(days=42), budget=100.0)
        self.assertIsNotNone(block["recent_gap"])
        pe = datetime.date.fromisoformat(block["complete_through"])
        cands, skipped = oc_rules.candidates(self.conn, pe, 100.0)
        self.assertEqual([c for c in cands if c["rule"] == "R4"], [])
        self.assertEqual([(s["rule"], s.get("reason")) for s in skipped if s["rule"] == "R4"], [("R4", "month_not_fetched")])

    def test_the_script_exits_0_with_the_gap_and_the_true_count(self):
        self.scenario("many_pages", page_groups=7)
        for q in oc_aws.QUERIES:
            self.conn.execute("insert into meta(key, value) values (?, '17')", ("ce_chunk_days_recent_" + q,))
        self.conn.commit()
        proc, out = self.run_script(16)  # fetch may spend 12 (16 - a reserve of 4)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(out["paid"], {"aws": 12})
        self.assertEqual(out["sources"]["aws"]["recent_gap"]["days"], 18)


class MalformedAnswerTests(Base):
    """Final review A m1: a malformed AWS answer is an AwsError or a best-effort status, never a crash (exit 1)."""

    def answer(self, body):
        def runner(argv, **kw):
            return subprocess.CompletedProcess(argv, 0, stdout=json.dumps(body).encode(), stderr=b"")
        return runner

    def test_a_huge_integer_amount_is_an_unreadable_answer(self):
        group = {"Keys": ["S", "r"], "Metrics": {"UnblendedCost": {"Amount": 10 ** 400, "Unit": "USD"}}}
        with self.assertRaises(oc_paid.AwsError):
            oc_aws.parse_amount(group, "UnblendedCost")

    def test_an_anomaly_with_a_huge_impact_or_an_odd_start_date_is_stored_without_them(self):
        body = {"Anomalies": [
            {"AnomalyId": "a1", "AnomalyStartDate": {"x": 1}, "AnomalyEndDate": ["2026-12-01"], "Impact": {"TotalImpact": 10 ** 400}},
            {"AnomalyId": "a2", "AnomalyStartDate": "2026-12-10", "Impact": {"TotalImpact": 12.5}}]}
        status = oc_aws._anomalies(self.conn, oc_paid.PaidCounter(5), self.answer(body), "123456789012", TODAY, "now", lambda: None)
        self.assertEqual(status, "ok")
        self.assertEqual(self.q("select anomaly_id, start, end, impact from provider_anomalies order by anomaly_id"),
                         [("a1", None, None, None), ("a2", "2026-12-10", None, 12.5)])

    def test_a_forecast_with_a_huge_integer_amount_is_an_error_status(self):
        body = {"Total": {"Amount": 10 ** 400, "Unit": "USD"}}
        status = oc_aws._forecast(self.conn, oc_paid.PaidCounter(5), self.answer(body), "123456789012", TODAY, lambda: None)
        self.assertTrue(status.startswith("error: "), status)
        self.assertEqual(self.q("select count(*) from forecasts"), [(0,)])


class ScriptTests(Base):
    def test_recent_window_failure_exits_2_with_count_written(self):
        self.scenario("quiet", ce_error={"from_call": 2, "stderr": "An error occurred (AccessDeniedException): no ce:GetCostAndUsage", "code": 254})
        proc, out = self.run_script(25)
        self.assertEqual(proc.returncode, 2)
        self.assertIn("AccessDeniedException", proc.stderr)
        self.assertEqual(out["paid"], {"aws": 2})
        self.assertNotIn("sources", out)

    def test_cap_reached_in_the_recent_window_exits_2_with_count_written(self):
        proc, out = self.run_script(1)  # the one request is detail's reserve: fetch may spend none
        self.assertEqual(proc.returncode, 2)
        self.assertIn("cap", proc.stderr)
        self.assertEqual(out["paid"], {"aws": 0})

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
                                         "days_fetched", "errors", "forecast", "recent_gap"])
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
