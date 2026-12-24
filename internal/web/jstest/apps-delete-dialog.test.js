"use strict";
// pfv-appsdelete.js (apps phase 1, task F5): the Delete dialog of an app, in index.html's #app-delete-modal. The real appsmodel.js,
// appsdelete.js and pfv-appsdelete.js run in a vm context with NO require (as the browser runs them) against the shared fake DOM; what
// pfv-apps.js and app.js own is stood in for. The facts, the delete and the export are the server's (internal/web/apps_api.go): the facts
// answer stays open until the test answers it, so the order of answers is the test's.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { EvNode, Text } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const tick = async (n) => { for (let i = 0; i < (n || 4); i++) await new Promise((r) => setImmediate(r)); };

const FACTS = { runs: 12, first_run: "2026-12-04T07:00:12+07:00", last_run: "2026-12-18T07:00:09+07:00", reports: 9, state_bytes: 1572864, facts_token: "tok-1" };
const apiErr = (msg, status, code) => Object.assign(new Error(msg), { status, code, body: { error: msg, code } });
const CARD = { app: "cost-watch", project: "infra-prod", state: "approved" };

function page(over) {
  const dom = { activeElement: null, hidden: false };
  const box = Object.assign({ modals: 0, hooks: {}, reloads: [], gets: [], posts: [], downloads: [], fetches: [], postFail: null, postHold: null }, over);
  const mk = (tag) => {
    const n = new EvNode(tag, dom);
    // An anchor's click follows its href: a download, recorded, never fetched.
    if (tag === "a") n.click = () => { box.downloads.push({ href: n.href, download: n.download, attached: n.parent !== null }); };
    return n;
  };
  const dlg = mk("dialog");
  dlg.open = false;
  dlg.showModal = () => { dlg.open = true; box.modals++; };
  dlg.close = () => { if (!dlg.open) return; dlg.open = false; dlg.dispatchEvent({ type: "close" }); };
  const els = { "app-delete-modal": dlg, "appdel-title": mk("span"), "appdel-body": mk("div"), "appdel-go": mk("button"), "appdel-x": mk("button"), "appdel-cancel": mk("button") };
  dom.getElementById = (id) => els[id] || null;
  dom.createElement = mk;
  dom.createTextNode = (t) => new Text(String(t));
  Object.assign(box, {
    document: dom, Promise, JSON, Date, Math, Array, Object, Set, Map, String, Number, isFinite, console,
    api: (p, opt) => {
      if (/\/delete-facts$/.test(p)) return new Promise((res, rej) => box.gets.push({ path: p, opt, res, rej }));
      if (/\/delete$/.test(p)) {
        box.posts.push({ path: p, opt, body: JSON.parse(opt.body) });
        if (box.postFail) return Promise.reject(box.postFail);
        return box.postHold ? box.postHold.then(() => ({ deleted: true })) : Promise.resolve({ deleted: true });
      }
      box.fetches.push(p); // anything else (the export) read into the page's memory
      return Promise.reject(new Error("unexpected " + p));
    },
    pfappRegisterHook: (name, fn) => { box.hooks[name] = fn; },
    // pfv-apps.js: read again only when that project is the one on screen.
    pfappAgain: (name) => { if (box.pfappState.name === name) box.reloads.push(name); },
    // pfv-apps.js's card state: the held project, and the refusals shown on a card.
    pfappState: { name: "infra-prod" }, pfappUI: { errs: {} }, repaints: 0, pfappRepaint: () => { box.repaints++; },
  });
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["appsmodel.js", "appsdelete.js", "pfv-appsdelete.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  return { box, els, dlg, dom, run: (code) => new vm.Script(code).runInContext(ctx) };
}

const body = (t) => t.els["appdel-body"];
const go = (t) => t.els["appdel-go"];
const byCls = (root, cls) => root.all("." + cls, []);
const texts = (root, cls) => byCls(root, cls).map((n) => n.textContent);
const btn = (t, label) => body(t).all("button", []).find((b) => b.textContent === label);
const tickBox = (t) => body(t).all("input", []).find((n) => n.dataset.k === "skip");
const answer = async (t, i, r) => { t.box.gets[i].res(r); await tick(); };
const open = async (t, r) => { t.box.hooks.delete(CARD); await tick(); if (r) await answer(t, 0, r); };
const press = async (t) => { await go(t).onclick(); await tick(); };

test("the dialog registers F2's delete hook, and no other", () => {
  const t = page();
  assert.deepStrictEqual(Object.keys(t.box.hooks), ["delete"]);
});

test("Delete: the dialog opens and reads the facts with this page's session; Delete is off while they are read", async () => {
  const t = page();
  await open(t);
  assert.strictEqual(t.box.modals, 1);
  assert.strictEqual(t.dlg.open, true);
  assert.strictEqual(t.box.gets.length, 1);
  assert.strictEqual(t.box.gets[0].path, "/api/projects/infra-prod/apps/cost-watch/delete-facts");
  assert.strictEqual(t.box.gets[0].opt.credentials, "same-origin");
  assert.strictEqual(t.els["appdel-title"].textContent, "Delete cost-watch?");
  assert.strictEqual(go(t).disabled, true);
  assert.strictEqual(go(t).textContent, "Delete");
  assert.match(texts(body(t), "appdel-wait").join(" "), /Reading what it holds/);
});

test("the facts read: its words, what stays, that it cannot be undone", async () => {
  const t = page();
  await open(t, FACTS);
  const lead = texts(body(t), "appdel-lead")[0];
  assert.match(lead, /deletes cost-watch from infra-prod/);
  assert.match(lead, /cannot be undone/);
  assert.deepStrictEqual(body(t).all("li", []).map((n) => n.textContent), [
    "12 runs, the first on Fri 4 Dec 07:00 and the latest on Fri 18 Dec 07:00", "9 saved reports", "Saved data: 1.5 MB"]);
  assert.deepStrictEqual(texts(body(t), "appdel-stays"), ["The project itself stays."]);
  assert.doesNotMatch(body(t).textContent + t.els["appdel-title"].textContent, /profile/i);
});

test("the facts and the server's words go on the page as text, never as markup", async () => {
  const t = page();
  const evil = "<img src=x onerror=alert(1)>";
  t.box.hooks.delete({ app: evil, project: "<b>p</b>" });
  await tick();
  await answer(t, 0, Object.assign({}, FACTS, { first_run: evil, last_run: evil }));
  const every = (n) => [n, ...n.children.flatMap((c) => (c.children ? every(c) : []))];
  for (const n of every(body(t))) {
    assert.ok(!("innerHTML" in n), "no element had innerHTML set: " + n.tag);
    assert.ok(!("outerHTML" in n));
  }
  assert.ok(body(t).textContent.includes("<b>p</b>"), "the project name is there as text");
  assert.ok(t.els["appdel-title"].textContent.includes(evil), "so is the app name, as text");
  t.box.postFail = apiErr(evil, 409, "refused");
  await tickBoxSkip(t);
  await press(t);
  assert.ok(texts(body(t), "dlg-err")[0].includes(evil), "the refusal is text");
  for (const n of every(body(t))) assert.ok(!("innerHTML" in n));
});
async function tickBoxSkip(t) { const b = tickBox(t); b.checked = true; await b.onchange(); await tick(); }

test("the gate: Delete stays off after the facts are read, until Export is pressed or Delete without exporting is ticked", async () => {
  const t = page();
  await open(t, FACTS);
  assert.strictEqual(go(t).disabled, true);
  assert.match(go(t).attrs.title, /Export/);
  await press(t);
  assert.strictEqual(t.box.posts.length, 0, "a press while it is off posts nothing");
  const t2 = page();
  await open(t2, FACTS);
  await tickBoxSkip(t2);
  assert.strictEqual(go(t2).disabled, false);
  const b = tickBox(t2);
  b.checked = false;
  await b.onchange();
  assert.strictEqual(go(t2).disabled, true, "the tick taken back");
});

test("Export is a plain download: an anchor to GET …/export is followed; nothing is fetched into the page", async () => {
  const t = page();
  await open(t, FACTS);
  btn(t, "Export first").onclick();
  await tick();
  assert.deepStrictEqual(t.box.downloads.map((d) => [d.href, d.download]), [["/api/projects/infra-prod/apps/cost-watch/export", "culibox-app-cost-watch.zip"]]);
  assert.strictEqual(t.box.downloads[0].attached, true, "attached while it is clicked (Firefox needs that)");
  assert.deepStrictEqual(t.box.fetches, [], "never read through api()");
  assert.strictEqual(t.dlg.all("a", []).length, 0, "the anchor is gone after the click");
  assert.strictEqual(go(t).disabled, false, "Export pressed: Delete is on");
  assert.strictEqual(texts(body(t), "appdel-exnote")[0], "Export started: check your downloads for culibox-app-cost-watch.zip before you delete.");
});

test("Export waits for the facts: its button is off while they are read, so no stale export is taken", async () => {
  const t = page();
  await open(t);
  assert.strictEqual(btn(t, "Export first").disabled, true);
  btn(t, "Export first").onclick();
  assert.strictEqual(t.box.downloads.length, 0);
});

test("Delete posts exactly the token of the facts, from the signed-in session, then closes the dialog and reads the block again", async () => {
  const t = page();
  await open(t, FACTS);
  btn(t, "Export first").onclick();
  await tick();
  await press(t);
  assert.strictEqual(t.box.posts.length, 1);
  assert.strictEqual(t.box.posts[0].path, "/api/projects/infra-prod/apps/cost-watch/delete");
  assert.strictEqual(t.box.posts[0].opt.method, "POST");
  assert.strictEqual(t.box.posts[0].opt.credentials, "same-origin");
  assert.strictEqual(t.box.posts[0].opt.headers["Content-Type"], "application/json");
  assert.deepStrictEqual(t.box.posts[0].body, { facts_token: "tok-1" });
  assert.strictEqual(t.dlg.open, false);
  assert.deepStrictEqual(t.box.reloads, ["infra-prod"]);
});

test("a double click posts once: the second press, while the first is out, does nothing", async () => {
  let release;
  const t = page({ postHold: new Promise((r) => { release = r; }) });
  await open(t, FACTS);
  await tickBoxSkip(t);
  const first = go(t).onclick();
  const second = go(t).onclick();
  await tick();
  assert.strictEqual(t.box.posts.length, 1, "one POST for two presses");
  assert.strictEqual(go(t).disabled, true, "off while the delete is out");
  release();
  await first;
  await second;
  await tick();
  assert.strictEqual(t.box.posts.length, 1);
  assert.strictEqual(t.dlg.open, false);
});

test("a refusal (the app is running): the server's words show, the dialog stays, no force option is offered", async () => {
  const t = page({ postFail: apiErr("this app is running; wait for the run to end", 409, "busy") });
  await open(t, FACTS);
  await tickBoxSkip(t);
  await press(t);
  assert.strictEqual(t.dlg.open, true);
  assert.deepStrictEqual(texts(body(t), "dlg-err"), ["this app is running; wait for the run to end"]);
  assert.deepStrictEqual(t.box.reloads, []);
  assert.deepStrictEqual(body(t).all("button", []).map((b) => b.textContent), ["Export first"], "only Export in the body; Delete and Cancel are the dialog's own");
  assert.strictEqual(go(t).disabled, false, "it can be tried again once the run has ended");
  t.box.postFail = null;
  await press(t);
  assert.strictEqual(t.box.posts.length, 2);
  assert.strictEqual(t.dlg.open, false);
});

test("facts_changed: the facts are read again and the export given for the old ones no longer counts", async () => {
  const t = page({ postFail: apiErr("what it holds changed since the warning; read it again", 409, "facts_changed") });
  await open(t, FACTS);
  btn(t, "Export first").onclick();
  await tick();
  await press(t);
  assert.strictEqual(t.box.gets.length, 2, "the facts are asked again");
  await answer(t, 1, Object.assign({}, FACTS, { runs: 13, facts_token: "tok-2" }));
  assert.strictEqual(t.dlg.open, true);
  assert.strictEqual(go(t).disabled, true, "Export again, or tick");
  assert.match(texts(body(t), "dlg-err")[0], /changed/);
  assert.ok(body(t).all("li", []).some((n) => /^13 runs/.test(n.textContent)));
  t.box.postFail = null;
  await tickBoxSkip(t);
  await press(t);
  assert.deepStrictEqual(t.box.posts[1].body, { facts_token: "tok-2" });
});

test("a failed facts read: the server's words and Try again, which reads them again", async () => {
  const t = page();
  await open(t);
  t.box.gets[0].rej(apiErr("Apps are not available: the apps store could not be opened", 503, "apps_unavailable"));
  await tick();
  assert.deepStrictEqual(texts(body(t), "dlg-err"), ["Apps are not available: the apps store could not be opened"]);
  assert.strictEqual(go(t).disabled, true);
  btn(t, "Try again").onclick();
  await tick();
  assert.strictEqual(t.box.gets.length, 2);
  await answer(t, 1, FACTS);
  assert.deepStrictEqual(texts(body(t), "dlg-err"), []);
  assert.strictEqual(btn(t, "Try again"), undefined);
});

test("closing the dialog ends it: a late facts answer draws nothing, and opening again starts clean", async () => {
  const t = page();
  await open(t);
  t.dlg.close();
  await answer(t, 0, FACTS);
  assert.deepStrictEqual(body(t).all("li", []), []);
  await open(t);
  assert.strictEqual(t.box.gets.length, 2);
  assert.strictEqual(go(t).disabled, true);
});

test("a late answer after Delete is out and the dialog closed still reads the block again", async () => {
  let release;
  const t = page({ postHold: new Promise((r) => { release = r; }) });
  await open(t, FACTS);
  await tickBoxSkip(t);
  const p = go(t).onclick();
  await tick();
  t.dlg.close();
  release();
  await p;
  await tick();
  assert.deepStrictEqual(t.box.reloads, ["infra-prod"]);
});

test("every button in the dialog's body is a real button, never a submit", async () => {
  const t = page();
  await open(t, FACTS);
  for (const b of body(t).all("button", [])) assert.strictEqual(b.type, "button");
});

test("pfv-appsdelete.js defines pfappdelOpen as a page global (vm, no require), reading the model bare", () => {
  const t = page();
  assert.strictEqual(t.run("typeof pfappdelOpen"), "function");
  assert.strictEqual(t.run("typeof module + typeof require"), "undefinedundefined");
});

// F5 review: the dialog could be closed while the delete was out, and a later refusal was dropped with nothing on screen.
test("Cancel and the x are off while the delete is out, and on again after a refusal", async () => {
  let release;
  const t = page({ postHold: new Promise((r) => { release = r; }) });
  await open(t, FACTS);
  await tickBoxSkip(t);
  assert.strictEqual(t.els["appdel-x"].disabled, false);
  assert.strictEqual(t.els["appdel-cancel"].disabled, false);
  const p = go(t).onclick();
  await tick();
  assert.strictEqual(t.els["appdel-x"].disabled, true, "the x");
  assert.strictEqual(t.els["appdel-cancel"].disabled, true, "Cancel");
  release();
  await p;
  await tick();
  const t2 = page({ postFail: apiErr("this app is running; wait for the run to end", 409, "busy") });
  await open(t2, FACTS);
  await tickBoxSkip(t2);
  await press(t2);
  assert.strictEqual(t2.els["appdel-x"].disabled, false, "back on after a refusal");
  assert.strictEqual(t2.els["appdel-cancel"].disabled, false);
});

test("Esc (the dialog's cancel event) is refused while the delete is out, and allowed otherwise", async () => {
  let release;
  const t = page({ postHold: new Promise((r) => { release = r; }) });
  await open(t, FACTS);
  await tickBoxSkip(t);
  assert.strictEqual(t.dlg.dispatchEvent({ type: "cancel" }), true, "allowed while nothing is out");
  const p = go(t).onclick();
  await tick();
  assert.strictEqual(t.dlg.dispatchEvent({ type: "cancel" }), false, "refused while the delete is out");
  release();
  await p;
});

test("closed by another way (the backdrop) while the delete is out: a later refusal shows on the card, never silently", async () => {
  let fail;
  const t = page({ postHold: new Promise((_, rej) => { fail = rej; }) });
  await open(t, FACTS);
  await tickBoxSkip(t);
  const p = go(t).onclick();
  await tick();
  t.dlg.close();
  fail(apiErr("this app is running; wait for the run to end", 409, "busy"));
  await p;
  await tick();
  assert.strictEqual(t.box.pfappUI.errs["cost-watch"], "this app is running; wait for the run to end");
  assert.ok(t.box.repaints >= 1, "the card was drawn again");
  assert.deepStrictEqual(t.box.reloads, ["infra-prod"], "and read again");
});

test("a refusal after the person moved to another project is not shown on that project's card", async () => {
  let fail;
  const t = page({ postHold: new Promise((_, rej) => { fail = rej; }) });
  await open(t, FACTS);
  await tickBoxSkip(t);
  const p = go(t).onclick();
  await tick();
  t.dlg.close();
  t.box.pfappState.name = "other-project";
  fail(apiErr("this app is running; wait for the run to end", 409, "busy"));
  await p;
  await tick();
  assert.deepStrictEqual(t.box.pfappUI.errs, {});
  assert.deepStrictEqual(t.box.reloads, [], "and its cards are not read over the ones on screen");
});
