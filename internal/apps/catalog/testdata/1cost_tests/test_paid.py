import json
import os
import subprocess
import unittest

import helpers  # noqa: F401  (puts the scripts folder on sys.path, no bytecode)
import oc_aws
import oc_paid


class FakeRunner:
    """Stands in for subprocess.run: records every call, answers from a function."""

    def __init__(self, answer):
        self.answer = answer
        self.calls = []

    def __call__(self, argv, **kw):
        self.calls.append((list(argv), kw))
        code, out, err = self.answer(len(self.calls))
        return subprocess.CompletedProcess(argv, code, stdout=out, stderr=err)


def ok(obj):
    return lambda n: (0, json.dumps(obj).encode(), b"")


class CounterTests(unittest.TestCase):
    def test_stops_exactly_at_cap(self):
        runner = FakeRunner(lambda n: (0, json.dumps({"NextPageToken": "t%d" % n}).encode(), b""))
        counter = oc_paid.PaidCounter(3)
        with self.assertRaises(oc_paid.BudgetStop):
            oc_paid.pages(["ce", "get-cost-and-usage"], counter, "--next-page-token", "NextPageToken", 10, runner=runner)
        self.assertEqual(len(runner.calls), 3)
        self.assertEqual(counter.used, 3)

    def test_charge_refuses_before_the_request_over_cap(self):
        c = oc_paid.PaidCounter(1)
        c.charge()
        with self.assertRaises(oc_paid.BudgetStop):
            c.charge()
        self.assertEqual(c.used, 1)

    def test_cap_zero_allows_nothing(self):
        runner = FakeRunner(ok({}))
        with self.assertRaises(oc_paid.BudgetStop):
            oc_paid.run_aws(["ce", "x"], oc_paid.PaidCounter(0), runner=runner)
        self.assertEqual(runner.calls, [])

    def test_failed_call_still_counted(self):
        runner = FakeRunner(lambda n: (254, b"", b"boom"))
        counter = oc_paid.PaidCounter(5)
        with self.assertRaises(oc_paid.AwsError) as cm:
            oc_paid.run_aws(["ce", "x"], counter, runner=runner)
        self.assertEqual(counter.used, 1)
        self.assertEqual(cm.exception.code, 254)
        self.assertEqual(cm.exception.stderr_tail, "boom")

    def test_free_calls_never_charge(self):
        runner = FakeRunner(ok({"Account": "123456789012"}))
        out = oc_paid.run_aws(["sts", "get-caller-identity"], None, runner=runner)
        self.assertEqual(out, {"Account": "123456789012"})
        self.assertEqual(len(runner.calls), 1)


class DeadlineTests(unittest.TestCase):
    """A counter with a deadline refuses a charge once the step's time is nearly up; refusing is not counting."""

    def clock(self, now):
        return lambda: now[0]

    def test_charge_past_the_deadline_is_a_time_stop_and_is_not_counted(self):
        now = [0]
        c = oc_paid.PaidCounter(5, deadline=780, clock=self.clock(now))
        c.charge()
        now[0] = 780  # exactly the deadline still passes
        c.charge()
        now[0] = 781
        with self.assertRaises(oc_paid.TimeStop):
            c.charge()
        self.assertEqual(c.used, 2)

    def test_a_time_stop_is_a_budget_stop_and_oc_aws_still_exports_it(self):
        self.assertTrue(issubclass(oc_paid.TimeStop, oc_paid.BudgetStop))
        self.assertIs(oc_aws.TimeStop, oc_paid.TimeStop)

    def test_no_deadline_never_stops(self):
        c = oc_paid.PaidCounter(2, clock=lambda: 10 ** 9)
        c.charge()
        c.check_time()
        self.assertEqual(c.used, 1)

    def test_run_aws_starts_no_process_past_the_deadline(self):
        runner = FakeRunner(ok({}))
        c = oc_paid.PaidCounter(5, deadline=1, clock=lambda: 2)
        with self.assertRaises(oc_paid.TimeStop):
            oc_paid.run_aws(["ce", "x"], c, runner=runner)
        self.assertEqual((runner.calls, c.used), ([], 0))

    def test_the_step_deadline_leaves_room_for_one_call_and_slack(self):
        self.assertEqual(oc_paid.STEP_DEADLINE_SECONDS, 15 * 60 - 60 - 60)


class RunTests(unittest.TestCase):
    def test_argv_and_env(self):
        runner = FakeRunner(ok({}))
        oc_paid.run_aws(["ce", "get-anomalies", "--region", "us-east-1"], oc_paid.PaidCounter(1), runner=runner, timeout=7)
        argv, kw = runner.calls[0]
        self.assertEqual(argv, [oc_paid.AWS_CLI, "ce", "get-anomalies", "--region", "us-east-1", "--output", "json", "--no-paginate"])
        env = kw["env"]
        self.assertEqual(env["AWS_MAX_ATTEMPTS"], "1")
        self.assertEqual(env["AWS_RETRY_MODE"], "standard")
        self.assertEqual(env["AWS_PAGER"], "")
        self.assertEqual(kw["timeout"], 7)

    def test_env_keeps_the_parent_env(self):
        os.environ["ONECOST_TEST_MARK"] = "yes"
        self.addCleanup(os.environ.pop, "ONECOST_TEST_MARK", None)
        runner = FakeRunner(ok({}))
        oc_paid.run_aws(["sts", "get-caller-identity"], None, runner=runner)
        self.assertEqual(runner.calls[0][1]["env"]["ONECOST_TEST_MARK"], "yes")

    def test_default_cli_path(self):
        if "ONECOST_AWS_CLI" not in os.environ:
            self.assertEqual(oc_paid.AWS_CLI, "/usr/local/bin/aws")

    def test_stderr_tail_bounded(self):
        err = ("a" * 1000 + "THE-END").encode()
        runner = FakeRunner(lambda n: (1, b"", err))
        with self.assertRaises(oc_paid.AwsError) as cm:
            oc_paid.run_aws(["sts", "x"], None, runner=runner)
        tail = cm.exception.stderr_tail
        self.assertLessEqual(len(tail.encode("utf-8")), 400)
        self.assertTrue(tail.endswith("THE-END"))

    def test_stderr_tail_cut_inside_a_character_is_safe(self):
        err = ("é" * 500).encode("utf-8")  # 1000 bytes; a 400-byte cut may land mid-character
        runner = FakeRunner(lambda n: (1, b"", err))
        with self.assertRaises(oc_paid.AwsError) as cm:
            oc_paid.run_aws(["sts", "x"], None, runner=runner)
        self.assertLessEqual(len(cm.exception.stderr_tail.encode("utf-8")), 400)
        self.assertNotIn("�", cm.exception.stderr_tail)

    def test_stderr_invalid_utf8_is_replaced_not_raised(self):
        runner = FakeRunner(lambda n: (1, b"", b"bad \xff\xfe bytes"))
        with self.assertRaises(oc_paid.AwsError) as cm:
            oc_paid.run_aws(["sts", "x"], None, runner=runner)
        self.assertIn("bad", cm.exception.stderr_tail)

    def test_stdout_not_json_is_an_error(self):
        for out in (b"not json", b"[1, 2]", b"", b"\xff"):
            runner = FakeRunner(lambda n, out=out: (0, out, b""))
            with self.assertRaises(oc_paid.AwsError, msg=repr(out)):
                oc_paid.run_aws(["sts", "x"], None, runner=runner)

    def test_timeout_is_an_aws_error_and_counted(self):
        def runner(argv, **kw):
            raise subprocess.TimeoutExpired(argv, kw["timeout"])

        counter = oc_paid.PaidCounter(2)
        with self.assertRaises(oc_paid.AwsError):
            oc_paid.run_aws(["ce", "x"], counter, runner=runner)
        self.assertEqual(counter.used, 1)

    def test_missing_cli_is_an_aws_error(self):
        def runner(argv, **kw):
            raise FileNotFoundError(argv[0])

        with self.assertRaises(oc_paid.AwsError):
            oc_paid.run_aws(["sts", "x"], None, runner=runner)

    def test_a_launch_failure_is_an_aws_error_and_counted(self):
        for exc in (PermissionError("no"), FileNotFoundError("gone"), ValueError("embedded null byte")):
            def runner(argv, exc=exc, **kw):
                raise exc

            counter = oc_paid.PaidCounter(2)
            with self.assertRaises(oc_paid.AwsError, msg=repr(exc)):
                oc_paid.run_aws(["ce", "x"], counter, runner=runner)
            self.assertEqual(counter.used, 1, repr(exc))

    def test_ce_is_never_called_without_a_counter(self):
        runner = FakeRunner(ok({}))
        with self.assertRaises(ValueError):
            oc_paid.run_aws(["ce", "get-cost-and-usage"], None, runner=runner)
        with self.assertRaises(ValueError):
            oc_paid.pages(["ce", "get-anomalies"], None, "--next-page-token", "NextPageToken", 3, runner=runner)
        self.assertEqual(runner.calls, [])

    def test_other_free_services_still_run_without_a_counter(self):
        runner = FakeRunner(ok({}))
        for args in (["sts", "get-caller-identity"], ["cloudtrail", "lookup-events"], []):
            oc_paid.run_aws(args, None, runner=runner)
        self.assertEqual(len(runner.calls), 3)


class PagesTests(unittest.TestCase):
    def test_follows_the_token(self):
        def answer(n):
            body = {"n": n}
            if n < 3:
                body["NextPageToken"] = "tok%d" % n
            return 0, json.dumps(body).encode(), b""

        runner = FakeRunner(answer)
        counter = oc_paid.PaidCounter(10)
        got, complete = oc_paid.pages(["ce", "get-cost-and-usage"], counter, "--next-page-token", "NextPageToken", 10, runner=runner)
        self.assertTrue(complete)
        self.assertEqual([p["n"] for p in got], [1, 2, 3])
        self.assertEqual(counter.used, 3)
        self.assertNotIn("--next-page-token", runner.calls[0][0])
        a2 = runner.calls[1][0]
        self.assertEqual(a2[a2.index("--next-page-token") + 1], "tok1")
        a3 = runner.calls[2][0]
        self.assertEqual(a3[a3.index("--next-page-token") + 1], "tok2")

    def test_page_cap_reports_incomplete(self):
        runner = FakeRunner(lambda n: (0, json.dumps({"NextPageToken": "t"}).encode(), b""))
        got, complete = oc_paid.pages(["ce", "x"], oc_paid.PaidCounter(50), "--next-page-token", "NextPageToken", 2, runner=runner)
        self.assertFalse(complete)
        self.assertEqual(len(got), 2)
        self.assertEqual(len(runner.calls), 2)

    def test_last_page_at_the_cap_is_complete(self):
        def answer(n):
            return 0, json.dumps({"NextPageToken": "t"} if n < 2 else {}).encode(), b""

        got, complete = oc_paid.pages(["sts", "x"], None, "--next-page-token", "NextPageToken", 2, runner=FakeRunner(answer))
        self.assertTrue(complete)
        self.assertEqual(len(got), 2)

    def test_null_or_empty_token_ends_the_walk(self):
        for tok in (None, ""):
            runner = FakeRunner(lambda n, tok=tok: (0, json.dumps({"NextPageToken": tok}).encode(), b""))
            got, complete = oc_paid.pages(["sts", "x"], None, "--next-page-token", "NextPageToken", 5, runner=runner)
            self.assertTrue(complete)
            self.assertEqual(len(got), 1)

    def test_a_token_that_is_not_a_string_is_an_error_not_the_end(self):
        for tok in (5, True, False, 0, ["a"], {"a": 1}, 1.5):
            runner = FakeRunner(lambda n, tok=tok: (0, json.dumps({"NextPageToken": tok}).encode(), b""))
            counter = oc_paid.PaidCounter(5)
            with self.assertRaises(oc_paid.AwsError, msg=repr(tok)):
                oc_paid.pages(["ce", "x"], counter, "--next-page-token", "NextPageToken", 5, runner=runner)
            self.assertEqual(len(runner.calls), 1, repr(tok))

    def test_a_repeated_token_spins_only_to_max_pages_and_is_incomplete(self):
        runner = FakeRunner(lambda n: (0, json.dumps({"NextPageToken": "same"}).encode(), b""))
        counter = oc_paid.PaidCounter(50)
        got, complete = oc_paid.pages(["ce", "x"], counter, "--next-page-token", "NextPageToken", 4, runner=runner)
        self.assertFalse(complete)
        self.assertEqual(len(got), 4)
        self.assertEqual(counter.used, 4)

    def test_free_pages_never_charge(self):
        runner = FakeRunner(lambda n: (0, json.dumps({"NextToken": "t"} if n < 3 else {}).encode(), b""))
        got, complete = oc_paid.pages(["cloudtrail", "lookup-events"], None, "--next-token", "NextToken", 3, runner=runner)
        self.assertTrue(complete)
        self.assertEqual(len(got), 3)


class ConstantTests(unittest.TestCase):
    def test_limits(self):
        self.assertEqual(oc_aws.MAX_CE_PAGES, 10)
        self.assertEqual(oc_aws.MAX_TRAIL_PAGES, 3)

    def test_trail_regions_sorted_and_unique(self):
        self.assertEqual(list(oc_aws.TRAIL_REGIONS), sorted(set(oc_aws.TRAIL_REGIONS)))
        self.assertEqual(len(oc_aws.TRAIL_REGIONS), 34)

    def test_trail_regions_are_all_known_to_the_installed_cli(self):
        # The list was measured from AWS CLI 2.40.3 (the box image's). The CLI on the machine that runs this test is
        # whatever that machine has: a newer one knows regions the list does not have yet, and that is a reason to
        # add the region in a later app version, not a failed check of an unrelated change (an arm64 CI runner knew
        # one more region than the amd64 runner on the same commit). So only this direction is checked: every region
        # the app may call is a real one. A region the list lacks gets "no CloudTrail lookup" at run time.
        cli = os.path.realpath("/usr/local/bin/aws")
        path = os.path.join(os.path.dirname(cli), "awscli", "botocore", "data", "endpoints.json")
        if not os.path.isfile(path):
            self.skipTest("no AWS CLI endpoints.json at %s" % path)
        with open(path, encoding="utf-8") as f:
            data = json.load(f)
        regions = set()
        for part in data["partitions"]:
            if part.get("partition") == "aws":
                regions = set(part["regions"])
        self.assertTrue(regions)
        self.assertEqual(set(oc_aws.TRAIL_REGIONS) - regions, set())


if __name__ == "__main__":
    unittest.main()
