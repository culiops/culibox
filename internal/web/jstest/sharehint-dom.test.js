"use strict";
// The New session shared-path line (#410): app.js's paintSpawnShareHint, the tracked-shares fetch and Stop sharing, against the shared
// fake DOM. The real spawnpreview.js and tierpick.js run in a vm; the app.js block (spawnShareCache .. spawnShareOpenProject) is cut out
// of the real file, so a new global call it makes that the page lacks shows up here. Page globals it leans on are stubs.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const pform = require("../static/profileform.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const app = read("app.js");
const from = app.indexOf("const spawnShareCache = new Map()");
const to = app.indexOf("// paintSpawnAcctHint: the hint under the account row");
assert.ok(from > 0 && to > from, "the shared-path block is in app.js");
const BLOCK = app.slice(from, to);

const prof = (over) => Object.assign({ name: "p", runtime: "box", clone_of: "/home/u/repo", default_cwd: "/home/u/c/repo", clone_share: ["CLAUDE.md", "docs"], editable: true }, over);

function page(over) {
  const doc = { activeElement: null };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const el = doc.createElement("div");
  el.hidden = true;
  const tierpick = doc.createElement("div");
  tierpick.dataset.value = "clone";
  const seg = doc.createElement("div");
  const log = [];
  const box = {
    console, document: doc, window: { HOME_DIR: "/home/u" }, Map, Set, Promise, Array, Object, JSON, Error, AbortController,
    log, el, tierpick, seg, boxRuntime: "runc", desktop: true, where: { runtime: "box" }, cwd: "/home/u/repo",
    profiles: [prof()], answers: { "GET /api/clone/tracked-shares?profile=p": { tracked: [{ path: "CLAUDE.md", files: 1 }] } },
    $: (id) => (id === "spawn-share-hint" ? el : id === "tierpick" ? tierpick : id === "runtime-seg" ? (seg.dataset.value = box.where.runtime, seg) : null),
    segValue: (e) => (e && e.dataset && e.dataset.value) || "",
    currentProfile: () => box.profiles[0],
    drawerDesktop: () => box.desktop,
    getCwd: () => box.cwd,
    api: async (p, o) => {
      const key = ((o && o.method) || "GET") + " " + p;
      log.push(key + (o && o.body ? " " + o.body : ""));
      const r = box.answers[key];
      if (typeof r === "function") return r(o);
      if (r instanceof Error) throw r;
      if (r === undefined) { const e = new Error("Not Found"); e.status = 404; throw e; }
      return r;
    },
    cdSendProfile: (p, m, b) => box.api(p, { method: m, body: JSON.stringify(b) }),
    withRev: pform.withRev, withSchema: pform.withSchema, staleSave: pform.staleSave, pfSchema: { get: () => "sch" },
    refreshProfilesQuiet: async () => { log.push("refreshProfilesQuiet"); },
    syncSpawnPreview: () => log.push("syncSpawnPreview"),
    paintSpawnAcctHint: () => { log.push("paintSpawnAcctHint"); box.paintSpawnShareHint(); },
    closeDialog: (id) => log.push("closeDialog " + id),
    openSettings: (t) => log.push("openSettings " + t),
    pfvOnPage: () => box.onPage, onPage: true,
    pfvSwitch: async (n) => { log.push("pfvSwitch " + n); },
    editProfile: async (n) => { log.push("editProfile " + n); },
  };
  Object.assign(box, over || {});
  const ctx = vm.createContext(box);
  vm.runInContext(read("spawnpreview.js") + "\n" + read("tierpick.js"), ctx);
  vm.runInContext(BLOCK + "\nthis.paintSpawnShareHint = paintSpawnShareHint; this.spawnShareStop = spawnShareStop; this.spawnShareReset = spawnShareReset; this.spawnShareOpenProject = spawnShareOpenProject;", ctx);
  return box;
}
const tick = () => new Promise((r) => setImmediate(r));
const buttons = (el) => el.querySelectorAll("button");

test("unknown answer: nothing drawn, one fetch; the answer paints the line once, with the code names and Stop sharing it", async () => {
  const pg = page();
  pg.paintSpawnShareHint();
  assert.strictEqual(pg.el.hidden, true);
  pg.paintSpawnShareHint(); // a second repaint while the answer is out asks nothing more
  await tick();
  assert.strictEqual(pg.log.filter((l) => l.startsWith("GET /api/clone/tracked-shares")).length, 1);
  assert.strictEqual(pg.el.hidden, false);
  assert.deepStrictEqual(pg.el.querySelectorAll("code").map((c) => c.textContent), ["CLAUDE.md"]);
  assert.strictEqual(pg.el.textContent, "CLAUDE.md is in this repo, so the copy already has it. Shared read-only, the box cannot change it.Stop sharing it");
  const [b] = buttons(pg.el);
  assert.strictEqual(b.className, "btn btn-sm");
  assert.strictEqual(pg.el.children[0].tag, "span", "names and sentence are one item");
});

test("an answer that lands for another project is cached but does not repaint over the one on screen", async () => {
  const pg = page({ answers: { "GET /api/clone/tracked-shares?profile=p": { tracked: [{ path: "docs", files: 3 }] } } });
  pg.paintSpawnShareHint();
  pg.profiles = [prof({ name: "q", clone_share: ["x"] })]; // the form moved on before the answer
  pg.answers["GET /api/clone/tracked-shares?profile=q"] = { tracked: [] };
  await tick();
  assert.strictEqual(pg.el.hidden, true, "p's answer does not draw q's line");
});

test("a failed or missing answer is no line, and is not asked again until the dialog reopens", async () => {
  const pg = page({ answers: {} });
  pg.paintSpawnShareHint();
  await tick();
  assert.strictEqual(pg.el.hidden, true);
  pg.paintSpawnShareHint();
  await tick();
  assert.strictEqual(pg.log.filter((l) => l.startsWith("GET /api/clone")).length, 1);
  pg.answers["GET /api/clone/tracked-shares?profile=p"] = { tracked: [{ path: "CLAUDE.md", files: 1 }] };
  pg.spawnShareReset();
  pg.paintSpawnShareHint();
  await tick();
  assert.strictEqual(pg.el.hidden, false, "the reopen asks again");
});

test("the desktop reads the card on screen; the phone reads its Box/Host seg and the project's own pre-selection", async () => {
  const pg = page();
  pg.tierpick.dataset.value = "box";
  pg.paintSpawnShareHint();
  await tick();
  assert.strictEqual(pg.log.filter((l) => l.startsWith("GET")).length, 0, "not the clone card: nothing asked, nothing drawn");
  assert.strictEqual(pg.el.hidden, true);

  const ph = page({ desktop: false });
  ph.tierpick.dataset.value = "box"; // the cards are not on the phone: this must not matter
  ph.paintSpawnShareHint();
  await tick();
  assert.strictEqual(ph.el.hidden, false, "phone, Box, folder is the project's repo: the line shows");

  const host = page({ desktop: false, where: { runtime: "host" } });
  host.paintSpawnShareHint();
  await tick();
  assert.strictEqual(host.el.hidden, true, "phone on Host: no line");

  const other = page({ desktop: false, cwd: "/home/u/elsewhere" });
  other.paintSpawnShareHint();
  await tick();
  assert.strictEqual(other.el.hidden, true, "phone, a folder that is not the project's repo: the project does not preselect its copy");
});

test("desktop: the clone card that converts to another repo names nothing (the line would be about a repo the Start is not for)", async () => {
  const pg = page({ cwd: "/home/u/other", spawnWsCheck: { git_repo: "/home/u/other" } });
  pg.paintSpawnShareHint();
  await tick();
  assert.strictEqual(pg.log.filter((l) => l.startsWith("GET")).length, 0, "nothing asked");
  assert.strictEqual(pg.el.hidden, true);
  // the same card on the project's own repo still shows the line
  const own = page({ spawnWsCheck: { git_repo: "/home/u/repo" } });
  own.paintSpawnShareHint();
  await tick();
  assert.strictEqual(own.el.hidden, false);
});

test("a project that is not editable gets a link-styled Open the project, which closes the dialog and opens the page (the phone: the editor)", async () => {
  const pg = page({ profiles: [prof({ editable: false })] });
  pg.paintSpawnShareHint();
  await tick();
  const [b] = buttons(pg.el);
  assert.strictEqual(b.textContent, "Open the project");
  assert.strictEqual(b.className, "link");
  b.click();
  await tick();
  assert.deepStrictEqual(pg.log.slice(-3), ["closeDialog spawn-modal", "openSettings manage", "pfvSwitch p"]);
  const ph = page({ profiles: [prof({ editable: false })], onPage: false });
  await ph.spawnShareOpenProject("p");
  assert.deepStrictEqual(ph.log.slice(-3), ["closeDialog spawn-modal", "openSettings manage", "editProfile p"]);
});

test("Stop sharing: reads the project, PUTs it without the paths at the revision read, refreshes, and the line goes", async () => {
  let held = ["CLAUDE.md", "docs"];
  const pg = page({ answers: {
    "GET /api/clone/tracked-shares?profile=p": { tracked: [{ path: "CLAUDE.md", files: 1 }] },
    "GET /api/profiles/p": () => ({ name: "p", rev: "r7", clone_of: "/home/u/repo", clone_share: held }),
    "PUT /api/profiles/p": () => { held = ["docs"]; return null; },
  } });
  pg.paintSpawnShareHint();
  await tick();
  buttons(pg.el)[0].click();
  assert.strictEqual(buttons(pg.el)[0].disabled, true, "disabled while it runs");
  await tick();
  await tick();
  const put = pg.log.find((l) => l.startsWith("PUT /api/profiles/p "));
  assert.deepStrictEqual(JSON.parse(put.slice("PUT /api/profiles/p ".length)), { name: "p", rev: "r7", clone_of: "/home/u/repo", clone_share: ["docs"], schema: "sch" });
  assert.ok(pg.log.includes("refreshProfilesQuiet") && pg.log.includes("syncSpawnPreview"));
  assert.deepStrictEqual(pg.profiles[0].clone_share, ["docs"], "the project in memory lost the path even if the refresh read nothing");
  assert.strictEqual(pg.el.hidden, true, "docs is not tracked, CLAUDE.md is no longer shared: the line is gone");
});

test("Stop sharing the only path drops clone_share from the project in memory", async () => {
  const pg = page({ profiles: [prof({ clone_share: ["CLAUDE.md"] })], answers: {
    "GET /api/clone/tracked-shares?profile=p": { tracked: [{ path: "CLAUDE.md", files: 1 }] },
    "GET /api/profiles/p": { name: "p", rev: "r", clone_share: ["CLAUDE.md"] },
    "PUT /api/profiles/p": null,
  } });
  pg.paintSpawnShareHint();
  await tick();
  buttons(pg.el)[0].click();
  await tick();
  await tick();
  const put = pg.log.find((l) => l.startsWith("PUT /api/profiles/p "));
  assert.strictEqual("clone_share" in JSON.parse(put.slice("PUT /api/profiles/p ".length)), false);
  assert.strictEqual("clone_share" in pg.profiles[0], false);
  assert.strictEqual(pg.el.hidden, true);
});

test("a 409 says the project changed meanwhile and keeps the button; another error says its own message", async () => {
  const stale = Object.assign(new Error("profile changed"), { status: 409, code: "profile_changed", body: {} });
  const pg = page({ answers: {
    "GET /api/clone/tracked-shares?profile=p": { tracked: [{ path: "CLAUDE.md", files: 1 }] },
    "GET /api/profiles/p": { name: "p", rev: "r", clone_share: ["CLAUDE.md", "docs"] },
    "PUT /api/profiles/p": stale,
  } });
  pg.paintSpawnShareHint();
  await tick();
  buttons(pg.el)[0].click();
  await tick();
  await tick();
  assert.strictEqual(pg.el.textContent, "p changed meanwhile. Try again.Stop sharing it");
  assert.strictEqual(buttons(pg.el)[0].disabled, false);
  assert.ok(!pg.log.includes("refreshProfilesQuiet"));
  pg.answers["PUT /api/profiles/p"] = new Error("the store is locked");
  buttons(pg.el)[0].click();
  await tick();
  await tick();
  assert.strictEqual(pg.el.textContent, "the store is locked" + "Stop sharing it");
});

test("paintSpawnAcctHint repaints the share line first (every existing repaint point reaches it, phone included)", () => {
  const src = app.slice(app.indexOf("function paintSpawnAcctHint()"));
  assert.match(src.slice(0, 220), /^function paintSpawnAcctHint\(\) \{\n  paintSpawnShareHint\(\);/);
  const idx = app.indexOf("function paintSpawnAcctHint()");
  const body = app.slice(idx, app.indexOf("\n}\n", idx));
  assert.ok(!/drawerDesktop\(\)[^\n]*paintSpawnShareHint|paintSpawnShareHint[^\n]*drawerDesktop/.test(body), "the share line is not gated on the desktop");
  const css = read("app.css");
  assert.ok(!/#spawn-share-hint/.test(css.slice(css.indexOf("#tierpick, #tierpick-host"), css.indexOf("#tierpick, #tierpick-host") + 200)), "app.css does not hide it on the phone");
});

test("while one Stop runs, the button of any project is disabled", async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const pg = page({ answers: {
    "GET /api/clone/tracked-shares?profile=p": { tracked: [{ path: "CLAUDE.md", files: 1 }] },
    "GET /api/clone/tracked-shares?profile=q": { tracked: [{ path: "docs", files: 1 }] },
    "GET /api/profiles/p": { name: "p", rev: "r", clone_share: ["CLAUDE.md", "docs"] },
    "PUT /api/profiles/p": () => gate.then(() => null),
  } });
  pg.paintSpawnShareHint();
  await tick();
  buttons(pg.el)[0].click();
  await tick();
  pg.profiles = [prof({ name: "q", clone_share: ["docs"] })]; // the form moved to another project
  pg.paintSpawnShareHint();
  await tick();
  assert.strictEqual(pg.el.hidden, false);
  assert.strictEqual(buttons(pg.el)[0].disabled, true, "q's button is disabled while p's Stop is in flight");
  release();
  await tick();
  await tick();
  assert.strictEqual(buttons(pg.el)[0].disabled, false, "free again once it ends");
});

test("after a Stop that leaves another tracked path shared, the line stays and nothing is asked again", async () => {
  let held = ["CLAUDE.md", "docs"];
  const pg = page({ answers: {
    "GET /api/clone/tracked-shares?profile=p": { tracked: [{ path: "CLAUDE.md", files: 1 }, { path: "docs", files: 4 }] },
    "GET /api/profiles/p": () => ({ name: "p", rev: "r", clone_of: "/home/u/repo", clone_share: held }),
    "PUT /api/profiles/p": () => { held = ["docs"]; return null; },
  } });
  pg.paintSpawnShareHint();
  await tick();
  assert.strictEqual(pg.el.querySelectorAll("code").length, 2);
  // Stop removes both named paths; stop only CLAUDE.md by calling the action as a click on a one-path line would.
  await pg.spawnShareStop("p", ["CLAUDE.md"], "p\n/home/u/repo\nCLAUDE.md\ndocs");
  assert.strictEqual(pg.el.hidden, false);
  assert.deepStrictEqual(pg.el.querySelectorAll("code").map((c) => c.textContent), ["docs"]);
  assert.strictEqual(pg.log.filter((l) => l.startsWith("GET /api/clone/tracked-shares")).length, 1, "the new list's answer is seeded, not fetched");
});

test("an answer asked before a reset (dialog reopen) is dropped", async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const pg = page({ answers: { "GET /api/clone/tracked-shares?profile=p": () => gate.then(() => ({ tracked: [{ path: "CLAUDE.md", files: 1 }] })) } });
  pg.paintSpawnShareHint();
  pg.spawnShareReset();
  release();
  await tick();
  assert.strictEqual(pg.el.hidden, true, "the old answer does not draw");
  pg.answers["GET /api/clone/tracked-shares?profile=p"] = { tracked: [{ path: "CLAUDE.md", files: 1 }] };
  pg.paintSpawnShareHint();
  await tick();
  assert.strictEqual(pg.log.filter((l) => l.startsWith("GET /api/clone/tracked-shares")).length, 2, "the reopen asks for itself");
  assert.strictEqual(pg.el.hidden, false);
});

test("a reset (dialog reopen) aborts the read still in flight, so the server stops its host git; a finished read is not kept", async () => {
  const signals = [];
  let release;
  const gate = new Promise((r) => { release = r; });
  const pg = page({ answers: { "GET /api/clone/tracked-shares?profile=p": (o) => { signals.push(o && o.signal); return gate.then(() => ({ tracked: [] })); } } });
  pg.paintSpawnShareHint();
  assert.strictEqual(signals.length, 1);
  assert.ok(signals[0], "the read carries a signal");
  assert.strictEqual(signals[0].aborted, false);
  pg.spawnShareReset();
  assert.strictEqual(signals[0].aborted, true, "the reopen aborts it");
  release();
  await tick();
  pg.answers["GET /api/clone/tracked-shares?profile=p"] = (o) => { signals.push(o.signal); return { tracked: [] }; };
  pg.paintSpawnShareHint();
  await tick();
  pg.spawnShareReset();
  assert.strictEqual(signals[1].aborted, false, "a read that already answered is not aborted later");
});
