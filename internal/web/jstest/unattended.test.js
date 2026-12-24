"use strict";
// Apps that run without a sign-in: the words and buttons of each state (unattmodel.js), and the dialog and the Credentials lines drawn from
// them (unattended.js). The answers are the server's (internal/web/unattended_api.go); its sentences are shown as they are.
const test = require("node:test");
const assert = require("node:assert");
const path = require("node:path");

const STATIC = path.join(__dirname, "..", "static");
const U = require(path.join(STATIC, "unattmodel.js"));
const A = require(path.join(STATIC, "appsmodel.js"));

const view = (over) => Object.assign({
  connection: "sandbox", enabled: true, right_kind: true, phase: "waiting", account: "123456789012", region: "eu-west-1",
  apps: [{ project: "web", app: "1cost", actions: ["ce:GetCostAndUsage", "ce:GetTags"], covered: false }],
  file: "terraform {}\n", next: "Apply this file once in account 123456789012, then press Check.",
}, over);
const off = (over) => view(Object.assign({ phase: "off", file: undefined, next: "Press Set up to get the file for AWS." }, over));
const on = (over) => view(Object.assign({ phase: "on", next: "", apps: [{ project: "web", app: "1cost", actions: ["ce:GetTags"], covered: true }] }, over));
const broken = (over) => view(Object.assign({ phase: "broken", broken: "The weekly check found a change in AWS.", next: "The apps on this connection do not run. Press Check to see what is wrong and turn it on again, or Turn off." }, over));
const passed = (over) => Object.assign({ ok: true, steps: [{ name: "sign_in", ok: true, text: "CuliBox can read this account." }, { name: "sessions", ok: true, text: "Each app gets its own role." }], digest: "d1" }, over);
const failed = (name, text) => ({ ok: false, steps: [{ name: "sign_in", ok: true, text: "CuliBox can read this account." }, { name, ok: false, text }] });
const open = (v, over) => Object.assign(U.unattNew("sandbox", v), over);
const ids = (v) => v.buttons.map((b) => b.id);
const refusal = (status, body) => Object.assign(new Error(body.error), { status, code: body.code, body });

const ALWAYS = "Removing someone's SSO access does not stop this. Turning it off here deletes the key on this computer. If the key may have been copied, disable the trust anchor in AWS too: only that ends it everywhere.";

// ---- the connection's row on Credentials ----

test("the row says whether apps run without a sign-in, and what to press", () => {
  const row = (v) => { const r = U.unattRow(v); return r && [r.text, r.tone, r.buttons.map((b) => b.label)]; };
  assert.deepStrictEqual(row(on()), ["Runs without you: on", "ok", ["Manage", "Turn off"]]);
  assert.deepStrictEqual(row(view()), ["Runs without you: not on yet", "", ["Manage", "Turn off"]]);
  assert.deepStrictEqual(row(off()), ["Runs without you: off", "", ["Manage"]]);
  assert.deepStrictEqual(row(view({ phase: "turning_on" })), ["Runs without you: turning on", "", ["Manage", "Turn off"]]);
  assert.deepStrictEqual(row(broken()), ["Runs without you: broken", "bad", ["Fix", "Turn off"]]);
});

test("the row carries the server's sentences whole", () => {
  assert.deepStrictEqual(U.unattRow(broken()).details, ["The weekly check found a change in AWS.", broken().next]);
  assert.deepStrictEqual(U.unattRow(on({ ends_soon: "It ends on 1 Feb 2027.", check_late: "CuliBox looks once a week." })).details, ["It ends on 1 Feb 2027.", "CuliBox looks once a week."]);
  assert.deepStrictEqual(U.unattRow(off({ note: "These apps could not go back." })).details, ["These apps could not go back."]);
  assert.deepStrictEqual(U.unattRow(view()).details, [], "what to do next is the dialog's");
  assert.deepStrictEqual(U.unattRow(broken({ broken: "the connection was removed", next: "" })).details, ["The connection was removed."], "a reason of the server that is no sentence yet");
});

test("with the setting off there is a row only for a setup that is on or broken", () => {
  for (const v of [off({ enabled: false }), view({ enabled: false }), off({ enabled: false, note: "x" })]) assert.strictEqual(U.unattRow(v), null);
  assert.deepStrictEqual(U.unattRow(broken({ enabled: false })).buttons.map((b) => b.id), ["manage", "off"], "nothing here can fix a setting");
  assert.ok(U.unattRow(on({ enabled: false })));
});

test("another kind of connection has a row only while a setup is left on it", () => {
  assert.strictEqual(U.unattRow(off({ right_kind: false })), null);
  assert.ok(U.unattRow(broken({ right_kind: false })));
});

test("a state that could not be read is said, and one that is not there is not", () => {
  assert.strictEqual(U.unattRow(null), null);
  assert.strictEqual(U.unattRow({ missing: true }), null);
  assert.deepStrictEqual(U.unattRow({ error: "Failed to fetch" }), { text: "Whether apps run without you could not be read: Failed to fetch", tone: "bad", details: [], buttons: [] });
});

// ---- the dialog ----

test("off: what it is for, Set up, and the sentence that is always there", () => {
  const v = U.unattDialog(open(off()));
  assert.strictEqual(v.title, 'Run apps on "sandbox" without a sign-in');
  assert.strictEqual(v.next, "Press Set up to get the file for AWS.");
  assert.deepStrictEqual(v.apps, [{ name: "1cost in web", actions: "ce:GetCostAndUsage, ce:GetTags", note: "" }]);
  assert.deepStrictEqual(v.buttons, [{ id: "start", label: "Set up", primary: true, off: false, why: "" }]);
  assert.strictEqual(v.file, null);
  assert.strictEqual(v.always, ALWAYS);
});

test("off without an app, with another kind of connection or with the setting off: words, and no Set up", () => {
  for (const o of [{ apps: [], next: "Turn on an app that uses this connection first." }, { right_kind: false }, { enabled: false }, { apps_error: "The apps cannot be read." }]) {
    assert.deepStrictEqual(ids(U.unattDialog(open(off(o)))), [], JSON.stringify(o));
  }
});

test("waiting: the file with what it adds, Check and Turn off; no paste box yet", () => {
  const v = U.unattDialog(open(view()));
  assert.deepStrictEqual(v.file, { text: "terraform {}\n", name: "culibox-sandbox.tf", note: "It adds roles that only read, and one policy that stops write windows from changing them." });
  assert.deepStrictEqual(ids(v), ["check", "off"]);
  assert.strictEqual(v.paste, null);
  assert.strictEqual(v.always, ALWAYS);
  assert.strictEqual(U.unattDialog(open(view({ connection: "a/b..c" }))).file.name, "culibox-a-b-c.tf", "a file name, not a path");
});

test("a failed check: its steps, no Turn on, and a paste box only when the file's parts could not be found", () => {
  let v = U.unattDialog(open(view(), { report: failed("roles", "AWS has no role with the current reads for: 1cost.") }));
  assert.deepStrictEqual(v.steps.map((s) => [s.ok, s.text]), [[true, "CuliBox can read this account."], [false, "AWS has no role with the current reads for: 1cost."]]);
  assert.deepStrictEqual(ids(v), ["check", "off"]);
  assert.strictEqual(v.paste, null);
  for (const step of ["anchor", "profile"]) {
    v = U.unattDialog(open(view(), { report: failed(step, "There is none.") }));
    assert.strictEqual(v.paste.label, "Applied it already? Paste what this command prints:");
    assert.strictEqual(v.paste.command, "terraform output culibox_unattended");
  }
  assert.deepStrictEqual(U.unattCheckBody(open(view(), { output: "  {}  " })), { output: "{}" });
  assert.ok(U.unattDialog(open(view(), { output: "{}", report: failed("roles", "x") })).paste, "what was pasted stays in sight");
});

test("a check that passed: every note before Turn on, one tick for each role without a pin", () => {
  const st = open(view(), { report: passed({ notes: ["Note one.", "Note two."], unpinned: [{ arn: "arn:aws:iam::123456789012:role/ci", profiles: ["ci", "old"], why: "Its trust names no anchor." }] }) });
  let v = U.unattDialog(st);
  assert.deepStrictEqual(v.notes, ["Note one.", "Note two."]);
  assert.deepStrictEqual(v.unpinned, [{ arn: "arn:aws:iam::123456789012:role/ci", label: "Accept the role ci", why: "Its trust names no anchor.", profiles: "Opened by: ci, old", ticked: false }]);
  assert.deepStrictEqual(v.buttons[0], { id: "on", label: "Turn on", primary: true, off: true, why: "Accept each role above first" });
  assert.strictEqual(U.unattOnBody(st), null);
  U.unattTick(st, "arn:aws:iam::123456789012:role/ci", true);
  v = U.unattDialog(st);
  assert.strictEqual(v.buttons[0].off, false);
  assert.deepStrictEqual(U.unattOnBody(st), { digest: "d1", accept_unpinned: ["arn:aws:iam::123456789012:role/ci"] });
  assert.deepStrictEqual(ids(v), ["on", "check", "off"]);
});

test("with the setting off there is no file: nothing can be checked, only turned off", () => {
  const v = U.unattDialog(open(view({ phase: "broken", enabled: false, broken: "it is switched off", file: "terraform {}\n" })));
  assert.strictEqual(v.file, null);
  assert.deepStrictEqual(v.buttons.map((b) => b.id), ["off"]);
});

test("on, and what AWS has is not what was turned on: Turn on accepts it, and one line says why it is there", () => {
  const LINE = "This is not what you turned on. Press Turn on to accept it as it is now; the weekly check stops the apps otherwise.";
  const v = on({ apps: view().apps.map((a) => ({ ...a, covered: true })) });
  const st = open(v, { report: passed({ changed: true }) });
  assert.strictEqual(U.unattDialog(st).changed, LINE);
  assert.deepStrictEqual(U.unattDialog(st).buttons.map((b) => b.id), ["on", "check", "off"]);
  assert.deepStrictEqual(U.unattOnBody(st), { digest: "d1", accept_unpinned: [] });
  // As it was turned on, an older server, and not a yes: nothing to turn on.
  for (const over of [{ changed: false }, {}, { changed: "true" }]) {
    const d = U.unattDialog(open(v, { report: passed(over) }));
    assert.deepStrictEqual([d.changed, d.buttons.map((b) => b.id)], ["", ["check", "off"]]);
  }
  // A check that failed offers nothing to accept.
  const bad = U.unattDialog(open(v, { report: { ok: false, changed: true, steps: [] } }));
  assert.deepStrictEqual([bad.changed, bad.buttons.map((b) => b.id)], ["", ["check", "off"]]);
});

test("the line of a changed setup is drawn after a check, and Turn on posts what was found", async () => {
  const t = await show(on({ apps: view().apps.map((a) => ({ ...a, covered: true })) }));
  t.box.answer = () => passed({ changed: true });
  await press(t, "Check");
  assert.ok(texts(t.body, ".unatt-warn").some((x) => x.startsWith("This is not what you turned on.")));
  t.box.answer = () => on();
  await press(t, "Turn on");
  assert.deepStrictEqual(posts(t)[1], ["/api/unattended/sandbox/on", { digest: "d1", accept_unpinned: [] }]);
});

test("a state with nothing to press has no row of buttons", async () => {
  const t = await show(view({ phase: "off", enabled: false, next: "Switched off." }));
  assert.strictEqual(t.foot.hidden, true);
  t.box.answer = () => view();
  await t.run("unattReadInto(unattSt)");
  assert.strictEqual(t.foot.hidden, false);
});

test("the dialog says that it is on, and the server's reason for an open role is a sentence", () => {
  assert.strictEqual(U.unattDialog(open(view({ phase: "on", next: "" }))).state, "Runs without you: on");
  assert.strictEqual(U.unattDialog(open(view())).state, "");
  const v = U.unattDialog(open(view(), { report: passed({ unpinned: [{ arn: "arn:aws:iam::123456789012:role/ci", profiles: [], why: "it accepts any trust anchor in the account" }] }) }));
  assert.strictEqual(v.unpinned[0].why, "It accepts any trust anchor in the account.");
});

test("Turn on needs the digest of a check that passed", () => {
  assert.strictEqual(U.unattOnBody(open(view())), null);
  assert.strictEqual(U.unattOnBody(open(view(), { report: passed({ digest: undefined }) })), null);
  assert.strictEqual(U.unattOnBody(open(view(), { report: Object.assign(failed("roles", "x"), { digest: "d" }) })), null);
  assert.deepStrictEqual(U.unattOnBody(open(view(), { report: passed() })), { digest: "d1", accept_unpinned: [] });
});

test("not_ready: the new list replaces the old one, the ticks go, and nothing is posted by itself", () => {
  const arn = "arn:aws:iam::123456789012:role/ci";
  const st = open(view(), { busy: "on", report: passed({ unpinned: [{ arn, profiles: [], why: "w" }] }) });
  U.unattTick(st, arn, true);
  const list = passed({ digest: "d2", notes: ["New."], unpinned: [{ arn, profiles: [], why: "w" }] });
  assert.strictEqual(U.unattRefused(st, refusal(409, { error: "The list changed.", code: "not_ready", report: list })), "");
  assert.strictEqual(st.report, list);
  assert.strictEqual(U.unattOnBody(st), null, "accepted for the list before");
  const v = U.unattDialog(st);
  assert.strictEqual(v.err, "The list changed.");
  assert.deepStrictEqual(v.notes, ["New."]);
});

test("a refusal: its words stay, the view it carries is drawn, and otherwise the view is read again", () => {
  const st = open(view(), { busy: "off" });
  assert.strictEqual(U.unattRefused(st, refusal(500, { error: "The key was not deleted.", code: "failed", view: broken() })), "");
  assert.strictEqual(st.view.phase, "broken");
  assert.strictEqual(st.busy, "");
  assert.strictEqual(U.unattDialog(st).err, "The key was not deleted.");
  assert.strictEqual(U.unattRefused(open(view(), { busy: "on", report: passed() }), refusal(409, { error: "A write window is open in this account.", code: "window_open" })), "read");
  assert.strictEqual(U.unattRefused(open(view()), new Error("Failed to fetch")), "read");
});

test("while a press is out, its button says so and none can be pressed again", () => {
  for (const [busy, v, id, label] of [["start", off(), "start", "Setting up…"], ["check", view(), "check", "Checking…"], ["off", view(), "off", "Turning off…"]]) {
    const d = U.unattDialog(open(v, { busy }));
    assert.strictEqual(d.buttons.find((b) => b.id === id).label, label);
    assert.ok(d.buttons.every((b) => b.off), busy);
  }
  const d = U.unattDialog(open(view(), { busy: "on", report: passed() }));
  assert.strictEqual(d.buttons[0].label, "Turning on…");
  assert.strictEqual(U.unattOnBody(open(view(), { busy: "on", report: passed() })), null);
});

test("on: every app covered needs nothing but Turn off and a look; a new or a smaller file is checked and turned on again", () => {
  assert.deepStrictEqual(ids(U.unattDialog(open(on()))), ["check", "off"]);
  assert.deepStrictEqual(ids(U.unattDialog(open(on(), { report: passed() }))), ["check", "off"], "there is nothing to turn on");
  const small = on({ smaller_file: true, next: "The apps ask for less than the applied file allows." });
  assert.strictEqual(U.unattDialog(open(small)).next, small.next);
  assert.deepStrictEqual(ids(U.unattDialog(open(small, { report: passed() }))), ["on", "check", "off"]);
  const more = on({ next: "Apply the current file, then press Check and Turn on.", apps: [{ project: "web", app: "1cost", actions: [], covered: true }, { project: "shop", app: "1cost", actions: ["x:Get"], covered: false }] });
  const v = U.unattDialog(open(more, { report: passed() }));
  assert.deepStrictEqual(ids(v), ["on", "check", "off"]);
  assert.deepStrictEqual(v.apps.map((a) => a.note), ["", "Not in the applied file yet, so it is refused"]);
});

test("on: the certificate's end, a late look and a note are the server's words", () => {
  const v = U.unattDialog(open(on({ ends_soon: "It ends on 1 Feb 2027.", check_late: "The last time that worked was 1 Dec 2026.", note: "N.", apps_error: "E." })));
  assert.deepStrictEqual(v.warnings, ["It ends on 1 Feb 2027.", "The last time that worked was 1 Dec 2026.", "E.", "N."]);
});

test("broken: Turn off is always there; Check only where the server speaks of it or gives the file", () => {
  assert.deepStrictEqual(ids(U.unattDialog(open(broken()))), ["check", "off"]);
  assert.deepStrictEqual(ids(U.unattDialog(open(broken(), { report: passed() }))), ["on", "check", "off"]);
  assert.deepStrictEqual(ids(U.unattDialog(open(broken({ file: undefined, next: "Press Turn off. The apps on this connection do not run until then." })))), ["off"]);
  assert.deepStrictEqual(ids(U.unattDialog(open(broken({ enabled: false })))), ["off"], "the server refuses a check then");
  assert.deepStrictEqual(ids(U.unattDialog(open(broken({ right_kind: false, file: undefined, next: "" })))), ["off"]);
  const v = U.unattDialog(open(broken()));
  assert.strictEqual(v.broken, "The weekly check found a change in AWS.");
});

test("before the view is there, and when it cannot be read", () => {
  let v = U.unattDialog(open(null));
  assert.strictEqual(v.wait, "Reading how this connection stands…");
  assert.deepStrictEqual(ids(v), []);
  v = U.unattDialog(open(null, { err: "Failed to fetch" }));
  assert.strictEqual(v.wait, "");
  assert.deepStrictEqual(ids(v), ["read"]);
});

test("Turn off asks once and says what it does", () => {
  const q = U.unattOffAsk("sandbox");
  assert.strictEqual(q.title, 'Turn off running without a sign-in on "sandbox"?');
  assert.strictEqual(q.body, "CuliBox deletes its key on this computer, and the apps on this connection need your AWS sign-in again. What the file made stays in AWS.");
  assert.deepStrictEqual(q.notes, ["If the key may have been copied, disable the trust anchor in AWS too: only that ends it everywhere."]);
  assert.strictEqual(q.confirmLabel, "Turn off");
  assert.strictEqual(U.unattOffAsk("").title, "Turn off this setup?");
});

// ---- setups that no connection shows ----

test("a damaged setup and one whose connection is gone are listed with their own Turn off, beside an error", () => {
  const v = U.unattSetups({ error: "A part cannot be read.", setups: [
    { id: "0a0a0a0a", connection: "old", damaged: false, account: "123456789012", region: "eu-west-1", anchor_arn: "arn:aws:rolesanywhere:x", text: "The connection old was removed." },
    { id: "0b0b0b0b", damaged: true, text: "It cannot be read." }, null, { text: "no id" }] });
  assert.strictEqual(v.error, "A part cannot be read.");
  assert.deepStrictEqual(v.items, [
    { id: "0a0a0a0a", connection: "old", title: "old", text: "The connection old was removed.", where: "Account 123456789012, eu-west-1", anchor: "arn:aws:rolesanywhere:x" },
    { id: "0b0b0b0b", connection: "", title: "A damaged setup", text: "It cannot be read.", where: "", anchor: "" },
  ]);
  assert.strictEqual(U.unattSetups({ setups: [] }), null);
  assert.strictEqual(U.unattSetups(null), null);
});

// ---- the app's card ----

const card = (over) => Object.assign({ project: "web", app: "1cost", version: "1.0.0", state: "approved", state_text: "approved", needs_hash: "h", run_now_left: 3, problems: [] }, over);
const target = (over) => Object.assign({ provider: "aws", connection: "sandbox", account: "123456789012", identity: "r", narrowed_by: "per_task", actions: ["ce:GetTags"] }, over);
const approval = (targets) => ({ id: "q1", state: "approved", term: "90d", ends: "2027-03-24T10:00:00Z", renew: false, power_digest: "p", targets, hosts: [], paid: [] });
const missed = (over) => card(Object.assign({ missed: { slot: "2026-12-21T07:00:00Z", connection: "sandbox" }, approval: approval([target()]) }, over));
const line = (c, o) => A.appsCardModel(c, o).lines.find((l) => l.kind === "missed");

test("the missed line offers to run without a sign-in, only with the setting on and for an agent role", () => {
  for (const phone of [false, true]) {
    const o = (v) => ({ phone, unattended: { sandbox: U.unattOffer(v) } });
    assert.deepStrictEqual(line(missed(), o(off())).offer, { button: { id: "unattended", label: "Let it run without me", connection: "sandbox" }, text: "" });
    assert.deepStrictEqual(line(missed(), o(off({ right_kind: false }))).offer, { button: null, text: "This needs a connection that uses an agent role." });
    for (const v of [off({ enabled: false }), off({ enabled: false, right_kind: false }), null, { error: "x" }, { missing: true }]) assert.strictEqual(line(missed(), o(v)).offer, null);
  }
  assert.strictEqual(line(missed()).offer, null);
});

test("an app that signs in as its own role has no sign-in line, no missed run and no wait", () => {
  const signIn = { text: "Sign in before Monday 07:00", fix: "sso_login", source_profile: "p" };
  const own = A.appsCardModel(missed({ sign_in: signIn, approval: approval([target({ narrowed_by: "premade_role" })]), last_run: { slot: "2026-12-21T07:00:00Z", state: "failed", class: "auth", at: "2026-12-21T07:00:00Z" } }));
  assert.strictEqual(own.signIn, null);
  assert.strictEqual(own.own, true);
  assert.deepStrictEqual(own.lines.map((l) => l.kind).filter((k) => k === "missed" || k === "last"), ["last"]);
  const mixed = A.appsCardModel(missed({ sign_in: signIn, approval: approval([target({ narrowed_by: "premade_role" }), target({ connection: "other" })]) }));
  assert.ok(mixed.signIn, "the other connection still needs the person");
  assert.strictEqual(mixed.own, false);
  assert.ok(!mixed.lines.some((l) => l.kind === "missed"), "the connection that was missed runs by itself now");
});

// ---- AWS does not limit the connection any more ----

const lost = (over) => ({ kind: "narrowing_lost", text: 'AWS no longer lets CuliBox limit the connection "sandbox" to this app\'s reads, so it got no access', fix: "accept-not-narrowed", connection: "sandbox", request_id: "q1", power_digest: "wide", ...over });

test("a lost limit: the server's words and the press that accepts it", () => {
  for (const phone of [false, true]) {
    const m = A.appsCardModel(card({ approval: approval([target()]), problems: [lost()] }), { phone });
    assert.strictEqual(m.problems[0].text, lost().text);
    assert.deepStrictEqual(m.problems[0].fix, { id: "widen", label: "Allow it without the limit", connection: "sandbox", body: { request_id: "q1", needs_hash: "h", power_digest: "wide" } });
    assert.deepStrictEqual(m.actions, [], "it does not run until then");
  }
  assert.strictEqual(A.appsCardModel(card({ problems: [lost({ text: "" })] })).problems[0].text, "AWS no longer lets CuliBox limit this connection, so the app does not run.");
});

test("a lost limit offers no press without all that the press posts, nor in a store that cannot change", () => {
  for (const o of [{ fix: undefined }, { request_id: "" }, { power_digest: undefined }]) assert.strictEqual(A.appsCardModel(card({ problems: [lost(o)] })).problems[0].fix, null);
  assert.strictEqual(A.appsCardModel(card({ needs_hash: "", problems: [lost()] })).problems[0].fix, null);
  assert.strictEqual(A.appsCardModel(card({ problems: [lost()] }), { readOnly: true }).problems[0].fix, null);
});

test("the second question says what it means, and for a trial that it runs again", () => {
  const q = A.appsWidenAsk(card(), "sandbox");
  assert.strictEqual(q.title, "Allow 1cost without the limit?");
  assert.strictEqual(q.body, 'Its runs then get everything the permission set of "sandbox" allows, not only this app\'s reads. AWS gives that access for hours, and it lasts past Stop or the end of the approval.');
  assert.deepStrictEqual(q.notes, []);
  assert.strictEqual(q.confirmLabel, "Allow it without the limit");
  assert.ok(q.danger);
  for (const state of ["trial", "waiting_approval"]) assert.deepStrictEqual(A.appsWidenAsk(card({ state }), "sandbox").notes, ["The trial has to run again before you can approve it."]);
});

// ---- the page (unattended.js) ---------------------------------------------------------------------------------------------------------------

const fs = require("node:fs");
const vm = require("node:vm");
const { EvNode, Text } = require("./fakedom.js");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const tick = async (n) => { for (let i = 0; i < (n || 5); i++) await new Promise((r) => setImmediate(r)); };
const plain = (x) => JSON.parse(JSON.stringify(x));

// One page: the two scripts as the browser runs them, the dialog's elements, and an api that the test answers: box.answer(method, path, body).
function page(over) {
  const dom = { activeElement: null };
  const mk = (tag) => {
    const n = new EvNode(tag, dom);
    n.scrollIntoView = () => box.scrolled.push(n.className);
    return n;
  };
  const dlg = mk("dialog");
  dlg.open = false;
  dlg.showModal = () => { dlg.open = true; };
  dlg.close = () => { if (dlg.open) { dlg.open = false; dlg.dispatchEvent({ type: "close" }); } };
  const els = { "unatt-modal": dlg, "unatt-title": mk("span"), "unatt-x": mk("button"), "unatt-body": mk("div"), "unatt-always": mk("p"), "unatt-foot": mk("div"), "creds-body": mk("div") };
  dlg.append(els["unatt-title"], els["unatt-x"], els["unatt-body"], els["unatt-always"], els["unatt-foot"]);
  Object.assign(dom, { getElementById: (id) => els[id] || null, createElement: mk, createTextNode: (t) => new Text(String(t)) });
  // A string that is appended is a text node, as in a browser.
  const add = EvNode.prototype.append;
  dom.createElement = (t) => { const n = mk(t); n.append = (...cs) => add.apply(n, cs.map((c) => (typeof c === "string" ? new Text(c) : c))); return n; };
  const box = Object.assign({ scrolled: [],
    document: dom, Promise, JSON, Map, Set, Object, Array, String, console, encodeURIComponent, setTimeout: () => 0,
    calls: [], asked: [], say: true, copied: [], blobs: [], paints: 0, credPaints: 0, confirmOpen: false, credView: { aws: [] },
    api: async (p, opt) => { const m = (opt && opt.method) || "GET"; const b = opt && opt.body ? JSON.parse(opt.body) : undefined; box.calls.push([m, p, b, opt]); return box.answer(m, p, b); },
    answer: () => view(),
    askConfirm: async (q) => { box.asked.push(q); return box.say; },
    copyText: (t, done) => { box.copied.push(t); done(true); },
    Blob: class { constructor(parts) { box.blobs.push(parts.join("")); } },
    URL: { createObjectURL: () => "blob:x", revokeObjectURL: () => {} },
    renderCredentials: () => { box.credPaints++; }, credWidthHold: () => box.confirmOpen, pfappRepaint: () => { box.paints++; },
  }, over);
  const ctx = vm.createContext(box);
  for (const f of ["unattmodel.js", "unattended.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  return { box, els, dlg, dom, body: els["unatt-body"], foot: els["unatt-foot"], run: (c) => new vm.Script(c).runInContext(ctx) };
}
const all = (n, sel) => n.querySelectorAll(sel);
const texts = (n, sel) => all(n, sel).map((x) => x.textContent);
const press = (t, label) => { const b = [...all(t.dlg, "button")].find((x) => x.textContent === label); assert.ok(b, "a button " + label + " in " + texts(t.dlg, "button")); return b.disabled ? undefined : b.onclick({ target: b }); };
const posts = (t) => t.box.calls.filter((c) => c[0] === "POST").map((c) => [c[1], c[2]]);
const show = async (v, over) => { const t = page(over); t.box.answer = () => v; t.run("unattOpen")("sandbox"); await tick(); return t; };

test("the dialog reads the state from this page's session and draws it: apps, file, Check, Turn off, and the sentence that is always there", async () => {
  const t = await show(view());
  assert.strictEqual(t.dlg.open, true);
  assert.strictEqual(t.els["unatt-title"].textContent, 'Run apps on "sandbox" without a sign-in');
  assert.deepStrictEqual(t.box.calls.map((c) => [c[0], c[1], c[3].credentials]), [["GET", "/api/unattended/sandbox", "same-origin"]]);
  assert.deepStrictEqual(texts(t.body, ".unatt-next"), ["Apply this file once in account 123456789012, then press Check."]);
  assert.deepStrictEqual(texts(t.body, ".unatt-app"), ["1cost in web"]);
  assert.deepStrictEqual(texts(t.body, ".unatt-reads"), ["ce:GetCostAndUsage, ce:GetTags"]);
  assert.strictEqual(t.els["unatt-always"].textContent, ALWAYS, "outside the part that scrolls");
  assert.deepStrictEqual(texts(t.foot, "button"), ["Turn off", "Check"]);
  assert.strictEqual(all(t.body, ".unatt-paste").length, 0);
});

test("Copy and Download carry the file; its text is in no address", async () => {
  const t = await show(view());
  press(t, "Copy");
  assert.deepStrictEqual(t.box.copied, ["terraform {}\n"]);
  const before = t.box.calls.length;
  press(t, "Download");
  assert.deepStrictEqual(t.box.blobs, ["terraform {}\n"]);
  assert.strictEqual(t.box.calls.length, before);
  assert.strictEqual(all(t.dlg, "a").length, 0, "the anchor is gone again");
});

test("Check draws what it found; Turn on waits for every tick, posts what was on screen, and what it changed shows elsewhere too", async () => {
  const t = await show(view());
  t.box.answer = () => passed({ notes: ["The file allows a write window on another connection."], unpinned: [{ arn: "arn:aws:iam::123456789012:role/legacy", why: "Its trust does not name a certificate.", profiles: ["p1"] }] });
  await press(t, "Check");
  assert.deepStrictEqual(posts(t), [["/api/unattended/sandbox/check", { output: "" }]]);
  assert.deepStrictEqual(all(t.body, ".unatt-steps")[0].children.map((li) => li.className), ["is-ok", "is-ok"]);
  assert.deepStrictEqual(t.box.scrolled, ["unatt-steps t-sm"], "what was found is brought into view");
  assert.deepStrictEqual(texts(t.body, ".unatt-note"), ["The file allows a write window on another connection."]);
  const on1 = [...all(t.foot, "button")].find((b) => b.textContent === "Turn on");
  assert.strictEqual(on1.disabled, true);
  assert.deepStrictEqual(texts(t.body, ".unatt-why"), ["Accept each role above first."]);
  const tickBox = all(t.body, "input")[0];
  assert.strictEqual(tickBox.checked, false);
  tickBox.checked = true;
  tickBox.onchange();
  t.box.answer = () => on();
  const paints = t.box.credPaints;
  await press(t, "Turn on");
  assert.deepStrictEqual(posts(t)[1], ["/api/unattended/sandbox/on", { digest: "d1", accept_unpinned: ["arn:aws:iam::123456789012:role/legacy"] }]);
  assert.deepStrictEqual(texts(t.foot, "button"), ["Turn off", "Check"]);
  assert.strictEqual(all(t.body, ".unatt-steps").length, 0);
  assert.ok(t.box.credPaints > paints && t.box.paints > 0, "Credentials and the cards are drawn again");
  assert.strictEqual(t.run("unattRowNode")("sandbox").querySelector(".unatt-state").textContent, "Runs without you: on");
});

test("not_ready: the new list replaces the old one, nothing is posted by itself, and the next press posts the new list", async () => {
  const t = await show(view());
  t.box.answer = () => passed();
  await press(t, "Check");
  t.box.answer = () => { throw refusal(409, { error: "AWS changed since the check.", code: "not_ready", report: passed({ digest: "d2", steps: [{ name: "sign_in", ok: true, text: "A new line." }] }) }); };
  await press(t, "Turn on");
  assert.strictEqual(posts(t).length, 2);
  assert.deepStrictEqual(texts(t.body, ".dlg-err"), ["AWS changed since the check."]);
  assert.strictEqual(t.box.scrolled.pop(), all(t.body, ".dlg-err")[0].className, "the refusal is brought into view");
  assert.ok(texts(t.body, ".unatt-steps")[0].includes("A new line."));
  t.box.answer = () => on();
  await press(t, "Turn on");
  assert.deepStrictEqual(posts(t)[2][1], { digest: "d2", accept_unpinned: [] });
});

test("the paste box comes with a check that could not find what the file made, and what is typed is sent and kept", async () => {
  const t = await show(view());
  t.box.answer = () => failed("anchor", "CuliBox could not find the trust anchor.");
  await press(t, "Check");
  assert.deepStrictEqual(all(t.body, ".unatt-steps")[0].children.map((li) => li.className), ["is-ok", "is-bad"]);
  assert.deepStrictEqual(texts(t.body, ".unatt-cmd"), ["terraform output culibox_unattended"]);
  const ta = all(t.body, "textarea")[0];
  ta.value = " { x } ";
  ta.oninput();
  await press(t, "Check");
  assert.deepStrictEqual(posts(t)[1], ["/api/unattended/sandbox/check", { output: "{ x }" }]);
  assert.strictEqual(all(t.body, "textarea")[0].value, " { x } ");
});

test("Turn off asks once, also while broken, and then says how it stands; not confirmed, it posts nothing", async () => {
  const t = await show(broken());
  t.box.say = false;
  await press(t, "Turn off");
  await tick();
  assert.deepStrictEqual(posts(t), []);
  t.box.say = true;
  t.box.answer = () => off({ note: "The key is deleted." });
  await press(t, "Turn off");
  await tick();
  assert.strictEqual(t.box.asked.length, 2);
  assert.deepStrictEqual(posts(t), [["/api/unattended/sandbox/off", {}]]);
  assert.deepStrictEqual(texts(t.body, ".unatt-warn"), ["The key is deleted."]);
  assert.deepStrictEqual(texts(t.foot, "button"), ["Set up"]);
});

test("a Turn off that stopped half way shows what is left, and can be pressed again", async () => {
  const t = await show(on());
  t.box.answer = () => { throw refusal(500, { error: "The key could not be deleted.", code: "failed", view: broken({ broken: "turning it off did not finish" }) }); };
  await press(t, "Turn off");
  await tick();
  assert.deepStrictEqual(texts(t.body, ".dlg-err"), ["The key could not be deleted."]);
  assert.deepStrictEqual(texts(t.body, ".unatt-broken"), ["Turning it off did not finish."]);
  assert.ok(texts(t.foot, "button").includes("Turn off"));
});

test("while a press that changes something is out, the dialog cannot be closed; while a check is out it can", async () => {
  const t = await show(view());
  const esc = () => !t.dlg.dispatchEvent({ type: "cancel" });
  let done;
  t.box.answer = () => new Promise((r) => { done = r; });
  const c = press(t, "Check");
  await tick();
  assert.strictEqual(esc(), false);
  assert.strictEqual([...all(t.foot, "button")].find((b) => b.textContent === "Checking…").getAttribute("aria-busy"), "true");
  done(passed());
  await c;
  const o = press(t, "Turn on");
  await tick();
  assert.strictEqual(esc(), true);
  assert.strictEqual(t.els["unatt-x"].disabled, true);
  done(on());
  await o;
  assert.strictEqual(esc(), false);
  assert.strictEqual(t.els["unatt-x"].disabled, false);
});

test("an answer to a read that a press overtook does not bring the old state back", async () => {
  const t = page();
  let old;
  t.box.answer = (m) => (m === "GET" ? new Promise((r) => { old = r; }) : off());
  t.run("unattViews").set("sandbox", on());
  t.run("unattOpen")("sandbox");
  await press(t, "Turn off");
  await tick();
  assert.deepStrictEqual(texts(t.foot, "button"), ["Set up"]);
  old(on());
  await tick();
  assert.deepStrictEqual(texts(t.foot, "button"), ["Set up"]);
  assert.strictEqual(t.run("unattViews").get("sandbox").phase, "off");
});

test("the keyboard stays on the button that was pressed", async () => {
  const t = await show(view());
  [...all(t.foot, "button")].find((b) => b.textContent === "Check").focus();
  t.box.answer = () => failed("roles", "A role is missing.");
  await press(t, "Check");
  assert.strictEqual(t.dom.activeElement.textContent, "Check");
  assert.ok(t.foot.contains(t.dom.activeElement));
});

test("Credentials: each connection is asked, the setups that none shows too, and it is drawn once; nothing new draws nothing", async () => {
  const t = page();
  t.box.answer = (m, p) => (p === "/api/unattended" ? { setups: [{ id: "ab12", connection: "old", damaged: false, account: "123456789012", region: "eu-west-1", anchor_arn: "arn:aws:rolesanywhere:eu-west-1:123456789012:trust-anchor/x", text: "Its connection is gone." }] } : on());
  await t.run("unattLoadCreds")([{ name: "sandbox" }, { name: "prod" }]);
  assert.deepStrictEqual(t.box.calls.map((c) => c[1]).sort(), ["/api/unattended", "/api/unattended/prod", "/api/unattended/sandbox"]);
  assert.strictEqual(t.box.credPaints, 1);
  await t.run("unattLoadCreds")([{ name: "sandbox" }, { name: "prod" }]);
  assert.strictEqual(t.box.credPaints, 1);
  const row = t.run("unattRowNode")("prod");
  assert.deepStrictEqual(texts(row, "button"), ["Manage", "Turn off"]);
  const node = t.run("unattSetupsNode")();
  assert.deepStrictEqual(texts(node, ".unatt-setup-title"), ["old"]);
  assert.deepStrictEqual(texts(node, ".unatt-arn"), ["arn:aws:rolesanywhere:eu-west-1:123456789012:trust-anchor/x"]);
  // Its own Turn off, by its id; the answer is the list that is left.
  t.box.answer = () => ({ setups: [] });
  await all(node, "button")[0].onclick();
  assert.strictEqual(t.box.asked.length, 1);
  assert.deepStrictEqual(posts(t), [["/api/unattended/setups/ab12/off", {}]]);
  assert.strictEqual(t.run("unattSetupsNode")(), null);
});

test("Credentials: a setup that could not be turned off says why and keeps its Turn off", async () => {
  const t = page();
  t.box.answer = (m, p) => (p === "/api/unattended" ? { setups: [{ id: "ab12", damaged: true, text: "Its file is damaged." }] } : off());
  await t.run("unattLoadCreds")([]);
  t.box.answer = () => { throw refusal(500, { error: "The key could not be deleted.", code: "failed" }); };
  await all(t.run("unattSetupsNode")(), "button")[0].onclick();
  const node = t.run("unattSetupsNode")();
  assert.deepStrictEqual(texts(node, ".unatt-err"), ["The key could not be deleted."]);
  assert.deepStrictEqual([texts(node, "button"), all(node, "button")[0].disabled], [["Turn off"], false]);
});

test("Credentials: a server without it, and the setting off, show nothing; a question being answered is not painted over", async () => {
  const t = page();
  t.box.answer = () => { throw Object.assign(new Error("not found"), { status: 404 }); };
  await t.run("unattLoadCreds")([{ name: "sandbox" }]);
  assert.strictEqual(t.run("unattRowNode")("sandbox"), null);
  assert.strictEqual(t.run("unattSetupsNode")(), null);
  t.box.answer = (m, p) => (p === "/api/unattended" ? { setups: [] } : off({ enabled: false }));
  t.box.confirmOpen = true;
  const n = t.box.credPaints;
  await t.run("unattLoadCreds")([{ name: "sandbox" }]);
  assert.strictEqual(t.box.credPaints, n);
  assert.strictEqual(t.run("unattRowNode")("sandbox"), null);
});

test("every string of the server is drawn as text, and the scripts write no markup and no log", async () => {
  const evil = "<img src=x onerror=alert(1)>";
  const t = await show(broken({ broken: evil, note: evil, file: evil, apps: [{ project: evil, app: evil, actions: [evil], covered: false }] }));
  assert.strictEqual(all(t.dlg, "img").length, 0);
  assert.strictEqual(all(t.body, "pre")[0].textContent, evil);
  for (const f of ["unattended.js", "unattmodel.js"]) assert.ok(!/innerHTML|insertAdjacentHTML|outerHTML|document\.write|console\./.test(read(f)), f);
});

test("index.html has the dialog and loads the two scripts before credentials.js and pfv-apps.js use them", () => {
  const html = read("index.html");
  const at = html.indexOf('<dialog id="unatt-modal"');
  const d = html.slice(at, html.indexOf("</dialog>", at));
  for (const want of ['id="unatt-title"', 'id="unatt-x"', 'id="unatt-body"', 'id="unatt-always"', 'id="unatt-foot"', 'data-close="unatt-modal"', 'class="dhd"', 'class="dbd pad"', 'class="dft"']) assert.ok(d.includes(want), want);
  assert.ok(html.indexOf('src="/unattended.js"') > html.indexOf('src="/unattmodel.js"') && html.indexOf('src="/unattmodel.js"') > 0);
  assert.deepStrictEqual(plain(Object.keys(U)).includes("unattDialog"), true);
});
