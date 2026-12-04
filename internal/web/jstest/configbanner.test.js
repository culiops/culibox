"use strict";
// configbanner.js: the "config.json changed, restart to apply" banner (#389), against the shared fake DOM. api, the
// timers, document.hidden, copyText, showToast and mobileActive are the test's own.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");

const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");

const SVC = "culibox service restart";
const BODY = "These settings apply after a restart. Agent sessions keep running across it.";
const HAND = "Stop the running culibox serve and start it again.";
const CH3 = { changed: ["web_port", "box_image", "audit"], restart: SVC };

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
    document: doc, window: { innerWidth: 1280 }, console, Date, Math, JSON, Promise, Array, Object, String,
    els: { "config-banner-slot": slot },
    phone: false,
    mobileActive: () => box.phone,
    fetched: [], copied: [], toasts: [],
    next: CH3,
    api: (p) => { box.fetched.push(p); return box.next instanceof Error ? Promise.reject(box.next) : Promise.resolve(box.next); },
    copyText: (t, done) => { box.copied.push(t); done(true); },
    showToast: (m, o) => { box.toasts.push([m, o.error]); },
    setInterval: (fn, ms) => { const id = nextTimer++; timers.set(id, { fn, ms }); return id; },
    clearInterval: (id) => { timers.delete(id); },
  };
  doc.getElementById = (id) => box.els[id] || null;
  box.globalThis = box;
  const ctx = vm.createContext(box);
  new vm.Script(read("configbanner.js"), { filename: "configbanner.js" }).runInContext(ctx);
  const tick = () => { for (const t of [...timers.values()]) t.fn(); };
  const visible = (hidden) => { doc.hidden = hidden; for (const fn of doc.ev.visibilitychange || []) fn({}); };
  return { box, doc, slot, timers, tick, visible };
}
const flush = () => new Promise((r) => setImmediate(r));
const buttons = (slot) => slot.querySelectorAll("button");
const keys = (n) => Array.from({ length: n }, (_, i) => "k" + String(i + 1).padStart(2, "0"));

test("model: null for no changes, for no state and for a fetch error", () => {
  const { box } = page();
  assert.strictEqual(box.configBannerModel({ changed: [] }), null);
  assert.strictEqual(box.configBannerModel({}), null);
  assert.strictEqual(box.configBannerModel(null), null);
  assert.strictEqual(box.configBannerModel(undefined), null);
});

test("model: the title lists the sorted names; the service restart is a command, the body is fixed", () => {
  const { box } = page();
  const m = box.configBannerModel(CH3);
  assert.strictEqual(m.kind, "changed");
  assert.strictEqual(m.title, "config.json changed: audit, box_image, web_port");
  assert.strictEqual(m.body, BODY);
  assert.strictEqual(m.restart, SVC);
});

test("model: more than 8 names ends with 'and N more'", () => {
  const { box } = page();
  assert.strictEqual(box.configBannerModel({ changed: keys(8) }).title, "config.json changed: " + keys(8).join(", "));
  assert.strictEqual(box.configBannerModel({ changed: keys(11) }).title,
    "config.json changed: " + keys(8).join(", ") + ", and 3 more");
  assert.strictEqual(box.configBannerModel({ changed: keys(9) }).title,
    "config.json changed: " + keys(8).join(", ") + ", and 1 more");
});

test("model: a hand-run serve has no restart command", () => {
  const { box } = page();
  const m = box.configBannerModel({ changed: ["web_port"] });
  assert.strictEqual(m.restart, "");
  assert.strictEqual(m.kind, "changed");
});

test("model: an error wins over changed names, with the error's own words and no restart", () => {
  const { box } = page();
  const m = box.configBannerModel({ changed: ["web_port"], error: "web_port: must be 1-65535", restart: SVC });
  assert.strictEqual(m.kind, "error");
  assert.strictEqual(m.title, "config.json has an error");
  assert.strictEqual(m.body, "web_port: must be 1-65535. CuliBox would not start with it; fix the file before a restart.");
  assert.strictEqual(m.restart, "");
  const e = box.configBannerModel({ error: "invalid JSON." });
  assert.strictEqual(e.body, "invalid JSON. CuliBox would not start with it; fix the file before a restart.", "no doubled full stop");
  assert.strictEqual(box.configBannerModel({ error: "x", changed: [] }).kind, "error", "an error with no names is still a banner");
});

test("desktop: a status banner with the title, the body, the restart command and a Copy button", async () => {
  const { box, slot } = page();
  box.configBannerStart();
  await flush();
  assert.deepStrictEqual(box.fetched, ["/api/config-state"]);
  assert.strictEqual(slot.hidden, false);
  assert.strictEqual(slot.children.length, 1);
  const b = slot.children[0];
  assert.strictEqual(b.className, "banner is-needs");
  assert.strictEqual(b.getAttribute("role"), "status");
  assert.strictEqual(b.querySelector(".banner-title").textContent, "config.json changed: audit, box_image, web_port");
  assert.strictEqual(b.querySelector("p").textContent, BODY);
  const restart = b.querySelector(".cfg-restart");
  assert.strictEqual(restart.textContent, "Restart: " + SVC);
  assert.strictEqual(restart.querySelector("code").textContent, SVC);
  assert.deepStrictEqual(buttons(slot).map((x) => [x.textContent, x.className]), [["Copy", "btn btn-sm"]]);
});

test("Copy copies the command and says so in a toast; a failed copy says what to do", async () => {
  const { box, slot } = page();
  box.configBannerStart();
  await flush();
  buttons(slot)[0].click();
  assert.deepStrictEqual(box.copied, [SVC]);
  assert.deepStrictEqual(box.toasts, [["Command copied", false]]);
  box.copyText = (t, done) => done(false);
  buttons(slot)[0].click();
  assert.deepStrictEqual(box.toasts[1], ["Could not copy. Select the command and copy it.", true]);
});

test("desktop: a hand-run serve gets the sentence, no command and no Copy", async () => {
  const { box, slot } = page();
  box.next = { changed: ["web_port"] };
  box.configBannerStart();
  await flush();
  const b = slot.children[0];
  assert.strictEqual(b.querySelector(".cfg-restart").textContent, HAND);
  assert.strictEqual(b.querySelector("code"), null);
  assert.deepStrictEqual(buttons(slot).map((x) => x.textContent), []);
});

test("desktop: an error banner is an alert with the error text and no restart line", async () => {
  const { box, slot } = page();
  box.next = { changed: ["web_port"], error: "invalid JSON", restart: SVC };
  box.configBannerStart();
  await flush();
  const b = slot.children[0];
  assert.strictEqual(b.className, "banner is-needs hl-crit");
  assert.strictEqual(b.getAttribute("role"), "alert");
  assert.strictEqual(b.querySelector(".banner-title").textContent, "config.json has an error");
  assert.strictEqual(b.querySelector("p").textContent,
    "invalid JSON. CuliBox would not start with it; fix the file before a restart.");
  assert.strictEqual(b.querySelector(".cfg-restart"), null);
  assert.deepStrictEqual(buttons(slot).map((x) => x.textContent), []);
});

test("a key or error that looks like markup reaches the page as text", async () => {
  const { box, slot } = page();
  const evil = "<img src=x onerror=alert(1)>";
  box.next = { changed: [evil], restart: SVC };
  box.configBannerStart();
  await flush();
  assert.ok(slot.querySelector(".banner-title").textContent.includes(evil));
  assert.strictEqual(slot.querySelector("img"), null, "no element was made from it");
  box.next = { error: evil };
  box.configBannerTick();
  await flush();
  assert.ok(slot.querySelector("p").textContent.startsWith(evil));
  assert.strictEqual(slot.querySelector("img"), null);
});

test("nothing to say: the slot is hidden and empty, and a banner goes away when the file changes back", async () => {
  const { box, slot, tick } = page();
  box.next = { changed: [] };
  box.configBannerStart();
  await flush();
  assert.strictEqual(slot.hidden, true);
  assert.strictEqual(slot.children.length, 0);
  box.next = CH3;
  tick();
  await flush();
  assert.strictEqual(slot.hidden, false);
  box.next = CH3;
  tick();
  await flush();
  box.next = { changed: [] };
  tick();
  await flush();
  assert.strictEqual(slot.hidden, true, "the file changed back: the banner goes away");
});

test("a shown banner survives a later fetch error; a never-loaded state with an error stays hidden", async () => {
  const { box, slot, tick } = page();
  box.next = new Error("404");
  box.configBannerStart();
  await flush();
  assert.strictEqual(slot.hidden, true, "never loaded + error: no banner");
  assert.strictEqual(slot.children.length, 0);
  box.next = CH3;
  tick();
  await flush();
  assert.strictEqual(slot.hidden, false);
  const shown = slot.children[0];
  box.next = new Error("offline");
  tick();
  await flush();
  assert.strictEqual(slot.hidden, false, "one failed poll keeps the banner");
  assert.strictEqual(slot.children[0], shown, "and does not rebuild it");
  box.phone = true;
  box.configBannerSync();
  assert.ok(slot.querySelector(".banner-tog"), "the kept state still repaints on a width change");
  box.next = { changed: [] };
  tick();
  await flush();
  assert.strictEqual(slot.hidden, true, "a good answer of nothing changed still clears it");
});

test("an unchanged banner is not rebuilt (a screen reader hears it once); a new name list is", async () => {
  const { box, slot, tick } = page();
  box.configBannerStart();
  await flush();
  const first = slot.children[0];
  tick();
  await flush();
  assert.strictEqual(slot.children[0], first);
  box.next = { changed: ["audit", "box_image", "web_port", "tier"], restart: SVC };
  tick();
  await flush();
  assert.notStrictEqual(slot.children[0], first);
  assert.ok(slot.children[0].querySelector(".banner-title").textContent.endsWith("tier, web_port"));
});

test("the poll: once at start and every 60 s, none while hidden, one at once on becoming visible", async () => {
  const { box, timers, tick, visible } = page();
  box.configBannerStart();
  assert.deepStrictEqual(box.fetched, ["/api/config-state"]);
  assert.strictEqual(timers.size, 1);
  assert.strictEqual([...timers.values()][0].ms, 60000);
  box.configBannerStart();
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

test("phone: one banner-row whose title toggles .banner-more; the rest is in .banner-more, not twice", async () => {
  const { box, slot } = page();
  box.phone = true;
  box.configBannerStart();
  await flush();
  assert.strictEqual(slot.hidden, false);
  const b = slot.children[0];
  assert.strictEqual(b.className, "banner is-needs");
  assert.strictEqual(b.getAttribute("role"), "status");
  const row = b.querySelector(".banner-row");
  assert.strictEqual(slot.querySelectorAll(".banner-row").length, 1);
  const tog = b.querySelector(".banner-tog");
  assert.strictEqual(tog.tag, "button");
  assert.strictEqual(tog.type, "button");
  assert.strictEqual(tog.className, "banner-title banner-tog");
  assert.strictEqual(tog.textContent, "config.json changed: audit, box_image, web_port");
  assert.strictEqual(tog.getAttribute("aria-expanded"), "false");
  const more = b.querySelector(".banner-more");
  assert.ok(more.getAttribute("id"));
  assert.strictEqual(tog.getAttribute("aria-controls"), more.getAttribute("id"));
  assert.deepStrictEqual(row.children.map((x) => x.textContent), ["config.json changed: audit, box_image, web_port"]);
  assert.strictEqual(more.querySelector("p").textContent, BODY);
  assert.strictEqual(more.querySelector("code").textContent, SVC);
  assert.deepStrictEqual(buttons(more).map((x) => x.textContent), ["Copy"]);
  assert.strictEqual(slot.querySelectorAll("p").length, 1, "the body once");
  assert.deepStrictEqual(box.fetched, ["/api/config-state"], "no phone poll of its own");
  tog.click();
  assert.strictEqual(slot.children[0], b, "a toggle does not rebuild");
  assert.ok(b.classList.contains("open"));
  assert.strictEqual(tog.getAttribute("aria-expanded"), "true");
  tog.click();
  assert.ok(!b.classList.contains("open"));
});

test("phone: an error banner is a row too, with the error in .banner-more; open survives a repaint", async () => {
  const { box, slot, tick } = page();
  box.phone = true;
  box.next = { error: "invalid JSON" };
  box.configBannerStart();
  await flush();
  const b = slot.children[0];
  assert.strictEqual(b.getAttribute("role"), "alert");
  assert.strictEqual(b.className, "banner is-needs hl-crit");
  assert.strictEqual(b.querySelector(".banner-tog").textContent, "config.json has an error");
  b.querySelector(".banner-tog").click();
  box.next = { error: "invalid value" };
  tick();
  await flush();
  const again = slot.children[0];
  assert.ok(again.classList.contains("open"), "still open after a new text");
  assert.ok(again.querySelector("p").textContent.startsWith("invalid value."));
  box.next = { changed: [] };
  tick();
  await flush();
  box.next = { error: "invalid value" };
  tick();
  await flush();
  assert.ok(!slot.children[0].classList.contains("open"), "a banner that comes back starts closed");
});

test("phone: a hand-run serve's sentence is in .banner-more", async () => {
  const { box, slot } = page();
  box.phone = true;
  box.next = { changed: ["web_port"] };
  box.configBannerStart();
  await flush();
  assert.strictEqual(slot.querySelector(".banner-more .cfg-restart").textContent, HAND);
});

test("crossing the phone edge repaints from the last state, with no new fetch", async () => {
  const { box, slot } = page();
  box.phone = true;
  box.configBannerStart();
  await flush();
  assert.ok(slot.querySelector(".banner-tog"));
  box.phone = false;
  box.configBannerSync();
  assert.strictEqual(slot.querySelector(".banner-tog"), null);
  assert.deepStrictEqual(buttons(slot).map((x) => x.textContent), ["Copy"]);
  box.phone = true;
  box.configBannerSync();
  assert.ok(slot.querySelector(".banner-tog"));
  assert.strictEqual(box.fetched.length, 1);
});
