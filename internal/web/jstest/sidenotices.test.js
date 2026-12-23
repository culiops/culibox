"use strict";
// sidenotices.js: the sidebar's one list of notices (desktop): order, folding, painting, the row menu.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");
const { noticeDom, loadNotices, readRow, openMenu, labels } = require("./noticepage.js");

const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");

function page() {
  const doc = { activeElement: null, ev: {} };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  doc.addEventListener = (type, fn) => { (doc.ev[type] = doc.ev[type] || []).push(fn); };
  const list = noticeDom(doc);
  doc.getElementById = (id) => (id === "side-notices" ? list : null);
  const media = [];
  const box = {
    ...iconStubs(() => doc.createElement("svg")),
    document: doc, console, phone: false,
    window: { innerWidth: 1280, innerHeight: 800, addEventListener() {}, matchMedia: () => ({ addEventListener: (_t, fn) => media.push(fn) }) },
    mobileActive: () => box.phone, mobileMediaQuery: () => "(max-width: 700px)",
  };
  box.globalThis = box;
  const ctx = vm.createContext(box);
  loadNotices(ctx);
  const set = (id, over) => box.noticeSet(id, over === null ? null : Object.assign({ key: id, tone: "plain", icon: "download", text: id + " text", live: "status" }, over || {}));
  const ids = () => list.children.filter((c) => c.getAttribute("data-notice") && !c.hidden).map((c) => c.getAttribute("data-notice"));
  return { box, doc, list, set, ids, media, ctx };
}

const R = (id, o) => Object.assign({ id, tone: "plain" }, o || {});
const names = (a) => a.map((r) => r.id);

test("layout: the order is NOTICE_ORDER whatever order they arrive in", () => {
  const { box } = page();
  const out = box.noticeLayout([R("image"), R("system"), R("disk"), R("flagged")], false);
  assert.deepStrictEqual([...names(out.shown)], ["system", "flagged", "disk", "image"]);
  assert.strictEqual(out.folded.length, 0);
});

test("layout: 4 rows fold nothing; 5 plain rows fold nothing (one would fold); 6 fold the last two", () => {
  const { box } = page();
  const all = ["system", "config", "vm", "stopped", "upgrade", "image"].map((i) => R(i));
  assert.strictEqual(box.noticeLayout(all.slice(0, 4), false).folded.length, 0);
  assert.strictEqual(box.noticeLayout(all.slice(0, 5), false).folded.length, 0);
  assert.deepStrictEqual([...names(box.noticeLayout(all, false).folded)], ["upgrade", "image"]);
  assert.strictEqual(box.noticeLayout(all, true).folded.length, 0, "opened, nothing is folded");
});

test("layout: amber, red, running and failed rows past the fourth are never folded", () => {
  const { box } = page();
  const head = ["system", "flagged", "store", "disk"].map((i) => R(i, { tone: "amber" }));
  const rows = head.concat([R("config", { tone: "red" }), R("vm", { running: true }), R("stopped", { tone: "amber" }), R("upgrade", { failed: true }), R("image")]);
  assert.strictEqual(box.noticeLayout(rows, false).folded.length, 0, "one plain row left: not worth a fold");
  const two = head.concat([R("config"), R("vm", { running: true }), R("upgrade", { failed: true }), R("image")]);
  assert.deepStrictEqual([...names(box.noticeLayout(two, false).folded)], ["config", "image"]);
});

test("paint: a row has an icon, one sentence, the action and no menu button without a menu; an empty list is hidden", () => {
  const p = page();
  let ran = 0;
  p.set("disk", { tone: "amber", icon: "hard-drive", text: "Disk low: 8 GB left", action: { label: "Open", aria: "Open Health", run: () => ran++ } });
  assert.strictEqual(p.list.hidden, false);
  const r = readRow(p.list, "disk");
  assert.strictEqual(r.tone, "amber");
  assert.strictEqual(r.icon, "hard-drive");
  assert.strictEqual(r.text, "Disk low: 8 GB left");
  assert.strictEqual(r.action.textContent, "Open");
  assert.strictEqual(r.action.getAttribute("aria-label"), "Open Health");
  assert.strictEqual(r.more, null);
  r.action.click();
  assert.strictEqual(ran, 1);
  p.set("disk", null);
  assert.strictEqual(p.list.hidden, true);
  assert.strictEqual(readRow(p.list, "disk"), null);
});

test("paint: strings are text, the tooltip is also there for a screen reader, roles follow live", () => {
  const p = page();
  p.set("config", { text: "<img src=x>", tip: "<b>why</b>", second: "<script>", live: "alert" });
  const r = readRow(p.list, "config");
  assert.strictEqual(r.text, "<img src=x>");
  assert.strictEqual(r.tip, "<b>why</b>");
  assert.strictEqual(r.second, "<script>");
  assert.strictEqual(r.el.querySelector("img"), null);
  assert.strictEqual(r.role, "alert");
  p.set("image", { live: "off" });
  assert.strictEqual(readRow(p.list, "image").live, "off");
});

test("paint: the same key keeps the nodes and updates text, second and tip in place; the latest run is the one pressed", () => {
  const p = page();
  const calls = [];
  p.set("upgrade", { key: "run", text: "Upgrading (1 s)", second: "a", tip: "t1", action: { label: "Go", run: () => calls.push(1) } });
  const before = readRow(p.list, "upgrade");
  const textNode = before.el.querySelector(".ntext");
  p.set("upgrade", { key: "run", text: "Upgrading (2 s)", second: "b", tip: "t2", action: { label: "Go", run: () => calls.push(2) } });
  const after = readRow(p.list, "upgrade");
  assert.strictEqual(after.action, before.action, "not rebuilt");
  assert.strictEqual(after.el.querySelector(".ntext"), textNode);
  assert.strictEqual(after.text, "Upgrading (2 s)");
  assert.strictEqual(after.second, "b");
  assert.strictEqual(after.tip, "t2");
  after.action.click();
  assert.deepStrictEqual(calls, [2]);
});

test("paint: a row already on screen is never moved when others come, go or are rebuilt", () => {
  const p = page();
  p.set("store", { tone: "amber" });
  const el = readRow(p.list, "store").el;
  const moved = [];
  const insert = p.list.insertBefore.bind(p.list);
  p.list.insertBefore = (c, ref) => { moved.push(c.getAttribute("data-notice")); return insert(c, ref); };
  p.set("image");
  p.set("system");
  p.set("disk", { key: "a" });
  p.set("disk", { key: "b" });
  p.set("system", null);
  assert.ok(!moved.includes("store"), "moving a node drops the focus inside it");
  assert.strictEqual(readRow(p.list, "store").el, el);
  assert.deepStrictEqual(p.ids(), ["store", "disk", "image"]);
});

test("paint: a rebuilt row gives the focus back to the same control", () => {
  const p = page();
  const row = (key) => ({ key, action: { label: "A", run() {} }, menu: [{ label: "M", run() {} }] });
  p.set("disk", row("1"));
  readRow(p.list, "disk").more.focus();
  p.set("disk", row("2"));
  assert.strictEqual(p.doc.activeElement, readRow(p.list, "disk").more);
  readRow(p.list, "disk").action.focus();
  p.set("disk", row("3"));
  assert.strictEqual(p.doc.activeElement, readRow(p.list, "disk").action);
});

test("paint: a second line and a body built from functions are built once per key", () => {
  const p = page();
  let built = 0;
  const row = { key: "k", second: () => { built++; const c = p.doc.createElement("code"); c.textContent = "cmd"; return [c]; }, body: () => { built++; return p.doc.createElement("input"); } };
  p.set("store", row);
  p.set("store", row);
  assert.strictEqual(built, 2);
  assert.strictEqual(readRow(p.list, "store").second, "cmd");
  assert.ok(readRow(p.list, "store").body.querySelector("input"));
});

test("paint: folded rows are hidden behind N more, which opens and closes them; noticeReveal unfolds", () => {
  const p = page();
  for (const id of ["system", "config", "vm", "stopped", "upgrade", "image"]) p.set(id);
  assert.deepStrictEqual(p.ids(), ["system", "config", "vm", "stopped"]);
  let more = p.list.querySelector(".nfold");
  assert.strictEqual(more.textContent, "2 more");
  assert.strictEqual(more.getAttribute("aria-expanded"), "false");
  assert.strictEqual(p.list.children[p.list.children.length - 1], more, "the last thing in the list");
  more.click();
  assert.strictEqual(p.ids().length, 6);
  more = p.list.querySelector(".nfold");
  assert.strictEqual(more.textContent, "Show less");
  more.click();
  assert.strictEqual(p.ids().length, 4);
  let scrolled = null;
  readRow(p.list, "image").el.scrollIntoView = (o) => { scrolled = o; };
  p.box.noticeReveal("image");
  assert.strictEqual(p.ids().length, 6);
  assert.strictEqual(scrolled.block, "nearest");
  p.set("upgrade", null);
  p.set("image", null);
  assert.strictEqual(p.list.querySelector(".nfold"), null);
});

test("menu: opens on body with menu items, runs one and closes; Esc closes and is not passed on; a link item is a safe link", () => {
  const p = page();
  let ran = 0;
  p.set("upgrade", { menu: [{ label: "What's new", href: "https://example.test/r" }, { label: "Dismiss", run: () => ran++ }, { label: "Off", disabled: true, run: () => ran += 100 }] });
  let items = openMenu(p.doc, p.list, "upgrade");
  assert.deepStrictEqual([...labels(items)], ["What's new", "Dismiss", "Off"]);
  const more = readRow(p.list, "upgrade").more;
  assert.strictEqual(more.getAttribute("aria-expanded"), "true");
  assert.strictEqual(items[0].tag, "a");
  assert.strictEqual(items[0].getAttribute("href"), "https://example.test/r");
  assert.strictEqual(items[0].getAttribute("rel"), "noopener noreferrer");
  assert.strictEqual(items[0].getAttribute("target"), "_blank");
  assert.strictEqual(items[2].getAttribute("aria-disabled"), "true");
  items[2].click();
  items[1].click();
  assert.strictEqual(ran, 1);
  assert.strictEqual(p.doc.body.querySelector(".notice-menu"), null);
  assert.strictEqual(more.getAttribute("aria-expanded"), "false");
  openMenu(p.doc, p.list, "upgrade");
  let prevented = 0, stopped = 0;
  p.doc.body.querySelector(".notice-menu").onkeydown({ key: "Escape", preventDefault: () => prevented++, stopPropagation: () => stopped++ });
  assert.strictEqual(p.doc.body.querySelector(".notice-menu"), null);
  assert.deepStrictEqual([prevented, stopped], [1, 1]);
  assert.strictEqual(p.doc.activeElement, more);
});

test("menu: an outside click closes it; so does a rebuild of its own row, but not another row's", () => {
  const p = page();
  const menu = [{ label: "Dismiss", run() {} }];
  p.set("upgrade", { key: "1", menu });
  p.set("disk", { key: "1" });
  openMenu(p.doc, p.list, "upgrade");
  for (const fn of p.doc.ev.click) fn({ target: p.list });
  assert.strictEqual(p.doc.body.querySelector(".notice-menu"), null);
  openMenu(p.doc, p.list, "upgrade");
  p.set("disk", { key: "2" });
  p.set("upgrade", { key: "1", menu, text: "ticked" });
  assert.ok(p.doc.body.querySelector(".notice-menu"), "a repaint of another row and a tick leave it open");
  p.set("upgrade", { key: "2", menu });
  assert.strictEqual(p.doc.body.querySelector(".notice-menu"), null);
});

test("crossing to the phone width draws nothing; crossing back draws the rows and asks the unlistened modules again", () => {
  const p = page();
  let system = 0, flagged = 0;
  p.box.sysBannerSync = () => system++;
  p.box.handbackRepaint = () => flagged++;
  p.set("disk");
  p.box.phone = true;
  for (const fn of p.media) fn({});
  assert.strictEqual(p.list.children.length, 0);
  assert.strictEqual(p.list.hidden, true);
  p.set("image");
  assert.strictEqual(p.list.children.length, 0, "a phone builds no row");
  p.box.phone = false;
  for (const fn of p.media) fn({});
  assert.deepStrictEqual(p.ids(), ["disk", "image"]);
  assert.strictEqual(p.media.length, 1, "one listener");
  assert.deepStrictEqual([system, flagged], [2, 2]);
});

test("index.html: the one container sits directly after #side-top; the slots only the desktop used are gone", () => {
  const html = read("index.html");
  assert.match(html, /<\/div>\s*(<!--[^>]*-->\s*)?<div id="side-notices" hidden><\/div>/);
  assert.ok(html.indexOf('id="side-notices"') < html.indexOf('id="disk-banner-slot"'));
  for (const id of ["sys-banner-slot", "store-banner-slot", "vmapply-banner-slot", "side-flagged"]) assert.ok(!html.includes('id="' + id + '"'), id);
});

test("css: rows never overflow sideways, long text wraps, a tall list scrolls, and the phone draws none", () => {
  const css = read("desktop.css");
  const rule = (sel) => { const m = new RegExp("\\n  " + sel.replace(/[.[\]*+?^$()|]/g, "\\$&") + " \\{([^}]*)\\}").exec(css); assert.ok(m, sel); return m[1]; };
  assert.match(rule("#side-notices"), /max-height:/);
  assert.match(rule("#side-notices"), /overflow-y: auto/);
  assert.match(rule("#side-notices"), /overflow-x: hidden/);
  assert.match(rule("#side-notices .ntext"), /min-width: 0/);
  assert.match(rule("#side-notices .ntext"), /text-overflow: ellipsis/);
  assert.match(rule("#side-notices .nsecond"), /overflow-wrap: anywhere/);
  assert.match(rule("#side-notices .notice.is-wrap .ntext"), /white-space: normal/);
  assert.match(rule("#side-notices .notice"), /position: relative/);
  assert.match(css, /\.menu\.notice-menu:has\(> \.menu-item\), [^{]*\{[^}]*position: fixed/);
  assert.match(read("app.css"), /#side-notices \{ display: none; \}/);
});

test("css: a quota window past 75 % is amber in the sidebar and on the rail; limit reached stays plain (U14)", () => {
  const css = read("desktop.css");
  assert.match(css, /#limits-side \.mtr\.hot \.bar i \{ background: var\(--warn\); \}/);
  assert.match(css, /#limits-side \.mtr\.hot \.pc, #limits-side \.mtr\.hot \.rs \{ color: var\(--warn\); \}/);
  assert.match(css, /\n  \.rm\.hot i \{ background: var\(--warn\); \}/);
  assert.doesNotMatch(css, /\.hot[^{]*\{[^}]*var\(--fg\)/);
  assert.match(css, /#limits-side \.mtr \.limit \{[^}]*color: var\(--fg\)/);
});

test("the list is hidden by app.css for the phone and shown again by desktop.css", () => {
  const css = (f) => require("node:fs").readFileSync(require("node:path").join(__dirname, "..", "static", f), "utf8");
  assert.match(css("app.css"), /#side-notices \{ display: none; \}/);
  const rule = css("desktop.css").match(/#side-notices \{([^}]*)\}/)[1];
  assert.match(rule, /display: block/, "without it nothing of the list is ever on screen");
  assert.match(css("desktop.css"), /#side-notices\[hidden\] \{ display: none; \}/);
});

test("the more button and its menu name their row, also after the row's text changed", () => {
  const p = page();
  p.set("disk", { text: "Disk low: 7 GB left", menu: [{ label: "Dismiss", run() {} }] });
  const more = () => readRow(p.list, "disk").more;
  assert.strictEqual(more().getAttribute("aria-label"), "More options: Disk low: 7 GB left");
  p.set("disk", { text: "Disk low: 6 GB left", menu: [{ label: "Dismiss", run() {} }] });
  assert.strictEqual(more().getAttribute("aria-label"), "More options: Disk low: 6 GB left");
  openMenu(p.doc, p.list, "disk");
  assert.strictEqual(p.doc.body.querySelector(".notice-menu").getAttribute("aria-label"), "More options: Disk low: 6 GB left");
});

test("hiding the sidebar closes an open menu", () => {
  const app = require("node:fs").readFileSync(require("node:path").join(__dirname, "../static/app.js"), "utf8");
  const from = app.indexOf("function toggleSidebar(");
  assert.match(app.slice(from, app.indexOf("\n}", from)), /noticeMenuClose\(false\)/);
});
