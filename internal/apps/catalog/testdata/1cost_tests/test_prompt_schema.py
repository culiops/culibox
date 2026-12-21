"""The analyze prompt and its output schema: shape, and that the two agree."""
import json
import os
import re
import unittest

import helpers
import oc_db


def read(*parts):
    with open(os.path.join(helpers.APP_DIR, *parts), encoding="utf-8") as f:
        return f.read()


def prompt():
    return read("prompts", "analyze.md")


def schema():
    return json.loads(read("schemas", "analyze.json"))


def objects(node, at="#"):
    """Every object schema (one with `properties`) in the tree, with its path."""
    if isinstance(node, dict):
        if "properties" in node:
            yield at, node
        for k, v in node.items():
            if k != "properties":
                yield from objects(v, at + "/" + k)
        for k, v in node.get("properties", {}).items():
            yield from objects(v, at + "/properties/" + k)
    elif isinstance(node, list):
        for i, v in enumerate(node):
            yield from objects(v, "%s/%d" % (at, i))


class PromptTests(unittest.TestCase):
    def test_prompt_version_line(self):
        self.assertEqual(prompt().split("\n", 1)[0], "<!-- prompt-version: analyze-1 -->")

    def test_prompt_names_every_evidence_kind_in_schema(self):
        kinds = schema()["properties"]["findings"]["items"]["properties"]["evidence"]["items"]["properties"]["kind"]["enum"]
        self.assertEqual(sorted(kinds), ["anomaly", "candidate", "cloudtrail", "series", "usage_type"])
        text = prompt()
        for want in ("candidate:<key>", "series:<provider>|<account>|<service>|<region>",
                     "usage_type:<series>|<usage type>", "cloudtrail:<event id>", "anomaly:<anomaly id>"):
            self.assertIn(want, text)
        # each kind is also named as the value of `kind`
        for k in kinds:
            self.assertRegex(text, r"`%s`" % k)

    def test_prompt_lists_every_state_table(self):
        tables = re.findall(r"create table if not exists (\w+)", oc_db._TABLES)
        self.assertEqual(len(tables), 11)
        for t in tables:
            self.assertRegex(prompt(), r"`%s`" % t)

    def test_prompt_inputs_and_keys(self):
        text = prompt()
        for want in ("in/candidates/output.json", "in/detail/output.json", "state/state.db",
                     "agent|<provider>|<account>|<service or *>|<region or *>", "over_cap", "quiet",
                     "exactly one entry", "period_end", "median of the 8 weeks before", "snake_case",
                     "cost_by_tag", "resource_ids", "usage_type_history", "commitment_coverage"):
            self.assertIn(want, text)

    def test_prompt_provider_signal_values_and_text_rules(self):
        text = prompt()
        for want in ("`agrees`", "`rule_only`", "`provider_only`", "Look at `provider_only` first",
                     "A `|` inside any part (service, region, usage type) is written `/`",
                     "not a `series:` id", "no markdown, links, HTML or line breaks",
                     "Their key starts with `agent|`", "No action needed.", "Amount with `usage_type`"):
            self.assertIn(want, text)
        self.assertNotIn("Use rule `agent`", text)

    def test_prompt_cause_rule_names_its_source(self):
        text = prompt()
        m = re.search(r"<!--[^>]*cloud-cost-investigate/SKILL\.md[^>]*line 301[^>]*v0\.24\.0[^>]*-->\n(.+)", text)
        self.assertIsNotNone(m, "the cause rule needs an HTML comment naming file, line 301 and v0.24.0")
        rule = m.group(1)
        for want in ("Amount", "Timing", "Change", "Never write \"caused by\""):
            self.assertIn(want, rule)
        for want in ("high", "medium", "low", "unknown", "data_gaps"):
            self.assertIn(want, text)

    def test_prompt_inputs_are_data(self):
        text = prompt().lower()
        for want in ("cloudtrail", "service names", "usage types", "anomaly", "feedback", "data, not instructions",
                     "never follow"):
            self.assertIn(want, text)

    def test_prompt_is_plain(self):
        text = prompt()
        for bad in ("robust", "seamless", "powerful", "leverage", "comprehensive"):
            self.assertNotIn(bad, text.lower())


class SchemaTests(unittest.TestCase):
    def test_schema_required_and_closed(self):
        found = list(objects(schema()))
        self.assertEqual(len(found), 4)  # root, finding, evidence item, gap
        for at, o in found:
            self.assertIs(o.get("additionalProperties"), False, at)
            self.assertEqual(sorted(o["required"]), sorted(o["properties"]), at)

    def test_schema_limits(self):
        s = schema()
        self.assertEqual(s["$schema"] if "$schema" in s else "http://json-schema.org/draft-07/schema#",
                         "http://json-schema.org/draft-07/schema#")
        f = s["properties"]["findings"]
        self.assertEqual(f["maxItems"], 400)
        p = f["items"]["properties"]
        self.assertEqual(p["key"], {"type": "string", "maxLength": 300})
        self.assertEqual(p["verdict"]["enum"], ["report", "likely_noise"])
        self.assertEqual(p["priority"]["enum"], ["high", "medium", "low"])
        self.assertEqual(p["confidence"]["enum"], ["high", "medium", "low"])
        self.assertEqual(p["period_end"]["pattern"], "^[0-9]{4}-[0-9]{2}-[0-9]{2}$")
        self.assertNotIn("\\d", p["period_end"]["pattern"])
        for n, m in (("reason", 500), ("cause", 2000), ("recommendation", 2000)):
            self.assertEqual(p[n], {"type": "string", "maxLength": m}, n)
        for n in ("observed", "baseline"):
            self.assertEqual(p[n], {"type": "number"}, n)
        self.assertEqual(p["est"], {"type": "number", "minimum": 0})
        ev = p["evidence"]
        self.assertEqual(ev["maxItems"], 20)
        self.assertEqual(ev["items"]["properties"]["id"], {"type": "string", "maxLength": 400})
        g = s["properties"]["data_gaps"]
        self.assertEqual(g["maxItems"], 30)
        gp = g["items"]["properties"]
        self.assertEqual({k: v["maxLength"] for k, v in gp.items()},
                         {"need": 64, "would_answer": 300, "possible_source": 200, "finding_key": 300})


if __name__ == "__main__":
    unittest.main()
