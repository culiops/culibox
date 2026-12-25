"use strict";
// #142, the New session half: with no Docker (or no colima) the dialog says so, blocks a box profile's Spawn with
// the reason and keeps the server's containment refusal on its own error line. The decisions are pure
// (spawnBoxGate, spawnReachNeedsBox, spawnBoxRefusalLine, profileTouchLine in spawnpreview.js; the status/code test
// in spawnform.js); syncSpawnGate (spawnpanel.js) and the submit handler (app.js) are cut out of their source and run
// over the shared fake DOM / checked at the source level, since app.js needs a browser.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node } = require("./fakedom.js");
const { profileTouchLine, spawnBoxGate, spawnPhoneGate, spawnReachNeedsBox, spawnBoxRefusalLine } = require("../static/spawnpreview.js");
const { spawnRefusedBoxUnavailable } = require("../static/spawnform.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

const boxProfile = { name: "aws-ops", runtime: "box", runtime_asked: "box", bin: "claude", aws_connections: ["staging"] };
const copyProfile = { name: "gitops", runtime: "box", clone_of: "/home/u/infra" };
const ctxProfile = { name: "reader", runtime: "box", context_paths: ["/home/u/docs"] };
const plainProfile = { name: "claude", runtime: "box", bin: "claude" }; // asks for nothing: resolves to box
const hostProfile = { name: "bash", runtime: "host", runtime_asked: "host", bin: "/bin/bash" };
const NONE = { metaLoaded: true, boxRuntime: "", boxUnavailableReason: "Docker is not installed", boxDaemonReason: "" };

test("touch line: a profile that needs a box does not read 'host · not contained' when there is no box layer", () => {
  for (const p of [boxProfile, copyProfile, ctxProfile]) assert.strictEqual(profileTouchLine(p, ""), "needs a box · unavailable", p.name);
  // A profile that asks for nothing really does run on this machine, uncontained; a host one says what it is.
  assert.strictEqual(profileTouchLine(plainProfile, ""), "");
  assert.strictEqual(profileTouchLine(hostProfile, ""), "");
  // With a layer, or before /api/meta answered, nothing changes.
  assert.strictEqual(profileTouchLine(boxProfile, "runc"), "aws staging");
  assert.strictEqual(profileTouchLine(boxProfile, undefined), "aws staging");
});

test("gate, no box layer: a box profile is blocked with the reason, in the words of the profile page", () => {
  const g = spawnBoxGate({ ...NONE, profile: boxProfile, tier: "" });
  assert.strictEqual(g.show, true);
  assert.strictEqual(g.blocked, true);
  assert.strictEqual(g.tone, "error");
  assert.strictEqual(g.line, "Boxes are unavailable on this machine: Docker is not installed.");
  assert.strictEqual(g.more, "Sessions of this project can't start until Docker is installed.");
  assert.strictEqual(g.text, g.line + " " + g.more);
  for (const p of [copyProfile, ctxProfile]) assert.strictEqual(spawnBoxGate({ ...NONE, profile: p, tier: "" }).blocked, true, p.name);
  const colima = spawnBoxGate({ ...NONE, boxUnavailableReason: "colima is not installed", profile: boxProfile, tier: "" });
  assert.strictEqual(colima.more, "Sessions of this project can't start until colima is installed.");
  const doctor = spawnBoxGate({ ...NONE, boxUnavailableReason: "run `culibox doctor` for details", profile: boxProfile, tier: "" });
  assert.strictEqual(doctor.line, "Boxes are unavailable on this machine: run `culibox doctor` for details.");
  assert.strictEqual(doctor.more, "Sessions of this project can't start until boxes are available.");
  const bare = spawnBoxGate({ ...NONE, boxUnavailableReason: "", profile: boxProfile, tier: "" });
  assert.strictEqual(bare.line, "Boxes are unavailable on this machine.");
});

test("gate, no box layer: a profile that does not need one is not blocked and the line is quiet", () => {
  const host = spawnBoxGate({ ...NONE, profile: hostProfile, tier: "" });
  assert.deepStrictEqual([host.show, host.blocked, host.tone, host.more], [true, false, "quiet", ""]);
  assert.strictEqual(host.line, "Boxes are unavailable on this machine: Docker is not installed.");
  assert.strictEqual(host.text, "");
  const plain = spawnBoxGate({ ...NONE, profile: plainProfile, tier: "" });
  assert.deepStrictEqual([plain.show, plain.blocked, plain.tone], [true, false, "quiet"]);
  assert.strictEqual(plain.more, "Until it is, sessions start on this machine, uncontained.");
  assert.strictEqual(spawnBoxGate({ ...NONE, boxUnavailableReason: "colima is not installed", profile: plainProfile, tier: "" }).more, "Until it is, sessions start on this machine, uncontained.");
});

test("gate: says nothing before /api/meta answers, with no profile, or with boxes working", () => {
  const none = { show: false, tone: "", line: "", more: "", blocked: false, noLayer: false, text: "", link: "" };
  assert.deepStrictEqual(spawnBoxGate({ ...NONE, metaLoaded: false, profile: boxProfile, tier: "" }), none);
  assert.deepStrictEqual(spawnBoxGate({ ...NONE, profile: null, tier: "" }), none);
  assert.deepStrictEqual(spawnBoxGate({ metaLoaded: true, boxRuntime: "runc", boxUnavailableReason: "", boxDaemonReason: "", profile: boxProfile, tier: "box" }), none);
  assert.deepStrictEqual(spawnBoxGate(), none);
});

test("gate, layer present but its daemon unusable (#154): the boxed tier is blocked for the named reasons only", () => {
  const live = { metaLoaded: true, boxRuntime: "runc", boxUnavailableReason: "", profile: boxProfile };
  for (const r of ["Docker is not running", "no permission to use Docker", "Docker Desktop is not supported on Linux"]) {
    const g = spawnBoxGate({ ...live, boxDaemonReason: r, tier: "box" });
    assert.deepStrictEqual([g.show, g.blocked, g.tone, g.noLayer], [true, true, "error", false], r);
    assert.strictEqual(g.line, "Boxes can't start right now: " + r + ".");
    assert.strictEqual(g.more, "Sessions of this project can't start until that is fixed.");
  }
  // The doctor pointer is not a refusal: the spawn's own docker calls may still work. It warns and lets it through.
  const maybe = spawnBoxGate({ ...live, boxDaemonReason: "run `culibox doctor` for details", tier: "box" });
  assert.deepStrictEqual([maybe.show, maybe.blocked, maybe.tone], [true, false, "error"]);
  assert.strictEqual(maybe.more, "Sessions of this project may fail to start.");
  // The user picked host for this run: nothing is wrong with it. No tier shown yet counts as the boxed default.
  assert.strictEqual(spawnBoxGate({ ...live, boxDaemonReason: "Docker is not running", tier: "host" }).show, false);
  assert.strictEqual(spawnBoxGate({ ...live, boxDaemonReason: "Docker is not running", tier: "" }).blocked, true);
  // No daemon reason: no line.
  assert.strictEqual(spawnBoxGate({ ...live, boxDaemonReason: "", tier: "box" }).show, false);
});

test("reach box for a box profile with no boxes: says it needs one and why, never 'whole user account' or 'not contained'", () => {
  const rows = spawnReachNeedsBox("Docker is not installed");
  assert.deepStrictEqual(rows.map((r) => r.k), ["Needs", "Reach"]);
  assert.strictEqual(rows[0].v, "A box (unavailable: Docker is not installed)");
  assert.strictEqual(rows[0].tone, "warn");
  assert.strictEqual(rows[1].v, "Nothing: it can't start without a box");
  assert.strictEqual(spawnReachNeedsBox("")[0].v, "A box (unavailable)");
  assert.ok(!/whole user|not contained/i.test(JSON.stringify(rows)));
});

test("refusal line (desktop dialog): plain words from what the page knows, the server's sentence otherwise", () => {
  const msg = "containment unavailable: boxes are not available: Docker was not found when CuliBox started. Install Docker Engine, run `culibox box setup`, then restart CuliBox: stop `culibox serve` (Ctrl+C) and start it again. To run this session without a box, start it on Host (not contained).";
  const noLayer = spawnBoxRefusalLine({ ...NONE, message: msg });
  assert.strictEqual(noLayer, "Boxes are unavailable on this machine: Docker is not installed. Sessions of this project can't start until Docker is installed.");
  assert.ok(!/runtime|tier|boot log/.test(noLayer), "no API words");
  assert.strictEqual(spawnBoxRefusalLine({ ...NONE, boxUnavailableReason: "", message: msg }), "Boxes are unavailable on this machine. Sessions of this project can't start until boxes are available.");
  // A layer whose daemon went away since the page loaded: the page knows the reason.
  assert.strictEqual(spawnBoxRefusalLine({ metaLoaded: true, boxRuntime: "runc", boxDaemonReason: "Docker is not running", message: msg }), "Boxes can't start right now: Docker is not running.");
  // Any other containment refusal (egress down, clone failed, SSO check) is already a plain, actionable sentence.
  const other = "containment unavailable: egress control is not running, so no box can start";
  assert.strictEqual(spawnBoxRefusalLine({ metaLoaded: true, boxRuntime: "runc", boxDaemonReason: "", message: other }), other);
  assert.strictEqual(spawnBoxRefusalLine({ metaLoaded: false, boxRuntime: "", boxUnavailableReason: "", message: other }), other, "unknown before /api/meta answers: the server's words");
  // The doctor pointer is vaguer than what the server said: the server's sentence stays.
  assert.strictEqual(spawnBoxRefusalLine({ metaLoaded: true, boxRuntime: "runc", boxDaemonReason: "run `culibox doctor` for details", message: other }), other);
  assert.strictEqual(spawnBoxRefusalLine({ metaLoaded: true, boxRuntime: "runc", boxDaemonReason: "no permission to use Docker", message: other }), "Boxes can't start right now: no permission to use Docker.");
});

test("spawnRefusedBoxUnavailable: only a 400 carrying the box_unavailable code", () => {
  assert.strictEqual(spawnRefusedBoxUnavailable(400, "box_unavailable"), true);
  assert.strictEqual(spawnRefusedBoxUnavailable(400, ""), false);
  assert.strictEqual(spawnRefusedBoxUnavailable(503, "box_unavailable"), false);
  assert.strictEqual(spawnRefusedBoxUnavailable(400, "not_shared"), false);
  assert.strictEqual(spawnRefusedBoxUnavailable(503, "vm_restarting"), false);
  assert.strictEqual(spawnRefusedBoxUnavailable(undefined, undefined), false);
});

// ---- syncSpawnGate over a fake DOM -----------------------------------------------------------------------------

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

function dialog(over) {
  const doc = {};
  const mk = (t) => new Node(t, doc);
  const nobox = mk("div"); nobox.hidden = true;
  const go = mk("button");
  const err = mk("div");
  err.scrolls = [];
  err.scrollIntoView = (o) => { err.scrolls.push(o); };
  const els = { "spawn-nobox": nobox, "spawn-err": err, "spawn-go": go };
  const ctx = vm.createContext({
    document: { createElement: mk }, console,
    metaLoaded: true, boxRuntime: "", boxUnavailableReason: "Docker is not installed", boxDaemonReason: "", boxNextStep: "", boxInstallUrl: "", spawnBusy: false, spawnGateErr: "",
    desktop: true, profile: boxProfile, tier: "",
    drawerDesktop: () => ctx.desktop,
    currentProfile: () => ctx.profile,
    segValue: () => ctx.tier,
    spawnWhere: () => ({ runtime: ctx.tier }),
    $: (id) => els[id] || (id === "spawn" ? { querySelector: () => go } : null),
    setDialogError: (_id, msg) => { err.textContent = msg || ""; },
    ...over,
  });
  vm.runInContext(read("credentials.js").match(/function setDisabledReason[\s\S]*?\n}\n/)[0], ctx);
  vm.runInContext(["spawnNeedsBox", "spawnBoxGate", "spawnPhoneGate", "spawnReachNeedsBox", "spawnBoxRefusalLine"].map((n) => fnSource(read("spawnpreview.js"), n)).join("\n"), ctx);
  ctx.spawnDep = (name, file) => require(path.join(STATIC, file))[name]; // the browser reads the page global
  vm.runInContext(["spawnPanelOn", "spawnPanelEl", "spawnGateInput", "syncSpawnGate", "spawnGateReveal"].map((n) => fnSource(read("spawnpanel.js"), n)).join("\n"), ctx);
  return { ctx, nobox, go, err };
}
const all = (n, out = []) => { out.push(n); for (const c of n.children) all(c, out); return out; };

test("syncSpawnGate: no boxes + a box profile draws the red block and marks Spawn blocked with the reason", () => {
  const { ctx, nobox, go } = dialog();
  const g = ctx.syncSpawnGate();
  assert.strictEqual(g.blocked, true);
  assert.strictEqual(nobox.hidden, false);
  assert.strictEqual(nobox.textContent, "Boxes are unavailable on this machine: Docker is not installed.Sessions of this project can't start until Docker is installed.");
  assert.ok(nobox.className.split(/\s+/).includes("err"));
  const kids = nobox.children.map((c) => c.className);
  assert.deepStrictEqual(kids, ["nb-line", "nb-more"]);
  assert.strictEqual(go.attrs["aria-disabled"], "true");
  assert.strictEqual(go.attrs.title, g.text);
  assert.strictEqual(go.disabled, false, "aria-disabled keeps the reason hoverable");
});

test("syncSpawnGate: a host profile gets the quiet line and a live Spawn; boxes working clears everything", () => {
  const { ctx, nobox, go } = dialog({ profile: hostProfile });
  const g = ctx.syncSpawnGate();
  assert.strictEqual(g.blocked, false);
  assert.strictEqual(nobox.hidden, false);
  assert.ok(!nobox.className.split(/\s+/).includes("err"));
  assert.strictEqual(go.attrs["aria-disabled"], undefined);
  assert.strictEqual(go.attrs.title, undefined);
  ctx.boxRuntime = "runc"; ctx.boxUnavailableReason = ""; ctx.profile = boxProfile; ctx.tier = "box";
  ctx.syncSpawnGate();
  assert.strictEqual(nobox.hidden, true);
  assert.strictEqual(nobox.textContent, "");
  assert.strictEqual(go.attrs["aria-disabled"], undefined);
});

test("syncSpawnGate, phone: no box layer + a box profile: Start waits, the reason and next step are on the error line, no block drawn", () => {
  const { ctx, nobox, go, err } = dialog({ desktop: false, boxNextStep: NEXT });
  const g = ctx.syncSpawnGate();
  assert.strictEqual(g.blocked, true);
  assert.strictEqual(nobox.hidden, true, "no new phone layout");
  // M-1: the phone's gated Spawn is a real disabled (it looks off and takes no press); the desktop keeps aria-disabled.
  assert.strictEqual(go.disabled, true);
  assert.strictEqual(go.attrs["aria-disabled"], undefined);
  assert.strictEqual(go.attrs.title, undefined);
  assert.strictEqual(err.textContent, "Boxes are unavailable on this machine: Docker is not installed. " + NEXT);
  ctx.profile = hostProfile;
  ctx.syncSpawnGate();
  assert.strictEqual(err.textContent, "", "a host profile: the line goes and Start is live");
  assert.strictEqual(go.disabled, false);
  assert.strictEqual(go.attrs["aria-disabled"], undefined);
});

test("syncSpawnGate, desktop: Spawn stays aria-disabled, never the disabled attribute (M-1 changes the phone only)", () => {
  const { ctx, go } = dialog();
  ctx.syncSpawnGate();
  assert.strictEqual(go.disabled, false);
  assert.strictEqual(go.attrs["aria-disabled"], "true");
});

// E1: a disabled Spawn gets no press, so the reason is brought into view when the gate engages (the dialog opens on it), not on a press.
test("spawnGateReveal, phone: scrolls the gate's own reason into view once; nothing on the desktop, with no gate, or for another note", () => {
  const { ctx, err } = dialog({ desktop: false, boxNextStep: NEXT });
  ctx.spawnGateReveal();
  assert.deepStrictEqual(err.scrolls, [], "no gate text yet: nothing to show");
  ctx.syncSpawnGate();
  err.scrolls.length = 0; // the setDialogError of the real page scrolls too; the spy here is only the reveal's
  ctx.spawnGateReveal();
  assert.strictEqual(JSON.stringify(err.scrolls), '[{"block":"nearest"}]');
  err.textContent = "Could not refresh profiles: x";
  ctx.spawnGateReveal();
  assert.strictEqual(err.scrolls.length, 1, "another note is not scrolled to as if it were the reason");
  const desk = dialog({ desktop: true });
  desk.ctx.syncSpawnGate();
  desk.ctx.spawnGateReveal();
  assert.deepStrictEqual(desk.err.scrolls, []);
});

test("source: the dialog opens on the reveal, after the name field's focus; the error line is an alert, and clears the fixed footer", () => {
  const open = fnSource(APP, "openSpawnDialog");
  assert.ok(open.indexOf("spawnGateReveal()") > open.indexOf('$("sess-name").focus()'), "after the focus, which can scroll the form back up");
  assert.match(read("index.html"), /<div class="dlg-err span2" id="spawn-err" role="alert"><\/div>/);
  const css = read("app.css");
  assert.match(css, /#spawn-modal #spawn-err \{ scroll-margin-bottom: 76px; \}/);
  assert.match(css, /#spawn-modal \.dlg-body \{ padding: 16px 13px 76px; \}/, "the 76px is the body's footer room");
  assert.match(css, /#spawn-modal \.spawn-actions \{\s*position: fixed;[^}]*height: 64px;/);
});

test("syncSpawnGate, phone: a daemon problem is not gated (the server re-checks; its refusal comes back to the dialog)", () => {
  const { ctx, go } = dialog({ desktop: false, boxRuntime: "runc", boxDaemonReason: "Docker is not running" });
  assert.strictEqual(ctx.syncSpawnGate().blocked, false);
  assert.strictEqual(go.attrs["aria-disabled"], undefined);
});

test("spawnPhoneGate: blocked only for no layer; never draws the block; text only when blocked", () => {
  const none = spawnBoxGate({ ...NONE, profile: boxProfile, tier: "" });
  const p = spawnPhoneGate(none);
  assert.deepStrictEqual([p.blocked, p.noLayer, p.show, p.text], [true, true, false, none.text]);
  const daemon = spawnPhoneGate(spawnBoxGate({ metaLoaded: true, boxRuntime: "runc", boxDaemonReason: "Docker is not running", profile: boxProfile, tier: "box" }));
  assert.deepStrictEqual([daemon.blocked, daemon.show, daemon.text], [false, false, ""]);
  const host = spawnPhoneGate(spawnBoxGate({ ...NONE, profile: hostProfile, tier: "" }));
  assert.deepStrictEqual([host.blocked, host.show, host.text], [false, false, ""]);
  assert.deepStrictEqual([spawnPhoneGate(undefined).blocked, spawnPhoneGate(undefined).show], [false, false]);
});

test("syncSpawnGate: an empty Other… opens Change on the desktop, also when something else blocks first; not on the phone", () => {
  for (const [desktop, boxRuntime, want] of [[true, "docker", [true]], [true, "", [true]], [false, "docker", []]]) {
    const opened = [];
    const { ctx, go } = dialog({ desktop, boxRuntime, optCustomBlock: () => "Type a model id, or pick one from the list.", spawnOptsOpen: (on) => opened.push(on) });
    const g = ctx.syncSpawnGate();
    assert.strictEqual(g.blocked, true);
    assert.deepStrictEqual(opened, want);
    assert.ok(go, "Start is there");
  }
});

test("syncSpawnGate, phone: another note on the error line is not overwritten, and an in-flight Spawn is not re-enabled", () => {
  const { ctx, err } = dialog({ desktop: false });
  err.textContent = "Could not refresh profiles: x";
  ctx.syncSpawnGate();
  assert.strictEqual(err.textContent, "Could not refresh profiles: x");
  const busy = dialog({ spawnBusy: true });
  busy.go.disabled = true;
  busy.ctx.syncSpawnGate();
  assert.strictEqual(busy.go.disabled, true, "setDisabledReason would have cleared the in-flight disable");
});

test("syncSpawnGate: the blocked-submit message leaves the error line when the profile no longer needs one", () => {
  const { ctx, err } = dialog();
  const g = ctx.syncSpawnGate();
  ctx.spawnGateErr = g.text; err.textContent = g.text; // what a blocked submit writes (app.js)
  ctx.syncSpawnGate();
  assert.strictEqual(err.textContent, g.text, "still blocked: the line stays");
  ctx.profile = hostProfile;
  ctx.syncSpawnGate();
  assert.strictEqual(err.textContent, "", "switched to a host profile: the stale refusal is gone");
  err.textContent = "Could not refresh profiles: x"; // another note is not ours to clear
  ctx.syncSpawnGate();
  assert.strictEqual(err.textContent, "Could not refresh profiles: x");
});

// ---- the submit handler and the other call sites (app.js needs a browser: source-level) ----------------------

const APP = read("app.js");
const HTML = read("index.html");
const submit = APP.slice(APP.indexOf('$("spawn").addEventListener("submit"'), APP.indexOf("// The row's actions menu."));

test("submit: a blocked Spawn never posts and says why; the containment refusal stays in the dialog", () => {
  assert.ok(submit.length > 500, "submit handler found");
  const gate = submit.indexOf("syncSpawnGate()");
  const busy = submit.indexOf("spawnBusy = true", submit.indexOf("return;", submit.indexOf("setDialogError(\"spawn-modal\", gate.text)"))); // the one that starts the POST
  assert.ok(gate > 0 && gate < busy, "the gate is read before anything is sent");
  assert.match(submit.slice(gate, busy), /if \(gate\.blocked\)[\s\S]*setDialogError\("spawn-modal", gate\.text\)[\s\S]*return;/);
  const branch = submit.indexOf("spawnRefusedBoxUnavailable(e.status, e.code)");
  const toast = submit.indexOf('showToast("Spawn failed: "');
  assert.ok(branch > 0 && branch < toast, "the dialog branch comes before the toast fallback");
  const arm = submit.slice(branch, submit.indexOf("} else {", branch));
  assert.match(arm, /spawnUnavailMsg = spawnBoxRefusalLine\(/);
  assert.match(arm, /spawnShowRefusal\(spawnUnavailMsg, e\.body\)/, "the line, and the server's one next step after it (#425)");
  assert.match(submit, /spawnNextClear\(\)/, "the stale line and its control are cleared on the next try like the Keychain one");
  assert.ok(!arm.includes("closeSpawn()") && !arm.includes("showToast"), "the dialog and its form (name, first message, workspace) stay as they were");
  // A daemon-down block is not final: the meta is re-read first, and only a block that survives it refuses (a stale
  // "Docker is not running" must not trap the user once Docker is back). No layer is not re-read: boot decided that.
  const first = submit.indexOf("let gate = syncSpawnGate();");
  assert.ok(first > 0 && first < busy);
  const retry = submit.slice(first, submit.indexOf("if (gate.blocked) {", first + 40));
  assert.match(retry, /if \(gate\.blocked && !gate\.noLayer\) \{[\s\S]*spawnBusy = true;[\s\S]*await refreshBoxMeta\(\)[\s\S]*spawnBusy = false;[\s\S]*gate = syncSpawnGate\(\);/);
  // Re-synced once the button is restored, so a blocked profile is not left looking live.
  assert.match(submit.slice(submit.indexOf("} finally {")), /syncSpawnGate\(\)/);
});

test("submit: the containment refusal stays in the dialog on the phone too; the raw sentence never reaches a toast", () => {
  const branch = submit.indexOf("spawnRefusedBoxUnavailable(e.status, e.code)");
  assert.doesNotMatch(submit.slice(branch, branch + 80), /drawerDesktop\(\)/);
});

test("opening the dialog re-syncs the gate after it resets the error line, so the phone's reason is not wiped", () => {
  const open = fnSource(APP, "openSpawnDialog");
  const reset = open.indexOf('setDialogError("spawn-modal", fresh ?');
  assert.ok(reset > 0 && open.indexOf("syncSpawnGate()", reset) > reset);
});

test("submit: a refusal that names your input stays in the dialog on the desktop, with the form as it was", () => {
  const arm = submit.slice(submit.indexOf("spawnRefusedNamesInput(e.status, e.code)"), submit.indexOf("} else {", submit.indexOf("spawnRefusedNamesInput(e.status, e.code)")));
  assert.ok(arm.length > 0, "the arm exists");
  assert.match(arm, /drawerDesktop\(\)/, "the phone keeps its toast for these (F4: no new phone behaviour)");
  assert.match(arm, /spawnShowRefusal\(spawnUnavailMsg, e\.body\)/);
  assert.match(arm, /spawnInputRefusalLine\(e\.code, e\.message\)/);
  assert.ok(!arm.includes("closeSpawn()") && !arm.includes("showToast"));
  assert.ok(submit.indexOf("spawnRefusedNamesInput(") < submit.indexOf('showToast("Spawn failed: "'), "before the toast fallback");
});

test("submit: the not_shared refusal keeps the form for the share button; only the share button stops clearing it (#387)", () => {
  const at = submit.indexOf("spawnRefusedNotShared(e.status, e.code)");
  assert.ok(at > 0, "the not_shared arm exists");
  const arm = submit.slice(at, submit.indexOf("} else if", at + 10));
  assert.match(arm, /showSpawnNotShared\(e\.body \|\| \{ error: e\.message \}\);/, "no closeSpawn handed to the share button");
  assert.ok(!arm.includes("closeSpawn") && !arm.includes("showToast"), "the dialog and form values stay as they were");
  const fn = fnSource(APP, "showSpawnNotShared");
  assert.match(fn, /function showSpawnNotShared\(body\) \{/);
  const click = fn.slice(fn.indexOf("btn.onclick"));
  assert.ok(click.indexOf("spawnShareDraftSave()") > 0 && click.indexOf("spawnShareDraftSave()") < click.indexOf('closeDialog("spawn-modal")'), "the draft is saved, then only the dialog closes");
  assert.ok(!click.includes("closeSpawn"), "the name and first message are not cleared");
  // The other refusals that close the dialog keep today's behaviour: the generic failure and the Desk notice still clear it (and keep the prompt, spawnPromptKeep).
  const generic = submit.slice(submit.indexOf("closeSpawn();\n      const keeps = spawnPromptKeep(draft); // reopening New session restores it"));
  assert.match(generic.slice(0, 120), /^closeSpawn\(\);/);
  assert.match(submit, /const closeSpawn = \(\) => \{\n\s+closeDialog\("spawn-modal"\);\n\s+\$\("sess-name"\)\.value = "";\n\s+\$\("spawn-prompt"\)\.value = "";/);
});

// #424 host review: the Start refusal's Share this folder… opens the add card only for a folder that is not listed. One shared read-only, or
// added and not applied, opens the VM folders list: an add card would preselect a mode for that listed folder and Add would switch it.
function notSharedPage() {
  const { Text } = require("./fakedom.js");
  class SNode extends Node { append(...cs) { super.append(...cs.map((c) => (typeof c === "string" ? new Text(c) : c))); } } // a browser's append takes text
  const document = { createElement: (t) => new SNode(t, document) };
  const els = { "spawn-notshared": new Node("div", document), "spawn-ws-input": new Node("input", document), "spawn-ws-row": new Node("div", document) };
  const log = [];
  const sf = require("../static/spawnform.js");
  const ctx = vm.createContext({
    document, $: (id) => els[id] || null, spawnNotSharedLine: sf.spawnNotSharedLine, spawnVMWords: sf.spawnVMWords, SPAWN_NOT_SHARED_TAIL: sf.SPAWN_NOT_SHARED_TAIL,
    spawnShareMode: sf.spawnShareMode, spawnShareDraftSave: () => log.push("draft"), closeDialog: (id) => log.push("close:" + id),
    openSettings: (p) => log.push("settings:" + p), openVMFoldersAdd: (...a) => log.push(["add", ...a]),
  });
  vm.runInContext(fnSource(APP, "showSpawnNotShared"), ctx);
  const click = () => els["spawn-notshared"].children.find((c) => c.tag === "button").onclick();
  return { ctx, log, click };
}

test("Start refusal: Share this folder… opens the add card for an unlisted folder, and only the list for a read-only or pending one", () => {
  const plain = notSharedPage();
  plain.ctx.showSpawnNotShared({ error: "e", code: "not_shared", path: "~/work/api", pending: false, read_only: false, need_write: true });
  plain.click();
  assert.deepStrictEqual(plain.log, ["draft", "close:spawn-modal", "settings:vmfolders", ["add", "~/work/api", "rw", "spawn"]]);
  for (const body of [
    { error: "~/proj is shared read-only with the box VM", code: "not_shared", path: "~/proj", pending: false, read_only: true, need_write: true },
    { error: "~/notes was added to the box VM folders but not applied yet", code: "not_shared", path: "~/notes", pending: true, read_only: false, need_write: false },
  ]) {
    const p = notSharedPage();
    p.ctx.showSpawnNotShared(body);
    p.click();
    assert.deepStrictEqual(p.log, ["draft", "close:spawn-modal", "settings:vmfolders"], body.path + ": the list, no add card");
  }
});

test("restart: a box_unavailable refusal is said in the page's plain words", () => {
  const fn = APP.slice(APP.indexOf("async function restartSessionRun"), APP.indexOf("restartedByMe.add(s.id)"));
  assert.match(fn, /spawnRefusedBoxUnavailable\(res\.status, code\)[\s\S]*spawnBoxRefusalLine\(\{ message: msg,/);
});

test("the dialog has the block, above the fields, and the no-layer red 'cannot be boxed' warning is not drawn on the desktop", () => {
  assert.match(HTML, /<div class="span2" id="spawn-nobox" role="status" hidden><\/div>/);
  assert.ok(HTML.indexOf('id="spawn-nobox"') < HTML.indexOf('id="spawn-ws-row"'));
  // The page's own folder check says nothing with no box layer, so neither the line under Folder nor the phone's box can blame a folder.
  assert.match(fnSource(APP, "spawnLocalRefusal"), /^function spawnLocalRefusal\(\) \{\s*if \(drawerDesktop\(\) && metaLoaded && !boxRuntime\) return null;/);
  assert.match(fnSource(APP, "paintRuntimeWarn"), /const own = drawerDesktop\(\) \? null : spawnLocalRefusal\(\);/, "the red box is the phone's alone");
  const panel = fnSource(read("spawnpanel.js"), "renderSpawnReach");
  assert.match(panel, /spawnReachNeedsBox\(/);
  assert.match(fnSource(read("spawnpanel.js"), "syncSpawnPreview"), /syncSpawnGate\(\)/);
});

test("opening the dialog re-reads the box fields of /api/meta, in parallel with the profiles, so a page loaded while Docker was down does not keep blocking", () => {
  const open = fnSource(APP, "openSpawnDialog");
  const start = open.indexOf("refreshBoxMeta()"), profiles = open.indexOf("await loadProfiles(false)"), join = open.indexOf("await metaRead");
  assert.ok(start > 0 && start < profiles && profiles < join && join < open.indexOf("syncRuntimeField()"), "started first, joined before the tier and the gate are derived");
  const fn = fnSource(APP, "refreshBoxMeta");
  assert.match(fn, /deadlineSignal\(5000\)/, "a stalled answer must not hang the open");
  assert.match(fn, /applyBoxMeta\(meta\)/, "the box fields are set by the one shared reader");
  for (const k of ["box_runtime", "box_unavailable_reason", "box_daemon_reason", "box_next_step", "box_install_url"]) assert.ok(fnSource(APP, "applyBoxMeta").includes("m." + k), k);
  assert.match(fn, /catch \(_\) \{/, "a failed read keeps what the page has");
  assert.match(fn, /if \(!metaLoaded\) return;/, "before the page's own first read there is nothing to refresh");
  assert.ok(!/metaLoaded\s*=/.test(fn), "it never marks the meta loaded, which would claim fields it did not read");
});

test("Docker back since the dialog opened: the same profile is no longer blocked once the box fields are re-read", () => {
  const { ctx, go } = dialog({ boxRuntime: "runc", boxUnavailableReason: "", boxDaemonReason: "Docker is not running", tier: "box" });
  const g = ctx.syncSpawnGate();
  assert.deepStrictEqual([g.blocked, g.noLayer], [true, false], "blocked from the stale read, and it is the daemon case the submit re-reads");
  ctx.boxDaemonReason = ""; // what refreshBoxMeta stores once /api/meta says it is healthy
  assert.strictEqual(ctx.syncSpawnGate().blocked, false, "so the request is sent");
  assert.strictEqual(go.attrs["aria-disabled"], undefined);
});

const NEXT = "Docker was not found when CuliBox started. Install Docker Engine, run `culibox box setup`, then restart CuliBox: stop culibox serve (Ctrl+C) and start it again.";
const DNEXT = "Start the Docker service (for example `sudo systemctl start docker`).";
const URL = "https://docs.docker.com/engine/install/";
test("next step: every Docker sentence uses it when the server sends one, and today's tail when it does not", () => {
  // no layer, refused profile
  const g = spawnBoxGate({ ...NONE, profile: boxProfile, tier: "", boxNextStep: NEXT, boxInstallUrl: URL });
  assert.strictEqual(g.line, "Boxes are unavailable on this machine: Docker is not installed.");
  assert.strictEqual(g.more, NEXT);
  assert.strictEqual(g.text, g.line + " " + NEXT);
  assert.strictEqual(g.link, URL);
  const old = spawnBoxGate({ ...NONE, profile: boxProfile, tier: "" });
  assert.strictEqual(old.more, "Sessions of this project can't start until Docker is installed.");
  assert.strictEqual(old.link, "", "no link without the server's next step (Welcome keeps its own fallback link)");
  for (const absent of [undefined, ""]) assert.strictEqual(spawnBoxGate({ ...NONE, profile: boxProfile, tier: "", boxNextStep: absent }).more, old.more);
  assert.strictEqual(spawnBoxGate({ ...NONE, profile: boxProfile, tier: "", boxNextStep: NEXT, boxInstallUrl: "" }).link, "", "macOS: no link");
  // a profile that does not need a box: today's quiet consequence, then the same next step Welcome shows (#385: New session showed
  // only the reason on a no-colima instance); a profile that names host chose host: exactly as before, no next step; never a changed tone or a block
  const plainOld = spawnBoxGate({ ...NONE, profile: plainProfile, tier: "" });
  const plainNext = spawnBoxGate({ ...NONE, profile: plainProfile, tier: "", boxNextStep: NEXT, boxInstallUrl: URL });
  assert.strictEqual(plainNext.more, plainOld.more + " " + NEXT);
  assert.deepStrictEqual([plainNext.blocked, plainNext.tone, plainNext.text, plainNext.link], [false, "quiet", "", URL]);
  const hostNext = spawnBoxGate({ ...NONE, profile: hostProfile, tier: "", boxNextStep: NEXT, boxInstallUrl: URL });
  const hostOld = spawnBoxGate({ ...NONE, profile: hostProfile, tier: "" });
  assert.deepStrictEqual([hostNext.more, hostNext.blocked, hostNext.tone, hostNext.text], ["", false, "quiet", ""]);
  assert.deepStrictEqual({ ...hostNext, link: "" }, { ...hostOld, link: "" }, "a host profile's gate is unchanged by the next step");
  for (const absent of [undefined, ""]) assert.strictEqual(spawnBoxGate({ ...NONE, profile: plainProfile, tier: "", boxNextStep: absent }).more, plainOld.more);
  // daemon down
  const d = { metaLoaded: true, boxRuntime: "runc", boxDaemonReason: "Docker is not running", profile: boxProfile, tier: "box" };
  assert.strictEqual(spawnBoxGate({ ...d, boxNextStep: DNEXT }).more, DNEXT);
  assert.strictEqual(spawnBoxGate(d).more, "Sessions of this project can't start until that is fixed.");
  // desktop refusal line
  assert.strictEqual(spawnBoxRefusalLine({ ...NONE, message: "x", boxNextStep: NEXT }), "Boxes are unavailable on this machine: Docker is not installed. " + NEXT);
  assert.strictEqual(spawnBoxRefusalLine({ ...d, message: "x", boxNextStep: DNEXT }), "Boxes can't start right now: Docker is not running. " + DNEXT);
  assert.strictEqual(spawnBoxRefusalLine({ ...d, message: "x" }), "Boxes can't start right now: Docker is not running.", "today's line without it");
  // no "undefined", no double space, anywhere
  for (const s of [g.text, old.text, spawnBoxRefusalLine({ ...NONE, message: "x" })]) assert.ok(!/undefined|  /.test(s), s);
});
test("the short reasons are still matched word for word (batch B contract 4)", () => {
  for (const r of ["Docker is not installed", "colima is not installed"]) assert.match(spawnBoxGate({ ...NONE, boxUnavailableReason: r, profile: boxProfile, tier: "" }).line, new RegExp(r));
  for (const r of ["Docker is not running", "no permission to use Docker", "Docker Desktop is not supported on Linux"]) assert.strictEqual(spawnBoxGate({ metaLoaded: true, boxRuntime: "runc", boxDaemonReason: r, profile: boxProfile, tier: "box" }).blocked, true, r);
});
test("syncSpawnGate draws the install link when the gate has one, as a link that opens a new tab", () => {
  const { ctx, nobox } = dialog({ boxNextStep: NEXT, boxInstallUrl: URL });
  ctx.syncSpawnGate();
  const a = nobox.children.find((n) => n.tag === "a");
  assert.ok(a && a.href === URL && a.target === "_blank" && a.rel === "noopener noreferrer" && a.textContent === "How to install Docker");
  assert.strictEqual(a.className, "link nb-link");
  assert.strictEqual(nobox.children[1].textContent, NEXT, "the next step is the second line, as text");
  const { ctx: c2, nobox: n2 } = dialog({});
  c2.syncSpawnGate();
  assert.ok(!n2.children.some((n) => n.tag === "a"), "no link without the server's next step");
});
test("install link: only an https URL is ever an href (M-4)", () => {
  for (const bad of ["javascript:alert(1)", "http://docs.docker.com/", "//docs.docker.com/", "data:text/html,x", "docs.docker.com", "  ftp://x"]) {
    assert.strictEqual(spawnBoxGate({ ...NONE, profile: boxProfile, tier: "", boxNextStep: NEXT, boxInstallUrl: bad }).link, "", bad);
    const { ctx, nobox } = dialog({ boxNextStep: NEXT, boxInstallUrl: bad });
    ctx.syncSpawnGate();
    assert.ok(!nobox.children.some((n) => n.tag === "a"), "no link drawn for " + bad);
  }
  assert.strictEqual(spawnBoxGate({ ...NONE, profile: boxProfile, tier: "", boxNextStep: NEXT, boxInstallUrl: "  HTTPS://docs.docker.com/engine/install/ " }).link, "HTTPS://docs.docker.com/engine/install/", "trimmed, scheme case-insensitive");
});
test("source: New session and the profile page hand the page's next step to the pure functions", () => {
  assert.match(read("spawnpanel.js"), /function spawnGateInput\(\) \{[\s\S]*?boxNextStep, boxInstallUrl/);
  const app = read("app.js");
  assert.ok(!/boxNextStep: ""/.test(app), "Task 2's placeholder is gone");
  assert.match(app, /function applyBoxMeta\(/);
  // the three readers and the 30 s tick share it; none sets a box field on its own any more
  assert.strictEqual((app.match(/applyBoxMeta\(/g) || []).length, 5, "definition, refreshBoxMeta, currentShellProfile, initEnv, the tick");
  assert.ok(!/boxDaemonReason = (\(meta|meta)/.test(app));
  assert.match(app, /applyBoxMeta\(m\); refreshEmptyState\(\);/);
  // M-3: the 30 s tick writes the box globals only after the first answer was read, and only from an object.
  assert.match(app, /if \(metaLoaded && m && typeof m === "object"\) \{ applyBoxMeta\(m\); refreshEmptyState\(\); \}/);
  const spawnErr = app.match(/spawnBoxRefusalLine\(\{[^}]*\}\)/g) || [];
  assert.ok(spawnErr.length >= 2 && spawnErr.every((c) => /boxNextStep/.test(c)), "restart's toast and the dialog's line both pass it");
});

test("applyBoxMeta sets all five box globals from one answer, and a missing key reads as empty", () => {
  const ctx = vm.createContext({ boxRuntime: "x", boxUnavailableReason: "x", boxDaemonReason: "x", boxNextStep: "x", boxInstallUrl: "x" });
  vm.runInContext(fnSource(APP, "applyBoxMeta") + "\nthis.apply = applyBoxMeta;", ctx);
  const read5 = () => [ctx.boxRuntime, ctx.boxUnavailableReason, ctx.boxDaemonReason, ctx.boxNextStep, ctx.boxInstallUrl];
  ctx.apply({ box_runtime: "", box_unavailable_reason: "Docker is not installed", box_next_step: NEXT, box_install_url: URL });
  assert.deepStrictEqual(read5(), ["", "Docker is not installed", "", NEXT, URL]);
  ctx.apply({ box_runtime: "runc" }); // B sends the two keys ABSENT when there is nothing to say
  assert.deepStrictEqual(read5(), ["runc", "", "", "", ""]);
  ctx.apply(null);
  assert.deepStrictEqual(read5(), ["", "", "", "", ""]);
});

// ---- the profile the copy dialog made for a start that failed (batch C task 10) ---------------------------------

test("a failed start after the copy dialog made a profile remembers it apart from lastSpawn, and a success forgets it", () => {
  const h = APP.slice(APP.indexOf('$("spawn").addEventListener("submit"'));
  const at = h.indexOf("if (spawnRefusedLocked(e.status");
  const submitCatch = h.slice(h.lastIndexOf("} catch (e) {", at), h.indexOf("} finally {", at));
  assert.match(submitCatch, /localStorage\.setItem\(SPAWN_TRIED_KEY/);
  // Task 13: a project the start's refusal deleted again (cdRollback) is not remembered; copydialog-wiring.test.js runs the submit.
  assert.match(submitCatch, /if \(made && !undone && drawerDesktop\(\)\) try \{ localStorage\.setItem\(SPAWN_TRIED_KEY, JSON\.stringify\(\{ agent: made\.name \}\)\)/, "M-2: written on the desktop only (F4)");
  assert.ok(!/LAST_SPAWN_KEY|RECENT_WS_KEY|loadLastSpawn/.test(submitCatch), "never the last-spawn record or a recent: Welcome must stay");
  assert.ok(submitCatch.indexOf("SPAWN_TRIED_KEY") < submitCatch.indexOf("if (spawnRefusedLocked"), "written before any branch, so every branch keeps it");
  // C-L7: only a successful start clears it: inside the record branch, so a host login (record:false) never does.
  const sess = fnSource(APP, "spawnSession");
  assert.match(sess, /localStorage\.removeItem\(SPAWN_TRIED_KEY\)/);
  const rec = sess.slice(sess.indexOf("if (opts.record !== false) {"));
  assert.ok(rec.includes("SPAWN_TRIED_KEY") && sess.indexOf("SPAWN_TRIED_KEY") > sess.indexOf("if (opts.record !== false) {"), "inside the record branch");
  assert.match(fnSource(APP, "firstStartProfile"), /loadSpawnTried\(\)/); // Task 12: the tier and the token line share this one pick
  assert.match(fnSource(APP, "openSpawnDialog"), /loadSpawnTried\(\)/);
});

test("the tried record is its own key: not the last spawn, not the recent list", () => {
  assert.match(APP, /const SPAWN_TRIED_KEY = "agent-box:spawnTried";/);
  const load = fnSource(APP, "loadSpawnTried");
  assert.ok(!/LAST_SPAWN_KEY|RECENT_WS_KEY/.test(load));
  const ctx = vm.createContext({ localStorage: { getItem: () => '{"agent":"claude-repo"}' }, drawerDesktop: () => true });
  vm.runInContext('const SPAWN_TRIED_KEY = "k";\n' + load + "\nthis.v = loadSpawnTried();", ctx);
  assert.strictEqual(ctx.v, "claude-repo");
  // M-2 (F4): the phone reads no tried profile, so it keeps today's pick
  const phone = vm.createContext({ localStorage: { getItem: () => '{"agent":"claude-repo"}' }, drawerDesktop: () => false });
  vm.runInContext('const SPAWN_TRIED_KEY = "k";\n' + load + "\nthis.v = loadSpawnTried();", phone);
  assert.strictEqual(phone.v, "");
  for (const bad of ["", "null", "{", '{"agent":3}', '"x"']) {
    const c = vm.createContext({ localStorage: { getItem: () => bad }, drawerDesktop: () => true });
    vm.runInContext('const SPAWN_TRIED_KEY = "k";\n' + load + "\nthis.v = loadSpawnTried();", c);
    assert.strictEqual(c.v, "", JSON.stringify(bad));
  }
});

// #425: the generic failure and every kept refusal keep the dialog open with their reason and the one next step.
test("submit: spawn_failed stays in the dialog (phone too) with its reason; a kept refusal draws its next step too", () => {
  const branch = submit.indexOf("spawnRefusedFailed(e.status, e.code)");
  const kept = submit.indexOf("spawnRefusedNamesInput(e.status, e.code) && drawerDesktop()");
  const toast = submit.indexOf('showToast("Spawn failed: "');
  assert.ok(branch > 0 && branch < kept && kept < toast, "spawn_failed has its own arm before the desktop-only kept arm and the toast");
  const arm = submit.slice(branch, kept);
  assert.match(arm, /spawnUnavailMsg = spawnFailedLine\(e\.message\)[\s\S]*spawnShowRefusal\(spawnUnavailMsg, e\.body\)/);
  assert.ok(!arm.includes("closeSpawn()") && !arm.includes("showToast") && !arm.includes("drawerDesktop"), "no close, no toast, no desktop-only gate");
  assert.match(submit.slice(kept, toast), /spawnShowRefusal\(spawnUnavailMsg, e\.body\)/);
  assert.match(submit.slice(submit.indexOf("} finally {")), /spawnNextEnable\(\)/, "the control is pressable again when the start ends");
});
