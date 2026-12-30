"use strict";
const test = require("node:test");
const { ICON_SRC } = require("./iconpage.js");
const assert = require("node:assert");
const {
  TP_KEYS, tierLeaves, tierWhere, tierSamePath, tierWhy, tierHostState, tierCloneState, tierPreselect, tierOpensOn, tierOpensOnText, tierModel,
  tierHostDrops, tierHostKeeps, tierHostGuardrail, tierHostFullAccess,
  tierUsesParts, tierUsesText, tierLeftOutLine, tierPhoneLines,
} = require("../static/tierpick.js");

const { spawnRuntimeDefault } = require("../static/tier.js");
const { oneClickPlan } = require("../static/oneclick.js");

const home = "/home/u";
const short = (p) => p.replace("/home/u", "~");
const clone = { name: "agent-box", clone_of: "/home/u/repo", default_cwd: "/home/u/clones/repo" };
const plain = { name: "claude" };
const hostp = { name: "sh", runtime: "host" };
const dropper = { name: "infra", runtime: "host", host_drops: ["context paths", "\"Sandbox\" option"] };
const guarded = { name: "infra", runtime: "host", host_guardrail: ["AWS binding", "GitHub binding"] };
const bound = { name: "infra", host_block: "this profile has credential bindings (AWS sandbox, GitHub), so it runs only in a box" };

// A card line's text as the user reads it: the segs joined.
const flat = (line) => line.map((s) => s.t || s.b || s.code).join("");

test("tierWhere maps the three cards to the request", () => {
  assert.deepStrictEqual(TP_KEYS, ["box", "clone", "host"]);
  assert.deepStrictEqual(tierWhere("box"), { runtime: "box", clone: false });
  assert.deepStrictEqual(tierWhere("clone"), { runtime: "box", clone: true });
  assert.deepStrictEqual(tierWhere("host"), { runtime: "host", clone: false });
  assert.deepStrictEqual(tierWhere("x"), {});
});

test("tierSamePath expands ~ and ignores a trailing slash", () => {
  assert.strictEqual(tierSamePath("~/repo/", "/home/u/repo", home), true);
  assert.strictEqual(tierSamePath("/home/u/repo", "/home/u/repo2", home), false);
  assert.strictEqual(tierSamePath("", "", home), false);
  assert.strictEqual(tierSamePath("~", "/home/u", home), true);
  assert.strictEqual(tierSamePath("/", "/", home), true);
});

test("tierWhy capitalises and ends the sentence", () => {
  assert.strictEqual(tierWhy("  clone mode needs git 2.40"), "Clone mode needs git 2.40.");
  assert.strictEqual(tierWhy("Already done."), "Already done.");
  assert.strictEqual(tierWhy("really?"), "Really?");
  assert.strictEqual(tierWhy("stop!"), "Stop!");
});

test("tierHostState reads host_block and nothing else", () => {
  assert.deepStrictEqual(tierHostState(plain), { ok: true, why: "" });
  assert.deepStrictEqual(tierHostState(null), { ok: true, why: "" });
  assert.deepStrictEqual(tierHostState({ host_block: "" }), { ok: true, why: "" });
  assert.deepStrictEqual(tierHostState({ host_block: "only in a box" }), { ok: false, why: "Only in a box." });
});

test("tierHostState: host_drops alone leaves Host on; only host_block turns it off (#359)", () => {
  assert.deepStrictEqual(tierHostState(dropper), { ok: true, why: "" });
  assert.deepStrictEqual(tierHostState({ ...dropper, host_block: "only in a box" }), { ok: false, why: "Only in a box." });
});

test("tierHostDrops: the profile's host_drops as a clean string list (#359)", () => {
  assert.deepStrictEqual(tierHostDrops(dropper), ["context paths", "\"Sandbox\" option"]);
  assert.deepStrictEqual(tierHostDrops(plain), []);
  assert.deepStrictEqual(tierHostDrops(null), []);
  assert.deepStrictEqual(tierHostDrops({ host_drops: "AWS binding" }), []);
  assert.deepStrictEqual(tierHostDrops({ host_drops: ["AWS binding", "", 3] }), ["AWS binding"]);
});

test("tierHostGuardrail: the profile's host_guardrail as a clean string list (#360)", () => {
  assert.deepStrictEqual(tierHostGuardrail(guarded), ["AWS binding", "GitHub binding"]);
  assert.deepStrictEqual(tierHostGuardrail(plain), []);
  assert.deepStrictEqual(tierHostGuardrail(null), []);
  assert.deepStrictEqual(tierHostGuardrail({ host_guardrail: "AWS binding" }), []);
  assert.deepStrictEqual(tierHostGuardrail({ host_guardrail: ["AWS binding", "", 3] }), ["AWS binding"]);
});

// Host review 2026-11-23 (#346): Host still passes the profile's own secrets and env, so the warning names them.
test("tierHostKeeps: the profile's host_keeps as a clean string list", () => {
  assert.deepStrictEqual(tierHostKeeps({ host_keeps: ["GH_TOKEN secret", "", 3, "FOO env"] }), ["GH_TOKEN secret", "FOO env"]);
  assert.deepStrictEqual(tierHostKeeps({ host_keeps: "GH_TOKEN secret" }), []);
  assert.deepStrictEqual(tierHostKeeps(null), []);
});

test("Host lines: cred always; Uses with bindings or keeps; Left out only with drops (spec §7)", () => {
  const p = { name: "work", runtime: "box", aws_connections: ["staging-read"], github_owners: ["acme"], tokens: ["grafana-prod"],
    host_guardrail: ["AWS binding", "GitHub binding", "token binding"], host_keeps: ["GH_TOKEN secret"], host_drops: ["context paths"] };
  const m = tierModel({ profile: p, cwd: "/home/u/w", home, short, ownLogin: ["github"], conns: [] });
  assert.strictEqual(m.host.cred, "Credentials are the default, not a limit; your shell's rc files can override them.");
  assert.strictEqual(tierUsesText(m.host.uses), "Uses: AWS staging-read · GitHub your login · token grafana-prod · secret GH_TOKEN");
  assert.strictEqual(m.host.leftOut, "Left out on Host: context paths.");
  const bare = tierModel({ profile: { name: "sh", runtime: "host" }, cwd: "/home/u/x", home, short });
  assert.deepStrictEqual([bare.host.uses, bare.host.leftOut], [[], ""]);
  assert.strictEqual(bare.host.cred, m.host.cred, "the credentials line is always there");
  // keeps alone are enough for a Uses line (a profile with a secret and nothing else bound)
  const keeps = tierModel({ profile: { ...hostp, host_keeps: ["GH_TOKEN secret", "FOO env"] }, cwd: "/home/u/x", home, short });
  assert.strictEqual(tierUsesText(keeps.host.uses), "Uses: secret GH_TOKEN · env FOO");
  assert.strictEqual(keeps.host.leftOut, "");
});

test("tierUsesParts: full access in the danger tone, the binding when GitHub is not on the machine login", () => {
  const parts = tierUsesParts({ aws_connections: ["prod-admin"], github_owners: ["acme"] },
    { own: [], conns: [{ name: "prod-admin", full_access: true }] });
  assert.deepStrictEqual(parts, [{ t: "AWS prod-admin (full access)", tone: "danger" }, { t: "GitHub the project's binding" }]);
  assert.deepStrictEqual(tierUsesParts({ aws_connections: ["a", "b"] }, { own: [], conns: [{ name: "a" }, { name: "b", full_access: false }] }),
    [{ t: "AWS a" }, { t: "AWS b" }]);
  assert.deepStrictEqual(tierUsesParts({ aws_inline: true }, { own: [], conns: [] }), [{ t: "AWS binding" }]);
  assert.deepStrictEqual(tierUsesParts(null, { own: [], conns: [] }), []);
  assert.deepStrictEqual(tierUsesParts({ tokens: ["t1", "t2"] }, undefined), [{ t: "token t1" }, { t: "token t2" }]);
});

test("tierUsesParts: AWS on this machine's login is one 'AWS your login' and lists no AWS connection (R4)", () => {
  const p = { aws_connections: ["prod-admin", "staging-read"], aws_inline: true, github_owners: ["acme"], tokens: ["t"] };
  const conns = [{ name: "prod-admin", full_access: true }];
  assert.deepStrictEqual(tierUsesParts(p, { own: ["aws"], conns }), [{ t: "AWS your login" }, { t: "GitHub the project's binding" }, { t: "token t" }]);
  assert.deepStrictEqual(tierUsesParts(p, { own: ["aws", "github"], conns }), [{ t: "AWS your login" }, { t: "GitHub your login" }, { t: "token t" }]);
  assert.ok(!tierUsesParts(p, { own: ["aws"], conns }).some((x) => x.tone), "no full-access danger when AWS is the machine login");
});

test("tierUsesText and tierLeftOutLine", () => {
  assert.strictEqual(tierUsesText([]), "");
  assert.strictEqual(tierUsesText([{ t: "AWS a" }, { t: "token b", tone: "danger" }]), "Uses: AWS a · token b");
  assert.strictEqual(tierLeftOutLine([]), "");
  assert.strictEqual(tierLeftOutLine(undefined), "");
  assert.strictEqual(tierLeftOutLine(["context paths"]), "Left out on Host: context paths.");
  assert.strictEqual(tierLeftOutLine(["context paths", "\"Sandbox\" option"]), "Left out on Host: context paths and \"Sandbox\" option.");
});

test("tierPreselect: a host profile with host_drops opens on Box; a clone still wins on its workspace (#359)", () => {
  assert.strictEqual(tierPreselect({ profile: dropper, cwd: "/home/u/x", home }), "box");
  assert.strictEqual(tierPreselect({ profile: { ...dropper, ...clone }, cwd: "/home/u/repo", home }), "clone");
  assert.strictEqual(tierPreselect({ profile: hostp, cwd: "/home/u/x", home }), "host");
});

// While profiles.json cannot be read a project config.json has on Host is not known to be saved as Host: no Start preselects it.
test("a project whose saved tier is unknown opens on Box, and Host is one click away", () => {
  const unknown = { runtime: "host", host_guardrail: ["token binding"], saved_tier_unknown: true };
  assert.strictEqual(tierPreselect({ profile: unknown, cwd: "/home/u/x", home }), "box");
  const m = tierModel({ profile: unknown, cwd: "/home/u/x", home, picked: "", short });
  assert.strictEqual(m.pick, "box");
  assert.strictEqual(m.dflt, "box");
  assert.strictEqual(m.cards[2].disabled, false);
  assert.strictEqual(tierModel({ profile: unknown, cwd: "/home/u/x", home, picked: "host", short }).pick, "host");
  // A git folder: the private copy, as for a project that is not saved as Host.
  assert.strictEqual(tierModel({ profile: unknown, cwd: "/home/u/x", home, picked: "", short, git: { repo: "/home/u/x" } }).pick, "clone");
});

test("tierModel: Host stays pickable with host_drops, and its Left out line is there only then (#359)", () => {
  const m = tierModel({ profile: dropper, cwd: "/home/u/x", home, picked: "", short });
  assert.strictEqual(m.pick, "box");
  assert.strictEqual(m.dflt, "box");
  assert.strictEqual(m.cards[2].disabled, false);
  assert.strictEqual(m.host.leftOut, tierLeftOutLine(dropper.host_drops));
  assert.strictEqual(m.host.leftOut, "Left out on Host: context paths and \"Sandbox\" option.");
  assert.strictEqual(tierModel({ profile: dropper, cwd: "/home/u/x", home, picked: "host", short }).pick, "host");
  assert.strictEqual(tierModel({ profile: hostp, cwd: "/home/u/x", home, picked: "", short }).host.leftOut, "");
});

test("tierModel: a Host profile with bindings opens on Host, and Box stays one click away", () => {
  const m = tierModel({ profile: guarded, cwd: "/home/u/x", home, picked: "", short });
  assert.strictEqual(m.pick, "host");
  assert.strictEqual(m.dflt, "host");
  assert.strictEqual(m.cards[0].disabled, false);
  assert.strictEqual(tierModel({ profile: guarded, cwd: "/home/u/x", home, picked: "box", short }).pick, "box");
  const both = tierModel({ profile: { ...guarded, host_drops: ["context paths"] }, cwd: "/home/u/x", home, picked: "", short });
  assert.strictEqual(both.host.leftOut, "Left out on Host: context paths.");
});

test("tierPreselect: a host profile with a guardrail opens on Host; one that also drops something opens on Box", () => {
  assert.strictEqual(tierPreselect({ profile: guarded, cwd: "/home/u/x", home }), "host");
  assert.strictEqual(tierPreselect({ profile: { runtime: "host", host_guardrail: ["token binding"] }, cwd: "/home/u/x", home }), "host");
  assert.strictEqual(tierPreselect({ profile: { runtime: "host", host_drops: ["context paths"] }, cwd: "/home/u/x", home }), "box");
  assert.strictEqual(tierPreselect({ profile: { ...guarded, host_drops: ["context paths"] }, cwd: "/home/u/x", home }), "box");
  assert.strictEqual(tierPreselect({ profile: { ...guarded, runtime: "box" }, cwd: "/home/u/x", home }), "box");
});

test("tierModel: the Left out line has no logins tail (#359)", () => {
  const p = { name: "ctx", runtime: "host", host_drops: ["context paths"] };
  const m = tierModel({ profile: p, cwd: "/home/u/x", home, picked: "", short });
  assert.strictEqual(m.host.leftOut, "Left out on Host: context paths.");
  assert.ok(!/login|account/.test(m.host.leftOut));
});

test("tierPreselect: clone at its repo or clone dir, else host if saved so, else in place", () => {
  assert.strictEqual(tierPreselect({ profile: clone, cwd: "/home/u/repo", home }), "clone");
  assert.strictEqual(tierPreselect({ profile: clone, cwd: "/home/u/clones/repo", home }), "clone");
  assert.strictEqual(tierPreselect({ profile: clone, cwd: "/home/u/other", home }), "box");
  assert.strictEqual(tierPreselect({ profile: hostp, cwd: "/home/u/x", home }), "host");
  assert.strictEqual(tierPreselect({ profile: plain, cwd: "/home/u/x", home }), "box");
  assert.strictEqual(tierPreselect({ profile: null, cwd: "", home }), "box");
});

test("tierCloneState: unavailable, no setup, another repo", () => {
  const o = { cwd: "/home/u/other", home, short };
  assert.strictEqual(tierCloneState({ ...o, profile: plain }).why, "This project has no private-copy setup (Settings ⚙ › project › Folder).");
  assert.strictEqual(tierCloneState({ ...o, profile: clone }).why, "This project's private copy is of ~/repo.");
  assert.strictEqual(tierCloneState({ ...o, profile: clone, cloneUnavailable: "clone mode needs git 2.40" }).why, "Clone mode needs git 2.40.");
  assert.deepStrictEqual(tierCloneState({ ...o, profile: clone, cwd: "/home/u/repo" }), { ok: true, why: "" });
  assert.strictEqual(tierCloneState({ ...o, profile: clone }).ok, false);
});

test("tierModel: a host_block disables Host and a picked host falls back to in place", () => {
  const m = tierModel({ profile: bound, cwd: "/home/u/x", home, picked: "host", short });
  assert.strictEqual(m.pick, "box");
  const h = m.cards[2];
  assert.strictEqual(h.key, "host");
  assert.strictEqual(h.disabled, true);
  assert.strictEqual(h.why, "This profile has credential bindings (AWS sandbox, GitHub), so it runs only in a box.");
});

test("tierModel keeps an enabled pick, drops a disabled one, and follows the workspace when nothing was picked", () => {
  const at = (cwd, picked) => tierModel({ profile: clone, cwd, home, picked, short });
  let m = at("/home/u/repo", "");
  assert.strictEqual(m.pick, "clone");
  assert.strictEqual(m.dflt, "clone");
  m = at("/home/u/repo", "box");
  assert.strictEqual(m.pick, "box");
  assert.strictEqual(m.dflt, "clone");
  m = at("/home/u/other", "clone");
  assert.strictEqual(m.pick, "box");
  assert.strictEqual(m.cards[1].disabled, true);
  // A host-saved profile whose Host card is blocked: the default falls back to in place.
  m = tierModel({ profile: { runtime: "host", host_block: "no" }, cwd: "/x", home, picked: "", short });
  assert.strictEqual(m.dflt, "box");
  assert.strictEqual(m.pick, "box");
});

test("each card is its title plus one line (spec §7)", () => {
  // A profile whose three cards are all on: a clone setup at its own clone dir.
  const m = tierModel({ profile: clone, cwd: "/home/u/clones/repo", home, short });
  assert.deepStrictEqual(m.cards.map((c) => c.key), ["box", "clone", "host"]);
  assert.deepStrictEqual(m.cards.map((c) => c.title), ["Box · in place", "Box · clone", "Host · not contained"]);
  assert.deepStrictEqual(m.cards.map((c) => flat(c.line)), [
    "Edits your folder live; the rest of the machine is hidden.",
    "Works on its own copy; your folder is not touched. Work comes home as box/<branch>.",
    "Edits your folder live, as you, with your whole account."]);
  assert.ok(m.cards.every((c) => c.rows === undefined));
  assert.strictEqual(m.cards[1].line.find((s) => s.code).code, "box/<branch>", "the branch name is machine text");
  // The lines do not depend on the profile or the folder.
  const other = tierModel({ profile: { ...clone, merge_home: true, auto_return: true }, cwd: "/home/u/repo", home, short });
  assert.deepStrictEqual(other.cards.map((c) => flat(c.line)), m.cards.map((c) => flat(c.line)));
  // Only the pick has `on`, only the default has `dflt`.
  const picked = tierModel({ profile: clone, cwd: "/home/u/repo", home, picked: "box", short });
  assert.deepStrictEqual(picked.cards.map((c) => c.on), [true, false, false]);
  assert.deepStrictEqual(picked.cards.map((c) => c.dflt), [false, true, false]);
});

test("in place on a git repo is disabled with the line 'A git repo boxes as a private copy.'", () => {
  const m = tierModel({ profile: plain, cwd: "/home/u/r", home, short, git: { repo: "/home/u/r" } });
  assert.strictEqual(m.cards[0].disabled, true);
  assert.strictEqual(flat(m.cards[0].line), "A git repo boxes as a private copy.");
  assert.strictEqual(m.cards[0].why, "A git repo boxes as a private copy", "why stays what the tooltip says");
  // Any disabled card's line is its reason with a full stop: no clone setup, a blocked Host.
  const nc = tierModel({ profile: plain, cwd: "/home/u/x", home, short });
  assert.strictEqual(nc.cards[1].disabled, true);
  assert.strictEqual(flat(nc.cards[1].line), "This project has no private-copy setup (Settings ⚙ › project › Folder).");
  const hb = tierModel({ profile: bound, cwd: "/home/u/x", home, short });
  assert.strictEqual(flat(hb.cards[2].line), "This profile has credential bindings (AWS sandbox, GitHub), so it runs only in a box.");
  assert.strictEqual(hb.host.uses.length, 0, "a blocked Host says nothing about what it uses");
});

test("tierModel: the VM line on the two Box cards only", () => {
  const line = "Box VM is stopped; starting it takes about a minute.";
  const on = tierModel({ profile: plain, cwd: "/x", home, picked: "", vmStopped: true, short });
  assert.deepStrictEqual(on.cards.map((c) => c.vm), [line, line, ""]);
  const off = tierModel({ profile: plain, cwd: "/x", home, picked: "", vmStopped: false, short });
  assert.deepStrictEqual(off.cards.map((c) => c.vm), ["", "", ""]);
});

// --- the DOM part: cards, the one reader, and the picks -------------------------------------------------------

const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const readStatic = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

// appFnSrc: one top-level function of app.js, cut by name (app.js is not loadable whole).
function appFnSrc(name) {
  const src = readStatic("app.js");
  const m = new RegExp("function " + name + "\\s*\\(").exec(src);
  assert.ok(m, name + " not found in app.js");
  const open = src.indexOf("{", src.indexOf(")", m.index));
  let depth = 0;
  for (let i = open; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}" && --depth === 0) return src.slice(m.index, i + 1);
  }
  throw new Error("unbalanced braces in " + name);
}

// One page: the real svgicon.js and tierpick.js in a shared scope, the dialog's globals as stand-ins.
function tpPage(over) {
  const doc = { activeElement: null };
  doc.createElement = (t) => new Node(t, doc);
  doc.createElementNS = (ns, t) => doc.createElement(t);
  doc.createTextNode = (t) => new Text(t);
  const pick = doc.createElement("div");
  const seg = doc.createElement("div");
  seg.dataset.value = "box";
  const ws = doc.createElement("input");
  const pdoc = doc.createElement("div"); // #tierpick-doc: the link's own element, a sibling after the radiogroup
  const hostEl = doc.createElement("div"); // #tierpick-host: the picked Host card's lines, a sibling after the radiogroup (R17)
  hostEl.hidden = true;
  const calls = [];
  const box = {
    console, document: doc, window: { HOME_DIR: "/home/u" },
    boxRuntime: "runc", cloneUnavailable: "", desktop: true, profile: clone, cwd: "/home/u/clones/repo",
    seg, pick, pdoc, hostEl, calls,
    $: (id) => (id === "tierpick" ? pick : id === "tierpick-doc" ? pdoc : id === "tierpick-host" ? hostEl : id === "runtime-seg" ? seg : id === "spawn-ws-input" ? ws : null),
    currentProfile: () => box.profile,
    getCwd: () => box.cwd,
    shortPath: (p) => short(p),
    drawerDesktop: () => box.desktop,
    segValue: (el) => (el && el.dataset && el.dataset.value) || "",
    setSegValue: (el, v) => { calls.push(["setSegValue", v]); el.dataset.value = v; },
    setSpawnCwd: (p, s) => { calls.push(["setSpawnCwd", p, s]); box.cwd = p; },
    onSpawnCwdChanged: () => calls.push(["onSpawnCwdChanged"]),
    updateRuntimeWarning: () => calls.push(["updateRuntimeWarning"]),
    syncSpawnCopyLine: () => calls.push(["syncSpawnCopyLine"]),
    syncSpawnPreview: () => calls.push(["syncSpawnPreview"]),
    paintSpawnAcctHint: () => calls.push(["paintSpawnAcctHint"]),
    renderSpawnReach: () => {}, // setSpawnWsCheck repaints the reach box (C-L4); not in `calls`, whose order is pinned
    // app.js's critical-rm row (#342): counted apart from `calls`, whose order the tests below pin.
    critSyncs: 0, syncCritRmRow: () => { box.critSyncs++; },
    // spawnpanel.js's per-kind "this machine's login" pick (#375) and Change (#414): none unless a test gives some (ownlogin.test.js
    // runs the real ones).
    spawnOwnLoginPicked: () => [], spawnOwnLoginReset: () => {}, spawnOwnLoginView: () => null, spawnOwnLoginShown: () => {}, spawnOwnLoginForReach: () => [],
  };
  Object.assign(box, over || {});
  const ctx = vm.createContext(box);
  vm.runInContext(ICON_SRC + "\n" + readStatic("tier.js") + "\n" + readStatic("docslinks.js") + "\n" + readStatic("tierpick.js"), ctx);
  // An object a vm script returns has the vm's own prototypes, which deepStrictEqual refuses: hand back a plain copy.
  const run = (code) => {
    const r = vm.runInContext(code, ctx);
    return r && typeof r === "object" ? JSON.parse(JSON.stringify(r)) : r;
  };
  return { ctx, doc, pick, pdoc, hostEl, seg, ws, calls, run };
}

// tpStartPage: tpPage with what the line under the cards reads (#414 spec 7, Task 13): #tp-start-line, the profile list, and the
// scripts the page loads around tierpick.js (spawnpreview.js's pfKind, copydialog.js's cdStartPlan), bare as the page calls them.
function tpStartPage(over) {
  const pg = tpPage(Object.assign({ profiles: [], reaches: 0 }, over));
  const line = pg.doc.createElement("div");
  line.hidden = true;
  const base = pg.ctx.$;
  pg.ctx.$ = (id) => (id === "tp-start-line" ? line : base(id));
  for (const f of ["spawnpreview.js", "copydialog.js"]) vm.runInContext(readStatic(f), pg.ctx);
  // app.js's own rule for whether a copy can be promised at all (a worktree or a repo at home cannot), over the dialog's verdict.
  vm.runInContext(appFnSrc("spawnCopyPossible"), pg.ctx);
  if (!over || !over.renderSpawnReach) pg.ctx.renderSpawnReach = () => { pg.ctx.reaches++; };
  return Object.assign(pg, { line });
}

// staticFnSrc: one top-level function of a static script, cut by name (a script whose page wiring cannot run here).
function staticFnSrc(file, name) {
  const src = readStatic(file);
  const m = new RegExp("function " + name + "\\s*\\(").exec(src);
  assert.ok(m, name + " not found in " + file);
  const open = src.indexOf("{", src.indexOf(")", m.index));
  let depth = 0;
  for (let i = open; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}" && --depth === 0) return src.slice(m.index, i + 1);
  }
  throw new Error("unbalanced braces in " + name);
}

// tpReachPage: tpStartPage with the real "What it gets" box (spawnpanel.js renderSpawnReach and paintReachRows over spawnpreview.js's
// reachRows and reachSummary), so a test reads what the box says next to the line.
// A node whose append takes strings, as the DOM's does (paintReachRows appends text parts).
class StrNode extends Node {
  append(...cs) { super.append(...cs.map((c) => (typeof c === "string" ? new Text(c) : c))); }
}
function tpReachPage(over) {
  const reach = new StrNode("div");
  const acctRow = new Node("div");
  acctRow.hidden = true;
  const pg = tpStartPage(Object.assign({
    renderSpawnReach: true, // replaced below by the real one
    metaLoaded: true, boxUnavailableReason: "", boxDaemonReason: "", boxNextStep: "", boxInstallUrl: "",
    accountsCache: [], awscEntries: [], stEntries: [], spawnCreds: null, bundleImports: [],
    mobileActive: (w) => Number(w) <= 700, spawnPhoneGitRepo: () => "",
    accHoldsCredentials: () => false, spawnMCPFetch: () => null, // the left-out MCP preview (#409) is not asked here
    spawnLibFetch: () => ({}), // nor the library preview (Task 21): answered, with nothing
  }, over));
  pg.ctx.window.innerWidth = 1280;
  pg.doc.createElement = (t) => new StrNode(t, pg.doc);
  // The reach's lazy page deps (spawnDep: workhome.js, sessionrow.js, profileview.js ...) come from the static files by name.
  pg.ctx.require = (f) => require(path.join(STATIC, f));
  const base = pg.ctx.$;
  pg.ctx.$ = (id) => (id === "spawn-reach" ? reach : id === "spawn-account-row" ? acctRow : base(id));
  vm.runInContext(["spawnPanelEl", "spawnCurrentTier", "spawnGateInput", "renderSpawnReach", "paintReachRows"].map((n) => staticFnSrc("spawnpanel.js", n)).join("\n"), pg.ctx);
  return Object.assign(pg, { reach });
}

// The cards are div[role=radio] (R17: Change and its radios must not sit inside a button), the radiogroup's only children.
const cardsOf = (pg) => pg.pick.querySelectorAll("div.tp");
const hasClass = (n, c) => n.className.split(/\s+/).includes(c);

test("renderTierPick draws three cards, the pick checked, a disabled card with its reason as its one line", () => {
  const pg = tpPage({ profile: bound, cwd: "/home/u/repo" });
  pg.run("renderTierPick()");
  const cards = cardsOf(pg);
  assert.strictEqual(cards.length, 3);
  assert.deepStrictEqual(cards.map((c) => c.attrs.role), ["radio", "radio", "radio"]);
  assert.deepStrictEqual(cards.map((c) => c.attrs["aria-checked"]), ["true", "false", "false"]);
  assert.strictEqual(pg.pick.dataset.value, "box");
  const host = cards[2];
  assert.ok(hasClass(host, "tp-host"));
  assert.strictEqual(host.attrs["aria-disabled"], "true");
  assert.strictEqual(host.tabIndex, -1, "a disabled card is out of the tab order, as a disabled button was");
  assert.ok(!host.onclick && !host.onkeydown, "and nothing picks it");
  assert.ok(hasClass(host, "dis"));
  assert.strictEqual(host.title, "This profile has credential bindings (AWS sandbox, GitHub), so it runs only in a box.");
  assert.strictEqual(host.querySelector(".tp-l").textContent, "This profile has credential bindings (AWS sandbox, GitHub), so it runs only in a box.");
  assert.strictEqual(host.querySelectorAll(".tp-why").length, 0, "no lock row: the reason is the line");
  assert.strictEqual(pg.pick.querySelectorAll(".tp-vm").length, 0);
  assert.ok(hasClass(cards[0], "on"));
  // the clone card is disabled too: this profile has no clone setup
  assert.strictEqual(cards[1].attrs["aria-disabled"], "true");
  assert.strictEqual(cards[1].querySelector(".tp-l").textContent, "This project has no private-copy setup (Settings ⚙ › project › Folder).");
  assert.strictEqual(cards[1].querySelectorAll(".tp-why").length, 0);
});

test("renderTierPick draws the card text: title, the default tag, one line (with code), the icon and the radio", () => {
  const pg = tpPage({ profile: { ...clone, auto_return: true } });
  pg.run("renderTierPick()");
  assert.strictEqual(pg.pick.dataset.value, "clone", "a clone profile at its clone dir pre-selects the clone card");
  const [box, cl, host] = cardsOf(pg);
  assert.strictEqual(box.querySelector(".tp-n").textContent, "Box · in place");
  assert.strictEqual(cl.querySelector(".tp-n").textContent, "Box · clone", "the tag is not part of the name");
  assert.strictEqual(cl.querySelector(".tp-dflt").textContent, "default");
  assert.strictEqual(box.querySelectorAll(".tp-dflt").length, 0);
  assert.strictEqual(host.querySelector(".tp-n").textContent, "Host · not contained");
  for (const c of [box, cl, host]) {
    assert.strictEqual(c.querySelectorAll(".tp-rb").length, 1);
    assert.strictEqual(c.querySelectorAll(".tp-l").length, 1, "one line per card");
    assert.strictEqual(c.querySelectorAll(".tp-k").length + c.querySelectorAll(".tp-v").length + c.querySelectorAll(".tp-d").length, 0, "the key/value rows are gone");
    const ic = c.querySelector(".tp-i");
    assert.ok(ic);
    const svg = ic.children[0];
    assert.strictEqual(svg.tag, "svg");
    assert.strictEqual(svg.attrs.viewBox, "0 0 24 24");
    assert.strictEqual(svg.attrs["stroke-width"], "2");
  }
  assert.strictEqual(box.querySelector(".tp-l").textContent, "A git repo boxes as a private copy.", "in place means the repo the copy is of, which is git");
  assert.strictEqual(cl.querySelector(".tp-l").textContent, "Works on its own copy; your folder is not touched. Work comes home as box/<branch>.");
  assert.strictEqual(cl.querySelector(".tp-l code").textContent, "box/<branch>");
  assert.strictEqual(host.querySelector(".tp-l").textContent, "Edits your folder live, as you, with your whole account.");
  assert.strictEqual(host.attrs["aria-disabled"], undefined);
  assert.strictEqual(host.tabIndex, 0);
  assert.strictEqual(typeof cl.onclick, "function", "a card's pick is its onclick");
  assert.strictEqual(typeof cl.onkeydown, "function", "and Space or Enter on it");
  assert.ok(!box.onclick && !box.onkeydown, "a card that is off picks nothing");
  const inPlace = tpPage({ profile: plain, cwd: "/home/u/notes" });
  inPlace.run("renderTierPick()");
  assert.strictEqual(cardsOf(inPlace)[0].querySelector(".tp-l").textContent, "Edits your folder live; the rest of the machine is hidden.");
});

// R17: the Host lines are the Host card's lower half, drawn in #tierpick-host right after the radiogroup (the Host card is its last
// card), so Change and its radios are never inside a radio. The card says it is joined (tp-joined) so the two draw as one card.
test("the Host lines are drawn under the Host card only when it is picked", () => {
  const p = { name: "work", runtime: "box", aws_connections: ["staging-read"], github_owners: ["acme"], tokens: ["grafana-prod"],
    host_keeps: ["GH_TOKEN secret"], host_drops: ["context paths"] };
  const pg = tpPage({ profile: p, cwd: "/home/u/w", awscEntries: [{ name: "staging-read" }] });
  pg.run("renderTierPick()");
  assert.strictEqual(pg.pick.dataset.value, "box");
  assert.strictEqual(pg.hostEl.hidden, true, "Box picked: the Host card shows its one line only");
  assert.strictEqual(pg.hostEl.children.length, 0);
  assert.ok(!hasClass(cardsOf(pg)[2], "tp-joined"));
  pg.run('tierPick("host")');
  assert.strictEqual(pg.pick.dataset.value, "host");
  assert.strictEqual(pg.hostEl.hidden, false);
  const ls = pg.hostEl.querySelectorAll(".tp-host-l").map((n) => n.textContent);
  assert.deepStrictEqual(ls, [
    "Credentials are the default, not a limit; your shell's rc files can override them.",
    "Uses: AWS staging-read · GitHub the project's binding · token grafana-prod · secret GH_TOKEN",
    "Left out on Host: context paths.",
  ]);
  assert.strictEqual(pg.pick.querySelectorAll(".tp-host-l").length, 0, "never inside the radiogroup");
  assert.ok(hasClass(cardsOf(pg)[2], "tp-joined"), "the Host card joins its lines");
  assert.strictEqual(pg.hostEl.querySelectorAll("button").length, 0, "no Change without a choice to make (spawnOwnLoginView null)");
  pg.run('tierPick("box")');
  assert.strictEqual(pg.hostEl.hidden, true, "back on Box the lines go");
  assert.strictEqual(pg.hostEl.children.length, 0);
  assert.ok(!hasClass(cardsOf(pg)[2], "tp-joined"));
  // A bare Host profile: the credentials line only.
  const bare = tpPage({ profile: { name: "sh", runtime: "host" }, cwd: "/home/u/x" });
  bare.run("renderTierPick()");
  assert.deepStrictEqual(bare.hostEl.querySelectorAll(".tp-host-l").map((n) => n.textContent),
    ["Credentials are the default, not a limit; your shell's rc files can override them."]);
  // No box layer: nothing under the cards either.
  bare.ctx.boxRuntime = "";
  bare.run("renderTierPick()");
  assert.strictEqual(bare.hostEl.hidden, true);
  assert.strictEqual(bare.hostEl.children.length, 0);
});

test("the Host card's Uses line draws a full-access connection in the danger tone, and never in a disabled Host card", () => {
  const p = { name: "w", runtime: "host", aws_connections: ["prod-admin", "staging-read"] };
  const pg = tpPage({ profile: p, cwd: "/home/u/w", awscEntries: [{ name: "prod-admin", full_access: true }, { name: "staging-read" }] });
  pg.run("renderTierPick()");
  const uses = pg.hostEl.querySelectorAll(".tp-host-l")[1];
  assert.strictEqual(uses.textContent, "Uses: AWS prod-admin (full access) · AWS staging-read");
  const danger = uses.querySelectorAll(".tone-danger");
  assert.deepStrictEqual(danger.map((n) => n.textContent), ["AWS prod-admin (full access)"]);
  const blocked = tpPage({ profile: { ...p, host_block: "it runs only in a box" }, cwd: "/home/u/w", boxRuntime: "runc" });
  blocked.run('tierPick("host")');
  assert.strictEqual(blocked.hostEl.hidden, true);
  assert.strictEqual(blocked.hostEl.querySelectorAll(".tp-host-l").length, 0);
});

test("the preselected card's tag reads default", () => {
  const pg = tpPage({ profile: plain, cwd: "/home/u/x" });
  pg.run("renderTierPick()");
  const tags = pg.pick.querySelectorAll(".tp-dflt");
  assert.strictEqual(tags.length, 1);
  assert.strictEqual(tags[0].textContent, "default");
  assert.ok(hasClass(cardsOf(pg)[0], "on"));
});

test("renderTierPick: a stopped VM adds the VM line on the two Box cards, and a redraw starts from scratch", () => {
  const pg = tpPage();
  pg.run("tierVmStopped = true; renderTierPick()");
  const vms = pg.pick.querySelectorAll(".tp-vm");
  assert.strictEqual(vms.length, 2);
  assert.strictEqual(vms[0].textContent, "Box VM is stopped; starting it takes about a minute.");
  pg.run("renderTierPick()");
  assert.strictEqual(pg.pick.querySelectorAll(".tp-l").length, 3, "3 cards, each with one line");
  assert.strictEqual(pg.pick.querySelectorAll("div.tp").length, 3);
});

test("renderTierPick draws nothing without a box layer, and spawnWhere is {}", () => {
  const pg = tpPage({ boxRuntime: "" });
  pg.run("renderTierPick()");
  assert.strictEqual(pg.pick.children.length, 0);
  assert.deepStrictEqual(pg.run("spawnWhere()"), {});
  const none = tpPage({ boxRuntime: "", desktop: false });
  none.seg.dataset.value = "host";
  assert.deepStrictEqual(none.run("spawnWhere()"), {}, "no box layer: nothing about the tier is sent, on the phone too");
  const bare = tpPage({ $: () => null });
  assert.doesNotThrow(() => bare.run("renderTierPick()"));
});

test("renderTierPick without a box layer clears the cards and the value it left", () => {
  const pg = tpPage();
  pg.run("renderTierPick()");
  assert.strictEqual(pg.pick.dataset.value, "clone");
  assert.strictEqual(pg.pick.children.length, 3);
  pg.ctx.boxRuntime = "";
  pg.run("renderTierPick()");
  assert.strictEqual(pg.pick.dataset.value, "");
  assert.strictEqual(pg.pick.children.length, 0);
  assert.deepStrictEqual(pg.run("spawnWhere()"), {});
  const bare = tpPage({ boxRuntime: "", $: () => null });
  assert.doesNotThrow(() => bare.run("renderTierPick()"));
});

test("spawnWhere reads the cards on the desktop and the seg on the phone", () => {
  const pg = tpPage();
  pg.pick.dataset.value = "clone";
  assert.deepStrictEqual(pg.run("spawnWhere()"), { runtime: "box", clone: true });
  pg.pick.dataset.value = "host";
  assert.deepStrictEqual(pg.run("spawnWhere()"), { runtime: "host", clone: false });
  pg.ctx.desktop = false;
  pg.seg.dataset.value = "host";
  const w = pg.run("spawnWhere()");
  assert.deepStrictEqual(w, { runtime: "host" });
  assert.strictEqual("clone" in w, false, "the phone never sends clone");
  pg.seg.dataset.value = "";
  assert.deepStrictEqual(pg.run("spawnWhere()"), {});
});

test("picking in place at the clone dir moves the workspace to the repo", () => {
  const pg = tpPage();
  pg.run('tierPick("clone")');
  assert.strictEqual(pg.calls.filter((c) => c[0] === "setSpawnCwd").length, 0);
  assert.strictEqual(pg.calls.filter((c) => c[0] === "onSpawnCwdChanged").length, 0);
  pg.calls.length = 0;
  pg.run('tierPick("box")');
  assert.deepStrictEqual(pg.calls.filter((c) => c[0] === "setSpawnCwd"), [["setSpawnCwd", "/home/u/repo", ""]]);
  assert.strictEqual(pg.calls.filter((c) => c[0] === "onSpawnCwdChanged").length, 1);
  assert.strictEqual(pg.pick.dataset.value, "box");
  // not at the clone dir: the workspace stays
  const other = tpPage({ cwd: "/home/u/else" });
  other.run('tierPick("box")');
  assert.strictEqual(other.calls.filter((c) => c[0] === "setSpawnCwd").length, 0);
  // a profile with no clone_of: the same
  const plainPg = tpPage({ profile: plain, cwd: "/home/u/clones/repo" });
  plainPg.run('tierPick("host")');
  assert.strictEqual(plainPg.calls.filter((c) => c[0] === "setSpawnCwd").length, 0);
});

test("picking clone again at the repo moves the workspace back to the clone dir", () => {
  const sets = (pg) => pg.calls.filter((c) => c[0] === "setSpawnCwd");
  const pg = tpPage();
  pg.run('tierPick("host")');
  assert.deepStrictEqual(sets(pg), [["setSpawnCwd", "/home/u/repo", ""]]);
  pg.calls.length = 0;
  pg.run('tierPick("clone")');
  assert.deepStrictEqual(sets(pg).pop(), ["setSpawnCwd", "/home/u/clones/repo", ""]);
  assert.strictEqual(sets(pg).length, 1);
  assert.strictEqual(pg.calls.filter((c) => c[0] === "onSpawnCwdChanged").length, 1);
  // an unrelated folder: nothing moves
  const other = tpPage({ cwd: "/home/u/else" });
  other.run('tierPick("clone")');
  assert.strictEqual(sets(other).length, 0);
  // a clone dir that is the repo: nothing to move, no loop
  const same = tpPage({ profile: { name: "c", clone_of: "/home/u/repo", default_cwd: "/home/u/repo" }, cwd: "/home/u/repo" });
  same.ctx.onSpawnCwdChanged = () => { same.calls.push(["onSpawnCwdChanged"]); same.run("renderTierPick()"); };
  same.run('tierPick("clone")');
  assert.strictEqual(sets(same).length, 0);
  // the conversion case does not move
  const conv = tpPage({ cwd: "/home/u/repo" });
  conv.run("tierConvert = () => true");
  conv.ctx.$ = (id) => (id === "spawn" ? { requestSubmit() {} } : id === "tierpick" ? conv.pick : id === "runtime-seg" ? conv.seg : null);
  conv.run('tierPick("clone")');
  assert.strictEqual(sets(conv).length, 0);
});

test("a render ending on clone does not move the workspace while typing; a click does", () => {
  const sets = (pg) => pg.calls.filter((c) => c[0] === "setSpawnCwd");
  const pg = tpPage({ cwd: "/home/u/repo" });
  pg.doc.activeElement = pg.ws;
  pg.run("renderTierPick()");
  assert.strictEqual(pg.pick.dataset.value, "clone");
  assert.strictEqual(sets(pg).length, 0, "focused field: no passive move");
  pg.run('tierPick("clone")');
  assert.deepStrictEqual(sets(pg), [["setSpawnCwd", "/home/u/clones/repo", ""]]);
  // unfocused render: moves, and does not loop through the redraw
  const un = tpPage({ cwd: "/home/u/repo" });
  un.ctx.onSpawnCwdChanged = () => { un.calls.push(["onSpawnCwdChanged"]); un.run("renderTierPick()"); };
  un.run("renderTierPick()");
  assert.deepStrictEqual(sets(un), [["setSpawnCwd", "/home/u/clones/repo", ""]]);
});

test("a card pick mirrors the seg and a seg pick moves the cards", () => {
  const pg = tpPage();
  pg.run('tierPick("clone")');
  assert.deepStrictEqual(pg.calls.filter((c) => c[0] === "setSegValue").pop(), ["setSegValue", "box"]);
  const seq = pg.calls.map((c) => c[0]);
  for (const n of ["updateRuntimeWarning", "syncSpawnCopyLine", "syncSpawnPreview"]) assert.ok(seq.includes(n), n);
  const h = tpPage({ profile: plain, cwd: "/home/u/else" });
  h.run('tierPick("host")');
  assert.deepStrictEqual(h.calls.filter((c) => c[0] === "setSegValue").pop(), ["setSegValue", "host"]);
  assert.strictEqual(h.pick.dataset.value, "host");
  h.calls.length = 0;
  h.run('tierSegChanged("box")');
  assert.strictEqual(h.pick.dataset.value, "box");
  h.run('tierSegChanged("host")');
  assert.strictEqual(h.pick.dataset.value, "host");
  assert.ok(h.calls.some((c) => c[0] === "updateRuntimeWarning"));
});

test("tierSegChanged: Host to Host, Box keeps a clone card", () => {
  const pg = tpPage({ profile: Object.assign({}, clone, { runtime: "box" }) });
  pg.run('tierPick("clone")');
  pg.run('tierSegChanged("box")');
  assert.strictEqual(pg.pick.dataset.value, "clone");
  pg.run('tierSegChanged("host")');
  assert.strictEqual(pg.pick.dataset.value, "host");
  pg.run('tierSegChanged("box")');
  assert.strictEqual(pg.pick.dataset.value, "box");
});

test("a duplicate keeps its card", () => {
  const pg = tpPage({ cwd: "/home/u/notes" });
  pg.run('tierApplyRuntime("box", false)');
  assert.strictEqual(pg.pick.dataset.value, "box");
  pg.ctx.cwd = "/home/u/clones/repo";
  pg.run('tierApplyRuntime("box", false)');
  assert.strictEqual(pg.pick.dataset.value, "clone", "in place is off at the clone dir");
  pg.run('tierApplyRuntime("box", true)');
  assert.strictEqual(pg.pick.dataset.value, "clone");
  pg.run('tierApplyRuntime("host", false)');
  assert.strictEqual(pg.pick.dataset.value, "host");
  pg.run('tierApplyRuntime("", false)');
  assert.strictEqual(pg.pick.dataset.value, "clone", "nothing asked: the pre-selection");
  const b = tpPage({ profile: bound, cwd: "/home/u/repo" });
  b.run('tierApplyRuntime("host", false)');
  assert.strictEqual(b.pick.dataset.value, "box", "an unavailable card still falls back");
});

test("a duplicate repaints the account hint after its card is applied", () => {
  const pg = tpPage();
  pg.run('tierApplyRuntime("host", false)');
  const names = pg.calls.map((c) => c[0]);
  assert.ok(names.includes("paintSpawnAcctHint"), "tierApplyRuntime calls paintSpawnAcctHint");
  assert.strictEqual(pg.pick.dataset.value, "host", "the hint reads the card, so the card is drawn first");
});

test("a profile change forgets the pick", () => {
  const pg = tpPage({ profile: plain, cwd: "/home/u/else" });
  pg.run('tierPick("host")');
  assert.strictEqual(pg.pick.dataset.value, "host");
  pg.run("tierReset(); renderTierPick()");
  assert.strictEqual(pg.pick.dataset.value, "box");
  // syncRuntimeField, cut from app.js: buildSeg with tierSegChanged, then tierReset and renderTierPick, before updateRuntimeWarning
  const order = [];
  const ctx = vm.createContext({
    boxRuntime: "runc",
    $: (id) => ({ style: {}, id }),
    window: { HOME_DIR: "/home/u" }, getCwd: () => "/home/u/x",
    currentProfile: () => ({}), spawnRuntimeDefault: (...a) => { ctx.defaultArgs = a; return "box"; }, runtimeSegChoices: () => [],
    buildSeg: (el, ch, v, cb) => { order.push("buildSeg"); ctx.cb = cb; },
    tierSegChanged: function tierSegChanged() {}, tierReset: () => order.push("tierReset"), spawnOwnLoginReset: () => order.push("spawnOwnLoginReset"),
    renderTierPick: () => order.push("renderTierPick"), updateRuntimeWarning: () => order.push("updateRuntimeWarning"),
  });
  vm.runInContext(appFnSrc("syncRuntimeField"), ctx);
  vm.runInContext("syncRuntimeField()", ctx);
  assert.deepStrictEqual(order, ["buildSeg", "tierReset", "spawnOwnLoginReset", "renderTierPick", "updateRuntimeWarning"]);
  assert.strictEqual(ctx.cb, ctx.tierSegChanged);
  // the seg opens on the rule's answer for the form's folder, with the home that expands ~
  assert.deepStrictEqual(ctx.defaultArgs, [{}, "runc", "/home/u/x", "/home/u"]);
});

test("applySpawnPrefill chooses the duplicate's card right after the seg, and nothing after it resets the card", () => {
  const src = appFnSrc("applySpawnPrefill");
  assert.match(src, /setSegValue\(seg, pf\.runtime\);\s*tierApplyRuntime\(pf\.runtime, pf\.clone\);/);
  assert.doesNotMatch(src, /syncRuntimeField|tierReset/);
});

test("only spawnWhere reads #runtime-seg", () => {
  const hits = [];
  for (const f of fs.readdirSync(STATIC).filter((n) => n.endsWith(".js"))) {
    const src = readStatic(f);
    const re = /segValue\(\$\("runtime-seg"\)\)/g;
    for (let m; (m = re.exec(src)); ) hits.push([f, m.index]);
  }
  assert.strictEqual(hits.length, 1, JSON.stringify(hits));
  assert.strictEqual(hits[0][0], "tierpick.js");
  const src = readStatic("tierpick.js");
  const fnAt = src.indexOf("function spawnWhere");
  assert.ok(fnAt > 0 && hits[0][1] > fnAt);
  assert.ok(!src.slice(fnAt, hits[0][1]).includes("\n}\n"), "inside spawnWhere");
});

test("the submit sends spawnWhere and the clone dir only for a clone", () => {
  const src = readStatic("app.js");
  const at = src.indexOf('$("spawn").addEventListener("submit"');
  assert.ok(at > 0);
  const body = src.slice(at, src.indexOf("spawnSession(req", at));
  assert.match(body, /const w = spawnWhere\(\);/);
  const call = body.slice(body.indexOf("spawnPayload({"));
  assert.match(call, /runtime: w\.runtime \|\| "", clone: w\.clone/);
  assert.match(call, /cwd: spawnCwdFor\(w\)/);
  const pg = tpPage({ cwd: "/home/u/else" });
  assert.strictEqual(pg.run("spawnCwdFor({ runtime: 'box', clone: true })"), "/home/u/clones/repo");
  assert.strictEqual(pg.run("spawnCwdFor({ runtime: 'box', clone: false })"), "/home/u/else");
  assert.strictEqual(pg.run("spawnCwdFor({})"), "/home/u/else");
  const np = tpPage({ profile: plain, cwd: "/home/u/else" });
  assert.strictEqual(np.run("spawnCwdFor({ runtime: 'box', clone: true })"), "/home/u/else", "no default_cwd: the workspace");
});

test("syncSpawnCopyLine is hidden for an in place pick, on the desktop only", () => {
  assert.match(readStatic("spawnpanel.js"), /drawerDesktop\(\) && spawnWhere\(\)\.clone === false/);
});

test("tierpick.js loads after spawnpanel.js and before app.js; the cards are hidden at base", () => {
  const html = readStatic("index.html");
  const at = (s) => html.indexOf('<script src="' + s + '"></script>');
  assert.ok(at("/spawnpanel.js") > 0 && at("/tierpick.js") > at("/spawnpanel.js") && at("/app.js") > at("/tierpick.js"));
  assert.match(html, /<div class="tierpick" id="tierpick" role="radiogroup" aria-label="Where it runs" data-value=""><\/div>/);
  assert.match(html, /<label><span class="tp-lbl-ph">Containment<\/span><span class="tp-lbl">Where it runs<\/span><\/label>/);
  // a rule outside any @media: blank the media blocks by brace depth
  const css = readStatic("app.css");
  let flat = "", depth = 0, mediaAt = 0;
  for (let i = 0; i < css.length; i++) {
    const ch = css[i];
    if (ch === "{") {
      depth++;
      if (!mediaAt && /@media[^{}]*$/.test(css.slice(Math.max(0, i - 200), i))) mediaAt = depth;
    }
    if (!mediaAt) flat += ch;
    if (ch === "}") {
      if (mediaAt && depth === mediaAt) mediaAt = 0;
      depth--;
    }
  }
  assert.match(flat, /#tierpick,[^{}]*\{\s*display:\s*none;?\s*\}/);
});

test("in place at the clone dir moves the workspace without a click: clone unavailable, desktop only", () => {
  const over = { cloneUnavailable: "clone mode needs git 2.40" };
  const pg = tpPage(over);
  pg.run("renderTierPick()");
  assert.deepStrictEqual(pg.calls.filter((c) => c[0] === "setSpawnCwd"), [["setSpawnCwd", "/home/u/repo", ""]]);
  assert.strictEqual(pg.calls.filter((c) => c[0] === "onSpawnCwdChanged").length, 1);
  assert.strictEqual(pg.pick.dataset.value, "box");
  // the phone moves nothing
  const ph = tpPage(Object.assign({ desktop: false }, over));
  ph.run("renderTierPick()");
  assert.strictEqual(ph.calls.filter((c) => c[0] === "setSpawnCwd").length, 0);
  assert.strictEqual(ph.calls.filter((c) => c[0] === "onSpawnCwdChanged").length, 0);
  // the clone card showing: nothing to move
  const ok = tpPage();
  ok.run("renderTierPick()");
  assert.strictEqual(ok.calls.filter((c) => c[0] === "setSpawnCwd").length, 0);
});

test("typing in the workspace field is not moved out of the clone dir; a click and an unfocused render still move", () => {
  const over = { cloneUnavailable: "clone mode needs git 2.40" };
  const pg = tpPage(over);
  pg.doc.activeElement = pg.ws;
  pg.run("renderTierPick()");
  assert.strictEqual(pg.calls.filter((c) => c[0] === "setSpawnCwd").length, 0, "focused field: no passive move");
  assert.strictEqual(pg.pick.dataset.value, "box");
  // an explicit click still moves, focused or not
  pg.run('tierPick("box")');
  assert.deepStrictEqual(pg.calls.filter((c) => c[0] === "setSpawnCwd"), [["setSpawnCwd", "/home/u/repo", ""]]);
  // another element focused, or no activeElement at all (fakedom): the passive move runs
  const other = tpPage(over);
  other.doc.activeElement = other.pick;
  other.run("renderTierPick()");
  assert.strictEqual(other.calls.filter((c) => c[0] === "setSpawnCwd").length, 1);
  const none = tpPage(over);
  delete none.doc.activeElement;
  none.run("renderTierPick()");
  assert.strictEqual(none.calls.filter((c) => c[0] === "setSpawnCwd").length, 1, "undefined activeElement is guarded");
});

test("the move to the repo ends, and the redraw it triggers shows the card of the new folder", () => {
  // the real onSpawnCwdChanged redraws the cards; so does a clone_of that equals the clone dir must not loop
  const pg = tpPage({ cloneUnavailable: "clone mode needs git 2.40" });
  pg.ctx.onSpawnCwdChanged = () => { pg.calls.push(["onSpawnCwdChanged"]); pg.run("renderTierPick()"); };
  pg.run("renderTierPick()");
  assert.strictEqual(pg.calls.filter((c) => c[0] === "setSpawnCwd").length, 1);
  assert.strictEqual(pg.pick.dataset.value, "box");
  assert.strictEqual(pg.ctx.cwd, "/home/u/repo");
  assert.strictEqual(pg.pick.querySelectorAll("div.tp").length, 3, "one set of cards");
  const same = tpPage({ profile: { name: "c", clone_of: "/home/u/repo", default_cwd: "/home/u/repo" }, cwd: "/home/u/repo", cloneUnavailable: "no" });
  same.ctx.onSpawnCwdChanged = () => { same.calls.push(["onSpawnCwdChanged"]); same.run("renderTierPick()"); };
  same.ctx.setSpawnCwd = (p) => { same.calls.push(["setSpawnCwd", p]); };
  same.run("renderTierPick()");
  assert.strictEqual(same.calls.filter((c) => c[0] === "setSpawnCwd").length, 0, "a clone dir that is the repo has nothing to move, and does not loop");
});

test("in place on a project with its own copy never sends the folder back and forth between the repo and the copy", () => {
  // The page as it runs: every move of the folder clears the answer, redraws and asks the server, which names a repo for the repo, and
  // for the copy only once it is made (`made`).
  const page = (over, made) => {
    const pg = tpPage(Object.assign({ spawnWsCheck: null }, over));
    const asks = [];
    pg.ctx.onSpawnCwdChanged = () => pg.run("renderTierPick()");
    pg.ctx.setSpawnCwd = (p) => { pg.ctx.cwd = p; pg.ctx.spawnWsCheck = null; asks.push(p); };
    const answer = () => {
      let n = 0;
      for (; asks.length && n < 10; n++) {
        const p = asks.pop();
        asks.length = 0;
        pg.ctx.spawnWsCheck = { path: p, git_repo: p === "/home/u/repo" || made ? p : "" };
        pg.run("renderTierPick()");
      }
      return n;
    };
    return Object.assign(pg, { asks, answer });
  };
  const pg = page();
  pg.run("renderTierPick()");
  const box = cardsOf(pg)[0];
  assert.strictEqual(box.attrs["aria-disabled"], "true", "off before a click, not after a trip to the repo");
  assert.ok(!box.onclick);
  // A pick that comes without a click on the card (a Duplicate, the phone's seg before the window widened).
  pg.run('tierApplyRuntime("box", false)');
  assert.strictEqual(pg.answer(), 0, "the folder does not move");
  assert.strictEqual(pg.pick.dataset.value, "clone");
  assert.strictEqual(pg.ctx.cwd, "/home/u/clones/repo");
  // Host still moves to the repo, once, and stays there.
  pg.run('tierPick("host")');
  assert.strictEqual(pg.answer(), 1);
  assert.strictEqual(pg.pick.dataset.value, "host");
  assert.strictEqual(pg.ctx.cwd, "/home/u/repo");
  // Back to the copy: one move.
  pg.run('tierPick("clone")');
  assert.strictEqual(pg.answer(), 1);
  assert.strictEqual(pg.pick.dataset.value, "clone");
  assert.strictEqual(pg.ctx.cwd, "/home/u/clones/repo");
  // The copy is made: in place is off by its own check, and a Duplicate that lands on the repo first settles on the copy.
  const made = page({}, true);
  made.ctx.setSpawnCwd("/home/u/repo");
  made.run('tierApplyRuntime("box", false)');
  assert.ok(made.answer() <= 2);
  assert.strictEqual(made.pick.dataset.value, "clone");
  assert.strictEqual(made.ctx.cwd, "/home/u/clones/repo");
  // Private copies off on this instance: one move to the repo, then no card, and Start waits.
  const off = page({ cloneUnavailable: "clone mode needs git 2.40" });
  off.run("renderTierPick()");
  assert.strictEqual(off.answer(), 1);
  assert.strictEqual(off.pick.dataset.value, "");
  assert.notStrictEqual(off.run("tierBlock()"), "");
});

test("a seg tap on Box keeps the clone card the cards showed", () => {
  const pg = tpPage();
  pg.run("renderTierPick()");
  assert.strictEqual(pg.pick.dataset.value, "clone", "pre-selected, nothing picked");
  pg.run('tierSegChanged("box")');
  assert.strictEqual(pg.pick.dataset.value, "clone");
  pg.run('tierSegChanged("host")');
  assert.strictEqual(pg.pick.dataset.value, "host");
});

test("on the desktop the seg follows the cards, so a resize submits what was shown", () => {
  const blocked = { name: "x", runtime: "host", host_block: "this profile has credential bindings (AWS sandbox), so it runs only in a box" };
  const pg = tpPage({ profile: blocked, cwd: "/home/u/else" });
  pg.seg.dataset.value = "host";
  pg.run("renderTierPick()");
  assert.deepStrictEqual(pg.calls.filter((c) => c[0] === "setSegValue"), [["setSegValue", "box"]]);
  assert.strictEqual(pg.seg.dataset.value, "box");
  assert.strictEqual(pg.pick.dataset.value, "box");
  // a seg already in step is left alone
  pg.calls.length = 0;
  pg.run("renderTierPick()");
  assert.strictEqual(pg.calls.filter((c) => c[0] === "setSegValue").length, 0);
  // crossing the breakpoint now submits Box
  pg.ctx.desktop = false;
  assert.deepStrictEqual(pg.run("spawnWhere()"), { runtime: "box" });
  // the phone: renderTierPick leaves the seg alone
  const ph = tpPage({ profile: blocked, cwd: "/home/u/else", desktop: false });
  ph.seg.dataset.value = "host";
  ph.run("renderTierPick()");
  assert.strictEqual(ph.calls.filter((c) => c[0] === "setSegValue").length, 0);
  assert.strictEqual(ph.seg.dataset.value, "host");
});

test("tier cards draw ICON_LOCKED tier glyphs", () => {
  const pg = tpPage({ profile: bound, cwd: "/home/u/repo" });
  pg.run("renderTierPick()");
  const cards = cardsOf(pg);
  assert.deepStrictEqual(cards.map((c) => c.querySelector(".tp-i").children[0].attrs["data-icon"]), ["box", "copy", "triangle-alert"]);
  for (const c of cards) {
    const svg = c.querySelector(".tp-i").children[0];
    assert.strictEqual(svg.attrs.width, "14");
    assert.ok(svg.attrs.class.split(" ").includes("ui-icon"));
  }
  // a disabled card says its reason as its line: no lock row under it any more
  assert.strictEqual(cards[2].querySelectorAll(".tp-why").length, 0);
  assert.strictEqual(cards[2].querySelectorAll("[data-icon=\"lock\"]").length, 0);
  const src = readStatic("tierpick.js");
  for (const gone of ["TP_ICONS", "TP_LOCK_ICON", "tierIcon"]) assert.ok(!src.includes(gone), gone + " is gone");
});

test("claudemark.js exports only claudeKindOf", () => {
  const mod = require("../static/claudemark.js");
  assert.deepStrictEqual(Object.keys(mod), ["claudeKindOf"]);
  assert.ok(!readStatic("claudemark.js").includes("CLAUDE_MARK_D"), "the path lives in icons.js only");
  assert.ok(readStatic("claudemark.js").includes("docs/ICONS.md"), "the trademark note points to docs/ICONS.md");
  const ctx = vm.createContext({});
  vm.runInContext(readStatic("claudemark.js"), ctx);
  assert.strictEqual(vm.runInContext("claudeKindOf({ claude: true })", ctx), true);
  assert.strictEqual(vm.runInContext("claudeKindOf({ claude: 1 })", ctx), false);
  assert.strictEqual(vm.runInContext("claudeKindOf(null)", ctx), false);
});

test("claudemark.js loads between spawnpanel.js and tierpick.js", () => {
  const html = readStatic("index.html");
  const at = (s) => html.indexOf('<script src="' + s + '"></script>');
  assert.ok(at("/spawnpanel.js") > 0 && at("/claudemark.js") > at("/spawnpanel.js") && at("/tierpick.js") > at("/claudemark.js"));
});

// --- the account hint under the account row (Task 5) ---------------------------------------------------------------

function acctPage(over) {
  const pg = tpPage();
  const doc = pg.doc;
  const hint = doc.createElement("div");
  const paste = doc.createElement("div");
  paste.hidden = true;
  const row = doc.createElement("div");
  row.hidden = false;
  const sel = doc.createElement("select");
  sel.value = "default";
  const calls = pg.calls;
  const { spawnAcctHint } = require("../static/spawnpreview.js");
  const { acctChoices } = require("../static/accounts.js");
  const { boxLoginState } = require("../static/boxlogin.js");
  const ctx = pg.ctx;
  Object.assign(ctx, {
    $: (id) => ({ "spawn-acct-hint": hint, "spawn-acct-paste": paste, "spawn-account-row": row, "spawn-account": sel, tierpick: pg.pick, "runtime-seg": pg.seg })[id] || null,
    accountsCache: [{ name: "default", default: true, login_state: "logged_in" }, { name: "claude-box", login_state: "token" }, { name: "work", login_state: "token_locked" }],
    spawnAcctHint, acctChoices, boxLoginState,
    paintSpawnShareHint: () => calls.push(["paintSpawnShareHint"]), // the shared-path line (#410): paintSpawnAcctHint repaints it first; drawn in sharehint-dom.test.js
    // the Task 6 component and the two repaints Save leads to: spies (the component itself is tested in boxlogin-dom.test.js)
    boxLoginMount: (host, opts) => calls.push(["boxLoginMount", host, opts]),
    fetchAccounts: async () => { calls.push(["fetchAccounts"]); },
    paintSpawnAccount: (name) => calls.push(["paintSpawnAccount", name]),
    spawnWhere: () => ({ runtime: "box", clone: false }),
    profile: { name: "claude", box_claude_credential: "no" },
    showSpawnUnlock: (msg, opts) => calls.push(["showSpawnUnlock", msg, opts]),
    closeDialogFromUI: (id) => calls.push(["closeDialogFromUI", id]),
    openSettings: (tab) => calls.push(["openSettings", tab]),
  });
  Object.assign(ctx, over || {});
  vm.runInContext(appFnSrc("spawnAcctPasteClose") + "\n" + appFnSrc("paintSpawnAcctHint"), ctx);
  return Object.assign(pg, { hint, paste, row, sel });
}

test("paintSpawnAcctHint draws Use buttons that switch the account", () => {
  const pg = acctPage();
  pg.run("paintSpawnAcctHint()");
  assert.strictEqual(pg.hint.hidden, false);
  assert.ok(pg.hint.textContent.startsWith("default has no Claude token for boxes. A box will ask you to log in, and that login stays only in that box."), pg.hint.textContent);
  const btns = pg.hint.querySelectorAll("button");
  assert.deepStrictEqual(btns.map((b) => b.textContent), ["Use: claude-box", "Use: work", "Paste a setup-token"]);
  assert.ok(btns.every((b) => hasClass(b, "btn") && hasClass(b, "btn-sm")));
  assert.strictEqual(pg.hint.querySelectorAll("code")[0].textContent, "default");
  // The line is a wrapping flex row: the account and its sentence are ONE item (a span), the buttons are items of their own.
  const items = pg.hint.children;
  assert.deepStrictEqual(items.map((n) => n.tag), ["span", "button", "button", "button"], "one sentence item, then the three buttons");
  assert.strictEqual(items[0].children[0].tag, "code");
  assert.strictEqual(items[0].children[0].textContent, "default");
  assert.ok(items[0].textContent.startsWith("default has no Claude token for boxes. A box will ask you to log in"), items[0].textContent);
  assert.ok(!pg.hint.textContent.includes("Settings"), "the Settings link is gone");
  btns[0].click();
  assert.strictEqual(pg.sel.value, "claude-box");
  assert.ok(pg.calls.some((c) => c[0] === "syncSpawnPreview"));
  assert.strictEqual(pg.hint.hidden, true, "claude-box is not the profile's own account: nothing to warn about");
});

test("paintSpawnAcctHint: the line for any chosen account names it; Paste a setup-token opens the component in place", async () => {
  const pg = acctPage({ accountsCache: [{ name: "default", default: true }] });
  pg.row.hidden = true; // one account: the select is not offered, the chosen account is the profile's own
  pg.run("paintSpawnAcctHint()");
  assert.strictEqual(pg.hint.textContent.indexOf("default has no Claude token for boxes."), 0);
  const btns = pg.hint.querySelectorAll("button");
  assert.deepStrictEqual(btns.map((b) => b.textContent), ["Paste a setup-token"]);
  assert.ok(hasClass(btns[0], "btn") && hasClass(btns[0], "btn-sm"));
  assert.strictEqual(pg.paste.hidden, true, "closed until asked");
  btns[0].click();
  assert.strictEqual(pg.paste.hidden, false);
  const mounts = pg.calls.filter((c) => c[0] === "boxLoginMount");
  assert.strictEqual(mounts.length, 1);
  assert.strictEqual(mounts[0][1], pg.paste, "mounted in the paste host");
  assert.ok(!("rememberFor" in mounts[0][2]) && !("account" in mounts[0][2]), "Start remembers the account; the component picks where the token goes");
  assert.strictEqual(mounts[0][2].forAccount, "default", "the account the line is about");
  await mounts[0][2].onSaved("claude-box");
  assert.deepStrictEqual(pg.calls.filter((c) => c[0] === "fetchAccounts" || c[0] === "paintSpawnAccount"), [["fetchAccounts"], ["paintSpawnAccount", "claude-box"]]);
  mounts[0][2].onCancel();
  assert.strictEqual(pg.paste.hidden, true, "Cancel closes the form");
  assert.strictEqual(pg.paste.children.length, 0);
});

test("paintSpawnAcctHint: an open paste form goes with its field when the account or the project changes", () => {
  const pg = acctPage({ accountsCache: [{ name: "default", default: true, login_state: "logged_in" }, { name: "work", login_state: "logged_in" }] });
  const open = () => pg.hint.querySelectorAll("button").filter((b) => b.textContent === "Paste a setup-token")[0].click();
  const mounts = () => pg.calls.filter((c) => c[0] === "boxLoginMount");
  const changed = (label) => {
    assert.strictEqual(pg.hint.hidden, false, "the new choice has a line of its own: " + label);
    assert.strictEqual(pg.paste.hidden, true, label);
    assert.strictEqual(pg.paste.children.length, 0, "the typed token went with the form: " + label);
  };
  pg.run("paintSpawnAcctHint()");
  open();
  pg.paste.appendChild(pg.doc.createElement("input"));
  pg.sel.value = "work";
  pg.run("paintSpawnAcctHint()");
  changed("another account");
  open();
  assert.strictEqual(mounts().at(-1)[2].forAccount, "work");
  pg.paste.appendChild(pg.doc.createElement("input"));
  pg.ctx.profile = { name: "other", box_claude_credential: "no" };
  pg.run("paintSpawnAcctHint()");
  changed("another project");
});

test("paintSpawnAcctHint: default's locked token on Host says unlocking signs this session in, with Unlock", () => {
  const pg = acctPage({
    accountsCache: [{ name: "default", default: true, login_state: "token_locked", host_login: "ended" }],
    spawnWhere: () => ({ runtime: "host", clone: false }),
    profile: { name: "claude", claude: true, box_claude_credential: "locked" },
  });
  pg.row.hidden = true;
  pg.run("paintSpawnAcctHint()");
  assert.strictEqual(pg.hint.hidden, false);
  assert.strictEqual(pg.hint.children[0].textContent, "Unlock the store and this session signs in with your box token.");
  const unlock = pg.hint.querySelectorAll("button")[0];
  assert.strictEqual(unlock.textContent, "Unlock");
  unlock.click();
  assert.strictEqual(JSON.stringify(pg.calls.filter((c) => c[0] === "showSpawnUnlock")),
    JSON.stringify([["showSpawnUnlock", "Unlock the store and this session signs in with your box token.", { retry: false }]]));
});

test("paintSpawnAcctHint speaks for the chosen account, not only the profile's own", () => {
  const pg = acctPage({ accountsCache: [{ name: "default", default: true, login_state: "logged_in" }, { name: "mine", login_state: "logged_in" }] });
  pg.sel.value = "mine";
  pg.run("paintSpawnAcctHint()");
  assert.strictEqual(pg.hint.hidden, false);
  assert.strictEqual(pg.hint.querySelectorAll("code")[0].textContent, "mine");
  assert.ok(pg.hint.textContent.startsWith("mine has no Claude token for boxes."), pg.hint.textContent);
});

test("paintSpawnAcctHint keeps an open paste form while the line stays, and closes it when the line goes", () => {
  const pg = acctPage();
  pg.run("paintSpawnAcctHint()");
  pg.hint.querySelectorAll("button").filter((b) => b.textContent === "Paste a setup-token")[0].click();
  assert.strictEqual(pg.paste.hidden, false);
  const typed = pg.doc.createElement("input"); // stands in for what the component drew (and what the user typed)
  pg.paste.appendChild(typed);
  pg.run("paintSpawnAcctHint()"); // the accounts fetch landed, or Use pressed for no change
  assert.strictEqual(pg.paste.hidden, false, "still open");
  assert.strictEqual(pg.paste.children[0], typed, "the same field, not a new one");
  assert.strictEqual(pg.calls.filter((c) => c[0] === "boxLoginMount").length, 1, "not mounted again");
  pg.ctx.spawnWhere = () => ({ runtime: "host", clone: false });
  pg.run("paintSpawnAcctHint()");
  assert.strictEqual(pg.paste.children.length, 0, "the line went: the form went with it");
  assert.strictEqual(pg.paste.hidden, true);
  // the phone draws no line and no form either
  pg.ctx.spawnWhere = () => ({ runtime: "box", clone: false });
  pg.run("paintSpawnAcctHint()");
  pg.hint.querySelectorAll("button").filter((b) => b.textContent === "Paste a setup-token")[0].click();
  pg.ctx.desktop = false;
  pg.run("paintSpawnAcctHint()");
  assert.strictEqual(pg.paste.hidden, true, "the phone");
  assert.strictEqual(pg.paste.children.length, 0);
});

test("paintSpawnAcctHint closes the paste form when Use switches to an account with a token", () => {
  const pg = acctPage();
  pg.run("paintSpawnAcctHint()");
  pg.hint.querySelectorAll("button").filter((b) => b.textContent === "Paste a setup-token")[0].click();
  pg.hint.querySelectorAll("button").filter((b) => b.textContent === "Use: claude-box")[0].click();
  assert.strictEqual(pg.hint.hidden, true);
  assert.strictEqual(pg.paste.hidden, true);
});

const rule0 = (css, sel) => { const i = css.indexOf(sel + " {"); assert.ok(i > 0, sel); return css.slice(i, css.indexOf("}", i)); };
test("the New session paste form: the desktop rule shows it (display), the phone's base rule hides it (C1)", () => {
  const desk = readStatic("desktop.css");
  const m = /#spawn > #spawn-acct-paste:not\(\[hidden\]\)\s*\{([^}]*)\}/.exec(desk);
  assert.ok(m, "the desktop rule");
  assert.match(m[1], /display:\s*block/, "without a display the base rule's none wins and the form never shows");
  assert.match(rule0(desk, "#spawn > #spawn-share-hint, #spawn > #spawn-acct-hint, #spawn > #spawn-acct-paste"), /order:\s*5/, "right under the account, above the options line");
  assert.ok(desk.indexOf(m[0]) > desk.indexOf("@media (min-width: 701px)"), "inside the desktop block: the phone stays hidden");
  assert.match(readStatic("app.css"), /#spawn-acct-paste[^{]*\{\s*display:\s*none/, "the base rule hides it");
});

test("an unsaved token never survives close and reopen: opening New session empties and hides the paste form (I1)", () => {
  const pg = acctPage();
  pg.run("paintSpawnAcctHint()");
  pg.hint.querySelectorAll("button").filter((b) => b.textContent === "Paste a setup-token")[0].click();
  const typed = pg.doc.createElement("input");
  typed.value = "sk-ant-oat01-half-typed";
  pg.paste.appendChild(typed);
  assert.strictEqual(pg.paste.hidden, false);
  // The dialog closes (the form stays in the DOM), then it opens again: the first thing openSpawnDialog does is this reset.
  pg.run("spawnAcctPasteClose()");
  assert.strictEqual(pg.paste.children.length, 0, "the field is gone, and with it the token");
  assert.strictEqual(pg.paste.hidden, true);
  pg.run("paintSpawnAcctHint()");
  assert.strictEqual(pg.paste.hidden, true, "the line is drawn again, the form is closed until asked");
  assert.strictEqual(pg.paste.children.length, 0);
  // And openSpawnDialog does call it, before anything paints the account line.
  const open = appFnSrc("openSpawnDialog");
  assert.ok(open.indexOf("spawnAcctPasteClose()") > 0);
  assert.ok(open.indexOf("spawnAcctPasteClose()") < open.indexOf("syncSpawnAccount("), "before the first paint of the line");
  assert.ok(open.indexOf("spawnAcctPasteClose()") < open.indexOf("syncRuntimeField()"));
});

test("a workspace change repaints the account line after the cards re-select (M1)", () => {
  const pg = tpPage();
  const calls = pg.calls;
  Object.assign(pg.ctx, {
    renderTierPick: () => calls.push(["renderTierPick"]),
    hideSpawnNotShared: () => {}, updateTierExplain: () => {}, paintSpawnWsCheck: () => {}, paintRuntimeWarn: () => {}, syncSpawnGate: () => {},
  });
  vm.runInContext(appFnSrc("onSpawnCwdChanged") + "\n" + appFnSrc("setSpawnWsCheck"), pg.ctx);
  for (const code of ["onSpawnCwdChanged()", "setSpawnWsCheck(null)"]) {
    calls.length = 0;
    pg.run(code);
    const names = calls.map((c) => c[0]);
    const at = names.indexOf("renderTierPick");
    assert.ok(at >= 0, code + " renders the cards");
    assert.strictEqual(names[at + 1], "paintSpawnAcctHint", code + ": the line is repainted right after the cards");
  }
});

test("New session Saved, end state: the select holds claude-box, the line is gone and the paste host is empty and hidden (M11)", async () => {
  const { acctSpawnPick, acctLimitsMap, acctOptionLabel } = require("../static/accounts.js");
  const accountsBefore = [{ name: "default", default: true, login_state: "logged_in" }];
  const pg = acctPage({
    accountsCache: accountsBefore,
    profile: { name: "claude", claude: true, box_claude_credential: "no" },
    acctSpawnPick, acctLimitsMap, acctOptionLabel, lastRateLimits: null,
    renderSpawnReach: () => {}, syncSpawnPreview: () => {},
    boxLoginMount: (host, opts) => pg.calls.push(["boxLoginMount", host, opts]),
  });
  // The page's real fetch lands the new account; paintSpawnAccount is the page's own (not the spy acctPage installs).
  pg.ctx.fetchAccounts = async () => {
    pg.ctx.accountsCache = [{ name: "default", default: true, login_state: "logged_in" }, { name: "claude-box", provider: "claude", login_state: "token" }];
  };
  vm.runInContext(appFnSrc("paintSpawnAccount"), pg.ctx); // the real one replaces the spy
  pg.row.hidden = true;
  pg.run("paintSpawnAcctHint()");
  assert.strictEqual(pg.hint.hidden, false, "before: the no-token line");
  pg.hint.querySelectorAll("button").filter((b) => b.textContent === "Paste a setup-token")[0].click();
  pg.paste.appendChild(pg.doc.createElement("input")); // what the component drew
  const mount = pg.calls.filter((c) => c[0] === "boxLoginMount")[0];
  await mount[2].onSaved("claude-box");
  assert.strictEqual(pg.sel.value, "claude-box", "the select is on the new account");
  assert.strictEqual(pg.row.hidden, false, "two accounts now: the select is offered");
  assert.strictEqual(pg.hint.hidden, true, "claude-box has a token: no line");
  assert.strictEqual(pg.hint.children.length, 0);
  assert.strictEqual(pg.paste.hidden, true);
  assert.strictEqual(pg.paste.children.length, 0, "the paste host is empty");
});

test("one account, even with a box token: New session shows no account picker", () => {
  const { acctSpawnPick, acctLimitsMap, acctOptionLabel } = require("../static/accounts.js");
  const pg = acctPage({
    accountsCache: [{ name: "default", default: true, login_state: "token", host_login: "usable" }],
    profile: { name: "claude", claude: true, box_claude_credential: "yes" },
    acctSpawnPick, acctLimitsMap, acctOptionLabel, lastRateLimits: null,
    renderSpawnReach: () => {}, syncSpawnPreview: () => {},
  });
  vm.runInContext(appFnSrc("paintSpawnAccount"), pg.ctx);
  pg.run("paintSpawnAccount()");
  assert.strictEqual(pg.row.hidden, true);
  assert.strictEqual(pg.hint.hidden, true);
});

test("no static script says \"no login inside a box\" (design criterion 4: box_claude_credential checks tokens only)", () => {
  const dir = path.join(__dirname, "../static");
  for (const f of fs.readdirSync(dir).filter((n) => n.endsWith(".js"))) {
    assert.ok(!fs.readFileSync(path.join(dir, f), "utf8").includes("no login inside a box"), f);
  }
});

test("paintSpawnAcctHint: the locked store says so, with Unlock; nothing on Host, a non-claude profile, a named account on default, or the phone", () => {
  let pg = acctPage({ profile: { name: "claude", box_claude_credential: "locked" } });
  pg.run("paintSpawnAcctHint()");
  assert.strictEqual(pg.hint.hidden, false);
  assert.ok(pg.hint.textContent.startsWith("This account needs the store unlocked."));
  const un = pg.hint.querySelectorAll("button");
  assert.deepStrictEqual(un.map((b) => b.textContent), ["Unlock"]);
  assert.ok(hasClass(un[0], "link"));
  un[0].click();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(pg.calls.find((c) => c[0] === "showSpawnUnlock"))), ["showSpawnUnlock", "This account needs the store unlocked.", { retry: false }]);

  pg = acctPage({ spawnWhere: () => ({ runtime: "host", clone: false }) });
  pg.run("paintSpawnAcctHint()");
  assert.strictEqual(pg.hint.hidden, true, "Host");
  pg = acctPage({ profile: { name: "sh", box_claude_credential: "" } });
  pg.run("paintSpawnAcctHint()");
  assert.strictEqual(pg.hint.hidden, true, "non-claude");
  pg = acctPage({ profile: { name: "claude", account: "claude-box", box_claude_credential: "no" } });
  pg.sel.value = "default";
  pg.run("paintSpawnAcctHint()");
  assert.strictEqual(pg.hint.hidden, false, "a named-account profile switched to default: \"no\" proves no secret either");
  pg = acctPage({ profile: { name: "claude", account: "claude-box", box_claude_credential: "yes" } });
  pg.sel.value = "default";
  pg.run("paintSpawnAcctHint()");
  assert.strictEqual(pg.hint.hidden, true, "a named-account profile switched to default, with a secret: cannot tell, no guess");
  pg = acctPage({ desktop: false });
  pg.run("paintSpawnAcctHint()");
  assert.strictEqual(pg.hint.hidden, true, "the phone");
  assert.strictEqual(pg.hint.children.length, 0);
});

test("showSpawnUnlock with retry:false offers no Retry; the one-argument path is unchanged", () => {
  const src = appFnSrc("showSpawnUnlock");
  assert.match(src, /function showSpawnUnlock\(message, opts\)/);
  assert.match(src, /opts && opts\.retry === false/);
  assert.match(src, /fetchAccounts\(\)/);
  assert.match(src, /refreshProfilesQuiet\(\)/);
  assert.match(src, /paintSpawnAccount\(/);
  assert.match(src, /"Retry"/, "the 423 path still offers Retry");
  const app = readStatic("app.js");
  assert.strictEqual((app.match(/showSpawnUnlock\(e\.message\)/g) || []).length, 1, "the 423 caller still passes one argument");
  assert.strictEqual((app.match(/showSpawnUnlock\(/g) || []).length, 3, "the definition, the one 423 caller, and the Unlock hint");
});

test("the account hint is repainted by the cards, the seg, the account select and the account row", () => {
  const tp = readStatic("tierpick.js");
  assert.match(tp.match(/function tierPick\(key\)[\s\S]*?\n}/)[0], /paintSpawnAcctHint\(\)/);
  assert.match(tp.match(/function tierSegChanged\(v\)[\s\S]*?\n}/)[0], /paintSpawnAcctHint\(\)/);
  assert.match(appFnSrc("paintSpawnAccount"), /paintSpawnAcctHint\(\)/);
  // R29: a pick there is this run's own (spawnAcctTouched), kept when the project Start runs changes.
  assert.match(readStatic("app.js"), /\$\("spawn-account"\)\.addEventListener\("change", \(\) => \{ spawnAcctTouched = true; syncSpawnPreview\(\); paintSpawnAcctHint\(\); \}\)/);
});

test("syncSpawnAccount repaints the account hint after the fetch even when only an account's login_state changed", async () => {
  const names = (state) => [{ name: "default", default: true, login_state: "logged_in" }, { name: "work", login_state: state }];
  let reaches = 0, watches = 0;
  const pg = acctPage({
    acctLoginWatch: () => { watches++; }, // the hint reads default's login, whose check can still run
    profile: { name: "claude", account: "work", box_claude_credential: "yes" },
    accountsCache: names("token"),
    renderSpawnReach: () => { reaches++; }, // the reach box's Account row reads the same login_state
    paintSpawnAccount: () => {}, // the select is not under test: the row stays hidden, so the chosen account is the profile's own
    fetchAccounts: async () => { pg.ctx.accountsCache = names("token_locked"); }, // same names, one login_state different
  });
  pg.row.hidden = true;
  vm.runInContext(appFnSrc("syncSpawnAccount"), pg.ctx);
  pg.run("paintSpawnAcctHint()");
  assert.strictEqual(pg.hint.hidden, true, "before the fetch the cache says token: nothing to warn about");
  pg.run("syncSpawnAccount()");
  await new Promise((r) => setImmediate(r));
  assert.strictEqual(pg.hint.hidden, false, "the fetch says token_locked: the hint must follow");
  assert.ok(pg.hint.textContent.startsWith("This account needs the store unlocked."));
  assert.strictEqual(watches, 1);
  assert.strictEqual(reaches, 1, "and the reach box's Account row is drawn again from the fresh list");
  // and the reverse: unlocked elsewhere, the stale locked hint clears
  pg.ctx.fetchAccounts = async () => { pg.ctx.accountsCache = names("token"); };
  pg.run("syncSpawnAccount()");
  await new Promise((r) => setImmediate(r));
  assert.strictEqual(pg.hint.hidden, true);
});

// --- Task 6: the "+" prefill (cwd only) and the VM state ------------------------------------------------------------

test("tierVmFetch: stopped only on a stopped answer, for the latest call", async () => {
  const tick = () => new Promise((r) => setImmediate(r));
  const asked = [];
  let answer = async () => ({ state: "stopped" });
  const pg = tpPage({
    deadlineSignal: (ms) => ({ ms }),
    api: (p, o) => { asked.push([p, o.signal.ms]); return answer(); },
  });
  const renders = () => pg.calls.filter((c) => c[0] === "render").length;
  pg.ctx.renderTierPick = () => pg.calls.push(["render"]);
  const stopped = () => pg.run("tierVmStopped");
  const fetchVm = () => vm.runInContext("tierVmFetch()", pg.ctx); // pg.run would copy the promise into {}

  await fetchVm();
  assert.deepStrictEqual(asked[0], ["/api/vm-state", 35000]);
  assert.strictEqual(stopped(), true);
  assert.strictEqual(renders(), 1);

  answer = async () => ({ state: "" });
  await fetchVm();
  assert.strictEqual(stopped(), false);

  pg.run("tierVmStopped = true");
  const before = renders();
  answer = async () => { throw new Error("boom"); };
  await fetchVm(); // never throws
  assert.strictEqual(stopped(), false);
  assert.strictEqual(renders(), before, "a failed answer draws nothing");

  // two calls, the first answering last: the second's answer wins
  let late;
  answer = () => new Promise((r) => { late = r; });
  const first = fetchVm();
  answer = async () => ({ state: "" });
  const second = fetchVm();
  await second;
  late({ state: "stopped" });
  await first;
  await tick();
  assert.strictEqual(stopped(), false, "the stale answer is dropped");
  assert.strictEqual(renders(), before + 1, "only the latest answer drew (the second call's)");

  // no box layer: nothing asked
  const n = asked.length;
  pg.ctx.boxRuntime = "";
  await fetchVm();
  assert.strictEqual(asked.length, n);
  // the phone: nothing asked either, and an old "stopped" is cleared rather than kept on a guess (spec 3.5)
  pg.ctx.boxRuntime = "runc";
  pg.ctx.desktop = false;
  pg.run("tierVmStopped = true");
  await fetchVm();
  assert.strictEqual(asked.length, n);
  assert.strictEqual(stopped(), false);
  pg.run("tierVmStopped = true");
  pg.ctx.desktop = true;
  pg.ctx.boxRuntime = "";
  await fetchVm();
  assert.strictEqual(stopped(), false, "no box layer clears it too");
  assert.strictEqual(asked.length, n);
});

test("tierVmFetch: an exception from renderTierPick is not swallowed as a failed request", async () => {
  const pg = tpPage({ deadlineSignal: () => ({}), api: async () => ({ state: "stopped" }) });
  pg.ctx.renderTierPick = () => { throw new Error("draw bug"); };
  await assert.rejects(vm.runInContext("tierVmFetch()", pg.ctx), /draw bug/);
});

test("openSpawnDialog takes a cwd-only prefill without the missing-profile toast", () => {
  const body = appFnSrc("openSpawnDialog");
  const cwdOnly = body.indexOf("!prefill.agent");
  const toast = body.indexOf("showToast('\"' + prefill.agent");
  assert.ok(cwdOnly > 0, "a branch on !prefill.agent");
  assert.ok(cwdOnly < toast, "before the missing-profile toast");
  assert.match(body.slice(cwdOnly, toast), /setSpawnCwd\(prefill\.cwd, prefill\.source \|\| ""\)/);
  assert.ok(body.indexOf("spawnCwdChoice(") < cwdOnly, "after the spawnCwdChoice line");
  assert.match(body.slice(cwdOnly, toast), /typeof prefill\.cwd === "string" && prefill\.cwd !== ""\)\s*setSpawnCwd\(/, "no path, nothing applied: the chosen workspace stays");
  const sync = body.indexOf("syncRuntimeField();");
  assert.match(body.slice(sync, sync + 80), /^syncRuntimeField\(\);\s*\n\s*tierVmFetch\(\);/, "tierVmFetch follows syncRuntimeField, not awaited");
});

// #342: the critical-rm row's line and visibility follow the card shown, so every redraw of the cards ends by syncing it (a card pick, a
// seg change, a workspace move and the preselection all go through renderTierPick), with a box layer or without.
test("renderTierPick syncs the critical-rm row after the cards are drawn, with or without a box layer", () => {
  const t = tpPage();
  const before = t.ctx.critSyncs;
  t.run("renderTierPick()");
  assert.strictEqual(t.ctx.critSyncs, before + 1);
  const bare = tpPage({ boxRuntime: "" });
  bare.run("renderTierPick()");
  assert.strictEqual(bare.ctx.critSyncs, 1);
  const picked = tpPage();
  const n = picked.ctx.critSyncs;
  picked.run('tierPick("host")');
  assert.ok(picked.ctx.critSyncs > n, "a card pick syncs");
});

// #414: New session has no Host confirm any more (spec §7, D5): the Host card says what Host is, and the submit sends the ack.
test("hostDropsConfirm and the guardrail sentence are gone with their last caller (R11)", () => {
  const T = require("../static/tierpick.js");
  for (const n of ["hostDropsConfirm", "tierGuardrailLine", "tierDropsLine", "tierOwnLoginGuard"]) assert.ok(!(n in T), n);
  const src = readStatic("tierpick.js");
  for (const n of ["hostDropsConfirm", "tierGuardrailLine", "tierGuardrailParts", "tierDropsLine", "TP_GUARD_TAIL", "tierOwnLoginGuard", "tierOwnDep"]) {
    assert.ok(!new RegExp("\\b" + n + "\\b").test(src), n);
  }
  // The Host card's credentials line still says a shell's rc files can override them (#360).
  assert.match(tierModel({ profile: hostp, cwd: "/home/u/x", home, short }).host.cred, /your shell's rc files can override them/);
});

// A git folder boxes only as a private copy (#371): Box · in place is off, and the clone card converts the profile.
const gitRepo = { repo: "/home/u/repo", worktree: false, inside: false };
const { tierConvert } = require("../static/tierpick.js");

test("a git folder: Box · in place is disabled with its reason; the clone card is enabled and converts, and is the pick", () => {
  const m = tierModel({ profile: plain, cwd: "/home/u/repo", home, picked: "", short, git: gitRepo });
  const [box, cl, h] = m.cards;
  assert.strictEqual(box.disabled, true);
  assert.strictEqual(box.why, "A git repo boxes as a private copy");
  assert.strictEqual(cl.disabled, false);
  assert.strictEqual(tierConvert({ profile: plain, cwd: "/home/u/repo", home, git: gitRepo, pick: "clone" }), true);
  assert.strictEqual(h.disabled, false);
  assert.strictEqual(m.pick, "clone");
  assert.strictEqual(m.dflt, "clone");
});

test("a git folder: a picked Box · in place does not stand; Host does", () => {
  assert.strictEqual(tierModel({ profile: plain, cwd: "/home/u/repo", home, picked: "box", short, git: gitRepo }).pick, "clone");
  assert.strictEqual(tierModel({ profile: plain, cwd: "/home/u/repo", home, picked: "host", short, git: gitRepo }).pick, "host");
});

test("a git folder with a host profile opens on Host, not on a conversion", () => {
  assert.strictEqual(tierModel({ profile: hostp, cwd: "/home/u/repo", home, picked: "", short, git: gitRepo }).pick, "host");
});

test("a git folder whose profile already has its copy: the clone card is the pick and converts nothing", () => {
  const m = tierModel({ profile: clone, cwd: "/home/u/repo", home, picked: "", short, git: gitRepo });
  assert.strictEqual(m.cards[0].disabled, true);
  assert.strictEqual(tierConvert({ profile: clone, cwd: "/home/u/repo", home, git: gitRepo, pick: "clone" }), false);
  assert.strictEqual(m.pick, "clone");
});

// #371 C1 (Playwright D2): Host is never chosen for the user. With both Box cards off, nothing is picked and Start waits with the
// reason; Host stays one deliberate click away.
test("a git folder and a clone card the server does not offer: no card is picked, Host is not, and the reason is given", () => {
  const m = tierModel({ profile: plain, cwd: "/home/u/repo", home, picked: "", short, git: gitRepo, cloneUnavailable: "clone mode needs git 2.40" });
  assert.strictEqual(m.cards[1].disabled, true);
  assert.strictEqual(m.pick, "");
  assert.strictEqual(m.dflt, "");
  assert.deepStrictEqual(m.cards.map((c) => c.on), [false, false, false]);
  assert.deepStrictEqual(m.cards.map((c) => c.dflt), [false, false, false], "no card reads \"profile default\"");
  assert.strictEqual(m.none, "A git repo boxes as a private copy, which is not available here (Clone mode needs git 2.40). Pick Host to run it outside a box.");
  assert.strictEqual(tierModel({ profile: plain, cwd: "/home/u/repo", home, picked: "host", short, git: gitRepo, cloneUnavailable: "x" }).pick, "host",
    "the user's own Host click stands");
  const blocked = tierModel({ profile: bound, cwd: "/home/u/repo", home, picked: "", short, git: gitRepo, cloneUnavailable: "no git" });
  assert.strictEqual(blocked.pick, "");
  assert.ok(!/Host/.test(blocked.none), "no Host offer when Host is blocked: " + blocked.none);
});

test("a profile with a copy for another repo: the clone card converts, and the dialog says what blocks it", () => {
  const other = { repo: "/home/u/other", worktree: false, inside: false };
  const m = tierModel({ profile: clone, cwd: "/home/u/other", home, picked: "", short, git: other });
  assert.strictEqual(m.cards[1].disabled, false);
  assert.strictEqual(m.pick, "clone");
  assert.strictEqual(m.none, "");
  assert.strictEqual(tierConvert({ profile: clone, cwd: "/home/u/other", home, git: other, pick: "clone" }), true);
  // Not a git folder: as before, the card is off with its reason.
  const plainDir = tierModel({ profile: clone, cwd: "/home/u/other", home, picked: "", short, git: null });
  assert.strictEqual(plainDir.cards[1].disabled, true);
  assert.strictEqual(plainDir.cards[1].why, "This project's private copy is of ~/repo.");
  assert.strictEqual(plainDir.pick, "box");
});

// A folder inside the repo the profile already copies is that profile's: no conversion (it would only say "set the folder first").
test("a git folder inside the repo the profile copies: the clone card is on and converts nothing", () => {
  const sub = { repo: "/home/u/repo", worktree: false, inside: true };
  const m = tierModel({ profile: clone, cwd: "/home/u/repo/src", home, picked: "", short, git: sub });
  assert.strictEqual(m.cards[1].disabled, false);
  assert.strictEqual(m.pick, "clone");
  assert.strictEqual(tierConvert({ profile: clone, cwd: "/home/u/repo/src", home, git: sub, pick: "clone" }), false);
});

// #371 N-2: a folder inside the profile's own copy (the copy is a git repo, its root the profile's default_cwd) is the profile's too.
test("a folder inside the profile's own copy: the clone card is on and converts nothing", () => {
  const inCopy = { repo: "/home/u/clones/repo", worktree: false, inside: true };
  const m = tierModel({ profile: clone, cwd: "/home/u/clones/repo/src", home, picked: "", short, git: inCopy });
  assert.strictEqual(m.cards[1].disabled, false);
  assert.strictEqual(m.pick, "clone");
  assert.strictEqual(tierConvert({ profile: clone, cwd: "/home/u/clones/repo/src", home, git: inCopy, pick: "clone" }), false);
  // Spelled with ~ in the profile, as the editor may save it.
  assert.strictEqual(tierConvert({ profile: { ...clone, default_cwd: "~/clones/repo" }, cwd: "/home/u/clones/repo/src", home, git: inCopy, pick: "clone" }), false);
});

test("Host is preselected only for a profile saved as Host, git folder or not", () => {
  for (const git of [null, gitRepo]) {
    for (const p of [plain, clone, dropper]) {
      const m = tierModel({ profile: p, cwd: "/home/u/repo", home, picked: "", short, git, cloneUnavailable: "off" });
      assert.notStrictEqual(m.pick, "host", JSON.stringify({ p, git }));
    }
    for (const p of [hostp, guarded]) assert.strictEqual(tierModel({ profile: p, cwd: "/home/u/repo", home, picked: "", short, git }).pick, "host", p.name);
  }
});

test("a folder that is not git: the cards are as they were", () => {
  const m = tierModel({ profile: plain, cwd: "/home/u/x", home, picked: "", short, git: null });
  assert.strictEqual(m.cards[0].disabled, false);
  assert.strictEqual(m.cards[0].why, "");
  assert.strictEqual(tierConvert({ profile: plain, cwd: "/home/u/x", home, git: null, pick: "clone" }), false);
  assert.strictEqual(m.pick, "box");
  assert.deepStrictEqual(tierModel({ profile: plain, cwd: "/home/u/x", home, picked: "", short }), m);
});

// R18: nothing reads a card's own `convert` any more (the card line that said it is gone); tierConvert is the one answer.
test("a tierModel card has no convert field (R18)", () => {
  for (const git of [null, gitRepo]) {
    for (const c of tierModel({ profile: plain, cwd: "/home/u/repo", home, picked: "", short, git }).cards) {
      assert.deepStrictEqual(Object.keys(c).sort(), ["dflt", "disabled", "key", "line", "on", "title", "vm", "why"]);
    }
  }
});

test("tierConvert: the clone pick on a git folder whose profile has no copy yet needs the conversion before Start", () => {
  assert.strictEqual(tierConvert({ profile: plain, cwd: "/home/u/repo", home, git: gitRepo, pick: "clone" }), true);
  assert.strictEqual(tierConvert({ profile: plain, cwd: "/home/u/repo", home, git: gitRepo, pick: "host" }), false);
  assert.strictEqual(tierConvert({ profile: plain, cwd: "/home/u/x", home, git: null, pick: "clone" }), false);
  assert.strictEqual(tierConvert({ profile: clone, cwd: "/home/u/repo", home, git: gitRepo, pick: "clone" }), false);
});

// #371 C1 on the page: no card can be picked for a git folder (its private copy is not available here), so none is pressed, the
// request names no tier, and Start waits with the reason; Host is never pressed for the user.
test("renderTierPick: a git folder with no card to pick presses none, and tierBlock gives the reason Start waits", () => {
  let gates = 0;
  const pg = tpPage({
    profile: plain, cwd: "/home/u/repo", cloneUnavailable: "clone mode needs git 2.40",
    spawnWsCheck: { git_repo: "/home/u/repo", git_worktree: false, git_inside: false },
    syncSpawnGate: () => { gates++; },
  });
  pg.run("renderTierPick()");
  const cards = cardsOf(pg);
  assert.deepStrictEqual(cards.map((c) => c.attrs["aria-checked"]), ["false", "false", "false"]);
  assert.strictEqual(pg.pick.dataset.value, "");
  assert.ok(!pg.calls.some((c) => c[0] === "setSegValue"), "the seg is left alone: " + JSON.stringify(pg.calls));
  assert.strictEqual(pg.run("tierBlock()"), "A git repo boxes as a private copy, which is not available here (Clone mode needs git 2.40). Pick Host to run it outside a box.");
  assert.ok(gates > 0, "the Start gate is redrawn with the cards");
  // The user's own Host click stands, and lifts the block.
  pg.run('tierPick("host")');
  assert.strictEqual(pg.pick.dataset.value, "host");
  assert.strictEqual(pg.run("tierBlock()"), "");
  // The phone never sees it.
  pg.ctx.desktop = false;
  pg.run('tierReset(); renderTierPick()');
  assert.strictEqual(pg.run("tierBlock()"), "");
});

test("tierPick on the clone card of a git folder whose profile copies another repo opens the conversion (Start)", () => {
  let submitted = 0;
  const form = { requestSubmit: () => { submitted++; } };
  const pg = tpStartPage({
    profile: clone, cwd: "/home/u/other", profiles: [clone],
    spawnWsCheck: { git_repo: "/home/u/other", git_worktree: false, git_inside: false, git_home: false, suggested: "/home/u/box-clones/agent-box" },
  });
  const base = pg.ctx.$;
  pg.ctx.$ = (id) => (id === "spawn" ? form : base(id));
  pg.run('tierPick("clone")');
  assert.strictEqual(submitted, 1);
  assert.strictEqual(pg.run("tierConvertNow()"), true);
});

test("tierHostFullAccess picks only the profile's connections the server marks full_access === true (#374)", () => {
  const entries = [{ name: "a", full_access: true }, { name: "b" }, { name: "c", full_access: false }, { name: "d", full_access: "true" }, { name: "e", full_access: true }];
  assert.deepStrictEqual(tierHostFullAccess({ aws_connections: ["a", "b", "c", "d", "gone"] }, entries), ["a"]);
  assert.deepStrictEqual(tierHostFullAccess({ aws_connections: ["a", "e"] }, entries), ["a", "e"]);
  assert.deepStrictEqual(tierHostFullAccess({ name: "p" }, entries), [], "no aws_connections");
  assert.deepStrictEqual(tierHostFullAccess(null, entries), []);
  assert.deepStrictEqual(tierHostFullAccess({ aws_connections: ["a"] }, undefined), []);
});

// --- Host on this machine's own login (#375) -------------------------------------------------------------------------------------

test("Uses says 'your login' for the kinds on this machine's login and the binding for the rest (#375, R4)", () => {
  const host = (own, p) => tierModel({ profile: p || guarded2, cwd: "/home/u/w", home, short, picked: "host", ownLogin: own, conns: [] }).host;
  const guarded2 = { name: "g", runtime: "host", aws_connections: ["staging-read"], github_owners: ["acme"], host_guardrail: ["AWS binding", "GitHub binding"] };
  assert.strictEqual(tierUsesText(host(["github"]).uses), "Uses: AWS staging-read · GitHub your login");
  assert.strictEqual(tierUsesText(host(["aws"]).uses), "Uses: AWS your login · GitHub the project's binding");
  assert.strictEqual(tierUsesText(host(["github", "aws"]).uses), "Uses: AWS your login · GitHub your login");
  assert.strictEqual(tierUsesText(host(undefined).uses), "Uses: AWS staging-read · GitHub the project's binding");
  assert.deepStrictEqual(host(undefined).uses, host([]).uses);
});

test("a runtime change forgets the kinds put on this machine's login, Host -> Box -> Host too (#375)", () => {
  let resets = 0;
  const pg = tpPage({ profile: plain, spawnOwnLoginReset: () => { resets++; } });
  pg.run('tierPick("host")'); // seg was box
  assert.strictEqual(resets, 1);
  pg.run('tierPick("host")'); // Host to Host
  assert.strictEqual(resets, 1);
  pg.run('tierPick("box")');
  assert.strictEqual(resets, 2);
  pg.run('tierSegChanged("host")');
  assert.strictEqual(resets, 3);
  pg.run('tierSegChanged("host")');
  assert.strictEqual(resets, 3);
  pg.run('tierSegChanged("box")');
  assert.strictEqual(resets, 4);
});

test("the page reads /api/meta default_cwd and hands it to every workspace choice", () => {
  assert.match(appFnSrc("openSpawnDialog"), /spawnCwdChoice\(\{[^}]*configCwd[^}]*\}\)/);
  assert.match(appFnSrc("applyProfileCwd"), /spawnCwdReselect\(\{[\s\S]*configCwd[\s\S]*\}\)/);
  assert.match(appFnSrc("currentShellProfile"), /configCwd = \(meta && meta\.default_cwd\) \|\| "";/);
  assert.match(readStatic("app.js"), /\(async function initEnv[\s\S]*?configCwd = \(meta && meta\.default_cwd\) \|\| "";/);
});

test("applyProfileCwd: a folder that stays after a profile switch stops claiming the config as its source", () => {
  assert.match(appFnSrc("applyProfileCwd"), /spawnWsSource === "profile" \|\| spawnWsSource === "last" \|\| spawnWsSource === "config"/);
});

test("renderTierPick: How containment works is a link in its own element after the cards, on the desktop only (C-L3)", () => {
  const pg = tpPage();
  pg.run("renderTierPick()");
  const links = pg.pdoc.querySelectorAll("a.docs-link");
  assert.strictEqual(links.length, 1);
  assert.strictEqual(links[0].textContent, "How containment works");
  assert.match(links[0].href, /\/blob\/main\/docs\/SECURITY\.md$/);
  assert.strictEqual(pg.pick.querySelectorAll("a").length, 0, "never inside the radiogroup");
  assert.strictEqual(pg.pick.children.length, 3);
  pg.run("renderTierPick()");
  assert.strictEqual(pg.pdoc.querySelectorAll("a.docs-link").length, 1, "a redraw leaves one");
  pg.ctx.desktop = false;
  pg.run("renderTierPick()");
  assert.strictEqual(pg.pdoc.children.length, 0, "the phone has none");
  pg.ctx.desktop = true;
  pg.run("renderTierPick()");
  assert.strictEqual(pg.pdoc.querySelectorAll("a.docs-link").length, 1);
  pg.ctx.boxRuntime = "";
  pg.run("renderTierPick()");
  assert.strictEqual(pg.pdoc.children.length, 0, "no box layer: none");
  const bare = tpPage();
  bare.ctx.$ = (id) => (id === "tierpick" ? bare.pick : null);
  assert.doesNotThrow(() => bare.run("renderTierPick()"), "a page without #tierpick-doc still renders");
});

test("the conversion dialog's line comes from the one list of what a private copy leaves out (#387)", () => {
  const { CD_NOT_SEE } = require("../static/copydialog.js");
  assert.strictEqual(tierLeaves("or"), "uncommitted, untracked or gitignored files");
  assert.strictEqual(tierLeaves("and"), "uncommitted, untracked and gitignored files");
  assert.strictEqual(CD_NOT_SEE, "The box will not see uncommitted, untracked or gitignored files.");
});

test("tierOpensOnText", () => {
  assert.strictEqual(tierOpensOnText("clone"), "Box · clone (automatic)");
  assert.strictEqual(tierOpensOnText("box"), "Box · in place (automatic)");
  assert.strictEqual(tierOpensOnText("host"), "Host");
});

// The fixtures of the one preselect rule (#414): plain, a saved Host, one that drops, one with a guardrail, a clone at its dir,
// a legacy Host profile on a git folder, a Host profile Host refuses, and a plain profile on a git folder.
const GIT = { repo: "/home/u/r", worktree: false, inside: false };
const OPENS_ON = [
  { n: "plain", p: { name: "p" }, cwd: "/home/u/x", git: null, want: "box" },
  { n: "host", p: { name: "h", runtime: "host" }, cwd: "/home/u/x", git: null, want: "host" },
  { n: "dropper", p: dropper, cwd: "/home/u/x", git: null, want: "box" },
  { n: "guarded", p: guarded, cwd: "/home/u/x", git: null, want: "host" },
  { n: "clone at its dir", p: clone, cwd: "/home/u/clones/repo", git: null, want: "clone" },
  { n: "clone at its repo", p: clone, cwd: "~/repo", git: GIT, want: "clone" },
  { n: "legacy host on a git folder", p: { name: "h", runtime: "host" }, cwd: "/home/u/r", git: GIT, want: "host" },
  { n: "plain on a git folder", p: { name: "p" }, cwd: "/home/u/r", git: GIT, want: "clone" },
  { n: "host blocked", p: { name: "b", box_only: true, runtime: "host", host_block: "it has credential bindings" }, cwd: "/home/u/x", git: null, want: "box" },
];

test("the cards, the page, the phone seg and one-click agree on every fixture", () => {
  for (const f of OPENS_ON) {
    const card = tierModel({ profile: f.p, cwd: f.cwd, home, git: f.git, short }).pick;
    assert.strictEqual(card, f.want, f.n + ": the cards");
    assert.strictEqual(tierOpensOn({ profile: f.p, cwd: f.cwd, home, git: f.git }), card, f.n + ": the page");
    assert.strictEqual(spawnRuntimeDefault(f.p, "runc", f.cwd, home), tierWhere(card).runtime, f.n + ": the phone seg");
    const plan = oneClickPlan({ profile: { ...f.p, default_cwd: f.cwd, source: "config" }, meta: { box_runtime: "runc" }, home, check: null, boxReady: true });
    assert.strictEqual(plan.prefill.runtime, tierWhere(card).runtime, f.n + ": one-click");
  }
});

// Task 2 review carry (#414 Task 11): the project page passes the folder check's git answer, so tierOpensOn weighs cloneUnavailable
// exactly as tierModel does: the copy card off means in place without git, and no card at all on a git folder (never Host).
test("tierOpensOn honours cloneUnavailable as tierModel's pick does, on every fixture", () => {
  for (const f of OPENS_ON) {
    for (const git of [f.git, GIT, null]) {
      const pick = tierModel({ profile: f.p, cwd: f.cwd, home, git, short, cloneUnavailable: "clone mode is off" }).pick;
      assert.strictEqual(tierOpensOn({ profile: f.p, cwd: f.cwd, home, git, cloneUnavailable: "clone mode is off" }), pick, f.n + (git ? " (git)" : ""));
    }
  }
  assert.strictEqual(tierOpensOn({ profile: plain, cwd: "/home/u/x", home, git: GIT, cloneUnavailable: "off" }), "");
  assert.strictEqual(tierOpensOn({ profile: plain, cwd: "/home/u/x", home, cloneUnavailable: "off" }), "box");
  assert.strictEqual(tierOpensOn({ profile: clone, cwd: "/home/u/clones/repo", home, cloneUnavailable: "off" }), "box", "a clone at its dir, copies off: in place");
  assert.strictEqual(tierOpensOn({ profile: hostp, cwd: "/home/u/x", home, git: GIT, cloneUnavailable: "off" }), "host", "Host stays Host");
  assert.strictEqual(tierOpensOnText(""), "no card (a git repo boxes as a private copy, which is not available here)");
});

test("tierOpensOn: no git folder means Box in place; a git folder a box is not offered on means the copy", () => {
  assert.strictEqual(tierOpensOn({ profile: plain, cwd: "/home/u/x", home }), "box");
  assert.strictEqual(tierOpensOn({ profile: plain, cwd: "/home/u/x", home, git: GIT }), "clone");
  assert.strictEqual(tierOpensOn({ profile: hostp, cwd: "/home/u/x", home, git: GIT }), "host");
  assert.strictEqual(tierOpensOn({ profile: {}, cwd: "", home }), "box");
});

test("tierPhoneLines: the picked card's line; on Host also the credentials line, Uses (no Change) and Left out (spec §12)", () => {
  const p = { name: "work", runtime: "box", aws_connections: ["staging-read"], github_owners: ["acme"], host_drops: ["1 extra folder"] };
  const at = (picked, git) => tierPhoneLines(tierModel({ profile: p, cwd: "/home/u/w", home, short, picked, git, conns: [] }));
  assert.deepStrictEqual(at("box"), ["Edits your folder live; the rest of the machine is hidden."]);
  assert.deepStrictEqual(at("box", { repo: "/home/u/w" }), ["Works on its own copy; your folder is not touched. Work comes home as box/<branch>."],
    "a git folder: in place is off, the pick falls to the copy card");
  assert.deepStrictEqual(at("host"), [
    "Edits your folder live, as you, with your whole account.",
    "Credentials are the default, not a limit; your shell's rc files can override them.",
    "Uses: AWS staging-read · GitHub the project's binding",
    "Left out on Host: 1 extra folder.",
  ]);
  const bare = tierPhoneLines(tierModel({ profile: hostp, cwd: "/home/u/x", home, short, picked: "host" }));
  assert.strictEqual(bare.length, 2, "no bindings and nothing left out: the card line and the credentials line");
  assert.deepStrictEqual(tierPhoneLines({ cards: [], pick: "" }), [], "no card picked: no line");
});

// --- the line under the cards: what Start does with the project (#414 spec 7, mock-D1, Task 13) ------------------------------------
const TPL13 = { name: "claude", source: "builtin", editable: false };
const OPS13 = { name: "claude-ops", runtime: "host", editable: true, default_cwd: "/home/u/code/ops" };
const ASSETS13 = { name: "culilab-assets", editable: true, clone_of: "/home/u/code/culilab-assets", default_cwd: "/home/u/box-clones/culilab-assets" };
const check13 = (repo, extra) => Object.assign({ git_repo: repo, git_worktree: false, git_inside: false, git_home: false, suggested: "/home/u/box-clones/claude" }, extra || {});

test("renderTierPick paints the start line under the cards: a Template on a new git repo makes the project (mock-D1)", () => {
  const pg = tpStartPage({ profile: TPL13, cwd: "/home/u/code/newproj1", profiles: [TPL13, OPS13, ASSETS13], spawnWsCheck: check13("/home/u/code/newproj1") });
  pg.run("renderTierPick()");
  assert.strictEqual(pg.pick.dataset.value, "clone");
  assert.strictEqual(pg.line.hidden, false);
  assert.strictEqual(pg.line.textContent, "Starting makes the project newproj1: a git repo runs in a box as a private copy (kept in ~/box-clones/newproj1).");
  assert.strictEqual(pg.line.querySelector("b").textContent, "newproj1", "the name in bold, as drawn");
  assert.strictEqual(pg.line.querySelectorAll("div").length, 0, "no LFS line for a repo without LFS");
});

test("the start line says use for a Template's one project, and convert for a legacy Host project once Box · clone is picked", () => {
  const use = tpStartPage({ profile: TPL13, cwd: "/home/u/code/culilab-assets", profiles: [TPL13, ASSETS13], spawnWsCheck: check13("/home/u/code/culilab-assets") });
  use.run("renderTierPick()");
  assert.strictEqual(use.line.textContent, "Starting uses the project culilab-assets (its private copy).");
  const ops = tpStartPage({ profile: OPS13, cwd: "/home/u/code/ops", profiles: [TPL13, OPS13], spawnWsCheck: check13("/home/u/code/ops", { suggested: "/home/u/box-clones/claude-ops" }) });
  ops.run("renderTierPick()");
  assert.strictEqual(ops.pick.dataset.value, "host", "a plain Host project opens on Host");
  assert.strictEqual(ops.line.hidden, true, "Host: Start changes nothing about the project");
  ops.run('tierPick("clone")');
  assert.strictEqual(ops.line.hidden, false);
  assert.strictEqual(ops.line.textContent, "Starting on Box makes claude-ops open on Box from now on (private copy kept in ~/box-clones/claude-ops). Host stays one click away.");
  ops.run('tierPick("host")');
  assert.strictEqual(ops.line.hidden, true);
});

test("the start line carries the Git LFS line when the check says lfs", () => {
  const pg = tpStartPage({ profile: TPL13, cwd: "/home/u/code/newproj1", profiles: [TPL13], spawnWsCheck: check13("/home/u/code/newproj1", { git_lfs: true }) });
  pg.run("renderTierPick()");
  const lfs = pg.line.querySelectorAll("div");
  assert.strictEqual(lfs.length, 1);
  assert.strictEqual(lfs[0].textContent, "Git LFS files arrive as pointer files.");
});

test("no start line when Start makes, uses and changes no project: a project with its copy, a dialog case, a non-git folder, no box layer", () => {
  const cases = [
    { profile: ASSETS13, cwd: "/home/u/box-clones/culilab-assets", spawnWsCheck: check13("/home/u/code/culilab-assets") },
    { profile: { name: "work", editable: true, default_cwd: "/home/u/code/work" }, cwd: "/home/u/code/other", spawnWsCheck: check13("/home/u/code/other") },
    { profile: TPL13, cwd: "/home/u/notes", spawnWsCheck: { git_repo: "" } },
    { profile: TPL13, cwd: "/home/u/code/newproj1", spawnWsCheck: check13("/home/u/code/newproj1"), boxRuntime: "" },
    // Fix round 1 (I1): no copy can be made, so no line may promise one (spawnCopyPossible): a linked worktree, a folder in the repo
    // at home (and a check with no home verdict), and the home repo itself, where a Template on ~ must not become the plan either.
    { profile: TPL13, cwd: "/home/u/code/wt", spawnWsCheck: check13("/home/u/code/wt", { git_worktree: true }) },
    { profile: TPL13, cwd: "/home/u/proj", spawnWsCheck: check13("/home/u", { git_inside: true, git_home: true }) },
    { profile: TPL13, cwd: "/home/u/code/x", spawnWsCheck: check13("/home/u/code/x", { git_home: undefined }) },
    { profile: TPL13, cwd: "/home/u", spawnWsCheck: check13("/home/u", { git_home: true }), profiles: [TPL13, { name: "codex", editable: true, default_cwd: "~" }] },
  ];
  for (const c of cases) {
    const pg = tpStartPage(Object.assign({ profiles: [TPL13, ASSETS13] }, c));
    pg.line.hidden = false;
    pg.line.textContent = "stale";
    pg.run("renderTierPick()");
    assert.strictEqual(pg.line.hidden, true, JSON.stringify(c));
    assert.strictEqual(pg.line.textContent, "", "nothing of an earlier draw stays");
  }
});

test("tierPick on the clone card does not start anything when Start needs no dialog (make, use, convert): the line says what Start will do", () => {
  for (const [profile, repo] of [[TPL13, "/home/u/code/newproj1"], [TPL13, "/home/u/code/culilab-assets"], [OPS13, "/home/u/code/ops"]]) {
    let submitted = 0;
    const pg = tpStartPage({ profile, cwd: repo, profiles: [TPL13, OPS13, ASSETS13], spawnWsCheck: check13(repo) });
    const base = pg.ctx.$;
    pg.ctx.$ = (id) => (id === "spawn" ? { requestSubmit: () => { submitted++; } } : base(id));
    pg.run('tierPick("host"); tierPick("clone")');
    assert.strictEqual(submitted, 0, profile.name + " on " + repo);
    assert.strictEqual(pg.line.hidden, false);
  }
});

// --- fix round 1: the line on screen (R26) and the reach of the project Start runs (R27) ------------------------------------------
test("tierStartLineShown: the start line on screen without its LFS line, and nothing while it is hidden", () => {
  const pg = tpStartPage({ profile: TPL13, cwd: "/home/u/code/newproj1", profiles: [TPL13], spawnWsCheck: check13("/home/u/code/newproj1", { git_lfs: true }) });
  pg.run("renderTierPick()");
  assert.strictEqual(pg.run("tierStartLineShown()"), "Starting makes the project newproj1: a git repo runs in a box as a private copy (kept in ~/box-clones/newproj1).");
  pg.run('tierPick("host")');
  assert.strictEqual(pg.run("tierStartLineShown()"), "");
});

// --- R28 (Task 14): the phone draws the same start line under its seg -----------------------------------------------------------
// The phone has no cards: Box on its seg with a git folder the project's copy is not of is the clone card that converts (its Start is
// refused in place, needs_copy, and makes, uses or converts the project). The same workspace check (spawnWsCheck, which the phone asks
// too) and the same plan (cdStartPlan) paint the same words in the same #tp-start-line, which sits right under the seg on the phone.
test("R28: the phone paints the start line under its seg on Box: make, use and convert, the same words; none on Host", () => {
  const make = tpStartPage({ profile: TPL13, cwd: "/home/u/code/newproj1", profiles: [TPL13, OPS13, ASSETS13], spawnWsCheck: check13("/home/u/code/newproj1", { git_lfs: true }), desktop: false });
  make.run("renderTierPick()");
  assert.strictEqual(make.line.hidden, false);
  assert.strictEqual(make.run("tierStartLineShown()"), "Starting makes the project newproj1: a git repo runs in a box as a private copy (kept in ~/box-clones/newproj1).");
  assert.strictEqual(make.line.querySelector("b").textContent, "newproj1");
  assert.strictEqual(make.line.querySelector("div").textContent, "Git LFS files arrive as pointer files.");
  const use = tpStartPage({ profile: TPL13, cwd: "/home/u/code/culilab-assets", profiles: [TPL13, ASSETS13], spawnWsCheck: check13("/home/u/code/culilab-assets"), desktop: false });
  use.run("renderTierPick()");
  assert.strictEqual(use.run("tierStartLineShown()"), "Starting uses the project culilab-assets (its private copy).");
  // A Host project: its seg opens on Host (no line); Box on the seg is the convert, as the desktop's clone card.
  const ops = tpStartPage({ profile: OPS13, cwd: "/home/u/code/ops", profiles: [TPL13, OPS13], spawnWsCheck: check13("/home/u/code/ops", { suggested: "/home/u/box-clones/claude-ops" }), desktop: false });
  ops.seg.dataset.value = "host";
  ops.run("renderTierPick()");
  assert.strictEqual(ops.line.hidden, true, "Host: Start changes nothing about the project");
  ops.run("setSegValue($('runtime-seg'), 'box'); tierSegChanged('box')"); // a tap on the seg's Box
  assert.strictEqual(ops.line.hidden, false);
  assert.strictEqual(ops.line.textContent, "Starting on Box makes claude-ops open on Box from now on (private copy kept in ~/box-clones/claude-ops). Host stays one click away.");
  ops.run("setSegValue($('runtime-seg'), 'host'); tierSegChanged('host')");
  assert.strictEqual(ops.line.hidden, true);
  assert.strictEqual(ops.run("tierStartLineShown()"), "");
});

test("R28: no line on the phone where the desktop draws none: a project with its copy, a dialog case, no copy possible, private copies off, no check yet", () => {
  const cases = [
    { profile: ASSETS13, cwd: "/home/u/code/culilab-assets", spawnWsCheck: check13("/home/u/code/culilab-assets") },
    { profile: { name: "work", editable: true, default_cwd: "/home/u/code/work" }, cwd: "/home/u/code/other", spawnWsCheck: check13("/home/u/code/other") },
    { profile: TPL13, cwd: "/home/u/code/wt", spawnWsCheck: check13("/home/u/code/wt", { git_worktree: true }) },
    { profile: TPL13, cwd: "/home/u/code/newproj1", spawnWsCheck: check13("/home/u/code/newproj1"), cloneUnavailable: "private copies are off" },
    { profile: TPL13, cwd: "/home/u/code/newproj1", spawnWsCheck: null },
    { profile: TPL13, cwd: "/home/u/code/newproj1", spawnWsCheck: check13("/home/u/code/newproj1"), boxRuntime: "" },
  ];
  for (const c of cases) {
    const pg = tpStartPage(Object.assign({ profiles: [TPL13, ASSETS13], desktop: false }, c));
    pg.line.hidden = false;
    pg.line.textContent = "stale";
    pg.run("renderTierPick()");
    assert.strictEqual(pg.line.hidden, true, JSON.stringify(c));
    assert.strictEqual(pg.run("tierStartLineShown()"), "");
  }
});

test("R28: the phone's cards stay unpainted and its seg untouched: the line is the only thing the check adds there", () => {
  const pg = tpStartPage({ profile: TPL13, cwd: "/home/u/code/newproj1", profiles: [TPL13], spawnWsCheck: check13("/home/u/code/newproj1"), desktop: false });
  pg.run("renderTierPick()");
  assert.strictEqual(pg.pick.dataset.value, "box", "the cards (hidden on a phone) are drawn without the check: no git there");
  assert.ok(!pg.calls.some((c) => c[0] === "setSegValue"), "the seg is not set from here");
  assert.strictEqual(pg.run("tierConvertNow()"), false, "the submit's card path stays the desktop's");
  assert.strictEqual(pg.run("tierBlock()"), "", "nothing blocks Start on the phone");
  assert.strictEqual(pg.run("tierPhoneConvertNow()"), true);
});

test("R27 on the phone: Start uses another project, and What it gets shows that project's credentials", () => {
  const assets = { ...ASSETS13, aws_connections: ["prod-admin"] };
  const pg = tpReachPage({
    profile: TPL13, cwd: "/home/u/code/culilab-assets", profiles: [TPL13, assets], spawnWsCheck: check13("/home/u/code/culilab-assets"),
    awscEntries: [{ name: "prod-admin", full_access: true }], desktop: false,
  });
  pg.ctx.window.innerWidth = 390;
  vm.runInContext(appFnSrc("spawnPhoneGitRepo"), pg.ctx);
  pg.run("renderTierPick()");
  assert.strictEqual(pg.line.textContent, "Starting uses the project culilab-assets (its private copy).");
  const danger = pg.reach.querySelectorAll(".tone-danger");
  assert.ok(danger.length > 0 && danger[0].textContent.startsWith("AWS prod-admin (full access)"), pg.reach.textContent);
  assert.doesNotMatch(pg.reach.textContent, /made when you start/, "its copy exists");
  assert.strictEqual(pg.run("currentProfile().name"), "claude", "the Template stays in the form");
  // A make shows the Template's own reach, with the copy Start makes.
  const tpl = { ...TPL13, tokens: ["tpl-token"] };
  const mk = tpReachPage({ profile: tpl, cwd: "/home/u/code/newproj1", profiles: [tpl, assets], spawnWsCheck: check13("/home/u/code/newproj1"), awscEntries: [], desktop: false });
  mk.ctx.window.innerWidth = 390;
  vm.runInContext(appFnSrc("spawnPhoneGitRepo"), mk.ctx);
  mk.run("renderTierPick()");
  assert.match(mk.reach.textContent, /tpl-token/);
  assert.match(mk.reach.textContent, /made when you start/);
  assert.doesNotMatch(mk.reach.textContent, /prod-admin/);
});

test("R27: Start uses another project: What it gets shows that project's credentials, a full-access AWS connection in the danger tone", () => {
  const assets = { ...ASSETS13, aws_connections: ["prod-admin"] };
  const pg = tpReachPage({
    profile: TPL13, cwd: "/home/u/code/culilab-assets", profiles: [TPL13, assets], spawnWsCheck: check13("/home/u/code/culilab-assets"),
    awscEntries: [{ name: "prod-admin", full_access: true }],
  });
  pg.run("renderTierPick()"); // the line is painted, and the reach with it: no separate call
  assert.strictEqual(pg.line.textContent, "Starting uses the project culilab-assets (its private copy).");
  const danger = pg.reach.querySelectorAll(".tone-danger");
  assert.ok(danger.length > 0 && danger[0].textContent.startsWith("AWS prod-admin (full access)"), pg.reach.textContent);
  assert.match(pg.reach.textContent, /prod-admin/);
  // The Template stays the one in the form.
  assert.strictEqual(pg.run("currentProfile().name"), "claude");
  // The copy exists: no "made when you start" row for it.
  assert.doesNotMatch(pg.reach.textContent, /made when you start/);
});

test("R27: a Template's one project converted by Start shows that project's credentials; a make shows the Template's (a Duplicate of it)", () => {
  const ops = { ...OPS13, aws_connections: ["ops-read"] };
  const tpl = { ...TPL13, tokens: ["tpl-token"] };
  const conv = tpReachPage({ profile: tpl, cwd: "/home/u/code/ops", profiles: [tpl, ops], spawnWsCheck: check13("/home/u/code/ops"), awscEntries: [{ name: "ops-read" }] });
  conv.run("renderTierPick()");
  assert.match(conv.line.textContent, /^Starting on Box makes claude-ops open on Box/);
  assert.match(conv.reach.textContent, /ops-read/);
  assert.doesNotMatch(conv.reach.textContent, /tpl-token/);
  assert.match(conv.reach.textContent, /made when you start/, "its copy is made at Start");
  const make = tpReachPage({ profile: tpl, cwd: "/home/u/code/newproj1", profiles: [tpl, ops], spawnWsCheck: check13("/home/u/code/newproj1"), awscEntries: [{ name: "ops-read" }] });
  make.run("renderTierPick()");
  assert.match(make.line.textContent, /^Starting makes the project newproj1/);
  assert.match(make.reach.textContent, /tpl-token/);
  assert.doesNotMatch(make.reach.textContent, /ops-read/);
  // Host picked: no plan, the Template's own reach again.
  conv.run('tierPick("host")');
  assert.doesNotMatch(conv.reach.textContent, /ops-read/);
});
