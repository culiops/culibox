"use strict";
// The Desk button, its notices and the one-click setting (#397, spec 3, 6.1-6.5, 8.2). desk.js holds the rules as pure functions
// (tested here directly) and the few DOM builders the page uses (run over the fake DOM). app.js's Welcome is cut out of its source
// and run with them, as empty-first.test.js does.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, EvNode } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const d = require("../static/desk.js");

const DESK = "/home/u/culibox";
const deskState = (over) => Object.assign({ path: DESK, state: "ours", reason: "", profile: "desk", one_click_profile: "desk", guides_version: "v1", needs_vm_restart: false }, over);
const deskProfile = () => ({ name: "desk", desk: true, editable: true, source: "builtin", runtime: "box", default_cwd: DESK, locked: ["default_cwd", "clone_of", "aws", "aws_connections", "github", "tokens", "secrets"] });
const notes = () => ({ name: "notes", editable: true, source: "runtime", runtime: "box", default_cwd: "/home/u/notes" });
const hostp = () => ({ name: "ops", editable: true, source: "runtime", runtime: "host", default_cwd: "/home/u/ops" });
const short = (p) => (p.startsWith("/home/u/") ? "~/" + p.slice(8) : p);
const BOX = { metaLoaded: true, boxRuntime: "runc", boxUnavailableReason: "", boxNextStep: "" };
const model = (over) => d.dkButtonModel(Object.assign({ desk: deskState(), profiles: [deskProfile(), notes(), hostp()], meta: BOX, short }, over));

// --- the button ----------------------------------------------------------------------------------------------------------------

test("the button is Desk by default, titled with its folder", () => {
  const m = model();
  assert.strictEqual(m.shown, true);
  assert.strictEqual(m.disabled, false);
  assert.strictEqual(m.label, "Desk");
  assert.strictEqual(m.title, "Start a session at Desk (~/culibox)");
  assert.strictEqual(m.isDesk, true);
});

test("a renamed Desk profile (desk-culibox) still reads Desk", () => {
  const p = Object.assign(deskProfile(), { name: "desk-culibox" });
  const m = model({ desk: deskState({ profile: "desk-culibox", one_click_profile: "desk-culibox" }), profiles: [p] });
  assert.strictEqual(m.label, "Desk");
});

test("another profile chosen for one click: its name, and the title names its folder and tier", () => {
  const m = model({ desk: deskState({ one_click_profile: "notes" }) });
  assert.strictEqual(m.label, "notes");
  assert.strictEqual(m.title, "Start a session with notes (~/notes, box)");
  assert.strictEqual(m.isDesk, false);
  const h = model({ desk: deskState({ one_click_profile: "ops" }) });
  assert.strictEqual(h.title, "Start a session with ops (~/ops, host)");
  const nf = model({ desk: deskState({ one_click_profile: "nofolder" }), profiles: [{ name: "nofolder", runtime: "box" }] });
  assert.strictEqual(nf.title, "Start a session with nofolder (no folder set, box)");
});

test("a one-click profile that no longer exists: its name, and the title says to choose one", () => {
  const m = model({ desk: deskState({ one_click_profile: "gone" }) });
  assert.strictEqual(m.label, "gone");
  assert.strictEqual(m.title, "One-click start gone no longer exists; choose one in Settings › Projects");
  assert.strictEqual(m.disabled, false, "the click still opens New session");
});

// UI simplify U11: the setting moved to Desk's page on the desktop; the button and the click's toast (oneclick.js) say the same words.
test("a one-click profile that no longer exists, on the desktop: the title points to Desk's page, in the plan's own words", () => {
  const { oneClickPlan } = require("../static/oneclick.js");
  const m = model({ desk: deskState({ one_click_profile: "gone" }), desktop: true });
  assert.strictEqual(m.title, "One-click start gone no longer exists; choose one on Desk's page in Settings › Projects");
  assert.strictEqual(m.title, oneClickPlan({ profile: null, profileName: "gone", desktop: true }).reason);
});

test("no Claude agent: Desk is shown disabled with the server's reason", () => {
  const reason = "Desk needs Claude Code configured (culibox init)";
  const m = model({ desk: deskState({ profile: "", one_click_profile: "", reason }) });
  assert.strictEqual(m.shown, true);
  assert.strictEqual(m.disabled, true);
  assert.strictEqual(m.label, "Desk");
  assert.strictEqual(m.title, reason);
});

test("no Desk on this server (or not known yet): no button", () => {
  assert.strictEqual(model({ desk: null }).shown, false);
});

test("no box layer: the title carries the box gate's reason and fix (spec 6.5)", () => {
  const m = model({ meta: { metaLoaded: true, boxRuntime: "", boxUnavailableReason: "Docker is not installed", boxNextStep: "Install Docker." } });
  assert.strictEqual(m.title, "Start a session at Desk (~/culibox)\nBoxes are unavailable on this machine: Docker is not installed. Install Docker.");
  assert.strictEqual(m.gated, true);
  // a Host profile is not gated by boxes
  assert.strictEqual(model({ desk: deskState({ one_click_profile: "ops" }), meta: { metaLoaded: true, boxRuntime: "" } }).gated, false);
});

test("Desk set to Host: the title says host, and no box layer does not grey it out", () => {
  const host = Object.assign(deskProfile(), { runtime: "host" });
  const m = model({ profiles: [host], meta: { metaLoaded: true, boxRuntime: "", boxUnavailableReason: "Docker is not installed" } });
  assert.strictEqual(m.title, "Start a session at Desk (~/culibox, host)");
  assert.strictEqual(m.gated, false);
});

test("palette and Welcome words follow the button", () => {
  assert.strictEqual(d.dkStartLabel(model()), "Start at Desk");
  assert.strictEqual(d.dkStartLabel(model({ desk: deskState({ one_click_profile: "notes" }) })), "Start notes");
});

// --- where a plan goes ---------------------------------------------------------------------------------------------------------

test("route: the plan's actions, a foreign Desk as its notice, a gone profile as its toast", () => {
  const prefill = { agent: "desk", cwd: DESK, runtime: "box", clone: false, options: {} };
  assert.strictEqual(d.dkRoute({ action: "spawn", prefill }, deskState(), true), "spawn");
  assert.strictEqual(d.dkRoute({ action: "create", prefill }, deskState({ state: "absent" }), true), "create");
  assert.strictEqual(d.dkRoute({ action: "repair", prefill }, deskState({ state: "invalid" }), true), "repair");
  assert.strictEqual(d.dkRoute({ action: "dialog", reason: "x", prefill }, deskState(), true), "dialog");
  assert.strictEqual(d.dkRoute({ action: "dialog", reason: "One-click start x no longer exists; choose one in Settings › Projects" }, deskState(), false), "gone");
  const foreign = deskState({ state: "foreign", reason: "~/culibox has files CuliBox did not make." });
  assert.strictEqual(d.dkRoute({ action: "refuse", reason: foreign.reason }, foreign, true), "foreign");
  // the box gate refuses first: its reason is a toast, never the not-ours notice
  assert.strictEqual(d.dkRoute({ action: "refuse", reason: "Boxes are unavailable" }, foreign, true), "refuse");
  assert.strictEqual(d.dkRoute({ action: "refuse", reason: foreign.reason }, foreign, false), "refuse");
});

test("route runs on oneClickPlan's real answers", () => {
  const { oneClickPlan } = require("../static/oneclick.js");
  const meta = { box_runtime: "runc" };
  const absent = deskState({ state: "absent" });
  const plan = oneClickPlan({ profile: deskProfile(), profileName: "desk", desk: absent, meta, boxReady: true });
  assert.strictEqual(d.dkRoute(plan, absent, true), "create");
  const foreign = deskState({ state: "foreign", reason: "Not CuliBox's folder." });
  assert.strictEqual(d.dkRoute(oneClickPlan({ profile: deskProfile(), desk: foreign, meta, boxReady: true }), foreign, true), "foreign");
  assert.strictEqual(d.dkRoute(oneClickPlan({ profile: null, profileName: "gone", desk: deskState({ one_click_profile: "gone" }), meta }), deskState(), false), "gone");
});

// --- spawn refusals ------------------------------------------------------------------------------------------------------------

test("spawn errors: desk_not_ready opens the notice, desk_guides is a toast, the dialog's refusals open the dialog", () => {
  const e = (status, code) => ({ status, code, message: "m" });
  assert.strictEqual(d.dkSpawnErrKind(e(409, "desk_not_ready")), "notice");
  assert.strictEqual(d.dkSpawnErrKind(e(500, "desk_guides")), "guides");
  for (const [s, c] of [[400, "needs_copy"], [400, "box_unavailable"], [423, "store_locked"], [400, "not_shared"], [503, "vm_restarting"], [400, "desk_guides_workspace"], [400, "bin_not_found"]])
    assert.strictEqual(d.dkSpawnErrKind(e(s, c)), "dialog", c);
  assert.strictEqual(d.dkSpawnErrKind(e(500, "")), "toast");
  assert.strictEqual(d.dkSpawnErrKind(null), "toast");
});

test("desk_guides_workspace is a refusal the New session dialog keeps on its line", () => {
  const sf = require("../static/spawnform.js");
  assert.strictEqual(sf.spawnRefusedNamesInput(400, "desk_guides_workspace"), true);
});

test("restart: desk_not_ready, desk_guides, desk_busy and desk_git are said with the server's message", () => {
  assert.strictEqual(d.dkRestartNamed(409, "desk_not_ready"), true);
  assert.strictEqual(d.dkRestartNamed(500, "desk_guides"), true);
  assert.strictEqual(d.dkRestartNamed(409, "desk_busy"), true);
  assert.strictEqual(d.dkRestartNamed(409, "desk_git"), true);
  assert.strictEqual(d.dkRestartNamed(500, "desk_busy"), false);
  assert.strictEqual(d.dkRestartNamed(409, ""), false);
});

// --- the notices ---------------------------------------------------------------------------------------------------------------

const CREATE = "Desk is a folder CuliBox makes for notes and its guides: ~/culibox. CuliBox will create it and start a boxed session there with no credentials.";

test("create notice: the spec 8.2 text, Create and start", () => {
  const n = d.dkNoticeModel("create", deskState({ state: "absent" }), { short });
  assert.strictEqual(n.text, CREATE);
  assert.strictEqual(n.primary, "Create and start");
  assert.strictEqual(n.pathField, false);
});

test("create notice adds the macOS sentence only when the VM must restart", () => {
  const n = d.dkNoticeModel("create", deskState({ state: "absent", needs_vm_restart: true }), { short });
  assert.strictEqual(n.text, CREATE + " This restarts the box VM.");
  assert.ok(!d.dkNoticeModel("create", deskState({ state: "absent" }), { short }).text.includes("VM"));
});

test("not-ours notice: the server's reason and a folder field", () => {
  const n = d.dkNoticeModel("foreign", deskState({ state: "foreign", reason: "~/culibox has files CuliBox did not make." }), { short });
  assert.ok(n.text.startsWith("~/culibox has files CuliBox did not make."));
  assert.strictEqual(n.pathField, true);
  assert.strictEqual(n.pathLabel, "Choose another folder for Desk");
  assert.strictEqual(n.primary, "Create and start");
});

test("repair notice: the reason and an explicit Repair", () => {
  const n = d.dkNoticeModel("repair", deskState({ state: "invalid", reason: "The marker is damaged." }), { short });
  assert.ok(n.text.startsWith("The marker is damaged."));
  assert.match(n.primary, /^Repair/);
  assert.strictEqual(n.pathField, false);
});

test("Desk set to Host: the notices promise New session for a host run, never a boxed session", () => {
  const c = d.dkNoticeModel("create", deskState({ state: "absent" }), { short, host: true });
  assert.strictEqual(c.text, "Desk is a folder CuliBox makes for notes and its guides: ~/culibox. CuliBox will create it, then open New session for a session on this machine, which is not contained. It has no credentials.");
  assert.strictEqual(c.primary, "Create and continue");
  const f = d.dkNoticeModel("foreign", deskState({ state: "foreign", reason: "Not ours." }), { short, host: true });
  assert.ok(!f.text.includes("boxed"), f.text);
  assert.ok(f.text.includes("open New session for a session on this machine"), f.text);
  assert.strictEqual(f.primary, "Create and continue");
  const r = d.dkNoticeModel("repair", deskState({ state: "invalid", reason: "Damaged." }), { short, host: true });
  assert.ok(r.text.endsWith("then opens New session."), r.text);
  assert.strictEqual(r.primary, "Repair and continue");
  // box Desk is as before
  assert.strictEqual(d.dkNoticeModel("create", deskState({ state: "absent" }), { short, host: false }).text, CREATE);
});

test("which notice a desk_not_ready answers with", () => {
  assert.strictEqual(d.dkNoticeKind(deskState({ state: "absent" })), "create");
  assert.strictEqual(d.dkNoticeKind(deskState({ state: "foreign" })), "foreign");
  assert.strictEqual(d.dkNoticeKind(deskState({ state: "invalid" })), "repair");
  assert.strictEqual(d.dkNoticeKind(deskState()), "");
});

// --- the one-click setting -----------------------------------------------------------------------------------------------------

test("the setting lists every profile, Desk first, on the effective value", () => {
  const m = d.dkOneClickModel({ desk: deskState({ one_click_profile: "notes" }), profiles: [notes(), deskProfile(), hostp()] });
  assert.deepStrictEqual(m.options.map((o) => o.value), ["desk", "notes", "ops"]);
  assert.strictEqual(m.options[0].label, "desk (Desk)");
  assert.strictEqual(m.value, "notes");
  assert.strictEqual(m.gap, "");
});

test("a deleted one-click profile shows the gap", () => {
  const m = d.dkOneClickModel({ desk: deskState({ one_click_profile: "gone" }), profiles: [deskProfile(), notes()] });
  assert.strictEqual(m.value, "gone");
  assert.deepStrictEqual(m.options[m.options.length - 1], { value: "gone", label: "gone (deleted)", disabled: true });
  assert.strictEqual(m.gap, "One-click start gone no longer exists; choose one in Settings › Projects");
});

test("choosing Desk's own profile stores empty", () => {
  assert.deepStrictEqual(d.dkOneClickBody("desk", deskState()), { profile: "" });
  assert.deepStrictEqual(d.dkOneClickBody("notes", deskState()), { profile: "notes" });
});

function fakeDoc() {
  const document = { createElement: (t) => new EvNode(t, document), createElementNS: (ns, t) => new EvNode(t, document) };
  return document;
}
const all = (n, out = []) => { out.push(n); for (const c of n.children) if (c instanceof Node) all(c, out); return out; };

test("the setting's row: a labelled select of every profile that PUTs on change", async () => {
  const document = fakeDoc();
  const calls = [];
  const row = d.dkOneClickRow(document, d.dkOneClickModel({ desk: deskState(), profiles: [deskProfile(), notes()] }), (body) => { calls.push(body); return Promise.resolve(); });
  const sel = all(row).find((n) => n.tag === "select");
  assert.ok(sel, "a select");
  assert.ok(row.textContent.includes("One-click starts"));
  const opts = all(sel).filter((n) => n.tag === "option");
  assert.deepStrictEqual(opts.map((o) => o.value), ["desk", "notes"]);
  assert.strictEqual(sel.value, "desk");
  sel.value = "notes";
  sel.dispatchEvent({ type: "change" });
  await Promise.resolve();
  assert.deepStrictEqual(calls, [{ profile: "notes" }]);
  sel.value = "desk";
  sel.dispatchEvent({ type: "change" });
  await Promise.resolve();
  assert.deepStrictEqual(calls[1], { profile: "" });
});

test("PUT /api/desk/one-click is how the row saves", async () => {
  const sent = [];
  const api = (url, opts) => { sent.push({ url, method: opts.method, body: JSON.parse(opts.body) }); return Promise.resolve(deskState({ one_click_profile: "notes" })); };
  const got = await d.dkPutOneClick(api, { profile: "notes" });
  assert.deepStrictEqual(sent, [{ url: "/api/desk/one-click", method: "PUT", body: { profile: "notes" } }]);
  assert.strictEqual(got.one_click_profile, "notes");
});

// --- locked fields -------------------------------------------------------------------------------------------------------------

test("lock model: Desk's locked fields and the sentence; nothing for another profile", () => {
  const m = d.dkLockModel(deskProfile());
  assert.strictEqual(m.note, "Desk's folder and credentials are fixed; the other changes are kept.");
  for (const f of ["default_cwd", "clone_of", "aws", "aws_connections", "github", "tokens", "secrets"]) assert.ok(m.locked.has(f), f);
  // The tier is the user's: Desk runs boxed by default and may run on the host.
  for (const f of ["runtime", "box_only"]) assert.ok(!m.locked.has(f), f);
  assert.strictEqual(d.dkLockModel(notes()), null);
  assert.strictEqual(d.dkBlockLocked(deskProfile(), "runs"), false);
  assert.strictEqual(d.dkBlockLocked(deskProfile(), "workspace"), true);
  assert.strictEqual(d.dkBlockLocked(deskProfile(), "cloud"), true);
  for (const b of ["agent", "reachable", "network", "advanced"]) assert.strictEqual(d.dkBlockLocked(deskProfile(), b), false, b);
});

test("the profile page: Desk is editable except its locked blocks, which are read-only with the sentence", () => {
  const { pfvReadView } = require("../static/profileview.js");
  const rv = pfvReadView({ view: Object.assign(deskProfile(), { claude: true }), doc: { name: "desk", bin: "claude", runtime: "box", default_cwd: DESK }, boxRuntime: "runc" });
  assert.strictEqual(rv.header.readOnly, false);
  assert.strictEqual(rv.header.desk, true);
  assert.strictEqual(rv.note, "Desk's folder and credentials are fixed; the other changes are kept.");
  // The project page's four blocks (#414 spec §8) each hold something Desk lets the user change: the tier (Folder; its folder field is
  // read-only), folders and websites (Access; its cloud part is not drawn), the login, More settings.
  const by = Object.fromEntries(rv.blocks.map((b) => [b.id, b]));
  // And what the Desk button starts (UI simplify U11), which has a control of its own and no Edit.
  assert.deepStrictEqual(rv.blocks.map((b) => [b.id, b.edit]), [["folder", true], ["deskbtn", false], ["access", true], ["login", true], ["more", true]]);
  assert.strictEqual(by.deskbtn.label, "Desk button");
  assert.strictEqual(by.access.add, "+ Add access", "folders and websites stay the user's to add");
  // The sections the fixed fields are in are read-only, as they were.
  const { pfvDetailView } = require("../static/profileview.js");
  const parts = Object.fromEntries(pfvDetailView({ view: deskProfile(), doc: { name: "desk", bin: "claude", runtime: "box", default_cwd: DESK }, boxRuntime: "runc" }).blocks.map((b) => [b.id, b]));
  assert.strictEqual(parts.workspace.edit, false);
  assert.strictEqual(parts.cloud.edit, false);
  assert.strictEqual(parts.cloud.add, "");
  assert.strictEqual(parts.agent.edit, true);
  assert.strictEqual(parts.reachable.edit, true);
  assert.strictEqual(parts.advanced.edit, true);
  // Every other project has no such row.
  assert.ok(!pfvReadView({ view: notes(), doc: { name: "notes" }, boxRuntime: "runc" }).blocks.some((b) => b.id === "deskbtn"));
  // a built-in that is not Desk (the quick shell) stays read-only
  const sh = pfvReadView({ view: { name: "bash", editable: false, source: "builtin", runtime: "box" }, doc: { name: "bash", bin: "/bin/bash" }, boxRuntime: "runc" });
  assert.strictEqual(sh.header.readOnly, true);
});

test("the phone form: Desk's locked controls render disabled, the others stay live", () => {
  const document = fakeDoc();
  const mk = (tag, id) => { const n = new EvNode(tag, document); if (id) n.id = id; return n; };
  const els = {};
  for (const id of d.dkPhoneLockIds(deskProfile())) {
    const box = mk("div", id);
    box.append(mk("input"), mk("button"), mk("select"));
    els[id] = box;
  }
  const env = mk("div", "pf-env-rows");
  const secretRow = mk("div");
  secretRow.className = "kvrow ref";
  secretRow.append(mk("input"), mk("button"));
  const litRow = mk("div");
  litRow.className = "kvrow";
  litRow.append(mk("input"), mk("input"));
  env.append(secretRow, litRow);
  els["pf-env-rows"] = env;
  els["pf-secret-add"] = mk("button", "pf-secret-add");
  const model = mk("div", "pf-bin-col");
  model.append(mk("input"));
  els["pf-bin-col"] = model;
  d.dkPhoneLock((id) => els[id] || null, deskProfile());
  for (const id of d.dkPhoneLockIds(deskProfile())) for (const n of all(els[id]).slice(1)) assert.strictEqual(n.disabled, true, id + " " + n.tag);
  assert.strictEqual(els["pf-secret-add"].disabled, true);
  for (const n of all(secretRow).slice(1)) assert.strictEqual(n.disabled, true);
  for (const n of all(litRow).slice(1)) assert.strictEqual(n.disabled, false);
  assert.strictEqual(all(model)[1].disabled, false);
  assert.ok(!d.dkPhoneLockIds(deskProfile()).includes("pf-runtime-col"), "the tier is the user's");
  assert.ok(d.dkPhoneLockIds(deskProfile()).includes("pf-cwd-col"));
  assert.deepStrictEqual(d.dkPhoneLockIds(notes()), []);
});

test("the row shows a deleted one-click profile as a disabled option", () => {
  const document = fakeDoc();
  const row = d.dkOneClickRow(document, d.dkOneClickModel({ desk: deskState({ one_click_profile: "gone" }), profiles: [deskProfile()] }), () => Promise.resolve());
  const opts = all(row).filter((n) => n.tag === "option");
  assert.deepStrictEqual(opts.map((o) => [o.value, o.disabled]), [["desk", false], ["gone", true]]);
  assert.strictEqual(all(row).find((n) => n.className === "desk-oneclick-gap").hidden, false);
});

test("on Desk's page the setting has no second label: the select is named, the choices are the same, a deleted project asks for another", () => {
  const document = fakeDoc();
  const m = d.dkOneClickModel({ desk: deskState({ one_click_profile: "gone" }), profiles: [notes(), deskProfile()], here: true });
  assert.strictEqual(m.gap, "One-click start gone no longer exists; choose another");
  const row = d.dkOneClickRow(document, m, () => Promise.resolve(), true);
  assert.ok(!row.textContent.includes("One-click starts"), "the row's own label says Desk button");
  const sel = all(row).find((n) => n.tag === "select");
  assert.strictEqual(sel.getAttribute("aria-label"), "What the Desk button starts");
  assert.deepStrictEqual(all(row).filter((n) => n.tag === "option").map((o) => [o.textContent, o.disabled]), [["desk (Desk)", false], ["notes", false], ["gone (deleted)", true]]);
  const gap = all(row).find((n) => n.className === "desk-oneclick-gap");
  assert.deepStrictEqual([gap.hidden, gap.textContent], [false, m.gap]);
});

test("Reset with nothing stored is information, any other refusal an error", () => {
  assert.deepStrictEqual(d.dkResetOutcome({ status: 409, code: "desk_builtin", message: "x" }), { info: true, text: "Desk has no changes to reset." });
  assert.deepStrictEqual(d.dkResetOutcome({ status: 409, code: "profile_changed", message: "changed elsewhere" }), { info: false, text: "Reset failed: changed elsewhere" });
});

// --- deskClick and the notice, with the page stubbed -----------------------------------------------------------------------------
// desk.js's page part runs in a vm context whose globals are stubs that record what was asked: the plan's input, the spawn, the
// dialog. oneClickPlan is a stub too, so each test says what the plan answers.
// onPost(deskNow) may change the create/repair answer (a vm_apply) or act during it; onApply(n) answers the n-th poll of the VM apply.
function clickPage({ desk, oneClick = "desk", plan, apiFail, onPost, onApply, profiles } = {}) {
  const log = { plans: [], spawns: [], dialogs: [], toasts: [], posts: [], notices: [], applyPolls: 0, errors: [] };
  let deskNow = Object.assign(deskState({ one_click_profile: oneClick }), desk);
  const el = () => ({ textContent: "", value: "", hidden: false, disabled: false, focus() {}, open: false, showModal() { this.open = true; } });
  const els = {};
  const document = { getElementById: (id) => (els[id] = els[id] || el()) };
  const ctx = vm.createContext({
    console, document, globalThis: undefined,
    profiles: profiles || [deskProfile(), Object.assign(notes(), { name: "aws-ops", aws_connections: ["prod"] })],
    metaLoaded: true, boxRuntime: "runc", boxUnavailableReason: "", boxDaemonReason: "", boxNextStep: "", storeState: null,
    api: async (url, opts) => {
      if (opts && opts.method === "POST") {
        log.posts.push(url);
        deskNow = Object.assign({}, deskNow, { state: "ours" });
        return onPost ? onPost(deskNow) : deskNow;
      }
      if (url === "/api/vm-folders/apply" && onApply) return onApply(++log.applyPolls);
      if (url === "/api/desk") {
        if (apiFail) { const e = new Error("bad gateway"); e.status = 502; throw e; }
        return deskNow;
      }
      if (url.startsWith("/api/workspace/check")) return { root: "/home/u", git_repo: "" };
      throw new Error("unexpected " + url);
    },
    loadProfiles: async () => true, refreshBoxMeta: async () => {},
    oneClickPlan: (input) => { log.plans.push(input); return plan(input); },
    spawnPayload: (f) => ({ agent: f.agent, cwd: f.cwd }),
    spawnSession: async (req) => { log.spawns.push(req); return { id: "s1" }; },
    openSpawnDialog: async (agent, prefill) => { log.dialogs.push(agent || ""); },
    showToast: (t, o) => log.toasts.push([t, !!(o && o.error)]),
    spawnStoreLocked: () => false, setDialogError: (id, t) => { if (t) log.errors.push(t); }, closeDialog: (id) => { els[id].open = false; },
    setTimeout: (fn) => setTimeout(fn, 0),
    toastFailText: () => ({ text: "", detail: "" }),
  });
  ctx.globalThis = ctx;
  new vm.Script(read("desk.js"), { filename: "desk.js" }).runInContext(ctx);
  // the notice the first click opened, as dkOpenNotice records it (and shows: the dialog is open)
  ctx.setNotice = (kind) => {
    vm.runInContext("dkNotice = { kind: " + JSON.stringify(kind) + " }", ctx);
    document.getElementById("desk-modal").open = true;
  };
  ctx.setOneClick = (name) => { deskNow = Object.assign({}, deskNow, { one_click_profile: name }); };
  return { ctx, log, els };
}
const prefillOf = (input) => ({ agent: input.profile ? input.profile.name : "", cwd: DESK, runtime: "box", clone: false, options: {} });

test("deskClick spawns only on a spawn plan", async () => {
  for (const [action, spawned, dialogs] of [["spawn", 1, 0], ["dialog", 0, 1], ["refuse", 0, 0]]) {
    const { ctx, log } = clickPage({ plan: (i) => ({ action, reason: "why", prefill: prefillOf(i) }) });
    await ctx.deskClick();
    assert.strictEqual(log.spawns.length, spawned, action);
    assert.strictEqual(log.dialogs.length, dialogs, action);
    assert.strictEqual(log.plans[0].profileName, "desk", action);
  }
  const { ctx, log } = clickPage({ plan: (i) => ({ action: "create", prefill: prefillOf(i) }) });
  await ctx.deskClick();
  assert.strictEqual(log.spawns.length, 0, "create opens the notice, it does not spawn");
});

test("the Desk button set to a Host project that holds a token opens New session, with the real plan: nothing starts on one click", async () => {
  const ops = Object.assign(notes(), { name: "ops", runtime: "host", runtime_asked: "host", tokens: ["grafana-prod"] });
  const { ctx, log } = clickPage({ oneClick: "ops", profiles: [deskProfile(), ops], plan: require("../static/oneclick.js").oneClickPlan });
  await ctx.deskClick();
  assert.deepStrictEqual(log.dialogs, ["ops"]);
  assert.strictEqual(log.spawns.length, 0);
});

test("the page asks for the desktop's words on the desktop and the phone's on the phone: the button and the click", async () => {
  for (const [desktop, where] of [[true, "on Desk's page in Settings › Projects"], [false, "in Settings › Projects"]]) {
    const { ctx, log } = clickPage({ oneClick: "gone", plan: () => ({ action: "refuse", reason: "r" }) });
    ctx.drawerDesktop = () => desktop;
    await ctx.deskClick();
    assert.strictEqual(ctx.dkModelNow().title, "One-click start gone no longer exists; choose one " + where);
    assert.deepStrictEqual(log.plans.map((p) => [p.profileName, p.desktop]), [["gone", desktop]]);
    // The recorded input, given to the real plan, is the toast.
    assert.strictEqual(require("../static/oneclick.js").oneClickPlan(log.plans[0]).reason, ctx.dkModelNow().title);
  }
});

test("after Create and start, the plan is Desk's even when one click names another profile", async () => {
  // The New session dialog's desk_not_ready opened the notice while one click is set to aws-ops (a profile with credentials).
  const { ctx, log } = clickPage({ oneClick: "aws-ops", desk: { state: "absent" }, plan: (i) => ({ action: "spawn", prefill: prefillOf(i) }) });
  for (const kind of ["create", "repair"]) {
    log.plans.length = 0;
    log.spawns.length = 0;
    ctx.setNotice(kind);
    await ctx.dkNoticeGo();
    assert.deepStrictEqual(log.plans.map((p) => p.profileName), ["desk"], kind);
    assert.strictEqual(log.plans[0].profile.name, "desk", kind);
    assert.deepStrictEqual(log.spawns.map((r) => r.agent), ["desk"], kind);
  }
  // the not-ours path ("choose another folder") too
  log.plans.length = 0;
  ctx.setNotice("foreign");
  ctx.document.getElementById("desk-path").value = "/home/u/other";
  await ctx.dkNoticeGo();
  assert.deepStrictEqual(log.posts.slice(-1), ["/api/desk/create"]);
  assert.deepStrictEqual(log.plans.map((p) => p.profileName), ["desk"]);
  // a plain click still plans the one-click profile
  log.plans.length = 0;
  await ctx.deskClick();
  assert.deepStrictEqual(log.plans.map((p) => p.profileName), ["aws-ops"]);
});

test("Cancel or Esc during the VM restart wait: Desk stays made, no session starts", async () => {
  const running = { id: "j1", state: "running" };
  const vmPost = (now) => Object.assign({}, now, { vm_apply: running });
  // Closed while the restart runs: the wait stops and nothing is planned or started.
  {
    const page = clickPage({ desk: { state: "absent" }, plan: (i) => ({ action: "spawn", prefill: prefillOf(i) }), onPost: vmPost,
      onApply: (n) => { if (n === 1) page.els["desk-modal"].open = false; return n < 3 ? running : { id: "j1", state: "done" }; } });
    page.ctx.setNotice("create");
    await page.ctx.dkNoticeGo();
    assert.deepStrictEqual(page.log.posts, ["/api/desk/create"]);
    assert.strictEqual(page.log.plans.length, 0, "no plan after a cancel");
    assert.strictEqual(page.log.spawns.length, 0, "no session after a cancel");
    assert.strictEqual(page.log.applyPolls, 1, "the wait stops once the notice is closed");
    assert.deepStrictEqual(page.log.errors, [], "nothing is said in a closed notice");
  }
  // Closed while the create itself runs (no VM restart): no start either.
  {
    const page = clickPage({ desk: { state: "absent" }, plan: (i) => ({ action: "spawn", prefill: prefillOf(i) }),
      onPost: (now) => { page.els["desk-modal"].open = false; return now; } });
    page.ctx.setNotice("create");
    await page.ctx.dkNoticeGo();
    assert.strictEqual(page.log.spawns.length, 0);
  }
  // Left open, the restart finishes and the session starts at Desk.
  {
    const page = clickPage({ desk: { state: "absent" }, plan: (i) => ({ action: "spawn", prefill: prefillOf(i) }), onPost: vmPost,
      onApply: (n) => (n < 2 ? running : { id: "j1", state: "done" }) });
    page.ctx.setNotice("create");
    await page.ctx.dkNoticeGo();
    assert.deepStrictEqual(page.log.spawns.map((r) => r.agent), ["desk"]);
    assert.strictEqual(page.els["desk-modal"].open, false, "the notice closes before the start");
  }
});

test("a click whose GET /api/desk fails says so and plans nothing", async () => {
  const { ctx, log } = clickPage({ apiFail: true, plan: () => ({ action: "spawn" }) });
  await ctx.deskClick();
  assert.strictEqual(log.plans.length, 0);
  assert.deepStrictEqual(log.toasts, [["Could not read Desk: bad gateway. Try again.", true]]);
});

test("Desk's profile offers Reset, not Delete", () => {
  assert.deepStrictEqual(d.dkProfileRemove(deskProfile()), { label: "Reset to default…", reset: true });
  assert.deepStrictEqual(d.dkProfileRemove(notes()), { label: "Delete…", reset: false });
});

// --- Welcome -------------------------------------------------------------------------------------------------------------------

function fnSource(src, name) {
  const m = new RegExp("(?:async )?function " + name + "\\s*\\(").exec(src);
  assert.ok(m, name + " not found");
  const open = src.indexOf("{", src.indexOf(")", m.index));
  let depth = 0;
  for (let i = open; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}" && --depth === 0) return src.slice(m.index, i + 1);
  }
  throw new Error("unbalanced braces in " + name);
}

function welcome(dk) {
  const APP = read("app.js");
  const document = { createElement: (t) => new Node(t, document), createElementNS: (ns, t) => new Node(t, document) };
  const opened = [];
  const ctx = vm.createContext({
    document, console, boxRuntime: "runc", boxUnavailableReason: "", boxDaemonReason: "", metaLoaded: true, boxNextStep: "", boxInstallUrl: "",
    drawerDesktop: () => true,
    openSpawnDialog: () => opened.push("spawn"), openSettings: (t) => opened.push("settings:" + t), deskClick: () => opened.push("desk"),
    storeFocusField: () => {}, boxLoginMount: () => Promise.resolve(), firstStartProfile: () => ({ name: "claude", runtime: "box" }),
    profiles: [], localStorage: { getItem: () => null }, refreshEmptyState: () => {},
    dkWelcome: () => dk,
  });
  new vm.Script(require("./iconpage.js").ICON_SRC.replace(/^const /gm, "var "), { filename: "icons" }).runInContext(ctx);
  new vm.Script(read("docslinks.js"), { filename: "docslinks" }).runInContext(ctx);
  const s = require("../static/deskshell.js");
  ctx.emptyFirstStartLine = s.emptyFirstStartLine;
  ctx.emptyFirstTokenLine = s.emptyFirstTokenLine;
  ctx.emptyFirstDocker = s.emptyFirstDocker;
  vm.runInContext("var welcomeTokenOpen = false, welcomeNode = null, welcomeForm = null, welcomeFormMounting = false;\n" + ["emptyEl", "emptyLink", "emptyHero", "welcomeHeld", "emptyFirstEl"].map((n) => fnSource(APP, n)).join("\n"), ctx);
  return { root: ctx.emptyFirstEl({ startTier: "box", token: "" }), opened };
}
const byClass = (root, cls) => all(root).filter((n) => n.className.split(/\s+/).includes(cls));

test("Welcome step 1: Start at Desk is the primary, New session the secondary", () => {
  const { root, opened } = welcome({ label: "Start at Desk", title: "Start a session at Desk (~/culibox)", disabled: false, guides: "~/culibox/guides" });
  const step1 = byClass(root, "empst-step")[0];
  const btns = all(step1).filter((n) => n.tag === "button");
  assert.deepStrictEqual(btns.map((b) => b.textContent), ["Start at Desk", "New session"]);
  assert.ok(btns[0].className.split(/\s+/).includes("pbtn"));
  assert.ok(!btns[1].className.split(/\s+/).includes("pbtn"));
  btns[0].onclick();
  btns[1].onclick();
  assert.deepStrictEqual(opened, ["desk", "spawn"]);
  assert.strictEqual(byClass(root, "empst-guides")[0].textContent, "Guides on this machine: ~/culibox/guides");
});

test("Welcome without Desk keeps New session as its one button", () => {
  const { root } = welcome(null);
  const step1 = byClass(root, "empst-step")[0];
  assert.deepStrictEqual(all(step1).filter((n) => n.tag === "button").map((b) => b.textContent), ["New session"]);
  assert.strictEqual(byClass(root, "empst-guides").length, 0);
});

test("Welcome model: the guides line only for a Desk that is CuliBox's", () => {
  const w = d.dkWelcomeModel(model(), deskState(), short);
  assert.deepStrictEqual(w, { label: "Start at Desk", title: "Start a session at Desk (~/culibox)", disabled: false, guides: "~/culibox/guides" });
  assert.strictEqual(d.dkWelcomeModel(model(), deskState({ state: "absent" }), short).guides, "");
  assert.strictEqual(d.dkWelcomeModel(model({ desk: null }), null, short), null);
});

// --- the page wiring -----------------------------------------------------------------------------------------------------------

test("index.html: the Desk buttons, the notice dialog, desk.js after oneclick.js and before app.js", () => {
  const html = read("index.html");
  assert.match(html, /<div class="xnewrow">\s*<button id="side-new"[^>]*>[\s\S]*?<\/button>\s*<button id="side-desk"/);
  assert.match(html, /<button id="spawn-go-mobile"[^>]*>[^<]*<\/button>\s*<button id="desk-go-mobile"/);
  assert.match(html, /<dialog id="desk-modal"/);
  const order = [...html.matchAll(/<script src="\/([^"]+\.js)"/g)].map((m) => m[1]);
  assert.ok(order.indexOf("desk.js") > order.indexOf("oneclick.js"));
  assert.ok(order.indexOf("desk.js") < order.indexOf("app.js"));
});

test("app.js: the comment states the one-click rule and the restart toasts start_notice", () => {
  const APP = read("app.js");
  assert.ok(!APP.includes("Spawning always goes through the form."), "the old rule is gone");
  assert.match(APP, /one click spawns directly only when oneClickPlan says "spawn" \(#397\)/i);
  const restart = fnSource(APP, "restartSessionRun");
  assert.match(restart, /start_notice/);
  assert.match(restart, /dkRestartNamed/);
});

test("palette: Start at Desk runs deskClick", () => {
  const p = require("../static/palette.js");
  const ran = [];
  const cmds = p.paletteDeskCommand({ shown: true, disabled: false, label: "Desk" }, () => ran.push("desk"));
  assert.deepStrictEqual(cmds.map((c) => c.label), ["Start at Desk"]);
  cmds[0].run();
  assert.deepStrictEqual(ran, ["desk"]);
  assert.deepStrictEqual(p.paletteDeskCommand({ shown: false }, () => {}), []);
  assert.deepStrictEqual(p.paletteDeskCommand({ shown: true, disabled: true, label: "Desk" }, () => {}), []);
});

test("rail: a Desk item after the new item", () => {
  const { railItems } = require("../static/steerrail.js");
  const items = railItems([], { focusedId: "", mac: false, desk: { shown: true, disabled: false, label: "Desk", title: "Start a session at Desk (~/culibox)" } });
  const i = items.findIndex((x) => x.kind === "new");
  assert.strictEqual(items[i + 1].kind, "desk");
  assert.strictEqual(items[i + 1].label, "Start a session at Desk (~/culibox)");
  assert.ok(!railItems([], { focusedId: "", mac: false }).some((x) => x.kind === "desk"));
});

// Browser reality: classic scripts, no require. desk.js reads oneclick.js and app-level names by bare name; it must load and run
// in a context with neither require nor module.
test("in a browser-like context desk.js loads after oneclick.js and its rules run", () => {
  const html = read("index.html");
  const order = [...html.matchAll(/<script src="\/([^"]+\.js)"/g)].map((m) => m[1]);
  const files = ["fsops.js", "tier.js", "spawnform.js", "profileview.js", "spawnpreview.js", "wspicker.js", "oneclick.js", "desk.js"];
  const ctx = vm.createContext({ repliesEnabled: true });
  assert.strictEqual(vm.runInContext("typeof require + typeof module", ctx), "undefinedundefined");
  for (const f of files.sort((a, b) => order.indexOf(a) - order.indexOf(b))) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  const out = vm.runInContext("JSON.stringify([dkButtonModel(" + JSON.stringify({ desk: deskState(), profiles: [deskProfile()], meta: BOX }) + ").label, dkSpawnErrKind({status: 400, code: 'desk_guides_workspace'}), dkLockModel(" + JSON.stringify(deskProfile()) + ").note])", ctx);
  assert.deepStrictEqual(JSON.parse(out), ["Desk", "dialog", "Desk's folder and credentials are fixed; the other changes are kept."]);
});

// --- the Desk profile's name (spec 6.1) --------------------------------------------------------------------------------------------

const memStore = () => {
  const m = new Map();
  return { getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => m.set(k, String(v)), m };
};

test("a Desk profile not called desk is said once per name", () => {
  const st = memStore();
  const want = "You already had a project named desk, so CuliBox's Desk project is called desk-culibox.";
  assert.strictEqual(d.dkNameNotice(deskState({ profile: "desk-culibox" }), st), want);
  assert.strictEqual(d.dkNameNotice(deskState({ profile: "desk-culibox" }), st), "", "said once");
  assert.strictEqual(d.dkNameNotice(deskState({ profile: "desk-culibox-2" }), st),
    "You already had a project named desk, so CuliBox's Desk project is called desk-culibox-2.", "a new name is said again");
  for (const name of ["desk", "", undefined]) assert.strictEqual(d.dkNameNotice(deskState({ profile: name }), memStore()), "", String(name));
  assert.strictEqual(d.dkNameNotice(null, memStore()), "");
  assert.strictEqual(d.dkNameNotice(deskState({ profile: "desk-culibox" }), null), "", "no store: nothing");
  const broken = { getItem: () => { throw new Error("denied"); }, setItem: () => {} };
  assert.strictEqual(d.dkNameNotice(deskState({ profile: "desk-culibox" }), broken), "", "a store that throws: nothing");
});

test("the page toasts the name notice once, after a read of /api/desk", async () => {
  const { ctx, log } = clickPage({ desk: { profile: "desk-culibox", one_click_profile: "" }, plan: () => ({ action: "refuse", reason: "r" }) });
  ctx.localStorage = memStore();
  await ctx.dkRefresh();
  await ctx.dkRefresh();
  const said = log.toasts.filter(([t]) => t.startsWith("You already had a project named desk"));
  assert.deepStrictEqual(said, [["You already had a project named desk, so CuliBox's Desk project is called desk-culibox.", false]]);
});
