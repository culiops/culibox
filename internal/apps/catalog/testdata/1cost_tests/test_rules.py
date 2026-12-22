"""Rules R1-R4 and the provider-anomaly match, on rows built by hand in a migrated temp database."""
import datetime
import json
import os
import unittest

import helpers
import oc_db
import oc_rules

D = datetime.date
END = D(2026, 12, 20)  # the period end: the last complete day
USD = "USD"
SERIES = ("aws", "123456789012", "Amazon EC2", "us-east-1", USD)


def day(k):
    """The date k days before END."""
    return END - datetime.timedelta(days=k)


class Db:
    """A migrated temp state file with helpers that write rows."""

    def __init__(self):
        self.conn = oc_db.connect(os.path.join("state", "state.db"))
        oc_db.migrate(self.conn)

    def cost(self, d, amount, service="Amazon EC2", region="us-east-1", category="Usage", currency=USD,
             account="123456789012", record_type=""):
        self.conn.execute(
            "insert into cost_daily values (?, 'aws', ?, ?, ?, ?, ?, ?, ?, ?, 'now')",
            (d.isoformat(), account, service, region, category, record_type, amount, amount, currency))

    def weeks(self, sums, last_ends=0, **kw):
        """sums: weekly totals oldest -> newest, the newest ending at END; spread evenly over 7 days."""
        n = len(sums)
        for i, total in enumerate(sums):
            for j in range(7):
                self.cost(day(7 * (n - 1 - i) + j + last_ends), total / 7.0, **kw)

    def fetched(self, days, account="123456789012", queries=("usage", "other")):
        """Mark the `days` days ending END fetched, for both queries by default (a complete walk of each)."""
        for k in range(days):
            for q in queries:
                self.conn.execute("insert or replace into fetched_days values ('aws', ?, ?, ?, 'now')",
                                  (account, day(k).isoformat(), q))

    def anomaly(self, aid, start, end, causes, account="123456789012", impact=50.0):
        self.conn.execute("insert into provider_anomalies values ('aws', ?, ?, ?, ?, ?, ?, 'now')",
                          (account, aid, start, end, impact, json.dumps(causes)))

    def forecast(self, mean, as_of, month="2026-12", currency=USD):
        self.conn.execute("insert into forecasts values ('aws', '123456789012', ?, ?, ?, ?)",
                          (month, as_of.isoformat(), mean, currency))


def find(cands, rule, service=None, region=None, currency=None):
    return [c for c in cands if c["rule"] == rule and (service is None or c["service"] == service)
            and (region is None or c["region"] == region) and (currency is None or c["currency"] == currency)]


class R1Tests(unittest.TestCase):
    def run_r1(self, prior, last, prior_weeks=8):
        with helpers.workdir():
            db = Db()
            db.weeks([prior] * prior_weeks + [last])
            db.fetched(70)
            cands, skipped = oc_rules.candidates(db.conn, END, None)
            return find(cands, "R1"), skipped

    def test_r1_fires_at_threshold_and_not_below(self):
        got, _ = self.run_r1(40.0, 50.0)  # delta 10 and exactly 25 %
        self.assertEqual(len(got), 1)
        self.assertAlmostEqual(got[0]["delta"], 10.0)
        self.assertAlmostEqual(got[0]["pct"], 0.25)
        self.assertEqual(got[0]["provider_signal"], "rule_only")
        self.assertEqual(len(got[0]["weekly"]), 9)
        self.assertEqual(self.run_r1(40.0, 49.99)[0], [])     # delta 9.99
        self.assertEqual(self.run_r1(100.0, 124.0)[0], [])    # 24 %, delta 24
        self.assertEqual(self.run_r1(0.99, 12.0)[0], [])      # baseline under 1
        self.assertEqual(len(self.run_r1(1.0, 11.0)[0]), 1)   # baseline exactly 1

    def test_r1_baseline_is_the_median_of_eight_prior_weeks(self):
        with helpers.workdir():
            db = Db()
            db.weeks([1000.0, 20, 20, 20, 20, 20, 20, 20, 50.0])  # one old spike: the median ignores it
            db.fetched(70)
            cands, _ = oc_rules.candidates(db.conn, END, None)
            c = find(cands, "R1")[0]
            self.assertAlmostEqual(c["baseline"], 20.0)
            self.assertAlmostEqual(c["observed"], 50.0)

    def test_r1_short_history_is_skipped_not_a_candidate(self):
        with helpers.workdir():
            db = Db()
            db.weeks([40.0] * 8 + [90.0])
            db.fetched(62)  # one day short of 63
            cands, skipped = oc_rules.candidates(db.conn, END, None)
            self.assertEqual(find(cands, "R1"), [])
            self.assertIn({"rule": "R1", "provider": "aws", "account": "123456789012", "have_days": 62, "need_days": 63}, skipped)


class R2Tests(unittest.TestCase):
    def run_r2(self, sums, days=60):
        with helpers.workdir():
            db = Db()
            db.weeks(sums)
            db.fetched(days)
            cands, skipped = oc_rules.candidates(db.conn, END, None)
            return find(cands, "R2"), find(cands, "R1"), skipped

    def test_r2_creep_and_flat(self):
        # 8 weeks, +7 a week, with 60 days of history: R1 needs 63 and is skipped, R2 needs 56 and fires.
        creep = [100.0, 107, 114, 121, 128, 135, 142, 149]
        r2, r1, _ = self.run_r2(creep)
        self.assertEqual(len(r2), 1)
        self.assertEqual(r1, [])
        self.assertAlmostEqual(r2[0]["delta"], 49.0)       # last - the oldest of the 8
        self.assertAlmostEqual(r2[0]["baseline"], 100.0)
        self.assertEqual(len(r2[0]["weekly"]), 9)
        self.assertEqual(self.run_r2([100.0] * 8)[0], [])
        # steady rise but under the slope bar: +1 a week on 100 is 1 % a week
        self.assertEqual(self.run_r2([100.0, 101, 102, 103, 104, 105, 106, 107])[0], [])
        # steep, but fewer than 4 of the last 6 steps rose
        self.assertEqual(self.run_r2([100.0, 100, 100, 100, 101, 100, 100, 200])[0], [])
        # slope fine (7 % a week) and every step rises, but delta is under 10
        self.assertEqual(self.run_r2([1.0, 1.1, 1.2, 1.3, 1.4, 1.5, 1.6, 1.7])[0], [])

    def test_r2_needs_56_days(self):
        r2, _, skipped = self.run_r2([100.0, 107, 114, 121, 128, 135, 142, 149], days=55)
        self.assertEqual(r2, [])
        self.assertIn({"rule": "R2", "provider": "aws", "account": "123456789012", "have_days": 55, "need_days": 56}, skipped)


class R3Tests(unittest.TestCase):
    def test_r3_new_service_and_short_history_skipped(self):
        with helpers.workdir():
            db = Db()
            db.weeks([20.0] * 14, service="Amazon S3")             # old, steady: 98 days
            db.cost(day(2), 1.0, service="Amazon Kendra")          # brand new, exactly 1
            db.cost(day(3), 0.5, service="Amazon Polly")           # new but under 1
            db.fetched(97)
            cands, skipped = oc_rules.candidates(db.conn, END, None)
            r3 = find(cands, "R3")
            self.assertEqual([c["service"] for c in r3], ["Amazon Kendra"])
            self.assertAlmostEqual(r3[0]["observed"], 1.0)
            self.assertAlmostEqual(r3[0]["baseline"], 0.0)
            self.assertIsNone(r3[0]["pct"])
            self.assertEqual(skipped, [])
        with helpers.workdir():
            db = Db()
            db.cost(day(2), 5.0, service="Amazon Kendra")
            db.fetched(96)
            cands, skipped = oc_rules.candidates(db.conn, END, None)
            self.assertEqual(find(cands, "R3"), [])
            self.assertIn({"rule": "R3", "provider": "aws", "account": "123456789012", "have_days": 96, "need_days": 97}, skipped)

    def test_r3_a_service_with_use_in_the_quiet_window_is_not_new(self):
        with helpers.workdir():
            db = Db()
            db.cost(day(40), 3.0, service="Amazon Kendra")
            db.cost(day(2), 5.0, service="Amazon Kendra")
            db.fetched(100)
            cands, _ = oc_rules.candidates(db.conn, END, None)
            self.assertEqual(find(cands, "R3"), [])


class R4Tests(unittest.TestCase):
    def test_r4_only_with_budget(self):
        with helpers.workdir():
            db = Db()
            for d in range(1, 21):  # December 1..20, 10 a day
                db.cost(D(2026, 12, d), 10.0)
            db.cost(D(2026, 12, 5), 5.0, category="Tax")
            db.cost(D(2026, 12, 6), -3.0, category="Credit")
            db.forecast(100.0, D(2026, 12, 21))
            db.forecast(999.0, D(2026, 12, 14))  # an older forecast is ignored
            db.fetched(30)
            self.assertEqual(find(oc_rules.candidates(db.conn, END, None)[0], "R4"), [])
            cands, _ = oc_rules.candidates(db.conn, END, 302.0)
            self.assertEqual(find(cands, "R4"), [])             # projected 302, not above 302
            cands, _ = oc_rules.candidates(db.conn, END, 301.99)
            r4 = find(cands, "R4")
            self.assertEqual(len(r4), 1)
            self.assertEqual((r4[0]["service"], r4[0]["region"], r4[0]["currency"]), ("*", "*", USD))
            self.assertAlmostEqual(r4[0]["observed"], 302.0)    # 200 + 5 - 3 month to date, all categories, + 100
            self.assertAlmostEqual(r4[0]["baseline"], 301.99)
            self.assertEqual(len(r4[0]["weekly"]), 9)

    def test_r4_without_a_forecast_is_month_to_date_only(self):
        with helpers.workdir():
            db = Db()
            for d in range(1, 21):
                db.cost(D(2026, 12, d), 10.0)
            db.fetched(30)
            cands, _ = oc_rules.candidates(db.conn, END, 199.0)
            self.assertAlmostEqual(find(cands, "R4")[0]["observed"], 200.0)
            self.assertEqual(find(oc_rules.candidates(db.conn, END, 200.0)[0], "R4"), [])

    def test_r4_month_boundary_ignores_other_months_and_later_days(self):
        with helpers.workdir():
            db = Db()
            db.cost(D(2026, 11, 30), 500.0)
            db.cost(D(2026, 12, 20), 10.0)
            db.cost(D(2026, 12, 21), 700.0)  # after the period end
            db.fetched(30)
            n = oc_rules.numbers(db.conn, "R4", ("aws", "123456789012", "*", "*", USD), END, 5.0)
            self.assertAlmostEqual(n.observed, 10.0)


class R4MonthTests(unittest.TestCase):
    """Final re-review N1: R4 adds every charge category of the month, so it runs only on a month whose usage AND
    other-charges queries are both stored for every day from the 1st through period_end. A catch-up stop (R28) can
    leave one of them short: a missing credit day makes a false overrun, a missing usage day a false all-clear."""

    def month(self, db, usage_days=20, other_days=20):
        for d in range(1, 21):  # December 1..20: usage 10 a day, a credit of -9 a day, so the real bill is 1 a day
            db.cost(D(2026, 12, d), 10.0)
            db.cost(D(2026, 12, d), -9.0, service="Amazon EC2", region="", category="Credit", record_type="Credit")
        db.fetched(60, queries=("usage",))
        db.fetched(60, queries=("other",))
        # forget the month's newest days of one query, as a stopped catch-up leaves them
        for q, have in (("usage", usage_days), ("other", other_days)):
            db.conn.execute("delete from fetched_days where query = ? and date > ?", (q, D(2026, 12, have).isoformat()
                                                                                     if have else "2026-11-30"))
            db.conn.execute("delete from cost_daily where date > ? and "
                            + ("record_type = ''" if q == "usage" else "record_type != ''"),
                            (D(2026, 12, have).isoformat() if have else "2026-11-30",))

    def r4(self, db, budget=100.0):
        cands, skipped = oc_rules.candidates(db.conn, END, budget)
        return find(cands, "R4"), [s for s in skipped if s["rule"] == "R4"]

    def test_other_charges_missing_for_the_month_gives_no_r4_and_lists_it_as_skipped(self):
        with helpers.workdir():
            db = Db()
            self.month(db, other_days=0)  # the re-review's repro: usage stored, the credit walk stopped by the cap
            self.assertAlmostEqual(oc_rules.month_to_date(db.conn, ("aws", "123456789012", "*", "*", USD), END), 200.0)
            got, skipped = self.r4(db)
            self.assertEqual(got, [])
            self.assertEqual(skipped, [{"rule": "R4", "provider": "aws", "account": "123456789012", "have_days": 0,
                                        "need_days": 20, "reason": "month_not_fetched"}])

    def test_usage_missing_for_some_days_gives_no_r4_either(self):
        with helpers.workdir():
            db = Db()
            self.month(db, usage_days=12)
            got, skipped = self.r4(db, budget=5.0)  # 12 x 10 - 20 x 9 < 5 reads as under budget: a false all-clear
            self.assertEqual(got, [])
            self.assertEqual([(s["have_days"], s["need_days"]) for s in skipped], [(12, 20)])

    def test_a_complete_month_still_fires_r4(self):
        with helpers.workdir():
            db = Db()
            self.month(db)
            got, skipped = self.r4(db, budget=19.0)  # the real month to date is 20
            self.assertEqual([(c["observed"], c["baseline"]) for c in got], [(20.0, 19.0)])
            self.assertEqual(skipped, [])
            self.assertEqual(self.r4(db, budget=20.0)[0], [])

    def test_no_budget_lists_no_r4_skip(self):
        with helpers.workdir():
            db = Db()
            self.month(db, other_days=0)
            self.assertEqual(self.r4(db, budget=None), ([], []))


class CurrencyAndCreditTests(unittest.TestCase):
    def test_two_currencies_never_mix(self):
        # One account billed in two currencies (the primary key has no currency, so the rows differ by service),
        # and a second account billed in EUR with the very same service and region as the first.
        other = "444455556666"
        with helpers.workdir():
            db = Db()
            db.weeks([40.0] * 8 + [50.0], currency="USD")                          # Amazon EC2: a rise, in USD
            db.weeks([40.0] * 9, service="Amazon S3", currency="EUR")                # same account, flat, in EUR
            db.weeks([40.0] * 8 + [50.0], currency="EUR", account=other)             # same series name, another account
            for d in range(1, 21):
                db.cost(D(2026, 12, d), 10.0, service="Amazon RDS", currency="USD")
                db.cost(D(2026, 12, d), 1.0, service="Amazon RDS", currency="EUR", region="eu-west-1")
            db.forecast(500.0, D(2026, 12, 20), currency="EUR")
            db.fetched(70)
            db.fetched(70, account=other)
            cands, _ = oc_rules.candidates(db.conn, END, 400.0)
            r1 = {(c["account"], c["currency"]): c for c in find(cands, "R1")}
            self.assertEqual(set(r1), {("123456789012", "USD"), (other, "EUR")})
            self.assertAlmostEqual(r1[("123456789012", "USD")]["baseline"], 40.0)
            self.assertAlmostEqual(r1[("123456789012", "USD")]["observed"], 50.0)
            # R4, per currency: USD has the month to date of the USD rows only and no forecast to add;
            # EUR has its own rows plus the EUR forecast.
            r4 = {(c["account"], c["currency"]): c for c in find(cands, "R4")}
            usd = oc_rules.numbers(db.conn, "R4", ("aws", "123456789012", "*", "*", "USD"), END, 400.0)
            eur = oc_rules.numbers(db.conn, "R4", ("aws", "123456789012", "*", "*", "EUR"), END, 400.0)
            ec2_s3_mtd = 50.0 + 40.0 + 40.0 / 7 * 6  # the last two weeks and the 6 days of December before them
            self.assertAlmostEqual(usd.observed, ec2_s3_mtd + 200.0)           # the EUR forecast of 500 is not in it
            self.assertAlmostEqual(eur.observed, 40.0 + 40.0 + 40.0 / 7 * 6 + 20.0 + 500.0)
            self.assertEqual(set(r4), {("123456789012", "EUR")})                # 324 USD is under 400; 644 EUR is over
            both, _ = oc_rules.candidates(db.conn, END, 300.0)  # now both currencies are over: two R4 candidates
            keys = [c["key"] for c in find(both, "R4")]
            self.assertEqual(sorted(keys), ["R4|aws|123456789012|*|*|EUR", "R4|aws|123456789012|*|*|USD"])
            self.assertEqual(len({c["id"] for c in both}), len(both))
            # The EUR key is the same whether or not USD fires: a standing finding is never re-keyed.
            self.assertEqual([c["key"] for c in find(cands, "R4")], ["R4|aws|123456789012|*|*|EUR"])
            self.assertTrue(all(c["key"].count("|") == (5 if c["rule"] == "R4" else 4) for c in both))
            sums = oc_rules.weekly_sums(db.conn, END, 9)
            self.assertEqual({s[4] for s in sums}, {"USD", "EUR"})
            # A "*" over the account sums one currency only.
            star_usd = oc_rules.numbers(db.conn, "R1", ("aws", "123456789012", "*", "*", "USD"), END, None)
            star_eur = oc_rules.numbers(db.conn, "R1", ("aws", "123456789012", "*", "*", "EUR"), END, None)
            self.assertAlmostEqual(star_eur.observed, 40.0 + 7 * 1.0)  # S3 (40) + RDS in eu-west-1 (7 days of 1)
            self.assertAlmostEqual(star_usd.observed, 50.0 + 70.0)     # EC2 (50) + RDS (7 days of 10)

    def test_credits_do_not_hide_usage(self):
        with helpers.workdir():
            db = Db()
            db.weeks([40.0] * 8 + [50.0])
            for k in range(70):
                db.cost(day(k), -100.0, category="Credit", record_type="Credit")
            db.fetched(70)
            cands, _ = oc_rules.candidates(db.conn, END, None)
            r1 = find(cands, "R1")
            self.assertEqual(len(r1), 1)
            self.assertAlmostEqual(r1[0]["observed"], 50.0)
            self.assertAlmostEqual(r1[0]["baseline"], 40.0)
            self.assertEqual([round(x, 6) for x in r1[0]["weekly"]], [40.0] * 8 + [50.0])


class NumbersAndKeysTests(unittest.TestCase):
    def test_numbers_same_for_candidates_and_verify(self):
        with helpers.workdir():
            db = Db()
            db.weeks([100.0, 107, 114, 121, 128, 135, 142, 150, 190], service="Amazon EC2")
            db.weeks([30.0] * 9, service="Amazon S3", region="eu-west-1")
            db.cost(day(1), 7.0, service="Amazon Kendra")
            for d in range(1, 21):
                db.cost(D(2026, 12, d), 0.1, service="Amazon S3", region="eu-west-1", category="Tax")
            db.forecast(55.5, D(2026, 12, 20))
            db.fetched(100)
            cands, _ = oc_rules.candidates(db.conn, END, 100.0)
            self.assertGreaterEqual(len({c["rule"] for c in cands}), 4)
            for c in cands:
                s = (c["provider"], c["account"], c["service"], c["region"], c["currency"])
                n = oc_rules.numbers(db.conn, c["rule"], s, END, 100.0)
                self.assertEqual((c["observed"], c["baseline"], c["delta"]), (n.observed, n.baseline, n.delta), c["key"])
            r2 = find(cands, "R2", service="Amazon EC2")[0]
            self.assertEqual(r2["baseline"], 107.0)  # the week 7 weeks before the last
            r1 = find(cands, "R1", service="Amazon EC2")[0]
            self.assertEqual(oc_rules.numbers(db.conn, "agent", (r1["provider"], r1["account"], r1["service"], r1["region"], USD), END, None)[:3],
                             (r1["observed"], r1["baseline"], r1["delta"]))

    def test_numbers_none_without_rows(self):
        with helpers.workdir():
            db = Db()
            self.assertIsNone(oc_rules.numbers(db.conn, "R1", SERIES, END, None))
            self.assertIsNone(oc_rules.numbers(db.conn, "R4", ("aws", "123456789012", "*", "*", USD), END, None))

    def test_history_days_stops_at_a_gap(self):
        with helpers.workdir():
            db = Db()
            db.fetched(30)
            db.conn.execute("delete from fetched_days where date = ?", (day(10).isoformat(),))
            self.assertEqual(oc_rules.history_days(db.conn, "aws", "123456789012", END), 10)
            self.assertEqual(oc_rules.history_days(db.conn, "aws", "111122223333", END), 0)

    def test_key_collision_keeps_the_larger_delta_and_says_so(self):
        with helpers.workdir():
            db = Db()
            db.weeks([40.0] * 8 + [60.0], service="Amazon A|B")   # delta 20
            db.weeks([40.0] * 8 + [90.0], service="Amazon A/B")   # delta 50: same key after the escape
            db.fetched(70)
            cands, skipped = oc_rules.candidates(db.conn, END, None)
            r1 = find(cands, "R1")
            self.assertEqual([(c["service"], round(c["delta"])) for c in r1], [("Amazon A/B", 50)])
            self.assertIn({"rule": "key_collision", "provider": "aws", "account": "123456789012",
                           "key": "R1|aws|123456789012|Amazon A/B|us-east-1", "dropped_rule": "R1",
                           "have_days": None, "need_days": None}, skipped)

    def test_key_escapes_pipe(self):
        self.assertEqual(oc_rules.make_key("R1", "aws", "1", "A|B", "us|east"), "R1|aws|1|A/B|us/east")
        a = oc_rules.make_id("R1|aws|1|S|r", "2026-12-20")
        self.assertRegex(a, r"^r1-[0-9a-f]{16}$")
        self.assertNotEqual(a, oc_rules.make_id("R1|aws|1|S|r", "2027-01-20"))  # a reopened finding gets a new id
        with helpers.workdir():
            db = Db()
            db.weeks([40.0] * 8 + [90.0], service="Amazon A|B")
            db.fetched(70)
            c = find(oc_rules.candidates(db.conn, END, None)[0], "R1")[0]
            self.assertEqual(c["key"], "R1|aws|123456789012|Amazon A/B|us-east-1")
            self.assertEqual(c["service"], "Amazon A|B")  # the field keeps the real name
            self.assertEqual(c["id"], oc_rules.make_id(c["key"], c["first_seen"]))


class AnomalyTests(unittest.TestCase):
    def test_r4_never_takes_an_anomaly(self):
        with helpers.workdir():
            db = Db()
            db.weeks([30.0] * 9, service="Amazon RDS", region="us-east-1")
            db.fetched(70)
            db.anomaly("a1", "2026-12-19", "2026-12-20", [{"Service": "Amazon RDS", "Region": "us-east-1"}], impact=42.5)
            cands, _ = oc_rules.candidates(db.conn, END, 1.0)  # a budget of 1: R4 fires, no R1-R3 rule does
            self.assertEqual([c["rule"] for c in cands], ["R4"])
            extra = oc_rules.match_anomalies(db.conn, cands, oc_rules.load_anomalies(db.conn), END)
            self.assertEqual(cands[0]["provider_signal"], "rule_only")
            self.assertEqual(cands[0]["anomaly_ids"], [])
            self.assertEqual([(c["rule"], c["service"], c["region"], c["anomaly_ids"], c["impact"]) for c in extra],
                             [("provider", "Amazon RDS", "us-east-1", ["a1"], 42.5)])

    def test_anomalies_merge_into_one_candidate(self):
        with helpers.workdir():
            db = Db()
            db.weeks([40.0] * 8 + [90.0])
            db.weeks([30.0] * 9, service="Amazon RDS")
            db.fetched(70)
            for aid in ("a1", "a2"):
                db.anomaly(aid, "2026-12-19", "2026-12-20", [{"Service": "Amazon EC2"}])
            for aid in ("b1", "b2"):
                db.anomaly(aid, "2026-12-19", "2026-12-20", [{"Service": "Amazon RDS"}])
            cands, _ = oc_rules.candidates(db.conn, END, None)
            extra = oc_rules.match_anomalies(db.conn, cands, oc_rules.load_anomalies(db.conn), END)
            self.assertEqual(find(cands, "R1")[0]["anomaly_ids"], ["a1", "a2"])
            self.assertEqual([c["anomaly_ids"] for c in extra], [["b1", "b2"]])

    def test_anomaly_agrees_and_provider_only(self):
        with helpers.workdir():
            db = Db()
            db.weeks([40.0] * 8 + [90.0], service="Amazon EC2", region="us-east-1")
            db.weeks([20.0] * 8 + [60.0], service="Amazon S3", region="eu-west-1")
            db.weeks([30.0] * 9, service="Amazon RDS", region="us-east-1")
            db.weeks([10.0] * 9, service="Amazon EC2", region="eu-west-1")
            db.fetched(70)
            db.anomaly("a1", "2026-12-18T00:00:00Z", None, [{"Service": "Amazon EC2", "Region": "us-east-1"}])
            db.anomaly("a2", "2026-12-10", "2026-12-12", [{"Service": "Amazon S3", "Region": "eu-west-1"}])   # over before the week
            db.anomaly("a3", "2026-12-19", "2026-12-20", [{"Service": "Amazon RDS", "Region": "us-east-1"}])  # no rule fired on RDS
            db.anomaly("a4", "2026-12-19", "2026-12-20", [{"Service": "Amazon S3"}])                          # region missing: matches S3
            db.anomaly("a5", "2026-12-20", "2026-12-20", [{"Service": "Amazon EC2", "Region": "eu-west-1"}])  # another region
            cands, _ = oc_rules.candidates(db.conn, END, None)
            anomalies = oc_rules.load_anomalies(db.conn)
            extra = oc_rules.match_anomalies(db.conn, cands, anomalies, END)
            sig = {c["service"]: c["provider_signal"] for c in cands if c["rule"] == "R1"}
            self.assertEqual(sig, {"Amazon EC2": "agrees", "Amazon S3": "agrees"})
            only = {(c["service"], c["region"]) for c in extra}
            self.assertEqual(only, {("Amazon RDS", "us-east-1"), ("Amazon EC2", "eu-west-1")})
            for c in extra:
                self.assertEqual((c["rule"], c["provider_signal"]), ("provider", "provider_only"))
                self.assertEqual(c["key"], oc_rules.make_key("provider", "aws", c["account"], c["service"], c["region"]))
            rds = [c for c in extra if c["service"] == "Amazon RDS"][0]
            self.assertAlmostEqual(rds["observed"], 30.0)
            self.assertAlmostEqual(rds["delta"], 0.0)
            self.assertEqual(len(rds["weekly"]), 9)

    def test_anomaly_without_rows_is_skipped_and_open_end_overlaps(self):
        with helpers.workdir():
            db = Db()
            db.weeks([40.0] * 8 + [90.0])
            db.fetched(70)
            db.anomaly("a1", "2026-11-01", None, [{"Service": "Amazon EC2", "Region": "us-east-1"}])      # still running
            db.anomaly("a2", "2026-12-20", "2026-12-20", [{"Service": "Nothing Here"}])                    # no rows
            db.anomaly("a3", "2026-12-20", "2026-12-20", [])                                               # no root cause: all of the account
            db.anomaly("a4", None, None, [{"Service": "Amazon EC2"}])                                      # no dates
            db.anomaly("a5", "2026-12-13", "2026-12-13", [{"Service": "Amazon EC2"}])                      # day before the week
            db.anomaly("a6", "2026-12-14", "2026-12-14", [{"Service": "Amazon EC2"}])                      # first day of the week
            cands, _ = oc_rules.candidates(db.conn, END, None)
            extra = oc_rules.match_anomalies(db.conn, cands, oc_rules.load_anomalies(db.conn), END)
            self.assertEqual([(c["service"], c["region"], c["anomaly_ids"]) for c in extra], [("*", "*", ["a3"])])
            self.assertEqual(find(cands, "R1")[0]["provider_signal"], "agrees")
        with helpers.workdir():
            db = Db()
            db.weeks([40.0] * 9)
            db.fetched(70)
            db.anomaly("a5", "2026-12-13", "2026-12-13", [{"Service": "Amazon EC2"}])
            db.anomaly("a6", "2026-12-14", "2026-12-14", [{"Service": "Amazon EC2"}])
            extra = oc_rules.match_anomalies(db.conn, [], oc_rules.load_anomalies(db.conn), END)
            self.assertEqual(len(extra), 1)  # a5 ended before the week; a6 is in it
            self.assertEqual(extra[0]["anomaly_ids"], ["a6"])

    def test_anomaly_of_another_account_does_not_match(self):
        with helpers.workdir():
            db = Db()
            db.weeks([40.0] * 8 + [90.0])
            db.fetched(70)
            db.anomaly("a1", "2026-12-18", None, [{"Service": "Amazon EC2", "Region": "us-east-1"}], account="111122223333")
            cands, _ = oc_rules.candidates(db.conn, END, None)
            self.assertEqual(oc_rules.match_anomalies(db.conn, cands, oc_rules.load_anomalies(db.conn), END), [])
            self.assertEqual(find(cands, "R1")[0]["provider_signal"], "rule_only")


if __name__ == "__main__":
    unittest.main()
