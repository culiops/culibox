import os
import re
import unittest

import helpers
import oc_version


def manifest_text():
    with open(os.path.join(helpers.APP_DIR, "app.yaml"), encoding="utf-8") as f:
        return f.read()


class ManifestTests(unittest.TestCase):
    def test_version_matches_manifest(self):
        m = re.search(r"^version:\s*(\S+)\s*$", manifest_text(), re.M)
        self.assertIsNotNone(m)
        self.assertEqual(oc_version.APP_VERSION, m.group(1))

    def test_trail_regions_match_manifest_egress(self):
        import oc_aws

        hosts = set(re.findall(r"^\s+- cloudtrail\.([a-z0-9-]+)\.amazonaws\.com\s*$", manifest_text(), re.M))
        self.assertEqual(set(oc_aws.TRAIL_REGIONS), hosts)

    def test_every_step_script_exists(self):
        ids = re.findall(r"^\s+command: \[python3, -B, scripts/([a-z_]+)\.py\]\s*$", manifest_text(), re.M)
        self.assertEqual(ids, ["fetch", "candidates", "detail", "verify", "report"])
        for i in ids + ["migrate"]:
            self.assertTrue(os.path.isfile(os.path.join(helpers.SCRIPTS_DIR, i + ".py")), i)

    def test_step_deadline_fits_inside_each_paid_step_minutes(self):
        """A step's per-call deadline (oc_paid.STEP_DEADLINE_SECONDS) must leave at least two minutes before the
        engine's own limit, so lowering a step's minutes cannot silently defeat it."""
        import oc_paid

        text = manifest_text()
        for step in ("fetch", "detail"):
            m = re.search(r"^  - id: %s\n(?:(?!^  - id:).*\n)*?    limits:\n      minutes: (\d+)\s*$" % step, text, re.M)
            self.assertIsNotNone(m, "no limits.minutes found for step " + step)
            minutes = int(m.group(1))
            self.assertLessEqual(oc_paid.STEP_DEADLINE_SECONDS + 120, minutes * 60, "step " + step)


if __name__ == "__main__":
    unittest.main()
