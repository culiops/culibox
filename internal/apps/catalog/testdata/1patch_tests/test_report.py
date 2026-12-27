import json
import os
import random
import re
import unittest

import helpers
import report
import sp_rules
from state_seed import NOW, Case, section

WEB, API, DOCS, OLD = "acme/shop-web", "acme/shop-api", "acme/docs-site", "acme/old-tool"
ADVISORY = re.compile(r"GHSA-aaaa-bbbb-[0-9]{4}")


class FindingTests(Case):
    def test_a_question_and_a_fix_need_you(self):
        asked = self.put_repo(WEB, signs={"homepage": "shop.example.com", "deploy_workflow": "ship.yml"})
        self.put_alert(WEB, "critical", manifest="web/package-lock.json")
        self.put_alert(WEB, package="lodash", manifest="web/package-lock.json")
        md, got = self.run_both()
        question = got[asked]
        self.assertEqual((question["group"], question["needs_you"], question["collapsed"]), ("internet", True, False))
        self.assertEqual(question["options"], [{"id": "on_internet", "label": "On the internet"},
                                               {"id": "not_on_internet", "label": "Not on the internet"}])
        self.assertEqual(question["title"], "Is acme/shop-web on the internet? Found: a workflow that deploys, "
                                            "a website address.")
        fix_id, = self.group("fix")
        fix = got[fix_id]
        self.assertEqual(fix["options"], [{"id": "skip", "label": "Skip"}])
        self.assertTrue(fix["needs_you"])
        self.assertEqual(fix["title"], "acme/shop-web (web): 2 alerts, 1 critical. Update left-pad and 1 more.")
        self.assertIn("shop.example.com", section(md, "Is this on the internet?").replace("\\", ""))
        needs = section(md, "Needs you")
        self.assertIn("### 1. acme/shop-web, folder web (npm)", needs)
        self.assertIn("- Critical: left-pad. Update to 2.0.0 or newer.", needs)
        self.assertIn("Lists as of: GitHub 2026-12-26 14:17, CISA 2026-12-26 14:17.", md)

    def test_an_answer_stays_changeable_and_no_means_watched_only(self):
        asked = self.put_repo(WEB, answer="not_on_internet")
        ghsa = self.put_alert(WEB, "critical")
        md, got = self.run_both()
        self.assertEqual(list(got), [asked])
        self.assertEqual((got[asked]["collapsed"], got[asked]["needs_you"], len(got[asked]["options"])),
                         (True, False, 2))
        self.assertIn("acme/shop-web: not on the internet (your answer). 1 open alert: 1 critical.",
                      section(md, "Watched only"))
        self.assertNotIn(ghsa, md)
        self.assertIn("Set aside", md)

    def test_no_alert_asks_nothing(self):
        self.put_repo(WEB)
        self.put_repo(API, medium_low=3)
        md, got = self.run_both()
        self.assertEqual(got, {})
        watched = section(md, "Watched only")
        self.assertIn("- acme/shop-web: GitHub lists no open alert.", watched)
        self.assertIn("- acme/shop-api: GitHub lists no open critical or high alert.", watched)
        self.assertIn("3 open alerts are medium or low.", md)
        self.assertIn("Nothing needs you.", md)
        for word in ("clean", "safe"):
            self.assertNotIn(word, md.lower())
        with open(os.path.join("out", "report.json"), encoding="utf-8") as f:
            self.assertEqual(json.load(f)["findings"], [])

    def test_no_fix_yet(self):
        self.put_repo(WEB, answer="on_internet")
        self.put_alert(WEB, fixed=None)
        md, got = self.run_both()
        fix_id, = self.group("fix")
        self.assertTrue(got[fix_id]["needs_you"])
        self.assertEqual(got[fix_id]["title"], "acme/shop-web: 1 alert. No fix yet for left-pad.")
        self.assertIn("acme/shop-web", section(md, "No fix yet"))
        self.assertNotIn("###", section(md, "Needs you"))
        self.assertIn("No fix yet", section(md, "Needs you"))

    def test_the_order_of_the_sections(self):
        self.put_repo(WEB)
        self.put_repo(API)
        self.put_repo(DOCS, handled_by="Web")
        self.put_repo(OLD, medium_low=1)
        self.put_alert(WEB)
        self.put_alert(API, fixed=None)
        self.meta("elsewhere", [{"repo": "globex/x", "projects": ["Other"], "why": "not_listed"}])
        md, _ = self.run_both()
        self.assertEqual(re.findall(r"^## (.*)$", md, re.M),
                         ["Needs you", "Is this on the internet?", "No fix yet", "Watched only", "Medium and low",
                          "Not covered", "Handled by another project"])
        self.assertGreater(md.index("Lists as of:"), md.index("## Handled by another project"))

    def test_not_covered_is_named(self):
        self.put_repo(WEB)
        self.meta("elsewhere", [{"repo": "globex/x", "projects": ["Other", "Third"], "why": "not_listed"},
                                {"repo": "acme/mine", "projects": ["This"], "why": "token"}])
        md, _ = self.run_both()
        out = section(md, "Not covered")
        self.assertIn("- globex/x: in project Other, Third, not in this one.", out)
        self.assertIn("- acme/mine: reached with a personal token", out)

    def test_covered_twice_is_handled_once(self):
        self.put_repo(WEB, handled_by="Web")
        ghsa = self.put_alert(WEB)
        md, got = self.run_both()
        self.assertEqual(got, {})
        self.assertIn("- acme/shop-web: watched by this app in project Web.",
                      section(md, "Handled by another project"))
        self.assertNotIn(ghsa, md)
        self.assertNotIn("acme/shop-web", section(md, "Watched only"))

    def test_the_footer_dates_only_what_was_read_from_github(self):
        self.put_repo(WEB, handled_by="Web")
        md, _ = self.run_both()
        self.assertIn("\n\nLists as of: CISA 2026-12-26 14:17.\n", md)
        for status in ("failed", "unreadable", "alerts_off", "archived"):
            self.put_repo(API, status=status)
            md, _ = self.run_both()
            self.assertIn("\n\nLists as of: CISA 2026-12-26 14:17.\n", md, status)
        for status in ("ok", "cut"):  # one repository read, one refused
            self.put_repo(API, status=status)
            self.put_repo(DOCS, status="unreadable")
            md, _ = self.run_both()
            self.assertIn("Lists as of: GitHub 2026-12-26 14:17, CISA 2026-12-26 14:17.", md, status)

    def test_nothing_collected_is_not_a_report(self):
        self.write("delete from meta where key = 'collected_at'")
        self.feedback()
        self.run_main(report, code=1)
        self.assertFalse(os.path.exists(os.path.join("out", "report.json")))


class SkipTests(Case):
    def setUp(self):
        super().setUp()
        self.put_repo(WEB)
        self.ghsa = self.put_alert(WEB, cve="CVE-2026-0001")
        self.run_both()
        self.skipped, = self.group("fix")
        self.answers.append((self.skipped, "skip"))

    def test_skipped_is_set_aside_and_still_named(self):
        md, got = self.run_both()
        self.assertEqual((got[self.skipped]["collapsed"], got[self.skipped]["needs_you"]), (True, False))
        self.assertIn(self.ghsa, section(md, "Set aside by you"))
        self.assertNotIn(self.ghsa, section(md, "Needs you"))

    def back(self):
        _, got = self.run_both()
        now, = self.group("fix")
        self.assertNotEqual(now, self.skipped)
        self.assertTrue(got[now]["needs_you"])

    def test_skip_comes_back_with_a_new_advisory(self):
        self.put_alert(WEB)
        self.back()

    def test_skip_comes_back_when_exploited(self):
        self.on_cisa("CVE-2026-0001")
        self.back()

    def test_short_cisa_list_brings_nothing_back(self):
        self.on_cisa("CVE-2026-0001")
        self.run_both()
        now, = self.group("fix")
        self.answers.append((now, "skip"))
        for listed in (("CVE-1999-0001",), ("CVE-2026-0001",)):
            self.on_cisa(*listed)
            self.run_both()
            self.assertEqual(self.group("fix"), [], listed)
            self.assertEqual(self.group("fix", collapsed=True), [now])


class NotReadTests(Case):
    def one(self):
        md, got = self.run_both()
        ids = self.group("not-read")
        self.assertEqual(len(ids), 1, ids)
        self.assertEqual(got[ids[0]]["options"], [{"id": "leave", "label": "Leave it"}])
        self.assertTrue(got[ids[0]]["needs_you"])
        return md, got[ids[0]]

    def test_alerts_off_and_unreadable_are_findings_at_once(self):
        self.put_repo(WEB, status="alerts_off", listed_at=None)
        md, finding = self.one()
        self.assertRegex(finding["id"], r"^off-[0-9a-f]{16}-20261226$")
        self.assertIn("alerts are off", finding["title"])
        self.assertIn("acme/shop-web", section(md, "Needs you"))
        self.assertNotIn("GitHub lists no open", md)

        self.write("update repo set status = 'unreadable'")
        _, finding = self.one()
        self.assertTrue(finding["id"].startswith("unread-"), finding)
        self.assertIn("cannot be read", finding["title"])

    def test_renamed_or_taken_out(self):
        self.put_repo(WEB, status="unreadable")
        self.meta("missing", ["Acme/Shop-Web"])
        _, finding = self.one()
        self.assertIn("renamed or taken out of the GitHub App", finding["title"])

    def test_renamed_and_not_asked_this_time(self):
        self.put_repo(WEB, status="failed", listed_at=None)
        self.meta("missing", ["Acme/Shop-Web"])
        md, _ = self.run_both()
        self.assertIn("renamed or taken out of the GitHub App", section(md, "Watched only"))
        self.later(24)
        _, finding = self.one()
        self.assertTrue(finding["id"].startswith("stale-"), finding)
        self.assertIn("renamed or taken out of the GitHub App", finding["title"])

    def test_renamed_is_said_with_its_old_list(self):
        self.put_repo(WEB, status="failed")
        self.put_alert(WEB)
        self.meta("missing", [WEB])
        md, _ = self.run_both()
        self.assertIn("It was renamed or taken out of the GitHub App.", section(md, "Needs you"))

    def test_not_read_with_every_fix_skipped_is_still_named(self):
        self.put_repo(WEB)
        self.put_alert(WEB)
        self.run_both()
        skipped, = self.group("fix")
        self.answers.append((skipped, "skip"))
        self.write("update repo set status = 'failed'")
        md, _ = self.run_both()
        self.assertIn("- acme/shop-web: not read this time. 1 open alert: 1 high.", section(md, "Watched only"))

    def test_an_old_trouble_and_one_failed_read_is_not_stale(self):
        november = "2026-11-01T00:00:00Z"
        self.put_repo(OLD, status="failed", status_at=november, failing_at=NOW)
        md, got = self.run_both()
        self.assertEqual(got, {})
        self.assertIn("- acme/old-tool: not read this time.", section(md, "Watched only"))
        self.later(24)
        _, finding = self.one()
        self.assertRegex(finding["id"], r"^stale-[0-9a-f]{16}-20261226$")
        self.assertIn("since 2026-12-26 14:17", finding["title"])

    def test_archived_or_off_with_old_alerts_says_so(self):
        self.put_repo(WEB, status="archived")
        self.put_repo(API, status="alerts_off")
        self.put_repo(DOCS, status="unreadable")
        for name in (WEB, API, DOCS):
            self.put_alert(name)
        md, _ = self.run_both()
        self.assertNotIn("Not read this time", md)
        blocks = {name: block for block in section(md, "Needs you").split("\n### ")
                  for name in (WEB, API, DOCS) if block.partition("\n")[0].endswith("%s (npm)" % name)}
        self.assertIn("archived on GitHub, so this list from 2026-12-26 14:17 is not read again", blocks[WEB])
        self.assertIn("alerts are off for this repository, so this list is from 2026-12-26 14:17", blocks[API])
        self.assertIn("cannot be read now. This list is from 2026-12-26 14:17", blocks[DOCS])
        # Each is named by its entry, which says why it is old: no further line under Watched only.
        self.assertEqual(section(md, "Watched only"), "")

    def test_a_refused_owner_is_one_finding(self):
        self.put_repo(WEB, status="unreadable")
        self.put_repo(API, status="unreadable")
        self.put_repo("globex/x")
        self.meta("owners", {"acme": {"owner": "Acme", "status": "refused", "since": NOW}})
        md, finding = self.one()
        self.assertRegex(finding["id"], r"^owner-[0-9a-f]{16}-20261226$")
        self.assertIn("Acme", finding["title"])
        self.assertIn("2 repositories", finding["title"])
        needs = section(md, "Needs you")
        self.assertIn("acme/shop-web", needs)
        self.assertIn("acme/shop-api", needs)

    def test_a_refused_owner_is_told_what_to_do(self):
        self.put_repo(WEB, status="unreadable")
        self.meta("owners", {"acme": {"owner": "Ac\u202eme\n<b>", "status": "refused", "since": NOW}})
        md, _ = self.one()
        line, = [l for l in section(md, "Needs you").split("\n") if l.startswith("- CuliBox got no GitHub access")]
        self.assertIn(" On GitHub, check that the App of this project is installed for Acme\\<b\\> and may read "
                      "Dependabot alerts, code and metadata. First seen 2026-12-26 14:17. Not read: acme/shop-web.",
                      line)
        self.assertNotIn("GitHub connection", md)

    def test_not_read_for_24_hours_is_a_finding(self):
        self.put_repo(WEB, status="failed", listed_at="2026-12-25T10:00:00Z")
        self.put_repo(API, status="cut")
        ghsa = self.put_alert(WEB)
        self.later(23)
        md, _ = self.run_both()
        self.assertEqual(self.group("not-read"), [])
        self.assertIn("this list is from 2026-12-25 10:00", section(md, "Needs you"))
        self.assertIn("acme/shop-api: no critical or high alert in the part that was read. The list was not read to "
                      "its end.", section(md, "Watched only"))
        self.assertIn("Read to the end this time: 0.", md)
        self.later(1)
        md, got = self.run_both()
        stale = self.group("not-read")
        self.assertEqual(len(stale), 2)
        for i in stale:
            self.assertRegex(i, r"^stale-[0-9a-f]{16}-20261226$")
        titles = " ".join(got[i]["title"] for i in stale)
        self.assertIn("acme/shop-web has not been read since 2026-12-26 14:17", titles)
        self.assertIn("The alerts of acme/shop-api have not been read to the end since 2026-12-26 14:17", titles)
        for words in ("5,000", "5000", "too long", "too many", "more alerts than"):  # time running out cuts one too
            self.assertNotIn(words, md + titles)
        self.assertIn(ghsa, md)

    def test_never_read_and_under_24_hours_says_so(self):
        self.put_repo(WEB, status="failed", listed_at=None)
        md, got = self.run_both()
        self.assertEqual(got, {})
        self.assertIn("- acme/shop-web: not read this time. It was never read.", section(md, "Watched only"))

    def test_archived_is_said(self):
        self.put_repo(OLD, status="archived", listed_at=None)
        md, _ = self.run_both()
        self.assertIn("- acme/old-tool: archived on GitHub, so its alerts are not read.", section(md, "Watched only"))

    def test_broken_again_has_a_new_id(self):
        self.put_repo(WEB, status="alerts_off")
        _, first = self.one()
        _, same = self.one()
        self.assertEqual(first["id"], same["id"])
        self.put_repo(WEB)
        self.run_both()
        self.assertEqual(self.group("not-read"), [])
        # Off again the same day is the same id: a state that flips sends one message.
        self.put_repo(WEB, status="alerts_off", status_at="2026-12-26T23:00:00Z")
        _, flipped = self.one()
        self.assertEqual(flipped["id"], first["id"])
        self.put_repo(WEB)
        self.put_repo(WEB, status="alerts_off", status_at="2026-12-28T01:00:00Z")
        _, again = self.one()
        self.assertNotEqual(again["id"], first["id"])

    def test_left_is_set_aside_and_still_named(self):
        self.put_repo(WEB, status="alerts_off")
        _, finding = self.one()
        self.answers.append((finding["id"], "leave"))
        md, got = self.run_both()
        self.assertEqual((got[finding["id"]]["collapsed"], got[finding["id"]]["needs_you"]), (True, False))
        self.assertIn("acme/shop-web", section(md, "Set aside by you"))


class StateTests(Case):
    """How the state is read: what left the project stays in the tables, and a name can change its letters."""

    def test_a_repository_that_left_is_not_counted_or_shown(self):
        self.put_repo(WEB)
        here = self.put_alert(WEB)
        asked = self.put_repo(API, medium_low=9)
        gone = self.put_alert(API, "critical")
        self.run_both()
        self.meta("covered", [WEB])
        md, got = self.run_both()
        self.assertEqual(ADVISORY.findall(md), [here])
        self.assertNotIn(API, md)
        self.assertNotIn(gone, md)
        self.assertNotIn(asked, got)
        self.assertEqual(len(self.group("fix")), 1)
        self.assertIn("Open critical and high alerts: 1.", md)
        self.assertIn("Repositories watched: 1.", md)
        self.assertNotIn("medium or low", md)
        for words in ("fixed", "resolved", "closed"):
            self.assertNotIn(words, md.lower())

    def test_only_ok_is_read_to_its_end(self):
        self.put_repo(WEB, status=None, status_at=None, listed_at=None, medium_low=None)
        self.put_repo(API, status="something new")
        md, _ = self.run_both()
        self.assertIn("Repositories watched: 2. Read to the end this time: 0.", md)
        self.assertNotIn("GitHub lists no open", md)
        watched = section(md, "Watched only")
        for name in (WEB, API):
            self.assertIn("- %s: not read this time." % name, watched)

    def test_alerts_kept_under_an_old_spelling_are_found(self):
        self.put_repo(WEB)
        ghsa = self.put_alert("Acme/Shop-Web")
        md, _ = self.run_both()
        self.assertIn(ghsa, section(md, "Needs you"))
        self.assertEqual(len(self.group("fix")), 1)
        self.assertNotIn("GitHub lists no open", md)


class CisaUnreadTests(Case):
    def setUp(self):
        super().setUp()
        self.put_repo(WEB)

    def finding(self):
        md, got = self.run_both()
        found = [i for i in self.group("not-read") + self.group("not-read", collapsed=True) if i.startswith("cisa-")]
        return md, got[found[0]] if found else None

    def test_not_read_for_7_days_needs_you(self):
        self.finding()  # read on the first day
        self.cisa_down()
        self.later(24)
        self.assertIsNone(self.finding()[1])
        self.later(7 * 24 - 1)
        self.assertIsNone(self.finding()[1])
        self.later(1)
        md, got = self.finding()
        self.assertEqual(got["id"], "cisa-20261227")
        self.assertEqual((got["needs_you"], got["options"]), (True, [{"id": "leave", "label": "Leave it"}]))
        self.assertEqual(got["title"], "The list of holes attackers use (from CISA) could not be read since "
                                       "2026-12-27 14:17, so this report cannot mark new ones.")
        needs = section(md, "Needs you")
        self.assertIn("could not be read since 2026-12-27 14:17", needs)
        self.assertIn("www\\.cisa.gov", needs)
        self.on_cisa("CVE-1999-0001")
        self.assertIsNone(self.finding()[1])
        self.cisa_down()
        self.assertIsNone(self.finding()[1])

    def test_never_read(self):
        self.cisa_down()
        self.assertIsNone(self.finding()[1])
        self.later(7 * 24)
        md, got = self.finding()
        self.assertEqual(got["id"], "cisa-20261226")
        self.assertTrue(got["title"].endswith("so this report cannot mark them."), got["title"])
        self.answers.append((got["id"], "leave"))
        md, got = self.finding()
        self.assertEqual((got["collapsed"], got["needs_you"]), (True, False))
        self.assertIn("could not be read since", section(md, "Set aside by you"))

    def test_one_failed_read_after_a_long_pause_is_not_7_days(self):
        self.finding()
        self.cisa_down()
        self.later(30 * 24)
        self.assertIsNone(self.finding()[1])


class RoomTests(Case):
    """report.md has a size. What was not read is named whatever its size; the rest gives way."""

    def named(self, md, names):
        written = md.replace("\\", "")
        self.assertEqual([n for n in names if not re.search(re.escape(n) + r"(?![0-9a-z])", written)], [])

    def refused(self, total):
        names = ["acme/repo-%03d" % i for i in range(total)]
        for name in names:
            self.put_repo(name, status="unreadable", listed_at=None)
        self.meta("owners", {"acme": {"owner": "acme", "status": "refused", "since": NOW}})
        md, _ = self.run_both()
        self.named(md, names)
        self.answers.append((self.group("not-read")[0], "leave"))
        md, _ = self.run_both()
        self.named(md, names)

    def test_30_repositories_of_a_refused_owner(self):
        self.refused(30)

    def test_100_repositories_of_a_refused_owner(self):
        self.refused(100)

    def test_every_repository_that_was_not_read_is_named(self):
        long, names = "x" * 100, []
        statuses = ("alerts_off", "unreadable", "failed", "cut", "archived")
        for i in range(600):
            name = "acme/%s-%03d" % (long, i)
            names.append(name)
            self.put_repo(name, status=statuses[i % 5], answer="not_on_internet" if i % 3 == 0 else None)
        md, _ = self.run_both()
        self.named(md, names)
        self.assertLess(len(md.encode("utf-8")), 256 << 10)

    def big_blocks(self, n, **alert):
        for i in range(n):
            name = "acme/big-%02d" % i
            self.put_repo(name)
            for _ in range(100):
                self.put_alert(name, package="p" * 90, fixed="1" * 50, **alert)

    def test_a_repository_whose_entry_does_not_fit_is_still_named(self):
        self.big_blocks(20)
        self.put_repo("acme/zz-failed", status="failed")
        self.put_alert("acme/zz-failed", epss=0)
        md, _ = self.run_both()
        self.assertNotIn("### 20.", md)
        self.assertIn("- acme/zz-failed: not read this time.", section(md, "Watched only"))

    def test_the_most_urgent_entries_are_the_ones_written(self):
        self.big_blocks(20)
        self.put_repo("acme/zz-hot", answer="on_internet")
        ghsa = self.put_alert("acme/zz-hot", fixed=None)
        md, _ = self.run_both()
        self.assertIn(ghsa, section(md, "No fix yet"))
        written = len(re.findall(r"^### [0-9]+\. ", md, re.M))
        self.assertLess(written, 21)
        self.assertIn("%d more entries" % (21 - written), md)
        # The written ones are the first of the order: no less urgent entry stands where a more urgent one was left.
        self.assertEqual(re.findall(r"acme/big-([0-9]+)", section(md, "Needs you")),
                         ["%02d" % i for i in range(written - 1)])

    def test_left_is_not_lost_behind_the_skipped_and_the_cut_are_counted(self):
        long = "f" * 150
        self.put_repo(WEB)
        for n in range(300):
            self.put_alert(WEB, manifest="%s%03d/a.json" % (long, n))
        self.run_both()
        self.answers += [(i, "skip") for i in self.group("fix")]
        self.put_repo(OLD, status="alerts_off")
        self.run_both()
        self.answers += [(i, "leave") for i in self.group("not-read")]
        md, _ = self.run_both()
        aside = section(md, "Set aside by you")
        self.assertIn("off for acme/old-tool", aside)
        shown = len(re.findall(r"you skipped", aside))
        self.assertLess(shown, 300)
        self.assertIn("and %d more skipped entries, with %d alerts." % (300 - shown, 300 - shown), aside)


class TitleTests(Case):
    def test_a_folder_that_was_cut_says_so(self):
        self.put_repo(WEB)
        for folder in ("a" * 36 + "/app", "b" * 37 + "/app"):  # 40 characters fit, 41 do not
            self.put_alert(WEB, manifest=folder + "/package-lock.json")
        _, got = self.run_both()
        titles = sorted(got[i]["title"].split(":")[0] for i in self.group("fix"))
        self.assertEqual(titles, ["%s (%s/app)" % (WEB, "a" * 36), "%s (%s/a\u2026)" % (WEB, "b" * 37)])

    def test_the_warning_and_the_counts_are_never_cut(self):
        self.on_cisa("CVE-2026-0001")
        name = "acme/" + "r" * 100
        self.put_repo(name)
        for fixed in ("2.0.0", None):
            self.put_alert(name, "critical", package="p" * 200, manifest="f" * 150 + "/a", fixed=fixed,
                           cve="CVE-2026-0001")
        _, got = self.run_both()
        title = got[self.group("fix")[0]]["title"]
        self.assertIn(": 2 alerts, 2 critical, attackers use one now. Update p", title)

    def test_the_sentence_over_the_questions_is_true(self):
        self.put_repo(WEB)
        self.put_alert(WEB)
        md, _ = self.run_both()
        self.assertIn("Until you answer, a repository is treated as if it is on the internet.",
                      section(md, "Is this on the internet?"))
        self.assertNotIn("is listed first", md)


class WholeTests(Case):
    def test_every_critical_and_high_is_in_the_report(self):
        chance = random.Random(20261226)
        expected, watched_only, hidden = set(), {}, set()
        for i in range(30):
            name = "acme/repo-%02d" % i
            answer = chance.choice([None, "on_internet", "not_on_internet"])
            status = chance.choice(["ok", "ok", "cut", "failed", "alerts_off", "unreadable", "archived"])
            handled = "Web" if i % 9 == 8 else None
            self.put_repo(name, status=status, answer=answer, handled_by=handled)
            for _ in range(chance.randrange(6)):
                closed = NOW if chance.random() < 0.2 else None
                ghsa = self.put_alert(name, chance.choice(["critical", "high"]),
                                      manifest="%s/package-lock.json" % chance.choice(["a", "b", "c"]),
                                      fixed=chance.choice(["2.0.0", None]), closed_at=closed,
                                      scope=chance.choice(["runtime", "development", None]))
                if closed or handled:
                    hidden.add(ghsa)
                elif answer == "not_on_internet":
                    watched_only[name] = watched_only.get(name, 0) + 1
                    hidden.add(ghsa)
                else:
                    expected.add(ghsa)
        md, _ = self.run_both()
        self.assertEqual(set(ADVISORY.findall(md)), expected)
        self.assertGreater(len(hidden), 5)
        for name, count in watched_only.items():
            line, = [x for x in section(md, "Watched only").splitlines() if x.startswith("- %s:" % name)]
            self.assertIn("%d open alert%s:" % (count, "" if count == 1 else "s"), line)
        fixes = {(r, m) for r, m in self.query(
            "select a.repo, a.manifest from alert a join repo r on r.repo = a.repo where a.closed_at is null and "
            "r.handled_by is null and coalesce(r.answer, '') != 'not_on_internet'")}
        self.assertEqual(len(self.group("fix")), len(fixes))

    def test_600_findings(self):
        asked = set()
        for i in range(3):
            asked.add(self.put_repo("acme/repo-%d" % i))
        for n in range(597):
            self.put_alert("acme/repo-%d" % (n % 3), manifest="pkg%03d/package-lock.json" % n)
        md, _ = self.run_both()
        self.assertEqual(len(self.listed), 500)
        self.assertEqual({f["id"] for f in self.listed[:3]}, asked)
        self.assertIn("and 100 more", md)
        self.assertEqual(len(set(ADVISORY.findall(md))), 597)

    def test_what_is_not_read_is_never_cut_off_the_list(self):
        for i in range(2):
            self.put_repo("acme/repo-%d" % i, answer="not_on_internet" if i else None)
        self.put_repo(OLD, status="alerts_off")
        for n in range(520):
            self.put_alert("acme/repo-0", manifest="pkg%03d/package-lock.json" % n)
        self.put_alert("acme/repo-1")
        self.run_both()
        self.assertEqual(len(self.group("not-read")), 1)
        self.assertEqual(len(self.group("internet", collapsed=True)), 1, "an answer can still be changed")

    def test_the_page_can_show_the_report(self):
        long = "x" * 200
        for i in range(60):
            self.put_repo("acme/repo-%02d" % i)
            for n in range(20):
                self.put_alert("acme/repo-%02d" % i, package=long, manifest="%s%d/a.json" % (long[:150], n % 10),
                               fixed=long)
        self.put_repo(OLD)
        for n in range(3000):
            self.put_alert(OLD, "critical", manifest="one/package-lock.json")
        self.meta("elsewhere", [{"repo": "globex/%d-%s" % (n, long), "projects": [long], "why": "token"}
                                for n in range(2000)])
        md, _ = self.run_both()
        # The run page shows a report.md of at most 256 KiB.
        self.assertLess(len(md.encode("utf-8")), 256 << 10)
        self.assertRegex(section(md, "Not covered"), r"and [0-9]+ more")
        self.assertRegex(md, r"[0-9]+ more entries")
        self.assertIn("more alerts in this folder", md)
        self.assertIn("Lists as of:", md)


HOSTILE = ("a\u200b\u202eb\u2028c\u2029d\x00\x07\U000e0041\U00013439 [x](http://evil.example) <img src=x> "
           "www.evil.example me@evil.example `t` | ~ # *")


class StrangerTests(Case):
    def test_strangers_text_is_escaped(self):
        name = "acme/shop-web](http://evil.example)<b>\u202e"
        self.put_repo(name, status="alerts_off")
        self.put_repo(WEB, signs={"release": HOSTILE, "homepage": "http://evil.example/x", "wrangler": HOSTILE,
                                  "deploy_workflow": HOSTILE})
        self.put_alert(WEB, package=HOSTILE, manifest=HOSTILE + "/x.json", fixed=HOSTILE, ecosystem=HOSTILE,
                       ghsa="<a href=x>")
        self.put_repo(API, handled_by=HOSTILE)
        self.meta("elsewhere", [{"repo": HOSTILE, "projects": [HOSTILE], "why": HOSTILE}])
        md, got = self.run_both()
        bare = re.sub(r"\\.", "", md)
        for raw in ("<img", "<b>", "<a ", "](", "http://", "www.evil", "me@evil", "`"):
            self.assertNotIn(raw, bare, raw)
        for bad in "\u200b\u202e\u2028\u2029\x00\x07\U000e0041":
            self.assertNotIn(bad, md, repr(bad))
        for finding in got.values():
            texts = [finding["title"]] + [o["label"] for o in finding["options"]]
            for text, limit in zip(texts, [200] + [24] * 4):
                self.assertTrue(0 < len(text) <= limit, text)
                self.assertFalse(re.search("[\x00-\x1f\u200b\u202e\u2028\u2029\U000e0041\U00013439]", text), repr(text))

    def test_long_names_are_cut(self):
        self.put_repo("acme/" + "r" * 400, status="alerts_off")
        self.put_repo(WEB)
        self.put_alert(WEB, package="p" * 400, manifest="f" * 400 + "/x")
        _, got = self.run_both()
        self.assertTrue(all(len(f["title"]) <= 200 for f in got.values()))


if __name__ == "__main__":
    unittest.main()
