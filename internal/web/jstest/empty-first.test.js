"use strict";
// Welcome (design D18, batch C Task 12): step 2 keeps the D18 copy and adds, without Docker, a muted reason (a text node from
// /api/meta box_unavailable_reason), the server's next step and its install link. It has no button in any state (founder F3).
// Step 1 shows the box Claude-token state with batch A's paste component in place; the footer links to Settings and the docs.
// With Docker the screen is as before; the phone never builds this node.
// app.js needs a browser, so emptyFirstEl is cut out of its source and run over a tiny fake DOM.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node } = require("./fakedom.js");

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

function page({ boxRuntime = "", reason = "", daemon = "", metaLoaded = true, desktop = true, boxNextStep = "", boxInstallUrl = "" } = {}) {
  const document = { createElement: (t) => new Node(t, document), createElementNS: (ns, t) => new Node(t, document) };
  const opened = [];
  const mounts = [];
  const ctx = vm.createContext({
    document, console, boxRuntime, boxUnavailableReason: reason, boxDaemonReason: daemon, metaLoaded, boxNextStep, boxInstallUrl,
    drawerDesktop: () => desktop,
    openSpawnDialog: () => opened.push("spawn"), openSettings: (t) => opened.push("settings:" + t),
    storeFocusField: () => opened.push("unlock"),
    // batch A's component: the page records what it was mounted with (the host element and the opts)
    boxLoginMount: (host, o) => { mounts.push({ host, o }); opened.push("mount:" + (o.rememberFor || "")); return Promise.resolve(); },
    firstStartProfile: () => ({ name: "claude", runtime: "box" }),
    boxLoginNow: () => ({ account: "work", state: "none" }),
    refreshed: 0, profiles: [], localStorage: { getItem: () => null },
    refreshEmptyStateCalls: 0,
  });
  new vm.Script(require("./iconpage.js").ICON_SRC.replace(/^const /gm, "var "), { filename: "icons" }).runInContext(ctx);
  new vm.Script(fs.readFileSync(path.join(__dirname, "..", "static", "docslinks.js"), "utf8"), { filename: "docslinks" }).runInContext(ctx);
  const d = require("../static/deskshell.js");
  ctx.emptyFirstStartLine = d.emptyFirstStartLine;
  ctx.emptyFirstTokenLine = d.emptyFirstTokenLine;
  ctx.emptyFirstDocker = d.emptyFirstDocker;
  ctx.refreshEmptyState = () => { ctx.refreshEmptyStateCalls++; };
  vm.runInContext("var welcomeTokenOpen = false, welcomeNode = null, welcomeForm = null, welcomeFormMounting = false;\n" + ["emptyEl", "emptyLink", "emptyHero", "welcomeHeld", "emptyFirstEl", "emptyStateKey"].map((n) => fnSource(APP, n)).join("\n"), ctx);
  return { ctx, opened, mounts };
}
const all = (n, out = []) => { out.push(n); for (const c of n.children) all(c, out); return out; };
const byClass = (root, cls) => all(root).filter((n) => n.className.split(/\s+/).includes(cls));
const step2 = (root) => byClass(root, "empst-step")[1];

test("with Docker the screen is the D18 one: found, no button, no reason, no link", () => {
  const { ctx } = page({ boxRuntime: "runc" });
  const s = step2(ctx.emptyFirstEl());
  assert.ok(s.textContent.includes("Needs Docker (found)."));
  assert.strictEqual(all(s).filter((n) => n.tag === "button").length, 0);
  assert.strictEqual(all(s).filter((n) => n.tag === "a").length, 0);
  assert.strictEqual(byClass(s, "empst-why").length, 0);
});

test("without Docker: D18 copy kept, muted reason text and the install link, still no button", () => {
  const reason = "Docker is not installed";
  const { ctx, opened } = page({ reason });
  const s = step2(ctx.emptyFirstEl());
  assert.ok(s.textContent.includes("Needs Docker (not found)."));
  const why = byClass(s, "empst-why")[0];
  assert.ok(why.textContent.includes(reason));
  assert.strictEqual(byClass(why, "empst-reason")[0].textContent, reason);
  const a = all(s).find((n) => n.tag === "a");
  assert.strictEqual(a.textContent, "How to install Docker");
  assert.strictEqual(a.href, "https://docs.docker.com/engine/install/");
  assert.strictEqual(a.target, "_blank");
  assert.strictEqual(a.rel, "noopener noreferrer");
  assert.ok(a.className.split(/\s+/).includes("link"));
  assert.strictEqual(all(s).filter((n) => n.tag === "button").length, 0, "the Create box profile button is gone (F3)");
  assert.deepStrictEqual(opened, []);
});

// #385 (Mac run 2026-11-30): docker found, colima missing: the reason under the headline said "colima is not installed" while the
// headline said "Needs Docker (not found)". The headline names the tool the reason names (the two sentences the server sends word
// for word); any other reason keeps "Docker".
test("step 2 headline names what is missing: colima when the reason says colima, else Docker", () => {
  const head = (o) => step2(page(o).ctx.emptyFirstEl()).textContent;
  assert.ok(head({ reason: "colima is not installed" }).includes("Needs colima (not found)."));
  assert.ok(!head({ reason: "colima is not installed" }).includes("Needs Docker"));
  assert.ok(head({ reason: "Docker is not installed" }).includes("Needs Docker (not found)."));
  assert.ok(head({ reason: "run `culibox doctor` for details" }).includes("Needs Docker (not found)."));
  assert.ok(head({ reason: "" }).includes("Needs Docker (not found)."));
  // with a layer the reason is not read; before /api/meta answers nothing is claimed
  assert.ok(head({ boxRuntime: "runc", reason: "colima is not installed" }).includes("Needs Docker (found)."));
  assert.ok(head({ metaLoaded: false, reason: "colima is not installed" }).includes("Needs Docker."));
});

test("step 2 has no button in any state", () => {
  for (const o of [{ boxRuntime: "runc" }, { reason: "Docker is not installed" }, { boxRuntime: "runc", daemon: "Docker is not running" }])
    assert.strictEqual(all(step2(page(o).ctx.emptyFirstEl({ startTier: "box", token: "token" }))).filter((n) => n.tag === "button").length, 0, JSON.stringify(o));
});

test("step 2 without Docker: the reason, the server's next step and its link; today's link when the server sends none", () => {
  const NEXT = "Docker was not found when CuliBox started. Install Docker Engine, run `culibox box setup`, then restart CuliBox: stop culibox serve (Ctrl+C) and start it again.";
  const s = step2(page({ reason: "Docker is not installed", boxNextStep: NEXT, boxInstallUrl: "https://docs.docker.com/engine/install/" }).ctx.emptyFirstEl({ startTier: "box" }));
  assert.strictEqual(byClass(s, "empst-next")[0].textContent, NEXT);
  assert.strictEqual(all(s).filter((n) => n.tag === "a").length, 1);
  const mac = step2(page({ reason: "colima is not installed", boxNextStep: "colima was not found \u2026", boxInstallUrl: "" }).ctx.emptyFirstEl({ startTier: "box" }));
  assert.strictEqual(all(mac).filter((n) => n.tag === "a").length, 0);
  const old = step2(page({ reason: "Docker is not installed" }).ctx.emptyFirstEl({ startTier: "box" }));
  assert.strictEqual(all(old).find((n) => n.tag === "a").href, "https://docs.docker.com/engine/install/");
  assert.strictEqual(byClass(old, "empst-next").length, 0);
  // the server's text is text, never markup
  const evil = step2(page({ reason: "x", boxNextStep: "<img src=x onerror=1>" }).ctx.emptyFirstEl({ startTier: "box" }));
  assert.strictEqual(byClass(evil, "empst-next")[0].textContent, "<img src=x onerror=1>");
  assert.strictEqual(all(evil).filter((n) => n.tag === "img").length, 0);
});

test("a reason is text, never markup, and an empty reason draws no reason line", () => {
  const evil = "<img src=x onerror=1>";
  const { ctx } = page({ reason: evil });
  const r = byClass(ctx.emptyFirstEl(), "empst-reason")[0];
  assert.strictEqual(r.textContent, evil);
  assert.strictEqual(all(ctx.emptyFirstEl()).filter((n) => n.tag === "img").length, 0);
  const none = step2(page({ reason: "" }).ctx.emptyFirstEl());
  assert.strictEqual(byClass(none, "empst-reason").length, 0);
  assert.ok(all(none).find((n) => n.tag === "a"), "the link stays");
});

test("before /api/meta answers nothing about Docker is claimed", () => {
  const s = step2(page({ metaLoaded: false, reason: "x" }).ctx.emptyFirstEl());
  assert.ok(s.textContent.includes("Needs Docker."));
  assert.strictEqual(byClass(s, "empst-why").length, 0);
});

test("the phone path builds none of the new elements", () => {
  const s = step2(page({ reason: "Docker is not installed", desktop: false }).ctx.emptyFirstEl());
  assert.strictEqual(byClass(s, "empst-why").length, 0);
  assert.strictEqual(all(s).filter((n) => n.tag === "a").length, 0);
});

test("the repaint key changes when the reason does", () => {
  const k = (reason) => page({ reason }).ctx.emptyStateKey({ kind: "first", profiles: [] });
  assert.notStrictEqual(k("a"), k("b"));
});

// #154: the layer exists but its docker daemon cannot be used (/api/meta box_daemon_reason). Step 2 keeps
// "found" (Docker is installed) and says why a box cannot start right now, as a text node. No install link:
// Docker is installed.
test("a box layer whose daemon cannot be used: found, no button, the reason as text", () => {
  const { ctx } = page({ boxRuntime: "runc", daemon: "Docker is not running" });
  const s = step2(ctx.emptyFirstEl());
  assert.ok(s.textContent.includes("Needs Docker (found)."));
  const why = byClass(s, "empst-why")[0];
  assert.strictEqual(byClass(why, "empst-reason")[0].textContent, "Boxes can't start right now: Docker is not running.");
  assert.strictEqual(all(s).filter((n) => n.tag === "a").length, 0, "no install link for an installed docker");
  assert.strictEqual(all(s).filter((n) => n.tag === "button").length, 0);
  const evil = byClass(page({ boxRuntime: "runc", daemon: "<img src=x onerror=1>" }).ctx.emptyFirstEl(), "empst-reason")[0];
  assert.strictEqual(evil.textContent, "Boxes can't start right now: <img src=x onerror=1>.");
  for (const none of [page({ boxRuntime: "runc" }), page({ boxRuntime: "runc", daemon: "x", metaLoaded: false }), page({ boxRuntime: "runc", daemon: "x", desktop: false })]) {
    assert.strictEqual(byClass(none.ctx.emptyFirstEl(), "empst-why").length, 0);
  }
  // No layer: the no-layer reason is the one shown, the daemon one is not added.
  const noLayer = byClass(page({ boxRuntime: "", reason: "Docker is not installed", daemon: "Docker is not running" }).ctx.emptyFirstEl(), "empst-reason");
  assert.deepStrictEqual(noLayer.map((n) => n.textContent), ["Docker is not installed"]);
});

test("the repaint key changes when the daemon reason does, with a layer only", () => {
  const k = (boxRuntime, daemon) => page({ boxRuntime, daemon }).ctx.emptyStateKey({ kind: "first", profiles: [] });
  assert.notStrictEqual(k("runc", "Docker is not running"), k("runc", ""));
  assert.strictEqual(k("", "Docker is not running"), k("", ""));
});

test("step 1 follows the model's tier: a boxed first profile is not called 'on this machine'", () => {
  const step1 = (root) => byClass(root, "empst-step")[0];
  // "Works now." for a box needs Docker usable and a box token set (model.token === "token", from welcomeToken).
  const boxed = step1(page({ boxRuntime: "runc" }).ctx.emptyFirstEl({ startTier: "box", token: "token" })).textContent;
  assert.ok(boxed.includes("in a box that sees only the folder you choose. Works now."));
  assert.ok(!boxed.includes("on this machine"));
  const noToken = step1(page({ boxRuntime: "runc" }).ctx.emptyFirstEl({ startTier: "box", token: "none" })).textContent;
  assert.ok(noToken.includes("in a box that sees only the folder you choose.") && !noToken.includes("Works now."));
  assert.ok(step1(page({ boxRuntime: "runc" }).ctx.emptyFirstEl()).textContent.includes("on this machine"));
});
test("the empty-state key carries the tier, so the screen repaints when the profiles arrive", () => {
  const { ctx } = page();
  assert.notStrictEqual(ctx.emptyStateKey({ kind: "first", profiles: [], startTier: "box" }), ctx.emptyStateKey({ kind: "first", profiles: [], startTier: "" }));
});

test("step 1 token line: the paste action mounts batch A's component in place; Unlock focuses the store field", () => {
  const { ctx, opened, mounts } = page({ boxRuntime: "runc" });
  const s1 = (m) => byClass(ctx.emptyFirstEl(m), "empst-step")[0];
  const none = s1({ startTier: "box", token: "none" });
  assert.strictEqual(byClass(none, "empst-token")[0].textContent.startsWith("Claude token for boxes: not set."), true);
  assert.ok(byClass(none, "empst-token")[0].textContent.includes("that login stays only in that box"));
  const paste = all(none).find((n) => n.tag === "button" && n.textContent === "Paste a setup-token");
  assert.ok(paste.className.split(/\s+/).includes("link"));
  paste.onclick();
  assert.deepStrictEqual(opened.slice(-1), ["mount:claude"], "remembered for the profile New session opens on");
  assert.strictEqual(mounts.length, 1);
  assert.ok(byClass(none, "empst-token-form").includes(mounts[0].host), "the component draws inside the step");
  assert.strictEqual(mounts[0].o.account, undefined, "no account row: boxLoginTarget decides");
  assert.strictEqual(mounts[0].o.forAccount, "work", "from the account the profile's next session uses");
  all(s1({ startTier: "box", token: "locked" })).find((n) => n.textContent === "Unlock").onclick();
  assert.deepStrictEqual(opened.slice(-1), ["unlock"]);
  assert.strictEqual(byClass(s1({ startTier: "box", token: "token" }), "empst-token")[0].textContent, "Claude token for boxes: set.");
  assert.strictEqual(byClass(s1({ startTier: "box", token: "" }), "empst-token").length, 0, "nothing before the accounts load");
  assert.strictEqual(byClass(s1({ startTier: "host", token: "none" }), "empst-token").length, 0, "host tier: as today");
  const phone = page({ boxRuntime: "runc", desktop: false }).ctx;
  assert.strictEqual(byClass(byClass(phone.emptyFirstEl({ startTier: "box", token: "none" }), "empst-step")[0], "empst-token").length, 0, "desktop only");
});

test("C-L5: while the component is open the empty state is held; saving or cancelling clears the hold, empties the host and repaints", async () => {
  const { ctx, mounts } = page({ boxRuntime: "runc" });
  const s1 = byClass(ctx.emptyFirstEl({ startTier: "box", token: "none" }), "empst-step")[0];
  assert.strictEqual(vm.runInContext("welcomeTokenOpen", ctx), false);
  all(s1).find((n) => n.textContent === "Paste a setup-token").onclick();
  assert.strictEqual(vm.runInContext("welcomeTokenOpen", ctx), true, "set on mount");
  const { host, o } = mounts[0];
  host.append(ctx.document.createElement("div"));
  o.onCancel();
  assert.strictEqual(vm.runInContext("welcomeTokenOpen", ctx), false, "cleared before the repaint");
  assert.strictEqual(host.children.length, 0);
  assert.strictEqual(ctx.refreshEmptyStateCalls, 1);
  all(s1).find((n) => n.textContent === "Paste a setup-token").onclick();
  mounts[1].o.onSaved("claude-box");
  assert.strictEqual(vm.runInContext("welcomeTokenOpen", ctx), false);
  assert.strictEqual(ctx.refreshEmptyStateCalls, 2);
});

test("I2: a component that finished with no field to type in does not freeze Welcome; Paste works again", async () => {
  const { ctx, mounts } = page({ boxRuntime: "runc" });
  const s1 = byClass(ctx.emptyFirstEl({ startTier: "box", token: "none" }), "empst-step")[0];
  const paste = () => all(s1).find((n) => n.textContent === "Paste a setup-token");
  paste().onclick();
  assert.strictEqual(vm.runInContext("welcomeHeld()", ctx), true, "held while the mount is in flight");
  await new Promise((r) => setImmediate(r)); // the mount finished: it drew only an error line (the store details could not be read)
  mounts[0].host.append(Object.assign(ctx.document.createElement("div"), { className: "ent-err" }));
  assert.strictEqual(vm.runInContext("welcomeHeld()", ctx), false, "no field: nothing to protect");
  paste().onclick();
  assert.strictEqual(mounts.length, 2, "Paste mounts again");
  // A finished mount that drew a field (the paste field, or the store form's) keeps its hold.
  await new Promise((r) => setImmediate(r));
  mounts[1].host.replaceChildren(ctx.document.createElement("input"));
  assert.strictEqual(vm.runInContext("welcomeHeld()", ctx), true);
  paste().onclick();
  assert.strictEqual(mounts.length, 2, "an open form is not mounted over");
});

test("macOS shape: the store form has a button and no field, then Create re-mounts the paste field into the same host; Paste does not mount over it", async () => {
  const { ctx, mounts } = page({ boxRuntime: "runc" });
  const s1 = byClass(ctx.emptyFirstEl({ startTier: "box", token: "none" }), "empst-step")[0];
  const paste = () => all(s1).find((n) => n.textContent === "Paste a setup-token");
  paste().onclick();
  const host = mounts[0].host;
  await new Promise((r) => setImmediate(r));
  host.replaceChildren(ctx.document.createElement("button")); // credStoreCreateNode on macOS: one button, no passphrase
  assert.strictEqual(vm.runInContext("welcomeHeld()", ctx), false, "nothing typed yet: not in force");
  const field = ctx.document.createElement("input"); // Create finished: boxLoginMount re-draws into the same host
  host.replaceChildren(field);
  assert.strictEqual(vm.runInContext("welcomeHeld()", ctx), true, "back in force once the field appears");
  assert.strictEqual(vm.runInContext("welcomeTokenOpen", ctx), true, "the flag was never cleared by a look");
  paste().onclick();
  assert.strictEqual(mounts.length, 1, "Paste does not mount over the typed field");
  assert.strictEqual(host.children[0], field);
});

test("the footer's Settings words are links, plus How CuliBox works", () => {
  const { ctx, opened } = page();
  const hint = byClass(ctx.emptyFirstEl({ startTier: "box" }), "empst-hint").pop();
  assert.ok(hint.textContent.startsWith("Settings \u2192 "));
  for (const [t, want] of [["Projects", "settings:manage"], ["Credentials", "settings:creds"]]) {
    const b = all(hint).find((n) => n.textContent === t);
    assert.strictEqual(b.tag, "button");
    b.onclick();
    assert.strictEqual(opened.pop(), want);
  }
  const a = all(hint).find((n) => n.tag === "a");
  assert.strictEqual(a.textContent, "How CuliBox works");
  assert.ok(hint.textContent.includes("\u00b7"), "a dot between the Settings links and the docs link");
  assert.ok(hint.children.findIndex((c) => c.textContent === "\u00b7") === hint.children.indexOf(a) - 1, "the dot sits right before How CuliBox works");
  assert.strictEqual(a.target, "_blank");
  assert.strictEqual(a.rel, "noopener noreferrer");
  assert.strictEqual(a.href, "https://github.com/culiops/culibox/blob/main/README.md", "Task 14's helper, not a literal");
  assert.ok(a.className.split(/\s+/).includes("docs-link"));
  ctx.docsSetVersion("v0.40.0");
  const b = all(byClass(ctx.emptyFirstEl({ startTier: "box" }), "empst-hint").pop()).find((n) => n.tag === "a");
  assert.strictEqual(b.href, "https://github.com/culiops/culibox/blob/v0.40.0/README.md", "pinned to the running version");
});

test("the repaint key follows the token state and the next step", () => {
  const { ctx } = page();
  const k = (o) => ctx.emptyStateKey({ kind: "first", profiles: [], startTier: "box", ...o });
  assert.notStrictEqual(k({ token: "none" }), k({ token: "token" }));
  assert.notStrictEqual(k({ token: "locked" }), k({ token: "none" }));
  const k2 = (boxNextStep) => page({ boxNextStep }).ctx.emptyStateKey({ kind: "first", profiles: [], startTier: "box" });
  assert.notStrictEqual(k2("a"), k2("b"));
});

test("Welcome's first step says Box for a project whose saved tier is unknown, as New session preselects it", () => {
  const tierOf = (profile) => new Function("firstStartProfile", "return (" + fnSource(APP, "firstStartTier") + ")();")(() => profile);
  assert.strictEqual(tierOf({ runtime: "host" }), "host");
  assert.strictEqual(tierOf({ runtime: "host", saved_tier_unknown: true }), "box");
  assert.strictEqual(tierOf(null), "");
});

test("source: the token reads only on the desktop, from the account list and the whole choices store; Welcome keeps one pick for tier and token", () => {
  const input = fnSource(APP, "emptyStateInput");
  assert.match(input, /drawerDesktop\(\)[^\n]*welcomeToken\(\{[^}]*accounts: accountsCache[^}]*choices: spawnChoicesRead\(/);
  assert.match(fnSource(APP, "firstStartTier"), /firstStartProfile\(\)/);
  assert.match(fnSource(APP, "firstStartProfile"), /pickSpawnProfile\(profiles, loadLastSpawn\(\), window\.shellProfile \|\| "", loadSpawnTried\(\)\)/);
});
