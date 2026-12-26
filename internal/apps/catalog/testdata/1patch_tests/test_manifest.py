import os
import re
import unittest

import helpers
import sp_text


def manifest_text():
    with open(os.path.join(helpers.APP_DIR, "app.yaml"), encoding="utf-8") as f:
        return f.read()


def block(name):
    """The indented lines under a top-level name of app.yaml."""
    m = re.search(r"^%s:\n((?:  .*\n)+)" % name, manifest_text(), re.M)
    return m.group(1) if m else ""


class ManifestTests(unittest.TestCase):
    def test_the_app_name(self):
        self.assertEqual(sp_text.APP, helpers.APP)
        self.assertRegex(manifest_text(), r"(?m)^app: %s$" % helpers.APP)

    def test_it_speaks_only_when_needed(self):
        self.assertRegex(manifest_text(), r"(?m)^notify: needs_you$")
        self.assertRegex(manifest_text(), r'(?m)^schedule: \{ default: "17 \*/4 \* \* \*", timezone: host, '
                                          r"missed: catch_up_once \}$")

    def test_the_permissions_only_read(self):
        found = re.findall(r"permissions: \{([^}]*)\}", manifest_text())
        self.assertEqual(found, [" vulnerability_alerts: read, contents: read, metadata: read "])
        self.assertNotIn("write }", manifest_text())

    def test_the_hosts(self):
        self.assertEqual(re.findall(r"egress: \[([^\]]*)\]", block("sources")), ["api.github.com", "www.cisa.gov"])
        self.assertEqual(manifest_text().count("egress"), 2)

    def test_the_steps(self):
        steps = re.findall(r"- \{ id: (\w+), kind: (\w+), command: \[python3, -B, scripts/(\w+)\.py\], "
                           r"(?:inputs: \[[\w, ]*\], )?sources: (\w+),", block("steps"))
        self.assertEqual(steps, [("collect", "code", "collect", "github"), ("rank", "code", "rank", "exploited"),
                                 ("report", "code", "report", "none")])
        for name, *_ in steps + [("migrate",)]:
            self.assertTrue(os.path.isfile(os.path.join(helpers.SCRIPTS_DIR, name + ".py")), name)


if __name__ == "__main__":
    unittest.main()
