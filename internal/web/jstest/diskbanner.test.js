"use strict";
// diskbanner.js: the low-disk banner in the sidebar (#256 Part A), against the shared fake DOM, with the page's real
// healthmodel.js beside it. api, the timers, document.hidden, the visibilitychange listener and openSettings are the
// test's own.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");

const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");
const GiB = 2 ** 30;

const disk = (level, free) => ({ roles: ["data"], total_bytes: 96 * GiB, free_bytes: free, level, at: "2026-12-01T10:00:00Z" });
const report = (d) => ({ schema: 1, disks: d ? [d] : [], banner: d && d.level !== "ok" ? d : null });
const LOW = report(disk("low", 8.4 * GiB));
const CRIT = report(disk("critical", 0.9 * GiB));
const OK = report(disk("ok", 50 * GiB));

function page() {
  const doc = { activeElement: null, hidden: false, ev: {} };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  doc.addEventListener = (type, fn) => { (doc.ev[type] = doc.ev[type] || []).push(fn); };
  const slot = doc.createElement("div"); slot.hidden = true;
  const timers = new Map();
  let nextTimer = 1;
  const box = {
    ...iconStubs(() => doc.createElement("svg")),
    document: doc, window: { innerWidth: 1280 }, console, Date, Math, JSON, Promise,
    els: { "disk-banner-slot": slot },
    phone: false,
    mobileActive: () => box.phone,
    fetched: [], opened: [],
    next: LOW,
    api: (p) => { box.fetched.push(p); return Promise.resolve(box.next); },
    openSettings: (tab) => { box.opened.push(tab); },
    setInterval: (fn, ms) => { const id = nextTimer++; timers.set(id, { fn, ms }); return id; },
    clearInterval: (id) => { timers.delete(id); },
  };
  doc.getElementById = (id) => box.els[id] || null;
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["healthmodel.js", "diskbanner.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  const tick = () => { for (const t of [...timers.values()]) t.fn(); };
  const visible = (hidden) => { doc.hidden = hidden; for (const fn of doc.ev.visibilitychange || []) fn({}); };
  return { box, doc, slot, timers, tick, visible };
}
const flush = () => new Promise((r) => setImmediate(r));
const buttons = (slot) => slot.querySelectorAll("button");

test("low: an amber status banner with Open Health and Dismiss", async () => {
  const { box, slot } = page();
  box.diskBannerStart();
  await flush();
  assert.strictEqual(slot.hidden, false);
  const b = slot.children[0];
  assert.strictEqual(slot.children.length, 1);
  assert.strictEqual(b.className, "banner is-needs");
  assert.strictEqual(b.getAttribute("role"), "status");
  const title = b.querySelector(".banner-title");
  assert.strictEqual(title.textContent, "Low disk space");
  assert.strictEqual(title.children[0].getAttribute("data-icon"), "hard-drive");
  assert.strictEqual(b.querySelector("p").textContent,
    "Disk with CuliBox's data is almost full: 8.4 GB free of 96 GB. A full disk stops the store, the audit log and running sessions.");
  assert.deepStrictEqual(buttons(slot).map((x) => [x.textContent, x.className]),
    [["Open Health", "btn btn-sm"], ["Dismiss", "btn btn-ghost btn-sm"]]);
});

test("Open Health opens Settings › Health", async () => {
  const { box, slot } = page();
  box.diskBannerStart();
  await flush();
  buttons(slot)[0].click();
  assert.deepStrictEqual(box.opened, ["health"]);
});

test("Dismiss hides a low banner until reload; a critical one still shows", async () => {
  const { box, slot, tick } = page();
  box.diskBannerStart();
  await flush();
  buttons(slot)[1].click();
  assert.strictEqual(slot.hidden, true);
  assert.strictEqual(slot.children.length, 0);
  tick();
  await flush();
  assert.strictEqual(slot.hidden, true, "the next poll keeps it dismissed");
  box.next = CRIT;
  tick();
  await flush();
  assert.strictEqual(slot.hidden, false);
  assert.strictEqual(slot.children[0].querySelector(".banner-title").textContent, "Disk almost out of space");
});

test("critical: role alert, hl-crit, no Dismiss", async () => {
  const { box, slot } = page();
  box.next = CRIT;
  box.diskBannerStart();
  await flush();
  const b = slot.children[0];
  assert.strictEqual(b.className, "banner is-needs hl-crit");
  assert.strictEqual(b.getAttribute("role"), "alert");
  assert.strictEqual(b.querySelector("p").textContent,
    "Disk with CuliBox's data has 0.9 GB free of 96 GB. A full disk stops the store, the audit log and running sessions.");
  assert.deepStrictEqual(buttons(slot).map((x) => x.textContent), ["Open Health"]);
});

test("ok: the slot is hidden and empty, and a banner goes away when the disk recovers", async () => {
  const { box, slot, tick } = page();
  box.next = OK;
  box.diskBannerStart();
  await flush();
  assert.strictEqual(slot.hidden, true);
  assert.strictEqual(slot.children.length, 0);
  box.next = LOW;
  tick();
  await flush();
  assert.strictEqual(slot.hidden, false);
  box.next = OK;
  tick();
  await flush();
  assert.strictEqual(slot.hidden, true);
  assert.strictEqual(slot.children.length, 0);
});

test("an unchanged banner is not rebuilt (a screen reader hears it once)", async () => {
  const { box, slot, tick } = page();
  box.diskBannerStart();
  await flush();
  const first = slot.children[0];
  tick();
  await flush();
  assert.strictEqual(slot.children[0], first);
});

test("paintDiskBanner: a null model empties and hides the slot", () => {
  const { box, slot } = page();
  box.paintDiskBanner(slot, { level: "low", title: "Low disk space", body: "x", dismissable: true });
  assert.strictEqual(slot.hidden, false);
  box.paintDiskBanner(slot, null);
  assert.strictEqual(slot.hidden, true);
  assert.strictEqual(slot.children.length, 0);
});

test("the poll: once at start and every 60 s, none while hidden, one at once on becoming visible", async () => {
  const { box, timers, tick, visible } = page();
  box.diskBannerStart();
  assert.deepStrictEqual(box.fetched, ["/api/health/disk"]);
  assert.strictEqual(timers.size, 1);
  assert.strictEqual([...timers.values()][0].ms, 60000);
  box.diskBannerStart();
  assert.strictEqual(timers.size, 1, "a second start is a no-op");
  assert.strictEqual(box.fetched.length, 1);
  tick();
  assert.strictEqual(box.fetched.length, 2);
  visible(true);
  assert.strictEqual(box.fetched.length, 2, "going hidden fetches nothing");
  tick();
  assert.strictEqual(box.fetched.length, 2, "no fetch while hidden");
  visible(false);
  assert.strictEqual(box.fetched.length, 3, "visible again: at once");
  await flush();
});

test("a failed poll keeps what the banner said", async () => {
  const { box, slot, tick } = page();
  box.diskBannerStart();
  await flush();
  box.api = () => Promise.reject(new Error("offline"));
  tick();
  await flush();
  assert.strictEqual(slot.hidden, false);
});

test("a phone draws the banner too: the same title and body, Dismiss only (no Open Health: it has no phone target)", async () => {
  const { box, slot } = page();
  box.phone = true;
  box.diskBannerStart();
  await flush();
  assert.strictEqual(slot.hidden, false);
  const b = slot.children[0];
  assert.strictEqual(b.className, "banner is-needs");
  assert.strictEqual(b.getAttribute("role"), "status");
  assert.strictEqual(b.querySelector(".banner-title").textContent, "Low disk space");
  assert.strictEqual(b.querySelector("p").textContent,
    "Disk with CuliBox's data is almost full: 8.4 GB free of 96 GB. A full disk stops the store, the audit log and running sessions.");
  assert.deepStrictEqual(buttons(slot).map((x) => x.textContent), ["Dismiss"]);
  assert.deepStrictEqual(box.fetched, ["/api/health/disk"], "the same one fetch as the desktop, no phone poll of its own");
  buttons(slot)[0].click();
  assert.strictEqual(slot.hidden, true, "Dismiss works on the phone");
});

test("a phone with a critical disk: the alert, and no button at all", async () => {
  const { box, slot } = page();
  box.phone = true;
  box.next = CRIT;
  box.diskBannerStart();
  await flush();
  assert.strictEqual(slot.hidden, false);
  assert.strictEqual(slot.children[0].getAttribute("role"), "alert");
  assert.strictEqual(slot.children[0].className, "banner is-needs hl-crit");
  assert.deepStrictEqual(buttons(slot).map((x) => x.textContent), []);
});

test("crossing the phone edge repaints from the last report, with no new fetch", async () => {
  const { box, slot } = page();
  box.phone = true;
  box.diskBannerStart();
  await flush();
  assert.deepStrictEqual(buttons(slot).map((x) => x.textContent), ["Dismiss"]);
  box.phone = false;
  box.diskBannerSync();
  assert.deepStrictEqual(buttons(slot).map((x) => x.textContent), ["Open Health", "Dismiss"]);
  box.phone = true;
  box.diskBannerSync();
  assert.deepStrictEqual(buttons(slot).map((x) => x.textContent), ["Dismiss"]);
  assert.strictEqual(box.fetched.length, 1, "a crossing repaints; it never fetches");
});

test("a repaint with nothing changed leaves the banner node alone (a screen reader hears it once)", async () => {
  const { box, slot } = page();
  box.phone = true;
  box.diskBannerStart();
  await flush();
  const first = slot.children[0];
  box.diskBannerSync();
  assert.strictEqual(slot.children[0], first);
});
