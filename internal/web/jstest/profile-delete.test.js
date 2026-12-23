"use strict";
// One delete-profile confirm (#173 F78). The profile page (pfvDelete) and the Settings form (deleteProfile)
// used to carry the same question twice, word for word; both now ask deleteProfileAsk, which lives in
// profileform.js next to containmentConfirm, the other confirm the two share.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

const BODY = 'Delete the project "x"? Running sessions are unaffected. The project\'s saved folder and environment allowlist will be lost. This cannot be undone.';

// profileform.js as the page loads it: a classic script, askConfirm a global of shell.js.
function loadProfileForm(askConfirm) {
  const ctx = vm.createContext({ askConfirm });
  new vm.Script(read("profileform.js"), { filename: "profileform.js" }).runInContext(ctx);
  return ctx;
}

test("deleteProfileAsk asks today's exact question, in red, and answers what the dialog answered", async () => {
  const seen = [];
  const ctx = loadProfileForm(async (o) => { seen.push(o); return seen.length === 1; });
  assert.strictEqual(await ctx.deleteProfileAsk("x"), true);
  assert.strictEqual(await ctx.deleteProfileAsk("x"), false);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(seen[0])), { title: "Delete project", body: BODY, confirmLabel: "Delete", danger: true });
});

test("deleteProfileAsk puts the profile's own name in the question, quotes and all", async () => {
  let seen = null;
  const ctx = loadProfileForm(async (o) => { seen = o; return false; });
  await ctx.deleteProfileAsk('a "b" c');
  assert.match(seen.body, /^Delete the project "a "b" c"\? Running sessions/);
});

test("deleteProfileAsk says how many saved prompts and commands go with the project, and nothing when there are none", async () => {
  const seen = [];
  const ctx = loadProfileForm(async (o) => { seen.push(o.body); return false; });
  for (const n of [0, 1, 3, null, undefined]) await ctx.deleteProfileAsk("x", n);
  const at = "will be lost. ";
  assert.deepStrictEqual(seen.map((b) => b.slice(b.indexOf(at) + at.length)), [
    "This cannot be undone.",
    "Its 1 saved prompt or command goes with it. This cannot be undone.",
    "Its 3 saved prompts and commands go with it. This cannot be undone.",
    "Its saved prompts and commands go with it. This cannot be undone.",
    "This cannot be undone.",
  ]);
});

test("it is exported for node, and is one of profileform.js's own functions", () => {
  const m = require("../static/profileform.js");
  assert.strictEqual(typeof m.deleteProfileAsk, "function");
  assert.match(read("profileform.js"), /\nfunction deleteProfileAsk\(name, saved\) \{/);
});

test("the question's text is written once across the page scripts, and both callers ask deleteProfileAsk", () => {
  const files = fs.readdirSync(STATIC).filter((f) => /\.js$/.test(f));
  const holders = files.filter((f) => read(f).includes("Running sessions are unaffected. The project\\'s saved folder"));
  assert.deepStrictEqual(holders, ["profileform.js"]);
  const count = (read("profileform.js").match(/Running sessions are unaffected\./g) || []).length;
  assert.strictEqual(count, 1, "once in profileform.js");
  for (const f of ["app.js", "profilepage.js"]) {
    const src = read(f);
    assert.match(src, /await deleteProfileAsk\(name, (goes|await svGoesWith\(view\))\)/, f + " asks deleteProfileAsk, with what goes with the project");
    assert.ok(!/title: "Delete project"/.test(src), f + " carries no copy of the dialog");
  }
});

// The phone's Settings form (app.js deleteProfile), run as it is written.
function formDelete(o) {
  const app = read("app.js");
  const at = app.indexOf("async function deleteProfile(");
  const seen = { asked: [], errors: [], loads: 0 };
  const ctx = vm.createContext({
    profiles: [{ name: "x" }], pfLoaded: { rev: "r1" }, dkProfileRemove: () => ({}), deletePath: (n, d) => "/api/profiles/" + n + "?rev=" + d.rev,
    svGoesWith: async (v) => { assert.strictEqual(v.name, "x"); return o.goes; },
    deleteProfileAsk: async (n, saved) => { seen.asked.push([n, saved]); return true; },
    setDialogError: (id, m) => { seen.errors.push(m); }, loadProfiles: async () => { seen.loads++; },
    api: async () => { if (o.fail) throw o.fail; return o.answer === undefined ? null : o.answer; },
  });
  new vm.Script(app.slice(at, app.indexOf("\n}\n", at) + 3)).runInContext(ctx);
  return { ctx, seen };
}

test("the Settings form asks with what goes with the project, and shows what the server says is left", async () => {
  const t = formDelete({ goes: 3 });
  await t.ctx.deleteProfile("x");
  assert.deepStrictEqual([t.seen.asked, t.seen.errors, t.seen.loads], [[["x", 3]], [""], 1]);
  const w = formDelete({ goes: null, answer: { warning: "still in the saved list" } });
  await w.ctx.deleteProfile("x");
  assert.deepStrictEqual([w.seen.asked, w.seen.errors.at(-1), w.seen.loads], [[["x", null]], "still in the saved list", 1]);
});
