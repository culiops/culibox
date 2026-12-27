import json
import os
import unittest
from unittest import mock

import helpers
import rank
import sp_db
from fake_github import FakeProxy
from state_seed import CISA_PATH, NOW, Case, section

WEB, API, DOCS = "acme/shop-web", "acme/shop-api", "acme/docs-site"


class RankCase(Case):
    def fixes(self):
        conn = sp_db.connect(os.path.join("state", "state.db"))
        try:
            return rank.fixes(conn)
        finally:
            conn.close()

    def order(self):
        self.rank()
        return [(f["repo"]["repo"], f["folder"]) for f in self.fixes()]

    def ids(self):
        self.rank()
        return {(f["repo"]["repo"].lower(), f["folder"]): f["id"] for f in self.fixes()}


class OrderTests(RankCase):
    """Each test: two fixes that differ in one rule only. The one that must be first is last by name."""

    def two(self, first=(), second=(), first_answer=None, second_answer=None):
        self.put_repo(WEB, answer=first_answer)
        self.put_repo(API, answer=second_answer)
        self.put_alert(WEB, manifest="z/package-lock.json", **dict(first))
        self.put_alert(API, manifest="a/package-lock.json", **dict(second))
        self.assertEqual(self.order(), [(WEB, "z"), (API, "a")])

    def test_confirmed_on_the_internet_is_first(self):
        self.two(first_answer="on_internet")

    def test_no_answer_is_above_no(self):
        self.two(second_answer="not_on_internet")

    def test_on_cisa_list_is_first(self):
        self.on_cisa("CVE-2026-9999")
        self.two(first={"cve": "CVE-2026-9999"})

    def test_critical_before_high(self):
        self.two(first={"severity": "critical"})

    def test_run_time_before_development(self):
        self.two(second={"scope": "development"})

    def test_epss(self):
        self.two(first={"epss": 0.9}, second={"epss": None})

    def test_oldest_first(self):
        self.two(first={"first_seen": "2026-12-01T00:00:00Z"})

    def test_a_rule_beats_every_later_one(self):
        self.on_cisa("CVE-2026-9999")
        self.two(first={"cve": "CVE-2026-9999", "scope": "development", "epss": None},
                 second={"severity": "critical", "epss": 1, "first_seen": "2026-01-01T00:00:00Z"})

    def test_what_a_fix_is(self):
        self.put_repo(WEB)
        for manifest, ecosystem in (("web/package-lock.json", "npm"), ("web/package.json", "npm"),
                                    ("Web/package.json", "npm"), ("web/go.mod", "go"), ("go.mod", "go")):
            self.put_alert(WEB, manifest=manifest, ecosystem=ecosystem)
        self.rank()
        self.assertEqual(sorted((f["folder"], f["ecosystem"], len(f["alerts"])) for f in self.fixes()),
                         [("", "go", 1), ("Web", "npm", 1), ("web", "go", 1), ("web", "npm", 2)])

    def test_closed_handled_and_left_repositories_have_no_fix(self):
        self.put_repo(WEB)
        self.put_repo(API, handled_by="Web")
        self.put_repo(DOCS)
        self.put_alert(WEB, closed_at=NOW)
        self.put_alert(API)
        self.put_alert(DOCS)
        self.meta("covered", [WEB, API])
        self.assertEqual(self.order(), [])


class CisaTests(RankCase):
    def meta_of(self, name):
        got = self.query("select value from meta where key = ?", name)
        return json.loads(got[0][0]) if got else None

    def known(self):
        return [c for c, in self.query("select cve from exploited order by cve")]

    def output(self):
        with open(os.path.join("out", "output.json"), encoding="utf-8") as f:
            return json.load(f)

    def test_the_list_is_read(self):
        self.on_cisa("CVE-2026-0002", "CVE-2026-12345")
        self.rank()
        self.assertEqual(self.known(), ["CVE-2026-0002", "CVE-2026-12345"])
        self.assertEqual((self.meta_of("cisa_at"), self.meta_of("cisa_read")), (NOW, True))
        self.assertEqual(self.cisa.paths(), [CISA_PATH])
        self.assertEqual(self.output(), {"version": 1, "at": NOW, "fixes": 0, "cisa": "read"})

    def test_cisa_down(self):
        self.put_repo(WEB)
        self.put_alert(WEB, cve="CVE-2026-0007")
        self.on_cisa("CVE-2026-0007")
        self.rank()
        self.later(24)
        self.cisa_down()
        md, _ = self.run_both()
        self.assertEqual((self.meta_of("cisa_at"), self.meta_of("cisa_read")), (NOW, False))
        self.assertIn("Attackers use this hole now", md)
        self.assertIn("CISA 2026-12-26 14:17 (not read this time)", md)

    def test_never_read(self):
        self.cisa_down()
        md, _ = self.run_both()
        self.assertIn("CISA not read yet", md)
        self.assertEqual(self.output()["version"], 1)

    def test_what_is_no_list_keeps_the_last_one(self):
        self.on_cisa("CVE-2026-0002")
        self.rank()
        self.later()
        moved = {"Location": "/elsewhere"}
        for status, body, headers in ((200, b"<html>", ()), (200, [], ()), (200, {"vulnerabilities": []}, ()),
                                      (200, {"vulnerabilities": 7}, ()), (200, b"[" * 100000, ()),
                                      (200, {"vulnerabilities": [{"cveID": "CVE-1"}, {"cveID": 5}, "x",
                                                                 {"cveID": "CVE-2026-0003\n"},
                                                                 {"cveID": "cve-2026-0003"}]}, ()),
                                      (302, b"", moved), (404, b"", ())):
            self.cisa.routes[CISA_PATH] = [(status, body, headers)]
            self.rank()
            self.assertEqual(self.known(), ["CVE-2026-0002"], repr(body)[:40])
            self.assertEqual((self.meta_of("cisa_at"), self.meta_of("cisa_read")), (NOW, False), repr(body)[:40])
            self.assertIn("CISA's list was not read", self.said)
        self.assertNotIn("/elsewhere", self.cisa.paths())

    def test_a_list_over_20_mb_is_not_read(self):
        self.cisa.routes[CISA_PATH] = [(200, b'{"vulnerabilities": [{"cveID": "CVE-2026-0002"}]}' + b" " * (20 << 20),
                                        ())]
        self.rank()
        self.assertEqual((self.known(), self.meta_of("cisa_read")), ([], False))

    def test_an_entry_with_a_strange_id_is_left_out(self):
        self.on_cisa("CVE-2026-0002", "CVE-2026-0003<script>")
        self.rank()
        self.assertEqual(self.known(), ["CVE-2026-0002"])

    def test_the_test_address_must_be_this_machine(self):
        for value in ("http://example.com:80", "http://localhost:1", "https://127.0.0.1:1", "http://10.0.0.1:1",
                      "http://127.0.0.1:1/x", "x"):
            os.environ["SP_TEST_CISA_API"] = value
            self.rank(code=1)
            self.assertIn("SP_TEST_CISA_API must be http://127.0.0.1:<port>", self.said, value)

    def test_the_real_list_goes_through_the_proxy(self):
        del os.environ["SP_TEST_CISA_API"]
        with FakeProxy(status=403) as proxy:
            os.environ["HTTPS_PROXY"] = proxy.url
            self.rank()
            proxy.wait()
        self.assertTrue(proxy.heads[0].startswith(b"CONNECT www.cisa.gov:443 "), proxy.heads)
        self.assertIn("the proxy answered 403", self.said)


class NewestListTests(RankCase):
    """What is marked is what CISA's newest accepted list holds: a wrong answer is put right by the next good one."""

    def setUp(self):
        super().setUp()
        self.put_repo(WEB)
        self.put_alert(WEB, cve="CVE-2026-0007")

    def known(self):
        return [c for c, in self.query("select cve from exploited order by cve")]

    def dates(self):
        return self.query("select key, value from meta where key in ('cisa_at', 'cisa_read') order by key")

    def fix_id(self):
        conn = sp_db.connect(os.path.join("state", "state.db"))
        try:
            return rank.fixes(conn)[0]["id"]
        finally:
            conn.close()

    def many(self, n):
        return ["CVE-2026-%07d" % i for i in range(1000000, 1000000 + n)]

    def test_a_list_of_more_than_20000_ids_is_not_read(self):
        self.on_cisa("CVE-2026-0007")
        self.rank()
        before = (self.known(), self.fix_id())
        self.later()
        self.on_cisa(*self.many(20001))
        self.rank()
        self.assertEqual((self.known(), self.fix_id()), before)
        self.assertEqual(self.dates(), [("cisa_at", json.dumps(NOW)), ("cisa_read", "false")])
        self.assertIn("CISA's list was not read (the answer lists more than 20000 vulnerabilities)", self.said)
        md, _ = self.report()
        self.assertIn("Attackers use this hole now", md)
        self.assertIn("CISA 2026-12-26 14:17 (not read this time)", md)

    def test_a_list_of_20000_ids_is_read(self):
        self.on_cisa(*self.many(20000))
        self.rank()
        self.assertEqual(len(self.known()), 20000)

    def test_a_hole_that_leaves_the_list_loses_its_mark_and_is_not_new_when_it_comes_back(self):
        self.on_cisa("CVE-2026-0007", "CVE-2026-0008")
        md, _ = self.run_both()
        self.assertIn("Attackers use this hole now", md)
        marked = self.fix_id()
        self.later()
        self.on_cisa("CVE-2026-0008")
        md, got = self.run_both()
        self.assertEqual(self.known(), ["CVE-2026-0008"])
        self.assertNotIn("Attackers use this hole now", md)
        self.assertNotIn("attackers use", got[marked]["title"])
        self.later()
        self.on_cisa("CVE-2026-0007", "CVE-2026-0008")
        md, got = self.run_both()
        self.assertIn("Attackers use this hole now", md)
        self.assertEqual(self.group("fix"), [marked])

    def test_a_list_under_half_of_the_last_one_is_read_and_logged(self):
        self.on_cisa(*self.many(9))
        self.rank()
        self.assertNotIn("less than half", self.said)  # there was one id before
        for n, said in ((5, False), (2, True), (1, False), (4, False)):  # half and more is no line
            self.on_cisa(*self.many(n))
            self.rank()
            self.assertEqual("less than half" in self.said, said, n)
            self.assertEqual(len(self.known()), n)
            if said:
                self.assertEqual(self.said, "rank: CISA's list has 2 vulnerabilities, less than half of the 5 before\n")

    def test_the_first_good_list_cleans_what_older_lists_left(self):
        for cve in ("CVE-2026-0007", "CVE-2026-9998", "CVE-2026-9999"):
            self.write("insert into exploited(cve) values (?)", cve)
        self.cisa_down()
        self.rank()
        self.assertEqual(self.known(), ["CVE-2026-0007", "CVE-2026-9998", "CVE-2026-9999"])
        self.on_cisa("CVE-2026-0008")
        self.rank()
        self.assertEqual(self.known(), ["CVE-2026-0008"])

    def test_a_run_that_breaks_keeps_the_last_list_whole(self):
        self.on_cisa("CVE-2026-0007")
        self.rank()
        before = (self.known(), self.dates())
        self.later()
        self.on_cisa("CVE-2026-0008")
        with mock.patch.object(rank, "_number", side_effect=RuntimeError("broke")):
            with self.assertRaises(RuntimeError):
                self.rank()
        self.assertEqual((self.known(), self.dates()), before)


class LeftListTests(RankCase):
    """A CVE leaves CISA's list and comes back. The person is asked again only when they set the fix aside without
    having seen the mark."""

    def setUp(self):
        super().setUp()
        self.put_repo(WEB)
        self.put_alert(WEB, cve="CVE-2026-0007")
        md, _ = self.listing("CVE-2026-0007", "CVE-2026-0008")
        self.assertIn("Attackers use this hole now", md)
        self.first, = self.group("fix")

    def listing(self, *cves):
        self.later()
        self.on_cisa(*cves)
        return self.run_both()

    def short(self):
        md, got = self.listing("CVE-2026-0008")
        self.assertNotIn("Attackers use this hole now", md)
        return md, got

    def full(self):
        md, got = self.listing("CVE-2026-0007", "CVE-2026-0008")
        self.assertIn("CVE-2026-0007", [c for c, in self.query("select cve from exploited")])
        return md, got

    def known(self):
        row, = self.query("select known from fix")
        known = json.loads(row[0])
        return known["exploited"], known["exploited_left"]

    def test_nothing_was_skipped(self):
        self.short()
        self.assertEqual(self.known(), ([], ["CVE-2026-0007"]))
        self.full()
        self.assertEqual(self.known(), (["CVE-2026-0007"], []))
        self.assertEqual(self.group("fix"), [self.first])

    def test_skipped_while_the_mark_was_shown(self):
        self.answers.append((self.first, "skip"))
        for _, got in (self.short(), self.short(), self.full()):
            self.assertEqual(list(f for f in got if f.startswith("fix-")), [self.first])
            self.assertTrue(got[self.first]["collapsed"])
        self.assertEqual(self.known(), (["CVE-2026-0007"], []))

    def test_skipped_after_the_mark_was_gone(self):
        self.short()
        self.answers.append((self.first, "skip"))
        _, got = self.short()
        self.assertTrue(got[self.first]["collapsed"])
        _, got = self.full()
        again, = self.group("fix")
        self.assertEqual(again, self.first[:-1] + str(int(self.first[-1]) + 1))
        self.assertTrue(got[again]["needs_you"])
        self.full()  # once
        self.assertEqual(self.group("fix"), [again])
        self.assertEqual(self.known(), (["CVE-2026-0007"], []))

    def test_a_state_file_without_the_new_key(self):
        row, = self.query("select known from fix")
        known = json.loads(row[0])
        known.pop("exploited_left", None)
        self.write("update fix set known = ?", json.dumps(known))
        self.full()
        self.assertEqual(self.group("fix"), [self.first])
        self.short()
        self.full()
        self.assertEqual(self.group("fix"), [self.first])


class IdTests(RankCase):
    def setUp(self):
        super().setUp()
        self.put_repo(WEB)
        self.first = self.put_alert(WEB, manifest="Web/package-lock.json", cve="CVE-2026-0001")
        self.put_alert(WEB, manifest="Web/package-lock.json", cve="CVE-2026-0002")
        self.before = self.ids()

    def test_the_shape_of_an_id(self):
        self.assertRegex(self.before[(WEB, "Web")], r"^fix-[0-9a-f]{16}-1$")

    def test_six_quiet_runs_same_ids(self):
        for _ in range(6):
            self.later()
            self.assertEqual(self.ids(), self.before)

    def test_the_repository_is_one_whatever_its_case(self):
        self.write("update repo set repo = 'Acme/Shop-Web'")
        self.meta("covered", ["Acme/Shop-Web"])
        self.assertEqual(self.ids(), self.before)

    def test_one_alert_leaves_keeps_the_id(self):
        self.write("update alert set closed_at = ? where id = ?", NOW, self.first)
        self.assertEqual(self.ids(), self.before)
        self.assertEqual(self.ids(), self.before)

    def test_an_alert_that_was_fixed_and_is_back_makes_a_new_id_once(self):
        self.write("update alert set closed_at = ? where id = ?", NOW, self.first)
        self.ids()
        self.write("update alert set closed_at = null")
        after = self.ids()[(WEB, "Web")]
        self.assertEqual(after, self.before[(WEB, "Web")][:-1] + "2")
        self.assertEqual(self.ids()[(WEB, "Web")], after)

    def test_an_alert_that_is_back_is_not_one_the_person_skipped(self):
        self.write("update alert set closed_at = ? where id = ?", NOW, self.first)
        left = self.ids()[(WEB, "Web")]
        self.answers.append((left, "skip"))
        self.assertEqual(self.ids()[(WEB, "Web")], left)
        self.write("update alert set closed_at = null")
        self.assertNotEqual(self.ids()[(WEB, "Web")], left)

    def test_a_new_advisory_makes_a_new_id(self):
        self.put_alert(WEB, manifest="Web/package-lock.json")
        after = self.ids()[(WEB, "Web")]
        self.assertEqual(after, self.before[(WEB, "Web")][:-1] + "2")
        self.assertEqual(self.ids()[(WEB, "Web")], after)

    def test_first_time_on_cisa_list_makes_a_new_id_once(self):
        self.on_cisa("CVE-2026-0001")
        after = self.ids()[(WEB, "Web")]
        self.assertEqual(after, self.before[(WEB, "Web")][:-1] + "2")
        for listed in (("CVE-1999-0001",), ("CVE-2026-0001",), ()):  # a short list, the whole one, none
            self.on_cisa(*listed)
            self.assertEqual(self.ids()[(WEB, "Web")], after, listed)
        self.on_cisa("CVE-2026-0002")  # another of its CVEs, for the first time
        self.assertEqual(self.ids()[(WEB, "Web")], after[:-1] + "3")

    def gen(self):
        return int(self.ids()[(WEB, "Web")].rpartition("-")[2])

    def test_a_first_patched_version_makes_a_new_id_once(self):
        self.write("update alert set fixed = null where id = ?", self.first)
        self.write("delete from fix")
        self.assertEqual(self.gen(), 1)
        self.write("update alert set fixed = '2.0.0' where id = ?", self.first)
        self.assertEqual(self.gen(), 2)
        for fixed in (None, "2.0.0", "2.0.1"):
            self.write("update alert set fixed = ? where id = ?", fixed, self.first)
            self.assertEqual(self.gen(), 2, fixed)

    def test_gone_and_back_makes_a_new_id_once(self):
        self.write("update alert set closed_at = ?", NOW)
        self.assertEqual(self.ids(), {})
        self.assertEqual(self.ids(), {})
        self.write("update alert set closed_at = null")
        self.assertEqual(self.gen(), 2)
        self.assertEqual(self.gen(), 2)

    def test_what_was_not_read_to_the_end_is_not_gone(self):
        for status in ("cut", "failed", "alerts_off", "unreadable", "archived", None):
            self.write("update repo set status = ?", status)
            self.write("update alert set closed_at = ?", NOW)
            self.ids()
            self.write("update alert set closed_at = null")
            self.assertEqual(self.gen(), 1, status)

    def test_a_repository_that_left_or_is_handled_elsewhere_is_not_gone(self):
        self.meta("covered", [])
        self.assertEqual(self.ids(), {})
        self.meta("covered", [WEB])
        self.write("update repo set handled_by = 'Web', status = null")
        self.assertEqual(self.ids(), {})
        self.write("update repo set handled_by = null, status = 'ok'")
        self.assertEqual(self.gen(), 1)

    def test_a_new_fix_that_is_already_listed_starts_at_one(self):
        self.on_cisa("CVE-2026-0900")
        self.ids()
        self.put_alert(WEB, manifest="api/go.mod", ecosystem="go", cve="CVE-2026-0900")
        self.assertTrue(self.ids()[(WEB, "api")].endswith("-1"))


if __name__ == "__main__":
    unittest.main()
