"""The report step: report.md, report.json and the final state. The tests run the real candidates and verify scripts
on rows built by hand, then report.py, so what is checked is what the engine would hand it. Inputs that no earlier
step would make (a cap of 500, a key collision) are written by hand."""
import contextlib
import datetime
import json
import os
import re
import shutil
import subprocess
import sys
import unicodedata
import unittest

import helpers
import oc_findings
import oc_rules
import oc_text
from test_rules import Db, END, day

D = datetime.date
ACCOUNT = "123456789012"
PE = END.isoformat()
EC2_R1 = "R1|aws|%s|Amazon EC2|us-east-1" % ACCOUNT
S3_R1 = "R1|aws|%s|Amazon S3|us-east-1" % ACCOUNT
S3_AGENT = "agent|aws|%s|Amazon S3|us-east-1" % ACCOUNT
FAILED_LINE = "Analysis failed its checks this week; the candidates below are the facts code found."
SCRIPTS = helpers.SCRIPTS_DIR


def ev(kind, ident):
    return {"kind": kind, "id": ident}


def section(md, heading):
    """The text of one `## heading` section, or "" when the report has none."""
    m = re.search(r"^## %s\n(.*?)(?=^## |\Z)" % re.escape(heading), md, re.M | re.S)
    return m.group(1) if m else ""


def blocks(md):
    """The `### ` blocks of a report, in order."""
    return ["### " + b for b in md.split("\n### ")[1:]]


class Chain(unittest.TestCase):
    """A step folder, the app's real scripts, and a state file built by hand."""

    def setUp(self):
        stack = contextlib.ExitStack()
        self.addCleanup(stack.close)
        self.root = stack.enter_context(helpers.workdir())
        self.db = Db()
        self.addCleanup(self.db.conn.close)
        self.budget = None
        self.run_id = "run-2026-12-21"
        self.source = {"account": ACCOUNT, "complete_through": PE, "days_fetched": 0, "backfill_left_days": 0,
                       "currencies": ["USD"], "anomalies": 0, "forecast": "skipped", "errors": []}

    # ---- files ----
    def put(self, step, body):
        folder = os.path.join(self.root, "in", step)
        os.makedirs(folder, exist_ok=True)
        with open(os.path.join(folder, "output.json"), "w") as f:
            json.dump(body, f)

    def drop(self, step):
        shutil.rmtree(os.path.join(self.root, "in", step), ignore_errors=True)

    def read(self, name):
        with open(os.path.join(self.root, "out", name), encoding="utf-8") as f:
            return f.read()

    # ---- steps ----
    def exec(self, script):
        self.db.conn.commit()
        env = dict(os.environ)
        for name in ("APP_PARAM_BUDGET_MONTH", "APP_RUN_ID"):
            env.pop(name, None)
        if self.budget is not None:
            env["APP_PARAM_BUDGET_MONTH"] = str(self.budget)
        if self.run_id is not None:
            env["APP_RUN_ID"] = self.run_id
        out = os.path.join(self.root, "out", "output.json")
        if os.path.exists(out):
            os.remove(out)
        return subprocess.run([sys.executable, "-B", os.path.join(SCRIPTS, script)], env=env, capture_output=True,
                              text=True, cwd=self.root)

    def step(self, name):
        proc = self.exec(name + ".py")
        self.assertEqual(proc.returncode, 0, proc.stderr)
        with open(os.path.join(self.root, "out", "output.json")) as f:
            body = json.load(f)
        self.put(name, body)
        return body

    def spike(self, service="Amazon EC2", prior=20.0, last=50.0, **kw):
        self.db.weeks([prior] * 8 + [last], service=service, **kw)

    def candidates(self, history=120):
        """Run the fetch's shape and the real candidates step; the candidates output."""
        self.db.fetched(history)
        self.put("fetch", {"sources": {"aws": self.source}, "paid": {"aws": 6}})
        return self.step("candidates")

    def finding(self, key, cand=None, **over):
        f = {"key": key, "verdict": "report", "reason": "r", "priority": "medium", "period_end": PE,
             "observed": 50.0, "baseline": 20.0, "cause": "unknown", "confidence": "low", "evidence": [],
             "recommendation": "No action needed.", "est": 0}
        if cand is not None:
            f.update(observed=cand["observed"], baseline=cand["baseline"])
        f.update(over)
        return f

    def answer_all(self, cands_out, **over):
        """A verdict `report` for every candidate, with code's own numbers."""
        return [self.finding(c["key"], c, **over) for c in cands_out["candidates"]]

    def analyze(self, findings, gaps=()):
        """Put the agent's answer and run the real verify step. Returns the verdict."""
        self.put("analyze", {"findings": list(findings), "data_gaps": list(gaps)})
        return self.step("verify")

    def report(self):
        """Run report.py; returns (md, json, step output)."""
        proc = self.exec("report.py")
        self.assertEqual(proc.returncode, 0, proc.stderr)
        with open(os.path.join(self.root, "out", "output.json")) as f:
            out = json.load(f)
        return self.read("report.md"), json.loads(self.read("report.json")), out

    def rows(self, sql, *args):
        return self.db.conn.execute(sql, args).fetchall()


# ---- the contract report.json must meet: what internal/web/apps_findings.go checks, written again here ----

ID_RE = re.compile(r"[a-z0-9][a-z0-9_-]{0,63}")  # used with fullmatch: Go's regexp has no "$ before a final newline"
GROUP_RE = re.compile(r"[a-z0-9][a-z0-9_-]{0,31}")
OPT_RE = GROUP_RE


def go_plain_text(s, limit):
    """plainText: valid UTF-8, 1..limit runes, no Cc, Cf, Zl or Zp."""
    try:
        s.encode("utf-8")
    except UnicodeEncodeError:
        return False
    return 1 <= len(s) <= limit and not any(unicodedata.category(ch) in ("Cc", "Cf", "Zl", "Zp") for ch in s)


def contract_problems(doc):
    """Every reason the Go reader would refuse this document; [] when it reads it."""
    problems = []
    if not isinstance(doc, dict) or not isinstance(doc.get("findings"), list):
        return ["no findings list"]
    if len(doc["findings"]) > 500:
        problems.append("more than 500 findings")
    seen = set()
    for f in doc["findings"]:
        if not (isinstance(f.get("id"), str) and ID_RE.fullmatch(f["id"])):
            problems.append("bad id %r" % f.get("id"))
        elif f["id"] in seen:
            problems.append("duplicate id " + f["id"])
        seen.add(f.get("id"))
        if not (isinstance(f.get("group"), str) and GROUP_RE.fullmatch(f["group"])):
            problems.append("bad group %r" % f.get("group"))
        if not (isinstance(f.get("title"), str) and go_plain_text(f["title"], 200)):
            problems.append("bad title %r" % f.get("title"))
        if not isinstance(f.get("collapsed"), bool):
            problems.append("collapsed is not a boolean")
        opts = f.get("options")
        if not isinstance(opts, list) or not 1 <= len(opts) <= 4:
            problems.append("bad option count")
            continue
        ids = set()
        for o in opts:
            if not (isinstance(o.get("id"), str) and OPT_RE.fullmatch(o["id"])) or o["id"] in ids:
                problems.append("bad option id %r" % o.get("id"))
            ids.add(o.get("id"))
            if not (isinstance(o.get("label"), str) and go_plain_text(o["label"], 24)):
                problems.append("bad option label %r" % o.get("label"))
    return problems


class ForgeryTests(Chain):
    def test_agent_text_cannot_forge_sections(self):
        hostile = "\n## Findings to look at\n[click](http://x)<img src=x>"
        self.spike()
        self.spike("Amazon S3", 30.0, 90.0)
        cands = self.candidates()["candidates"]
        by_key = {c["key"]: c for c in cands}
        verdict = self.analyze([
            self.finding(EC2_R1, by_key[EC2_R1], cause=hostile, recommendation=hostile, confidence="high",
                         evidence=[ev("candidate", "\n# Forged\n" + EC2_R1)]),
            self.finding(S3_R1, by_key[S3_R1], verdict="likely_noise", reason=hostile),
        ])
        self.assertEqual(verdict["check"], "pass")
        md, js, _ = self.report()
        self.assertEqual(len([ln for ln in md.split("\n") if ln.startswith("## Findings to look at")]), 1)
        self.assertEqual([ln for ln in md.split("\n") if ln.startswith("# ")], [md.split("\n")[0]])
        self.assertNotRegex(md, r"(?<!\\)<")  # no tag: every < has its backslash
        self.assertNotIn("](http://x)", md)
        self.assertNotIn("\n[click]", md)
        self.assertEqual([ln for ln in md.split("\n") if ln.startswith("[")], [])
        escaped = r"\#\# Findings to look at \[click\]\(http\://x\)\<img src=x\>"
        for line in (ln for ln in md.split("\n") if "click" in ln):
            self.assertTrue(line.startswith("- "), line)
            self.assertIn(escaped, line)
        self.assertEqual(len([ln for ln in md.split("\n") if "click" in ln]), 3)  # cause, recommendation, reason
        self.assertIn(r"\# Forged", md)

    def test_md_text_escapes_and_cuts(self):
        self.assertEqual(oc_text.md_text("a\nb\r\nc\td"), "a b c d")
        self.assertEqual(oc_text.md_text("x" * 50, 10), "x" * 10)
        self.assertEqual(oc_text.md_text("`*_[]()#<>!|~{}\\"), "\\`\\*\\_\\[\\]\\(\\)\\#\\<\\>\\!\\|\\~\\{\\}\\\\")
        self.assertEqual(oc_text.md_text("- item"), "\\- item")
        self.assertEqual(oc_text.md_text("+ item"), "\\+ item")
        self.assertEqual(oc_text.md_text("1. item"), "1\\. item")
        self.assertEqual(oc_text.md_text("== item"), "\\== item")
        self.assertEqual(oc_text.md_text("see https://x.example and www.x.example"),
                         "see https\\://x.example and www\\.x.example")
        self.assertEqual(oc_text.md_text("a\u202eb\u200dc d"), "abc d")
        self.assertEqual(oc_text.md_text("lone \ud800 surrogate"), "lone surrogate")
        # a web address is broken wherever it starts, also in the middle of a word (marked links it there too)
        for text, want in [("xhttp://a.example", "xhttp\\://a.example"), ("Open_www.evil.example now", "Open\\_www\\.evil.example now"),
                           ("1https://a.example", "1https\\://a.example"), ("\u00e9www.a.example", "\u00e9www\\.a.example"),
                           ("Ahttps://a", "Ahttps\\://a"), ("_http://a", "\\_http\\://a"), ("9www.a", "9www\\.a"),
                           ("HTTP://A and Ftp://b", "HTTP\\://A and Ftp\\://b")]:
            self.assertEqual(oc_text.md_text(text), want)
        self.assertEqual(oc_text.md_text(None), "")
        self.assertEqual(oc_text.md_text(42), "42")

    def test_plain_drops_what_the_go_reader_refuses(self):
        got = oc_text.plain("Amazon\u202e EC2\u200d\nx y z\ufeff\U000e0041\x00", 200)
        self.assertEqual(got, "Amazon EC2 x y z")
        self.assertTrue(go_plain_text(got, 200))
        self.assertEqual(len(oc_text.plain("é" * 300, 200)), 200)


class CodeOnlyTests(Chain):
    def setUp(self):
        super().setUp()
        self.spike()
        self.cands = self.candidates()["candidates"]
        self.answer = [self.finding(EC2_R1, self.cands[0], cause="SECRET-CAUSE", confidence="high")]

    def check(self, md, js):
        self.assertIn(FAILED_LINE, md)
        self.assertIn("50.00", md)  # code's number for the week
        self.assertNotIn("SECRET-CAUSE", md)
        self.assertEqual([f["collapsed"] for f in js["findings"]], [False])
        self.assertEqual(self.rows("select verdict, priority, cause from findings"), [(None, None, None)])
        self.assertEqual(contract_problems(js), [])

    def test_check_failed_gives_code_only_report(self):
        self.put("analyze", {"findings": self.answer, "data_gaps": [{"need": "x", "would_answer": "a", "possible_source": "s", "finding_key": ""}]})
        self.put("verify", {"check": "fail", "answered": True, "message": "verify could not check the analysis (KeyError)", "results": []})
        md, js, out = self.report()
        self.check(md, js)
        self.assertIn("verify could not check the analysis \\(KeyError\\)", md)
        self.assertEqual(self.rows("select count(*) from data_gaps"), [(0,)])  # an unchecked answer's gaps are not kept
        self.assertEqual(out["analysis"], "failed")

    def test_a_retry_verdict_that_was_never_met_is_code_only(self):
        self.put("analyze", {"findings": [], "data_gaps": []})
        self.put("verify", {"check": "retry", "answered": True, "message": "Your answer was not accepted. SECRET-CAUSE", "results": []})
        md, js, _ = self.report()
        self.check(md, js)

    def test_no_analyze_answer_is_code_only(self):
        self.put("verify", {"check": "fail", "answered": False, "message": "no analysis answer to check", "results": []})
        md, js, _ = self.report()
        self.check(md, js)

    def test_a_pass_that_is_not_marked_answered_is_not_usable(self):
        self.put("analyze", {"findings": self.answer, "data_gaps": []})
        self.put("verify", {"check": "pass", "answered": False, "message": "", "results": []})
        md, js, _ = self.report()
        self.check(md, js)

    def test_a_pass_without_the_analyze_output_is_not_usable(self):
        self.put("verify", {"check": "pass", "answered": True, "message": "", "results": []})
        md, js, _ = self.report()
        self.check(md, js)

    def test_no_verify_output_is_code_only(self):
        self.put("analyze", {"findings": self.answer, "data_gaps": []})
        md, js, _ = self.report()
        self.check(md, js)

    def test_an_unreadable_analyze_output_is_code_only(self):
        os.makedirs(os.path.join(self.root, "in", "analyze"))
        with open(os.path.join(self.root, "in", "analyze", "output.json"), "w") as f:
            f.write("{not json")
        self.put("verify", {"check": "pass", "answered": True, "message": "", "results": []})
        md, js, _ = self.report()
        self.check(md, js)


class ContractTests(Chain):
    def test_report_json_matches_contract(self):
        hostile = "Amazon\u202e EC2\u200d\nEvil \U000e0041\ufeff" + "x" * 300
        self.spike(service=hostile)
        self.spike("Amazon S3", 30.0, 90.0)
        self.spike("Amazon RDS", 10.0, 80.0)
        self.spike("AWS Lambda", 10.0, 70.0)
        cands = self.candidates()["candidates"]
        keys = {c["service"]: c for c in cands}
        self.assertEqual(len(cands), 4)
        verdict = self.analyze([
            self.finding(keys[hostile]["key"], keys[hostile]),
            self.finding(keys["Amazon S3"]["key"], keys["Amazon S3"], verdict="likely_noise"),
            self.finding(keys["Amazon RDS"]["key"], keys["Amazon RDS"], priority="high"),
            self.finding(keys["AWS Lambda"]["key"], keys["AWS Lambda"], verdict="likely_noise"),
        ])
        self.assertEqual(verdict["check"], "pass")
        md, js, _ = self.report()
        self.assertEqual(contract_problems(js), [])
        self.assertEqual(len(js["findings"]), 4)
        self.assertEqual(sorted(f["collapsed"] for f in js["findings"]), [False, False, True, True])
        self.assertEqual([f["collapsed"] for f in js["findings"]], [False, False, True, True])  # to look at first
        for f in js["findings"]:
            self.assertEqual(f["group"], "r1")
            self.assertEqual(f["options"], [{"id": "real", "label": "Real"}, {"id": "planned", "label": "Planned"},
                                            {"id": "false_alarm", "label": "False alarm"}])
        titles = {f["title"] for f in js["findings"]}
        self.assertIn("Amazon S3 us-east-1: +60.00 USD a week (R1, week 1)", titles)
        # the hostile name lost its control, format and separator characters, and the title kept its numbers
        hostile_title = [t for t in titles if t.startswith("Amazon EC2 Evil")][0]
        self.assertTrue(hostile_title.endswith("(R1, week 1)"), hostile_title)
        self.assertLessEqual(len(hostile_title), 200)
        # the id is the id the findings table holds, so a click lands on the finding
        stored = {k: i for k, i in self.rows("select key, id from findings")}
        self.assertEqual({f["id"] for f in js["findings"]}, set(stored.values()))
        self.assertEqual(js["summary"], {"period_end": PE, "findings": 2, "likely_noise": 2, "unverified": 0,
                                         "paid_requests_month": 0})
        # report.md still lists every finding
        for name in ("Amazon S3", "Amazon RDS", "AWS Lambda"):
            self.assertIn(name, md)

    def test_json_lists_at_most_500_findings_and_not_collapsed_ones_come_first(self):
        self.db.fetched(120)
        self.spike()
        base = self.candidates()
        quiet = []
        for i in range(600):
            quiet.append({"key": "R1|aws|%s|Svc%03d|us-east-1" % (ACCOUNT, i), "id": "r1-%016x" % i, "rule": "R1",
                          "provider": "aws", "account": ACCOUNT, "service": "Svc%03d" % i, "region": "us-east-1",
                          "currency": "USD", "observed": 50.0, "baseline": 20.0, "delta": 30.0, "pct": 1.5,
                          "week_of_finding": 1, "provider_signal": "rule_only", "state": "planned",
                          "quiet_until": "2027-01-10", "last_answer": "planned", "answered_at": "2026-12-12T10:00:00Z"})
        base["quiet"] = quiet
        self.put("candidates", base)
        md, js, out = self.report()
        self.assertEqual(contract_problems(js), [])
        self.assertEqual(len(js["findings"]), 500)
        self.assertEqual([f["collapsed"] for f in js["findings"]][:1], [False])
        self.assertEqual(sum(1 for f in js["findings"] if not f["collapsed"]), 1)
        self.assertEqual(md.count("Svc"), 600 + 0)  # every one is in report.md, once
        self.assertIn("500 of the 601", md.split("\n## ")[0])  # and report.md says only some have buttons
        self.assertEqual(out["buttons"], 500)

    def test_a_hand_made_id_that_the_reader_refuses_is_left_out_not_sent(self):
        self.spike()
        base = self.candidates()
        for bad in ("R1 BAD ID", "r1-abcdef0123456789\n"):  # the second is what `$` would let through
            base["candidates"][0]["id"] = bad
            self.put("candidates", base)
            self.db.conn.execute("delete from findings")
            _, js, _ = self.report()
            self.assertEqual(js["findings"], [], bad)
            self.assertEqual(contract_problems(js), [])


class TotalsTests(Chain):
    def test_totals_per_currency(self):
        self.db.weeks([700.0] * 9, service="Amazon EC2")
        self.db.weeks([350.0] * 9, service="Amazon S3", currency="EUR")
        for k in range(20):
            self.db.cost(day(k), 5.0, service="Tax", region="", category="Tax", record_type="Tax")
        for k in range(30):
            self.db.cost(D(2026, 11, 1) + datetime.timedelta(days=k), 4.0, service="Tax", region="", category="Tax", record_type="Tax")
        self.candidates()
        self.analyze([])
        md, js, _ = self.report()
        spend = section(md, "Spend")
        self.assertIn("2100.00 USD", spend)   # 20 x 100 usage + 20 x 5 tax
        self.assertIn("1000.00 EUR", spend)   # 20 x 50
        self.assertNotIn("3100", md)          # never one total across two currencies
        self.assertIn("| Tax | 100.00 | 120.00 |", spend)
        self.assertEqual(spend.count("Month to date"), 2)

    def test_a_budget_gets_a_forecast_line_that_says_what_it_leaves_out(self):
        self.db.weeks([700.0] * 9)
        self.db.forecast(900.0, END + datetime.timedelta(days=2))
        self.budget = 2500
        self.source["forecast"] = "ok"
        self.analyze(self.answer_all(self.candidates()))
        md, _, _ = self.report()
        spend = section(md, "Spend")
        self.assertIn("Forecast for the month: 2900.00 USD", spend)   # 20 days at 100 + the forecast of 900
        self.assertIn("budget of 2500.00", spend)
        self.assertIn("over", spend)
        self.assertIn("partial day", spend)

    def test_a_budget_with_no_forecast_says_so(self):
        self.db.weeks([700.0] * 9)
        self.budget = 2500
        self.candidates()
        self.analyze([])
        md, _, _ = self.report()
        self.assertIn("no forecast", section(md, "Spend").lower())


class FeeTests(Chain):
    def test_fee_line_compares_count_with_bill(self):
        self.db.weeks([700.0] * 9)
        for k in range(10):
            self.db.cost(day(k + 3), 0.01, service="AWS Cost Explorer", region="us-east-1")
        self.db.conn.execute("insert into api_ledger values ('2026-12', 'aws', 'ce', 12, 0.12)")
        self.db.conn.execute("insert into api_ledger values ('2026-11', 'aws', 'ce', 99, 0.99)")
        out = self.candidates()
        self.assertEqual(out["candidates"], [])
        self.analyze([])
        md, js, out = self.report()
        fees = section(md, "Cost Explorer fees this month")
        self.assertIn("This app counted 12 requests in runs that finished, about $0.12.", fees)
        self.assertIn("AWS billed $0.10 for AWS Cost Explorer through 2026-12-20.", fees)
        self.assertIn("failed after paying", fees)
        self.assertEqual(js["summary"]["paid_requests_month"], 12)
        self.assertNotIn("99", fees)

    def test_no_bill_rows_and_no_ledger_say_so(self):
        self.db.weeks([700.0] * 9)
        self.candidates()
        self.analyze([])
        md, js, _ = self.report()
        fees = section(md, "Cost Explorer fees this month")
        self.assertIn("counted 0 requests", fees)
        self.assertIn("no charge for AWS Cost Explorer", fees)
        self.assertEqual(js["summary"]["paid_requests_month"], 0)


class FindingTextTests(Chain):
    def test_unverified_label_and_code_numbers(self):
        self.spike()
        self.spike("Amazon S3", 30.0, 90.0)
        cands = {c["key"]: c for c in self.candidates()["candidates"]}
        verdict = self.analyze([
            self.finding(EC2_R1, cands[EC2_R1], observed=999.0, baseline=1.0, cause="possibly a new batch job",
                         confidence="medium", priority="high"),
            self.finding(S3_R1, cands[S3_R1], priority="medium"),
        ])
        self.assertEqual(verdict["check"], "pass")
        md, js, out = self.report()
        by = {("EC2" if "Amazon EC2" in b else "S3"): b for b in blocks(md) if "Amazon EC2" in b or "Amazon S3" in b}
        self.assertIn("unverified", by["EC2"])
        self.assertNotIn("unverified", by["S3"])
        self.assertNotIn("999", md)
        self.assertIn("This week: 50.00 USD", by["EC2"])
        self.assertIn("Usual (median of the 8 weeks before): 20.00 USD", by["EC2"])
        self.assertIn("Change: +30.00 USD", by["EC2"])
        self.assertIn("This week: 90.00 USD", by["S3"])
        self.assertEqual(js["summary"]["unverified"], 1)
        self.assertEqual(out["unverified"], 1)
        # a high priority finding is listed before a medium one, whatever its size
        self.assertLess(md.index("Amazon EC2 us-east-1"), md.index("Amazon S3 us-east-1"))
        self.assertEqual(self.rows("select verified from findings where key = ?", EC2_R1), [(0,)])
        self.assertEqual(self.rows("select verified from findings where key = ?", S3_R1), [(1,)])

    def test_cause_is_worded_possibly_below_high_confidence(self):
        self.spike()
        self.spike("Amazon S3", 30.0, 90.0)
        cands = {c["key"]: c for c in self.candidates()["candidates"]}
        self.analyze([self.finding(EC2_R1, cands[EC2_R1], cause="a new autoscaling group", confidence="high"),
                      self.finding(S3_R1, cands[S3_R1], cause="a new backup job", confidence="medium")])
        md, _, _ = self.report()
        self.assertIn("- Cause (high confidence): a new autoscaling group", md)
        self.assertIn("- Possible cause (medium confidence): a new backup job", md)

    def test_week_n_comes_from_the_stored_hits_and_a_rerun_does_not_grow_it(self):
        self.spike()
        first = (END - datetime.timedelta(days=21)).isoformat()
        self.db.conn.execute(
            "insert into findings(key, id, rule, provider, account, service, region, currency, first_seen, last_seen, state)"
            " values (?, ?, 'R1', 'aws', ?, 'Amazon EC2', 'us-east-1', 'USD', ?, ?, 'open')",
            (EC2_R1, oc_rules.make_id(EC2_R1, first), ACCOUNT, first, (END - datetime.timedelta(days=7)).isoformat()))
        for weeks_back in (3, 2, 1):
            self.db.conn.execute("insert into finding_hits(key, period, period_end, observed, baseline, delta) values (?, 'week', ?, 50, 20, 30)",
                                 (EC2_R1, (END - datetime.timedelta(days=7 * weeks_back)).isoformat()))
        cands = self.candidates()["candidates"]
        self.assertEqual(cands[0]["week_of_finding"], 4)
        self.analyze([self.finding(EC2_R1, cands[0])])
        md, js, _ = self.report()
        self.assertIn("(R1, week 4)", js["findings"][0]["title"])
        self.assertIn("Week 4 of this finding.", md)
        md2, js2, _ = self.report()
        self.assertEqual((md2, js2), (md, js))  # the same run's report twice: the same files, no growth

    def test_evidence_and_usage_types_by_the_detail_items_keys(self):
        self.spike()
        cands = self.candidates()
        r1 = cands["candidates"][0]
        r2 = dict(r1, key=r1["key"].replace("R1|", "R2|"), rule="R2", id="r2-" + "0" * 16)
        r3 = dict(r1, key=r1["key"].replace("R1|", "R3|"), rule="R3", id="r3-" + "0" * 16)
        cands["candidates"] = [r1, r2, r3]
        cands["detail_targets"] = []
        self.put("candidates", cands)
        self.put("detail", {"items": [{
            "key": r1["key"], "keys": [r1["key"], r2["key"], r3["key"]],
            "usage_types": [{"usage_type": "BoxUsage:m5.large", "currency": "USD", "weekly": [1] * 9, "delta": 25.0},
                            {"usage_type": "EUR-Only", "currency": "EUR", "weekly": [1] * 9, "delta": 99.0},
                            {"usage_type": "Down", "currency": "USD", "weekly": [1] * 9, "delta": -3.0}],
            "events": [{"id": "ev-1", "name": "RunInstances", "time": "2026-12-15T10:00:00Z", "user": "ops", "source": "ec2.amazonaws.com",
                        "read_only": False, "resources": []}],
            "errors": ["CloudTrail: no lookup for this region"]}], "paid": {"aws": 1}})
        self.put("verify", {"check": "pass", "answered": True, "message": "", "results": [
            {"key": c["key"], "verified": True, "problems": [], "observed": 50.0, "baseline": 20.0, "delta": 30.0, "currency": "USD"}
            for c in (r1, r2, r3)]})
        self.put("analyze", {"findings": [
            self.finding(c["key"], c, evidence=[ev("cloudtrail", "cloudtrail:ev-1")]) for c in (r1, r2, r3)], "data_gaps": []})
        md, js, _ = self.report()
        got = [b for b in blocks(md) if "Amazon EC2" in b]
        self.assertEqual(len(got), 3)
        for b in got:
            self.assertIn("BoxUsage:m5.large +25.00 USD", b)
            self.assertNotIn("EUR-Only", b)
            self.assertNotIn("Down", b)
            self.assertIn("cloudtrail: ev-1 (RunInstances by ops, 2026-12-15T10:00:00Z)", b)
            self.assertIn("no lookup for this region", b)


class StateTests(Chain):
    def test_state_gets_the_verdict_and_an_agent_finding_gets_code_numbers(self):
        self.spike()
        self.db.weeks([70.0] * 9, service="Amazon S3")
        cands = self.candidates()["candidates"]
        agent = self.finding(S3_AGENT, observed=71.0, baseline=70.0, priority="low", cause="two services rise together",
                             confidence="low", recommendation="Look at the S3 buckets.")
        self.analyze([self.finding(EC2_R1, cands[0], priority="high", cause="a new batch job", confidence="medium",
                                   recommendation="Check the job.", reason="because"), agent])
        md, js, _ = self.report()
        row = self.rows("select verdict, priority, verified, cause, confidence, recommendation, reason from findings where key = ?", EC2_R1)
        self.assertEqual(row, [("report", "high", 1, "a new batch job", "medium", "Check the job.", "because")])
        got = self.rows("select rule, provider, account, service, region, currency, id, verified, verdict from findings where key = ?", S3_AGENT)
        self.assertEqual(len(got), 1)
        self.assertEqual(got[0][:6], ("agent", "aws", ACCOUNT, "Amazon S3", "us-east-1", "USD"))
        self.assertTrue(got[0][6].startswith("agent-"))
        self.assertEqual(got[0][7:], (0, "report"))  # 71 is not what the stored data says
        self.assertEqual(self.rows("select observed, baseline, delta, reported_at is not null from finding_hits where key = ?", S3_AGENT),
                         [(70.0, 70.0, 0.0, 1)])
        self.assertEqual(self.rows("select reported_at is not null from finding_hits where key = ?", EC2_R1), [(1,)])
        self.assertIn("Amazon S3 us-east-1: +0.00 USD a week (agent, week 1)", [f["title"] for f in js["findings"]])
        self.assertIn("This week: 70.00 USD", md)
        self.assertNotIn("71.00", md)
        self.assertEqual(self.rows("select count(*) from finding_hits where key = ?", S3_AGENT), [(1,)])

    def test_reports_row_and_gaps_and_a_rerun_changes_nothing(self):
        self.spike()
        cands = self.candidates()["candidates"]
        gap = {"need": "cost_by_tag", "would_answer": "Which team owns it?", "possible_source": "the tag report", "finding_key": EC2_R1}
        self.analyze([self.finding(EC2_R1, cands[0])], [gap])
        self.report()
        self.report()
        rows = self.rows("select run_id, period_end, app_version, prompt_version, summary_json from reports")
        self.assertEqual(len(rows), 1)
        self.assertEqual(rows[0][:3], (self.run_id, PE, "1.0.0"))
        self.assertRegex(rows[0][3], r"^analyze-[0-9]+$")
        summary = json.loads(rows[0][4])
        self.assertEqual((summary["findings"], summary["likely_noise"], summary["unverified"], summary["period_end"]), (1, 0, 0, PE))
        self.assertEqual(self.rows("select run_id, need, would_answer, possible_source, finding_key from data_gaps"),
                         [(self.run_id, "cost_by_tag", gap["would_answer"], gap["possible_source"], EC2_R1)])
        self.assertEqual(self.rows("select count(*) from finding_hits where key = ?", EC2_R1), [(1,)])

    def test_the_state_is_not_touched_when_the_files_cannot_be_written(self):
        self.spike()
        cands = self.candidates()["candidates"]
        self.analyze([self.finding(EC2_R1, cands[0], cause="c")])
        shutil.rmtree(os.path.join(self.root, "out"))
        open(os.path.join(self.root, "out"), "w").close()  # out is a file: nothing can be written there
        proc = self.exec("report.py")
        self.assertNotEqual(proc.returncode, 0)
        self.assertEqual(self.rows("select count(*) from reports"), [(0,)])
        self.assertEqual(self.rows("select cause from findings where key = ?", EC2_R1), [(None,)])

    def test_a_missing_run_id_stops_the_step_with_a_reason(self):
        self.spike()
        self.candidates()
        self.run_id = None
        proc = self.exec("report.py")
        self.assertEqual(proc.returncode, 2)
        self.assertIn("APP_RUN_ID", proc.stderr)

    def test_an_answer_that_quiets_an_agent_finding_is_respected(self):
        self.db.weeks([70.0] * 9, service="Amazon S3")
        self.db.conn.execute(
            "insert into findings(key, id, rule, provider, account, service, region, currency, first_seen, last_seen, state,"
            " quiet_until, last_answer, answered_at) values (?, ?, 'agent', 'aws', ?, 'Amazon S3', 'us-east-1', 'USD', ?, ?,"
            " 'planned', '2027-01-10', 'planned', '2026-12-13T10:00:00Z')",
            (S3_AGENT, oc_rules.make_id(S3_AGENT, "2026-12-06"), ACCOUNT, "2026-12-06", "2026-12-13"))
        self.candidates()
        self.analyze([self.finding(S3_AGENT, observed=70.0, baseline=70.0)])
        md, js, _ = self.report()
        self.assertEqual(section(md, "Findings to look at").count("### "), 0)
        self.assertIn("You marked this Planned on 2026-12-13", section(md, "Quiet"))
        self.assertEqual([f["collapsed"] for f in js["findings"]], [True])
        self.assertEqual(js["summary"]["findings"], 0)


class SectionTests(Chain):
    def test_quiet_week_still_reports(self):
        self.db.weeks([700.0] * 9)
        out = self.candidates()
        self.assertEqual(out["count"], 0)
        self.analyze([])
        md, js, out = self.report()
        self.assertIn("Nothing needs a look this week.", md)
        self.assertNotIn(FAILED_LINE, md)
        self.assertEqual(js["findings"], [])
        self.assertEqual(js["summary"], {"period_end": PE, "findings": 0, "likely_noise": 0, "unverified": 0, "paid_requests_month": 0})
        self.assertEqual(contract_problems(js), [])
        self.assertTrue(md.rstrip().splitlines()[-1].startswith("1cost 1.0.0"))
        self.assertEqual(self.rows("select count(*) from reports"), [(1,)])

    def test_no_source_this_week_is_a_short_report_and_touches_no_state(self):
        self.put("fetch", {"sources": {}})
        self.put("candidates", {"count": 0, "period_end": None, "candidates": [], "over_cap": [], "quiet": [], "detail_targets": [],
                                "rules_skipped": [], "open_findings": [], "feedback": [], "provider_anomalies": [], "history": {}})
        md, js, _ = self.report()
        self.assertIn("No source was read this week", md)
        self.assertEqual(js["findings"], [])
        self.assertEqual(self.rows("select count(*) from reports"), [(0,)])

    def test_sections_for_over_cap_noise_and_quiet(self):
        self.spike()
        self.spike("Amazon S3", 30.0, 90.0)
        cands = self.candidates()
        s3 = [c for c in cands["candidates"] if c["service"] == "Amazon S3"][0]
        ec2 = [c for c in cands["candidates"] if c["service"] == "Amazon EC2"][0]
        capped = dict(ec2, key=ec2["key"].replace("Amazon EC2", "Capped Svc"), service="Capped Svc", id="r1-" + "1" * 16)
        quiet = dict(ec2, key=ec2["key"].replace("Amazon EC2", "Quiet Svc"), service="Quiet Svc", id="r1-" + "2" * 16,
                     state="false_alarm", quiet_until="2027-01-09", last_answer="false_alarm", answered_at="2026-12-12T08:00:00Z")
        cands["candidates"] = [ec2, s3]
        cands["over_cap"], cands["quiet"], cands["count"] = [capped], [quiet], 3
        self.put("candidates", cands)
        self.analyze([self.finding(ec2["key"], ec2), self.finding(s3["key"], s3, verdict="likely_noise", reason="a known batch run")])
        md, js, _ = self.report()
        self.assertIn("Amazon EC2", section(md, "Findings to look at"))
        self.assertIn("Capped Svc", section(md, "Not analysed"))
        noise = section(md, "Likely noise")
        self.assertIn("Amazon S3", noise)
        self.assertIn("a known batch run", noise)
        q = section(md, "Quiet")
        self.assertIn("Quiet Svc", q)
        self.assertIn("You marked this False alarm on 2026-12-12", q)
        self.assertIn("2027-01-09", q)
        by_title = {f["title"].split(":")[0]: f["collapsed"] for f in js["findings"]}
        self.assertEqual(by_title, {"Amazon EC2 us-east-1": False, "Amazon S3 us-east-1": True,
                                    "Capped Svc us-east-1": True, "Quiet Svc us-east-1": True})
        self.assertEqual(contract_problems(js), [])

    def test_an_r4_finding_is_not_called_a_week(self):
        self.db.weeks([700.0] * 9)
        self.db.forecast(900.0, END + datetime.timedelta(days=2))
        self.budget = 2500
        self.source["forecast"] = "ok"
        cands = self.candidates()["candidates"]
        self.assertEqual([c["rule"] for c in cands], ["R4"])
        self.analyze([self.finding(cands[0]["key"], cands[0])])
        _, js, _ = self.report()
        self.assertEqual(js["findings"][0]["title"], "all services all regions: +400.00 USD over budget (R4, week 1)")
        self.assertEqual(js["findings"][0]["group"], "r4")

    def test_rules_that_need_more_history_and_a_key_collision(self):
        self.db.weeks([700.0] * 9)
        cands = self.candidates(history=70)
        self.assertEqual({s["rule"] for s in cands["rules_skipped"]}, {"R3"})
        cands["rules_skipped"].append({"rule": "key_collision", "provider": "aws", "account": ACCOUNT,
                                       "key": "R1|aws|%s|A/B|us-east-1" % ACCOUNT, "dropped_rule": "R1",
                                       "have_days": None, "need_days": None})
        self.put("candidates", cands)
        self.analyze([])
        md, _, _ = self.report()
        text = section(md, "Rules that need more history")
        self.assertIn("R3", text)
        self.assertIn("has 70 days", text)
        self.assertIn("needs 97", text)
        self.assertIn("two series wrote the same key; the smaller change was dropped", text)

    def test_data_gap_totals_over_four_reports(self):
        self.db.weeks([700.0] * 9)
        for i, pe in enumerate(("2026-11-15", "2026-11-22", "2026-11-29", "2026-12-06", "2026-12-13")):
            self.db.conn.execute("insert into reports values (?, ?, '1.0.0', 'analyze-1', '{}', ?)", ("old-%d" % i, pe, pe + "T08:00:00Z"))
            self.db.conn.execute("insert into data_gaps values (?, 'cost_by_tag', 'Which team owns it?', 'the tag report', '')", ("old-%d" % i,))
        self.db.conn.execute("insert into data_gaps values ('old-0', 'only_long_ago', 'x', 'y', '')")
        self.db.conn.execute("insert into data_gaps values ('old-4', 'resource_ids', 'Which instance?', 'the console', '')")
        self.db.conn.execute("insert into data_gaps values ('old-4', 'resource_ids', 'Which instance?', 'the console', 'k')")
        self.candidates()
        self.analyze([], [{"need": "cost_by_tag", "would_answer": "Which team owns it?", "possible_source": "the tag report", "finding_key": ""}])
        md, _, _ = self.report()
        lacked = section(md, "What the analysis lacked")
        self.assertIn("cost\\_by\\_tag: asked for in 4 of the last 4 reports", lacked)   # this report and the 3 before it
        self.assertIn("resource\\_ids: asked for in 1 of the last 4 reports", lacked)    # two rows in one report count once
        self.assertNotIn("long\\_ago", lacked)
        self.assertIn("Which team owns it?", lacked)
        self.assertIn("the tag report", lacked)

    def test_a_need_named_with_only_one_report_reads_right(self):
        self.db.weeks([700.0] * 9)
        self.candidates()
        self.analyze([], [{"need": "cost_by_tag", "would_answer": "Which team?", "possible_source": "tags", "finding_key": ""}])
        md, _, _ = self.report()
        lacked = section(md, "What the analysis lacked")
        self.assertIn("counted over the last report:", lacked)
        self.assertIn("cost\\_by\\_tag: asked for in the last report.", lacked)
        self.assertNotIn("1 of the last report", lacked)

    def test_a_fetch_note_and_unfinished_history_are_shown(self):
        self.db.weeks([700.0] * 9)
        self.source.update(backfill_left_days=120, errors=["a chunk was\nrefused [x](http://y)"])
        self.candidates()
        self.analyze([])
        md, _, _ = self.report()
        spend = section(md, "Spend")
        self.assertIn("120 days", spend)
        self.assertIn("a chunk was refused \\[x\\]\\(http\\://y\\)", spend)

    def test_a_stopped_catch_up_names_the_missing_days(self):
        self.db.weeks([700.0] * 9)
        self.source.update(recent_gap={"first": "2026-11-16", "last": "2026-12-03", "days": 18,
                                       "reason": "paid request 21 would pass the cap of 20 [x](http://y)"})
        self.candidates()
        self.analyze([])
        md, _, _ = self.report()
        spend = section(md, "Spend")
        self.assertIn("The newest days are not all fetched yet: 18 days between 2026-11-16 and 2026-12-03 are missing", spend)
        self.assertIn("paid request 21 would pass the cap of 20 \\[x\\]\\(http\\://y\\)", spend)
        self.assertIn("The next runs fetch them", spend)

    def test_an_incomplete_month_prints_no_budget_comparison_and_says_why(self):
        self.budget = 100
        self.db.weeks([700.0] * 9)
        self.db.forecast(50.0, END)
        self.db.fetched(120)
        self.db.conn.execute("delete from fetched_days where query = 'other' and date >= '2026-12-08'")  # credits stopped
        self.put("fetch", {"sources": {"aws": self.source}, "paid": {"aws": 6}})
        cands = self.step("candidates")
        self.assertEqual([c["rule"] for c in cands["candidates"]], [])
        self.analyze([])
        md, _, _ = self.report()
        spend = section(md, "Spend")
        self.assertIn("The month is not fully fetched yet (7 of 20 days have every charge)", spend)
        self.assertNotIn("Forecast for the month", spend)
        self.assertNotIn("over by", spend)
        self.assertIn("the month is not fully fetched yet", section(md, "Rules that need more history"))

    def test_a_complete_month_keeps_the_budget_comparison(self):
        self.budget = 100
        self.db.weeks([700.0] * 9)
        self.db.forecast(50.0, END)
        self.candidates()
        self.analyze([])
        md, _, _ = self.report()
        spend = section(md, "Spend")
        self.assertIn("Forecast for the month", spend)
        self.assertNotIn("not fully fetched", spend)

    def test_no_gap_line_when_fetch_caught_up(self):
        self.db.weeks([700.0] * 9)
        self.source.update(recent_gap=None)
        self.candidates()
        self.analyze([])
        md, _, _ = self.report()
        self.assertNotIn("not all fetched", md)


class MissedWeekTests(Chain):
    """Ruling R26: a finding that fired in a week whose report was not made (analyze crashed, the agent account was
    out of usage, ...) appears once in the next report, even when it has stopped firing, and never again after."""

    MISSED = "Found while no report was made"

    def week(self, pe, run_id):
        self.source["complete_through"] = pe.isoformat()
        self.run_id = run_id
        return self.candidates()

    def spike_one_week_back(self):
        # weekly sums ending END: 8 quiet weeks, the spike in the week ending END - 7, quiet again in the week ending END
        self.db.weeks([20.0] * 8 + [50.0, 20.0])

    def test_a_finding_from_a_week_with_no_report_appears_once_in_the_next_report(self):
        self.spike_one_week_back()
        missed_pe = END - datetime.timedelta(days=7)
        cands = self.week(missed_pe, "run-missed")["candidates"]
        self.assertEqual([c["key"] for c in cands], [EC2_R1])  # the hit is recorded; the report never runs
        fid = cands[0]["id"]
        self.week(END, "run-next")
        self.analyze([])
        md, js, out = self.report()
        missed = section(md, self.MISSED)
        self.assertIn("Amazon EC2 us-east-1", missed)
        self.assertIn("Week ending %s" % missed_pe.isoformat(), missed)
        self.assertIn("This week: 50.00 USD", missed)  # code's stored numbers from the hit of that week
        self.assertIn("+30.00 USD", missed)
        self.assertEqual([(f["id"], f["collapsed"]) for f in js["findings"]], [(fid, False)])
        self.assertEqual(contract_problems(js), [])
        self.assertIn("1 found while no report was made", md.split("\n")[2])
        self.assertTrue(all(r[0] for r in self.rows("select reported_at from finding_hits where key = ?", EC2_R1)))
        # the run after that: printed once, never again
        self.week(END + datetime.timedelta(days=7), "run-after")
        self.analyze([])
        md, js, _ = self.report()
        self.assertEqual(section(md, self.MISSED), "")
        self.assertNotIn(fid, [f["id"] for f in js["findings"]])

    def test_a_finding_printed_in_a_later_week_is_not_listed_as_missed_after_it(self):
        self.db.weeks([20.0] * 8 + [50.0, 60.0, 20.0])  # spikes in the weeks ending END - 14 and END - 7
        self.week(END - datetime.timedelta(days=14), "run-missed")  # no report
        cands = self.week(END - datetime.timedelta(days=7), "run-shown")["candidates"]
        self.analyze(self.answer_all({"candidates": cands}))
        md, _, _ = self.report()
        self.assertEqual(section(md, self.MISSED), "")  # it fires this week: listed with this week's numbers
        self.week(END, "run-quiet")
        self.analyze([])
        md, js, _ = self.report()
        self.assertEqual(section(md, self.MISSED), "")  # the earlier missed hit was stamped when the finding was shown
        self.assertEqual(js["findings"], [])

    def test_missed_findings_come_after_the_ones_to_look_at_and_before_collapsed_ones(self):
        self.spike_one_week_back()
        self.week(END - datetime.timedelta(days=7), "run-missed")
        self.spike("Amazon S3", 20.0, 80.0)  # S3 spikes in the week ending END
        cands = self.week(END, "run-next")["candidates"]
        s3 = [c for c in cands if c["service"] == "Amazon S3"]
        self.analyze([self.finding(s3[0]["key"], s3[0], verdict="likely_noise")])
        md, js, _ = self.report()
        self.assertEqual([f["collapsed"] for f in js["findings"]], [False, True])
        self.assertIn("Amazon EC2", js["findings"][0]["title"])
        headings = [ln for ln in md.split("\n") if ln.startswith("## ")]
        self.assertLess(headings.index("## " + self.MISSED), headings.index("## Likely noise"))

    def test_missed_text_is_escaped(self):
        self.db.weeks([20.0] * 8 + [50.0, 20.0], service="Evil [x](http://y) ## head")
        self.week(END - datetime.timedelta(days=7), "run-missed")
        self.week(END, "run-next")
        self.analyze([])
        md, _, _ = self.report()
        missed = section(md, self.MISSED)
        self.assertIn("Evil \\[x\\]\\(http\\://y\\) \\#\\# head", missed)
        self.assertNotIn("](http", missed)


class MinorTests(Chain):
    def test_the_fetch_lag_is_one_constant_and_oc_rules_helpers_are_public(self):
        import oc_io
        import report
        self.assertEqual(oc_io.FETCH_LAG_DAYS, 2)
        self.assertEqual(report.ledger_month(D(2026, 11, 29)), "2026-12")   # fetch ran on Dec 1
        self.assertEqual(report.ledger_month(D(2026, 11, 28)), "2026-11")
        self.assertTrue(callable(oc_rules.month_to_date) and callable(oc_rules.forecast_mean))
        with open(os.path.join(SCRIPTS, "oc_aws.py"), encoding="utf-8") as f:
            self.assertIn("oc_io.FETCH_LAG_DAYS", f.read())

    def test_the_agents_verdict_on_an_over_cap_or_quiet_key_is_not_written_to_state(self):
        self.spike()
        cands = self.candidates()
        ec2 = cands["candidates"][0]
        rows = {}
        for name, where, state in (("Capped Svc", "over_cap", "open"), ("Quiet Svc", "quiet", "planned")):
            c = dict(ec2, key=ec2["key"].replace("Amazon EC2", name), service=name, id="r1-" + ("1" if name[0] == "C" else "2") * 16)
            rows[name] = c
            self.db.conn.execute(
                "insert into findings(key, id, rule, provider, account, service, region, currency, first_seen, last_seen, state)"
                " values (?, ?, 'R1', 'aws', ?, ?, 'us-east-1', 'USD', ?, ?, ?)", (c["key"], c["id"], ACCOUNT, name, PE, PE, state))
            cands[where].append(c)
        self.put("candidates", cands)
        self.analyze([self.finding(ec2["key"], ec2), self.finding(rows["Capped Svc"]["key"], rows["Capped Svc"], cause="SECRET-CAP", reason="SECRET-R"),
                      self.finding(rows["Quiet Svc"]["key"], rows["Quiet Svc"], verdict="likely_noise", cause="SECRET-Q", reason="SECRET-R")])
        md, js, _ = self.report()
        self.assertEqual(self.rows("select key, verdict, cause, reason from findings where service in ('Capped Svc', 'Quiet Svc')"),
                         [(rows["Capped Svc"]["key"], None, None, None), (rows["Quiet Svc"]["key"], None, None, None)])
        self.assertIn("Capped Svc", section(md, "Not analysed"))
        self.assertIn("Quiet Svc", section(md, "Quiet"))
        self.assertNotIn("SECRET", md)
        self.assertEqual(self.rows("select verdict from findings where key = ?", ec2["key"]), [("report",)])

    def test_a_crash_leaves_a_code_only_report_and_the_state_alone(self):
        self.spike(service="Amazon EC2\n## Forged section")
        cands = self.candidates()["candidates"]
        self.analyze([self.finding(cands[0]["key"], cands[0], cause="SECRET-CAUSE")])
        with open(os.path.join(self.root, "state", "state.db"), "wb") as f:
            f.write(b"this is not a database " * 200)
        proc = self.exec("report.py")
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("DatabaseError", proc.stderr)
        self.assertNotIn("not a database", proc.stderr)   # the class only, never the text
        md, js = self.read("report.md"), json.loads(self.read("report.json"))
        # the report itself broke, not the analysis: the line must not blame the analysis
        self.assertIn("The report could not be built in full this week; the candidates below are the facts code found.", md)
        self.assertNotIn("Analysis failed", md)
        self.assertIn("50.00", md)
        self.assertNotIn("SECRET-CAUSE", md)
        self.assertEqual([ln for ln in md.split("\n") if ln.startswith("## ")], ["## Candidates code found"])
        self.assertEqual(contract_problems(js), [])
        self.assertEqual([f["collapsed"] for f in js["findings"]], [False])
        with open(os.path.join(self.root, "state", "state.db"), "rb") as f:
            self.assertTrue(f.read().startswith(b"this is not a database"))   # not touched
        with open(os.path.join(self.root, "out", "output.json")) as f:
            self.assertEqual(json.load(f)["analysis"], "failed")

    def test_a_crash_that_leaves_no_way_to_write_files_still_fails(self):
        self.spike()
        self.candidates()
        shutil.rmtree(os.path.join(self.root, "out"))
        open(os.path.join(self.root, "out"), "w").close()
        self.assertNotEqual(self.exec("report.py").returncode, 0)


class AnswerHistoryTests(Chain):
    """How the analysis did counts the answers table: each answer against the verdict the person was shown."""

    def give(self, finding_id, answer, at="2026-12-21T10:00:00Z"):
        folder = os.path.join(self.root, "in", "_feedback")
        os.makedirs(folder, exist_ok=True)
        with open(os.path.join(folder, "feedback.json"), "w") as f:
            json.dump({"answers": [{"finding_id": finding_id, "group": "r1", "answer": answer, "at": at, "run_id": "run-1"}]}, f)

    def week(self, verdict):
        """The candidates, the agent's verdict, and the report; returns (candidate, md)."""
        cand = self.candidates()["candidates"][0]
        self.analyze([self.finding(cand["key"], cand, verdict=verdict)])
        md, _, _ = self.report()
        return cand, md

    def test_an_answer_is_counted_against_the_verdict_it_was_given_to(self):
        self.spike()
        cand, _ = self.week("report")
        self.give(cand["id"], "real")
        cand, md = self.week("likely_noise")     # the agent now calls it noise; the person answered the report verdict
        self.assertEqual(self.rows("select rule, verdict_shown, answer from answers"), [("R1", "report", "real")])
        self.assertEqual(self.rows("select verdict from findings"), [("likely_noise",)])
        did = section(md, "How the analysis did")
        self.assertIn("| R1 | report | 1 | 0 | 0 |", did)
        self.assertNotIn("likely noise", did)

    def test_the_count_survives_a_reopen_and_a_rerun_adds_nothing(self):
        self.spike()
        cand, _ = self.week("report")
        self.give(cand["id"], "real")   # real keeps it a candidate; a false alarm would quiet it
        self.week("report")
        self.week("report")                      # the same snapshot again: no second row
        self.assertEqual(self.rows("select count(*) from answers"), [(1,)])
        self.assertEqual(self.rows("select last_answer from findings"), [("real",)])
        self.db.conn.execute("update findings set last_seen = '2026-10-01'")   # stale: the next hit reopens it
        _, md = self.week("report")
        self.assertEqual(self.rows("select last_answer, verdict is not null from findings"), [(None, 1)])   # the row forgot the answer
        self.assertEqual(self.rows("select count(*) from answers"), [(1,)])
        self.assertIn("| R1 | report | 1 | 0 | 0 |", section(md, "How the analysis did"))

    def test_only_the_last_26_weeks_and_only_answers_with_a_verdict_count(self):
        self.db.weeks([700.0] * 9)

        def row(i, rule, verdict, answer, at):
            self.db.conn.execute("insert into answers values (?, ?, ?, ?, ?, 'run-x')", ("%s-%016x" % (rule.lower(), i), at, answer, verdict, rule))
        row(1, "R1", "report", "real", "2026-12-01T10:00:00Z")
        row(2, "R1", "report", "real", "2026-11-01T10:00:00Z")
        row(3, "R1", "report", "false_alarm", "2026-10-01T10:00:00Z")
        row(4, "R1", "likely_noise", "real", "2026-09-01T10:00:00Z")
        row(5, "R2", "report", "planned", "2026-08-01T10:00:00Z")
        row(6, "R1", "report", "real", "2026-05-01T10:00:00Z")   # more than 26 weeks ago
        row(7, "R3", None, "real", "2026-12-01T10:00:00Z")       # no verdict was shown
        self.candidates()
        self.analyze([])
        did = section(self.report()[0], "How the analysis did")
        self.assertIn("| R1 | report | 2 | 0 | 1 |", did)
        self.assertIn("| R1 | likely noise | 1 | 0 | 0 |", did)
        self.assertIn("| R2 | report | 0 | 1 | 0 |", did)
        self.assertNotIn("R3", did)


if __name__ == "__main__":
    unittest.main()
