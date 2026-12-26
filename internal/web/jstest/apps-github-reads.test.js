"use strict";
// The sentence of what an app reads on GitHub: the server's summary has it (internal/apps/needs/summary.go), and appsgithub.js says it
// again and drops the summary's line only when the two are the same. The file holds what the Go side really says
// (apps_github_reads_test.go), so words that change on one side fail here or there.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { appsGhTrim } = require("../static/appsgithub.js");

const cases = JSON.parse(fs.readFileSync(path.join(__dirname, "../testdata/apps-github-reads.json"), "utf8"));

test("the summary's line of what is read on GitHub is the one the dialog says itself", () => {
  assert.ok(cases.length >= 4);
  for (const c of cases) assert.deepStrictEqual(appsGhTrim({ github: c.github }, [c.reads, "reaches api.github.com"]), ["reaches api.github.com"], c.name);
});
