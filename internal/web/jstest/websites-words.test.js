"use strict";
// #414 spec §6 words table: "Websites" replaces Also reachable / Domain / allowlist / Network on what the user reads. This sweeps the
// string literals of the page scripts and index.html's text for the old network words. Code names (egress_allow, "allowlist" as the
// proxy's mode value, kind ids) are not literals with a space, and the environment-variable allowlist is another thing (env names).
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

const STATIC = path.join(__dirname, "..", "static");
const OLD = /allowed hosts|extra hosts|also reachable|\bdomains?\b|\ballowlist\b/i;
const ALLOWED = [
  /environment allowlist/i, // the env-variable allowlist (profile env names), not websites
  /sign-in domains/i, // AWS sign-in URLs (the SSO start URL check)
];

// literals: every quoted string of a script that holds a space (a sentence or a label, not a code name), comments stripped.
function literals(src) {
  const noComments = src.replace(/^\s*\/\/.*$/gm, "").replace(/\s\/\/ [^\n"']*$/gm, "");
  const out = [];
  for (const m of noComments.matchAll(/"((?:[^"\\\n]|\\.)*)"|'((?:[^'\\\n]|\\.)*)'/g)) {
    const s = m[1] !== undefined ? m[1] : m[2];
    if (/\s/.test(s)) out.push(s);
  }
  return out;
}

test("no page script shows an old network word (Domain, allowlist, Also reachable, allowed or extra hosts)", () => {
  const hits = [];
  for (const f of fs.readdirSync(STATIC).filter((x) => x.endsWith(".js"))) {
    for (const s of literals(fs.readFileSync(path.join(STATIC, f), "utf8"))) {
      if (OLD.test(s) && !ALLOWED.some((a) => a.test(s))) hits.push(f + ": " + s);
    }
  }
  assert.deepStrictEqual(hits, []);
});

test("index.html's text has no old network word", () => {
  const text = fs.readFileSync(path.join(STATIC, "index.html"), "utf8").replace(/<script[\s\S]*?<\/script>/g, "").replace(/<[^>]*>/g, "\n");
  const hits = text.split("\n").map((l) => l.trim()).filter((l) => OLD.test(l) && !ALLOWED.some((a) => a.test(l)));
  assert.deepStrictEqual(hits, []);
});

test("a refused website or Allow any public website is named in website words in the save note", () => {
  const src = fs.readFileSync(path.join(STATIC, "profilepage.js"), "utf8");
  assert.match(src, /\["egress_allow", "a website"\]/);
  assert.match(src, /\["egress_open", "the Allow any public website setting"\]/);
});
