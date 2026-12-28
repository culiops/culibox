"use strict";
// pfv-appsenable.js (apps phase 1, task F3): the Turn on dialog and its confirm-again form, in index.html's #app-enable-modal. The real
// appsmodel.js, appsenable.js and pfv-appsenable.js run in a vm context with NO require (as the browser runs them) against the shared fake
// DOM; what pfv-apps.js, profilepage.js, pfv-new.js, shell.js and app.js own is stood in for. The preview, enable and reconfirm answers are
// the server's (internal/web/apps_api.go); each preview stays open until the test answers it, so the order of answers is the test's.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { EvNode, Text } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const tick = async (n) => { for (let i = 0; i < (n || 4); i++) await new Promise((r) => setImmediate(r)); };

const WARN = "Warning: the app's steps would get the full permission set of prod-admin, not limited to the declared actions, and run without anyone watching";
const SUMMARY = "Reads Cost Explorer of account 1234… · reaches ce.us-east-1.amazonaws.com and the Claude API · writes nothing · runs Mondays 07:00 (host time) under the default account · up to $0.50 a run in Cost Explorer fees, at most $5.00 a month · one agent run a week";
const reply = (over) => Object.assign({
  app: "cost-watch", version: "1.0.0", needs_hash: "h1", summary: SUMMARY,
  sources: [{ name: "aws", label: "AWS costs", on: true, aws: true, connection: "prod", account_id: "123456789012", kind: "assume_role", narrowed: true, ack_required: false, acked: false }],
  picks: [], unmet: [], actions: ["ce:GetCostAndUsage"], hosts: ["ce.us-east-1.amazonaws.com"], agent: true, params: [], sso_connections: [], enabled: false,
}, over);
const ssoSource = (over) => Object.assign({ name: "aws", label: "AWS costs", on: true, aws: true, connection: "prod-admin", account_id: "123456789012", kind: "sso_direct", narrowed: false, ack_required: true, acked: false, ack_fp: "fp1" }, over);
const apiErr = (msg, status, code) => Object.assign(new Error(msg), { status, code, body: { error: msg, code } });

function page(over) {
  const dom = { activeElement: null, hidden: false };
  const mk = (tag) => new EvNode(tag, dom);
  const dlg = mk("dialog");
  dlg.open = false;
  dlg.showModal = () => { dlg.open = true; box.modals++; };
  dlg.close = () => { if (!dlg.open) return; dlg.open = false; dlg.dispatchEvent({ type: "close" }); };
  const els = { "app-enable-modal": dlg, "appen-title": mk("span"), "appen-body": mk("div"), "appen-go": mk("button"), "appen-x": mk("button"), "appen-cancel": mk("button") };
  dom.getElementById = (id) => els[id] || null;
  dom.createElement = mk;
  dom.createTextNode = (t) => new Text(String(t));
  const box = Object.assign({
    document: dom, Promise, JSON, Date, Math, Array, Object, Set, Map, String, Number, isFinite, console,
    modals: 0, hooks: {}, reloads: [], calls: [], seeds: [], previews: [], posts: [], postFail: null,
    profiles: [], awscEntries: [], pfappCatalog: null,
    api: (p, opt) => {
      if (/\/preview$/.test(p)) return new Promise((res, rej) => box.previews.push({ path: p, opt, body: JSON.parse(opt.body), res, rej }));
      if (/\/(enable|reconfirm)$/.test(p)) {
        box.posts.push({ path: p, opt, body: JSON.parse(opt.body) });
        return box.postFail ? Promise.reject(box.postFail) : Promise.resolve({ app: {} });
      }
      return Promise.reject(new Error("unexpected " + p));
    },
    pfappRegisterHook: (name, fn) => { box.hooks[name] = fn; },
    // pfv-apps.js: the project on screen, its cards read again, and a refusal on the card of a dialog that is gone.
    shown: "infra-prod", late: [],
    pfappReload: (name) => { box.reloads.push(name); },
    pfappAgain: (name) => { if (box.shown === name) box.reloads.push(name); },
    pfappLate: (project, app, msg) => { box.late.push([project, app, msg]); },
    openSettings: (tab, group) => { box.calls.push("openSettings:" + tab + (group ? ":" + group : "")); },
    pfvOnPage: () => true,
    pfvLeaveGuard: async () => true,
    pfvNew: async (seed) => { box.seeds.push(seed); return true; },
  }, over);
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["appsmodel.js", "appsskills.js", "appsenable.js", "appsgithub.js", "pfv-appsenable.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  return { box, els, dlg, dom, run: (code) => new vm.Script(code).runInContext(ctx) };
}

const body = (t) => t.els["appen-body"];
const go = (t) => t.els["appen-go"];
const byCls = (root, cls) => root.all("." + cls, []);
const texts = (root, cls) => byCls(root, cls).map((n) => n.textContent);
const checkbox = (t, conn) => body(t).all("input", []).find((n) => n.dataset.k === "ack:" + conn);
const select = (t, src) => body(t).all("select", []).find((n) => n.dataset.k === "pick:" + src);
const answer = async (t, i, r) => { t.box.previews[i].res(r); await tick(); };
const turnOn = async (t, r) => { t.box.hooks.enable("infra-prod", "cost-watch"); await tick(); if (r) await answer(t, 0, r); };
const press = async (t) => { await go(t).onclick(); await tick(); };

test("the dialog registers F2's Turn on, confirm and renew hooks", () => {
  const t = page();
  assert.deepStrictEqual(Object.keys(t.box.hooks).sort(), ["confirm", "enable", "renew"]);
});

test("Turn on: the dialog opens and asks the preview with no pick and no tick, from this page's session; Turn on waits for it", async () => {
  const t = page();
  await turnOn(t);
  assert.strictEqual(t.dlg.open, true);
  assert.strictEqual(t.els["appen-title"].textContent, "Turn on cost-watch in infra-prod");
  assert.strictEqual(t.box.previews.length, 1);
  const p = t.box.previews[0];
  assert.strictEqual(p.path, "/api/projects/infra-prod/apps/cost-watch/preview");
  assert.strictEqual(p.opt.method, "POST");
  assert.strictEqual(p.opt.credentials, "same-origin");
  assert.strictEqual(p.opt.headers["Content-Type"], "application/json");
  assert.deepStrictEqual(p.body, { picks: {}, acked: {} });
  assert.strictEqual(go(t).disabled, true);
  assert.strictEqual(go(t).textContent, "Turn on");
  assert.deepStrictEqual(texts(body(t), "appen-wait"), ["Reading what it asks for…"]);
  // Pressing it anyway (a stale click) posts nothing.
  await press(t);
  assert.deepStrictEqual(t.box.posts, []);
});

test("Turn on: the summary, the AWS actions and the trial line; one confirm posts the shown hash; the block is read again", async () => {
  const t = page();
  await turnOn(t, reply());
  assert.deepStrictEqual(texts(body(t), "appen-wait"), []);
  assert.deepStrictEqual(byCls(body(t), "appen-sum")[0].all("li", []).map((n) => n.textContent), [
    "Reads Cost Explorer of account 1234…", "Reaches ce.us-east-1.amazonaws.com and the Claude API", "Writes nothing",
    "Runs Mondays 07:00 (host time) under the default account", "Up to $0.50 a run in Cost Explorer fees, at most $5.00 a month", "One agent run a week",
  ]);
  assert.deepStrictEqual(texts(body(t), "appen-actions"), ["AWS actions: ce:GetCostAndUsage"]);
  assert.deepStrictEqual(texts(body(t), "appen-note"), ["It starts with a trial: nothing runs on its schedule until you run a trial and approve what it did."]);
  assert.deepStrictEqual(texts(body(t), "appen-sso"), [], "no SSO connection: no sign-in line");
  assert.strictEqual(go(t).disabled, false);
  await press(t);
  assert.strictEqual(t.box.posts.length, 1);
  const post = t.box.posts[0];
  assert.strictEqual(post.path, "/api/projects/infra-prod/apps/cost-watch/enable");
  assert.strictEqual(post.opt.method, "POST");
  assert.strictEqual(post.opt.credentials, "same-origin");
  assert.deepStrictEqual(post.body, { picks: {}, acked: {}, params: {}, needs_hash: "h1" });
  assert.strictEqual(t.dlg.open, false, "done: the dialog closes");
  assert.deepStrictEqual(t.box.reloads, ["infra-prod"], "the card is read again: it shows the trial state the server gives");
});

test("Turn on and the confirm say who the app signs in as, and the confirm who it was, as text", async () => {
  const arn = (role) => "arn:aws:iam::123456789012:role/" + role;
  const targets = [{ provider: "aws", connection: "prod", account: "123456789012", identity: arn("other"), narrowed_by: "per_task", actions: ["ce:GetTags"] }];
  const t = page();
  await turnOn(t, reply({ power_digest: "d1", targets }));
  assert.deepStrictEqual(texts(body(t), "appen-signs"), ["Signs in as the role other" + arn("other")]);
  assert.deepStrictEqual(texts(body(t), "appsigns-full"), [arn("other")]);
  assert.deepStrictEqual(texts(body(t), "appen-changed"), []);
  const r = page();
  r.box.hooks.confirm({ project: "infra-prod", app: "cost-watch", state_text: "Paused" }, { text: "How this app signs in to AWS changed since you approved it: confirm it again" });
  await tick();
  const side = (identity) => ({ account: "123456789012", identity, narrowed_by: "per_task" });
  await answer(r, 0, reply({ power_digest: "d1", targets, signing: [{ connection: "prod", approved: true, was: side("<b>x</b>"), now: side(arn("other")) }] }));
  assert.deepStrictEqual(texts(body(r), "appen-changed"), ["It signed in as <b>x</b> when you approved it, and signs in as the role other now."]);
  assert.strictEqual(body(r).all("b", []).length, 0);
  await press(r);
  assert.strictEqual(r.box.posts[0].body.power_digest, "d1");
});

test("an own role that does not work: the first line, as text; the press turns the app on without a trial", async () => {
  const t = page();
  await turnOn(t, reply({ power_digest: "d1", targets: [], unattended: [{ connection: "prod", state: "not_covered", text: 'The AWS file does not cover this app on "prod": <b>apply it</b>' }] }));
  const kids = body(t).children.map((n) => n.className);
  assert.deepStrictEqual(texts(body(t), "appen-own"), ['The AWS file does not cover this app on "prod": <b>apply it</b>. Until then this app gets no AWS access there, and no trial starts now.']);
  assert.strictEqual(kids.findIndex((c) => /appen-own/.test(c)), 0, "above the fold on a phone");
  assert.strictEqual(go(t).textContent, "Turn on");
  await press(t);
  assert.deepStrictEqual(t.box.posts[0].body, { picks: {}, acked: {}, params: {}, needs_hash: "h1", power_digest: "d1", term: "90d" });
});

test("A4: a full-access connection: the warning, the risk, an unticked box, and the source refused until it is ticked", async () => {
  const t = page();
  await turnOn(t, reply({ sources: [ssoSource()], summary: "Reads Cost Explorer of account 1234… · writes nothing · " + WARN }));
  const ack = byCls(body(t), "appen-ack");
  assert.strictEqual(ack.length, 1);
  assert.deepStrictEqual(texts(ack[0], "appen-warn"), [WARN]);
  assert.deepStrictEqual(texts(ack[0], "appen-risk"), ["The risk is yours."]);
  assert.deepStrictEqual(texts(ack[0], "appen-refused"), ["Not ticked: steps that use prod-admin are refused"]);
  const box = checkbox(t, "prod-admin");
  assert.strictEqual(box.type, "checkbox");
  assert.strictEqual(box.checked, false, "never pre-ticked");
  assert.strictEqual(box.disabled, false);
  assert.ok(ack[0].textContent.includes("Let cost-watch use the full access of prod-admin"));
  assert.ok(!byCls(body(t), "appen-sum")[0].textContent.includes("Warning:"), "the warning is said once, by its box");
  // Turning on without the tick is allowed: the source stays refused, as the dialog says.
  assert.strictEqual(go(t).disabled, false);
});

test("A4: ticking asks the preview again with the tick; Turn on waits for that answer and posts its hash with the tick", async () => {
  const t = page();
  await turnOn(t, reply({ sources: [ssoSource()], summary: "writes nothing · " + WARN }));
  const box = checkbox(t, "prod-admin");
  box.checked = true;
  box.onchange({ target: box });
  await tick();
  assert.strictEqual(t.box.previews.length, 2);
  assert.deepStrictEqual(t.box.previews[1].body, { picks: {}, acked: { "prod-admin": "fp1" } });
  assert.strictEqual(go(t).disabled, true, "the shown hash is not the one for the tick");
  await press(t);
  assert.deepStrictEqual(t.box.posts, []);
  await answer(t, 1, reply({ needs_hash: "h-ticked", sources: [ssoSource({ acked: true })], summary: "writes nothing · " + WARN }));
  assert.strictEqual(checkbox(t, "prod-admin").checked, true);
  assert.deepStrictEqual(texts(body(t), "appen-refused"), []);
  assert.strictEqual(go(t).disabled, false);
  await press(t);
  assert.deepStrictEqual(t.box.posts[0].body, { picks: {}, acked: { "prod-admin": "fp1" }, params: {}, needs_hash: "h-ticked" });
});

test("stale preview: tick then untick; the older answer lands last and is dropped; Turn on posts the newest hash and no tick", async () => {
  const t = page();
  await turnOn(t, reply({ needs_hash: "h0", sources: [ssoSource()] }));
  const flip = (on) => { const b = checkbox(t, "prod-admin"); b.checked = on; b.onchange({ target: b }); };
  flip(true);
  await tick();
  flip(false);
  await tick();
  assert.deepStrictEqual(t.box.previews.map((p) => p.body.acked), [{}, { "prod-admin": "fp1" }, {}]);
  await answer(t, 2, reply({ needs_hash: "h-untick", sources: [ssoSource()] }));
  await answer(t, 1, reply({ needs_hash: "h-tick", sources: [ssoSource({ acked: true })] }));
  assert.strictEqual(checkbox(t, "prod-admin").checked, false);
  assert.deepStrictEqual(texts(body(t), "appen-refused"), ["Not ticked: steps that use prod-admin are refused"], "the late answer drew nothing");
  await press(t);
  assert.deepStrictEqual(t.box.posts.map((p) => p.body), [{ picks: {}, acked: {}, params: {}, needs_hash: "h-untick" }]);
});

test("stale preview: while the newest ask is out, an older answer does not turn Turn on back on", async () => {
  const t = page();
  await turnOn(t, reply({ sources: [ssoSource()] }));
  const b = checkbox(t, "prod-admin");
  b.checked = true;
  b.onchange({ target: b });
  await tick();
  const c = checkbox(t, "prod-admin");
  c.checked = false;
  c.onchange({ target: c });
  await tick();
  await answer(t, 1, reply({ needs_hash: "old", sources: [ssoSource({ acked: true })] }));
  assert.strictEqual(go(t).disabled, true);
  await press(t);
  assert.deepStrictEqual(t.box.posts, []);
});

test("A4: no acknowledgement on Credentials: the box is off and links there; the link leaves the dialog for Credentials › AWS", async () => {
  const t = page();
  await turnOn(t, reply({ sources: [ssoSource({ ack_required: false })] }));
  const b = checkbox(t, "prod-admin");
  assert.strictEqual(b.disabled, true);
  assert.strictEqual(b.checked, false);
  const link = body(t).all("button", []).find((n) => n.textContent === "acknowledge on Credentials first");
  assert.ok(link, "the link");
  assert.strictEqual(link.className, "link");
  assert.strictEqual(link.type, "button");
  await link.onclick();
  await tick();
  assert.strictEqual(t.dlg.open, false);
  assert.deepStrictEqual(t.box.calls, ["openSettings:creds:aws"]);
});

test("the founder's SSO line shows when the instance uses an SSO connection", async () => {
  const t = page();
  await turnOn(t, reply({ sso_connections: ["prod"] }));
  assert.deepStrictEqual(texts(body(t), "appen-sso"), ["Unattended runs need your AWS sign-in to still be live. The default sign-in lasts 8 hours; your admin can extend it in IAM Identity Center (up to 90 days)."]);
});

test("a connection to choose: Turn on is off until one is chosen; the choice asks the preview again and stays changeable", async () => {
  const t = page();
  const open = { name: "aws", label: "AWS costs", on: true, aws: false, narrowed: false, ack_required: false, acked: false };
  await turnOn(t, reply({ sources: [open], picks: [{ source: "aws", options: ["dev", "prod"] }] }));
  const s = select(t, "aws");
  assert.ok(s, "one pick");
  assert.deepStrictEqual(s.all("option", []).map((o) => [o.value, o.textContent]), [["", "Choose a connection"], ["dev", "dev"], ["prod", "prod"]]);
  assert.strictEqual(go(t).disabled, true);
  assert.deepStrictEqual(texts(body(t), "appen-why"), ["Choose an AWS connection first"]);
  s.value = "prod";
  s.onchange({ target: s });
  await tick();
  assert.deepStrictEqual(t.box.previews[1].body, { picks: { aws: "prod" }, acked: {} });
  await answer(t, 1, reply({ needs_hash: "h-prod" }));
  assert.strictEqual(select(t, "aws").value, "prod");
  await press(t);
  assert.deepStrictEqual(t.box.posts[0].body, { picks: { aws: "prod" }, acked: {}, params: {}, needs_hash: "h-prod" });
});

test("confirm again (F2's confirm hook): its title, the card's reason, and the reconfirm POST", async () => {
  const t = page();
  const card = { app: "cost-watch", project: "infra-prod", state: "paused", paused: "need_reconfirm", state_text: "needs to be confirmed again: v1.1.0 asks for more" };
  t.box.hooks.confirm(card, { kind: "need_reconfirm", text: "", fix: { id: "confirm" } });
  await tick();
  await answer(t, 0, reply({ needs_hash: "h-re" }));
  assert.strictEqual(t.els["appen-title"].textContent, "Confirm cost-watch again");
  assert.deepStrictEqual(texts(body(t), "appen-lead"), ["Needs to be confirmed again: v1.1.0 asks for more"]);
  assert.deepStrictEqual(texts(body(t), "appen-note"), []);
  assert.strictEqual(go(t).textContent, "Confirm");
  await press(t);
  assert.strictEqual(t.box.posts[0].path, "/api/projects/infra-prod/apps/cost-watch/reconfirm");
  assert.deepStrictEqual(t.box.posts[0].body, { picks: {}, acked: {}, params: {}, needs_hash: "h-re" });
  assert.deepStrictEqual(t.box.reloads, ["infra-prod"]);
});

test("choose another connection (F2's confirm hook): the problem's words lead, and the pick is there", async () => {
  const t = page();
  const card = { app: "cost-watch", project: "infra-prod", state: "paused", paused: "need_reconfirm", state_text: "project changed" };
  t.box.hooks.confirm(card, { kind: "connection", text: "The AWS connection old is no longer in this project: choose another", fix: { id: "confirm", connection: "old" } });
  await tick();
  await answer(t, 0, reply({ picks: [{ source: "aws", options: ["dev", "prod"] }] }));
  assert.deepStrictEqual(texts(body(t), "appen-lead"), ["The AWS connection old is no longer in this project: choose another"]);
  assert.ok(select(t, "aws"));
});

test("a refused confirm: the server's words, as text, in the dialog; it stays open; a changed summary is read again", async () => {
  const t = page();
  await turnOn(t, reply());
  t.box.postFail = apiErr("<img src=x onerror=alert(1)> what this app asks for changed: look at it again", 409, "needs_changed");
  await press(t);
  assert.strictEqual(t.dlg.open, true);
  const err = byCls(body(t), "dlg-err");
  assert.strictEqual(err.length, 1);
  assert.strictEqual(err[0].getAttribute("role"), "alert");
  assert.strictEqual(err[0].textContent, "<img src=x onerror=alert(1)> what this app asks for changed: look at it again");
  assert.strictEqual(err[0].children.length, 0, "text, not markup");
  assert.strictEqual(t.box.previews.length, 2, "the summary is read again");
  assert.strictEqual(go(t).disabled, true);
  await answer(t, 1, reply({ needs_hash: "h-new" }));
  assert.strictEqual(byCls(body(t), "dlg-err")[0].textContent, "<img src=x onerror=alert(1)> what this app asks for changed: look at it again", "the words stay with the new summary");
  t.box.postFail = null;
  await press(t);
  assert.strictEqual(t.box.posts[1].body.needs_hash, "h-new");
  assert.strictEqual(t.dlg.open, false);
});

test("a refused preview: its words, nothing to confirm", async () => {
  const t = page();
  await turnOn(t);
  t.box.previews[0].rej(apiErr("this project does not exist", 404, "project_missing"));
  await tick();
  assert.deepStrictEqual(texts(body(t), "dlg-err"), ["this project does not exist"]);
  assert.deepStrictEqual(texts(body(t), "appen-wait"), []);
  assert.strictEqual(go(t).disabled, true);
});

// F3 fix round 1 (M1).
test("a failed preview: Try again asks the preview again; the words go and Reading… shows while it is out", async () => {
  const t = page();
  await turnOn(t);
  t.box.previews[0].rej(new Error("offline"));
  await tick();
  assert.deepStrictEqual(texts(body(t), "dlg-err"), ["Could not read what this app asks for: offline"]);
  assert.deepStrictEqual(texts(body(t), "appen-why"), [], "the error and Try again say it");
  assert.strictEqual(go(t).getAttribute("title"), "Nothing to confirm until it is read: try again");
  assert.ok(!/Reading/.test(body(t).textContent), body(t).textContent);
  const retry = body(t).all("button", []).find((b) => b.dataset.k === "retry");
  assert.ok(retry, "Try again");
  assert.strictEqual(retry.textContent, "Try again");
  assert.strictEqual(retry.type, "button");
  retry.onclick();
  await tick();
  assert.strictEqual(t.box.previews.length, 2);
  assert.deepStrictEqual(t.box.previews[1].body, { picks: {}, acked: {} });
  assert.deepStrictEqual(texts(body(t), "dlg-err"), []);
  assert.deepStrictEqual(texts(body(t), "appen-wait"), ["Reading what it asks for…"]);
  assert.ok(!body(t).all("button", []).some((b) => b.dataset.k === "retry"));
  await answer(t, 1, reply());
  assert.strictEqual(go(t).disabled, false);
});

// F3 fix round 1 (M2).
test("A4: the Credentials acknowledgement goes while ticked: the tick is dropped and asked again; back again, the box is unticked", async () => {
  const t = page();
  await turnOn(t, reply({ sources: [ssoSource()], summary: "writes nothing · " + WARN }));
  const box = checkbox(t, "prod-admin");
  box.checked = true;
  box.onchange({ target: box });
  await tick();
  await answer(t, 1, reply({ needs_hash: "h-gone", sources: [ssoSource({ ack_required: false })] }));
  assert.strictEqual(t.box.previews.length, 3, "asked again without the tick");
  assert.deepStrictEqual(t.box.previews[2].body, { picks: {}, acked: {} });
  assert.strictEqual(go(t).disabled, true);
  await answer(t, 2, reply({ needs_hash: "h-off", sources: [ssoSource({ ack_required: false })] }));
  assert.strictEqual(checkbox(t, "prod-admin").disabled, true);
  assert.strictEqual(checkbox(t, "prod-admin").checked, false);
  // The acknowledgement is back (a new one): the next answer draws the box enabled and unticked.
  t.run("pfappenPreview")();
  await tick();
  await answer(t, 3, reply({ needs_hash: "h-back", sources: [ssoSource()], summary: "writes nothing · " + WARN }));
  assert.strictEqual(checkbox(t, "prod-admin").disabled, false);
  assert.strictEqual(checkbox(t, "prod-admin").checked, false);
  assert.strictEqual(t.box.previews.length, 4);
  await press(t);
  assert.deepStrictEqual(t.box.posts[0].body, { picks: {}, acked: {}, params: {}, needs_hash: "h-back" });
});

// F3 fix round 2 (item 1): the reviewer's path. Ticked against fp1; Credentials acknowledges again (fp2); the confirm is refused
// (needs_changed) and read again with the fp1 tick; that answer names fp2: the tick is dropped, the box is unticked, and the next confirm
// posts no tick.
test("A4: a new acknowledgement while the dialog is open: the refused confirm reads again and the box comes back unticked", async () => {
  const t = page();
  await turnOn(t, reply({ sources: [ssoSource()], summary: "writes nothing · " + WARN }));
  const box = checkbox(t, "prod-admin");
  box.checked = true;
  box.onchange({ target: box });
  await tick();
  await answer(t, 1, reply({ needs_hash: "h-fp1", sources: [ssoSource({ acked: true })], summary: "writes nothing · " + WARN }));
  t.box.postFail = apiErr("what this app asks for has changed since you looked at it", 409, "needs_changed");
  await press(t);
  assert.deepStrictEqual(t.box.posts[0].body.acked, { "prod-admin": "fp1" });
  assert.deepStrictEqual(t.box.previews[2].body.acked, { "prod-admin": "fp1" });
  await answer(t, 2, reply({ needs_hash: "h-fp2-stale", sources: [ssoSource({ ack_fp: "fp2" })], summary: "writes nothing · " + WARN }));
  assert.deepStrictEqual(t.box.previews[3].body.acked, {}, "asked again without the old tick");
  await answer(t, 3, reply({ needs_hash: "h-fp2", sources: [ssoSource({ ack_fp: "fp2" })], summary: "writes nothing · " + WARN }));
  assert.strictEqual(checkbox(t, "prod-admin").checked, false);
  t.box.postFail = null;
  await press(t);
  assert.deepStrictEqual(t.box.posts[1].body, { picks: {}, acked: {}, params: {}, needs_hash: "h-fp2" });
});

test("closed while a preview is out: the late answer draws nothing and a new Turn on starts clean", async () => {
  const t = page();
  await turnOn(t);
  t.dlg.close();
  const before = body(t).textContent;
  await answer(t, 0, reply({ summary: "late" }));
  assert.strictEqual(body(t).textContent, before);
  t.box.hooks.enable("infra-prod", "tag-audit");
  await tick();
  assert.strictEqual(t.els["appen-title"].textContent, "Turn on tag-audit in infra-prod");
  assert.deepStrictEqual(t.box.previews[1].body, { picks: {}, acked: {} });
});

test("settings: the default is filled in, typed values are posted, a number must be a number", async () => {
  const t = page();
  await turnOn(t, reply({ params: [{ name: "weeks", type: "number", optional: false, default: 4, label: "Weeks of history" }] }));
  const input = body(t).all("input", []).find((n) => n.dataset.k === "param:weeks");
  assert.strictEqual(input.value, "4");
  assert.ok(byCls(body(t), "field-label").some((l) => l.textContent === "Weeks of history"));
  input.value = "x";
  input.oninput({ target: input });
  await press(t);
  assert.deepStrictEqual(t.box.posts, []);
  assert.deepStrictEqual(texts(body(t), "dlg-err"), ["Weeks of history must be a number"]);
  const again = body(t).all("input", []).find((n) => n.dataset.k === "param:weeks");
  again.value = "8";
  again.oninput({ target: again });
  await press(t);
  assert.deepStrictEqual(t.box.posts[0].body.params, { weeks: 8 });
});

test("a tick keeps the keyboard on the box after the dialog is drawn again", async () => {
  const t = page();
  await turnOn(t, reply({ sources: [ssoSource()] }));
  const b = checkbox(t, "prod-admin");
  b.focus();
  b.checked = true;
  b.onchange({ target: b });
  await tick();
  await answer(t, 1, reply({ sources: [ssoSource({ acked: true })] }));
  assert.notStrictEqual(checkbox(t, "prod-admin"), b, "drawn again");
  assert.strictEqual(t.dom.activeElement, checkbox(t, "prod-admin"));
});

// ---- the Library's way in when no project fits -------------------------------------------------------------------------------------------

const CAT = [{ app: "cost-watch", summary: "Weekly cost findings", sources: [{ name: "aws", aws_actions: ["ce:GetCostAndUsage"], egress: [] }], fits: [] }];
const ENTRY = { name: "cost-watch", kind: "app", on_in: [] };
const catFits = (fits) => [Object.assign({}, CAT[0], { fits })];

test("Library: no project fits: Create a project for this app opens New project seeded, then this dialog on it", async () => {
  const t = page({ pfappCatalog: CAT, awscEntries: [{ name: "prod", mode: "" }] });
  const b = t.run("pfappenLibraryOffer")(ENTRY);
  assert.ok(b);
  assert.strictEqual(b.textContent, "Create a project for this app");
  assert.strictEqual(b.className, "link");
  assert.strictEqual(b.type, "button");
  await b.onclick();
  await tick();
  assert.deepStrictEqual(t.box.calls, ["openSettings:manage"]);
  assert.strictEqual(t.box.seeds.length, 1);
  const seed = t.box.seeds[0];
  assert.deepStrictEqual(JSON.parse(JSON.stringify([seed.name, seed.aws_connections, seed.note])), ["cost-watch", ["prod"], "For the app cost-watch, with the AWS connection prod."]);
  // Created: back to this dialog, on the new project.
  seed.after("cost-watch-2");
  await tick();
  assert.strictEqual(t.dlg.open, true);
  assert.strictEqual(t.els["appen-title"].textContent, "Turn on cost-watch in cost-watch-2");
  assert.strictEqual(t.box.previews[0].path, "/api/projects/cost-watch-2/apps/cost-watch/preview");
});

test("Library: projects fit: Turn on in <project> opens that project's Apps block, then this dialog on it", async () => {
  const opened = [];
  const t = page({ pfappCatalog: catFits(["infra", "web"]), pfappOpenFromLibrary: async (e) => { opened.push(JSON.parse(JSON.stringify(e))); return "opened"; } });
  const n = t.run("pfappenLibraryOffer")(ENTRY);
  assert.ok(n);
  const bs = n.all("button", []);
  assert.deepStrictEqual(bs.map((b) => [b.textContent, b.className, b.type]), [["Turn on in infra", "link", "button"], ["Turn on in web", "link", "button"]]);
  assert.ok(!/Create a project|more/.test(n.textContent), n.textContent);
  await bs[1].onclick();
  await tick();
  assert.deepStrictEqual(opened, [{ on_in: ["web"] }]);
  assert.strictEqual(t.dlg.open, true);
  assert.strictEqual(t.els["appen-title"].textContent, "Turn on cost-watch in web");
  assert.strictEqual(t.box.previews[0].path, "/api/projects/web/apps/cost-watch/preview");
  // The project page could not be shown (a leave refused): no dialog.
  const r = page({ pfappCatalog: catFits(["infra"]), pfappOpenFromLibrary: async () => "refused" });
  await r.run("pfappenLibraryOffer")(ENTRY).all("button", [])[0].onclick();
  await tick();
  assert.strictEqual(r.dlg.open, false);
});

test("Library: more than three projects fit: three links and how many more", () => {
  const t = page({ pfappCatalog: catFits(["a", "b", "c", "d"]) });
  const n = t.run("pfappenLibraryOffer")(ENTRY);
  assert.deepStrictEqual(n.all("button", []).map((b) => b.textContent), ["Turn on in a", "Turn on in b", "Turn on in c"]);
  assert.ok(n.textContent.endsWith("and 1 more"), n.textContent);
});

test("Library: nothing is offered when the app is on in every project it fits, before the catalog is read, or for another kind", () => {
  const on = page({ pfappCatalog: catFits(["infra"]) });
  assert.strictEqual(on.run("pfappenLibraryOffer")(Object.assign({}, ENTRY, { on_in: ["infra"] })), null);
  const onNoFit = page({ pfappCatalog: CAT });
  assert.strictEqual(onNoFit.run("pfappenLibraryOffer")(Object.assign({}, ENTRY, { on_in: ["old"] })), null);
  const unread = page({ pfappCatalog: null });
  assert.strictEqual(unread.run("pfappenLibraryOffer")(ENTRY), null);
  const other = page({ pfappCatalog: CAT });
  assert.strictEqual(other.run("pfappenLibraryOffer")({ name: "cost-watch", kind: "mcp", on_in: [] }), null);
});

// ---- how long, and renew ------------------------------------------------------------------------------------------------------------------

const radios = (t) => body(t).all("input", []).filter((n) => n.type === "radio");
const pickTerm = (t, v) => { for (const r of radios(t)) r.checked = r.value === v; const r = radios(t).find((x) => x.value === v); r.onchange({ target: r }); };

test("Turn on: 90 days is preselected; the press posts the term, the digest and the trial, and its answer goes to the card", async () => {
  const told = [];
  const t = page({ pfappTurnedOn: (st, r) => { told.push([st.project, st.app, r]); } });
  await turnOn(t, reply({ power_digest: "pd-1", approved: false }));
  assert.deepStrictEqual(radios(t).map((r) => [r.value, r.checked]), [["90d", true], ["until_stopped", false]]);
  assert.strictEqual(byCls(body(t), "appen-term")[0].all("legend", [])[0].textContent, "Allow this for");
  assert.strictEqual(go(t).textContent, "Turn on and run a trial");
  pickTerm(t, "until_stopped");
  const done = go(t).onclick();
  assert.strictEqual(go(t).textContent, "Turning on…");
  assert.strictEqual(go(t).disabled, true);
  assert.strictEqual(go(t).getAttribute("aria-busy"), "true");
  assert.ok(radios(t).every((r) => r.disabled), "the choice that was posted is the one on screen");
  await done;
  await tick();
  assert.deepStrictEqual(t.box.posts.map((p) => p.body), [{ picks: {}, acked: {}, params: {}, needs_hash: "h1", power_digest: "pd-1", term: "until_stopped", run_trial: true }]);
  assert.strictEqual(t.dlg.open, false);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(told)), [["infra-prod", "cost-watch", { app: {} }]]);
});

test("a refusal of Turn on stays in the dialog, and the cards behind it are read again", async () => {
  const t = page({ postFail: apiErr("This app is already on in this project", 409, "already_on") });
  await turnOn(t, reply({ power_digest: "pd-1" }));
  await press(t);
  assert.strictEqual(t.dlg.open, true);
  assert.deepStrictEqual(texts(body(t), "dlg-err"), ["This app is already on in this project"]);
  assert.deepStrictEqual(t.box.reloads, ["infra-prod"]);
});

const ENDING = (over) => Object.assign({
  app: "cost-watch", project: "infra-prod", state: "ended", state_text: "x", needs_hash: "nh-1", problems: [],
  approval: { id: "a", state: "ended", term: "90d", ends: "2026-12-20T07:00:00+07:00", renew: true, power_digest: "pd-1", hosts: [], paid: [],
    targets: [{ provider: "aws", connection: "sandbox", account: "123456789012", narrowed_by: "per_task", actions: ["ce:GetTags"] }] },
}, over);
// The renew POST and the read of the app after a refusal, answered by the test.
const renewPage = (over) => {
  const t = page(Object.assign({ renews: [], renewFail: null, now: ENDING(), pfappSeeBox: (see) => { const n = t.dom.createElement("div"); n.className = "appsee"; n.textContent = see.groups.map((g) => g.items.join(",")).join(";"); return n; } }, over));
  t.box.api = async (p, opt) => {
    if (/\/renew$/.test(p)) { t.box.renews.push([p, JSON.parse(opt.body)]); if (t.box.renewFail) throw t.box.renewFail; return { app: {} }; }
    if (p === "/api/projects/infra-prod/apps/cost-watch") return { app: t.box.now };
    throw new Error("unexpected " + p);
  };
  return t;
};

test("Renew: the same list and the same choice; one press posts the hash and digest of that card, then says it is done", async () => {
  const t = renewPage();
  let done = 0;
  t.box.hooks.renew(ENDING(), () => { done++; });
  assert.strictEqual(t.dlg.open, true);
  assert.strictEqual(t.els["appen-title"].textContent, "Renew cost-watch in infra-prod");
  assert.deepStrictEqual(texts(body(t), "appsee"), ["ce:GetTags"]);
  assert.deepStrictEqual(radios(t).map((r) => [r.value, r.checked]), [["90d", true], ["until_stopped", false]]);
  const first = go(t).onclick();
  assert.strictEqual(go(t).textContent, "Renewing…");
  go(t).onclick();
  await first;
  await tick();
  assert.deepStrictEqual(t.box.renews, [["/api/projects/infra-prod/apps/cost-watch/renew", { needs_hash: "nh-1", power_digest: "pd-1", term: "90d" }]]);
  assert.strictEqual(t.dlg.open, false);
  assert.deepStrictEqual(t.box.reloads, ["infra-prod"]);
  assert.strictEqual(done, 1);
});

test("Renew refused because it changed: the words, the list as it is now, the choice kept, and the next press posts the new hash", async () => {
  const t = renewPage({ renewFail: apiErr("What this app needs changed since you looked: look again", 409, "needs_changed") });
  const now = ENDING({ needs_hash: "nh-2" });
  now.approval.power_digest = "pd-2";
  now.approval.targets[0].actions = ["ce:GetTags", "ce:GetCostAndUsage"];
  t.box.now = now;
  t.box.hooks.renew(ENDING());
  pickTerm(t, "until_stopped");
  await press(t);
  assert.strictEqual(t.dlg.open, true);
  assert.deepStrictEqual(texts(body(t), "dlg-err"), ["What this app needs changed since you looked: look again"]);
  assert.deepStrictEqual(texts(body(t), "appsee"), ["ce:GetTags,ce:GetCostAndUsage"]);
  t.box.renewFail = null;
  await press(t);
  assert.deepStrictEqual(t.box.renews[1][1], { needs_hash: "nh-2", power_digest: "pd-2", term: "until_stopped" });
});

test("Renew refused and the app cannot be renewed any more: the words stay and there is nothing left to press", async () => {
  const t = renewPage({ renewFail: apiErr("This app is paused", 409, "paused"), now: ENDING({ state: "paused", paused: "failing" }) });
  t.box.hooks.renew(ENDING());
  await press(t);
  assert.deepStrictEqual(texts(body(t), "dlg-err"), ["This app is paused"]);
  assert.strictEqual(go(t).disabled, true);
  await press(t);
  assert.strictEqual(t.box.renews.length, 1);
});

test("a dialog opened for Turn on after a renewal is the Turn on dialog again", async () => {
  const t = renewPage();
  t.box.hooks.renew(ENDING());
  t.dlg.close();
  t.box.api = (p, opt) => new Promise((res) => t.box.previews.push({ path: p, opt, res }));
  await turnOn(t);
  assert.strictEqual(t.els["appen-title"].textContent, "Turn on cost-watch in infra-prod");
  assert.strictEqual(byCls(body(t), "appsee").length, 0);
});

// The dialog while a press is out. A press waits for its answer here: Esc, the x and Cancel are held, as in the Delete dialog.
const heldEnable = async (t) => {
  let done;
  await turnOn(t, reply({ power_digest: "pd-1" }));
  t.box.api = () => new Promise((res, rej) => { done = { res, rej }; });
  const out = go(t).onclick();
  await tick();
  return { out, done };
};
const esc = (t) => { const e = { type: "cancel", defaultPrevented: false, preventDefault() { this.defaultPrevented = true; } }; t.dlg.dispatchEvent(e); return e.defaultPrevented; };

test("while Turn on is out the dialog cannot be closed; it can again after the answer", async () => {
  const t = page();
  await turnOn(t, reply({ power_digest: "pd-1" }));
  assert.strictEqual(esc(t), false);
  t.dlg.close();
  const { out, done } = await heldEnable(Object.assign(t, { again: t.box.previews.splice(0) }));
  assert.strictEqual(esc(t), true);
  assert.deepStrictEqual([t.els["appen-x"].disabled, t.els["appen-cancel"].disabled], [true, true]);
  done.rej(apiErr("This app is already on in this project", 409, "already_on"));
  await out;
  assert.strictEqual(esc(t), false);
  assert.deepStrictEqual([t.els["appen-x"].disabled, t.els["appen-cancel"].disabled], [false, false]);
});

test("a dialog closed anyway while its press is out: another project on screen is left as it is, and a refusal goes to the app's card", async () => {
  const t = page();
  const { out, done } = await heldEnable(t);
  t.dlg.close();
  t.box.shown = "infra-b";
  done.rej(apiErr("This app is already on in this project", 409, "already_on"));
  await out;
  assert.deepStrictEqual(t.box.reloads, []);
  assert.deepStrictEqual(t.box.late, [["infra-prod", "cost-watch", "This app is already on in this project"]]);
});

test("while Renew is out the dialog cannot be closed; its answer never reads the cards of another project", async () => {
  const t = renewPage();
  const real = t.box.api;
  let go1;
  t.box.api = (p, opt) => (/\/renew$/.test(p) ? new Promise((res) => { go1 = res; }) : real(p, opt));
  t.box.hooks.renew(ENDING());
  const out = go(t).onclick();
  await tick();
  assert.strictEqual(esc(t), true);
  t.dlg.close();
  t.box.shown = "infra-b";
  go1({ app: {} });
  await out;
  assert.deepStrictEqual(t.box.reloads, []);
});

test("Renew refused: the page it was opened from reads its card again too", async () => {
  const t = renewPage({ renewFail: apiErr("This app is paused", 409, "paused"), now: ENDING({ state: "paused", paused: "failing" }) });
  let read = 0;
  t.box.hooks.renew(ENDING(), () => { read++; });
  await press(t);
  assert.strictEqual(read, 1);
});

test("Renew whose answer was lost: a new approval on the card is told as renewed", async () => {
  const now = ENDING({ state: "approved" });
  Object.assign(now.approval, { id: "b", state: "approved", ends: "2027-03-24T07:00:00+07:00", renew: false });
  const t = renewPage({ renewFail: new Error("Failed to fetch"), now });
  t.box.hooks.renew(ENDING());
  await press(t);
  assert.deepStrictEqual(texts(body(t), "appen-said"), ["The approval is renewed, until 24 Mar 2027."]);
  assert.deepStrictEqual(texts(body(t), "dlg-err"), []);
  assert.strictEqual(go(t).disabled, true);
});

// ---- the page ------------------------------------------------------------------------------------------------------------------------------

test("index.html has the dialog (generic chrome, Esc ✕ and Cancel close it) and loads the two scripts after pfv-apps.js", () => {
  const html = read("index.html");
  const at = html.indexOf('<dialog id="app-enable-modal"');
  assert.ok(at >= 0, "the dialog");
  const d = html.slice(at, html.indexOf("</dialog>", at));
  for (const want of ['id="appen-title"', 'id="appen-body"', 'id="appen-go"', 'data-close="app-enable-modal"', 'class="dhd"', 'class="dbd pad"', 'class="dft"']) {
    assert.ok(d.includes(want), want);
  }
  assert.ok(!/box-=/.test(d), "the plain dialog chrome, not a box frame");
  const s = (f) => html.indexOf('<script src="/' + f + '"></script>');
  assert.ok(s("pfv-apps.js") > 0 && s("appsenable.js") > s("pfv-apps.js") && s("appsgithub.js") > s("appsenable.js") && s("pfv-appsenable.js") > s("appsgithub.js"));
});

test("the dialog's CSS fits a phone: no fixed width wider than the screen, and its body scrolls", () => {
  const css = read("app.css");
  const rules = css.match(/#app-enable-modal[^{]*\{[^}]*\}/g) || [];
  assert.ok(rules.length > 0);
  const main = rules.find((r) => /^#app-enable-modal\s*\{/.test(r));
  assert.match(main, /max-width:\s*calc\(100vw - 24px\)/);
  assert.match(main, /max-height:/);
  assert.ok(rules.some((r) => /#app-enable-modal\[open\]\s*\{[^}]*flex-direction:\s*column/.test(r)));
});

test("no innerHTML, and the words say project, never profile", () => {
  const src = read("pfv-appsenable.js");
  assert.ok(!/innerHTML|insertAdjacentHTML|outerHTML/.test(src));
  const strings = src.match(/"(?:[^"\\]|\\.)*"/g) || [];
  assert.deepStrictEqual(strings.filter((s) => /profile/i.test(s)), []);
});

test("pfv-appsenable.js defines its names as page globals in a context with no require and no module", () => {
  const ctx = vm.createContext({});
  for (const f of ["appsmodel.js", "appsskills.js", "appsenable.js", "appsgithub.js", "pfv-appsenable.js"]) new vm.Script(read(f)).runInContext(ctx);
  for (const n of ["pfappenOpen", "pfappenLibraryOffer"]) assert.strictEqual(new vm.Script("typeof " + n).runInContext(ctx), "function", n);
});
