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
  connection: "sandbox", enabled: true, right_kind: true, may_check: true, phase: "waiting", account: "123456789012", region: "eu-west-1",
  apps: [{ project: "web", app: "1cost", actions: ["ce:GetCostAndUsage", "ce:GetTags"], covered: false }],
  file: "terraform {}\n", next: "Apply this file once in account 123456789012, then press Check.",
}, over);
const off = (over) => view(Object.assign({ phase: "off", may_check: false, file: undefined, next: "Press Set up to get the file for AWS." }, over));
const on = (over) => view(Object.assign({ phase: "on", next: "", apps: [{ project: "web", app: "1cost", actions: ["ce:GetTags"], covered: true }] }, over));
const broken = (over) => view(Object.assign({ phase: "broken", broken: "The weekly check found a change in AWS.", next: "The apps on this connection do not run. Press Check to see what is wrong and turn it on again, or Turn off." }, over));
const passed = (over) => Object.assign({ ok: true, steps: [{ name: "sign_in", ok: true, text: "CuliBox can read this account." }, { name: "sessions", ok: true, text: "Each app gets its own role." }], digest: "d1", apps: view().apps, file: view().file }, over);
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
  assert.deepStrictEqual(row(view({ phase: "turning_on", may_check: false })), ["Runs without you: turning on", "", ["Manage", "Turn off"]]);
  assert.deepStrictEqual(row(view({ phase: "turning_on" })), ["Runs without you: not finished", "", ["Manage", "Turn off"]]);
  assert.deepStrictEqual(row(broken()), ["Runs without you: broken", "bad", ["Fix", "Turn off"]]);
});

test("the row carries the server's sentences whole", () => {
  assert.deepStrictEqual(U.unattRow(broken()).details, ["The weekly check found a change in AWS.", broken().next]);
  assert.deepStrictEqual(U.unattRow(on({ ends_soon: "It ends on 1 Feb 2027.", check_late: "CuliBox looks once a week." })).details, ["It ends on 1 Feb 2027.", "CuliBox looks once a week."]);
  assert.deepStrictEqual(U.unattRow(off({ note: "These apps could not go back." })).details, ["These apps could not go back."]);
  assert.deepStrictEqual(U.unattRow(view()).details, [], "what to do next is the dialog's");
  assert.deepStrictEqual(U.unattRow(broken({ broken: "the connection was removed", next: "" })).details, ["The connection was removed."], "a reason of the server that is no sentence yet");
});

test("with the setting off a setup keeps its row until it is off, and after that while there is something left to say", () => {
  assert.strictEqual(U.unattRow(off({ enabled: false })), null);
  const OFF = "Running apps without a sign-in is switched off in this CuliBox's settings.";
  const row = U.unattRow(view({ enabled: false, may_check: false, next: OFF }));
  assert.deepStrictEqual([row.text, row.details, row.buttons.map((b) => b.label)], ["Runs without you: not on yet", [OFF], ["Manage", "Turn off"]], "its key is still here, and AWS trusts it");
  assert.deepStrictEqual(U.unattRow(broken({ enabled: false, may_check: false })).buttons.map((b) => b.label), ["Fix", "Turn off"], "the refusals say Fix, so it is there whatever helps");
  assert.ok(U.unattRow(on({ enabled: false })));
  assert.ok(U.unattRow(view({ enabled: false, phase: "turning_on" })));
  for (const o of [{ enabled: false }, { right_kind: false }]) assert.deepStrictEqual(U.unattRow(off({ ...o, note: "These apps do not run now." })).details, ["These apps do not run now."]);
});

test("another kind of connection has a row only while a setup is left on it", () => {
  assert.strictEqual(U.unattRow(off({ right_kind: false })), null);
  assert.ok(U.unattRow(view({ right_kind: false })));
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
  assert.strictEqual(v.next, "Press Set up to get the file for AWS. You get a Terraform file to apply once, with your own rights in that account.");
  assert.deepStrictEqual(v.apps, [{ name: "1cost in web", actions: "ce:GetCostAndUsage, ce:GetTags", note: "", isNew: false }]);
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
  assert.deepStrictEqual(v.file, { text: "terraform {}\n", name: "culibox-sandbox.tf", note: "It adds roles that only read. If this connection can write, it also adds a policy that stops write windows from changing them." });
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
  assert.deepStrictEqual(v.unpinned, [{ arn: "arn:aws:iam::123456789012:role/ci", label: "Accept the role ci", why: "Its trust names no anchor.", profiles: "Opened by: ci, old", accepted: false, ticked: false }]);
  assert.deepStrictEqual(v.buttons[0], { id: "on", label: "Turn on", primary: true, off: true, why: "Accept each role above first" });
  assert.strictEqual(U.unattOnBody(st), null);
  U.unattTick(st, "arn:aws:iam::123456789012:role/ci", true);
  v = U.unattDialog(st);
  assert.strictEqual(v.buttons[0].off, false);
  assert.deepStrictEqual(U.unattOnBody(st), { digest: "d1", accept_unpinned: ["arn:aws:iam::123456789012:role/ci"] });
  assert.deepStrictEqual(ids(v), ["on", "check", "off"]);
});

test("with the setting off there is no file: nothing can be checked, only turned off", () => {
  const v = U.unattDialog(open(view({ phase: "broken", enabled: false, may_check: false, broken: "it is switched off", file: "terraform {}\n" })));
  assert.strictEqual(v.file, null);
  assert.deepStrictEqual(v.buttons.map((b) => b.id), ["off"]);
});

test("on, and what AWS has is not what was turned on: Turn on accepts it, and one line says why it is there", () => {
  const LINE = "This differs from what you turned on. Press Turn on to accept it as it is now. If something changed in AWS, the weekly check may stop the apps until you do.";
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
  assert.ok(texts(t.body, ".unatt-warn").some((x) => x.startsWith("This differs from what you turned on.")));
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
  assert.deepStrictEqual(ids(U.unattDialog(open(small, { report: passed({ changed: true }) }))), ["on", "check", "off"]);
  const more = on({ next: "Apply the current file, then press Check and Turn on.", apps: [{ project: "web", app: "1cost", actions: [], covered: true }, { project: "shop", app: "1cost", actions: ["x:Get"], covered: false }] });
  assert.deepStrictEqual(U.unattDialog(open(more)).apps.map((a) => a.note), ["", "Not in the applied file yet, so it is refused"]);
  const v = U.unattDialog(open(more, { report: passed({ changed: true, apps: more.apps }) }));
  assert.deepStrictEqual(ids(v), ["on", "check", "off"]);
  assert.deepStrictEqual(v.apps.map((a) => a.note), ["", "Not turned on yet, so it is refused"], "the check found its role in AWS");
});

test("on: the certificate's end, a late look and a note are the server's words", () => {
  const v = U.unattDialog(open(on({ ends_soon: "It ends on 1 Feb 2027.", check_late: "The last time that worked was 1 Dec 2026.", note: "N.", apps_error: "E." })));
  assert.deepStrictEqual(v.warnings, ["It ends on 1 Feb 2027.", "The last time that worked was 1 Dec 2026.", "E.", "N."]);
});

test("broken: Turn off and Fix are always there; Check and the file only where the server says that a check can help", () => {
  assert.deepStrictEqual(ids(U.unattDialog(open(broken()))), ["check", "off"]);
  assert.deepStrictEqual(ids(U.unattDialog(open(broken(), { report: passed() }))), ["on", "check", "off"]);
  assert.strictEqual(U.unattDialog(open(broken())).broken, "The weekly check found a change in AWS.");
  for (const may_check of [false, undefined, "true"]) {
    const v = broken({ may_check }); // with a file, and a next step that names Check
    const d = U.unattDialog(open(v, { report: passed() }));
    assert.deepStrictEqual([ids(d), d.file, d.steps, d.paste], [["off"], null, [], null]);
    assert.strictEqual(U.unattRow(v).buttons[0].label, "Fix", "the refusals say to press it, and the dialog says what helps");
  }
});

test("before the view is there, and when it cannot be read", () => {
  let v = U.unattDialog(open(null));
  assert.strictEqual(v.wait, "Reading how this connection stands…");
  assert.deepStrictEqual(ids(v), []);
  v = U.unattDialog(open(null, { err: "Failed to fetch" }));
  assert.strictEqual(v.wait, "");
  assert.deepStrictEqual(ids(v), ["read"]);
});

const web = { project: "web", app: "1cost", actions: ["ce:GetTags"], covered: false };
const secret = { project: "secret", app: "1cost", actions: ["ce:GetTags", "ec2:DescribeRegions"], covered: false };

test("a report is about its own apps and file: they are drawn in place of the view's, after a check and after a refusal", () => {
  const st = open(view({ apps: [web] }), { report: passed({ apps: [secret, web], file: "new {}\n" }) });
  const names = () => U.unattDialog(st).apps.map((a) => a.name);
  assert.deepStrictEqual(names(), ["1cost in secret", "1cost in web"]);
  assert.strictEqual(U.unattDialog(st).file.text, "new {}\n");
  U.unattRefused(st, refusal(409, { error: "The list changed.", code: "not_ready", report: passed({ digest: "d2", apps: [secret], file: "third {}\n" }) }));
  assert.deepStrictEqual([names(), U.unattDialog(st).file.text, U.unattOnBody(st).digest], [["1cost in secret"], "third {}\n", "d2"]);
  // A check that failed is about its list too; without one the view's stays.
  U.unattTakeReport(st, Object.assign(failed("roles", "x"), { apps: [secret, web] }));
  assert.deepStrictEqual(names(), ["1cost in secret", "1cost in web"]);
  U.unattTakeReport(st, failed("sign_in", "x"));
  assert.deepStrictEqual(names(), ["1cost in web"]);
});

test("a report that does not name every app and the file of its digest cannot be turned on", () => {
  const bad = [{ apps: undefined }, { apps: null }, { apps: [] }, { apps: "web" }, { apps: [web, null] }, { apps: [web, { ...secret, project: "" }] },
    { apps: [web, { ...secret, app: 7 }] }, { apps: [web, { ...secret, actions: null }] }, { apps: [web, { ...secret, actions: ["a:Get", 7] }] }, { file: undefined }, { file: "" }];
  for (const over of bad) for (const v of [view(), broken(), on()]) {
    const st = open(v);
    U.unattTakeReport(st, passed({ changed: true, ...over }));
    assert.strictEqual(U.unattOnBody(st), null, JSON.stringify(over));
    const d = U.unattDialog(st);
    assert.deepStrictEqual([ids(d), d.changed, d.said], [["check", "off"], "", ""]);
    assert.strictEqual(d.err, "This answer does not name the apps and the file it is for, so it cannot be turned on. Press Check again");
  }
});

test("a new list of a refused Turn on marks what was not on the list before: another project, app or read", () => {
  const more = { ...web, actions: ["ce:GetTags", "ec2:DescribeRegions"] };
  const marks = (st) => U.unattDialog(st).apps.map((a) => [a.name, a.isNew]);
  const refuse = (st, report) => U.unattRefused(st, refusal(409, { error: "The list changed.", code: "not_ready", report }));
  const st = open(view({ apps: [secret] }), { report: passed({ apps: [web] }) }); // the report's list was drawn, not the view's
  refuse(st, passed({ apps: [secret, web] }));
  assert.deepStrictEqual(marks(st), [["1cost in secret", true], ["1cost in web", false]]);
  assert.strictEqual(U.unattDialog(st).errFirst, true);
  refuse(st, passed({ apps: [secret, more] }));
  assert.deepStrictEqual(marks(st), [["1cost in secret", false], ["1cost in web", true]], "the same app with another read");
  U.unattTakeReport(st, passed({ apps: [web] }));
  assert.deepStrictEqual([marks(st), U.unattDialog(st).errFirst], [[["1cost in web", false]], false], "a check starts anew");
  // Any other refusal has no list, and stays at the end.
  U.unattRefused(st, refusal(409, { error: "A write window is open.", code: "window_open" }));
  assert.deepStrictEqual([marks(st), U.unattDialog(st).errFirst], [[["1cost in web", false]], false]);
});

test("the trust anchor to disable is named wherever it is known, also after Turn off", () => {
  const arn = "arn:aws:rolesanywhere:eu-west-1:123456789012:trust-anchor/x";
  for (const v of [on, broken, off, view]) {
    assert.strictEqual(U.unattDialog(open(v({ anchor_arn: arn }))).anchor, arn);
    assert.strictEqual(U.unattDialog(open(v())).anchor, "");
  }
});

test("on as it was turned on: the accepted roles say so and have no tick; with a change each is accepted again", () => {
  const arn = "arn:aws:iam::123456789012:role/ci";
  const u = { arn, profiles: ["ci"], why: "Its trust names no anchor." };
  const roles = (v, report) => U.unattDialog(open(v, { report })).unpinned.map((x) => [x.label, x.accepted, x.why]);
  const v = on({ accepted_unpinned: [arn] });
  assert.deepStrictEqual(roles(v, null), [["Accepted: the role ci", true, ""]]);
  assert.deepStrictEqual(roles(v, passed({ changed: false, unpinned: [u] })), [["Accepted: the role ci", true, u.why]]);
  assert.deepStrictEqual(roles(v, passed({ changed: true, unpinned: [u] })), [["Accept the role ci", false, u.why]]);
  assert.deepStrictEqual(roles(broken({ accepted_unpinned: [arn] }), passed({ unpinned: [u] })), [["Accept the role ci", false, u.why]]);
  assert.deepStrictEqual(roles(broken({ accepted_unpinned: [arn] }), null), []);
});

test("while it is being turned on elsewhere the dialog says so, with the server's next step", () => {
  const v = U.unattDialog(open(view({ phase: "turning_on", may_check: false, next: "Wait for it." })));
  assert.deepStrictEqual([v.state, v.tone, v.next, ids(v)], ["Turning on…", "", "Wait for it.", ["off"]]);
});

test("a Turn on that was not finished is not drawn as one to wait for: Check, then Turn on, and Turn off always", () => {
  const next = "Turning this on was not finished. CuliBox tries that again by itself. Or press Check and Turn on, or Turn off.";
  const v = view({ phase: "turning_on", next });
  const first = U.unattDialog(open(v));
  assert.deepStrictEqual([first.state, first.tone, first.next, ids(first)], ["Not finished", "", next, ["check", "off"]]);
  assert.deepStrictEqual(ids(U.unattDialog(open(v, { report: failed("roles", "AWS has no role for 1cost.") }))), ["check", "off"]);
  const st = open(v, { report: passed() });
  const ready = U.unattDialog(st);
  assert.deepStrictEqual(ids(ready), ["on", "check", "off"]);
  assert.ok(ready.buttons.every((b) => !b.off));
  assert.deepStrictEqual(U.unattOnBody(st), { digest: "d1", accept_unpinned: [] });
  assert.deepStrictEqual(U.unattRow(v).details, [next]);
});

test("a check that passed leaves one step, and the first line says it", () => {
  const FINISH = "The check passed. Press Turn on to finish.";
  const next = (v, report) => U.unattDialog(open(v, { report })).next;
  assert.strictEqual(next(view(), passed()), FINISH);
  assert.strictEqual(next(broken(), passed()), FINISH);
  const role = "arn:aws:iam::123456789012:role/ci";
  const st = open(view(), { report: passed({ unpinned: [{ arn: role, why: "w" }] }) });
  assert.strictEqual(U.unattDialog(st).next, "The check passed. Accept each role below, then press Turn on to finish.");
  U.unattTick(st, role, true);
  assert.strictEqual(U.unattDialog(st).next, FINISH);
  assert.strictEqual(next(view(), null), view().next);
  assert.strictEqual(next(view(), failed("anchor", "There is no trust anchor.")), view().next);
  assert.strictEqual(next(on({ next: "Apply the current file, then press Check and Turn on." }), passed({ changed: true })), FINISH);
  assert.strictEqual(next(on(), passed({ changed: true })), "", "what differs has its own line");
  assert.strictEqual(next(on(), passed({ changed: false })), "", "on, and as it was: nothing to press");
});

test("before Set up the dialog says what comes; not where it cannot be pressed", () => {
  const FILE = "You get a Terraform file to apply once, with your own rights in that account.";
  assert.strictEqual(U.unattDialog(open(off())).next, "Press Set up to get the file for AWS. " + FILE);
  for (const v of [off({ apps: [] }), off({ enabled: false }), off({ right_kind: false }), view()]) assert.ok(!U.unattDialog(open(v)).next.includes(FILE));
});

test("a check that failed while it is on says what that means for the apps: the server says whether the weekly check stops them", () => {
  const GO = "This check did not pass. The apps go on for now";
  const doubt = (v, report, stops) => U.unattDialog(open(v, { report: report && Object.assign(report, { stops }) })).doubt;
  const NEXT = { next: "Apply the current file, then press Check and Turn on." };
  for (const step of ["sign_in", "anchor", "profile", "roles", "write_windows", "others", "sessions"]) {
    for (const over of [{}, NEXT]) {
      assert.strictEqual(doubt(on(over), failed(step, "x"), true), GO + "; if it is still so at the weekly check, they stop.", step);
      assert.strictEqual(doubt(on(over), failed(step, "x"), false), GO + ".", step);
    }
  }
  for (const older of [undefined, "true", 1]) assert.strictEqual(doubt(on(), failed("anchor", "x"), older), GO + ".", "not said, so not claimed");
  for (const [v, r] of [[on(), null], [on(), passed()], [view(), failed("anchor", "x")], [broken(), failed("anchor", "x")]]) assert.strictEqual(doubt(v, r, true), "");
});

test("apps that are left out because their project is gone are named", () => {
  const GONE = "These apps are left out, because their project does not exist any more: 1cost in the project old. Turn each one off.";
  assert.deepStrictEqual(U.unattDialog(open(view({ apps_gone: GONE, note: "N." }))).warnings, [GONE, "N."]);
  assert.deepStrictEqual(U.unattRow(on({ apps_gone: GONE })).details, [GONE]);
});

test("what a check came to is one line for a screen reader", () => {
  const said = (over) => U.unattDialog(open(view(), over)).said;
  assert.strictEqual(said({}), "");
  assert.strictEqual(said({ report: passed() }), "The check passed.");
  assert.strictEqual(said({ report: failed("roles", "AWS has no role for 1cost.") }), "The check failed. AWS has no role for 1cost.");
  assert.strictEqual(said({ report: passed(), busy: "on" }), "");
  assert.strictEqual(said({ report: passed(), err: "The list changed." }), "", "the refusal is an alert of its own");
});

test("Turn off asks once and says what it does", () => {
  const q = U.unattOffAsk("sandbox");
  assert.strictEqual(q.title, 'Turn off running without a sign-in on "sandbox"?');
  assert.strictEqual(q.body, "CuliBox deletes its key on this computer, and the apps on this connection need your AWS sign-in again. Access an app already has ends within 15 minutes. What the file made stays in AWS.");
  assert.deepStrictEqual(q.notes, ["If the key may have been copied, disable the trust anchor in AWS too: only that ends it everywhere."]);
  assert.strictEqual(q.confirmLabel, "Turn off");
});

test("Turn off of a setup in the list: the same question where its apps change, another where only its key goes", () => {
  const ask = (item, v) => { const q = U.unattSetupAsk(Object.assign({ connection: "", damaged: true }, item), v); return [q.title, q.body]; };
  const KEY = "CuliBox deletes the key of this setup on this computer. How your apps sign in does not change. What its file made stays in AWS.";
  const whole = [U.unattOffAsk("old").title, U.unattOffAsk("old").body];
  assert.deepStrictEqual(ask({}), ["Turn off this setup?", KEY]);
  for (const v of [on(), view(), broken({ not_after: "2027-03-01T00:00:00Z" })]) assert.deepStrictEqual(ask({ connection: "old" }, v), ['Turn off the damaged setup of "old"?', KEY], "another setup serves the apps");
  // Its connection is gone, or the damaged one is all there is of it.
  assert.deepStrictEqual(ask({ connection: "old", damaged: false }, undefined), whole);
  for (const v of [undefined, { missing: true }, broken(), off()]) assert.deepStrictEqual(ask({ connection: "old" }, v), whole);
  assert.deepStrictEqual(U.unattSetupAsk({ connection: "", damaged: true }).notes, U.unattOffAsk("old").notes);
});

// ---- setups that no connection shows ----

test("a damaged setup and one whose connection is gone are listed with their own Turn off, beside an error", () => {
  const v = U.unattSetups({ error: "A part cannot be read.", setups: [
    { id: "0a0a0a0a", connection: "old", damaged: false, account: "123456789012", region: "eu-west-1", anchor_arn: "arn:aws:rolesanywhere:x", text: "The connection old was removed." },
    { id: "0b0b0b0b", damaged: true, text: "It cannot be read." }, null, { text: "no id" }] });
  assert.strictEqual(v.error, "A part cannot be read.");
  assert.deepStrictEqual(v.items, [
    { id: "0a0a0a0a", connection: "old", damaged: false, title: "old", text: "The connection old was removed.", where: "Account 123456789012, eu-west-1", anchor: "arn:aws:rolesanywhere:x" },
    { id: "0b0b0b0b", connection: "", damaged: true, title: "A damaged setup", text: "It cannot be read.", where: "", anchor: "" },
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
  const els = { "unatt-modal": dlg, "unatt-title": mk("span"), "unatt-x": mk("button"), "unatt-body": mk("div"), "unatt-always": mk("p"), "unatt-said": mk("p"), "unatt-foot": mk("div"), "creds-body": mk("div") };
  dlg.append(els["unatt-title"], els["unatt-x"], els["unatt-body"], els["unatt-always"], els["unatt-said"], els["unatt-foot"]);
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

// Where CuliBox has no boxes, the server refuses Set up: its words are on the dialog, and no file is.
test("a refused Set up: the reason stays over the state that is read again", async () => {
  const t = await show(off({ file: undefined }));
  const why = "Apps run in boxes, and boxes are not available: Docker was not found.";
  t.box.answer = (m) => { if (m === "POST") throw refusal(409, { error: why, code: "refused" }); return off({ file: undefined }); };
  await press(t, "Set up");
  assert.deepStrictEqual(posts(t), [["/api/unattended/sandbox/start", {}]]);
  assert.deepStrictEqual(texts(t.body, ".dlg-err"), [why]);
  assert.strictEqual(all(t.body, ".unatt-file").length, 0);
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

test("an app that was turned on elsewhere while the dialog was open is on screen before Turn on can take it", async () => {
  const t = await show(view({ apps: [web] }));
  assert.deepStrictEqual(texts(t.body, ".unatt-app"), ["1cost in web"]);
  t.box.answer = () => passed({ apps: [secret, web], file: "both {}\n" });
  await press(t, "Check");
  assert.deepStrictEqual(texts(t.body, ".unatt-app"), ["1cost in secret", "1cost in web"]);
  assert.deepStrictEqual(t.box.scrolled, ["unatt-apps"], "the new list is brought into view, before what the check found");
  assert.deepStrictEqual(texts(t.body, ".unatt-reads"), ["ce:GetTags, ec2:DescribeRegions", "ce:GetTags"]);
  assert.strictEqual(all(t.body, "pre")[0].textContent, "both {}\n");
  t.box.answer = () => on();
  await press(t, "Turn on");
  assert.deepStrictEqual(posts(t)[1][1], { digest: "d1", accept_unpinned: [] });
});

test("the same after a Turn on that is refused with a new list: the next press posts what is drawn", async () => {
  const t = await show(view({ apps: [web] }));
  t.box.answer = () => passed({ apps: [web] });
  await press(t, "Check");
  [...all(t.foot, "button")].find((b) => b.textContent === "Turn on").focus();
  t.box.answer = () => { throw refusal(409, { error: "The list changed.", code: "not_ready", report: passed({ digest: "d2", apps: [secret, web], file: "both {}\n" }) }); };
  await press(t, "Turn on");
  assert.deepStrictEqual(texts(t.body, ".unatt-app"), ["1cost in secret", "1cost in web"]);
  assert.strictEqual(all(t.body, "pre")[0].textContent, "both {}\n");
  // The refusal stands over the apps, is brought into view and has the keyboard: a second Enter does not take what was not read.
  const kids = t.body.children, at = kids.findIndex((n) => n.className.startsWith("dlg-err"));
  assert.deepStrictEqual([kids[at].textContent, kids[at + 1].className], ["The list changed.", "unatt-apps"]);
  assert.strictEqual(all(t.body, ".dlg-err").length, 1);
  assert.strictEqual(t.box.scrolled.pop(), kids[at].className);
  assert.strictEqual(t.dom.activeElement, kids[at]);
  assert.deepStrictEqual(all(t.body, "li").filter((li) => li.querySelector(".unatt-new")).map((li) => li.querySelector(".unatt-app").textContent), ["1cost in secret"]);
  // And one that does not say what it is about: there is nothing to press.
  t.box.answer = () => { throw refusal(409, { error: "The list changed.", code: "not_ready", report: passed({ digest: "d3", apps: undefined }) }); };
  await press(t, "Turn on");
  assert.deepStrictEqual(posts(t).pop()[1], { digest: "d2", accept_unpinned: [] });
  assert.deepStrictEqual(texts(t.foot, "button"), ["Turn off", "Check"]);
});

test("a setup that was turned off elsewhere takes what a check had found with it", async () => {
  const t = await show(view());
  t.box.answer = () => passed({ notes: ["An old note."], unpinned: [{ arn: "arn:aws:iam::123456789012:role/ci", why: "w", profiles: [] }] });
  await press(t, "Check");
  assert.strictEqual(all(t.body, "input").length, 1);
  t.box.answer = () => off();
  await t.run("unattReadInto(unattSt)");
  assert.deepStrictEqual([texts(t.body, ".unatt-note"), all(t.body, "input").length, texts(t.foot, "button")], [[], 0, ["Set up"]]);
  // Set up again elsewhere: what was found then is not back.
  t.box.answer = () => view();
  await t.run("unattReadInto(unattSt)");
  assert.deepStrictEqual([texts(t.body, ".unatt-note"), texts(t.foot, "button")], [[], ["Turn off", "Check"]]);
});

test("a read that began before a Turn off in the list does not bring the old line back", async () => {
  const t = page();
  t.box.answer = (m, p) => (p === "/api/unattended" ? { setups: [{ id: "ab12", connection: "sandbox", damaged: true, text: "It is damaged." }] } : broken());
  await t.run("unattLoadCreds")([{ name: "sandbox" }]);
  const waits = [];
  t.box.answer = (m, p) => (p === "/api/unattended/sandbox" ? new Promise((r) => waits.push(r)) : { setups: [] });
  t.run("unattRead")("sandbox"); // slow, from before the press
  const pressed = all(t.run("unattSetupsNode")(), "button")[0].onclick();
  await tick();
  waits[1](off()); // the read after the press
  await pressed;
  waits[0](broken());
  await tick();
  assert.strictEqual(t.run("unattViews").get("sandbox").phase, "off");
});

test("the outcome of a check is said once; the trust anchor and the accepted roles are drawn", async () => {
  const arn = "arn:aws:rolesanywhere:eu-west-1:123456789012:trust-anchor/x";
  const t = await show(on({ anchor_arn: arn, accepted_unpinned: ["arn:aws:iam::123456789012:role/ci"] }));
  assert.deepStrictEqual(texts(t.body, ".unatt-anchor"), ["The trust anchor in AWS: " + arn]);
  assert.deepStrictEqual([texts(t.body, ".unatt-accepted"), all(t.body, "input").length], [["Accepted: the role ci"], 0]);
  assert.strictEqual(t.els["unatt-said"].textContent, "");
  t.box.answer = () => failed("roles", "A role is missing.");
  const c = press(t, "Check");
  assert.strictEqual(t.els["unatt-said"].textContent, "");
  await c;
  assert.strictEqual(t.els["unatt-said"].textContent, "The check failed. A role is missing.");
});

test("a check that counts as the weekly look takes the late line away", async () => {
  const t = await show(on({ check_late: "The last time that worked was 1 Dec 2026." }));
  t.box.answer = (m) => (m === "POST" ? passed({ changed: false }) : on());
  await press(t, "Check");
  assert.deepStrictEqual(texts(t.body, ".unatt-warn"), []);
  assert.strictEqual(all(t.body, ".unatt-steps").length, 1);
});

test("either Turn off reads the other place again", async () => {
  const t = page();
  const list = { setups: [{ id: "ab12", connection: "sandbox", damaged: true, text: "It is damaged." }] };
  const all0 = (m, p) => (p === "/api/unattended" ? list : broken());
  t.box.answer = all0;
  await t.run("unattLoadCreds")([{ name: "sandbox" }]);
  // From the connection's line.
  t.box.answer = (m, p) => (p === "/api/unattended" ? { setups: [] } : off());
  await t.run("unattTurnOffAsk")("sandbox");
  await tick();
  assert.strictEqual(t.run("unattSetupsNode")(), null);
  // From the list.
  t.box.answer = all0;
  await t.run("unattLoadCreds")([{ name: "sandbox" }]);
  t.box.answer = (m, p) => (p === "/api/unattended/sandbox" ? off() : { setups: [] });
  await all(t.run("unattSetupsNode")(), "button")[0].onclick();
  await tick();
  assert.strictEqual(t.run("unattViews").get("sandbox").phase, "off");
  assert.strictEqual(t.run("unattRowNode")("sandbox").querySelector(".unatt-state").textContent, "Runs without you: off");
});

test("Credentials: a setup that is gone after its Turn off still says what went wrong, until Credentials is read again", async () => {
  const t = page();
  t.box.answer = () => ({ setups: [{ id: "ab12", damaged: true, text: "It is damaged." }] });
  await t.run("unattLoadCreds")([]);
  t.box.answer = (m) => { if (m === "POST") throw refusal(500, { error: "CuliBox found no key to delete here.", code: "failed" }); return { setups: [] }; };
  await all(t.run("unattSetupsNode")(), "button")[0].onclick();
  const node = t.run("unattSetupsNode")();
  assert.deepStrictEqual([texts(node, ".unatt-err"), texts(node, "button")], [["A damaged setup: CuliBox found no key to delete here."], []]);
  await t.run("unattLoadCreds")([]);
  assert.strictEqual(t.run("unattSetupsNode")(), null);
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
  t.box.answer = (m) => (m === "GET" && !old ? new Promise((r) => { old = r; }) : off());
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
  t.box.answer = (m, p) => (m === "POST" || p === "/api/unattended" ? { setups: [] } : on());
  await all(node, "button")[0].onclick();
  assert.strictEqual(t.box.asked.length, 1);
  assert.deepStrictEqual(posts(t), [["/api/unattended/setups/ab12/off", {}]]);
  assert.strictEqual(t.run("unattSetupsNode")(), null);
});

test("Credentials: a setup that could not be turned off says why and keeps its Turn off", async () => {
  const t = page();
  t.box.answer = (m, p) => (p === "/api/unattended" ? { setups: [{ id: "ab12", damaged: true, text: "Its file is damaged." }] } : off());
  await t.run("unattLoadCreds")([]);
  // Nor can the list be read again: what was on it stays.
  t.box.answer = (m) => { throw m === "POST" ? refusal(500, { error: "The key could not be deleted.", code: "failed" }) : new Error("Failed to fetch"); };
  await all(t.run("unattSetupsNode")(), "button")[0].onclick();
  const node = t.run("unattSetupsNode")();
  assert.deepStrictEqual(texts(node, ".unatt-err"), ["The setups for running without a sign-in could not be read: Failed to fetch", "The key could not be deleted."]);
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
  for (const want of ['id="unatt-title"', 'id="unatt-x"', 'id="unatt-body"', 'id="unatt-always"', '<p class="sr-only" id="unatt-said" role="status"></p>', 'id="unatt-foot"', 'data-close="unatt-modal"', 'class="dhd"', 'class="dbd pad"', 'class="dft"']) assert.ok(d.includes(want), want);
  assert.ok(html.indexOf('src="/unattended.js"') > html.indexOf('src="/unattmodel.js"') && html.indexOf('src="/unattmodel.js"') > 0);
  assert.deepStrictEqual(plain(Object.keys(U)).includes("unattDialog"), true);
});

// The app's card and the run page show how the setup stands: a press that changed it has them read again, also one that was refused.
test("a Set up, Turn on or Turn off has the app's card and the run page read again; a Check does not", async () => {
  const t = await show(on());
  let n = 0;
  t.box.pfappOwnChanged = () => { n++; };
  t.box.answer = () => passed();
  await press(t, "Check");
  assert.strictEqual(n, 0);
  t.box.answer = (m) => { if (m === "POST") throw refusal(500, { error: "x", code: "failed" }); return on(); };
  await press(t, "Turn off");
  await tick();
  assert.strictEqual(n, 1, "refused: how far it came is not known here");
  t.box.answer = () => off();
  await press(t, "Turn off");
  await tick();
  assert.strictEqual(n, 2);
});
