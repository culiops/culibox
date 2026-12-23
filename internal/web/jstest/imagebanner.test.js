"use strict";
// imagebanner.js: the "a newer box image is available" banner and Set up box (#389), against the shared fake DOM. api, askConfirm,
// the timers, localStorage, document.hidden, copyText, showToast and mobileActive are the test's own.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");
const { noticeDom, loadNotices, titleOf, labelsOf, buttonOf, secondOf } = require("./noticepage.js");

const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");

const UPDATE = { verdict: "update", explicit: false, download_mb: 412, want: "sha256:aaa", setup_cmd: "culibox box setup" };
const T_UPDATE = "A newer box image is available (about 412 MB)";
const T_ROW = "New box image (about 412 MB)"; // the desktop row; T_UPDATE is its tooltip and the phone's title
const CONFIRM_BODY = "This runs culibox box setup: it downloads about 412 MB (when needed) and removes old box images no box uses. Running boxes keep their image until they restart.";
const MAC_NOTE = "On this Mac, a changed VM folder list is applied too (a VM restart); setup refuses while any box runs.";
const RUNNING = { id: 3, state: "running", started_ms: 1, elapsed_ms: 5000, lines: ["pulling layer 2/9"] };
const DONE = { id: 3, state: "done", started_ms: 1, elapsed_ms: 70000, lines: ["ok"] };
const FAILED = { id: 3, state: "failed", started_ms: 1, elapsed_ms: 9000, lines: ["FAIL: no space left"], error: "FAIL: no space left", command: "culibox box setup" };
const KEY = "agent-box:imageBannerDismissed";

function err(status, code, msg) { const e = new Error(msg || String(status)); e.status = status; e.code = code || ""; return e; }

function page() {
  const doc = { activeElement: null, hidden: false, ev: {} };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  doc.addEventListener = (type, fn) => { (doc.ev[type] = doc.ev[type] || []).push(fn); };
  const slot = doc.createElement("div"); slot.hidden = true;
  const list = noticeDom(doc);
  const timers = new Map();
  let nextTimer = 1;
  const store = new Map();
  const box = {
    ...iconStubs(() => doc.createElement("svg")),
    document: doc, window: { innerWidth: 1280 }, console, Date, Math, JSON, Promise, Array, Object, String, Number,
    els: { "image-banner-slot": slot, "side-notices": list },
    phone: false,
    mobileActive: () => box.phone,
    apiOpts: [], fetched: [], posts: [], copied: [], toasts: [], confirms: [],
    image: UPDATE,            // /api/box-image answer (an Error rejects)
    job: err(404, "", "no setup has run"), // GET /api/box-image/setup answer
    postResult: RUNNING,      // POST answer (an Error rejects)
    answer: true,             // askConfirm's answer
    api: (p, o) => {
      box.fetched.push(p + (o && o.method ? " " + o.method : ""));
      box.apiOpts.push([p, o]);
      let r;
      if (p === "/api/box-image") r = box.image;
      else if (o && o.method === "POST") { box.posts.push(p); r = box.postResult; }
      else r = box.job;
      return r instanceof Error ? Promise.reject(r) : Promise.resolve(r);
    },
    askConfirm: (o) => { box.confirms.push(o); return Promise.resolve(box.answer); },
    copyText: (t, done) => { box.copied.push(t); done(true); },
    showToast: (m, o) => { box.toasts.push([m, o && o.error]); },
    localStorage: { getItem: (k) => (store.has(k) ? store.get(k) : null), setItem: (k, v) => { store.set(k, String(v)); }, removeItem: (k) => { store.delete(k); } },
    setInterval: (fn, ms) => { const id = nextTimer++; timers.set(id, { fn, ms }); return id; },
    clearInterval: (id) => { timers.delete(id); },
  };
  doc.getElementById = (id) => box.els[id] || null;
  box.globalThis = box;
  const ctx = vm.createContext(box);
  loadNotices(ctx);
  new vm.Script(read("imagebanner.js"), { filename: "imagebanner.js" }).runInContext(ctx);
  const tickAll = () => { for (const t of [...timers.values()]) t.fn(); };
  const tickMs = (ms) => { for (const t of [...timers.values()]) if (t.ms === ms) t.fn(); };
  return { box, doc, slot, list, timers, store, tickAll, tickMs, run: (code) => vm.runInContext(code, ctx) };
}
const flush = async () => { for (let i = 0; i < 6; i++) await new Promise((r) => setImmediate(r)); };
const labels = labelsOf;
const btn = buttonOf;
const JOBMS = 1000;
const IMGMS = 30 * 60 * 1000;

test("model: current, current-local, missing, unknown and no report say nothing", () => {
  const { box } = page();
  for (const v of ["current", "current-local", "missing", "unknown", "", "bogus"]) {
    assert.strictEqual(box.imageBannerModel({ verdict: v, want: "w" }, null, null, null), null, v);
  }
  assert.strictEqual(box.imageBannerModel(null, null, null, null), null);
  assert.strictEqual(box.imageBannerModel(undefined, null, null, null), null);
});

test("model: update names the size when download_mb > 0 and not when it is 0 or absent", () => {
  const { box } = page();
  assert.strictEqual(box.imageBannerModel(UPDATE, null, null, null).title, T_UPDATE);
  assert.strictEqual(box.imageBannerModel({ ...UPDATE, download_mb: undefined }, null, null, null).title, "A newer box image is available");
  assert.strictEqual(box.imageBannerModel({ ...UPDATE, download_mb: 0 }, null, null, null).title, "A newer box image is available");
  const m = box.imageBannerModel(UPDATE, null, null, null);
  assert.strictEqual(m.kind, "update");
  assert.strictEqual(m.explicit, false);
});

test("model: stale-unknown has its own title", () => {
  const { box } = page();
  const m = box.imageBannerModel({ verdict: "stale-unknown", want: "w", explicit: false }, null, null, null);
  assert.strictEqual(m.kind, "update");
  assert.strictEqual(m.title, "The box image may be out of date");
});

test("model: dismissed hides update and stale-unknown until want changes", () => {
  const { box } = page();
  assert.strictEqual(box.imageBannerModel(UPDATE, null, "sha256:aaa", null), null);
  assert.ok(box.imageBannerModel(UPDATE, null, "sha256:old", null));
  assert.strictEqual(box.imageBannerModel({ verdict: "stale-unknown", want: "w" }, null, "w", null), null);
});

test("model: a job decides over the report; a closed done or failed job gives the report back", () => {
  const { box } = page();
  assert.strictEqual(box.imageBannerModel(UPDATE, RUNNING, null, null).kind, "running");
  assert.strictEqual(box.imageBannerModel(UPDATE, RUNNING, "sha256:aaa", 3).kind, "running", "running is never hidden");
  assert.strictEqual(box.imageBannerModel(UPDATE, DONE, null, null).kind, "done");
  assert.strictEqual(box.imageBannerModel(UPDATE, FAILED, null, null).kind, "failed");
  assert.strictEqual(box.imageBannerModel(UPDATE, DONE, null, 3).kind, "update");
  assert.strictEqual(box.imageBannerModel(UPDATE, FAILED, null, 3).kind, "update");
  assert.strictEqual(box.imageBannerModel(UPDATE, DONE, null, 2).kind, "done", "another job's Close does not hide this one");
  assert.strictEqual(box.imageBannerModel({ verdict: "current" }, DONE, null, 3), null);
});

test("model: running title counts seconds under a minute and whole minutes after, with the last output line", () => {
  const { box } = page();
  const t = (ms, lines) => box.imageBannerModel(UPDATE, { ...RUNNING, elapsed_ms: ms, lines }, null, null);
  assert.strictEqual(t(0, []).title, "Setting up the box image… 0 s");
  assert.strictEqual(t(59999, []).title, "Setting up the box image… 59 s");
  assert.strictEqual(t(60000, []).title, "Setting up the box image… 1 min");
  assert.strictEqual(t(185000, []).title, "Setting up the box image… 3 min");
  assert.strictEqual(t(5000, ["a", "b"]).last, "b");
  assert.strictEqual(t(5000, []).last, "");
});

test("model: done and failed copy", () => {
  const { box } = page();
  assert.strictEqual(box.imageBannerModel(UPDATE, DONE, null, null).title, "The box image is set up.");
  const f = box.imageBannerModel(UPDATE, FAILED, null, null);
  assert.strictEqual(f.title, "Box setup failed");
  assert.strictEqual(f.error, "FAIL: no space left");
  assert.strictEqual(f.hint, "Run it in a terminal to see every step: ");
  assert.strictEqual(f.command, "culibox box setup");
});

test("desktop update: a row with Set up box… and Dismiss in its menu", async () => {
  const { box, list: slot } = page();
  box.imageBannerStart();
  await flush();
  assert.strictEqual(slot.hidden, false);
  const b = slot.children[0];
  assert.strictEqual(b.className, "notice is-plain");
  assert.strictEqual(b.getAttribute("role"), "status");
  assert.strictEqual(b.querySelector(".ntext").textContent, T_ROW);
  assert.strictEqual(b.querySelector(".sr-only").textContent, T_UPDATE);
  assert.strictEqual(b.querySelector(".nact").textContent, "Set up box…");
  assert.deepStrictEqual(labels(slot), ["Set up box…", "Dismiss"]);
  assert.strictEqual(secondOf(slot), "", "no second line without an explicit pin");
});

test("explicit pin: no Set up button, the config line in mono and a Copy button", async () => {
  const { box, list: slot } = page();
  box.image = { ...UPDATE, explicit: true, config_line: '"box_image": "ghcr.io/x/y@sha256:aaa"' };
  box.imageBannerStart();
  await flush();
  assert.deepStrictEqual(labels(slot), ["Copy", "Dismiss"]);
  assert.strictEqual(slot.querySelector("p").textContent.startsWith("Your config pins box_image. To use the new one, set:"), true);
  assert.strictEqual(slot.querySelector("code").textContent, '"box_image": "ghcr.io/x/y@sha256:aaa"');
  btn(slot, "Copy").click();
  assert.deepStrictEqual(box.copied, ['"box_image": "ghcr.io/x/y@sha256:aaa"']);
  assert.strictEqual(box.toasts[0][1], false);
  box.copyText = (t, done) => done(false);
  btn(slot, "Copy").click();
  assert.strictEqual(box.toasts[1][1], true);
});

test("Dismiss stores want, hides the banner, survives a reload and ends when want changes", async () => {
  const { box, list: slot, store, tickMs } = page();
  box.imageBannerStart();
  await flush();
  btn(slot, "Dismiss").click();
  assert.strictEqual(store.get(KEY), "sha256:aaa");
  assert.strictEqual(slot.hidden, true);
  assert.strictEqual(slot.children.length, 0);
  tickMs(IMGMS);
  await flush();
  assert.strictEqual(slot.hidden, true, "the same want stays dismissed");
  box.image = { ...UPDATE, want: "sha256:bbb" };
  tickMs(IMGMS);
  await flush();
  assert.strictEqual(slot.hidden, false, "a newer want brings it back");
  // A new page load reads the stored value.
  const p2 = page();
  p2.store.set(KEY, "sha256:aaa");
  p2.box.imageBannerStart();
  await flush();
  assert.strictEqual(p2.list.hidden, true);
});

test("imageBannerUndismiss clears the stored dismissal and the one in memory; the next imageBannerSync paints the banner again (#424)", async () => {
  const { box, list: slot, store } = page();
  box.imageBannerStart();
  await flush();
  btn(slot, "Dismiss").click();
  assert.strictEqual(store.get(KEY), "sha256:aaa");
  assert.strictEqual(slot.hidden, true);
  box.imageBannerUndismiss();
  assert.strictEqual(store.has(KEY), false, "the localStorage entry is removed");
  assert.strictEqual(slot.hidden, true, "undismiss alone repaints nothing");
  box.imageBannerSync();
  assert.strictEqual(slot.hidden, false, "the banner is back");
  assert.deepStrictEqual(labels(slot), ["Set up box…", "Dismiss"]);
  // A page load after it no longer finds the dismissal.
  const p2 = page();
  p2.store.set(KEY, "sha256:aaa");
  p2.box.imageBannerUndismiss();
  assert.strictEqual(p2.store.has(KEY), false);
});

test("imageBannerUndismiss with a localStorage that throws does not throw and still shows the banner (#424)", async () => {
  const { box, list: slot } = page();
  box.imageBannerStart();
  await flush();
  btn(slot, "Dismiss").click();
  box.localStorage = { getItem() { throw new Error("denied"); }, setItem() { throw new Error("denied"); }, removeItem() { throw new Error("denied"); } };
  assert.doesNotThrow(() => box.imageBannerUndismiss());
  box.imageBannerSync();
  assert.strictEqual(slot.hidden, false);
});

test("a localStorage that throws does not break the banner or Dismiss", async () => {
  const { box, list: slot } = page();
  box.localStorage = { getItem() { throw new Error("denied"); }, setItem() { throw new Error("denied"); } };
  box.imageBannerStart();
  await flush();
  assert.strictEqual(slot.hidden, false);
  btn(slot, "Dismiss").click();
  assert.strictEqual(slot.hidden, true, "dismissed for this page load at least");
});

test("Set up box…: the confirm has the exact copy, no Mac note off the Mac, and a Cancel changes nothing", async () => {
  const { box, list: slot } = page();
  box.answer = false;
  box.imageBannerStart();
  await flush();
  btn(slot, "Set up box…").click();
  await flush();
  assert.strictEqual(box.confirms.length, 1);
  const c = box.confirms[0];
  assert.strictEqual(c.title, "Set up the box image?");
  assert.strictEqual(c.body, CONFIRM_BODY);
  assert.strictEqual(c.confirmLabel, "Set up box");
  assert.strictEqual(c.focusCancel, true);
  assert.ok(!c.danger);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(c.notes)), []);
  assert.deepStrictEqual(box.posts, []);
});

test("Set up box…: on a Mac (vm_folders) the confirm adds the VM note", async () => {
  const { box, list: slot } = page();
  box.vmFoldersOn = true;
  box.answer = false;
  box.imageBannerStart();
  await flush();
  btn(slot, "Set up box…").click();
  await flush();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(box.confirms[0].notes)), [[MAC_NOTE]]);
});

test("confirm body with no download size still says it plainly", () => {
  const { box } = page();
  const c = box.imageBannerConfirm({ ...UPDATE, download_mb: 0 });
  assert.strictEqual(c.body, "This runs culibox box setup: it downloads the image (when needed) and removes old box images no box uses. Running boxes keep their image until they restart.");
});

test("a second click while the confirm is open asks once", async () => {
  const { box, list: slot } = page();
  let resolve;
  box.askConfirm = (o) => { box.confirms.push(o); return new Promise((r) => { resolve = r; }); };
  box.imageBannerStart();
  await flush();
  const b = btn(slot, "Set up box…");
  b.click();
  b.click();
  await flush();
  assert.strictEqual(box.confirms.length, 1);
  resolve(false);
  await flush();
});

test("confirmed: POST, then the running banner polls the job every second until it is not running", async () => {
  const { box, list: slot, timers, tickMs } = page();
  box.imageBannerStart();
  await flush();
  assert.strictEqual(timers.size, 1, "only the image poll before a job");
  btn(slot, "Set up box…").click();
  await flush();
  assert.deepStrictEqual(box.posts, ["/api/box-image/setup"]);
  assert.ok(box.fetched.includes("/api/box-image/setup POST"));
  assert.strictEqual(timers.size, 2);
  assert.strictEqual(Array.from(timers.values()).filter((t) => t.ms === JOBMS).length, 1);
  const b = slot.children[0];
  assert.strictEqual(b.querySelector(".ntext").textContent, "Setting up the box image… 5 s");
  assert.strictEqual(b.querySelector(".nsecond").textContent, "pulling layer 2/9");
  assert.deepStrictEqual(labels(slot), [], "no button while it runs (no kill, no restart)");
  box.job = { ...RUNNING, elapsed_ms: 61000, lines: ["pulling layer 3/9"] };
  const before = box.fetched.length;
  tickMs(JOBMS);
  await flush();
  assert.strictEqual(box.fetched.length, before + 1);
  assert.strictEqual(slot.children[0], b, "a running banner is updated in place, not rebuilt each second");
  assert.strictEqual(b.querySelector(".ntext").textContent, "Setting up the box image… 1 min");
  assert.strictEqual(b.querySelector(".nsecond").textContent, "pulling layer 3/9");
  box.job = DONE;
  tickMs(JOBMS);
  await flush();
  assert.strictEqual(timers.size, 1, "the job poll stopped");
  assert.strictEqual(slot.children[0].querySelector(".ntext").textContent, "The box image is set up.");
  assert.deepStrictEqual(labels(slot), ["Close"]);
});

test("running with no output yet has no last-line element", async () => {
  const { box, list: slot } = page();
  box.postResult = { ...RUNNING, lines: [] };
  box.imageBannerStart();
  await flush();
  btn(slot, "Set up box…").click();
  await flush();
  assert.strictEqual(secondOf(slot), "");
});

test("409 setup_running: the page follows the running job instead of starting another", async () => {
  const { box, list: slot, timers } = page();
  box.postResult = err(409, "setup_running", "the box image is already being set up");
  box.imageBannerStart();
  await flush();
  box.job = { ...RUNNING, id: 8 }; // another tab started it after this page loaded
  btn(slot, "Set up box…").click();
  await flush();
  assert.strictEqual(box.toasts.length, 0, "not an error");
  assert.strictEqual(slot.children[0].querySelector(".ntext").textContent, "Setting up the box image… 5 s");
  assert.strictEqual(Array.from(timers.values()).filter((t) => t.ms === JOBMS).length, 1);
});

test("another refusal (403) is a toast with its own words and no job", async () => {
  const { box, list: slot, timers } = page();
  box.postResult = err(403, "", "setting up the box image needs this page's signed-in browser session");
  box.imageBannerStart();
  await flush();
  btn(slot, "Set up box…").click();
  await flush();
  assert.deepStrictEqual(box.toasts, [["setting up the box image needs this page's signed-in browser session", true]]);
  assert.strictEqual(timers.size, 1);
  assert.strictEqual(slot.children[0].querySelector(".ntext").textContent, T_ROW);
});

test("a job running at page load is picked up and polled", async () => {
  const { box, list: slot, timers } = page();
  box.job = { ...RUNNING, id: 5 };
  box.imageBannerStart();
  await flush();
  assert.strictEqual(slot.children[0].querySelector(".ntext").textContent, "Setting up the box image… 5 s");
  assert.strictEqual(Array.from(timers.values()).filter((t) => t.ms === JOBMS).length, 1);
});

test("a job that finished before the page loaded is not shown again; the next job is", async () => {
  const { box, list: slot, timers } = page();
  box.job = { ...DONE, id: 5 };
  box.imageBannerStart();
  await flush();
  assert.strictEqual(slot.children[0].querySelector(".ntext").textContent, T_ROW);
  assert.strictEqual(timers.size, 1);
  box.job = { ...DONE, id: 6 };
  box.postResult = { ...RUNNING, id: 6 };
  btn(slot, "Set up box…").click();
  await flush();
  assert.strictEqual(slot.children[0].querySelector(".ntext").textContent, "Setting up the box image… 5 s");
});

test("failed: the error line, the terminal hint with the command and a Copy, and Close", async () => {
  const { box, list: slot, tickMs, timers } = page();
  box.job = { ...RUNNING, id: 3 };
  box.imageBannerStart();
  await flush();
  box.job = FAILED;
  tickMs(JOBMS);
  await flush();
  assert.strictEqual(timers.size, 1);
  const b = slot.children[0];
  assert.strictEqual(b.className, "notice is-red is-wrap");
  assert.strictEqual(b.getAttribute("role"), "alert");
  assert.strictEqual(b.querySelector(".ntext").textContent, "Box setup failed");
  assert.strictEqual(b.querySelector(".img-err").textContent, "FAIL: no space left");
  assert.strictEqual(b.querySelector(".img-hint").textContent, "Run it in a terminal to see every step: culibox box setupCopy", "Copy sits beside the command");
  assert.strictEqual(b.querySelector(".img-hint code").textContent, "culibox box setup");
  assert.deepStrictEqual(labels(slot), ["Close", "Copy"], "Close is the row's action; Copy is under it, beside the command");
  btn(slot, "Copy").click();
  assert.deepStrictEqual(box.copied, ["culibox box setup"]);
});

test("Close on done hides that job and refetches /api/box-image; the update banner shows from the fresh report", async () => {
  const { box, list: slot, tickMs } = page();
  box.job = { ...RUNNING, id: 3 };
  box.imageBannerStart();
  await flush();
  box.job = DONE;
  tickMs(JOBMS);
  await flush();
  box.image = { verdict: "current", want: "sha256:aaa" };
  const n = box.fetched.filter((p) => p === "/api/box-image").length;
  btn(slot, "Close").click();
  await flush();
  assert.strictEqual(box.fetched.filter((p) => p === "/api/box-image").length, n + 1);
  assert.strictEqual(slot.hidden, true);
  assert.strictEqual(slot.children.length, 0);
});

test("Close on failed brings the update banner back so the user can try again", async () => {
  const { box, list: slot, tickMs } = page();
  box.job = { ...RUNNING, id: 3 };
  box.imageBannerStart();
  await flush();
  box.job = FAILED;
  tickMs(JOBMS);
  await flush();
  btn(slot, "Close").click();
  await flush();
  assert.strictEqual(slot.children[0].querySelector(".ntext").textContent, T_ROW);
});

test("job poll: a 404 (job gone) stops the poll and refetches the report; other errors keep polling", async () => {
  const { box, list: slot, timers, tickMs } = page();
  box.job = { ...RUNNING };
  box.imageBannerStart();
  await flush();
  box.job = err(500, "", "boom");
  tickMs(JOBMS);
  await flush();
  assert.strictEqual(timers.size, 2, "still polling");
  assert.strictEqual(slot.children[0].querySelector(".ntext").textContent, "Setting up the box image… 5 s", "keeps the last state");
  box.job = err(404, "", "no setup has run");
  tickMs(JOBMS);
  await flush();
  assert.strictEqual(timers.size, 1);
  assert.strictEqual(slot.children[0].querySelector(".ntext").textContent, T_ROW);
});

test("server strings reach the page as text: an output line and an error that look like markup", async () => {
  const { box, list: slot, tickMs } = page();
  const evil = "<img src=x onerror=alert(1)>";
  box.job = { ...RUNNING, lines: ["x", evil] };
  box.imageBannerStart();
  await flush();
  assert.strictEqual(slot.querySelector(".nsecond").textContent, evil);
  assert.strictEqual(slot.querySelector("img"), null);
  box.job = { ...FAILED, error: evil, lines: [evil] };
  tickMs(JOBMS);
  await flush();
  assert.strictEqual(slot.querySelector(".img-err").textContent, evil);
  assert.strictEqual(slot.querySelector("img"), null);
  const p = page();
  p.box.image = { ...UPDATE, explicit: true, config_line: evil };
  p.box.imageBannerStart();
  await flush();
  assert.strictEqual(p.list.querySelector("code").textContent, evil);
  assert.strictEqual(p.list.querySelector("img"), null);
});

test("the poll: the report at load and every 30 min, none while hidden; a failed fetch keeps the banner", async () => {
  const { box, doc, list: slot, timers, tickMs } = page();
  box.imageBannerStart();
  await flush();
  assert.strictEqual(box.fetched.filter((p) => p === "/api/box-image").length, 1);
  const img = Array.from(timers.values()).filter((t) => t.ms === IMGMS);
  assert.strictEqual(img.length, 1);
  box.imageBannerStart();
  assert.strictEqual(timers.size, 1, "a second start is a no-op");
  const shown = slot.children[0];
  tickMs(IMGMS);
  await flush();
  assert.strictEqual(box.fetched.filter((p) => p === "/api/box-image").length, 2);
  assert.strictEqual(slot.children[0], shown, "an unchanged banner is not rebuilt");
  doc.hidden = true;
  tickMs(IMGMS);
  await flush();
  assert.strictEqual(box.fetched.filter((p) => p === "/api/box-image").length, 2, "no fetch while hidden");
  doc.hidden = false;
  box.image = err(500, "", "docker down");
  tickMs(IMGMS);
  await flush();
  assert.strictEqual(slot.children[0], shown, "a failed fetch keeps what it said");
  box.image = { verdict: "current", want: "sha256:aaa" };
  tickMs(IMGMS);
  await flush();
  assert.strictEqual(slot.hidden, true);
});

test("a 404 at load (no box layer) shows nothing", async () => {
  const { box, list: slot } = page();
  box.image = err(404, "", "not found");
  box.imageBannerStart();
  await flush();
  assert.strictEqual(slot.hidden, true);
  assert.strictEqual(slot.children.length, 0);
});

test("phone: one banner-row; the title toggles .banner-more; Set up box… is inside .banner-more; nothing twice", async () => {
  const { box, slot } = page();
  box.phone = true;
  box.image = { ...UPDATE, explicit: false };
  box.imageBannerStart();
  await flush();
  const b = slot.children[0];
  assert.strictEqual(b.className, "banner is-needs");
  assert.strictEqual(slot.querySelectorAll(".banner-row").length, 1);
  const tog = b.querySelector(".banner-tog");
  assert.strictEqual(tog.tag, "button");
  assert.strictEqual(tog.className, "banner-title banner-tog");
  assert.strictEqual(tog.textContent, T_UPDATE);
  assert.strictEqual(tog.getAttribute("aria-expanded"), "false");
  const more = b.querySelector(".banner-more");
  assert.strictEqual(tog.getAttribute("aria-controls"), more.getAttribute("id"));
  assert.deepStrictEqual(labels(more), ["Set up box…"]);
  assert.deepStrictEqual(labels(b.querySelector(".banner-row")), [T_UPDATE, "Dismiss"]);
  assert.strictEqual(slot.querySelectorAll(".banner-title").length, 1, "the title once");
  tog.click();
  assert.strictEqual(slot.children[0], b, "a toggle does not rebuild");
  assert.ok(b.classList.contains("open"));
  assert.strictEqual(tog.getAttribute("aria-expanded"), "true");
  btn(more, "Set up box…").click();
  await flush();
  assert.strictEqual(box.confirms.length, 1);
});

test("phone: an explicit pin has the line and Copy in .banner-more; running and failed are rows too", async () => {
  const { box, slot, tickMs } = page();
  box.phone = true;
  box.image = { ...UPDATE, explicit: true, config_line: "L" };
  box.imageBannerStart();
  await flush();
  assert.deepStrictEqual(labels(slot.querySelector(".banner-more")), ["Copy"]);
  assert.strictEqual(slot.querySelector(".banner-more code").textContent, "L");
  const p = page();
  p.box.phone = true;
  p.box.job = { ...RUNNING };
  p.box.imageBannerStart();
  await flush();
  assert.strictEqual(p.slot.querySelector(".banner-tog").textContent, "Setting up the box image… 5 s");
  assert.strictEqual(p.slot.querySelector(".banner-more .img-last").textContent, "pulling layer 2/9");
  p.box.job = FAILED;
  p.tickMs(JOBMS);
  await flush();
  assert.strictEqual(p.slot.querySelector(".banner-tog").textContent, "Box setup failed");
  assert.deepStrictEqual(labels(p.slot.querySelector(".banner-row")), ["Box setup failed", "Close"]);
  assert.deepStrictEqual(labels(p.slot.querySelector(".banner-more")), ["Copy"]);
  assert.strictEqual(p.slot.querySelectorAll(".img-err").length, 1);
  assert.strictEqual(p.box.fetched.filter((x) => x === "/api/box-image").length, 1, "no phone poll of its own");
});

test("crossing the phone edge repaints from the last state with no new fetch", async () => {
  const { box, slot } = page();
  box.imageBannerStart();
  await flush();
  const n = box.fetched.length;
  assert.strictEqual(slot.querySelector(".banner-tog"), null);
  box.phone = true;
  box.imageBannerSync();
  assert.ok(slot.querySelector(".banner-tog"));
  box.phone = false;
  box.imageBannerSync();
  assert.strictEqual(slot.querySelector(".banner-tog"), null);
  assert.strictEqual(box.fetched.length, n);
});

test("the module loads in a plain vm context with no require and no module", () => {
  const { box } = page();
  for (const f of ["imageBannerModel", "imageBannerStart", "imageBannerSync", "imageBannerConfirm"]) {
    assert.strictEqual(typeof box[f], "function", f);
  }
});

// ---- final review of #389: poll guards, Close, lost contact, binary_replaced, M4 ----

const LOST = "Lost contact with CuliBox; reload the page to see the setup's progress.";
const jobReqs = (box) => box.fetched.filter((p) => p === "/api/box-image/setup").length;

test("job poll: no new request while one is pending, and one again after it answers", async () => {
  const { box, tickMs } = page();
  box.job = { ...RUNNING };
  box.imageBannerStart();
  await flush();
  let resolve;
  box.job = new Promise((r) => { resolve = r; });
  const before = jobReqs(box);
  tickMs(JOBMS); tickMs(JOBMS); tickMs(JOBMS);
  assert.strictEqual(jobReqs(box), before + 1, "three ticks while one request is pending ask once");
  resolve({ ...RUNNING, elapsed_ms: 7000 });
  await flush();
  box.job = { ...RUNNING, elapsed_ms: 8000 };
  tickMs(JOBMS);
  await flush();
  assert.strictEqual(jobReqs(box), before + 2);
});

test("job poll: a pending request that fails frees the guard", async () => {
  const { box, tickMs } = page();
  box.job = { ...RUNNING };
  box.imageBannerStart();
  await flush();
  let reject;
  box.job = new Promise((_, r) => { reject = r; });
  const before = jobReqs(box);
  tickMs(JOBMS);
  reject(err(500, "", "boom"));
  await flush();
  box.job = { ...RUNNING };
  tickMs(JOBMS);
  assert.strictEqual(jobReqs(box), before + 2);
});

test("job poll: a late running reply after the job was seen done does not bring the banner back to running", async () => {
  const { box, list: slot, timers, tickMs, run } = page();
  box.job = { ...RUNNING };
  box.imageBannerStart();
  await flush();
  let resolve;
  box.job = new Promise((r) => { resolve = r; });
  tickMs(JOBMS); // a request for job 3 is out
  run("imageBannerJob = " + JSON.stringify(DONE) + "; imageBannerJobStop(); imageBannerSync();"); // the job was seen done meanwhile
  assert.strictEqual(slot.children[0].querySelector(".ntext").textContent, "The box image is set up.");
  resolve({ ...RUNNING, elapsed_ms: 9000 }); // ...and the late answer says running
  await flush();
  assert.strictEqual(slot.children[0].querySelector(".ntext").textContent, "The box image is set up.", "stays done");
  assert.strictEqual(Array.from(timers.values()).filter((t) => t.ms === JOBMS).length, 0, "no poll restarted");
});

test("job poll: a reply for an older job id is ignored; a newer job's is taken", async () => {
  const { box, list: slot, tickMs } = page();
  box.job = { ...RUNNING, id: 5 };
  box.imageBannerStart();
  await flush();
  box.job = { ...RUNNING, id: 4, elapsed_ms: 99000, lines: ["from the old job"] };
  tickMs(JOBMS);
  await flush();
  assert.strictEqual(slot.children[0].querySelector(".ntext").textContent, "Setting up the box image… 5 s");
  assert.strictEqual(slot.children[0].querySelector(".nsecond").textContent, "pulling layer 2/9");
  box.job = { ...RUNNING, id: 6, elapsed_ms: 2000, lines: ["new job"] };
  tickMs(JOBMS);
  await flush();
  assert.strictEqual(slot.children[0].querySelector(".ntext").textContent, "Setting up the box image… 2 s");
});

test("Close on done clears the cached report first: no update banner before the refetch answers", async () => {
  const { box, list: slot, tickMs } = page();
  box.job = { ...RUNNING, id: 3 };
  box.imageBannerStart();
  await flush();
  box.job = DONE;
  tickMs(JOBMS);
  await flush();
  let resolve;
  box.image = new Promise((r) => { resolve = r; }); // the refetch, still pending
  btn(slot, "Close").click();
  await flush();
  assert.strictEqual(slot.hidden, true, "the stale \"newer image\" is not repainted while the report is fetched");
  assert.strictEqual(slot.children.length, 0);
  resolve(UPDATE); // a really newer image: it shows from the fresh answer
  await flush();
  assert.strictEqual(slot.children[0].querySelector(".ntext").textContent, T_ROW);
});

test("Close on failed also clears the cached report before refetching", async () => {
  const { box, list: slot, tickMs } = page();
  box.job = { ...RUNNING, id: 3 };
  box.imageBannerStart();
  await flush();
  box.job = FAILED;
  tickMs(JOBMS);
  await flush();
  box.image = new Promise(() => {});
  btn(slot, "Close").click();
  await flush();
  assert.strictEqual(slot.hidden, true);
});

test("job poll: three failures in a row stop the poll and say contact was lost; a success in between resets the count", async () => {
  const { box, list: slot, timers, tickMs } = page();
  box.job = { ...RUNNING };
  box.imageBannerStart();
  await flush();
  const base = jobReqs(box);
  box.job = err(401, "", "sign in again");
  tickMs(JOBMS); await flush();
  tickMs(JOBMS); await flush();
  box.job = { ...RUNNING, elapsed_ms: 8000 };
  tickMs(JOBMS); await flush(); // a success: the count starts over
  box.job = err(401, "", "sign in again");
  tickMs(JOBMS); await flush();
  tickMs(JOBMS); await flush();
  assert.strictEqual(Array.from(timers.values()).filter((t) => t.ms === JOBMS).length, 1, "two failures after a success: still polling");
  assert.strictEqual(slot.querySelector(".nsecond").textContent, "pulling layer 2/9");
  tickMs(JOBMS); await flush(); // the third in a row
  assert.strictEqual(jobReqs(box), base + 6);
  assert.strictEqual(Array.from(timers.values()).filter((t) => t.ms === JOBMS).length, 0, "the poll stopped");
  const b = slot.children[0];
  assert.strictEqual(b.querySelector(".ntext").textContent, "Setting up the box image… 8 s", "the running state's text stays");
  const line = b.querySelector(".nsecond");
  assert.strictEqual(line.textContent, LOST);
  assert.strictEqual(b.getAttribute("aria-live"), "off", "the running row ticks without being read out again");
  assert.deepStrictEqual(labels(slot), [], "still no button");
  tickMs(JOBMS); await flush();
  assert.strictEqual(jobReqs(box), base + 6, "no fourth request");
});

test("job poll: lost contact on the phone keeps the row and puts the line in .banner-more", async () => {
  const { box, slot, tickMs } = page();
  box.phone = true;
  box.job = { ...RUNNING };
  box.imageBannerStart();
  await flush();
  box.job = err(401, "", "x");
  for (let i = 0; i < 3; i++) { tickMs(JOBMS); await flush(); }
  assert.strictEqual(slot.querySelector(".banner-tog").textContent, "Setting up the box image… 5 s");
  assert.strictEqual(slot.querySelector(".banner-more .img-last").textContent, LOST);
});

test("409 binary_replaced: the message is a toast, no job is followed and no poll starts", async () => {
  const { box, list: slot, timers } = page();
  const msg = "CuliBox was replaced on disk since it started. Restart it first, then set up the box.";
  box.postResult = err(409, "binary_replaced", msg);
  box.imageBannerStart();
  await flush();
  const base = jobReqs(box);
  btn(slot, "Set up box…").click();
  await flush();
  assert.deepStrictEqual(box.toasts, [[msg, true]]);
  assert.strictEqual(Array.from(timers.values()).filter((t) => t.ms === JOBMS).length, 0, "no job poll");
  assert.strictEqual(jobReqs(box), base, "no job fetch");
  assert.strictEqual(slot.children[0].querySelector(".ntext").textContent, T_ROW, "the update banner stays");
});

test("M4: a pinned box_image with stale-unknown shows no banner; a pinned update still shows the line", async () => {
  const { box, list: slot } = page();
  const pinned = { verdict: "stale-unknown", explicit: true, want: "", configured: "ghcr.io/x/y:dated", info: { id: "sha256:" + "a".repeat(64) } };
  assert.strictEqual(box.imageBannerModel(pinned, null, null, null), null);
  assert.ok(box.imageBannerModel({ ...pinned, explicit: false }, null, null, null), "unpinned stale-unknown still shows");
  assert.ok(box.imageBannerModel({ ...UPDATE, explicit: true, config_line: "L" }, null, null, null), "pinned update still shows");
  box.image = pinned;
  box.imageBannerStart();
  await flush();
  assert.strictEqual(slot.hidden, true);
  assert.strictEqual(slot.children.length, 0);
});

test("M4: the dismiss key is want, else info.id, else configured; an empty want no longer hides every stale-unknown", async () => {
  const idA = "sha256:" + "a".repeat(64);
  const idB = "sha256:" + "b".repeat(64);
  const stale = (over) => ({ verdict: "stale-unknown", explicit: false, want: "", configured: "culibox-box:1", info: { id: idA }, ...over });
  const { box, list: slot, store, tickMs } = page();
  assert.strictEqual(box.imageBannerModel(stale(), null, idA, null), null, "dismissed by info.id");
  assert.ok(box.imageBannerModel(stale({ info: { id: idB } }), null, idA, null), "another image id comes back");
  assert.ok(box.imageBannerModel(stale(), null, "", null), "the old empty-want key hides nothing now");
  assert.strictEqual(box.imageBannerModel(stale({ info: undefined }), null, "culibox-box:1", null), null, "falls back to configured");
  assert.ok(box.imageBannerModel(stale({ info: undefined, configured: "culibox-box:2" }), null, "culibox-box:1", null));
  assert.strictEqual(box.imageBannerModel({ ...UPDATE }, null, "sha256:aaa", null), null, "want still wins when present");
  // End to end: Dismiss stores the info.id and a different image shows again.
  box.image = stale();
  box.imageBannerStart();
  await flush();
  btn(slot, "Dismiss").click();
  assert.strictEqual(store.get(KEY), idA);
  assert.strictEqual(slot.hidden, true);
  box.image = stale({ info: { id: idB } });
  tickMs(IMGMS);
  await flush();
  assert.strictEqual(slot.hidden, false, "a different stale image shows the banner again");
});

test("job poll: asks with a 10 s deadline; a timeout frees the guard and counts as one of the three failures", async () => {
  const { box, list: slot, timers, tickMs } = page();
  box.job = { ...RUNNING };
  box.imageBannerStart();
  await flush();
  const setupGets = () => box.apiOpts.filter(([p, o]) => p === "/api/box-image/setup" && !(o && o.method));
  tickMs(JOBMS);
  await flush();
  const polled = setupGets().slice(-1)[0];
  assert.ok(polled && polled[1] && polled[1].timeoutMs === 10000, "the poll passes timeoutMs: 10000");
  // The real api() aborts at the deadline and rejects with a timedOut error (no status); a fetch that never answers does that.
  const timedOut = () => Object.assign(new Error("timed out"), { timedOut: true });
  let reject;
  box.job = new Promise((_, r) => { reject = r; });
  const before = jobReqs(box);
  tickMs(JOBMS);
  tickMs(JOBMS);
  assert.strictEqual(jobReqs(box), before + 1, "guarded while the hung request is pending");
  reject(timedOut());
  await flush();
  box.job = { ...RUNNING };
  tickMs(JOBMS);
  await flush();
  assert.strictEqual(jobReqs(box), before + 2, "the guard was released by the timeout");
  // Three timeouts in a row stop the poll with the lost-contact line.
  for (let i = 0; i < 3; i++) {
    box.job = Promise.reject(timedOut());
    tickMs(JOBMS);
    await flush();
  }
  assert.strictEqual(Array.from(timers.values()).filter((t) => t.ms === JOBMS).length, 0, "the poll stopped");
  assert.strictEqual(slot.querySelector(".nsecond").textContent, LOST);
});
