"""Which words can be put into a skill's text: the app decides it in `check`, CuliBox again at the click
(internal/apps/findings ApplyEdit). One list of cases, read by both, so that they give the same answer. All data is
made up."""
import json
import os
import unittest

import helpers
import check

CASES = os.path.join(helpers.HERE, "..", "..", "..", "findings", "testdata", "apply.json")


class ApplyCaseTests(unittest.TestCase):
    def test_every_case(self):
        with open(CASES, encoding="utf-8") as f:
            cases = json.load(f)
        self.assertGreater(len(cases), 30)
        for case in cases:
            with self.subTest(case["name"]):
                changes, text = case["changes"], case["text"]
                try:
                    check.check_skill(changes, text, 0)  # 0: CuliBox has no rule about length
                    after = check.apply(text, check.spans_of(changes, text))
                except check.Refused:
                    after = None
                self.assertEqual(after, case["after"])
