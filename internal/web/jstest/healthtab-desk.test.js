"use strict";
// healthtab.js on the desktop (UI simplify, slice E, U12): a problem block on top only when there is a problem, then the rows
// Memory, CPU, CuliBox, Disks, Storage, then a closed Details fold; a repaint keeps the fold, the focus and the scroll.
// The phone (drawerDesktop() false) keeps the four cards, which healthtab.test.js pins.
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
const DOC = "docs/INSTALL.md#free-disk-space";

function page(desktop = true) {
  const doc = { activeElement: null, hidden: false };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const panel = doc.createElement("div");
  const body = doc.createElement("div"); body.className = "hl-body";
  panel.append(body);
  const box = { document: doc, console, Date, Math, JSON, Promise, selected: [] };
  box.drawerDesktop = () => desktop;
  box.selectSettingsTab = (n) => box.selected.push(n);
  box.uiIcon = (name) => { const s = doc.createElement("svg"); s.setAttribute("data-icon", name); return s; };
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["docslinks.js", "healthmodel.js", "healthtab.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  return { box, doc, panel, body };
}

const disk = (roles, free, total, level) => ({ roles, free_bytes: free, total_bytes: total, level, at: ago(12) });
function data() {
  return {
    snapshot: {
      schema: 1, at: ago(3),
      server: { at: ago(3), rss: 210 * MiB, cpu_percent: 3, goroutines: 412, fds: 61, uptime_sec: 3 * 86400 + 600, version: "v0.51.2" },
      children: { at: ago(3), by_kind: { abduco: 14, docker: 2, git: 0, other: 1 }, sessions: 14,
        all: { rss: 4.1 * GiB, cpu_percent: 38, procs: 40 } },
      host: { at: ago(3), mem_total: 11.7 * GiB, mem_available: 1.9 * GiB, cpu_percent: 41, load: [2.3, 1.9, 1.6], cores: 6, method: "proc" },
      disks: [disk(["data", "docker"], 50 * GiB, 96 * GiB, "ok"), disk(["clones"], 212 * GiB, 458 * GiB, "ok")],
      storage: {
        at: ago(40), took_ms: 2100, partial: false, measuring: false,
        categories: [{ key: "boxstate.homes", bytes: 5.1 * GiB }, { key: "other", bytes: 40 * MiB }],
        docker: { at: ago(40), scope: "machine", images: { bytes: 21.7e9, reclaimable: 14.5e9 }, containers: { bytes: 1.2e9 },
          volumes: { bytes: 1.1e9 }, build_cache: { bytes: 3.1e9 }, culibox_images: 8.2e9 },
      },
    },
    paths: { data: "~/.local/share/culibox", docker: "/var/lib/docker", clones: "/srv/work" },
  };
}

const all = (root, c) => root.querySelectorAll("." + c);
const one = (root, c) => root.querySelector("." + c);
const rows = (root) => one(root, "hl-list").querySelectorAll(".hl-row");
const labels = (rs) => rs.map((r) => r.querySelector(".hl-k").own || r.querySelector(".hl-k").textContent);
const row = (root, name) => rows(root).find((r) => r.querySelector(".hl-k").own === name);
const details = (root) => root.querySelector("details.hl-details");
const problems = (root) => all(root, "hl-prob");
const paint = (d, p = page()) => { p.box.renderHealth(p.body, d, NOW); return p; };

test("desktop: no problem, no block; the rows are Memory, CPU, CuliBox, Disks, Storage; then a closed Details fold", () => {
  const { body } = paint(data());
  assert.strictEqual(one(body, "hl-problems"), null);
  assert.deepStrictEqual(labels(rows(body)), ["Memory", "CPU", "CuliBox", "Disks", "Storage"]);
  const d = details(body);
  assert.ok(d && !d.open, "closed");
  assert.strictEqual(body.children[body.children.length - 1], d, "last");
  assert.strictEqual(d.children[0].tag, "summary");
  assert.strictEqual(d.children[0].children[0].getAttribute("data-icon"), "chevron-right", "the arrow is before the title");
  assert.strictEqual(d.children[0].textContent, "Details server, load, child processes");
});

test("desktop: Memory and CPU with their meters and ages; CuliBox with everything it runs", () => {
  const { body } = paint(data());
  assert.strictEqual(row(body, "Memory").querySelector(".hl-v").textContent, "9.8 of 11.7 GB used");
  assert.strictEqual(row(body, "Memory").querySelector(".hl-k .hl-sub").textContent, "checked 3 s ago");
  assert.strictEqual(row(body, "Memory").querySelector(".meter").getAttribute("aria-label"), "84 % of memory used");
  assert.strictEqual(row(body, "CPU").querySelector(".hl-v").textContent, "41 % of 6 cores");
  assert.strictEqual(row(body, "CPU").querySelector(".meter").getAttribute("aria-label"), "41 % of CPU used");
  const cb = row(body, "CuliBox");
  assert.strictEqual(cb.querySelector(".hl-v").own, "4.1 GB · 38 % CPU · 14 sessions");
  assert.match(cb.querySelector(".hl-v").textContent, /With everything it runs, including the agents of host sessions\./);
  assert.match(cb.querySelector(".hl-v").textContent, /Boxed sessions are counted per box, on their session\./);
  assert.strictEqual(cb.querySelector(".hl-k .hl-sub").textContent, "checked 3 s ago");
});

test("desktop: each disk in the Disks row has its name, path and size; a same-disk one says so", () => {
  const { body } = paint(data());
  const items = all(row(body, "Disks"), "hl-disk");
  assert.strictEqual(items.length, 3);
  assert.strictEqual(items[0].querySelector(".hl-disk-name").textContent, "Data folder");
  assert.strictEqual(items[0].querySelector(".mono").getAttribute("title"), "~/.local/share/culibox");
  assert.strictEqual(items[0].querySelector(".hl-line").textContent, "50 GB free of 96 GB");
  assert.strictEqual(items[1].querySelector(".hl-disk-name").textContent, "Docker");
  assert.match(items[1].textContent, /same disk as the data folder/);
  assert.strictEqual(items[1].querySelector(".meter"), null);
  assert.strictEqual(items[2].querySelector(".mono").textContent, "/srv/work");
  assert.strictEqual(row(body, "Disks").querySelector(".hl-k .hl-sub").textContent, "checked 12 s ago");
});

test("desktop: Storage keeps every size, the Docker block, its age, the prune note and the link to free space", () => {
  const { body } = paint(data());
  const s = row(body, "Storage");
  assert.strictEqual(s.querySelector(".hl-k .hl-sub").textContent, "measured 40 s ago (took 2.1 s)");
  assert.match(s.textContent, /Box homes5\.1 GB/);
  assert.match(s.textContent, /all of Docker on this machine/);
  assert.match(s.textContent, /CuliBox images \(may share layers\)8\.2 GB/);
  assert.match(s.textContent, /culibox box setup -prune-local/);
  const a = s.querySelector("a.docs-link");
  assert.strictEqual(a.textContent, "How to free space");
  assert.strictEqual(a.getAttribute("data-docs-path"), DOC);
  assert.ok(a.href.endsWith(DOC), a.href);
});

test("desktop: Details holds the server line, child processes, load and the notes", () => {
  const { body } = paint(data());
  const d = details(body);
  const rs = d.querySelectorAll(".hl-row");
  assert.deepStrictEqual(rs.map((r) => r.querySelector(".hl-k").textContent), ["CuliBox server", "Children now", "Load"]);
  assert.strictEqual(rs[0].querySelector(".hl-v").textContent, "210 MB · 3 % CPU · 412 goroutines · 61 open files · up 3 d · v0.51.2");
  assert.strictEqual(rs[1].querySelector(".hl-v").textContent, "abduco 14 · docker 2 · git 0 · other 1");
  assert.strictEqual(rs[2].querySelector(".hl-v").textContent, "2.3 · 1.9 · 1.6 1, 5 and 15 min");
  assert.match(d.textContent, /Memory is each process's resident memory, added up/);
  assert.match(d.textContent, /Low means under 10 % free/);
});

test("desktop: problems come first, worst first, by the server's level, each with its next step", () => {
  const x = data();
  x.snapshot.disks = [
    disk(["data"], 40 * GiB, 96 * GiB, "low"), // the server's level, whatever the share looks like
    { roles: ["docker"], level: "", free_bytes: 0, total_bytes: 0, at: ago(12), unavailable: "could not read free space" },
    disk(["clones"], 0.9 * GiB, 458 * GiB, "critical"),
  ];
  const p = paint(x);
  assert.strictEqual(p.body.children[0].className, "hl-problems");
  const ps = problems(p.body);
  assert.deepStrictEqual(ps.map((n) => n.querySelector(".hl-prob-title").textContent), [
    "Disk almost out of space: 922 MB free of 458 GB",
    "Docker: free space not readable",
    "Disk almost full: 40 GB free of 96 GB",
  ]);
  assert.ok(ps[0].classList.contains("is-critical"));
  assert.ok(ps[0].querySelector(".meter.is-crit"));
  assert.match(ps[0].textContent, /Clone copies · \/srv\/work/);
  assert.match(ps[2].textContent, /A full disk stops the store, the audit log and running sessions\./);
  assert.strictEqual(ps[2].querySelector("a.docs-link").textContent, "How to free space");
  assert.strictEqual(ps[2].querySelector("a.docs-link").getAttribute("data-docs-path"), DOC);
  assert.match(ps[1].textContent, /unavailable: could not read free space/);
  assert.match(ps[1].textContent, /Check that the folder exists and that CuliBox can read it\./);
  assert.strictEqual(ps[1].querySelector("a"), null, "freeing space would not help");
});

test("desktop: an ok level is never a problem, however full the disk looks", () => {
  const x = data();
  x.snapshot.disks = [disk(["data"], 0.5 * GiB, 96 * GiB, "ok")];
  assert.strictEqual(one(paint(x).body, "hl-problems"), null);
});

// The server's words for a box VM that is simply off (macOS), read from the Go source so the page's copy cannot drift.
const goStorage = require("node:fs").readFileSync(require("node:path").join(__dirname, "../../health/storage.go"), "utf8");
const goReason = (name) => goStorage.match(new RegExp(name + '\\s*=\\s*"([^"]+)"'))[1];

test("desktop: a stopped box VM, or one whose state is unknown, is no problem; the Box VM row says it", () => {
  for (const name of ["unavailVMStopped", "unavailVMUnknown"]) {
    const x = data();
    const why = goReason(name);
    x.snapshot.vm = { at: ago(3), mem_configured: 8 * GiB, mem_used: 0, unavailable: why };
    const { body } = paint(x);
    assert.strictEqual(one(body, "hl-problems"), null, why);
    assert.ok(row(body, "Box VM").textContent.includes("unavailable on macOS: " + why), why);
  }
});

test("desktop: an unreadable box VM, or its disk, is a problem that opens VM folders", () => {
  for (const why of ["box VM did not answer", "box VM memory not readable", "box VM answer incomplete"]) {
    const x = data();
    x.snapshot.vm = { at: ago(3), mem_configured: 8 * GiB, mem_used: 0, unavailable: why };
    const p = paint(x);
    assert.strictEqual(problems(p.body)[0].querySelector(".hl-prob-title").textContent, "Box VM not readable");
    assert.ok(problems(p.body)[0].textContent.includes("unavailable on macOS: " + why));
    const b = problems(p.body)[0].querySelector("button");
    assert.strictEqual(b.textContent, "Open VM folders");
    b.click();
    assert.deepStrictEqual(p.box.selected, ["vmfolders"]);
    assert.deepStrictEqual(labels(rows(p.body)), ["Memory", "CPU", "CuliBox", "Box VM", "Disks", "Storage"]);
  }
  const x = data();
  x.snapshot.vm = { at: ago(3), mem_configured: 8 * GiB, mem_used: 3 * GiB, disk_unavailable: "box VM disk not readable" };
  const p = paint(x);
  assert.strictEqual(problems(p.body)[0].querySelector(".hl-prob-title").textContent, "Disk inside the box VM not readable");
});

// two disks with one role (clone copies on two extra disks): the settings hold one path, so neither block may claim it
test("desktop: two disks of one role name no path", () => {
  const x = data();
  x.snapshot.disks = [disk(["clones"], 0.9 * GiB, 458 * GiB, "critical"), disk(["clones"], 40 * GiB, 96 * GiB, "low")];
  const ps = problems(paint(x).body);
  assert.strictEqual(ps.length, 2);
  for (const n of ps) {
    assert.match(n.textContent, /Clone copies/);
    assert.doesNotMatch(n.textContent, /\/srv\/work/);
  }
});

test("desktop: measuring, and storage that could not be measured, are said, not left blank", () => {
  const x = data();
  x.snapshot = { disks: [] };
  const { body } = paint(x);
  for (const n of ["Memory", "CPU", "CuliBox", "Disks", "Storage"]) {
    assert.strictEqual(row(body, n).querySelector(".hl-v").own || row(body, n).querySelector(".hl-v").textContent.slice(0, 10), "measuring…", n);
  }
  assert.strictEqual(one(body, "hl-problems"), null);
  const y = data();
  y.snapshot.storage = { partial: true, categories: [] };
  assert.strictEqual(row(paint(y).body, "Storage").querySelector(".hl-v").own, "could not be measured");
  const z = data();
  z.snapshot.storage.partial = true;
  assert.strictEqual(row(paint(z).body, "Storage").querySelector(".hl-k .hl-sub").textContent, "stopped after 30 s: at least these sizes");
});

test("desktop: a number Details could not read is said in the fold's title", () => {
  for (const spoil of [
    (x) => { x.snapshot.children = { unavailable: "process table not available" }; },
    (x) => { x.snapshot.server.unavailable = "open files not counted"; x.snapshot.server.fds = undefined; },
    (x) => { x.snapshot.host.load = undefined; x.snapshot.host.unavailable = "load not readable"; },
  ]) {
    const x = data();
    spoil(x);
    assert.match(details(paint(x).body).children[0].textContent, /some numbers could not be read$/);
  }
});

test("desktop: the Library row follows CuliBox when the answer has one", () => {
  const p = page();
  p.box.libuHealthRow = () => ({ k: "Library", v: "2 updates available", link: "Open Library" });
  paint(Object.assign(data(), { library: { on: true } }), p);
  assert.deepStrictEqual(labels(rows(p.body)), ["Memory", "CPU", "CuliBox", "Library", "Disks", "Storage"]);
  row(p.body, "Library").querySelector("button").click();
  assert.deepStrictEqual(p.box.selected, ["library"]);
});

test("desktop: server text goes in as text, never markup", () => {
  const x = data();
  x.paths.data = "<img src=x onerror=alert(1)>";
  x.snapshot.disks[0] = { roles: ["data"], unavailable: "<b>x</b>", at: ago(12) };
  const { body } = paint(x);
  assert.strictEqual(body.querySelector("img"), null);
  assert.strictEqual(body.querySelector("b"), null);
  assert.match(one(body, "hl-problems").textContent, /<b>x<\/b>/);
});

test("desktop: a repaint keeps the open fold, the keyboard focus and the scroll", () => {
  const x = data();
  x.snapshot.disks[0].level = "low";
  const p = paint(x);
  const replace = p.body.replaceChildren.bind(p.body);
  p.body.replaceChildren = (...cs) => { replace(...cs); p.panel.scrollTop = 0; }; // a browser may clamp the scroll
  details(p.body).open = true;
  for (const find of [
    () => details(p.body).children[0],
    () => one(p.body, "hl-problems").querySelector("a.docs-link"),
    () => row(p.body, "Storage").querySelector("a.docs-link"),
  ]) {
    const before = find();
    before.focus();
    p.panel.scrollTop = 120;
    p.box.renderHealth(p.body, x, NOW + 5000);
    assert.notStrictEqual(find(), before, "repainted");
    assert.strictEqual(p.doc.activeElement, find());
    assert.strictEqual(find().focusOpts.preventScroll, true);
    assert.strictEqual(details(p.body).open, true);
    assert.strictEqual(p.panel.scrollTop, 120);
  }
});

test("desktop: a repaint does not take the focus from elsewhere", () => {
  const p = paint(data());
  const other = p.doc.createElement("button");
  other.focus();
  p.box.renderHealth(p.body, data(), NOW);
  assert.strictEqual(p.doc.activeElement, other);
});

test("phone: the four cards as before", () => {
  const { body } = paint(data(), page(false));
  assert.deepStrictEqual(all(body, "hl-title").map((n) => n.textContent), ["CuliBox", "Host", "Disks", "Storage"]);
  assert.strictEqual(body.querySelector("details"), null);
  assert.strictEqual(body.querySelector("a"), null);
});

test("the docs section the page links to exists, and names only real commands", () => {
  const doc = fs.readFileSync(path.join(__dirname, "..", "..", "..", "docs", "INSTALL.md"), "utf8");
  const m = /\n## Free disk space\n([\s\S]*?)\n## /.exec(doc);
  assert.ok(m, "## Free disk space");
  assert.match(m[1], /culibox box setup -prune-local/);
});

test("desktop.css styles the problem block amber, inside the media block", () => {
  const css = read("desktop.css").replace(/\/\*[\s\S]*?\*\//g, "");
  assert.match(css, /#health \.hl-prob \{[^}]*background: var\(--amber-tint\)/);
  assert.match(css, /#health \.hl-prob\.is-critical \.hl-prob-title \{[^}]*color: var\(--red\)/);
});
