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
    { id: "0a0a0a0a", connection: "old", title: "Running without a sign-in: old", text: "The connection old was removed.", where: "Account 123456789012, eu-west-1", anchor: "arn:aws:rolesanywhere:x" },
    { id: "0b0b0b0b", connection: "", title: "Running without a sign-in: a damaged setup", text: "It cannot be read.", where: "", anchor: "" },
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
