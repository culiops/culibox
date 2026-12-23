"use strict";
// safetyhome.js: the one opener every "→ home" link calls (#424), run against the fake DOM with recording stubs.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");

function page(over) {
  const doc = { activeElement: null };
  const byId = {};
  doc.getElementById = (id) => byId[id] || null;
  doc.querySelector = (sel) => byId[sel] || null;
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => { const n = new Node("#text", doc); n.own = String(t); return n; };
  const log = { calls: [], scrolls: [] };
  const rec = (name, ret) => (...a) => { log.calls.push([name, ...a]); return typeof ret === "function" ? ret(...a) : ret; };
  const state = { width: 1280, vmFoldersOn: true };
  const pfvState = { name: "p1" };
  const scrollable = (key) => { const n = new Node("div", doc); n.scrollIntoView = (o) => log.scrolls.push([key, o]); return n; };
  byId[".pfv-nhome"] = scrollable(".pfv-nhome");
  byId["pf-nothome"] = scrollable("#pf-nothome");
  byId["image-banner-slot"] = scrollable("#image-banner-slot");
  const ctx = vm.createContext({
    document: doc, window: { get innerWidth() { return state.width; } }, Promise,
    mobileActive: (w) => w <= 700,
    pfvState,
    openSettings: rec("openSettings"),
    pfvOnPage: () => true,
    pfvSwitch: rec("pfvSwitch", async (n) => { pfvState.name = n; return true; }),
    pfvSetTab: rec("pfvSetTab", true),
    editProfile: rec("editProfile", async () => true),
    openHandback: rec("openHandback"),
    openVMFoldersAdd: rec("openVMFoldersAdd"),
    openPaneView: rec("openPaneView", true),
    openActionsSheet: rec("openActionsSheet"),
    lastSessions: [{ id: "s1", name: "one" }],
    imageBannerSync: rec("imageBannerSync"),
    imageBannerUndismiss: rec("imageBannerUndismiss"),
  });
  ctx.vmFoldersOn = true;
  Object.assign(ctx, over || {});
  new vm.Script(fs.readFileSync(path.join(STATIC, "safetyhome.js"), "utf8"), { filename: "safetyhome.js" }).runInContext(ctx);
  return { ctx, doc, byId, log, state, pfvState };
}
// Values built inside the vm context are another realm's objects: compare them as plain JSON.
const plain = (x) => JSON.parse(JSON.stringify(x));
const names = (pg) => pg.log.calls.map((c) => c[0]);

test("nothome desktop opens the project page Settings tab", async () => {
  const pg = page();
  assert.strictEqual(await pg.ctx.openSafetyHome("nothome", { profile: "p1" }), true);
  assert.deepStrictEqual(pg.log.calls, [["openSettings", "manage"], ["pfvSwitch", "p1"], ["pfvSetTab", "settings"]]);
  assert.deepStrictEqual(plain(pg.log.scrolls), [[".pfv-nhome", { block: "center" }]]);
});

test("nothome desktop keeps unsaved edits", async () => {
  const pg = page({ pfvSwitch: async (n) => { pg.log.calls.push(["pfvSwitch", n]); return false; } });
  pg.pfvState.name = "other";
  assert.strictEqual(await pg.ctx.openSafetyHome("nothome", { profile: "p1" }), false);
  assert.ok(!names(pg).includes("pfvSetTab"));
  assert.deepStrictEqual(pg.log.scrolls, []);
});

test("nothome desktop stops when the page keeps an open edit", async () => {
  const pg = page({ pfvSetTab: (id) => { pg.log.calls.push(["pfvSetTab", id]); return false; } });
  assert.strictEqual(await pg.ctx.openSafetyHome("nothome", { profile: "p1" }), false);
  assert.deepStrictEqual(names(pg), ["openSettings", "pfvSwitch", "pfvSetTab"]);
  assert.deepStrictEqual(pg.log.scrolls, []);
});

test("nothome phone opens the editor", async () => {
  const pg = page();
  pg.state.width = 390;
  assert.strictEqual(await pg.ctx.openSafetyHome("nothome", { profile: "p1" }), true);
  assert.deepStrictEqual(pg.log.calls, [["editProfile", "p1"]]);
  assert.deepStrictEqual(plain(pg.log.scrolls), [["#pf-nothome", { block: "center" }]]);
});

test("nothome with no project page open falls back to the editor", async () => {
  const pg = page({ pfvOnPage: () => false });
  assert.strictEqual(await pg.ctx.openSafetyHome("nothome", { profile: "p1" }), true);
  assert.ok(names(pg).includes("editProfile") && !names(pg).includes("pfvSwitch"));
});

test("nothome: a project that did not load resolves false and scrolls nowhere", async () => {
  const pg = page({ editProfile: async () => false });
  pg.state.width = 390;
  assert.strictEqual(await pg.ctx.openSafetyHome("nothome", { profile: "gone" }), false);
  assert.deepStrictEqual(pg.log.scrolls, []);
});

test("nothome decides at click time", async () => {
  const pg = page();
  const b = pg.ctx.safetyHomeLink("go", "nothome", { profile: "p1" }, {});
  pg.state.width = 390;
  b.onclick({ stopPropagation() {} });
  await new Promise((r) => setImmediate(r));
  assert.deepStrictEqual(pg.log.calls, [["editProfile", "p1"]]);
});

test("flagged and hostrun open the panel", async () => {
  const pg = page();
  const sel = { id: "a".repeat(32) };
  assert.strictEqual(await pg.ctx.openSafetyHome("flagged", { sel }), true);
  assert.strictEqual(pg.log.calls[0][1], sel);
  assert.strictEqual(await pg.ctx.openSafetyHome("hostrun", { profile: "p", branch: "b", of: "/r" }), true);
  assert.deepStrictEqual(plain(pg.log.calls[1]), ["openHandback", { profile: "p", branch: "b", of: "/r" }]);
});

test("vmfolder is off without vm folders", async () => {
  const off = page();
  off.ctx.vmFoldersOn = false;
  assert.strictEqual(await off.ctx.openSafetyHome("vmfolder", { path: "/x" }), false);
  assert.deepStrictEqual(off.log.calls, []);
  const on = page();
  assert.strictEqual(await on.ctx.openSafetyHome("vmfolder", { path: "/x", from: "spawn" }), true);
  assert.deepStrictEqual(on.log.calls, [["openSettings", "vmfolders"], ["openVMFoldersAdd", "/x", "rw", "spawn"]], "Settings is opened here, then the add card");
});

// The reviewer's probe: #vmfolders is only ever hidden by selectSettingsTab and stays un-hidden after Settings is closed, so
// openVMFoldersAdd (which opens Settings only for a hidden panel) would build the card inside a closed dialog. Settings is opened here.
test("vmfolder with a path always opens Settings first, even when #vmfolders is still un-hidden from an earlier visit", async () => {
  for (const hidden of [false, true]) {
    const pg = page();
    pg.byId.vmfolders = Object.assign(new Node("div", pg.doc), { hidden });
    assert.strictEqual(await pg.ctx.openSafetyHome("vmfolder", { path: "/x", from: "spawn" }), true, "hidden=" + hidden);
    assert.deepStrictEqual(pg.log.calls, [["openSettings", "vmfolders"], ["openVMFoldersAdd", "/x", "rw", "spawn"]], "hidden=" + hidden);
  }
});

test("vmfolder with a path waits for the unsaved-changes answer (Discard opens, Keep editing opens nothing), panel un-hidden or not", async () => {
  for (const hidden of [false, true]) {
    let answer;
    const pg = page({ settingsLeave: () => new Promise((r) => { answer = r; }) });
    pg.byId.vmfolders = Object.assign(new Node("div", pg.doc), { hidden });
    const done = pg.ctx.openSafetyHome("vmfolder", { path: "/x", from: "spawn" });
    await new Promise((r) => setImmediate(r));
    assert.deepStrictEqual(pg.log.calls, [], "nothing opens while the question is open (hidden=" + hidden + ")");
    answer(true);
    assert.strictEqual(await done, true);
    assert.deepStrictEqual(pg.log.calls, [["openSettings", "vmfolders"], ["openVMFoldersAdd", "/x", "rw", "spawn"]]);
    const keep = page({ settingsLeave: async () => false });
    keep.byId.vmfolders = Object.assign(new Node("div", keep.doc), { hidden });
    assert.strictEqual(await keep.ctx.openSafetyHome("vmfolder", { path: "/x" }), false);
    assert.deepStrictEqual(keep.log.calls, [], "keep editing: nothing opens");
  }
});

test("vmfolder without a path only opens the section", async () => {
  const pg = page();
  assert.strictEqual(await pg.ctx.openSafetyHome("vmfolder", {}), true);
  assert.deepStrictEqual(pg.log.calls, [["openSettings", "vmfolders"]]);
});

test("mcp desktop and phone", async () => {
  const pg = page();
  assert.strictEqual(await pg.ctx.openSafetyHome("mcp", { sid: "s1" }), true);
  assert.deepStrictEqual(pg.log.calls, [["openPaneView", "s1", "access"]]);
  const ph = page();
  ph.state.width = 390;
  assert.strictEqual(await ph.ctx.openSafetyHome("mcp", { sid: "s1" }), true);
  assert.deepStrictEqual(ph.log.calls, [["openActionsSheet", { id: "s1", name: "one" }]]);
  assert.strictEqual(await ph.ctx.openSafetyHome("mcp", { sid: "nope" }), false);
});

test("image un-dismisses (when it can), syncs and scrolls to the slot on the phone, shows the row on the desktop", async () => {
  const pg = page();
  pg.state.width = 390;
  assert.strictEqual(await pg.ctx.openSafetyHome("image", {}), true);
  assert.deepStrictEqual(names(pg), ["imageBannerUndismiss", "imageBannerSync"]);
  assert.strictEqual(pg.log.scrolls[0][0], "#image-banner-slot");
  const shown = [];
  const desk = page({ noticeReveal: (id) => shown.push(id) });
  assert.strictEqual(await desk.ctx.openSafetyHome("image", {}), true);
  assert.deepStrictEqual(shown, ["image"]);
  const old = page({ imageBannerUndismiss: undefined });
  old.state.width = 390;
  assert.strictEqual(await old.ctx.openSafetyHome("image", {}), true);
  assert.deepStrictEqual(names(old), ["imageBannerSync"]);
});

test("unknown state or throwing helper resolves false", async () => {
  const pg = page({ openHandback: () => { throw new Error("boom"); } });
  assert.strictEqual(await pg.ctx.openSafetyHome("nope", {}), false);
  assert.strictEqual(await pg.ctx.openSafetyHome("flagged", { sel: {} }), false);
  const miss = page({ openPaneView: undefined });
  assert.strictEqual(await miss.ctx.openSafetyHome("mcp", { sid: "s1" }), false);
  const rej = page({ editProfile: async () => { throw new Error("x"); } });
  rej.state.width = 390;
  assert.strictEqual(await rej.ctx.openSafetyHome("nothome", { profile: "p" }), false);
  assert.strictEqual(await pg.ctx.openSafetyHome("flagged"), false);
});

// askFake: a dialog like the real one: close(v) sets returnValue and fires "close" as a LATER task (the browser queues the event).
function askFake(pg, order) {
  const ask = new Node("dialog", pg.doc);
  const ls = [];
  ask.open = true;
  ask.addEventListener = (t, fn, o) => { if (t === "close") ls.push([fn, !!(o && o.once)]); };
  ask.close = (v) => {
    order.push("close:" + v);
    ask.open = false;
    setImmediate(() => {
      order.push("event");
      for (const l of ls.slice()) { if (l[1]) ls.splice(ls.indexOf(l), 1); l[0](); }
    });
  };
  pg.byId["ask-modal"] = ask;
  return ask;
}

test("safetyHomeLink inside an ask closes it as cancel first, and opens the home only after the close event", async () => {
  const pg = page();
  const order = [];
  askFake(pg, order);
  pg.ctx.openHandback = () => { order.push("open"); };
  const b = pg.ctx.safetyHomeLink("see", "flagged", { sel: {} }, { inAsk: true, cls: "x", title: "t" });
  assert.strictEqual(b.tag, "button");
  assert.strictEqual(b.className, "btn btn-ghost btn-sm safety-home x");
  assert.strictEqual(b.title, "t");
  let stopped = false;
  b.onclick({ stopPropagation() { stopped = true; } });
  assert.deepStrictEqual(order, ["close:cancel"], "the opener has not run before the close event");
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.strictEqual(stopped, true);
  assert.deepStrictEqual(order, ["close:cancel", "event", "open"]);
});

test("an in-ask link whose dialog is already closed opens the home at once", async () => {
  const pg = page();
  const order = [];
  const ask = askFake(pg, order);
  ask.open = false;
  pg.ctx.openHandback = () => { order.push("open"); };
  pg.ctx.safetyHomeLink("see", "flagged", { sel: {} }, { inAsk: true }).onclick({});
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.deepStrictEqual(order, ["open"], "no close, no wait for an event that never comes");
});

test("safetyHomeLink label with markup is text", () => {
  const pg = page();
  const b = pg.ctx.safetyHomeLink('<img src=x>', "image", {});
  assert.strictEqual(b.textContent, '<img src=x>');
  assert.strictEqual(b.children.length, 0);
  assert.strictEqual(b.className, "btn btn-ghost btn-sm safety-home");
  assert.strictEqual(b.title, "");
});
