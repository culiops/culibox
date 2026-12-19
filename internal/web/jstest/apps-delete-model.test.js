"use strict";
// appsdelete.js (apps phase 1, task F5): the Delete dialog of an app as data. The facts and their token are the server's
// (GET …/delete-facts, internal/web/apps_api.go deleteFacts); this model keeps what the person did (Export pressed, "Delete without
// exporting" ticked) and decides when Delete is on. Delete is on only with the facts read, and after Export has been pressed or the
// person has said, in a tick of their own, that they delete without one. It posts exactly the token of the facts that are on screen.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const M = require("../static/appsdelete.js");

const FACTS = { runs: 12, first_run: "2026-12-04T07:00:12+07:00", last_run: "2026-12-18T07:00:09+07:00", reports: 9, state_bytes: 1572864, facts_token: "tok-1" };
const fresh = () => M.appsDelNew({ project: "infra-prod", app: "cost-watch" });
function loaded(over) {
  const st = fresh();
  const a = M.appsDelAsk(st);
  assert.ok(M.appsDelTake(st, a.seq, Object.assign({}, FACTS, over)));
  return st;
}

test("the facts are read from GET …/delete-facts, with the project and the app encoded", () => {
  assert.strictEqual(M.appsDelAsk(fresh()).path, "/api/projects/infra-prod/apps/cost-watch/delete-facts");
  const odd = M.appsDelNew({ project: "a b/c", app: "x?y" });
  assert.strictEqual(M.appsDelAsk(odd).path, "/api/projects/a%20b%2Fc/apps/x%3Fy/delete-facts");
});

test("Export is a plain download of GET …/export: a path for the browser to follow, never a fetch", () => {
  assert.strictEqual(M.appsDelExportPath("infra-prod", "cost-watch"), "/api/projects/infra-prod/apps/cost-watch/export");
  assert.strictEqual(M.appsDelExportPath("a b", "c/d"), "/api/projects/a%20b/apps/c%2Fd/export");
});

test("nothing can be deleted before the facts are read", () => {
  const st = fresh();
  assert.strictEqual(M.appsDelReady(st).ok, false);
  M.appsDelExported(st);
  M.appsDelSkip(st, true);
  assert.strictEqual(M.appsDelReady(st).ok, false, "pressed Export and ticked, but there are no facts: still off");
  assert.match(M.appsDelReady(st).why, /Reading/);
});

test("the gate: Delete stays off until Export has been pressed or the person ticks Delete without exporting", () => {
  const st = loaded();
  const r = M.appsDelReady(st);
  assert.strictEqual(r.ok, false);
  assert.match(r.why, /Export/);
  M.appsDelExported(st);
  assert.strictEqual(M.appsDelReady(st).ok, true, "after Export");
  const st2 = loaded();
  M.appsDelSkip(st2, true);
  assert.strictEqual(M.appsDelReady(st2).ok, true, "after the tick");
  M.appsDelSkip(st2, false);
  assert.strictEqual(M.appsDelReady(st2).ok, false, "the tick taken back");
});

test("a facts token the server did not give is no token: an empty reply or one with no token keeps Delete off", () => {
  const st = fresh();
  const a = M.appsDelAsk(st);
  assert.strictEqual(M.appsDelTake(st, a.seq, { runs: 1 }), true);
  M.appsDelExported(st);
  assert.strictEqual(M.appsDelReady(st).ok, false);
  assert.ok(M.appsDelView(st).err, "the person is told");
  assert.strictEqual(M.appsDelView(st).retry, true);
});

test("the delete posts exactly the token of the facts on screen", () => {
  const st = loaded();
  assert.deepStrictEqual(M.appsDelConfirmBody(st), { facts_token: "tok-1" });
});

test("a facts answer for an older ask is dropped; only the newest ask counts", () => {
  const st = fresh();
  const a1 = M.appsDelAsk(st);
  const a2 = M.appsDelAsk(st);
  assert.strictEqual(M.appsDelTake(st, a1.seq, FACTS), false);
  assert.strictEqual(M.appsDelView(st).facts.length, 0);
  assert.strictEqual(M.appsDelTake(st, a2.seq, Object.assign({}, FACTS, { facts_token: "tok-2" })), true);
  assert.deepStrictEqual(M.appsDelConfirmBody(st), { facts_token: "tok-2" });
  assert.strictEqual(M.appsDelFail(st, a1.seq, "late failure"), false);
  assert.strictEqual(M.appsDelView(st).err, "");
});

test("the facts in plain words: runs with the first and latest, saved reports, saved data", () => {
  const v = M.appsDelView(loaded());
  assert.deepStrictEqual(v.facts, [
    "12 runs, the first on Fri 4 Dec 07:00 and the latest on Fri 18 Dec 07:00",
    "9 saved reports",
    "Saved data: 1.5 MB",
  ]);
});

test("the facts read plainly at the edges: one run, no run, one report, no data, small sizes", () => {
  assert.deepStrictEqual(M.appsDelView(loaded({ runs: 1, first_run: "2026-12-18T07:00:09+07:00", last_run: "2026-12-18T07:00:09+07:00", reports: 1, state_bytes: 900 })).facts,
    ["1 run, on Fri 18 Dec 07:00", "1 saved report", "Saved data: 900 bytes"]);
  assert.deepStrictEqual(M.appsDelView(loaded({ runs: 0, first_run: "", last_run: "", reports: 0, state_bytes: 0 })).facts,
    ["It has not run yet", "No saved reports", "No saved data"]);
  assert.strictEqual(M.appsDelView(loaded({ state_bytes: 2048 })).facts[2], "Saved data: 2.0 KB");
  assert.strictEqual(M.appsDelView(loaded({ state_bytes: 3 * 1024 * 1024 * 1024 })).facts[2], "Saved data: 3.0 GB");
});

test("a time the server wrote badly is left out, not guessed", () => {
  assert.strictEqual(M.appsDelView(loaded({ first_run: "yesterday", last_run: "" })).facts[0], "12 runs");
});

test("the words say project, never profile, say it cannot be undone, and name what goes and what stays", () => {
  const v = M.appsDelView(loaded());
  assert.strictEqual(v.title, "Delete cost-watch?");
  const all = [v.title, v.lead, v.stays, v.exportLabel, v.tick.label, v.deleteLabel, ...v.facts].join(" ");
  assert.doesNotMatch(all, /profile/i);
  assert.match(v.lead, /cannot be undone/);
  assert.match(v.lead, /infra-prod/);
  assert.match(v.lead, /run history/);
  assert.match(v.lead, /set-up and approval/);
  // The month's paid-API money is not deleted with the app: the limit still holds, so the words say it stays counted.
  assert.match(v.lead, /This month's paid-API spending stays counted/);
  assert.match(v.lead, /turning it on again starts a trial/);
  assert.doesNotMatch(v.lead, /spending record/);
  assert.match(v.stays, /project itself stays/);
  assert.strictEqual(v.exportLabel, "Export first");
  assert.strictEqual(v.tick.label, "Delete without exporting");
  assert.strictEqual(v.deleteLabel, "Delete");
});

test("the Export line says what happened once pressed, and what it holds", () => {
  const st = loaded();
  assert.match(M.appsDelView(st).exportNote, /state\.db|saved data/);
  assert.strictEqual(M.appsDelView(st).exported, false);
  M.appsDelExported(st);
  assert.strictEqual(M.appsDelView(st).exported, true);
  assert.strictEqual(M.appsDelView(st).exportNote, "Export started: check your downloads for culibox-app-cost-watch.zip before you delete.");
});

test("after Export the button says Export again; the export of one set of facts is not the export of another", () => {
  const st = loaded();
  assert.strictEqual(M.appsDelView(st).exportLabel, "Export first");
  M.appsDelExported(st);
  assert.strictEqual(M.appsDelView(st).exportLabel, "Export again");
});

test("a refusal: the server's words stay, Delete can be tried again, and nothing is reset", () => {
  const st = loaded();
  M.appsDelExported(st);
  assert.strictEqual(M.appsDelRefused(st, { message: "this app is running; wait for the run to end", code: "busy", status: 409 }), "shown");
  assert.strictEqual(M.appsDelView(st).err, "this app is running; wait for the run to end");
  assert.strictEqual(M.appsDelReady(st).ok, true);
  assert.strictEqual(st.posting, false);
});

test("facts_changed: the facts are read again, and the export or tick given for the old ones no longer counts", () => {
  const st = loaded();
  M.appsDelExported(st);
  M.appsDelSkip(st, true);
  assert.strictEqual(M.appsDelRefused(st, { message: "what it holds changed since the warning", code: "facts_changed", status: 409 }), "reread");
  assert.strictEqual(M.appsDelReady(st).ok, false);
  assert.strictEqual(M.appsDelView(st).exported, false);
  assert.strictEqual(M.appsDelView(st).tick.checked, false);
  assert.strictEqual(M.appsDelView(st).err, "what it holds changed since the warning", "the words stay");
});

test("the refusal's words stay on screen while the facts are read again and after, and a later plain read clears them", () => {
  const st = loaded();
  M.appsDelRefused(st, { message: "what it holds changed", code: "facts_changed", status: 409 });
  const a = M.appsDelAsk(st);
  assert.strictEqual(M.appsDelView(st).err, "what it holds changed", "while reading");
  assert.ok(M.appsDelTake(st, a.seq, FACTS));
  assert.strictEqual(M.appsDelView(st).err, "what it holds changed", "after");
  const b = M.appsDelAsk(st);
  assert.ok(M.appsDelTake(st, b.seq, FACTS));
  assert.strictEqual(M.appsDelView(st).err, "", "a later read says nothing");
});

test("an error with no answer from the server says what could not be done", () => {
  const st = loaded();
  M.appsDelRefused(st, new Error("Failed to fetch"));
  assert.strictEqual(M.appsDelView(st).err, "The app could not be deleted: Failed to fetch");
});

test("a failed facts read: its words, and Try again", () => {
  const st = fresh();
  const a = M.appsDelAsk(st);
  assert.ok(M.appsDelFail(st, a.seq, "Apps are not available"));
  const v = M.appsDelView(st);
  assert.strictEqual(v.err, "Apps are not available");
  assert.strictEqual(v.retry, true);
  assert.strictEqual(M.appsDelReady(st).ok, false);
});

test("no top-level name of appsdelete.js is used by another page script (vm, no require)", () => {
  const ctx = vm.createContext({});
  new vm.Script(fs.readFileSync(path.join(__dirname, "..", "static", "appsdelete.js"), "utf8"), { filename: "appsdelete.js" }).runInContext(ctx);
  assert.strictEqual(vm.runInContext("typeof module + typeof require", ctx), "undefinedundefined");
  for (const n of ["appsDelNew", "appsDelAsk", "appsDelTake", "appsDelFail", "appsDelReady", "appsDelView", "appsDelExported", "appsDelSkip", "appsDelConfirmBody", "appsDelRefused", "appsDelExportPath"]) {
    assert.strictEqual(vm.runInContext("typeof " + n, ctx), "function", n);
  }
});
