"""A state file written by hand, and a case that runs rank and report on it. Shared by test_rank and test_report."""
import calendar
import contextlib
import io
import json
import os
import unittest
from unittest import mock

import helpers
import rank
import report
import sp_db
import sp_rules
from fake_github import FakeGitHub

STATE = os.path.join("state", "state.db")
NOW = "2026-12-26T14:17:00Z"
CISA_PATH = "/sites/default/files/feeds/known_exploited_vulnerabilities.json"


class Clock:
    def __init__(self):
        self.t = calendar.timegm((2026, 12, 26, 14, 17, 0))

    def __call__(self):
        return self.t


class Case(unittest.TestCase):
    """One work folder, a fake CISA, and a state that says it was collected. put_* writes rows; rank() and report()
    run the steps."""

    def setUp(self):
        self.cisa = FakeGitHub()  # it answers by path, which is all CISA's list needs
        self.addCleanup(self.cisa.close)
        for cm in (helpers.step_env(), mock.patch.dict(os.environ, {"SP_TEST_CISA_API": self.cisa.url}),
                   helpers.workdir()):
            cm.__enter__()
            self.addCleanup(cm.__exit__, None, None, None)
        self.clock = Clock()
        self.answers = []
        self.covered = []
        self.said = ""
        self.serial = 0
        self.numbers = {}
        conn = sp_db.connect(STATE)
        sp_db.migrate(conn)
        conn.close()
        self.meta("collected_at", NOW)
        self.meta("covered", [])
        self.on_cisa("CVE-1999-0001")

    # the state

    def write(self, sql, *args):
        conn = sp_db.connect(STATE)
        try:
            conn.execute(sql, args)
            conn.commit()
        finally:
            conn.close()

    def query(self, sql, *args):
        conn = sp_db.connect(STATE)
        try:
            return conn.execute(sql, args).fetchall()
        finally:
            conn.close()

    def meta(self, name, value):
        conn = sp_db.connect(STATE)
        try:
            sp_rules.set_meta(conn, name, value)
            conn.commit()
        finally:
            conn.close()

    def put_repo(self, name, status="ok", answer=None, signs=None, handled_by=None, status_at=NOW, listed_at=NOW,
                 medium_low=0, failing_at="as status_at"):
        found = signs or {}
        asked = sp_rules.question_id(name, found)
        if handled_by:
            status = status_at = None
        if failing_at == "as status_at":
            failing_at = status_at if status in ("failed", "cut") else None
        self.write("insert or replace into repo(repo, status, status_at, listed_at, private, signs, asked_id, "
                   "asked_signs, answer, handled_by, medium_low, failing_at) "
                   "values (?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?)",
                   name, status, status_at, listed_at, json.dumps({"found": found, "missed": False}), asked,
                   json.dumps(sorted(found)), answer, handled_by, medium_low, failing_at)
        if name not in self.covered:
            self.covered.append(name)
            self.meta("covered", self.covered)
        return asked

    def put_alert(self, repo, severity="high", package="left-pad", manifest="package-lock.json", ecosystem="npm",
                  fixed="2.0.0", scope="runtime", epss=0.1, first_seen=NOW, cve=None, ghsa=None, closed_at=None):
        """Returns the advisory's id."""
        self.serial += 1
        number = self.numbers[repo] = self.numbers.get(repo, 0) + 1
        ghsa = "GHSA-aaaa-bbbb-%04d" % self.serial if ghsa is None else ghsa
        cve = "CVE-2026-%04d" % self.serial if cve is None else cve
        self.write("insert into alert(repo, number, id, aliases, purl, package, ecosystem, manifest, affected, fixed, "
                   "severity, scope, epss, first_seen, closed_at) values (?, ?, ?, ?, '', ?, ?, ?, '< 2.0.0', ?, ?, ?, "
                   "?, ?, ?)", repo, number, ghsa, json.dumps([cve]), package, ecosystem, manifest, fixed, severity,
                   scope, epss, first_seen, closed_at)
        return ghsa

    # the steps

    def on_cisa(self, *cves):
        self.cisa.routes[CISA_PATH] = [(200, {"vulnerabilities": [{"cveID": c} for c in cves]}, ())]

    def cisa_down(self, status=503):
        self.cisa.routes[CISA_PATH] = [(status, b"down", ())]

    def run_main(self, module, code=0):
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            got = module.main(clock=self.clock)
        self.said = err.getvalue()
        self.assertEqual(got, code, self.said)

    def rank(self, code=0):
        self.feedback()  # as the engine does: every code step gets the answers
        self.run_main(rank, code)

    def feedback(self):
        os.makedirs(os.path.join("in", "_feedback"), exist_ok=True)
        with open(os.path.join("in", "_feedback", "feedback.json"), "w", encoding="utf-8") as f:
            json.dump({"version": 1, "answers": [{"finding_id": i, "answer": a} for i, a in reversed(self.answers)]}, f)

    def report(self):
        """Run report; returns (report.md, {finding id: finding}) and keeps the list in self.listed."""
        self.feedback()
        self.run_main(report)
        with open(os.path.join("out", "report.md"), encoding="utf-8") as f:
            md = f.read()
        with open(os.path.join("out", "report.json"), encoding="utf-8") as f:
            self.listed = json.load(f)["findings"]
        by_id = {f["id"]: f for f in self.listed}
        self.assertEqual(len(by_id), len(self.listed), "an id is listed twice")
        return md, by_id

    def run_both(self):
        self.rank()
        return self.report()

    def group(self, name, collapsed=False):
        return [f["id"] for f in self.listed if f["group"] == name and f["collapsed"] is collapsed]

    def later(self, hours=4):
        self.clock.t += hours * 3600


def section(md, title):
    """The text under "## title", up to the next "## "; "" when there is none."""
    _, found, rest = md.partition("\n## %s\n" % title)
    return rest.partition("\n## ")[0] if found else ""
