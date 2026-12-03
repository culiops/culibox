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

test("design §2.3: a phone low-disk banner is one row: a title button (aria-expanded=false) and Dismiss; the paragraph is in .banner-more", async () => {
  const { box, slot } = page();
  box.phone = true;
  box.diskBannerStart();
  await flush();
  assert.strictEqual(slot.hidden, false);
  const b = slot.children[0];
  assert.strictEqual(b.className, "banner is-needs");
  assert.strictEqual(b.getAttribute("role"), "status");
  const tog = b.querySelector(".banner-tog");
  assert.strictEqual(tog.tag, "button");
  assert.strictEqual(tog.type, "button");
  assert.strictEqual(tog.className, "banner-title banner-tog");
  assert.strictEqual(tog.textContent, "Low disk space");
  assert.strictEqual(tog.children[0].getAttribute("data-icon"), "hard-drive", "the same icon");
  assert.strictEqual(tog.getAttribute("aria-expanded"), "false");
  const more = b.querySelector(".banner-more");
  assert.ok(more.getAttribute("id"), "the rest has an id");
  assert.strictEqual(tog.getAttribute("aria-controls"), more.getAttribute("id"));
  assert.strictEqual(more.querySelector("p").textContent,
    "Disk with CuliBox's data is almost full: 8.4 GB free of 96 GB. A full disk stops the store, the audit log and running sessions.");
  const row = b.querySelector(".banner-row");
  assert.deepStrictEqual(row.children.map((x) => x.textContent), ["Low disk space", "Dismiss"], "the row: the title and Dismiss");
  assert.ok(!row.contains(more.querySelector("p")), "the paragraph is not in the row");
  assert.ok(!more.querySelector("button"), "no Open Health on the phone: it has no phone target");
  assert.deepStrictEqual(box.fetched, ["/api/health/disk"], "the same one fetch as the desktop, no phone poll of its own");
});

test("a tap on the title opens and closes the rest; Dismiss still dismisses", async () => {
  const { box, slot } = page();
  box.phone = true;
  box.diskBannerStart();
  await flush();
  const b = slot.children[0];
  const tog = b.querySelector(".banner-tog");
  tog.click();
  assert.strictEqual(slot.children[0], b, "a toggle does not rebuild the banner");
  assert.ok(b.classList.contains("open"));
  assert.strictEqual(tog.getAttribute("aria-expanded"), "true");
  assert.strictEqual(slot.hidden, false, "a title tap does not dismiss");
  tog.click();
  assert.ok(!b.classList.contains("open"));
  assert.strictEqual(tog.getAttribute("aria-expanded"), "false");
  const dismiss = b.querySelector(".banner-row").children[1];
  assert.strictEqual(dismiss.textContent, "Dismiss");
  dismiss.click();
  assert.strictEqual(slot.hidden, true, "Dismiss works on the phone");
  assert.strictEqual(slot.children.length, 0);
});

test("design §3.7: a phone critical banner stays whole: alert, paragraph, no button", async () => {
  const { box, slot } = page();
  box.phone = true;
  box.next = CRIT;
  box.diskBannerStart();
  await flush();
  assert.strictEqual(slot.hidden, false);
  assert.strictEqual(slot.children[0].getAttribute("role"), "alert");
  assert.strictEqual(slot.children[0].className, "banner is-needs hl-crit");
  assert.deepStrictEqual(buttons(slot).map((x) => x.textContent), []);
  assert.strictEqual(slot.children[0].querySelector(".banner-title").tag, "div", "the title is today's div, no disclosure");
  assert.ok(slot.children[0].querySelector("p"), "the paragraph is in the banner itself");
  assert.strictEqual(slot.children[0].querySelector(".banner-more"), null);
});

test("crossing the phone edge repaints from the last report, with no new fetch", async () => {
  const { box, slot } = page();
  box.phone = true;
  box.diskBannerStart();
  await flush();
  assert.ok(slot.querySelector(".banner-tog"), "the phone's one-row build");
  box.phone = false;
  box.diskBannerSync();
  assert.deepStrictEqual(buttons(slot).map((x) => x.textContent), ["Open Health", "Dismiss"]);
  box.phone = true;
  box.diskBannerSync();
  assert.deepStrictEqual(buttons(slot).map((x) => x.textContent), ["Low disk space", "Dismiss"]);
  assert.strictEqual(box.fetched.length, 1, "a crossing repaints; it never fetches");
});

test("crossing the edge with the banner open: the desktop banner is the full one", async () => {
  const { box, slot } = page();
  box.phone = true;
  box.diskBannerStart();
  await flush();
  slot.querySelector(".banner-tog").click();
  box.phone = false;
  box.diskBannerSync();
  const b = slot.children[0];
  assert.strictEqual(b.className, "banner is-needs", "no open class on the desktop build");
  assert.strictEqual(b.querySelector(".banner-tog"), null);
  assert.strictEqual(b.querySelector(".banner-more"), null);
  assert.strictEqual(b.querySelector(".banner-title").tag, "div");
  assert.ok(b.querySelector("p"));
  assert.deepStrictEqual(buttons(slot).map((x) => x.textContent), ["Open Health", "Dismiss"]);
  box.phone = true;
  box.diskBannerSync();
  const back = slot.children[0];
  assert.ok(back.classList.contains("open"), "back on the phone the banner is still showing, so it is still open");
  assert.strictEqual(back.querySelector(".banner-tog").getAttribute("aria-expanded"), "true");
});

test("open survives a repaint with a new number, and a banner that comes back starts closed", async () => {
  const { box, slot, tick } = page();
  box.phone = true;
  box.diskBannerStart();
  await flush();
  slot.querySelector(".banner-tog").click();
  box.next = report(disk("low", 7.9 * GiB));
  tick();
  await flush();
  const b = slot.children[0];
  assert.ok(b.querySelector("p").textContent.includes("7.9 GB"), "repainted with the new number");
  assert.ok(b.classList.contains("open"), "still open");
  assert.strictEqual(b.querySelector(".banner-tog").getAttribute("aria-expanded"), "true");
  box.next = OK;
  tick();
  await flush();
  assert.strictEqual(slot.hidden, true);
  box.next = LOW;
  tick();
  await flush();
  const again = slot.children[0];
  assert.ok(!again.classList.contains("open"), "a banner that comes back starts closed");
  assert.strictEqual(again.querySelector(".banner-tog").getAttribute("aria-expanded"), "false");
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

test("a full disk in between closes the low banner's disclosure: low (opened) -> critical -> low starts closed", async () => {
  const { box, slot, tick } = page();
  box.phone = true;
  box.diskBannerStart();
  await flush();
  slot.querySelector(".banner-tog").click();
  assert.ok(slot.children[0].classList.contains("open"), "opened");
  box.next = CRIT;
  tick();
  await flush();
  assert.ok(slot.querySelector(".hl-crit"), "the whole critical banner");
  box.next = LOW;
  tick();
  await flush();
  const again = slot.children[0];
  assert.ok(!again.classList.contains("open"), "the low banner comes back closed");
  assert.strictEqual(again.querySelector(".banner-tog").getAttribute("aria-expanded"), "false");
});
