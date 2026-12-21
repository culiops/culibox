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

    @unittest.expectedFailure  # Task 5 adds oc_aws.TRAIL_REGIONS
    def test_trail_regions_match_manifest_egress(self):
        import oc_aws

        hosts = set(re.findall(r"^\s+- cloudtrail\.([a-z0-9-]+)\.amazonaws\.com\s*$", manifest_text(), re.M))
        self.assertEqual(set(oc_aws.TRAIL_REGIONS), hosts)

    def test_every_step_script_exists(self):
        ids = re.findall(r"^\s+command: \[python3, -B, scripts/([a-z_]+)\.py\]\s*$", manifest_text(), re.M)
        self.assertEqual(ids, ["fetch", "candidates", "detail", "verify", "report"])
        for i in ids + ["migrate"]:
            self.assertTrue(os.path.isfile(os.path.join(helpers.SCRIPTS_DIR, i + ".py")), i)


if __name__ == "__main__":
    unittest.main()
