"use strict";
// Batch C, Task 6 (ruling C-R2): the phone runs the same read-only /api/workspace/check, so its box line (#tier-explain)
// and its reach box can say "private copy" for a git folder. Nothing else on the phone may read the answer: the ws-check line,
// the Start block, the tier cards, the copy dialog before the POST and add_root stay desktop-only (#340 freeze). The functions
// are cut out of app.js and spawnpanel.js and run over the fake DOM, as empty-first.test.js does.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const APP = read("app.js");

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

const find = (n, id) => (n.id === id ? n : (n.children || []).reduce((hit, c) => hit || find(c, id), null));

const CLONE_LINE = "Works on its own copy; your folder is not touched. Work comes home as box/<branch>.";
const BOX_LINE = "Edits your folder live; the rest of the machine is hidden.";
const HOST_LINE = "Edits your folder live, as you, with your whole account.";
const CRED_LINE = "Credentials are the default, not a limit; your shell's rc files can override them.";

function page({ desktop = true, check = null, cwd = "", profile = { name: "claude" }, seg = "", boxRuntime = "runc", ownLogin = [], conns = [] } = {}) {
  const document = { createElement: (t) => new Node(t, document), createTextNode: (t) => new Text(t) };
  const box = new Node("div", document); // #tier-explain as index.html draws it: an empty box the lines go into
  box.id = "tier-explain";
  const warn = new Node("div", document);
  warn.id = "runtime-warn";
  warn.hidden = true;
  const shown = [];
  const ctx = vm.createContext({
    document, console, boxRuntime, metaLoaded: true,
    window: { HOME_DIR: "/home/u" },
    drawerDesktop: () => desktop,
    spawnWsCheck: check,
    getCwd: () => cwd,
    shortPath: (p) => p.replace("/home/u", "~"),
    currentProfile: () => profile,
    spawnWhere: () => (seg ? { runtime: seg } : {}),
    spawnOwnLoginPicked: () => ownLogin,
    shown, // what updateTierExplain recorded as drawn (C3)
    spawnOwnLoginShown: (surface, list) => shown.push([surface, list]),
    awscEntries: conns,
    $: (id) => (id === "tier-explain" ? box : id === "runtime-warn" ? warn : null),
  });
  vm.runInContext(fnSource(read("spawnpanel.js"), "spawnCurrentTier"), ctx);
  Object.assign(ctx, require("../static/tierpick.js")); // tierModel and tierPhoneLines: the lines are the cards' own
  Object.assign(ctx, require("../static/copydialog.js")); // the dialog's own verdict on a folder it cannot copy
  vm.runInContext(["spawnCopyPossible", "spawnPhoneGitRepo", "updateTierExplain"].map((n) => fnSource(APP, n)).join("\n"), ctx);
  return { ctx, box, warn, lines: () => box.children.map((c) => c.textContent) };
}

test("phone, Box with a git folder: the one line is the clone card's line", () => {
  const p = page({ desktop: false, check: { git_repo: "/home/u/work/repo", git_home: false }, cwd: "/home/u/work/repo", profile: { name: "claude" }, seg: "box" });
  p.ctx.updateTierExplain();
  assert.deepStrictEqual(p.lines(), [CLONE_LINE]);
  assert.ok(!/Uncommitted|private copy of/.test(p.box.textContent), "the old copy sentence is gone");
});

test("phone, Box, not a git folder (or no answer yet): the in place card's line", () => {
  for (const o of [{ check: null }, { check: { git_repo: "" } }, { check: { git_repo: "/home/u/r", git_worktree: true, git_home: false } }]) {
    const p = page({ desktop: false, cwd: "/home/u/w", profile: { name: "claude" }, seg: "box", ...o });
    p.ctx.updateTierExplain();
    assert.deepStrictEqual(p.lines(), [BOX_LINE], JSON.stringify(o));
  }
});

test("phone, a profile that already holds a copy: the clone card's line, whatever the check says", () => {
  const p = page({ desktop: false, check: { git_repo: "/home/u/r", git_home: false }, cwd: "/home/u/r", profile: { name: "c", clone_of: "/home/u/r", default_cwd: "/home/u/clones/r" }, seg: "box" });
  assert.strictEqual(p.ctx.spawnPhoneGitRepo(), "");
  p.ctx.updateTierExplain();
  assert.deepStrictEqual(p.lines(), [CLONE_LINE]);
});

test("phone on Host: the card line, the credentials line, Uses (no Change) and Left out", () => {
  const profile = { name: "work", runtime: "box", aws_connections: ["staging-read"], github_owners: ["acme"], tokens: ["grafana-prod"], host_drops: ["1 extra folder"] };
  const p = page({ desktop: false, cwd: "/home/u/work", profile, seg: "host" });
  p.ctx.updateTierExplain();
  assert.deepStrictEqual(p.lines(), [
    HOST_LINE,
    CRED_LINE,
    "Uses: AWS staging-read · GitHub the project's binding · token grafana-prod",
    "Left out on Host: 1 extra folder.",
  ]);
  assert.strictEqual(p.lines().length, 4);
  assert.ok(!/Change/.test(p.box.textContent), "no Change on the phone: the server default applies");
  // C3: the list these lines drew is recorded, and that is what a phone Host start sends; off Host nothing is.
  assert.deepStrictEqual(JSON.parse(JSON.stringify(p.ctx.shown)), [["phone", []]]);
  const mine = page({ desktop: false, cwd: "/home/u/work", profile, seg: "host", ownLogin: ["github"] });
  mine.ctx.updateTierExplain();
  assert.match(mine.lines()[2], /GitHub your login/);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(mine.ctx.shown)), [["phone", ["github"]]]);
  const boxed = page({ desktop: false, cwd: "/home/u/work", profile, seg: "box", ownLogin: ["github"] });
  boxed.ctx.updateTierExplain();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(boxed.ctx.shown)), [["phone", null]]);
  // a profile with nothing bound: no Uses line, and nothing left out
  const bare = page({ desktop: false, cwd: "/home/u/w", profile: { name: "sh", runtime: "host" }, seg: "host" });
  bare.ctx.updateTierExplain();
  assert.deepStrictEqual(bare.lines(), [HOST_LINE, CRED_LINE]);
});

test("phone on Host: a full-access connection is named in the Uses line", () => {
  const p = page({ desktop: false, cwd: "/home/u/w", profile: { name: "w", aws_connections: ["prod-admin"] }, seg: "host", conns: [{ name: "prod-admin", full_access: true }] });
  p.ctx.updateTierExplain();
  assert.ok(p.lines().includes("Uses: AWS prod-admin (full access)"), JSON.stringify(p.lines()));
});

test("phone with no box layer, or no profile: the explain box is empty", () => {
  const p = page({ desktop: false, cwd: "/home/u/r", boxRuntime: "", seg: "" });
  p.ctx.updateTierExplain();
  assert.deepStrictEqual(p.lines(), [], "no box layer: every session is host and the row is hidden");
  const none = page({ desktop: false, profile: null, seg: "box" });
  assert.doesNotThrow(() => none.ctx.updateTierExplain());
  assert.deepStrictEqual(none.lines(), []);
});

test("a redraw replaces the lines instead of adding to them", () => {
  const p = page({ desktop: false, check: { git_repo: "/home/u/r", git_home: false }, cwd: "/home/u/r", seg: "box" });
  p.ctx.updateTierExplain();
  p.ctx.updateTierExplain();
  assert.deepStrictEqual(p.lines(), [CLONE_LINE]);
  p.ctx.spawnWsCheck = null;
  p.ctx.updateTierExplain();
  assert.deepStrictEqual(p.lines(), [BOX_LINE]);
});

test("updateTierExplain never writes innerHTML: the lines reach the box as text", () => {
  const src = fnSource(APP, "updateTierExplain");
  assert.ok(!/innerHTML/.test(src.replace(/\/\/.*$/gm, "")));
  const p = page({ desktop: false, cwd: "/home/u/x", profile: { name: "<img src=x>", github_owners: ["<b>acme</b>"] }, seg: "host" });
  p.ctx.updateTierExplain();
  assert.ok(p.lines().includes("Uses: GitHub the project's binding"));
  assert.strictEqual(p.box.children.every((c) => c.tag === "div" && c.children.length === 0), true, "each line is one div holding one text");
});

// ---- #runtime-warn: the Host sentence is gone; the unboxable-folder line stays ----------------------------------------------

function warnPage({ seg = "box", cwd = "/home/u/w", boxable = true, check = null, mac = false, desktop = false, clone = false } = {}) {
  const document = { createElement: (t) => new Node(t, document), createTextNode: (t) => new Text(t) };
  const warn = new Node("div", document);
  warn.id = "runtime-warn";
  warn.hidden = false;
  const segEl = new Node("div", document);
  const ctx = vm.createContext({
    document, console, boxRuntime: "runc", metaLoaded: true, workspacesCache: [], drawerDesktop: () => desktop, spawnWsCheck: check, SPAWN_NOT_SHARED_TAIL: require("../static/spawnform.js").SPAWN_NOT_SHARED_TAIL, spawnVMWords: require("../static/spawnform.js").spawnVMWords,
    syncSpawnPreview() {}, updateTierExplain() {}, syncSpawnVMFilter() {}, updateSpawnBoxOwned() {}, paintSpawnWsCheck() {},
    window: { HOME_DIR: "/home/u" }, shortPath: (p) => p.replace("/home/u", "~"), getCwd: () => cwd,
    spawnWhere: () => (clone ? { runtime: seg, clone: { name: "c" } } : { runtime: seg }),
    unboxableCwdReason: () => (boxable ? null : "it is your home folder"),
    $: (id) => (id === "runtime-warn" ? warn : id === "runtime-seg" ? segEl : null),
  });
  vm.runInContext(fnSource(APP, "updateRuntimeWarning") + "\n" + fnSource(APP, "paintRuntimeWarn") + "\n" + fnSource(APP, "spawnShareLink") + "\n" + fnSource(APP, "spawnWsCheckOn") + "\n" + fnSource(APP, "spawnLocalRefusal"), ctx);
  // The Share link is vmfolders.js's over safetyhome.js's button; the home it opens is recorded.
  vm.runInContext(read("safetyhome.js") + "\n" + read("vmfolders.js"), ctx);
  const log = [];
  ctx.openSafetyHome = async (...a) => { log.push(["home", ...JSON.parse(JSON.stringify(a))]); return true; };
  ctx.spawnShareDraftSave = () => log.push(["draft"]);
  ctx.closeDialog = (id) => log.push(["close", id]);
  if (mac) ctx.vmFoldersOn = true;
  return { ctx, warn, log };
}

test("#runtime-warn never says 'Runs on your host': on Host it is hidden", () => {
  const p = warnPage({ seg: "host" });
  p.warn.textContent = "stale";
  p.ctx.updateRuntimeWarning();
  assert.strictEqual(p.warn.hidden, true);
  assert.ok(!/Runs on your host/.test(p.warn.textContent));
  const hostBad = warnPage({ seg: "host", boxable: false });
  hostBad.ctx.updateRuntimeWarning();
  assert.strictEqual(hostBad.warn.hidden, true, "a folder that cannot be boxed says nothing on Host");
  assert.ok(!/Runs on your host/.test(fnSource(APP, "updateRuntimeWarning")));
  assert.ok(!/Runs on your host/.test(read("index.html").match(/<div class="warnbox" id="runtime-warn"[^>]*>[\s\S]*?<\/div>/)[0]));
});

test("#runtime-warn keeps the unboxable-folder line on Box", () => {
  const p = warnPage({ seg: "box", boxable: false });
  p.ctx.updateRuntimeWarning();
  assert.strictEqual(p.warn.hidden, false);
  assert.strictEqual(p.warn.textContent, "\u26a0 ~/w cannot be boxed \u2014 it is your home folder. Pick a project root, or choose host deliberately.");
  const ok = warnPage({ seg: "box", boxable: true });
  ok.ctx.updateRuntimeWarning();
  assert.strictEqual(ok.warn.hidden, true);
});

// #424: a folder the box VM cannot see (check.box.code "not_shared": the machine-readable code, never the English reason) is said in the
// one source's words and offers Share this folder… (the same draft-then-close as the line before Start); other reasons stay as they were.
const UNSEEN = (over) => Object.assign({ path: "/home/u/w", add_root_path: "/home/u/w", vm_shared: false, box: { ok: false, reason: "not shared with the box VM: add it in Settings › VM folders", code: "not_shared" } }, over);

test("#runtime-warn: a not-shared folder says it in vmNotSharedText's words and offers Share this folder…, on a Mac phone", () => {
  for (const [desktop, clone] of [[false, false]]) {
    const p = warnPage({ seg: "box", boxable: false, check: UNSEEN(), mac: true, desktop, clone });
    p.ctx.updateRuntimeWarning();
    assert.strictEqual(p.warn.hidden, false);
    const text = p.warn.children.filter((c) => c.tag !== "button").map((c) => c.textContent).join("") + p.warn.own;
    assert.strictEqual(text, "\u26a0 ~/w is not shared with the box VM, so a box can\u2019t use it. Pick a project root, or choose host deliberately.", "desktop=" + desktop + " clone=" + clone);
    const btns = p.warn.children.filter((c) => c.tag === "button");
    assert.deepStrictEqual(btns.map((b) => b.textContent), ["Share this folder\u2026"]);
    btns[0].onclick({});
    assert.deepStrictEqual(p.log, [["draft"], ["close", "spawn-modal"], ["home", "vmfolder", { path: "/home/u/w", mode: "rw", from: "spawn" }]]);
  }
});

// #424 host review: a folder shared read-only answers code "not_shared" with vm_shared true (the VM sees it; a box cannot write it). It is
// not "not shared": like the desktop's line (wsCheckLine, which needs vm_shared false), the warning says the folder's own reason and
// draws no button, since an add card for that listed folder with Read & write picked would switch the user's read-only share with no
// note. On the desktop the line under the Workspace field still says it once.
test("#runtime-warn: a read-only VM folder keeps its own reason and gets no Share this folder…", () => {
  const ro = UNSEEN({ vm_shared: true, box: { ok: false, reason: "~/w is shared read-only with the box VM, but a workspace needs read & write", code: "not_shared" } });
  for (const [desktop, clone] of [[false, false]]) {
    const p = warnPage({ seg: "box", boxable: false, check: ro, mac: true, desktop, clone });
    p.ctx.updateRuntimeWarning();
    assert.strictEqual(p.warn.hidden, false);
    assert.strictEqual(p.warn.children.filter((c) => c.tag === "button").length, 0, "no button: desktop=" + desktop);
    assert.strictEqual(p.warn.textContent, "\u26a0 ~/w cannot be boxed \u2014 it is your home folder. Pick a project root, or choose host deliberately.", "the folder's own reason, not the not-shared sentence");
  }
  const once = warnPage({ seg: "box", boxable: false, check: ro, mac: true, desktop: true });
  once.ctx.updateRuntimeWarning();
  assert.strictEqual(once.warn.hidden, true, "the desktop's line says it; the warning does not repeat it");
});

// #424 host review: a folder added to the VM folders and not applied yet (vm_pending) is said as such, and its link opens the list (its
// fix is Apply), never an add card that would preselect a mode for that listed folder.
test("#runtime-warn: a pending VM folder says it is not applied yet, and its link opens the list only", () => {
  const p = warnPage({ seg: "box", boxable: false, check: UNSEEN({ vm_pending: true }), mac: true, desktop: false });
  p.ctx.updateRuntimeWarning();
  const text = p.warn.children.filter((c) => c.tag !== "button").map((c) => c.textContent).join("") + p.warn.own;
  assert.strictEqual(text, "\u26a0 ~/w was added to the box VM folders but not applied yet, so a box can\u2019t use it. Pick a project root, or choose host deliberately.");
  p.warn.children.find((c) => c.tag === "button").onclick({});
  assert.deepStrictEqual(p.log, [["draft"], ["close", "spawn-modal"], ["home", "vmfolder", { path: "", from: "spawn" }]]);
});

test("#runtime-warn: the link shares the repo top the check named, not the typed subfolder", () => {
  const p = warnPage({ seg: "box", boxable: false, check: UNSEEN({ add_root_path: "/home/u" + "/w-repo" }), mac: true, desktop: false });
  p.ctx.updateRuntimeWarning();
  p.warn.children.find((c) => c.tag === "button").onclick({});
  assert.deepStrictEqual(p.log[2], ["home", "vmfolder", { path: "/home/u/w-repo", mode: "rw", from: "spawn" }]);
});

test("#runtime-warn: no link off a Mac, for another reason, for another folder's check, or when the folder is fine", () => {
  const off = warnPage({ seg: "box", boxable: false, check: UNSEEN(), mac: false, desktop: false });
  off.ctx.updateRuntimeWarning();
  assert.strictEqual(off.warn.children.filter((c) => c.tag === "button").length, 0);
  assert.match(off.warn.textContent, /^\u26a0 ~\/w is not shared with the box VM/, "the sentence is the same without the link");
  for (const check of [null, UNSEEN({ box: { ok: false, reason: "it is your home folder", code: "unboxable" } }), UNSEEN({ path: "/home/u/other", add_root_path: "/home/u/other" })]) {
    const p = warnPage({ seg: "box", boxable: false, check, mac: true });
    p.ctx.updateRuntimeWarning();
    assert.strictEqual(p.warn.children.filter((c) => c.tag === "button").length, 0);
    assert.strictEqual(p.warn.textContent, "\u26a0 ~/w cannot be boxed \u2014 it is your home folder. Pick a project root, or choose host deliberately.", "the server's reason stays");
  }
  const fine = warnPage({ seg: "box", boxable: true, check: UNSEEN(), mac: true });
  fine.ctx.updateRuntimeWarning();
  assert.strictEqual(fine.warn.hidden, true);
});

test("#runtime-warn: a hostile folder name is text, in the sentence and in the link's path", () => {
  const cwd = "/home/u/<img src=x onerror=1>";
  const p = warnPage({ seg: "box", cwd, boxable: false, check: UNSEEN({ path: cwd, add_root_path: cwd }), mac: true, desktop: false });
  p.ctx.updateRuntimeWarning();
  assert.ok(p.warn.children.every((c) => c.tag === "button" || c.tag === "#text" || c instanceof Text), "no element made from the name");
  assert.ok(p.warn.textContent.includes("<img src=x onerror=1> is not shared with the box VM"));
});

// Founder 2026-12-10 (#424 call 3): the desktop says a not-shared folder once. Its line under the Workspace field (wsCheckLine, painted
// by paintSpawnWsCheck while spawnWsCheckOn) carries the sentence and Share this folder…, so #runtime-warn stays hidden for it.
// UI simplify, slice D: that holds for every reason now. wsFolderLine (wspicker.test.js) says them all, on the clone card too.
test("#runtime-warn: on the desktop a folder a box cannot take is said once, by the line under the Folder field", () => {
  const p = warnPage({ seg: "box", boxable: false, check: UNSEEN(), mac: true, desktop: true });
  p.warn.textContent = "stale";
  p.ctx.updateRuntimeWarning();
  assert.strictEqual(p.warn.hidden, true, "the warning does not repeat the line");
  const line = require("../static/wspicker.js").wsCheckLine(UNSEEN({ exists: true, is_dir: true }), "box");
  assert.strictEqual(line.share, true, "the line keeps Share this folder…");
  assert.strictEqual((line.text.match(/is not shared with the box VM/g) || []).length, 1, "and says the sentence once");
  for (const [check, clone] of [[null, false], [UNSEEN({ box: { ok: false, reason: "it is your home folder", code: "unboxable" } }), false], [UNSEEN(), true], [null, true]]) {
    const other = warnPage({ seg: "box", boxable: false, check, mac: true, desktop: true, clone });
    other.ctx.updateRuntimeWarning();
    assert.strictEqual(other.warn.hidden, true);
    assert.ok(other.ctx.spawnLocalRefusal(), "the page's own refusal is handed to the line under Folder");
  }
});

test("a check answer repaints #runtime-warn (the link must not wait for the next keystroke)", () => {
  assert.match(fnSource(APP, "setSpawnWsCheck"), /paintRuntimeWarn\(\)/);
  assert.match(fnSource(APP, "updateRuntimeWarning"), /paintRuntimeWarn\(\)/);
});

test("the phone check feeds only the tier line and the reach box (R2)", () => {
  const APP_ = read("app.js");
  assert.ok(/checkOn: \(\) => true/.test(APP_), "the picker asks on the phone too");
  assert.match(fnSource(APP_, "spawnWsCheckOn"), /drawerDesktop\(\)/, "the ws-check line and its Start block stay desktop-only");
  assert.match(fnSource(APP_, "spawnAddsRoot"), /drawerDesktop\(\)/, "no add_root from the phone");
  // The Combine line is the one account hint the phone has; combine.test.js runs both layouts.
  assert.match(fnSource(APP_, "paintSpawnAcctHint"), /drawerDesktop\(\) \|\| \(want && want\.kind === "combine"\) \? want : null/, "the other account hints stay desktop-only");
  assert.match(fnSource(read("tierpick.js"), "renderTierPick"), /git: drawerDesktop\(\) \? tierGitHere\(\) : null/, "cards never see git on the phone");
  assert.match(fnSource(read("tierpick.js"), "tierConvertNow"), /drawerDesktop\(\)/, "no copy dialog before the POST on the phone");
  // setSpawnWsCheck: the check answer reaches the cards, the hint, the line, the reach box and the gate, each of which keeps its own desktop gate.
  assert.match(fnSource(APP_, "setSpawnWsCheck"), /updateTierExplain\(\)/);
  assert.match(fnSource(APP_, "spawnWsCheckBlock"), /spawnWsCheckOn\(\)/);
  // The only readers of the answer: no other file touches it.
  for (const f of fs.readdirSync(STATIC).filter((n) => n.endsWith(".js") && n !== "app.js" && n !== "tierpick.js")) {
    assert.ok(!/\bspawnWsCheck\b/.test(read(f).replace(/\/\/.*$/gm, "")), f + " does not read the check answer");
  }
});

// Task 14 fix round 1 (V1, spec §12): on the phone everything that describes the containment pick sits under its seg, in one place: the
// seg, then the lines box (#tier-explain: the picked choice's line, the Host lines, Left out), then the start line, then Effort. The New
// session form is parsed from index.html (phoneeditor.js) and walked in document order; no base or phone rule reorders these rows (the
// desktop's `order` rules live in desktop.css, where #tier-explain is hidden).
test("the phone's lines sit under the containment seg: seg, #tier-explain, #tp-start-line, then the Effort row", () => {
  const { El, parseInto } = require("./phoneeditor.js");
  const doc = { createElement: (t) => new El(t, doc), createTextNode: (t) => new Text(t) };
  const root = doc.createElement("div");
  const html = read("index.html");
  parseInto(doc, root, html.slice(html.indexOf('<form id="spawn">'), html.indexOf("</form>", html.indexOf('<form id="spawn">')) + 7));
  const order = [];
  const walk = (n) => { for (const c of n.children) if (c instanceof El) { if (c.id) order.push(c.id); walk(c); } };
  walk(root);
  const at = (id) => { const i = order.indexOf(id); assert.ok(i >= 0, id); return i; };
  assert.ok(at("runtime-seg") < at("tier-explain") && at("tier-explain") < at("tp-start-line") && at("tp-start-line") < at("effort-row"), order.join(" "));
  const byId = (id) => root.querySelectorAll("[id]").find((n) => n.id === id);
  assert.strictEqual(byId("tier-explain").parent.id, "runtime-row", "inside the containment row, not a row of its own");
  assert.strictEqual(byId("tp-start-line").parent.id, "runtime-row");
  // Nothing between the seg and the lines is drawn on a phone: the cards and the Host card's block are desktop-only (app.css).
  const between = order.slice(at("runtime-seg") + 1, at("tier-explain"));
  assert.deepStrictEqual(between, ["tierpick", "tierpick-host"]);
  assert.match(read("app.css"), /#tierpick, #tierpick-host, #spawn-acct-hint, #spawn-acct-paste, #runtime-row \.tp-lbl \{ display: none; \}/);
  for (const f of ["app.css", "phone.css"]) {
    const css = read(f).replace(/\/\*[\s\S]*?\*\//g, "");
    assert.doesNotMatch(css, /#(runtime-row|effort-row|tier-explain|tp-start-line)[^{]*\{[^}]*\border\s*:/, f + " reorders none of them");
  }
  // The desktop keeps #tier-explain hidden, so its layout does not move. It is no .form-hint either: desktop.css pulls a .form-hint that
  // follows another up by 4px (`#spawn .form-hint + .form-hint`), and a hidden one before #tp-start-line would move the start line.
  assert.match(read("desktop.css"), /#tier-explain \{ display: none !important; \}/);
  assert.ok(!byId("tier-explain").classList.contains("form-hint"), "#tier-explain wears its own look (app.css), not .form-hint");
  assert.match(read("app.css"), /#tier-explain \{[^}]*margin-top: 6px;[^}]*color: var\(--muted\)/);
});
