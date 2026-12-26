"""All steps in the engine's order against a fake GitHub, a fake broker and a fake CISA: once as separate processes,
and once with a fixed clock, which writes the report.json that the Go test TestShippedReportsParse reads."""
import base64
import calendar
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import unittest
from unittest import mock

import helpers
import collect
import migrate
import rank
import report
from fake_github import FakeBroker, FakeGitHub
from state_seed import CISA_PATH

STORED = os.path.join(helpers.HERE, "report.json")
UPDATE = "UPDATE_TESTDATA"

# Zero width, bidirectional, line and paragraph separators, a tag character, one that Python's tables do not know yet,
# and what markdown and HTML would read.
HOSTILE = "a\u200b\u202e\u2066b\u2028c\u2029d\x00\n\U000e0041\U00013439 [x](http://evil.example) <img src=x> `|`"
LONG = "n" * 400


def steps():
    """(id, script) of each step, as app.yaml orders them, after the state's migration."""
    with open(os.path.join(helpers.APP_DIR, "app.yaml"), encoding="utf-8") as f:
        text = f.read()
    migrate_script = re.search(r"migrate: \[python3, -B, (scripts/\w+\.py)\]", text).group(1)
    found = re.findall(r"id: (\w+), kind: code, command: \[python3, -B, (scripts/\w+\.py)\]", text)
    return [("", migrate_script)] + found


def alert(number, severity, package, manifest, fixed="2.0.0"):
    return {"number": number, "state": "open",
            "dependency": {"package": {"ecosystem": "npm", "name": package}, "manifest_path": manifest,
                           "scope": "runtime"},
            "security_advisory": {"ghsa_id": "GHSA-aaaa-bbbb-%04d" % number, "cve_id": "CVE-2026-%04d" % number,
                                  "severity": severity, "epss": {"percentage": 0.5}},
            "security_vulnerability": {"severity": severity, "vulnerable_version_range": "< 2.0.0",
                                       "first_patched_version": {"identifier": fixed} if fixed else None}}


def repository(gh, name, alerts=(), workflows=(), tag=None, **more):
    info = {"full_name": name, "default_branch": "main", "private": True, "archived": False, "homepage": None,
            "has_pages": False}
    info.update(more)
    gh.on("/repos/" + name, info)
    gh.on("/repos/%s/dependabot/alerts?state=open&per_page=100" % name, list(alerts))
    tree = []
    for path in workflows:
        sha = hashlib.sha1(path.encode("utf-8")).hexdigest()
        tree.append({"path": path, "type": "blob", "sha": sha, "size": 10})
        gh.on("/repos/%s/git/blobs/%s" % (name, sha),
              {"content": base64.b64encode(b"run: deploy").decode(), "encoding": "base64"})
    gh.on("/repos/%s/git/trees/main?recursive=1" % name, {"tree": tree, "truncated": False})
    gh.on("/repos/%s/releases?per_page=1" % name, [{"tag_name": tag, "draft": False}] if tag else [])


def fakes(case):
    """A project with every kind of thing to report, each name from a stranger hostile."""
    gh, broker = FakeGitHub(), FakeBroker()
    case.addCleanup(gh.close)
    case.addCleanup(broker.close)
    repository(gh, "acme/shop-web", [alert(1, "critical", HOSTILE, HOSTILE + "/package-lock.json"),
                                     alert(2, "high", LONG, LONG + "/package-lock.json", fixed=None),
                                     alert(3, "high", "left-pad", "web/package-lock.json"),
                                     alert(4, "medium", "tiny", "package-lock.json")],
               workflows=[".github/workflows/deploy%s.yml" % HOSTILE.replace("/", "")], tag=HOSTILE + LONG,
               homepage=HOSTILE)
    repository(gh, "acme/shop-api", [alert(5, "high", "lodash", "package-lock.json")], tag=LONG)
    repository(gh, "acme/docs-site")
    gh.on("/repos/acme/old-tool", {"full_name": "acme/old-tool", "default_branch": "main", "private": True,
                                   "archived": False})
    gh.on("/repos/acme/old-tool/dependabot/alerts?state=open&per_page=100",
          {"message": "Dependabot alerts are disabled for this repository."}, 403)
    gh.on(CISA_PATH, {"vulnerabilities": [{"cveID": "CVE-2026-0001"}]})
    listing = {"version": 1,
               "covered": [{"repo": r} for r in (
                   "acme/shop-web", "acme/shop-api", "acme/docs-site", "acme/old-tool", "acme/" + LONG,
                   "acme/bad \u200bname<b>\u2028", "gl\u202eobex/x")]
               + [{"repo": "acme/mine", "handled_by": HOSTILE}],
               "elsewhere": [{"repo": HOSTILE + LONG, "projects": [HOSTILE, LONG], "why": "not_listed"}]}
    return gh, broker, json.dumps(listing)


def read(path):
    with open(path, encoding="utf-8") as f:
        return f.read()


def set_answers(answers):
    os.makedirs(os.path.join("in", "_feedback"), exist_ok=True)
    with open(os.path.join("in", "_feedback", "feedback.json"), "w", encoding="utf-8") as f:
        json.dump({"version": 1, "answers": [{"finding_id": i, "answer": a} for i, a in answers]}, f)


class ChainTests(unittest.TestCase):
    def setUp(self):
        self.gh, self.broker, listing = fakes(self)
        for cm in (helpers.step_env(broker=self.broker, github=self.gh),
                   mock.patch.dict(os.environ, {"SP_TEST_CISA_API": self.gh.url}),
                   helpers.workdir(inputs={"_github/repos.json": listing})):
            cm.__enter__()
            self.addCleanup(cm.__exit__, None, None, None)
        self.said = ""

    def run_all(self):
        order = steps()
        self.assertEqual([s for s, _ in order], ["", "collect", "rank", "report"])
        for step, script in order:
            shutil.rmtree("out")
            os.makedirs("out")
            got = subprocess.run([sys.executable, "-B", os.path.join(helpers.APP_DIR, script)], capture_output=True,
                                 text=True, timeout=60)
            self.said += got.stdout + got.stderr
            self.assertEqual(got.returncode, 0, "%s: %s" % (script, got.stderr))
            if step:
                os.makedirs(os.path.join("in", step), exist_ok=True)
                shutil.copy(os.path.join("out", "output.json"), os.path.join("in", step, "output.json"))
        return read("out/report.md"), json.loads(read("out/report.json"))["findings"]

    def test_the_steps_in_their_order(self):
        md, first = self.run_all()
        self.assertEqual({f["group"] for f in first}, {"internet", "fix", "not-read"})
        _, second = self.run_all()
        self.assertEqual([f["id"] for f in second], [f["id"] for f in first])
        self.assertIn("GHSA-aaaa-bbbb-0001", md)
        written = md + self.said
        for folder in ("in", "out", "state"):
            for root, _, names in os.walk(folder):
                for name in names:
                    with open(os.path.join(root, name), "rb") as f:
                        written += f.read().decode("utf-8", "replace")
        for secret in ("ghs_test", helpers.BEARER):
            self.assertNotIn(secret, written)

    def test_testdata_is_current(self):
        now = calendar.timegm((2026, 12, 26, 14, 17, 0))

        def once():
            migrate.main()
            self.assertEqual(collect.main(clock=lambda: now, sleep=lambda s: None), 0)
            self.assertEqual(rank.main(clock=lambda: now), 0)
            self.assertEqual(report.main(clock=lambda: now), 0)
            return json.loads(read("out/report.json"))["findings"]

        with mock.patch("sys.stderr"):
            first = once()
            # One of each answer, so that the list also holds what was set aside.
            skip = next(f["id"] for f in first if f["title"].startswith("acme/shop-web (web)"))
            no = next(f["id"] for f in first if f["title"].startswith("Is acme/shop-api"))
            set_answers([(skip, "skip"), (no, "not_on_internet")])
            listed = once()
        self.assertEqual({f["collapsed"] for f in listed}, {True, False})
        got = read("out/report.json")
        if os.environ.get(UPDATE):
            with open(STORED, "w", encoding="utf-8") as f:
                f.write(got)
        self.assertEqual(got, read(STORED), "the chain writes another report.json than the stored one; when that is "
                         "meant, run: %s=1 python3 -B -m unittest test_chain" % UPDATE)


if __name__ == "__main__":
    unittest.main()
