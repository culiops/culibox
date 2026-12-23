"use strict";
// What a New session Start sends when it runs another project than the one picked (#414 final wave): R29 (the planned project's own
// account and option values, F1), R30 (the own-login list the Host lines showed, F3) and the busy Start button while the plan is
// prepared (F5). The real submit handler of app.js runs with the real spawnform.js, profileform.js, accounts.js, spawnpreview.js,
// tierpick.js, copydialog.js and spawnpanel.js beside it, and app.js's own form functions (renderOptions, getOptions,
// applySpawnCarry, paintSpawnAccount, spawnNeedsCopy, spawnAdoptProfile, spawnSession, ...), over the shared fake DOM and a stubbed api.
// The start line is painted by tierStartLine from the workspace check, as the dialog paints it.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const { ICON_SRC } = require("./iconpage.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const APP = read("app.js");

// fnSource: a top-level function of src by name, or "" when src has none (a name a later change adds).
function fnSource(src, name) {
  const m = new RegExp("^(?:async )?function " + name + "\\s*\\(", "m").exec(src);
  if (!m) return "";
  const open = src.indexOf("{", src.indexOf(")", m.index));
  let depth = 0;
  for (let i = open; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}" && --depth === 0) return src.slice(m.index, i + 1);
  }
  throw new Error("unbalanced braces in " + name);
}
function submitHandlerSrc() {
  const at = APP.indexOf('$("spawn").addEventListener("submit", async (ev) => {');
  assert.ok(at >= 0, "the submit handler");
  const open = APP.indexOf("{", APP.indexOf("=>", at));
  let depth = 0;
  for (let i = open; i < APP.length; i++) {
    if (APP[i] === "{") depth++;
    else if (APP[i] === "}" && --depth === 0) return "async (ev) => " + APP.slice(open, i + 1);
  }
  throw new Error("unbalanced braces in the submit handler");
}
const appConst = (name) => {
  const m = new RegExp("^const " + name + " = .*;$", "m").exec(APP);
  assert.ok(m, name);
  return m[0];
};

const MODE = (v) => ({ key: "permission_mode", label: "Permission mode", type: "enum", choices: ["manual", "acceptEdits", "plan", "bypassPermissions"], value: v });
const EFFORT = (v) => ({ key: "effort", label: "Effort", type: "enum", choices: ["low", "medium", "high"], value: v });
// The Template: no folder, no account pin (the select then holds the explicit "default"), Bypass and high effort as its defaults.
const TPL = { name: "claude", source: "builtin", editable: false, bin: "claude", claude: true, accepts_prompt: true, options: [EFFORT("high"), MODE("bypassPermissions")] };
const REPO = "/home/u/code/culilab-assets";
const COPY = "/home/u/box-clones/culilab-assets";
// The repo's one project: pinned to the token account claude-box, a stricter mode and low effort.
const ASSETS = { name: "culilab-assets", editable: true, bin: "claude", claude: true, accepts_prompt: true, clone_of: REPO, default_cwd: COPY, runtime: "box",
  account: "claude-box", options: [EFFORT("low"), MODE("acceptEdits")] };
// The default account's tick is on (an existing install): since Library slice 2 Part B it follows its tick like any account (R19).
const ACCOUNTS = [{ name: "default", default: true, login_state: "logged_in", inherit_personal: true }, { name: "claude-box", provider: "claude", login_state: "token", token_secret: "ACCT_CLAUDE_BOX_TOKEN" }];
const CHOICES = "agent-box:spawnChoices";

// startPage(o): the New session dialog, open on o.profiles[0] (the Template by default), its folder o.cwd, its card o.card ("clone",
// "host"; the phone reads its seg instead), with the workspace check of o.cwd. The api answers what the test needs: the estimate
// (o.estimate, a function that may hold), the source read, the create, the session POST (o.startFails throws that error).
function startPage(o) {
  o = Object.assign({ profiles: [TPL, ASSETS], cwd: REPO, card: "clone", desktop: true, ownLogins: [] }, o);
  // readyState "loading": accounts.js waits for DOMContentLoaded (never fired here) before it wires its own page.
  const doc = { activeElement: null, readyState: "loading", addEventListener() {}, getElementById: () => null };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  doc.createElementNS = (ns, t) => doc.createElement(t);
  const els = {};
  const node = (id, tag) => (els[id] = new Node(tag || "div", doc));
  for (const id of ["options", "effort-slot", "effort-row", "spawn-adv", "spawn-carry-note", "spawn-account-row", "sess-name", "spawn-prompt",
    "spawn-replyable", "spawn-ws-input", "spawn-err", "spawn-progress", "tp-start-line", "spawn-prompt-row", "spawn-replies-row", "spawn-bypass-warn",
    "spawn-reach", "spawn-acct-hint", "spawn-acct-paste", "tierpick-host", "tierpick-doc", "tier-explain"]) node(id);
  node("spawn-modal", "dialog").open = true;
  node("spawn", "form");
  node("spawn-account", "select");
  const go = new Node("button", doc);
  go.setAttribute("type", "submit");
  go.textContent = "Start session";
  els.spawn.append(els["effort-slot"], els.options, go);
  els["spawn-account-row"].hidden = true;
  els["tp-start-line"].hidden = true;
  const tier = node("tierpick");
  tier.dataset.value = o.desktop ? o.card : "";
  const seg = node("runtime-seg");
  seg.dataset.value = o.card === "host" ? "host" : "box";
  const sel = { value: o.profiles[0].name, options: o.profiles.map((p) => ({ value: p.name, textContent: p.name })), querySelectorAll: () => [], prepend() {}, append() {}, events: 0, dispatchEvent() { this.events++; } };
  const log = [];
  const store = {};
  const reach = [];
  const box = {
    console, JSON, Object, Array, Date, Promise, Map, Set, encodeURIComponent, AbortController, setTimeout, clearTimeout,
    PENDING_DELAY_MS: require("../static/pending.js").PENDING_DELAY_MS, // pending.js loads before spawnpanel.js in the page
    setInterval: () => 1, clearInterval() {}, document: doc, window: { HOME_DIR: "/home/u", shellProfile: "", innerWidth: o.desktop ? 1280 : 390 },
    $: (id) => (id === "agent" ? sel : els[id] || null), log, store, reach,
    profiles: o.profiles.slice(), accountsCache: ACCOUNTS, lastRateLimits: null, ownLogins: o.ownLogins, awscEntries: [], stEntries: [], spawnCreds: null, bundleImports: null,
    spawnBusy: false, spawnGateErr: "", spawnUnavailMsg: "", spawnPromptDraft: "", metaLoaded: true, boxRuntime: "runc", cloneUnavailable: "", repliesEnabled: true,
    boxUnavailableReason: "", boxDaemonReason: "", boxNextStep: "", boxInstallUrl: "", SPAWN_TRIED_KEY: "agent-box:spawnTried",
    spawnValuesOf: "", spawnAcctTouched: false, spawnTouchedNoteText: "", tierPicked: "", tierNone: "",
    spawnWsCheck: o.check === null ? null : { git_repo: o.repo || REPO, git_worktree: false, git_inside: false, git_home: false, suggested: "/home/u/box-clones/claude", path: o.cwd },
    localStorage: { setItem: (k, v) => { store[k] = String(v); }, getItem: (k) => (k in store ? store[k] : null), removeItem: (k) => { delete store[k]; } },
    drawerDesktop: () => o.desktop, mobileActive: () => !o.desktop, getCwd: () => box.cwd, cwd: o.cwd,
    setSpawnCwd: (p) => { box.cwd = p; }, onSpawnCwdChanged() {}, shortPath: (p) => p,
    spawnHotkeyAction: () => "", spawnWsPicker: { isOpen: () => false, highlighted: () => null, settle() {}, close() {} },
    syncSpawnGate: () => ({ blocked: false }), refreshBoxMeta: async () => {}, setDialogError: (id, msg) => { if (msg) log.push(["error", msg]); },
    spawnCopyRefusal: async () => box.cdRefusalFromCheck(box.spawnWsCheck),
    spawnAddsRoot: () => false, closeDialog: () => log.push(["closed"]), hideSpawnUnlock() {}, hideSpawnNotShared() {}, spawnSubmitPaint: (b) => { b.textContent = "Start session"; }, spawnProgressText: () => "",
    // #425: the refusal's next-step control is drawn by app.js's own helpers (spawnshowrefusal.test.js runs them); here they only record the line
    spawnShowRefusal: (line) => { if (line) log.push(["error", line]); }, spawnNextClear() {}, spawnNextEnable() {},
    dkSpawnErrKind: () => "", spawnBoxRefusalLine: (x) => x.message, toastFailText: () => ({ text: "", detail: "" }), showToast: (m) => log.push(["toast", m]),
    startVMApplyPoll() {}, refreshProfilesQuiet: async () => {}, closePage: () => true, refreshSessions: async () => {}, openTerminal() {},
    deskStorage: () => ({}), readRecent: () => [], writeRecent() {}, pushRecentProfile: () => [], loadWorkspaces() {}, loadWorkspaceRoots() {},
    toastDropsSuffix: () => "", toastCloneSuffix: () => "", toastReturnSuffix: () => "", toastHostReturnSuffix: () => "", toastKeptSuffix: () => "",
    cloneLevel: () => "", markHostNotHomeSeen() {}, killSession() {},
    renderProfileSeg() {}, renderSpawnPlist() {}, paintSpawnAcctHint() {}, syncCritRmRow() {}, updateRuntimeWarning() {}, spawnPhoneGitRepo: () => "",
    renderTierPick: () => box.tierStartLine(), fetchAccounts: async () => {},
    accHoldsCredentials: () => false, // the left-out MCP preview (#409) is not asked here
    api: async (p, op) => {
      const m = (op && op.method) || "GET";
      const body = op && op.body ? JSON.parse(op.body) : null;
      log.push(["api", m, p, body]);
      if (p === "/api/clone/estimate") return o.estimate ? o.estimate() : { git_bytes: 10, tree_bytes: 10, free_bytes: 1 << 30, enough: true, partial: false, lfs: false };
      if (p === "/api/sessions" && m === "POST") {
        if (o.startFails) throw o.startFails();
        return { id: "s1", name: "n" };
      }
      if (p === "/api/profiles" && m === "POST") {
        box.profiles.push(Object.assign({}, TPL, { name: body.name, editable: true, clone_of: body.clone_of, default_cwd: body.default_cwd, runtime: "box", source: "runtime" }));
        return { name: body.name, rev: "r9" };
      }
      if (m === "DELETE") return null;
      return Object.assign({ bin: "claude", rev: "r1", schema: "s1" }, box.profiles.find((x) => "/api/profiles/" + encodeURIComponent(x.name) === p) || {});
    },
    pfvDuplicateDoc: (src, name, op) => { const d = Object.assign({}, src, { name, runtime: op.tier }); delete d.rev; delete d.schema; return d; },
    withRev: (b, l) => Object.assign({}, b, { rev: l.rev }), withSchema: (b, s) => Object.assign({}, b, { schema: s }), pfSchema: { get: () => "s1" },
  };
  box.globalThis = box;
  const ctx = vm.createContext(box);
  const stubs = Object.assign({}, box);
  new vm.Script(ICON_SRC, { filename: "icons" }).runInContext(ctx); // the Host card draws its glyphs (C3)
  for (const f of ["spawnform.js", "profileform.js", "wspicker.js", "accounts.js", "profileview.js", "spawnpreview.js", "tierpick.js", "copydialog.js", "spawnpanel.js"]) {
    new vm.Script(read(f), { filename: f }).runInContext(ctx);
  }
  // tierpick.js's own renderTierPick, for a test that draws the Host card (C3); spawnpreview.js's own reachRows, to read a row (N1).
  const real = { renderTierPick: box.renderTierPick, reachRows: box.reachRows };
  Object.assign(box, stubs); // the stand-ins above win over what those scripts define (spawnHotkeyAction, syncSpawnGate...)
  vm.runInContext("accountsCache = " + JSON.stringify(ACCOUNTS) + ";", ctx); // accounts.js's own top-level let, not the box's property
  // The reach box ("What it gets", R27): the real renderSpawnReach; reachRows records what it is asked to draw.
  box.reachRows = (input) => { reach.push({ profile: input.profile && input.profile.name, chosen: input.chosen, input }); return []; };
  box.reachNeedsYou = () => false;
  box.reachSummary = () => [];
  box.paintReachRows = () => {};
  box.syncSpawnPreview = () => box.renderSpawnReach();
  box.syncSpawnExtras = () => {};
  const fns = ["buildSeg", "isEffortOptionKey", "renderOptions", "getOptions", "optCtrlValue", "dialogOptions", "spawnCarryNoteSet", "applySpawnCarry",
    "paintSpawnAccount", "currentProfile", "spawnAdoptProfile", "spawnNeedsCopy", "spawnCopyPossible", "spawnSession", "loadRecentWorkspaces", "spawnUndoMade",
    "spawnSyncValues", "spawnTouchedNoteSet", "spawnValuesProfile", "updateTierExplain", "applyBoxMeta"].map((n) => fnSource(APP, n)).filter(Boolean);
  const code = [appConst("LAST_SPAWN_KEY"), appConst("RECENT_WS_KEY")].concat(fns).join("\n") + "\nthis.submit = " + submitHandlerSrc() + ";";
  new vm.Script(code, { filename: "app.js" }).runInContext(ctx);
  // The dialog as it opens on the picked profile (openSpawnDialog): its options, its remembered choices, its account.
  vm.runInContext("renderOptions(); paintSpawnAccount(applySpawnCarry());", ctx);
  const run = (c) => vm.runInContext(c, ctx);
  const sessionPosts = () => log.filter((x) => x[0] === "api" && x[2] === "/api/sessions").map((x) => x[3]);
  const ctrl = (key) => els.spawn.querySelector('[data-key="' + key + '"]');
  const pick = (key, v) => ctrl(key).querySelectorAll("button").find((b) => b.dataset.segvalue === v).click();
  return { box, els, sel, go, log, store, reach, run, ctrl, pick, sessionPosts, real, submit: () => box.submit({ preventDefault() {} }), paint: () => run("tierStartLine()") };
}
const seg = (pg, key) => pg.ctrl(key).dataset.value;
const remembered = (pg) => JSON.parse(pg.store[CHOICES] || '{"profiles":{}}').profiles;

// --- F1, R29: the planned project's own account and option values ---------------------------------------------------------------

test("R29: the start line naming another project puts that project's account and modes in the form; Start sends them and remembers its own account", async () => {
  const pg = startPage({});
  // Before the line: the Template's own values, the explicit "default" account among two.
  assert.strictEqual(pg.els["spawn-account-row"].hidden, false, "two accounts: the select is offered");
  assert.deepStrictEqual([pg.els["spawn-account"].value, seg(pg, "permission_mode"), seg(pg, "effort")], ["default", "bypassPermissions", "high"]);
  pg.paint();
  assert.strictEqual(pg.els["tp-start-line"].textContent, "Starting uses the project culilab-assets (its private copy).");
  assert.deepStrictEqual([pg.els["spawn-account"].value, seg(pg, "permission_mode"), seg(pg, "effort")], ["claude-box", "acceptEdits", "low"],
    "the form shows culilab-assets' saved values once the line names it");
  // "What it gets" (R27) draws that project with that account.
  const last = pg.reach[pg.reach.length - 1];
  assert.deepStrictEqual([last.profile, last.chosen], ["culilab-assets", "claude-box"]);
  await pg.submit();
  const posts = pg.sessionPosts();
  assert.strictEqual(posts.length, 1, JSON.stringify(pg.log));
  assert.strictEqual(posts[0].agent, "culilab-assets");
  assert.strictEqual(posts[0].account, "claude-box", "the project's own account, not the Template's explicit default");
  assert.strictEqual(posts[0].options.permission_mode, "acceptEdits", "the project's stricter mode, not the Template's Bypass");
  assert.strictEqual(posts[0].options.effort, "low");
  const mem = remembered(pg);
  assert.strictEqual(mem["culilab-assets"].account, "claude-box", "remember: true keeps the project's account under it");
  assert.ok(!Object.values(mem).some((e) => e.account === "default"), "nothing stores the Template's default account: " + JSON.stringify(mem));
});

test("R29: a control the user changes after the line appeared is this run's choice and is sent", async () => {
  const pg = startPage({});
  pg.paint();
  pg.pick("permission_mode", "plan");
  pg.paint(); // a later redraw of the line (a keystroke in the folder, a card redraw) keeps it
  assert.strictEqual(seg(pg, "permission_mode"), "plan");
  await pg.submit();
  const post = pg.sessionPosts()[0];
  assert.strictEqual(post.options.permission_mode, "plan", "the mode the user picked");
  assert.strictEqual(post.options.effort, "low", "the untouched control still says the project's value");
  assert.strictEqual(post.account, "claude-box");
});

test("R29: when the plan goes back to a new project (another folder), the Template's values come back, except a control the user changed", () => {
  const pg = startPage({});
  pg.paint();
  assert.strictEqual(seg(pg, "effort"), "low");
  pg.pick("effort", "medium");
  // The folder moves to a repo with no project: Start makes one from the Template.
  pg.box.cwd = "/home/u/code/newproj1";
  pg.box.spawnWsCheck = Object.assign({}, pg.box.spawnWsCheck, { git_repo: "/home/u/code/newproj1", path: "/home/u/code/newproj1" });
  pg.paint();
  assert.match(pg.els["tp-start-line"].textContent, /^Starting makes the project newproj1/);
  assert.deepStrictEqual([pg.els["spawn-account"].value, seg(pg, "permission_mode"), seg(pg, "effort")], ["default", "bypassPermissions", "medium"],
    "the Template's account and mode again; the effort the user picked stays");
});

test("R29: a project this Start made from the Template keeps the form's values (it is the Template's copy)", async () => {
  const pg = startPage({ profiles: [TPL], cwd: "/home/u/code/newproj1", repo: "/home/u/code/newproj1" });
  pg.paint();
  assert.match(pg.els["tp-start-line"].textContent, /^Starting makes the project newproj1/);
  pg.pick("effort", "medium");
  await pg.submit();
  const post = pg.sessionPosts()[0];
  assert.strictEqual(post.agent, "newproj1");
  assert.deepStrictEqual([post.account, post.options.permission_mode, post.options.effort], ["default", "bypassPermissions", "medium"]);
});

test("R29: with no line on screen, a Template's one project converted through the dialog starts with its own account and modes", async () => {
  const OPS = { name: "claude-ops", runtime: "host", editable: true, bin: "claude", claude: true, accepts_prompt: true, default_cwd: "/home/u/code/ops",
    account: "claude-box", options: [EFFORT("low"), MODE("acceptEdits")] };
  const pg = startPage({ profiles: [TPL, OPS], cwd: "/home/u/code/ops", repo: "/home/u/code/ops" });
  // No tierStartLine: the line is not on screen (a stale list, the phone without a check), so Start asks; the user confirms the dialog.
  pg.run("copyDialogAsk = async (r, a) => { log.push(['dialog', a.mode, a.profileName]); return { outcome: 'confirm', dir: '/home/u/box-clones/claude-ops', ack: false }; };");
  await pg.submit();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(pg.log.filter((x) => x[0] === "dialog"))), [["dialog", "convert", "claude-ops"]]);
  const post = pg.sessionPosts()[0];
  assert.strictEqual(post.agent, "claude-ops");
  assert.deepStrictEqual([post.account, post.options.permission_mode, post.options.effort], ["claude-box", "acceptEdits", "low"]);
  assert.strictEqual(remembered(pg)["claude-ops"].account, "claude-box");
});

// --- C4 (security fix-wave Low 2): a value touched before the line named the project obeys the remember widening rule -----------
// spawnSyncValues keeps what the user touched when the project Start runs changes. Carried onto another project, a touched value
// that would widen that project's own settings (a less strict permission mode, a bool turned on, an account that brings the
// personal config over a pin that does not) falls back to the project's saved value, and the carry note names it. Equal or stricter
// is kept.
const carryNote = (pg) => (pg.els["spawn-carry-note"].hidden ? "" : pg.els["spawn-carry-note"].textContent);

test("C4: Bypass touched on the Template, then the line names a project saved with acceptEdits: acceptEdits is sent, and the note says so", async () => {
  const pg = startPage({});
  pg.pick("permission_mode", "bypassPermissions"); // a click on the value it already shows marks it touched too
  assert.strictEqual(pg.ctrl("permission_mode").dataset.touched, "1");
  pg.paint();
  assert.strictEqual(pg.els["tp-start-line"].textContent, "Starting uses the project culilab-assets (its private copy).");
  assert.strictEqual(seg(pg, "permission_mode"), "acceptEdits", "the project's own, stricter mode");
  assert.notStrictEqual(pg.ctrl("permission_mode").dataset.touched, "1", "the control no longer holds a choice of the user's");
  assert.strictEqual(carryNote(pg), "Not kept for culilab-assets: Permission mode Bypass. Its own setting is stricter; choose again if this session needs it.");
  await pg.submit();
  const post = pg.sessionPosts()[0];
  assert.strictEqual(post.agent, "culilab-assets");
  assert.strictEqual(post.options.permission_mode, "acceptEdits");
});

test("C4: the default account touched over a project pinned to claude-box: claude-box is sent", async () => {
  const pg = startPage({});
  pg.els["spawn-account"].value = "default";
  pg.run("spawnAcctTouched = true;"); // the select's change event (app.js page wiring)
  pg.paint();
  assert.strictEqual(pg.els["spawn-account"].value, "claude-box");
  assert.match(carryNote(pg), /^Not kept for culilab-assets: Agent account default\./);
  await pg.submit();
  assert.strictEqual(pg.sessionPosts()[0].account, "claude-box", "the personal config never rides over the project's token pin");
  assert.strictEqual(remembered(pg)["culilab-assets"].account, "claude-box");
});

test("C4: a stricter touched mode, and a touched effort, are kept on the project", async () => {
  const pg = startPage({});
  pg.pick("permission_mode", "plan");
  pg.pick("effort", "medium");
  pg.paint();
  assert.deepStrictEqual([seg(pg, "permission_mode"), seg(pg, "effort")], ["plan", "medium"]);
  assert.strictEqual(carryNote(pg), "", "nothing dropped, nothing said");
  await pg.submit();
  const post = pg.sessionPosts()[0];
  assert.deepStrictEqual([post.options.permission_mode, post.options.effort, post.account], ["plan", "medium", "claude-box"]);
});

test("C4: a bool turned on before the line is dropped on a project that has it off; one already on there is kept", async () => {
  const SKIP = (v) => ({ key: "skip_critical_rm_prompt", label: "Skip the critical rm prompt", type: "bool", value: v });
  const tpl = Object.assign({}, TPL, { options: TPL.options.concat([SKIP(false)]) });
  const off = Object.assign({}, ASSETS, { options: ASSETS.options.concat([SKIP(false)]) });
  const pg = startPage({ profiles: [tpl, off] });
  const box = pg.ctrl("skip_critical_rm_prompt");
  box.checked = true;
  box.onchange();
  pg.paint();
  assert.strictEqual(pg.ctrl("skip_critical_rm_prompt").checked, false);
  assert.match(carryNote(pg), /Skip the critical rm prompt on/);
  await pg.submit();
  assert.strictEqual(pg.sessionPosts()[0].options.skip_critical_rm_prompt, false);
  const on = Object.assign({}, ASSETS, { options: ASSETS.options.concat([SKIP(true)]) });
  const kept = startPage({ profiles: [tpl, on] });
  const k = kept.ctrl("skip_critical_rm_prompt");
  k.checked = true;
  k.onchange();
  kept.paint();
  assert.strictEqual(kept.ctrl("skip_critical_rm_prompt").checked, true, "not wider than the project's own");
});

test("C4: a choice made after the line named the project stays when the line is drawn again (R29), even a less strict one", async () => {
  const pg = startPage({});
  pg.paint();
  pg.pick("permission_mode", "bypassPermissions");
  pg.paint();
  pg.run("spawnSyncValues(true)"); // the accounts fetch landing redraws the same project's values
  assert.strictEqual(seg(pg, "permission_mode"), "bypassPermissions", "the user's own pick for this project");
  assert.strictEqual(carryNote(pg), "");
  await pg.submit();
  assert.strictEqual(pg.sessionPosts()[0].options.permission_mode, "bypassPermissions");
});

test("C4 edge: a project Start makes from the Template while the form still shows a stale planned project's values starts with its own", async () => {
  const pg = startPage({});
  pg.paint(); // the line names culilab-assets: the form shows its claude-box, acceptEdits, low
  assert.deepStrictEqual([pg.els["spawn-account"].value, seg(pg, "permission_mode"), seg(pg, "effort")], ["claude-box", "acceptEdits", "low"]);
  // culilab-assets is deleted from another tab and the list refreshed, with nothing redrawing the line: it is stale. Start asks, and
  // the user makes a new project for the repo (named culilab-assets again: the name is free), a copy of the Template.
  pg.box.profiles = pg.box.profiles.filter((p) => p.name !== "culilab-assets");
  pg.run("copyDialogAsk = async (r, a) => { log.push(['dialog', a.mode, a.newName]); return { outcome: 'confirm', dir: a.newDir || '/home/u/box-clones/new', ack: false }; };");
  await pg.submit();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(pg.log.filter((x) => x[0] === "dialog"))), [["dialog", "make", "culilab-assets"]]);
  const post = pg.sessionPosts()[0];
  assert.strictEqual(post.agent, "culilab-assets");
  assert.deepStrictEqual([post.account, post.options.permission_mode, post.options.effort], ["default", "bypassPermissions", "high"],
    "the made project's own values (the Template's copy), not the deleted project's");
});

// --- F3, R30: a Host start sends the own-login list its Host lines showed ------------------------------------------------------
// `work` binds GitHub (read only). With this machine's own GitHub login, the Uses line says "GitHub your login" (the default, D8); the
// start sends ["github"]. Without one it says the project's binding, and the start sends [] (not "absent": the server's own default
// could differ by then, a stale page or the detector's 60 s cache turning over). The phone has no Change, and sends what it shows.
const WORK = { name: "work", editable: true, bin: "claude", claude: true, accepts_prompt: true, runtime: "box", default_cwd: "/home/u/w",
  github_owners: ["acme"], github_permissions: { contents: "read" }, host_guardrail: ["GitHub binding"], options: [] };
const workPage = (o) => startPage(Object.assign({ profiles: [WORK], cwd: "/home/u/w", check: null, card: "host" }, o));

test("R30: a desktop Host start with no Change sends the list the Host lines show: ['github'] with this machine's login, [] without", async () => {
  for (const [machine, want] of [[["github"], ["github"]], [[], []], [["aws"], []]]) {
    const pg = workPage({ ownLogins: machine });
    pg.box.renderTierPick = pg.real.renderTierPick;
    pg.run('tierPick("host")'); // the Host card draws its lines; what they draw is what is sent (C3)
    assert.deepStrictEqual(JSON.parse(JSON.stringify(pg.run("spawnOwnLoginPicked()"))), want, "what the Uses line shows");
    await pg.submit();
    const post = pg.sessionPosts()[0];
    assert.strictEqual(post.runtime, "host");
    assert.ok(Object.prototype.hasOwnProperty.call(post, "host_own_login"), "sent, never left to the server's default: " + JSON.stringify(post));
    assert.deepStrictEqual(post.host_own_login, want, "machine " + JSON.stringify(machine));
    assert.strictEqual(post.host_drops_bindings, true);
  }
});

test("#414 rework: an AWS 'your login' pick on a machine with no detected login goes through the real submit as host_own_login ['aws']", async () => {
  const both = Object.assign({}, WORK, { aws_connections: ["staging-read"] });
  const pg = workPage({ profiles: [both], ownLogins: [] });
  pg.box.renderTierPick = pg.real.renderTierPick;
  pg.run('tierPick("host")');
  await pg.submit();
  assert.deepStrictEqual(pg.sessionPosts()[0].host_own_login, [], "no pick: the binding, as drawn");
  // The radio's own handler (tierpick.js) is spawnOwnLoginSet(kind, mine); then the submit handler of app.js builds the request.
  pg.run('spawnOwnLoginSet("aws", true)');
  assert.deepStrictEqual(JSON.parse(JSON.stringify(pg.run("spawnOwnLoginPicked()"))), ["aws"]);
  assert.match(hostUses(pg), /AWS your login/);
  await pg.submit();
  const post = pg.sessionPosts()[1];
  assert.strictEqual(post.runtime, "host");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(post.host_own_login)), ["aws"]);
  // Then GitHub too: the wire's fixed order.
  pg.run('spawnOwnLoginSet("github", true)');
  await pg.submit();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(pg.sessionPosts()[2].host_own_login)), ["github", "aws"]);
});

test("R30: a phone Host start sends the list its Host lines show, the same way (it still has no Change)", async () => {
  for (const [machine, want] of [[["github"], ["github"]], [[], []]]) {
    const pg = workPage({ ownLogins: machine, desktop: false });
    assert.strictEqual(pg.run("spawnOwnLoginView()"), null, "no Change on the phone");
    pg.run("updateTierExplain()"); // the phone's Host lines (C3)
    await pg.submit();
    const post = pg.sessionPosts()[0];
    assert.strictEqual(post.runtime, "host");
    assert.deepStrictEqual(post.host_own_login, want, "phone, machine " + JSON.stringify(machine));
  }
});

test("R30: a Box start sends no host_own_login (a box has no machine login; the server ignores the field on Box anyway)", async () => {
  for (const desktop of [true, false]) {
    const pg = workPage({ ownLogins: ["github"], card: "clone", desktop });
    await pg.submit();
    const post = pg.sessionPosts()[0];
    assert.strictEqual(post.runtime, "box");
    assert.ok(!("host_own_login" in post), "desktop " + desktop + ": " + JSON.stringify(post));
  }
});

// --- C3 (security fix-wave Low 1): the list sent is the list the Host lines drew -------------------------------------------------
// The 30 s /api/meta poll (applyBoxMeta) can change this machine's logins while the dialog is open. A start never sends a list the
// screen did not show: it sends what the Host lines (the desktop card, the phone's lines) last drew, and a poll that changes the kinds
// while Host is picked redraws them first. The real submit, Host card and phone lines run here.
const hostUses = (pg) => pg.els["tierpick-host"].querySelectorAll(".tp-host-l").map((n) => n.textContent).find((t) => t.startsWith("Uses: ")) || "";
const phoneUses = (pg) => pg.els["tier-explain"].children.map((n) => n.textContent).find((t) => t.startsWith("Uses: ")) || "";

test("C3 desktop: a GitHub login gained after the Host card was drawn is never sent while the card says the binding", async () => {
  // A poll that changed the kinds without a redraw (any path that sets ownLogins): the drawn list is sent.
  const stale = workPage({ ownLogins: [] });
  stale.box.renderTierPick = stale.real.renderTierPick;
  stale.run('tierPick("host")');
  assert.strictEqual(hostUses(stale), "Uses: GitHub the project's binding Change");
  stale.box.ownLogins = ["github"];
  await stale.submit();
  assert.strictEqual(hostUses(stale), "Uses: GitHub the project's binding Change", "nothing redrew the card");
  assert.deepStrictEqual(stale.sessionPosts()[0].host_own_login, [], "the binding the card showed, never ['github']");
  // The real poll path: applyBoxMeta sees the new kinds and redraws the card, and the start sends what the card now says.
  const pg = workPage({ ownLogins: [] });
  pg.box.renderTierPick = pg.real.renderTierPick;
  pg.run('tierPick("host")');
  pg.run('applyBoxMeta({ box_runtime: "runc", own_logins: ["github"] })');
  assert.strictEqual(hostUses(pg), "Uses: GitHub your login Change", "redrawn by the poll");
  await pg.submit();
  const post = pg.sessionPosts()[0];
  assert.strictEqual(post.runtime, "host");
  assert.deepStrictEqual(post.host_own_login, ["github"], "what the card shows");
});

test("C3 phone: the same for the phone's Host lines", async () => {
  const stale = workPage({ ownLogins: [], desktop: false });
  stale.run("updateTierExplain()");
  assert.strictEqual(phoneUses(stale), "Uses: GitHub the project's binding");
  stale.box.ownLogins = ["github"];
  await stale.submit();
  assert.deepStrictEqual(stale.sessionPosts()[0].host_own_login, [], "phone: the binding its lines showed");
  const pg = workPage({ ownLogins: [], desktop: false });
  pg.run("updateTierExplain()");
  pg.run('applyBoxMeta({ box_runtime: "runc", own_logins: ["github"] })');
  assert.strictEqual(phoneUses(pg), "Uses: GitHub your login", "redrawn by the poll");
  await pg.submit();
  assert.deepStrictEqual(pg.sessionPosts()[0].host_own_login, ["github"], "phone: what its lines show");
  // Nothing on screen drew it (no Host lines, and What it gets not drawn since the reset): the binding, never a list the screen did
  // not show. Once What it gets draws it, that is what is sent (N1).
  const blank = workPage({ ownLogins: ["github"], desktop: false });
  blank.run("spawnOwnLoginReset()");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(blank.run("spawnOwnLoginToSend()"))), []);
  blank.run("renderSpawnReach()");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(blank.reach[blank.reach.length - 1].input.ownLogin)), ["github"]);
  await blank.submit();
  assert.deepStrictEqual(blank.sessionPosts()[0].host_own_login, ["github"], "what What it gets showed");
});

// N1 (cleanup review): with no box layer there are no Host lines, and "What it gets" is where the own-login choice shows. It records
// what it drew, and a start sends that: the row and the request never disagree, and D8's default (GitHub on this machine's login) holds.
test("N1: with no box layer, What it gets says this machine's login and the start sends ['github'] (desktop and phone)", async () => {
  for (const desktop of [true, false]) {
    const pg = workPage({ ownLogins: ["github"], desktop });
    pg.box.boxRuntime = "";
    if (desktop) { pg.box.renderTierPick = pg.real.renderTierPick; pg.run("renderTierPick()"); } else pg.run("updateTierExplain()");
    pg.run("renderSpawnReach()");
    const last = pg.reach[pg.reach.length - 1].input;
    assert.deepStrictEqual(JSON.parse(JSON.stringify(last.ownLogin)), ["github"], "desktop " + desktop + ": the reach box draws GitHub on this machine's login");
    const row = pg.real.reachRows(last).find((r) => r.k === "GitHub");
    assert.strictEqual(row && row.v, "this machine's login");
    await pg.submit();
    const post = pg.sessionPosts()[0];
    assert.notStrictEqual(post.runtime, "box", "no box layer: the start runs on this machine");
    assert.deepStrictEqual(post.host_own_login, ["github"], "desktop " + desktop + ": what the row said");
    // The login goes away while the dialog is open: the poll redraws the box, and the next start follows it.
    const gone = workPage({ ownLogins: ["github"], desktop });
    gone.box.boxRuntime = "";
    gone.run("renderSpawnReach()");
    gone.run('applyBoxMeta({ box_runtime: "", own_logins: [] })');
    assert.deepStrictEqual(JSON.parse(JSON.stringify(gone.reach[gone.reach.length - 1].input.ownLogin)), [], "redrawn: the binding");
    await gone.submit();
    assert.deepStrictEqual(gone.sessionPosts()[0].host_own_login, [], "desktop " + desktop);
  }
});

test("C3: a Box start still sends no host_own_login, whatever the Host lines drew before", async () => {
  for (const desktop of [true, false]) {
    const pg = workPage({ ownLogins: ["github"], desktop });
    if (desktop) { pg.box.renderTierPick = pg.real.renderTierPick; pg.run('tierPick("host")'); pg.run('tierPick("clone")'); }
    else { pg.run("updateTierExplain()"); pg.els["runtime-seg"].dataset.value = "box"; pg.run("updateTierExplain()"); }
    pg.run('applyBoxMeta({ box_runtime: "runc", own_logins: [] })');
    await pg.submit();
    const post = pg.sessionPosts()[0];
    assert.strictEqual(post.runtime, "box");
    assert.ok(!("host_own_login" in post), "desktop " + desktop + ": " + JSON.stringify(post));
  }
});

// --- F5: Start is busy from the press until the start resolves or fails ----------------------------------------------------------
// The quiet path measures the copy (up to 15 s) and saves the project before the session POST. Meanwhile the button says so: disabled,
// aria-busy, the .busy class and "Preparing…", then "Starting…" for the POST, and back to "Start session" either way.
const busyState = (go) => ({ disabled: go.disabled, busy: go.getAttribute("aria-busy"), cls: go.classList.contains("busy"), text: go.textContent });
const tick = () => new Promise((r) => setImmediate(r));

test("F5: while the copy is measured, Start shows its busy state; a second press is ignored; success clears it", async () => {
  let release;
  const est = { git_bytes: 10, tree_bytes: 10, free_bytes: 1 << 30, enough: true, partial: false, lfs: false };
  const pg = startPage({ profiles: [TPL], cwd: "/home/u/code/newproj1", repo: "/home/u/code/newproj1", estimate: () => new Promise((r) => { release = () => r(est); }) });
  pg.paint();
  assert.deepStrictEqual(busyState(pg.go), { disabled: false, busy: null, cls: false, text: "Start session" });
  const first = pg.submit();
  await tick();
  assert.ok(release, "the copy is being measured");
  assert.deepStrictEqual(busyState(pg.go), { disabled: true, busy: "true", cls: true, text: "Preparing…" }, "busy from the press");
  await pg.submit(); // a second press while it is measured
  assert.strictEqual(pg.log.filter((x) => x[0] === "api" && x[2] === "/api/clone/estimate").length, 1, "ignored: one measure, one project");
  release();
  await first;
  assert.strictEqual(pg.sessionPosts().length, 1);
  assert.deepStrictEqual(busyState(pg.go), { disabled: false, busy: null, cls: false, text: "Start session" }, "cleared once the start resolved");
});

test("a press on a Start that is off posts nothing; the desktop writes no second copy of the reason, the phone keeps its line", async () => {
  for (const desktop of [true, false]) {
    const pg = startPage({ profiles: [ASSETS], desktop, card: "host" });
    const seen = [];
    pg.box.syncSpawnGate = () => ({ blocked: true, noLayer: true, cause: "folder", text: "This folder cannot go in a box: x." });
    pg.box.spawnWhyReveal = (g) => seen.push(g.cause);
    pg.paint();
    await pg.submit();
    assert.strictEqual(pg.log.filter((x) => x[0] === "api" && x[1] !== "GET").length, 0, "nothing sent, nothing made");
    assert.deepStrictEqual(seen, desktop ? ["folder"] : []);
    assert.deepStrictEqual(pg.log.filter((x) => x[0] === "error"), desktop ? [] : [["error", "This folder cannot go in a box: x."]]);
  }
});

test("F5: a start that fails after the measure clears the busy state too, and so does backing out of the dialog", async () => {
  const refusal = () => Object.assign(new Error("Boxes are not available"), { status: 400, code: "box_unavailable", body: { error: "Boxes are not available", code: "box_unavailable" } });
  const pg = startPage({ profiles: [TPL], cwd: "/home/u/code/newproj1", repo: "/home/u/code/newproj1", startFails: refusal });
  pg.paint();
  await pg.submit();
  assert.ok(pg.log.some((x) => x[0] === "error" && x[1] === "Boxes are not available"), JSON.stringify(pg.log));
  assert.deepStrictEqual(busyState(pg.go), { disabled: false, busy: null, cls: false, text: "Start session" });
  // A measure that finds too little disk opens the dialog; Cancel there: nothing starts, and Start is live again.
  const out = startPage({ profiles: [TPL], cwd: "/home/u/code/newproj1", repo: "/home/u/code/newproj1",
    estimate: () => ({ git_bytes: 10, tree_bytes: 10, free_bytes: 1, enough: false, partial: false, lfs: false }) });
  out.run("copyDialogAsk = async () => ({ outcome: 'cancel', dir: '', ack: false });");
  out.paint();
  await out.submit();
  assert.strictEqual(out.sessionPosts().length, 0);
  assert.deepStrictEqual(busyState(out.go), { disabled: false, busy: null, cls: false, text: "Start session" });
});
