import base64
import calendar
import contextlib
import hashlib
import io
import json
import os
import subprocess
import sys
import unicodedata
import unittest
from unittest import mock

import helpers
import collect
import report
import sp_db
import sp_rules
from fake_github import FakeBroker, FakeGitHub, drop, send

STATE = os.path.join("state", "state.db")
WEB, API, DOCS, OLD = "acme/shop-web", "acme/shop-api", "acme/docs-site", "acme/old-tool"
DEPLOY = ".github/workflows/ship.yml"


def alerts_path(repo):
    return "/repos/%s/dependabot/alerts?state=open&per_page=100" % repo


def alert(number, severity="high", package="left-pad", **more):
    out = {
        "number": number, "state": "open",
        "dependency": {"package": {"ecosystem": "npm", "name": package}, "manifest_path": "web/package-lock.json",
                       "scope": "runtime"},
        "security_advisory": {"ghsa_id": "GHSA-aaaa-bbbb-%04d" % number, "cve_id": "CVE-2026-%04d" % number,
                              "severity": severity, "epss": {"percentage": 0.25}},
        "security_vulnerability": {"severity": severity, "vulnerable_version_range": "< 2.0.0",
                                   "first_patched_version": {"identifier": "2.0.0"}},
    }
    out.update(more)
    return out


def blob(text):
    return {"content": base64.encodebytes(text.encode("utf-8")).decode(), "encoding": "base64"}


class Clock:
    def __init__(self):
        self.t = calendar.timegm((2026, 12, 26, 12, 0, 0))

    def __call__(self):
        return self.t


class Case(unittest.TestCase):
    """One work folder, a fake GitHub and a fake broker. Times are read back as the step wrote them."""

    def setUp(self):
        self.gh = FakeGitHub()
        self.addCleanup(self.gh.close)
        self.broker = FakeBroker()
        self.addCleanup(self.broker.close)
        for cm in (helpers.step_env(broker=self.broker, github=self.gh), helpers.workdir()):
            cm.__enter__()
            self.addCleanup(cm.__exit__, None, None, None)
        self.clock = Clock()
        self.waits = []
        self.said = ""

    # the fake GitHub

    def put(self, path, body=b"", status=200, headers=()):
        """This answer for a path, and no earlier one."""
        self.gh.routes[path] = [(status, body, headers)]

    def repo(self, name, alerts=(), workflows=None, files=(), releases=(), **fields):
        """A repository with these alerts, workflow files {path: text}, other files and releases."""
        info = {"full_name": name, "default_branch": "main", "private": True, "archived": False, "homepage": None,
                "has_pages": False}
        info.update(fields)
        self.put("/repos/" + name, info)
        self.put(alerts_path(name), list(alerts))
        tree = [{"path": p, "type": "blob", "mode": "100644", "sha": "f" * 40, "size": 10} for p in files]
        for path, text in (workflows or {}).items():
            sha = hashlib.sha1(text.encode("utf-8")).hexdigest()
            tree.append({"path": path, "type": "blob", "mode": "100644", "sha": sha, "size": len(text)})
            self.put("/repos/%s/git/blobs/%s" % (name, sha), blob(text))
        self.put("/repos/%s/git/trees/main?recursive=1" % name, {"tree": tree, "truncated": False})
        self.put("/repos/%s/releases?per_page=1" % name, list(releases))

    # the step

    def run_step(self, covered, elsewhere=(), answers=(), code=0):
        listing = {"version": 1, "covered": [c if isinstance(c, dict) else {"repo": c} for c in covered],
                   "elsewhere": list(elsewhere)}
        feedback = {"version": 1, "answers": [{"finding_id": i, "group": "internet", "answer": a,
                                               "at": "2026-12-26T00:00:00Z", "run_id": "r"} for i, a in answers]}
        for folder, name, obj in (("_github", "repos.json", listing), ("_feedback", "feedback.json", feedback)):
            os.makedirs(os.path.join("in", folder), exist_ok=True)
            with open(os.path.join("in", folder, name), "w", encoding="utf-8") as f:
                json.dump(obj, f)
        self.gh.requests.clear()
        self.broker.requests.clear()
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            got = collect.main(clock=self.clock, sleep=self.waits.append)
        self.said = err.getvalue()
        self.assertEqual(got, code, self.said)

    # the state

    def query(self, sql, *args):
        conn = sp_db.connect(STATE)
        try:
            return conn.execute(sql, args).fetchall()
        finally:
            conn.close()

    def row(self, repo):
        conn = sp_db.connect(STATE)
        try:
            cur = conn.execute("select * from repo where repo = ?", (repo,))
            got = cur.fetchone()
            self.assertIsNotNone(got, repo)
            return dict(zip([d[0] for d in cur.description], got))
        finally:
            conn.close()

    def meta(self, key):
        got = self.query("select value from meta where key = ?", key)
        return json.loads(got[0][0]) if got else None

    def open_numbers(self, repo):
        return [n for n, in self.query("select number from alert where repo = ? and closed_at is null "
                                       "order by number", repo)]

    def later(self, hours=4):
        self.clock.t += hours * 3600

    def now(self):
        return sp_rules.iso(self.clock())


class ReadingTests(Case):
    def test_a_list_read_to_its_end(self):
        self.repo(WEB, [alert(1, "critical"), alert(2), alert(3, "medium"), alert(4, "low")], private=True)
        self.run_step([WEB])
        row = self.row(WEB)
        self.assertEqual((row["status"], row["status_at"], row["listed_at"]), ("ok", self.now(), self.now()))
        self.assertEqual((row["medium_low"], row["private"], row["handled_by"]), (2, 1, None))
        got = self.query("select number, id, aliases, purl, package, ecosystem, manifest, affected, fixed, severity, "
                         "scope, epss, first_seen, closed_at from alert order by number")
        self.assertEqual(got[0], (1, "GHSA-aaaa-bbbb-0001", '["CVE-2026-0001"]', "pkg:npm/left-pad", "left-pad",
                                  "npm", "web/package-lock.json", "< 2.0.0", "2.0.0", "critical", "runtime", 0.25,
                                  self.now(), None))
        self.assertEqual([r[0] for r in got], [1, 2])
        with open(os.path.join("out", "output.json"), encoding="utf-8") as f:
            self.assertEqual(json.load(f), {"version": 1, "at": self.now(), "repos": {"ok": 1}})

    def test_a_rerun_on_the_same_day_changes_nothing(self):
        self.repo(WEB, [alert(1)], workflows={DEPLOY: "run: wrangler deploy"})
        self.run_step([WEB])
        once = self.query("select * from repo"), self.query("select * from alert")
        self.run_step([WEB])
        self.assertEqual((self.query("select * from repo"), self.query("select * from alert")), once)

    def test_an_alert_that_left_a_whole_list_is_closed_and_may_come_back(self):
        self.repo(WEB, [alert(1), alert(2)])
        self.run_step([WEB])
        first = self.now()
        self.later()
        self.put(alerts_path(WEB), [alert(2)])
        self.run_step([WEB])
        self.assertEqual(self.query("select number, closed_at from alert order by number"),
                         [(1, self.now()), (2, None)])
        self.later()
        self.put(alerts_path(WEB), [alert(1), alert(2)])
        self.run_step([WEB])
        self.assertEqual(self.query("select number, closed_at, first_seen from alert order by number"),
                         [(1, None, first), (2, None, first)])

    def test_alerts_off_and_unreadable_are_named(self):
        self.repo(WEB)
        self.put(alerts_path(WEB), {"message": "Dependabot alerts are disabled for this repository."}, 403)
        self.repo(API)
        self.put(alerts_path(API), {"message": "Resource not accessible by integration"}, 403)
        self.repo(DOCS, archived=True)
        self.put("/repos/" + OLD, {"message": "Not Found"}, 404)
        self.repo("acme/shop-db")
        self.put(alerts_path("acme/shop-db"),
                 {"message": "Dependabot alerts are not available for archived repositories."}, 403)
        self.repo("acme/shop-ci")
        self.put(alerts_path("acme/shop-ci"), {"message": "gone"}, 410)
        names = [WEB, API, DOCS, OLD, "acme/shop-db", "acme/shop-ci"]
        self.run_step(names)
        self.assertEqual([self.row(n)["status"] for n in names],
                         ["alerts_off", "unreadable", "archived", "unreadable", "archived", "unreadable"])
        for name in names:
            row = self.row(name)
            self.assertEqual((row["status_at"], row["listed_at"], row["medium_low"]), (self.now(), None, None), name)
        self.assertNotIn(alerts_path(DOCS), self.gh.paths())
        self.assertIn("collect: %s: alerts_off" % WEB, self.said)

    def test_since_when_stays_until_it_is_ok_again(self):
        self.repo(WEB, [alert(1)])
        self.run_step([WEB])
        self.later()
        self.put(alerts_path(WEB), {"message": "Dependabot alerts are disabled for this repository."}, 403)
        self.run_step([WEB])
        off = self.now()
        self.later()
        self.put(alerts_path(WEB), {"message": "Server Error"}, 500)
        self.repo(API)
        self.run_step([WEB, API])
        self.assertEqual((self.row(WEB)["status"], self.row(WEB)["status_at"]), ("failed", off))
        self.later()
        self.put(alerts_path(WEB), {"message": "Dependabot alerts are disabled for this repository."}, 403)
        self.run_step([WEB, API])
        self.assertEqual((self.row(WEB)["status"], self.row(WEB)["status_at"]), ("alerts_off", off))
        self.assertEqual(self.open_numbers(WEB), [1])
        self.later()
        self.put(alerts_path(WEB), [alert(1)])
        self.run_step([WEB, API])
        self.assertEqual((self.row(WEB)["status"], self.row(WEB)["status_at"]), ("ok", self.now()))

    def test_a_repository_that_left_and_came_back_starts_anew(self):
        troubles = {WEB: ({"message": "Server Error"}, 500, "failed"),
                    DOCS: ({"message": "Resource not accessible by integration"}, 403, "unreadable"),
                    OLD: ({"message": "Dependabot alerts are disabled for this repository."}, 403, "alerts_off")}
        for name in (API, *troubles):
            self.repo(name, [alert(1)])
        self.run_step([API, *troubles])
        asked = self.row(WEB)["asked_id"]
        self.later()
        for name, (body, code, _) in troubles.items():
            self.put(alerts_path(name), body, code)
        self.run_step([API, *troubles], answers=[(asked, sp_rules.NOT_ON_INTERNET)])
        self.assertEqual([self.row(n)["status"] for n in troubles], [t[2] for t in troubles.values()])
        self.later()
        self.run_step([API])
        for name in troubles:
            self.assertEqual((self.row(name)["status"], self.row(name)["status_at"], self.open_numbers(name)),
                             (None, None, [1]), name)
        self.assertEqual((self.row(WEB)["asked_id"], self.row(WEB)["answer"]), (asked, "not_on_internet"))
        self.later(90 * 24)
        self.run_step([API, *troubles])
        for name, (_, _, status) in troubles.items():
            self.assertEqual((self.row(name)["status"], self.row(name)["status_at"]), (status, self.now()), name)

    def test_stops_in_the_middle(self):
        names = [WEB, API, DOCS, OLD]
        for name in names:
            self.repo(name, [alert(1), alert(2)])
        self.run_step(names)
        first = self.now()
        self.later()
        for name in names:
            self.put(alerts_path(name), [alert(1)])
        # Lists of one age go by name: docs-site, old-tool, shop-api, shop-web.
        self.put(alerts_path(API), {"message": "boom"}, 500)
        self.put("/repos/" + WEB, {"message": "API rate limit exceeded"}, 403, {"Retry-After": "3600"})
        self.run_step(names)
        for name in (DOCS, OLD):
            self.assertEqual((self.row(name)["status"], self.row(name)["listed_at"], self.open_numbers(name)),
                             ("ok", self.now(), [1]), name)
        for name in (API, WEB):
            self.assertEqual((self.row(name)["status"], self.row(name)["status_at"], self.row(name)["listed_at"],
                              self.open_numbers(name)), ("failed", self.now(), first, [1, 2]), name)
        self.assertEqual(self.waits, [])

    def test_after_a_rate_limit_that_owner_is_not_asked_again(self):
        names = [API, DOCS, OLD]
        for name in names:
            self.repo(name)
        self.put("/repos/" + OLD, {"message": "slow down"}, 429, {"Retry-After": "3600"})
        self.run_step(names)
        self.assertEqual([self.row(n)["status"] for n in names], ["failed", "ok", "failed"])
        self.assertNotIn("/repos/" + API, self.gh.paths())

    def test_every_repository_failed_fails_the_step(self):
        for name in (WEB, API):
            self.put("/repos/" + name, {"message": "boom"}, 502)
        self.run_step([WEB, API], code=1)
        self.assertEqual([self.row(n)["status"] for n in (WEB, API)], ["failed", "failed"])

    def test_one_dropped_read_of_github_loses_nothing(self):
        for path in ("/repos/" + WEB, alerts_path(WEB)):
            self.repo(WEB, [alert(1)])
            answer, = self.gh.routes[path]
            self.gh.on_call(path, drop)
            self.gh.routes[path].append(answer)
            del self.waits[:]
            self.run_step([WEB])
            self.assertEqual((self.row(WEB)["status"], self.waits), ("ok", [2]), path)
            self.later()

    def test_a_read_dropped_twice_fails_that_repository_alone(self):
        self.repo(WEB, [alert(1)])
        self.repo(API)
        self.gh.on_call("/repos/" + API, drop)  # every time
        self.run_step([API, WEB])
        self.assertEqual([self.row(n)["status"] for n in (API, WEB)], ["failed", "ok"])
        self.assertEqual(self.gh.paths().count("/repos/" + API), 2)

    def test_one_strange_repository_does_not_hide_the_others(self):
        self.repo(WEB, [alert(1)])
        self.repo(API)
        self.put(alerts_path(API), [{"number": "7"}])
        self.repo(DOCS)
        self.put("/repos/" + DOCS, ["not", "an", "object"])
        self.repo(OLD)
        self.put(alerts_path(OLD), [alert(1, dependency="x", security_advisory=[], security_vulnerability=7)])
        self.run_step([WEB, API, DOCS, OLD])
        self.assertEqual([self.row(n)["status"] for n in (WEB, API, DOCS, OLD)], ["ok", "failed", "failed", "ok"])
        # A severity that cannot be told is on the safe side, and no medium.
        self.assertEqual(self.query("select severity, package, fixed, epss from alert where repo = ?", OLD),
                         [("high", "", None, None)])

    def test_a_repository_name_that_is_none(self):
        self.repo(WEB, [alert(1)])
        self.run_step([WEB, "shop-web", "acme/..", "acme/a/b"])
        self.assertEqual([self.row(n)["status"] for n in ("shop-web", "acme/..", "acme/a/b")], ["unreadable"] * 3)
        self.assertEqual(self.row(WEB)["status"], "ok")

    def test_an_error_nobody_expected_is_failed_and_says_no_text(self):
        self.repo(WEB)
        self.repo(API)
        real = collect.sp_rules.alerts

        def broken(items):
            if not items:
                raise KeyError("ghs_test")
            return real(items)

        self.put(alerts_path(WEB), [alert(1)])
        with mock.patch.object(collect.sp_rules, "alerts", broken):
            self.run_step([WEB, API])
        self.assertEqual([self.row(n)["status"] for n in (WEB, API)], ["ok", "failed"])
        self.assertIn("KeyError", self.said)
        self.assertNotIn("ghs_test", self.said)


class PagesTests(Case):
    def pages(self, name, count, per_page=100):
        """count pages of the alert list, each with a link to the next but the last."""
        self.repo(name)
        path = alerts_path(name)
        for page in range(count):
            here = path if page == 0 else "%s&after=%d" % (path, page)
            items = [alert(page * per_page + i + 1, "low" if i == 0 else "high") for i in range(per_page)]
            link = {"Link": '<%s%s&after=%d>; rel="next"' % (self.gh.url, path, page + 1)} if page + 1 < count else {}
            self.put(here, items, 200, link)

    def test_1500_alerts(self):
        self.pages(WEB, 15)
        self.run_step([WEB])
        row = self.row(WEB)
        self.assertEqual((row["status"], row["medium_low"], len(self.open_numbers(WEB))), ("ok", 15, 1485))

    def slow_pages(self, name, count, seconds):
        """count pages of one alert each, every one taking seconds of the step's time."""
        self.repo(name)
        path = alerts_path(name)
        for page in range(count):
            def call(request, handler, page=page):
                self.clock.t += seconds
                link = {"Link": '<%s%s&after=%d>; rel="next"' % (self.gh.url, path, page + 1)}
                send(handler, 200, [alert(page + 1)], link if page + 1 < count else {})

            self.gh.on_call(path if page == 0 else "%s&after=%d" % (path, page), call)

    def asked_pages(self, name):
        return len([p for p in self.gh.paths() if p.startswith(alerts_path(name))])

    def test_one_slow_list_stops_between_pages_and_the_others_are_read(self):
        self.repo(DOCS, [alert(999)])
        self.run_step([DOCS])
        self.later()
        self.slow_pages(DOCS, 10, 120)
        self.repo(WEB)
        self.run_step([DOCS, WEB])
        self.assertEqual(self.asked_pages(DOCS), 3)
        row = self.row(DOCS)
        self.assertEqual((row["status"], self.open_numbers(DOCS)), ("cut", [1, 2, 3, 999]))
        self.assertEqual(self.row(WEB)["status"], "ok")

    def test_time_over_between_pages_cuts_the_list_and_it_waits_its_turn(self):
        self.slow_pages(DOCS, 3, collect.BUDGET_SECONDS + 1)
        self.repo(WEB)
        self.run_step([DOCS, WEB])
        self.assertEqual((self.asked_pages(DOCS), self.row(DOCS)["status"], self.row(WEB)["status"]),
                         (1, "cut", "failed"))
        self.later()
        self.repo(DOCS)
        self.run_step([DOCS, WEB])
        self.assertEqual(self.gh.paths()[0], "/repos/" + WEB)

    def test_past_5000_is_cut_and_closes_nothing(self):
        self.repo(WEB, [alert(999999)])
        self.run_step([WEB])
        first = self.now()
        self.later()
        self.pages(WEB, 51)
        self.run_step([WEB])
        row = self.row(WEB)
        self.assertEqual((row["status"], row["status_at"], row["listed_at"], row["medium_low"]),
                         ("cut", self.now(), self.now(), 50))
        numbers = self.open_numbers(WEB)
        self.assertEqual((len(numbers), numbers[-1]), (4951, 999999))
        self.assertNotEqual(first, self.now())


class SignTests(Case):
    def signs(self, repo=WEB):
        return json.loads(self.row(repo)["signs"])

    def test_every_sign(self):
        self.repo(WEB, [alert(1)], workflows={".github/workflows/ci.yml": "run: npm test",
                                              DEPLOY: "- run: npx wrangler deploy"},
                  files=["web/wrangler.jsonc", "src/index.ts"], releases=[{"tag_name": "v1.2.0", "draft": False}],
                  homepage="https://shop.example", has_pages=True)
        self.run_step([WEB])
        self.assertEqual(self.signs(), {"found": {"deploy_workflow": DEPLOY, "wrangler": "web/wrangler.jsonc",
                                                  "homepage": "https://shop.example", "pages": "",
                                                  "release": "v1.2.0"}, "missed": False})

    def test_no_sign(self):
        self.repo(WEB, [alert(1)], workflows={".github/workflows/ci.yml": "run: npm test"},
                  releases=[{"tag_name": "v0", "draft": True}])
        self.run_step([WEB])
        self.assertEqual(self.signs(), {"found": {}, "missed": False})
        self.assertRegex(self.row(WEB)["asked_id"], r"^net-[0-9a-f]{16}$")

    def test_only_for_a_critical_or_high_alert(self):
        self.repo(WEB, [alert(1, "medium")], homepage="https://shop.example")
        self.run_step([WEB])
        self.assertEqual(self.gh.paths(), ["/repos/" + WEB, alerts_path(WEB)])
        row = self.row(WEB)
        self.assertEqual((row["signs"], row["asked_id"]), (None, None))

    def test_cut_tree_is_not_no_sign(self):
        self.repo(WEB, [alert(1)])
        self.put("/repos/%s/git/trees/main?recursive=1" % WEB,
                 {"tree": [{"path": "wrangler.toml", "type": "blob", "sha": "a" * 40, "size": 1}], "truncated": True})
        self.repo(API, [alert(1)])
        self.put("/repos/%s/git/trees/main?recursive=1" % API, {"message": "boom"}, 500)
        self.repo(DOCS, [alert(1)], workflows={".github/workflows/w%02d.yml" % i: "run: test %d" % i
                                               for i in range(31)})
        self.repo(OLD, [alert(1)])
        self.put("/repos/%s/git/trees/main?recursive=1" % OLD,
                 {"tree": [{"path": ".github/workflows/big.yml", "type": "blob", "sha": "b" * 40,
                            "size": 100 * 1024 + 1}], "truncated": False})
        self.run_step([WEB, API, DOCS, OLD])
        self.assertEqual(self.signs(WEB), {"found": {"wrangler": "wrangler.toml"}, "missed": True})
        for name in (API, DOCS, OLD):
            self.assertEqual(self.signs(name), {"found": {}, "missed": True}, name)
        self.assertEqual(len([p for p in self.gh.paths() if p.startswith("/repos/%s/git/blobs/" % DOCS)]), 30)
        self.assertNotIn("/repos/%s/git/blobs/%s" % (OLD, "b" * 40), self.gh.paths())
        self.assertEqual({self.row(n)["status"] for n in (WEB, API, DOCS, OLD)}, {"ok"})

    def test_a_look_that_failed_keeps_the_signs_found_before(self):
        self.repo(WEB, [alert(1)], workflows={DEPLOY: "run: ./deploy.sh"}, files=["wrangler.toml"],
                  releases=[{"tag_name": "v1"}])
        self.run_step([WEB])
        self.later()
        self.repo(WEB, [alert(1)], homepage="https://shop.example")
        self.put("/repos/%s/git/trees/main?recursive=1" % WEB, {"message": "boom"}, 500)
        self.run_step([WEB])
        self.assertEqual(self.signs(), {"found": {"deploy_workflow": DEPLOY, "wrangler": "wrangler.toml",
                                                  "release": "v1", "homepage": "https://shop.example"},
                                        "missed": True})
        # A look at everything says what is there now.
        self.later()
        self.repo(WEB, [alert(1)])
        self.run_step([WEB])
        self.assertEqual(self.signs(), {"found": {}, "missed": False})

    def test_a_homepage_or_pages_that_was_removed_goes_when_a_look_failed(self):
        self.repo(WEB, [alert(1)], files=["wrangler.toml"], homepage="https://shop.example", has_pages=True)
        self.run_step([WEB])
        self.later()
        self.repo(WEB, [alert(1)])  # both are told with the repository itself, on every read
        self.put("/repos/%s/git/trees/main?recursive=1" % WEB, {"message": "boom"}, 500)
        self.run_step([WEB])
        self.assertEqual(self.signs(), {"found": {"wrangler": "wrangler.toml"}, "missed": True})

    def test_a_rate_limit_at_the_last_signs_is_no_owner_that_failed(self):
        self.repo(API)
        self.repo(WEB, [alert(1)])
        self.put("/repos/%s/git/trees/main?recursive=1" % WEB, {"message": "slow down"}, 429, {"Retry-After": "3600"})
        self.run_step([API, WEB])
        self.assertEqual([self.row(n)["status"] for n in (API, WEB)], ["ok", "ok"])
        self.assertEqual(self.meta("owners"), {})

    def test_a_rate_limit_at_the_signs_keeps_the_list(self):
        self.repo(API, [alert(1)])
        self.put("/repos/%s/git/trees/main?recursive=1" % API, {"message": "slow down"}, 429, {"Retry-After": "3600"})
        self.repo(WEB)
        self.run_step([API, WEB])
        self.assertEqual((self.row(API)["status"], self.open_numbers(API), self.signs(API)["missed"]),
                         ("ok", [1], True))
        self.assertEqual(self.row(WEB)["status"], "failed")
        self.assertEqual(self.meta("owners")["acme"]["status"], "failed")


class AnswerTests(Case):
    def ask(self, **repo):
        self.repo(WEB, [alert(1)], **repo)
        self.run_step([WEB])
        return self.row(WEB)["asked_id"]

    def step(self, answers=()):
        self.later()
        self.run_step([WEB], answers=answers)
        return self.row(WEB)

    def test_the_id_of_a_question(self):
        asked = self.ask(has_pages=True, files=["wrangler.toml"])
        self.assertEqual(asked, "net-" + hashlib.sha256((WEB + "\npages,wrangler").encode()).hexdigest()[:16])
        self.assertEqual(sp_rules.question_id("Acme/Shop-Web", ["wrangler", "pages"]), asked)

    def test_answer_changes_the_next_run(self):
        asked = self.ask()
        self.assertIsNone(self.row(WEB)["answer"])
        row = self.step([(asked, sp_rules.NOT_ON_INTERNET)])
        self.assertEqual((row["asked_id"], row["answer"]), (asked, "not_on_internet"))
        # The answer is kept when the file no longer brings it, and may be changed.
        self.assertEqual(self.step()["answer"], "not_on_internet")
        self.assertEqual(self.step([(asked, sp_rules.ON_INTERNET)])["answer"], "on_internet")

    def test_an_answer_to_another_finding_or_with_another_word_is_not_taken(self):
        asked = self.ask()
        row = self.step([("net-0000000000000000", sp_rules.ON_INTERNET), (asked, "skip")])
        self.assertIsNone(row["answer"])

    def test_the_question_is_kept_while_unanswered(self):
        asked = self.ask()
        self.put("/repos/%s/releases?per_page=1" % WEB, [{"tag_name": "v1"}])
        self.assertEqual(self.step()["asked_id"], asked)

    def test_a_sign_seen_while_the_question_was_open_is_not_new(self):
        asked = self.ask()
        self.repo(WEB, [alert(1)], has_pages=True)
        self.step()
        row = self.step([(asked, sp_rules.NOT_ON_INTERNET)])
        self.assertEqual((row["asked_id"], row["answer"]), (asked, "not_on_internet"))
        # The same while the answer was "on": a later "not" is about what was there to see.
        self.step([(asked, sp_rules.ON_INTERNET)])
        self.repo(WEB, [alert(1)], has_pages=True, releases=[{"tag_name": "v1"}])
        self.step()
        row = self.step([(asked, sp_rules.NOT_ON_INTERNET)])
        self.assertEqual((row["asked_id"], row["answer"]), (asked, "not_on_internet"))

    def test_new_sign_asks_again(self):
        asked = self.ask()
        self.step([(asked, sp_rules.NOT_ON_INTERNET)])
        self.repo(WEB, [alert(1)], workflows={DEPLOY: "run: ./deploy.sh"})
        row = self.step([(asked, sp_rules.NOT_ON_INTERNET)])
        self.assertNotEqual(row["asked_id"], asked)
        self.assertIsNone(row["answer"])
        self.assertEqual(json.loads(row["asked_signs"]), ["deploy_workflow"])

    def test_a_sign_that_comes_back_does_not_ask_again(self):
        asked = self.ask(has_pages=True)
        self.step([(asked, sp_rules.NOT_ON_INTERNET)])
        self.repo(WEB, [alert(1)], releases=[{"tag_name": "v1"}])
        second = self.step()["asked_id"]
        self.assertNotEqual(second, asked)
        self.step([(second, sp_rules.NOT_ON_INTERNET)])
        self.repo(WEB, [alert(1)], has_pages=True)
        row = self.step()
        self.assertEqual((row["asked_id"], row["answer"]), (second, "not_on_internet"))

    def test_more_of_the_same_sign_does_not_ask_again(self):
        asked = self.ask(workflows={DEPLOY: "run: ./deploy.sh"})
        self.step([(asked, sp_rules.NOT_ON_INTERNET)])
        self.repo(WEB, [alert(1), alert(2)], workflows={DEPLOY: "run: ./deploy.sh",
                                                        ".github/workflows/deploy-two.yml": "run: x"})
        row = self.step()
        self.assertEqual((row["asked_id"], row["answer"]), (asked, "not_on_internet"))

    def test_on_the_internet_is_not_asked_again(self):
        asked = self.ask()
        self.step([(asked, sp_rules.ON_INTERNET)])
        self.repo(WEB, [alert(1)], has_pages=True)
        row = self.step()
        self.assertEqual((row["asked_id"], row["answer"]), (asked, "on_internet"))


class FailingSinceTests(Case):
    """Since when a repository's reads fail or are cut, which is not since when it is not ok."""

    def read(self, status=None):
        """One run: a whole read, or one that ends with this status."""
        self.later()
        if status == "failed":
            self.put("/repos/" + OLD, {"message": "boom"}, 500)
        else:
            self.repo(OLD, archived=status == "archived")
        if status == "alerts_off":
            self.put(alerts_path(OLD), {"message": "Dependabot alerts are disabled for this repository."}, 403)
        self.repo(WEB)
        self.run_step([OLD, WEB])
        return self.row(OLD)["failing_at"]

    def test_set_by_a_failed_read_and_cleared_by_any_other(self):
        for other in (None, "archived", "alerts_off"):
            self.assertIsNone(self.read(other), other)
            began = self.read("failed")
            self.assertEqual(began, self.now(), other)
            self.assertEqual(self.read("failed"), began, other)
            self.assertIsNone(self.read(other), other)

    def test_one_failed_read_of_an_old_trouble(self):
        for trouble, group in (("archived", None), ("alerts_off", "off-")):
            self.read(trouble)
            self.later(40 * 24)
            self.read(trouble)
            first = self.report()
            self.read("failed")
            self.assertEqual(self.report(), [], trouble)
            self.read(trouble)
            self.assertEqual(self.report(), first, trouble)
            self.assertEqual([i[:4] for i in first], [group] if group else [], trouble)

    def report(self):
        """The ids of what was not read."""
        with contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(report.main(clock=self.clock), 0)
        with open(os.path.join("out", "report.json"), encoding="utf-8") as f:
            return [x["id"] for x in json.load(f)["findings"] if x["group"] == "not-read"]


class OwnerTests(Case):
    def test_renamed_repository(self):
        new = "acme/shop-site"
        self.repo(WEB)
        self.put("/repos/" + WEB, {"message": "Moved Permanently"}, 301, {"Location": "/repositories/7"})
        self.put("/repositories/7", {"full_name": new, "default_branch": "main", "archived": False})
        self.put(alerts_path(WEB), b"", 301,
                 {"Location": "/repositories/7/dependabot/alerts?state=open&per_page=100"})
        self.put("/repositories/7/dependabot/alerts?state=open&per_page=100", [alert(1)])
        self.run_step([WEB])
        self.later()
        self.run_step([WEB])
        self.assertEqual(self.query("select repo, status from repo"), [(WEB, "ok")])
        self.assertEqual(self.query("select repo, number from alert"), [(WEB, 1)])

    def test_missing_repository_is_named(self):
        self.broker.missing = {"acme": ["Old-Tool"]}
        self.repo(WEB, [alert(1)])
        self.run_step([WEB, OLD])
        self.assertEqual((self.row(WEB)["status"], self.row(OLD)["status"]), ("ok", "unreadable"))
        self.assertEqual(self.meta("missing"), [OLD])
        self.assertEqual([p for p in self.gh.paths() if "old-tool" in p], [])

    def test_missing_is_still_named_after_a_rate_limit(self):
        self.broker.missing = {"acme": ["old-tool"]}
        self.repo(WEB)
        self.run_step([OLD, WEB])
        self.later()
        self.repo(DOCS)
        self.put("/repos/" + DOCS, {"message": "slow down"}, 429, {"Retry-After": "3600"})
        self.run_step([DOCS, OLD, WEB])
        self.assertEqual((self.meta("missing"), self.row(OLD)["status"], self.row(WEB)["status"]),
                         ([OLD], "unreadable", "failed"))

    def test_missing_is_still_named_when_its_owner_was_not_asked(self):
        other = "globex/two"
        self.broker.tokens["globex"] = ["ghs_test"]
        self.broker.missing = {"globex": ["two"]}
        self.repo(WEB)
        self.run_step([other, WEB])
        self.later()
        self.repo(DOCS)

        def slow(request, handler):
            self.clock.t += collect.BUDGET_SECONDS + 1
            send(handler, 200, [])

        self.gh.on_call(alerts_path(DOCS), slow)
        self.run_step([DOCS, other, WEB])
        self.assertEqual((self.meta("missing"), self.row(other)["status"]), ([other], "failed"))
        self.later()
        self.broker.missing = {}
        self.repo(other)
        self.repo(DOCS)
        self.run_step([DOCS, other, WEB])
        self.assertEqual((self.meta("missing"), self.row(other)["status"]), ([], "ok"))

    def test_one_owner_refused_does_not_stop_the_others(self):
        self.repo(WEB, [alert(1)])
        self.run_step(["globex/one", WEB, "globex/two"])
        since = self.now()
        self.assertEqual((self.row(WEB)["status"], self.row("globex/one")["status"],
                          self.row("globex/two")["status"]), ("ok", "unreadable", "unreadable"))
        self.assertEqual(self.meta("owners"), {"globex": {"owner": "globex", "status": "refused", "since": since}})
        self.assertEqual([json.loads(r.body)["owner"] for r in self.broker.requests], ["acme", "globex"])
        self.later()
        self.run_step(["globex/one", WEB])
        self.assertEqual(self.meta("owners")["globex"]["since"], since)
        self.broker.tokens["globex"] = ["ghs_test"]
        self.repo("globex/one")
        self.later()
        self.run_step(["globex/one", WEB])
        self.assertEqual(self.meta("owners"), {})

    def test_an_owner_alone_and_refused_is_no_failed_step(self):
        self.run_step(["globex/one"])
        self.assertEqual(self.row("globex/one")["status"], "unreadable")

    def test_broker_503_is_failed_not_refused(self):
        self.broker.queue(503, {"error": "not now"})
        self.run_step([WEB, API], code=1)
        self.assertEqual([self.row(n)["status"] for n in (WEB, API)], ["failed", "failed"])
        self.assertEqual(self.meta("owners")["acme"]["status"], "failed")
        self.assertEqual(len(self.broker.requests), 1)

    def test_oldest_list_first(self):
        names = [WEB, API, DOCS]
        for name in names:
            self.repo(name)
        self.run_step([API])
        self.later()
        self.run_step([DOCS])
        self.later()
        # shop-web was never read and shop-api's list is older than docs-site's: by name it would be the reverse.
        self.run_step([DOCS, API, WEB])
        read = [p for p in self.gh.paths() if p.count("/") == 3]
        self.assertEqual(read, ["/repos/" + WEB, "/repos/" + API, "/repos/" + DOCS])
        self.later()
        self.put("/repos/" + DOCS, {"message": "boom"}, 500)
        self.run_step(names)
        self.later()
        self.run_step(names)
        self.assertEqual(self.gh.paths()[0], "/repos/" + DOCS)

    def test_time_runs_out_and_the_rest_come_first_next_time(self):
        names = [API, DOCS, WEB]
        for name in names:
            self.repo(name)

        def slow(request, handler):
            self.clock.t += collect.BUDGET_SECONDS + 1
            send(handler, 200, [])

        self.gh.on_call(alerts_path(API), slow)
        self.run_step(names)
        # By name: docs-site, shop-api, shop-web.
        self.assertEqual([self.row(n)["status"] for n in names], ["ok", "ok", "failed"])
        self.put(alerts_path(API), [])
        self.later()
        self.run_step(names)
        self.assertEqual(self.gh.paths()[0], "/repos/" + WEB)

    def test_handled_elsewhere_makes_no_call(self):
        self.repo(WEB)
        self.run_step([WEB, {"repo": "globex/one", "handled_by": "platform"}, {"repo": API, "handled_by": "platform"}])
        self.assertEqual([json.loads(r.body)["owner"] for r in self.broker.requests], ["acme"])
        self.assertEqual([p for p in self.gh.paths() if "shop-api" in p], [])
        row = self.row(API)
        self.assertEqual((row["handled_by"], row["status"]), ("platform", None))

    def test_all_handled_elsewhere_succeeds(self):
        self.run_step([{"repo": WEB, "handled_by": "platform"}])
        self.assertEqual((self.broker.requests, self.gh.requests), ([], []))

    def test_nothing_to_cover_succeeds(self):
        self.run_step([])
        self.assertEqual(self.meta("covered"), [])

    def test_the_lists_for_the_report(self):
        self.repo(WEB, [alert(1)])
        self.repo(API, [alert(1)])
        other = {"repo": "acme/infra", "projects": ["platform"], "why": "not_listed"}
        self.run_step([WEB, API], elsewhere=[other])
        self.assertEqual((self.meta("covered"), self.meta("elsewhere"), self.meta("collected_at")),
                         ([WEB, API], [other], self.now()))
        self.later()
        self.run_step([{"repo": "Acme/Shop-Web"}])
        conn = sp_db.connect(STATE)
        try:
            self.assertEqual([r["repo"] for r in sp_rules.repos(conn)], ["Acme/Shop-Web"])
        finally:
            conn.close()
        # What is no longer covered is kept, and closed by nothing.
        self.assertEqual(self.open_numbers(API), [1])

    def test_no_list_of_repositories_fails(self):
        with contextlib.redirect_stderr(io.StringIO()) as err:
            self.assertEqual(collect.main(clock=self.clock, sleep=self.waits.append), 1)
        self.assertIn("repos.json", err.getvalue())
        os.makedirs(os.path.join("in", "_github"))
        with open(os.path.join("in", "_github", "repos.json"), "w", encoding="utf-8") as f:
            f.write('{"version": 1, "covered": 3}')
        with contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(collect.main(clock=self.clock, sleep=self.waits.append), 1)


class ShapeTests(unittest.TestCase):
    def test_epss_shapes(self):
        for value, want in (({"percentage": 0.5, "percentile": 0.9}, 0.5), ([{"percentage": "0.25"}], 0.25),
                            ("0.00045", 0.00045), (0.5, 0.5), (None, None), ("high", None), ([], None),
                            ({}, None), ({"percentage": "nan"}, None), ({"percentage": 7}, None), (True, None),
                            ({"percentage": 10 ** 400}, None)):
            advisory = {} if value is None else {"epss": value}
            got, _ = sp_rules.alerts([alert(1, security_advisory=advisory)])
            self.assertEqual(got[1]["epss"], want, repr(value)[:40])

    def test_no_patched_version(self):
        for patched in (None, {}, {"identifier": None}, "2.0.0"):
            vulnerability = {"severity": "high", "first_patched_version": patched}
            got, _ = sp_rules.alerts([alert(1, security_vulnerability=vulnerability)])
            self.assertIsNone(got[1]["fixed"], patched)

    def test_severity(self):
        for vulnerability, advisory, want in (("low", "critical", "critical"), ("high", "medium", "high"),
                                              ("moderate", None, None), (None, "LOW", None),
                                              ("new-word", None, "high"), (None, None, "high")):
            got, others = sp_rules.alerts([alert(1, security_advisory={"severity": advisory},
                                                 security_vulnerability={"severity": vulnerability})])
            self.assertEqual((got[1]["severity"] if got else None, others), (want, 0 if want else 1),
                             (vulnerability, advisory))

    def test_an_alert_that_cannot_be_named_is_not_dropped(self):
        for bad in (None, 3, {}, {"number": True}, {"number": 0}, {"number": 1 << 70}):
            with self.assertRaises(sp_rules.Unavailable, msg=bad):
                sp_rules.alerts([bad])

    def test_purl(self):
        for ecosystem, package, want in (("npm", "@acme/ui", "pkg:npm/%40acme/ui"),
                                         ("go", "github.com/acme/x", "pkg:golang/github.com/acme/x"),
                                         ("pip", "Django_X", "pkg:pypi/django-x"),
                                         ("maven", "org.acme:core", "pkg:maven/org.acme/core"),
                                         ("npm", "a?b#c", "pkg:npm/a%3Fb%23c"), ("other", "x", "")):
            self.assertEqual(sp_rules.purl(ecosystem, package), want)


class StrangerTests(Case):
    BAD = "a\x00\x1b[31m\u200b\u202e\u2028\u2029\ud800z" + "y" * 400

    def test_strange_characters(self):
        bad = self.BAD
        first = alert(1, package=bad)
        first["dependency"].update(manifest_path=bad, scope=bad)
        first["dependency"]["package"]["ecosystem"] = bad
        first["security_advisory"].update(ghsa_id=bad, cve_id=bad, identifiers=[{"value": bad + "2"}])
        first["security_vulnerability"].update(vulnerable_version_range=bad, first_patched_version={"identifier": bad})
        self.repo(WEB, [first], releases=[{"tag_name": bad}], homepage=bad, files=[bad + "/wrangler.toml"])
        workflow = ".github/workflows/deploy%s.yml" % bad
        self.put("/repos/%s/git/trees/main?recursive=1" % WEB,
                 {"tree": [{"path": workflow, "type": "blob", "sha": "c" * 40, "size": 1},
                           {"path": bad + "/wrangler.toml", "type": "blob", "sha": "d" * 40, "size": 1}]})
        self.put("/repos/%s/git/blobs/%s" % (WEB, "c" * 40), blob("x"))
        self.run_step([{"repo": WEB}, {"repo": API, "handled_by": bad}],
                      elsewhere=[{"repo": bad, "projects": [bad], "why": bad}])

        texts = []

        def walk(value):
            if isinstance(value, dict):
                for k, v in value.items():
                    walk(k), walk(v)
            elif isinstance(value, list):
                for v in value:
                    walk(v)
            elif isinstance(value, str):
                if value[:1] in ("[", "{"):
                    walk(json.loads(value))
                else:
                    texts.append(value)

        for table in ("repo", "alert", "meta"):
            walk([list(r) for r in self.query("select * from %s" % table)])
        self.assertGreater(len(texts), 20)
        for text in texts:
            self.assertLessEqual(len(text), 200, ascii(text))
            self.assertEqual([c for c in text if unicodedata.category(c) in ("Cc", "Cf", "Zl", "Zp", "Cs")], [],
                             ascii(text))
        self.assertEqual(len(json.loads(self.row(WEB)["signs"])["found"]), 4)

    def test_names_from_github_are_encoded_into_addresses(self):
        self.repo(WEB, [alert(1)], default_branch="../x?y=1")
        self.put("/repos/%s/git/trees/main?recursive=1" % WEB,
                 {"tree": [{"path": ".github/workflows/a.yml", "type": "blob", "sha": "../../../../user", "size": 1}]})
        self.run_step([WEB])
        self.assertIn("/repos/%s/git/trees/..%%2Fx%%3Fy%%3D1?recursive=1" % WEB, self.gh.paths())
        self.assertEqual([p for p in self.gh.paths() if "blobs" in p or p.endswith("user")], [])
        self.assertTrue(json.loads(self.row(WEB)["signs"])["missed"])


class NoTokenTests(Case):
    def test_nothing_written_or_said_holds_a_token(self):
        value = "ghs_test"
        self.repo(WEB, [alert(1)], workflows={DEPLOY: "run: deploy"}, releases=[{"tag_name": "v1"}])
        self.repo(API)
        self.put(alerts_path(API), {"message": "Server Error"}, 500)
        self.repo(DOCS)
        self.put(alerts_path(DOCS), b"not json " + value.encode())
        self.repo(OLD)
        self.put("/repos/" + OLD, {"message": "Bad credentials"}, 401)
        self.run_step([WEB])
        self.run_step([WEB, API, DOCS, OLD, "globex/one"])
        script = os.path.join(helpers.SCRIPTS_DIR, "collect.py")
        done = subprocess.run([sys.executable, "-B", script], capture_output=True, timeout=30)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn(("Bearer " + value), [r.headers.get("authorization") for r in self.gh.requests])
        said = [done.stdout, done.stderr, self.said.encode()]
        for folder in ("out", "state"):
            for root, _, names in os.walk(folder):
                for name in names:
                    with open(os.path.join(root, name), "rb") as f:
                        said.append(f.read())
        self.assertGreater(len(said), 4)
        for blob_ in said:
            self.assertNotIn(value.encode(), blob_)
            self.assertNotIn(helpers.BEARER.encode(), blob_)


if __name__ == "__main__":
    unittest.main()
