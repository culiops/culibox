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
import oc_detail
import oc_paid
from test_fetch import Base, BIG, CT, FAKE, D

PE = CT  # the period end every target carries
ACCOUNT = "123456789012"
S3 = "Amazon Simple Storage Service"
LAMBDA = "AWS Lambda"
EC2 = "Amazon Elastic Compute Cloud - Compute"
DETAIL_PY = os.path.join(helpers.SCRIPTS_DIR, "detail.py")
FIRST = PE - D(days=62)


def target(service=S3, region="us-east-1", period_end=PE, **over):
    t = {"key": "R1|aws|%s|%s|%s|USD" % (ACCOUNT, service, region), "provider": "aws", "account": ACCOUNT,
         "service": service, "region": region, "period_end": period_end.isoformat()}
    t.update(over)
    return t


def ev(i, **over):
    e = {"EventId": "id-%d" % i, "EventName": "RunInstances", "EventTime": "2026-12-18T10:00:00+00:00",
         "Username": "alice", "EventSource": "ec2.amazonaws.com", "ReadOnly": "false",
         "Resources": [{"ResourceType": "AWS::EC2::Instance", "ResourceName": "i-%d" % i}],
         "CloudTrailEvent": json.dumps({"readOnly": False, "userAgent": "x" * 500})}
    e.update(over)
    return e


def last_week(amount, base=1.0):
    """Daily amounts: base every day, amount on the 7 days ending PE."""
    return {(PE - D(days=i)).isoformat(): amount for i in range(7)}


class DetailBase(Base):
    def detail(self, targets, cap=BIG, deadline=None, **kw):
        self.now = getattr(self, "now", [0])
        self.counter = oc_paid.PaidCounter(cap, deadline=deadline, clock=lambda: self.now[0])
        self.slept = []
        kw.setdefault("sleep", self.slept.append)
        return oc_detail.detail(self.conn, self.counter, targets, today=CT + D(days=2), **kw)

    def late_after(self, calls, now=1000):
        """A runner that moves the deadline clock to `now` once it has made `calls` calls."""
        seen = [0]

        def runner(argv, **kw):
            seen[0] += 1
            if seen[0] >= calls:
                self.now[0] = now
            return subprocess.run(argv, **kw)
        return runner

    def trail(self):
        return [a for a in self.calls() if a[0] == "cloudtrail"]

    def sc(self, **over):
        self.scenario("quiet", **over)


class DetailTests(DetailBase):
    def test_one_ce_request_per_target(self):
        self.sc(ut={S3 + "|us-east-1": [{"usage_type": "USE1-TimedStorage-ByteHrs", "billed": 1.0}],
                    LAMBDA + "|eu-west-1": [{"usage_type": "EU-Request", "billed": 2.0}]})
        out = self.detail([target(), target(LAMBDA, "eu-west-1")])
        self.assertEqual(self.counter.used, 2)
        ce = self.calls("get-cost-and-usage")
        self.assertEqual(len(ce), 2)
        flt = json.dumps({"And": [{"Dimensions": {"Key": "SERVICE", "Values": [S3]}},
                                  {"Dimensions": {"Key": "REGION", "Values": ["us-east-1"]}},
                                  {"Dimensions": {"Key": "RECORD_TYPE", "Values": ["Usage", "DiscountedUsage", "SavingsPlanCoveredUsage"]}}]},
                         sort_keys=True, separators=(",", ":"))
        self.assertEqual(ce[0], ["ce", "get-cost-and-usage", "--region", "us-east-1", "--time-period",
                                 "Start=%s,End=%s" % (FIRST, PE + D(days=1)), "--granularity", "DAILY", "--metrics",
                                 "UnblendedCost", "--group-by", "Type=DIMENSION,Key=USAGE_TYPE", "--filter", flt,
                                 "--output", "json", "--no-paginate"])
        self.assertEqual([i["key"] for i in out["items"]], [target()["key"], target(LAMBDA, "eu-west-1")["key"]])
        self.assertEqual(out["items"][0]["usage_types"][0]["usage_type"], "USE1-TimedStorage-ByteHrs")
        self.assertEqual(out["items"][1]["usage_types"][0]["usage_type"], "EU-Request")
        self.assertEqual(self.q("select count(*) from usage_daily")[0][0], 2 * 63)
        self.assertEqual(self.q("select requests, usd from api_ledger where api = 'ce'"), [(2, 0.02)])

    def test_weekly_sums_and_delta(self):
        # 8 quiet weeks of 7 x 1.0 = 7.0, then a last week of 7 x 3.0 = 21.0; the median of the 8 is 7.0
        self.sc(ut=[{"usage_type": "A", "billed": 1.0, "days": last_week(3.0)}])
        (u,) = self.detail([target()])["items"][0]["usage_types"]
        self.assertEqual(u["weekly"], [7.0] * 8 + [21.0])
        self.assertEqual((u["delta"], u["currency"]), (14.0, "USD"))

    def test_week_edges_are_the_ones_oc_rules_uses(self):
        # one day in each week, at the week's last day (PE - 7k) and first day (PE - 7k - 6)
        days = {}
        for k in range(9):
            days[(PE - D(days=7 * k)).isoformat()] = 1.0
            days[(PE - D(days=7 * k + 6)).isoformat()] = 10.0
        self.sc(ut=[{"usage_type": "A", "billed": 0.0, "days": days}])
        (u,) = self.detail([target()])["items"][0]["usage_types"]
        self.assertEqual(u["weekly"], [11.0] * 9)

    def test_median_of_the_eight_prior_weeks(self):
        # prior weeks (oldest first): 1,2,3,4,5,6,7,100 -> median 4.5; last week 10 -> delta 5.5
        days = {}
        for k, v in zip(range(8, 0, -1), (1, 2, 3, 4, 5, 6, 7, 100)):
            days[(PE - D(days=7 * k)).isoformat()] = float(v)
        days[PE.isoformat()] = 10.0
        self.sc(ut=[{"usage_type": "A", "billed": 0.0, "days": days}])
        (u,) = self.detail([target()])["items"][0]["usage_types"]
        self.assertEqual(u["weekly"], [1.0, 2.0, 3.0, 4.0, 5.0, 6.0, 7.0, 100.0, 10.0])
        self.assertAlmostEqual(u["delta"], 5.5)

    def test_top_ten_by_delta_per_currency(self):
        rows = [{"usage_type": "U%02d" % i, "billed": 1.0, "days": last_week(1.0 + i)} for i in range(12)]
        rows += [{"usage_type": "EUR-only", "billed": 1.0, "currency": "EUR", "days": last_week(50.0)}]
        self.sc(ut=rows)
        uts = self.detail([target()])["items"][0]["usage_types"]
        self.assertEqual([(u["currency"], u["usage_type"]) for u in uts],
                         [("EUR", "EUR-only")] + [("USD", "U%02d" % i) for i in range(11, 1, -1)])
        self.assertEqual(len([u for u in uts if u["currency"] == "USD"]), 10)

    def test_budget_stop_keeps_earlier_items(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}], events=[ev(1)])
        out = self.detail([target(), target(LAMBDA, "eu-west-1"), target(EC2)], cap=1)
        a, b, c = out["items"]
        self.assertEqual(len(a["usage_types"]), 1)
        self.assertEqual(a["errors"], [])
        self.assertEqual(len(a["events"]), 1)
        for item in (b, c):
            self.assertEqual((item["usage_types"], item["events"]), ([], []))
            self.assertEqual(len(item["errors"]), 1)
            self.assertIn("cap of 1", item["errors"][0])
        self.assertEqual(self.counter.used, 1)
        self.assertEqual(len(self.calls("get-cost-and-usage")), 1)
        self.assertEqual(self.q("select count(*) from usage_daily where service = ?", LAMBDA)[0][0], 0)
        self.assertEqual(len(self.trail()), 1)  # the stopped items are not looked up either

    def test_budget_stop_mid_walk_stores_nothing_for_that_item(self):
        self.sc(page_groups=5, ut=[{"usage_type": "A", "billed": 1.0}])
        out = self.detail([target()], cap=3)
        self.assertEqual(self.counter.used, 3)
        self.assertEqual(self.q("select count(*) from usage_daily")[0][0], 0)
        self.assertEqual(out["items"][0]["usage_types"], [])
        self.assertEqual(len(out["items"][0]["errors"]), 1)

    def test_a_spent_cap_of_zero_makes_no_call(self):
        out = self.detail([target()], cap=0)
        self.assertEqual(self.calls(), [])
        self.assertEqual(len(out["items"][0]["errors"]), 1)

    def test_trail_never_charged(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}], events=[ev(i) for i in range(150)])
        out = self.detail([target(EC2, "us-east-1")], cap=1)
        self.assertEqual(self.counter.used, 1)  # one CE request; three CloudTrail pages are free
        self.assertEqual(len(self.trail()), 3)
        self.assertEqual(self.q("select requests from api_ledger"), [(1,)])
        self.assertEqual(len(out["items"][0]["events"]), 100)

    def test_trail_asks_with_the_window_source_and_page_size(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}], events=[ev(1)])
        self.detail([target(EC2, "eu-west-1")])
        self.assertEqual(self.trail(), [["cloudtrail", "lookup-events", "--region", "eu-west-1",
                                         "--start-time", "%sT00:00:00Z" % (PE - D(days=13)),
                                         "--end-time", "%sT00:00:00Z" % (PE + D(days=1)),
                                         "--lookup-attributes", "AttributeKey=EventSource,AttributeValue=ec2.amazonaws.com",
                                         "--max-results", "50", "--output", "json", "--no-paginate"]])

    def test_trail_waits_between_pages_only(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}], events=[ev(i) for i in range(120)])
        self.detail([target(EC2)])
        self.assertEqual(len(self.trail()), 3)
        self.assertEqual(self.slept, [0.6, 0.6])
        self.slept.clear()
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}], events=[ev(1)])
        self.detail([target(EC2)])
        self.assertEqual(self.slept, [])

    def test_trail_stops_at_three_pages(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}], events=[ev(i) for i in range(400)], trail_page_size=10)
        out = self.detail([target(EC2)])
        self.assertEqual(len(self.trail()), 3)
        self.assertEqual(len(out["items"][0]["events"]), 30)

    def test_unmapped_service_records_gap_line(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}])
        out = self.detail([target("Amazon Mystery Service")])
        item = out["items"][0]
        self.assertEqual(item["errors"], ["no CloudTrail event source known for Amazon Mystery Service"])
        self.assertEqual(len(item["usage_types"]), 1)
        self.assertEqual(self.trail(), [])

    def test_every_event_source_name_is_a_service_endpoint(self):
        for service, source in oc_detail.EVENT_SOURCES.items():
            self.assertRegex(source, r"^[a-z0-9-]+\.amazonaws\.com$", service)
        for name in (EC2, "EC2 - Other", S3, "Amazon Relational Database Service", LAMBDA, "Amazon DynamoDB",
                     "Amazon CloudFront", "Amazon Elastic Container Service", "Amazon Elastic Container Service for Kubernetes",
                     "Amazon ElastiCache", "AmazonCloudWatch", "Amazon Virtual Private Cloud"):
            self.assertIn(name, oc_detail.EVENT_SOURCES)

    def test_global_region_uses_us_east_1(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}], events=[ev(1)])
        for region in ("global", "NoRegion", ""):
            with self.subTest(region=region):
                open(self.log, "w").close()
                out = self.detail([target(S3, region)])
                (call,) = self.trail()
                self.assertEqual(call[call.index("--region") + 1], "us-east-1")
                self.assertEqual(len(out["items"][0]["events"]), 1)
                # the cost query still names the region the finding has
                ce = self.calls("get-cost-and-usage")[0]
                self.assertIn(json.dumps(region), ce[ce.index("--filter") + 1])

    def test_region_outside_the_list_is_not_looked_up(self):
        self.sc(ut={S3 + "|mars-north-1": [{"usage_type": "A", "billed": 1.0}]})
        out = self.detail([target(S3, "mars-north-1")])
        self.assertEqual(self.trail(), [])
        self.assertEqual(out["items"][0]["errors"], ["no CloudTrail lookup for region mars-north-1"])
        self.assertEqual(len(out["items"][0]["usage_types"]), 1)

    def test_event_fields_cut_and_capped(self):
        long = "x" * 500
        events = [ev(i, EventId=long, EventName=long, Username=long, EventSource=long,
                     Resources=[{"ResourceType": "T" * 300, "ResourceName": "N" * 300}] + [{"ResourceType": "A", "ResourceName": "r%d" % j} for j in range(40)])
                  for i in range(150)]
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}], events=events)
        (item,) = self.detail([target(EC2)])["items"]
        self.assertEqual(len(item["events"]), 100)
        e = item["events"][0]
        self.assertEqual(set(e), {"id", "name", "time", "user", "source", "read_only", "resources"})
        for k in ("id", "name", "user", "source"):
            self.assertEqual(e[k], "x" * 200)
        self.assertEqual(len(e["resources"]), 20)
        self.assertEqual(len(e["resources"][0]), 200)
        self.assertEqual(e["resources"][1], "A:r0")
        self.assertNotIn("userAgent", json.dumps(item))  # the raw CloudTrailEvent blob is dropped

    def test_event_fields_as_given(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}], events=[ev(1)])
        (item,) = self.detail([target(EC2)])["items"]
        self.assertEqual(item["events"], [{"id": "id-1", "name": "RunInstances", "time": "2026-12-18T10:00:00+00:00",
                                           "user": "alice", "source": "ec2.amazonaws.com", "read_only": False,
                                           "resources": ["AWS::EC2::Instance:i-1"]}])

    def test_read_only_from_either_place_or_null(self):
        blob = lambda v: json.dumps({"readOnly": v})  # noqa: E731
        events = [ev(1, ReadOnly="true"), ev(2, ReadOnly="false", CloudTrailEvent=blob(True)),
                  ev(3, ReadOnly=None, CloudTrailEvent=blob(True)), ev(4, ReadOnly=None, CloudTrailEvent=blob("false")),
                  ev(5, ReadOnly=None, CloudTrailEvent="not json"), ev(6, ReadOnly="maybe", CloudTrailEvent=None),
                  ev(7, ReadOnly=True), ev(8, EventTime=1766000000.5, Resources=None, Username=None)]
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}], events=events)
        got = self.detail([target(EC2)])["items"][0]["events"]
        self.assertEqual([e["read_only"] for e in got], [True, False, True, False, None, None, True, False])
        self.assertEqual((got[7]["time"], got[7]["user"], got[7]["resources"]), ("1766000000.5", None, []))

    def test_hostile_text_is_kept_as_plain_values(self):
        events = [ev(1, EventName="# heading\n[link](http://x) <b>", Username="a\nb")]
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}], events=events)
        (e,) = self.detail([target(EC2)])["items"][0]["events"]
        self.assertEqual((e["name"], e["user"]), ("# heading\n[link](http://x) <b>", "a\nb"))

    def test_no_targets_spends_nothing(self):
        self.assertEqual(self.detail([]), {"items": []})
        self.assertEqual((self.counter.used, self.calls()), (0, []))
        self.assertEqual(self.q("select count(*) from api_ledger")[0][0], 0)

    def test_service_and_region_with_quotes_and_bars_stay_one_value(self):
        odd = 'Odd "svc" | $(x) \'y\''
        self.sc(ut={odd + "|us-east-1": [{"usage_type": "A", "billed": 1.0}]})
        out = self.detail([target(odd)])
        self.assertEqual(len(out["items"][0]["usage_types"]), 1)
        ce = self.calls("get-cost-and-usage")[0]
        self.assertEqual(json.loads(ce[ce.index("--filter") + 1])["And"][0]["Dimensions"]["Values"], [odd])
        self.assertEqual(self.q("select distinct service from usage_daily"), [(odd,)])

    def test_incomplete_walk_stores_nothing_and_says_so(self):
        self.sc(page_groups=5, ut=[{"usage_type": "A", "billed": 1.0}], events=[ev(1)])
        item = self.detail([target(EC2)])["items"][0]
        self.assertEqual(self.counter.used, oc_aws.MAX_CE_PAGES)
        self.assertEqual(self.q("select count(*) from usage_daily")[0][0], 0)
        self.assertEqual(item["usage_types"], [])
        self.assertEqual(len(item["errors"]), 1)
        self.assertIn("more than 10 pages", item["errors"][0])
        self.assertEqual(len(item["events"]), 1)  # CloudTrail is free and independent

    def test_ce_error_on_one_target_continues_with_the_next(self):
        self.sc(ut={LAMBDA + "|eu-west-1": [{"usage_type": "B", "billed": 1.0}], S3 + "|us-east-1": [{"usage_type": "A", "billed": 1.0}]},
                ut_error={S3 + "|us-east-1": {"stderr": "An error occurred (DataUnavailableException): no data\nsecond line", "code": 254}})
        a, b = self.detail([target(), target(LAMBDA, "eu-west-1")])["items"]
        self.assertEqual(a["usage_types"], [])
        self.assertEqual(len(a["errors"]), 1)
        self.assertIn("DataUnavailableException", a["errors"][0])
        self.assertNotIn("second line", a["errors"][0])
        self.assertEqual(len(b["usage_types"]), 1)
        self.assertEqual(self.counter.used, 2)  # a failed call is still billed

    def test_trail_error_keeps_usage_types(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}], trail_error={"stderr": "An error occurred (ThrottlingException)", "code": 254})
        (item,) = self.detail([target(EC2)])["items"]
        self.assertEqual(len(item["usage_types"]), 1)
        self.assertEqual(item["events"], [])
        self.assertEqual(len(item["errors"]), 1)
        self.assertTrue(item["errors"][0].startswith("CloudTrail: "))
        self.assertEqual(self.counter.used, 1)

    def test_a_malformed_cost_answer_is_that_items_error(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}])
        real = oc_detail._parse_usage

        def bad(*a):
            raise oc_aws.bad_answer("test")
        oc_detail._parse_usage = bad
        self.addCleanup(setattr, oc_detail, "_parse_usage", real)
        (item,) = self.detail([target(EC2)])["items"]
        self.assertIn("cannot read", item["errors"][0])
        self.assertEqual(self.q("select count(*) from usage_daily")[0][0], 0)

    def test_rerun_replaces_the_listed_days_of_this_service_and_region_only(self):
        mine = (FIRST.isoformat(), "aws", ACCOUNT, S3, "us-east-1")
        old = (PE - D(days=100)).isoformat()
        with self.conn:
            self.conn.executemany("insert into usage_daily values (?, ?, ?, ?, ?, ?, ?, ?)", [
                mine + ("GONE", 9.0, "USD"),  # a listed day: replaced
                (old,) + mine[1:] + ("OLD", 9.0, "USD"),  # a day the answer does not list: kept
                (FIRST.isoformat(), "aws", ACCOUNT, S3, "eu-west-1", "OTHER-REGION", 9.0, "USD"),
                (FIRST.isoformat(), "aws", ACCOUNT, LAMBDA, "us-east-1", "OTHER-SERVICE", 9.0, "USD"),
                (FIRST.isoformat(), "aws", "111122223333", S3, "us-east-1", "OTHER-ACCOUNT", 9.0, "USD")])
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}])
        self.detail([target()])
        got = {r[0] for r in self.q("select usage_type from usage_daily")}
        self.assertEqual(got, {"A", "OLD", "OTHER-REGION", "OTHER-SERVICE", "OTHER-ACCOUNT"})
        self.detail([target()])  # again: no double rows
        self.assertEqual(self.q("select count(*) from usage_daily where usage_type = 'A'")[0][0], 63)

    def test_unreadable_targets_get_an_errors_line_and_cost_nothing(self):
        bad = [target(provider="gcp"), target(account="12"), target(service="*"), target(region="*"),
               target(period_end=PE, key="k-no-date") | {"period_end": "yesterday"}, {"key": "only-a-key"},
               "not a dict", {"no": "key"}]
        out = self.detail(bad)
        self.assertEqual(len(out["items"]), 6)
        for item in out["items"]:
            self.assertEqual(len(item["errors"]), 1)
            self.assertTrue(item["errors"][0].startswith("target not read: "), item["errors"])
        self.assertEqual(self.calls(), [])

    def test_a_clock_past_the_limit_stops_new_items(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}])
        ticks = iter([0, 0, oc_detail.TIME_LIMIT_SECONDS + 1])
        a, b = self.detail([target(), target(LAMBDA, "eu-west-1")], clock=lambda: next(ticks))["items"]
        self.assertEqual(len(a["usage_types"]), 1)
        self.assertIn("minutes of step time", b["errors"][0])
        self.assertEqual(self.counter.used, 1)

    def test_fit_drops_events_not_usage_types(self):
        events = [ev(i, Username="u" * 200, Resources=[{"ResourceType": "T", "ResourceName": "n" * 200}] * 20) for i in range(100)]
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}], events=events)
        out = self.detail([target(EC2)] * 3 + [target(S3)])
        from oc_io import encode, MAX_OUTPUT_BYTES
        self.assertGreater(len(encode(out)), MAX_OUTPUT_BYTES)
        out = oc_detail.fit(out)
        self.assertLessEqual(len(encode(out)), MAX_OUTPUT_BYTES)
        self.assertEqual(sum(len(i["usage_types"]) for i in out["items"]), 4)
        self.assertTrue(all("left out" in i["errors"][-1] for i in out["items"] if len(i["events"]) < 100))

    def test_items_carry_key_and_keys_and_a_long_key_is_not_cut(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}])
        long = "R1|aws|" + "k" * 400
        t = target(keys=[long, "R2|aws|x", "R3|aws|x"], key=long)
        (item,) = self.detail([t])["items"]
        self.assertEqual((item["key"], item["keys"]), (long, [long, "R2|aws|x", "R3|aws|x"]))
        (item,) = self.detail([target()])["items"]  # no keys given: the one key
        self.assertEqual(item["keys"], [item["key"]])
        (item,) = self.detail([target(provider="gcp", keys=["a", "b"], key="a")])["items"]
        self.assertEqual(item["keys"], ["a", "b"])

    def test_usage_type_is_cut_to_200(self):
        self.sc(ut=[{"usage_type": "U" * 300, "billed": 1.0}])
        (u,) = self.detail([target()])["items"][0]["usage_types"]
        self.assertEqual(u["usage_type"], "U" * 200)

    def test_a_deeply_nested_cloudtrail_blob_reads_as_null(self):
        deep = "[" * 100000 + "]" * 100000
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}], events=[ev(1, ReadOnly=None, CloudTrailEvent=deep)])
        (e,) = self.detail([target(EC2)])["items"][0]["events"]
        self.assertIsNone(e["read_only"])

    def test_access_denied_stops_further_cost_walks_but_not_cloudtrail(self):
        self.sc(ut_error={EC2 + "|us-east-1": {"stderr": "An error occurred (AccessDeniedException) when calling the GetCostAndUsage operation: not authorized", "code": 254}},
                events=[ev(1)])
        a, b, c = self.detail([target(EC2), target(S3), target(LAMBDA, "eu-west-1")])["items"]
        self.assertEqual(len(self.calls("get-cost-and-usage")), 1)
        self.assertEqual(self.counter.used, 1)
        self.assertIn("AccessDenied", a["errors"][0])
        for item in (b, c):
            self.assertEqual(item["usage_types"], [])
            self.assertEqual(len(item["errors"]), 1)
            self.assertIn("Cost Explorer refused access", item["errors"][0])
        self.assertEqual([len(i["events"]) for i in (a, b, c)], [1, 1, 1])
        self.assertEqual(len(self.trail()), 3)

    def test_deadline_refuses_a_cost_call_mid_walk(self):
        self.sc(page_groups=5, ut=[{"usage_type": "A", "billed": 1.0}], events=[ev(1)])
        out = self.detail([target(EC2), target(S3)], deadline=780, runner=self.late_after(2))
        a, b = out["items"]
        self.assertEqual(self.counter.used, 2)  # pages 1 and 2 were made; page 3 was refused and not counted
        self.assertEqual(self.q("select count(*) from usage_daily"), [(0,)])
        self.assertEqual((a["usage_types"], a["events"], b["usage_types"]), ([], [], []))
        self.assertIn("step time", a["errors"][0])
        self.assertIn("step time", b["errors"][0])
        self.assertEqual(self.trail(), [])
        self.assertEqual(self.q("select requests from api_ledger"), [(2,)])

    def test_deadline_refuses_a_cloudtrail_page_and_keeps_the_usage_types(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}], events=[ev(i) for i in range(120)])
        out = self.detail([target(EC2), target(S3)], deadline=780, runner=self.late_after(2))  # CE, trail page 1, then late
        a, b = out["items"]
        self.assertEqual(len(self.trail()), 1)
        self.assertEqual(len(a["usage_types"]), 1)
        self.assertEqual(a["events"], [])
        self.assertIn("step time", a["errors"][0])
        self.assertIn("step time", b["errors"][0])
        self.assertEqual(self.counter.used, 1)

    def test_a_deadline_before_the_first_cloudtrail_page_is_refused_too(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}], events=[ev(1)])
        (a,) = self.detail([target(EC2)], deadline=780, runner=self.late_after(1))["items"]
        self.assertEqual(self.trail(), [])
        self.assertEqual((len(a["usage_types"]), a["events"]), (1, []))
        self.assertIn("step time", a["errors"][0])

    def test_detail_fills_a_list_the_caller_owns(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}])
        mine = []
        out = self.detail([target(EC2)], items=mine)
        self.assertIs(out["items"], mine)
        self.assertEqual(len(mine), 1)


class UnexpectedTests(DetailBase):
    """Final review A I-2: detail is enrichment. Nothing one item holds may cost the week its report."""

    def answer_with(self, events=None, amount="1.0"):
        """A runner answering one usage-type page with `amount` (a JSON value) and one CloudTrail page of `events`."""
        def runner(argv, **kw):
            if "cloudtrail" in argv:
                body = {"Events": events if events is not None else []}
            else:
                body = {"ResultsByTime": [{"TimePeriod": {"Start": PE.isoformat()}, "Groups": [
                    {"Keys": ["BoxUsage"], "Metrics": {"UnblendedCost": {"Amount": amount, "Unit": "USD"}}}]}]}
            return subprocess.CompletedProcess(argv, 0, json.dumps(body).encode(), b"")
        return runner

    def test_a_resources_value_that_is_not_a_list_keeps_the_event(self):
        (item,) = self.detail([target(EC2)], runner=self.answer_with(events=[ev(1, Resources=5), ev(2, Resources={"a": 1})]))["items"]
        self.assertEqual([e["id"] for e in item["events"]], ["id-1", "id-2"])
        self.assertEqual([e["resources"] for e in item["events"]], [[], []])
        self.assertEqual(item["errors"], [])

    def test_a_huge_integer_amount_is_that_items_error_and_the_next_item_runs(self):
        out = self.detail([target(EC2), target(S3)], runner=self.answer_with(amount=10 ** 400))
        a, b = out["items"]
        self.assertTrue(a["errors"][0].startswith("usage types: Cost Explorer answered something this app cannot read"), a)
        self.assertEqual(a["usage_types"], [])
        self.assertTrue(b["errors"][0].startswith("usage types: "), b)  # the same answer for the second: it still ran
        self.assertEqual(self.counter.used, 2)

    def test_an_unexpected_error_on_one_item_is_its_errors_line_and_the_next_item_runs(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}], events=[ev(1)])
        real = oc_detail._events
        seen = []

        def boom(*a, **kw):
            seen.append(1)
            if len(seen) == 2:
                raise RuntimeError("a bug that names SECRET-TEXT")
            return real(*a, **kw)
        with mock.patch.object(oc_detail, "_events", boom):
            out = self.detail([target(EC2), target(S3), target(LAMBDA, "eu-west-1")])
        a, b, c = out["items"]
        self.assertEqual(len(b["usage_types"]), 1)  # what the item got before the failure stays
        self.assertEqual(b["errors"], ["drill-down failed on this item (RuntimeError)"])
        self.assertNotIn("SECRET", json.dumps(out))
        self.assertEqual(len(c["usage_types"]), 1)
        self.assertEqual(len(c["events"]), 1)
        self.assertEqual(self.counter.used, 3)
        self.assertEqual(self.q("select requests from api_ledger"), [(3,)])

    def test_a_budget_stop_still_ends_every_later_item(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}])
        a, b = self.detail([target(EC2), target(S3)], cap=1)["items"]
        self.assertEqual(len(a["usage_types"]), 1)
        self.assertTrue(b["errors"][0].startswith("drill-down stopped: "), b)


class ScriptTests(DetailBase):
    def put_candidates(self, targets):
        os.makedirs("in/candidates", exist_ok=True)
        with open("in/candidates/output.json", "w") as f:
            json.dump({"count": len(targets), "detail_targets": targets}, f)

    def run_detail(self, cap):
        env = dict(os.environ)
        env.pop("APP_PAID_AWS_PER_RUN", None)
        if cap is not None:
            env["APP_PAID_AWS_PER_RUN"] = str(cap)
        proc = subprocess.run([sys.executable, "-B", DETAIL_PY], env=env, capture_output=True, text=True, cwd=self.root)
        with open(os.path.join(self.root, "out", "output.json")) as f:
            return proc, json.load(f)

    def run_inproc(self, cap, **patches):
        """Run detail.py in this process (so a test can patch a module); returns (exit code or the raised error, output)."""
        stack = contextlib.ExitStack()
        with stack:
            stack.enter_context(mock.patch.dict(os.environ, {"APP_PAID_AWS_PER_RUN": str(cap)}))
            for name, value in patches.items():
                mod, attr = name.split("__")
                stack.enter_context(mock.patch.object({"oc_paid": oc_paid, "oc_detail": oc_detail}[mod], attr, value))
            try:
                runpy.run_path(DETAIL_PY, run_name="__main__")
                code = None
            except SystemExit as e:
                code = e.code
            except Exception as e:  # noqa: BLE001
                code = e
        with open(os.path.join(self.root, "out", "output.json")) as f:
            return code, json.load(f)

    def test_the_step_deadline_stops_the_first_paid_request(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}])
        self.put_candidates([target(EC2), target(S3)])
        code, out = self.run_inproc(5, oc_paid__STEP_DEADLINE_SECONDS=-1)
        self.assertEqual(code, 0)
        self.assertEqual(out["paid"], {"aws": 0})
        self.assertEqual(self.calls(), [])
        self.assertTrue(all("step time" in i["errors"][0] for i in out["items"]), out)

    def test_an_unexpected_error_keeps_the_items_built_and_writes_the_count(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}], events=[ev(1)])
        self.put_candidates([target(EC2), target(S3), target(LAMBDA, "eu-west-1")])
        real = oc_detail._events
        seen = []

        def boom(*a, **kw):
            seen.append(1)
            if len(seen) == 2:
                raise RuntimeError("a bug")
            return real(*a, **kw)
        code, out = self.run_inproc(9, oc_detail___events=boom)
        self.assertEqual(code, 0)  # one item's failure is that item's errors line (I-2)
        self.assertEqual(out["paid"], {"aws": 3})
        self.assertEqual(len(out["items"]), 3)
        self.assertEqual(out["items"][1]["errors"], ["drill-down failed on this item (RuntimeError)"])
        self.assertEqual(len(out["items"][0]["usage_types"]), 1)

    def test_an_error_outside_the_items_still_exits_0_with_what_was_built(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}])
        self.put_candidates([target(EC2), target(S3)])

        def boom(conn, counter, targets, items=None, **kw):
            items.append({"key": "k", "keys": ["k"], "usage_types": [], "events": [], "errors": []})
            counter.charge()
            raise RuntimeError("a bug that names SECRET-TEXT")
        code, out = self.run_inproc(5, oc_detail__detail=boom)
        self.assertEqual(code, 0)
        self.assertEqual(out["paid"], {"aws": 1})
        self.assertEqual([i["key"] for i in out["items"]], ["k"])
        self.assertNotIn("SECRET", json.dumps(out))

    def test_runs_the_chain_step_and_reports_paid(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}], events=[ev(1)])
        self.put_candidates([target(EC2), target(S3)])
        proc, out = self.run_detail(5)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(out["paid"], {"aws": 2})
        self.assertEqual([i["key"] for i in out["items"]], [target(EC2)["key"], target(S3)["key"]])
        self.assertEqual(len(out["items"][0]["usage_types"]), 1)

    def test_a_small_cap_is_exit_zero_with_errors_lines(self):
        self.sc(ut=[{"usage_type": "A", "billed": 1.0}])
        self.put_candidates([target(EC2), target(S3)])
        proc, out = self.run_detail(1)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(out["paid"], {"aws": 1})
        self.assertEqual(len(out["items"][1]["errors"]), 1)

    def test_no_targets_and_no_candidates_spend_nothing(self):
        self.put_candidates([])
        proc, out = self.run_detail(5)
        self.assertEqual((proc.returncode, out), (0, {"paid": {"aws": 0}, "items": []}))
        os.remove("in/candidates/output.json")
        os.rmdir("in/candidates")
        os.rmdir("in")
        proc, out = self.run_detail(5)
        self.assertEqual((proc.returncode, out), (0, {"paid": {"aws": 0}, "items": []}))
        self.assertEqual(self.calls(), [])

    def test_source_off_is_an_empty_output_without_a_count(self):
        self.put_candidates([target()])
        for cap in (None,):
            proc, out = self.run_detail(cap)
            self.assertEqual((proc.returncode, out), (0, {"items": []}))
        self.assertEqual(self.calls(), [])

    def test_an_unreadable_candidates_input_exits_2_with_a_zero_count(self):
        os.makedirs("in/candidates")
        with open("in/candidates/output.json", "w") as f:
            f.write('{"detail_targets": "nope"}')
        proc, out = self.run_detail(5)
        self.assertEqual(proc.returncode, 2)
        self.assertEqual(out, {"items": [], "paid": {"aws": 0}})
        self.assertIn("detail stopped", proc.stderr)


if __name__ == "__main__":
    unittest.main()
