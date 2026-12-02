"use strict";
// healthtab.js: Settings › Health, Part A of #256 (the Disks and Storage cards, the page head and the 5 s poll),
// against the shared fake DOM, with the page's real healthmodel.js beside it. api, the timers and document.hidden
// are the test's own.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");

const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");
const GiB = 2 ** 30;
const MiB = 2 ** 20;
const NOW = Date.parse("2026-12-01T10:00:00Z");
const ago = (s) => new Date(NOW - s * 1000).toISOString();

function page() {
  const doc = { activeElement: null, hidden: false };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const panel = doc.createElement("div");
  const head = doc.createElement("div"); head.className = "set-head";
  const body = doc.createElement("div"); body.className = "hl-body";
  panel.append(head, body);
  const timers = new Map();
  let nextTimer = 1;
  const box = {
    document: doc, console, Date, Math, JSON, Promise,
    els: { health: panel },
    fetched: [],
    answer: () => Promise.resolve(data()),
    api: (p) => { box.fetched.push(p); return box.answer(); },
    setInterval: (fn, ms) => { const id = nextTimer++; timers.set(id, { fn, ms }); return id; },
    clearInterval: (id) => { timers.delete(id); },
  };
  doc.getElementById = (id) => box.els[id] || null;
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["healthmodel.js", "healthtab.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  // tick: run every live interval once, as if its period had passed.
  const tick = () => { for (const t of [...timers.values()]) t.fn(); };
  return { box, doc, panel, body, timers, tick };
}

const disk = (roles, free, total, level) => ({ roles, free_bytes: free, total_bytes: total, level, at: ago(12) });
const cat = (key, bytes, extra) => Object.assign({ key, bytes }, extra);
function data(dockerOver) {
  return {
    snapshot: {
      schema: 1, at: ago(3),
      server: { at: ago(3), rss: 210 * MiB, cpu_percent: 3, goroutines: 412, fds: 61, uptime_sec: 3 * 86400 + 600, version: "v0.51.2" },
      children: { at: ago(3), by_kind: { abduco: 14, docker: 2, git: 0, other: 1 }, sessions: 14, method: "process-tree",
        all: { rss: 4.1 * GiB, cpu_percent: 38, procs: 40 } },
      host: { at: ago(3), mem_total: 11.7 * GiB, mem_available: 1.9 * GiB, cpu_percent: 41, load: [2.3, 1.9, 1.6], cores: 6, method: "proc" },
      disks: [disk(["data", "docker"], 8.4 * GiB, 96 * GiB, "low"), disk(["clones"], 212 * GiB, 458 * GiB, "ok")],
      storage: {
        at: ago(40), took_ms: 2100, partial: false, measuring: false,
        categories: [
          cat("boxstate.homes", 5.1 * GiB), cat("boxstate.conversations", 0.6 * GiB), cat("accounts", 1.5 * GiB),
          cat("bundle", 311 * MiB), cat("databases", 220 * MiB), cat("backups", 180 * MiB), cat("other", 40 * MiB),
          cat("clones", 638 * MiB, { count: 3 }),
        ],
        docker: Object.assign({
          at: ago(40), took_ms: 1200, scope: "machine",
          images: { bytes: 21.7e9, reclaimable: 14.5e9 }, containers: { bytes: 1.2e9, reclaimable: 0 },
          volumes: { bytes: 1.1e9, reclaimable: 0 }, build_cache: { bytes: 3.1e9, reclaimable: 0 },
          culibox_images: 8.2e9, box_containers: 0.9e9,
        }, dockerOver),
      },
    },
    paths: { data: "~/.local/share/culibox", docker: "/var/lib/docker", clones: "/srv/work" },
  };
}

const cls = (root, c) => root.querySelectorAll("." + c);
const flush = () => new Promise((r) => setImmediate(r));

test("renderHealth: four cards in order CuliBox, Host, Disks, Storage, each with its age", () => {
  const { box, body } = page();
  box.renderHealth(body, data(), NOW);
  const cards = cls(body, "hl-card");
  assert.strictEqual(cards.length, 4);
  assert.deepStrictEqual(cards.map((c) => c.querySelector(".hl-title").textContent), ["CuliBox", "Host", "Disks", "Storage"]);
  assert.deepStrictEqual(cards.map((c) => c.querySelector(".hl-when").textContent),
    ["checked 3 s ago", "checked 3 s ago", "checked 12 s ago", "measured 40 s ago (took 2.1 s)"]);
  for (const c of cards) {
    assert.strictEqual(c.tag, "section");
    assert.strictEqual(c.getAttribute("aria-labelledby"), c.querySelector(".hl-title").getAttribute("id"));
  }
});

test("renderHealth: the CuliBox card rows, subs and note", () => {
  const { box, body } = page();
  box.renderHealth(body, data(), NOW);
  const card = cls(body, "hl-card")[0];
  const rows = cls(card, "hl-row");
  assert.strictEqual(rows.length, 3);
  assert.deepStrictEqual(rows.map((r) => r.querySelector(".hl-k").textContent),
    ["CuliBox server", "CuliBox + everything it runsincludes the agents of host sessions", "Children now"]);
  assert.strictEqual(rows[0].querySelector(".hl-v").textContent, "210 MB · 3 % CPU · 412 goroutines · 61 open files · up 3 d · v0.51.2");
  assert.strictEqual(rows[1].querySelector(".hl-k .hl-sub").textContent, "includes the agents of host sessions");
  assert.strictEqual(rows[1].querySelector(".hl-v .hl-sub").textContent, "Boxed sessions are counted per box, on their session.");
  assert.strictEqual(rows[1].querySelector(".hl-v").textContent, "4.1 GB · 38 % CPU · 14 sessionsBoxed sessions are counted per box, on their session.");
  assert.strictEqual(rows[2].querySelector(".hl-v").textContent, "abduco 14 · docker 2 · git 0 · other 1");
  assert.match(card.querySelector(".hl-note").textContent, /^Memory is each process's resident memory, added up/);
});

test("renderHealth: the CuliBox card while measuring, and with a children failure", () => {
  const { box, body } = page();
  const d = data();
  d.snapshot.measuring = true;
  delete d.snapshot.server;
  delete d.snapshot.children;
  box.renderHealth(body, d, NOW);
  let card = cls(body, "hl-card")[0];
  assert.strictEqual(card.querySelector(".hl-when").textContent, "measuring…");
  assert.strictEqual(cls(card, "hl-row").length, 0);
  const e = data();
  e.snapshot.children.unavailable = "process table not available";
  e.snapshot.children.sessions = 0;
  box.renderHealth(body, e, NOW);
  card = cls(body, "hl-card")[0];
  const rows = cls(card, "hl-row");
  assert.strictEqual(rows[1].querySelector(".hl-v").textContent, "unavailable: process table not available");
  assert.strictEqual(rows[2].querySelector(".hl-v").textContent, "unavailable: process table not available");
});

test("renderHealth: a server reason goes in as text, never markup", () => {
  const { box, body } = page();
  const d = data();
  d.snapshot.server.rss = undefined;
  d.snapshot.server.unavailable = "<img src=x onerror=alert(1)>";
  box.renderHealth(body, d, NOW);
  const row = cls(cls(body, "hl-card")[0], "hl-row")[0];
  assert.strictEqual(row.querySelector(".hl-sub").textContent, "unavailable: <img src=x onerror=alert(1)>");
  assert.strictEqual(body.querySelector("img"), null);
});

test("renderHealth: the Host card: Memory with its meter, CPU, Load with its inline sub", () => {
  const { box, body } = page();
  box.renderHealth(body, data(), NOW);
  const card = cls(body, "hl-card")[1];
  assert.strictEqual(card.querySelector(".hl-title").getAttribute("id"), "hl-t-host");
  const rows = cls(card, "hl-row");
  assert.deepStrictEqual(rows.map((r) => r.querySelector(".hl-k").textContent), ["Memory", "CPU", "Load"]);
  assert.strictEqual(rows[0].querySelector(".hl-v").textContent, "9.8 of 11.7 GB used");
  const meter = rows[0].querySelector(".meter");
  assert.strictEqual(meter.getAttribute("role"), "img");
  assert.strictEqual(meter.getAttribute("aria-label"), "84 % of memory used");
  assert.strictEqual(meter.querySelector("i").style.width, "84%");
  assert.strictEqual(rows[1].querySelector(".hl-v").textContent, "41 % of 6 cores");
  assert.strictEqual(rows[2].querySelector(".hl-v").textContent, "2.3 · 1.9 · 1.6 1, 5 and 15 min");
  assert.strictEqual(rows[2].querySelector(".hl-v span.hl-sub").textContent, " 1, 5 and 15 min");
  assert.strictEqual(card.querySelector(".hl-note"), null);
});

test("renderHealth: the Host card on macOS says approximate; absent numbers say why; no host yet reads measuring", () => {
  const { box, body } = page();
  const d = data();
  Object.assign(d.snapshot.host, { method: "sysctl+ps (approximate)", load: undefined, unavailable: "load not readable" });
  box.renderHealth(body, d, NOW);
  let rows = cls(cls(body, "hl-card")[1], "hl-row");
  assert.strictEqual(rows[0].querySelector(".hl-k .hl-sub").textContent, "approximate");
  assert.strictEqual(rows[1].querySelector(".hl-k .hl-sub").textContent, "approximate");
  assert.strictEqual(rows[2].querySelector(".hl-v").textContent, "not measuredunavailable: load not readable");
  delete d.snapshot.host;
  box.renderHealth(body, d, NOW);
  const card = cls(body, "hl-card")[1];
  assert.strictEqual(card.querySelector(".hl-when").textContent, "measuring…");
  assert.strictEqual(cls(card, "hl-row").length, 0);
});

test("renderHealth: the Box VM row in the CuliBox card only when the snapshot has a VM", () => {
  const { box, body } = page();
  const d = data();
  box.renderHealth(body, d, NOW);
  assert.strictEqual(cls(cls(body, "hl-card")[0], "hl-row").length, 3);
  d.snapshot.vm = { at: ago(3), mem_configured: 8 * GiB, mem_used: 3.1 * GiB, disk_total: 0, disk_free: 0, disk_unavailable: "box VM disk not readable" };
  box.renderHealth(body, d, NOW);
  const rows = cls(cls(body, "hl-card")[0], "hl-row");
  assert.strictEqual(rows.length, 4);
  assert.strictEqual(rows[3].querySelector(".hl-k").textContent, "Box VM");
  assert.strictEqual(rows[3].querySelector(".hl-v").textContent,
    "3.1 of 8 GB used inside (8 GB reserved, box_vm_memory_gib)disk inside: unavailable on macOS: box VM disk not readable");
  d.snapshot.vm = { at: ago(3), mem_configured: 8 * GiB, mem_used: 0, disk_total: 0, disk_free: 0, unavailable: "box VM stopped" };
  box.renderHealth(body, d, NOW);
  assert.strictEqual(cls(cls(body, "hl-card")[0], "hl-row")[3].querySelector(".hl-v").textContent, "unavailable on macOS: box VM stopped");
});

test("renderHealth: the Disks rows, chip, meter, same-disk sub and note", () => {
  const { box, body } = page();
  box.renderHealth(body, data(), NOW);
  const disks = cls(body, "hl-card")[2];
  const rows = cls(disks, "hl-row");
  assert.strictEqual(rows.length, 3);
  const [dataRow, dockerRow, clonesRow] = rows;
  const k = dataRow.querySelector(".hl-k");
  assert.strictEqual(k.textContent, "Data folder~/.local/share/culibox");
  const sub = k.querySelector(".hl-sub");
  assert.ok(sub.classList.contains("mono"));
  assert.strictEqual(sub.getAttribute("title"), "~/.local/share/culibox");
  assert.strictEqual(dataRow.querySelector(".hl-line").textContent, "8.4 GB free of 96 GB low");
  const chip = dataRow.querySelector(".chip");
  assert.strictEqual(chip.className, "chip chip-needs");
  assert.strictEqual(chip.textContent, "low");
  const fill = dataRow.querySelector(".meter.is-low i");
  assert.ok(fill, "a low meter");
  assert.strictEqual(fill.parent.className, "meter is-low");
  assert.strictEqual(fill.style.width, "91%");
  assert.strictEqual(fill.parent.getAttribute("role"), "img");
  assert.strictEqual(fill.parent.getAttribute("aria-label"), "91 % used");
  // Same disk: the sub text, no meter, no "no data".
  assert.strictEqual(dockerRow.querySelector(".hl-k").textContent, "Docker/var/lib/docker");
  assert.strictEqual(dockerRow.querySelector(".hl-v").textContent, "same disk as the data folder");
  assert.strictEqual(dockerRow.querySelector(".meter"), null);
  // An ok disk: no chip, a plain meter.
  assert.strictEqual(clonesRow.querySelector(".hl-line").textContent, "212 GB free of 458 GB");
  assert.strictEqual(clonesRow.querySelector(".chip"), null);
  assert.strictEqual(clonesRow.querySelector(".meter").className, "meter");
  assert.strictEqual(clonesRow.querySelector(".meter i").style.width, "54%");
  assert.strictEqual(disks.querySelector(".hl-note").textContent,
    "Low means under 10 % free (at least 5 GB, at most 20 GB). Every CuliBox page then shows a banner.");
});

test("renderHealth: a critical disk wears the red chip and meter; an unavailable one shows its reason and no meter", () => {
  const { box, body } = page();
  const d = data();
  d.snapshot.disks = [
    disk(["data"], 0.9 * GiB, 96 * GiB, "critical"),
    { roles: ["clones"], total_bytes: 0, free_bytes: 0, level: "", at: ago(12), unavailable: "could not read free space" },
  ];
  box.renderHealth(body, d, NOW);
  const [crit, un] = cls(cls(body, "hl-card")[2], "hl-row");
  assert.strictEqual(crit.querySelector(".chip").className, "chip chip-error");
  assert.strictEqual(crit.querySelector(".chip").textContent, "critical");
  assert.strictEqual(crit.querySelector(".meter").className, "meter is-crit");
  assert.strictEqual(un.querySelector(".hl-v").textContent, "unavailable: could not read free space");
  assert.strictEqual(un.querySelector(".meter"), null);
});

test("renderHealth: no disks yet reads measuring, not a blank", () => {
  const { box, body } = page();
  const d = data();
  d.snapshot.disks = [];
  box.renderHealth(body, d, NOW);
  assert.strictEqual(cls(body, "hl-card")[2].querySelector(".hl-when").textContent, "measuring…");
});

test("renderHealth: the Storage cells and the note with the command in <code>", () => {
  const { box, body } = page();
  box.renderHealth(body, data(), NOW);
  const store = cls(body, "hl-card")[3];
  const grids = cls(store, "hl-grid");
  const cellText = (g) => cls(g, "hl-cell").map((c) => c.children.map((s) => s.textContent));
  assert.deepStrictEqual(cellText(grids[0]), [
    ["Box homes", "5.1 GB"], ["Conversations", "614 MB"], ["Agent accounts", "1.5 GB"], ["Bundle", "311 MB"],
    ["Databases", "220 MB"], ["Backups", "180 MB"], ["Other", "40 MB"], ["Clone copies (3)", "638 MB"],
  ]);
  const note = store.querySelector(".hl-note");
  assert.strictEqual(note.textContent,
    "Sizes are the blocks on disk. To free space, culibox box setup -prune-local removes the unused box images built here; see Docs for the rest.");
  assert.strictEqual(note.querySelector("code").textContent, "culibox box setup -prune-local");
  // The clone count is a grey span after the label (mockup 02).
  const clones = cls(grids[0], "hl-cell")[7];
  assert.strictEqual(clones.children[0].querySelector(".muted").textContent, "(3)");
  assert.strictEqual(note.children.filter((c) => c.tag === "code").length, 1);
});

test("renderHealth: the Linux Docker block and CuliBox's part of it", () => {
  const { box, body } = page();
  box.renderHealth(body, data(), NOW);
  const store = cls(body, "hl-card")[3];
  const subs = cls(store, "hl-subhead");
  assert.deepStrictEqual(subs.map((s) => s.textContent), ["Docker all of Docker on this machine", "CuliBox's part of it"]);
  assert.strictEqual(subs[0].querySelector(".hl-sub").textContent, "all of Docker on this machine");
  const grids = cls(store, "hl-grid");
  assert.strictEqual(grids.length, 3);
  const cellText = (g) => cls(g, "hl-cell").map((c) => c.textContent);
  assert.deepStrictEqual(cellText(grids[1]), ["Images21.7 GB (14.5 GB reclaimable)", "Build cache3.1 GB", "Containers1.2 GB", "Volumes1.1 GB"]);
  assert.strictEqual(cls(grids[1], "hl-cell")[0].querySelector(".muted").textContent, " (14.5 GB reclaimable)");
  assert.strictEqual(cls(grids[2], "hl-cell")[0].children[0].querySelector(".muted").textContent, "(may share layers)");
  assert.deepStrictEqual(cellText(grids[2]), ["CuliBox images (may share layers)8.2 GB", "Box containers900 MB"]);
});

test("renderHealth: Docker scope culibox has its own sub and no 'part of it'; unavailable is shown", () => {
  const { box, body } = page();
  box.renderHealth(body, data({ scope: "culibox", culibox_images: undefined, box_containers: undefined }), NOW);
  let store = cls(body, "hl-card")[3];
  assert.deepStrictEqual(cls(store, "hl-subhead").map((s) => s.textContent), ["Docker the box VM's Docker, all of it CuliBox's"]);
  assert.strictEqual(cls(store, "hl-grid").length, 2);
  box.renderHealth(body, data({ unavailable: "box VM stopped" }), NOW);
  store = cls(body, "hl-card")[3];
  assert.deepStrictEqual(cls(store, "hl-subhead").map((s) => s.textContent), ["Docker unavailable: box VM stopped"]);
  assert.strictEqual(cls(store, "hl-grid").length, 1);
});

test("renderHealth: storage measuring and could-not-be-measured read as given", () => {
  const { box, body } = page();
  const d = data();
  d.snapshot.storage = undefined;
  box.renderHealth(body, d, NOW);
  let store = cls(body, "hl-card")[3];
  assert.strictEqual(store.querySelector(".hl-when").textContent, "measuring…");
  assert.strictEqual(cls(store, "hl-grid").length, 0);
  assert.ok(store.querySelector(".hl-note"), "the note stays");
  d.snapshot.storage = { partial: true, categories: [] };
  box.renderHealth(body, d, NOW);
  store = cls(body, "hl-card")[3];
  assert.strictEqual(store.querySelector(".hl-when").textContent, "could not be measured");
});

test("renderHealth: server text goes in as text, never markup", () => {
  const { box, body } = page();
  const d = data();
  d.paths.data = "<img src=x onerror=alert(1)>";
  d.snapshot.disks[1].unavailable = "<b>x</b>";
  box.renderHealth(body, d, NOW);
  const rows = cls(cls(body, "hl-card")[2], "hl-row");
  assert.strictEqual(rows[0].querySelector(".hl-sub").textContent, "<img src=x onerror=alert(1)>");
  assert.strictEqual(body.querySelector("img"), null);
  assert.strictEqual(body.querySelector("b"), null);
});

test("settingsHeadSpec('health'): title and description, no action", () => {
  const { settingsHeadSpec } = require("../static/settingshead.js");
  assert.deepStrictEqual(settingsHeadSpec("health", {}), {
    title: "Health",
    desc: "What CuliBox and its sessions use on this machine, and the disk space left for its data. Numbers refresh every 5 s while this page is open.",
  });
});

test("loadHealth: fetches at once and every 5 s; healthLeave stops; a hidden tab skips its ticks", async () => {
  const { box, body, timers, tick } = page();
  box.loadHealth();
  assert.deepStrictEqual(box.fetched, ["/api/health"]);
  assert.strictEqual(timers.size, 1);
  assert.strictEqual([...timers.values()][0].ms, 5000);
  await flush();
  assert.strictEqual(cls(body, "hl-card").length, 4, "painted into #health .hl-body");
  tick();
  assert.strictEqual(box.fetched.length, 2);
  box.document.hidden = true;
  tick();
  assert.strictEqual(box.fetched.length, 2, "no fetch while the tab is hidden");
  box.document.hidden = false;
  tick();
  assert.strictEqual(box.fetched.length, 3);
  box.healthLeave();
  assert.strictEqual(timers.size, 0);
  tick();
  assert.strictEqual(box.fetched.length, 3);
});

test("loadHealth: a second call while polling starts no second poll", () => {
  const { box, timers } = page();
  box.loadHealth();
  box.loadHealth();
  assert.strictEqual(timers.size, 1);
  assert.strictEqual(box.fetched.length, 1);
});

test("loadHealth: an answer that lands after healthLeave paints nothing", async () => {
  const { box, body } = page();
  let release;
  box.answer = () => new Promise((r) => { release = () => r(data()); });
  box.loadHealth();
  box.healthLeave();
  release();
  await flush();
  assert.strictEqual(body.children.length, 0);
});

test("loadHealth: a failed first fetch says so instead of a blank page", async () => {
  const { box, body } = page();
  box.answer = () => Promise.reject(new Error("boom"));
  box.loadHealth();
  await flush();
  assert.strictEqual(body.textContent, "unavailable: boom");
  // A later success replaces it.
  box.answer = () => Promise.resolve(data());
  box.healthLeave();
  box.loadHealth();
  await flush();
  assert.strictEqual(cls(body, "hl-card").length, 4);
});

test("wiring: the tab, its panel, the banner slot, the scripts, and the shell's load and leave hooks", () => {
  const html = read("index.html");
  assert.match(html, /data-tab="about"[^\n]*About<\/button>\n\s*<button type="button" class="t" data-tab="health" role="tab" aria-selected="false" aria-controls="health"><svg data-uicon="activity" width="15" height="15" aria-hidden="true"><\/svg>Health<\/button>/);
  assert.match(html, /<div class="dbd pad" id="health" role="tabpanel" hidden>\s*<div class="set-head"><\/div>\s*<div class="hl-body"><\/div>\s*<\/div>/);
  assert.match(html, /<div id="sys-banner-slot" hidden><\/div>\n(\s*<!--[^\n]*-->\n)?\s*<div id="disk-banner-slot" hidden><\/div>/);
  const order = [...html.matchAll(/<script src="\/([a-z-]+\.js)"/g)].map((m) => m[1]);
  const at = (f) => order.indexOf(f);
  assert.ok(at("healthmodel.js") >= 0 && at("healthmodel.js") < at("healthtab.js") && at("healthtab.js") < at("app.js"));
  assert.ok(at("healthmodel.js") < at("diskbanner.js") && at("diskbanner.js") < at("app.js"));
  const shell = read("shell.js");
  assert.match(shell, /if \(name === "health" && typeof loadHealth === "function"\) loadHealth\(\);/);
  assert.match(shell, /if \(name !== "health" && typeof healthLeave === "function"\) healthLeave\(\);/);
  assert.match(shell, /d\.id === "settings-modal" && typeof healthLeave === "function"\) healthLeave\(\)/);
  assert.match(read("app.js"), /\nif \(typeof diskBannerStart === "function"\) diskBannerStart\(\);/);
});
