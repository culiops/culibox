"use strict";
// healthmodel.js: the Health view's pure model (#256): byte/time formats, the
// Disks rows, the Storage cells and the low-disk banner copy.
const test = require("node:test");
const assert = require("node:assert");
const {
  hlBytes, hlBytesDec, hlAgo, hlTook, diskRowsModel, storageModel, diskBannerModel, culiboxModel, hlUptime,
  hostModel, vmLine, resLineModel, capLine, oomLine,
} = require("../static/healthmodel.js");

const GiB = 2 ** 30;
const FSI = "\u2068"; // first-strong isolate: a process name is untrusted text, isolated from what is around it
const PDI = "\u2069";
const MiB = 2 ** 20;
const NOW = Date.parse("2026-12-01T10:00:00Z");
const ago = (s) => new Date(NOW - s * 1000).toISOString();

test("hlBytes: binary units, GB one decimal under 100, integer from 100, no trailing .0", () => {
  assert.strictEqual(hlBytes(210 * MiB), "210 MB");
  assert.strictEqual(hlBytes(4.1 * GiB), "4.1 GB");
  assert.strictEqual(hlBytes(96 * GiB), "96 GB");
  assert.strictEqual(hlBytes(458 * GiB), "458 GB");
  assert.strictEqual(hlBytes(8.4 * GiB), "8.4 GB");
  assert.strictEqual(hlBytes(0.9 * GiB), "922 MB");
  assert.strictEqual(hlBytes(300 * 1024), "300 KB");
  assert.strictEqual(hlBytes(512), "512 B");
  assert.strictEqual(hlBytes(0), "0 B");
  assert.strictEqual(hlBytes(99.97 * GiB), "100 GB");
});

test("hlBytesDec: decimal units as docker system df prints them", () => {
  assert.strictEqual(hlBytesDec(21.7e9), "21.7 GB");
  assert.strictEqual(hlBytesDec(14.5e9), "14.5 GB");
  assert.strictEqual(hlBytesDec(311e6), "311 MB");
  assert.strictEqual(hlBytesDec(3e9), "3 GB");
  assert.strictEqual(hlBytesDec(120e9), "120 GB");
  assert.strictEqual(hlBytesDec(5000), "5 KB");
  assert.strictEqual(hlBytesDec(0), "0 B");
});

test("hlBytes and hlBytesDec: a missing value is unknown, a real 0 stays 0 B", () => {
  for (const f of [hlBytes, hlBytesDec]) {
    assert.strictEqual(f(0), "0 B");
    assert.strictEqual(f(undefined), "unknown");
    assert.strictEqual(f(null), "unknown");
    assert.strictEqual(f(NaN), "unknown");
    assert.strictEqual(f("x"), "unknown");
  }
  const d = storageModel(storage({ docker: { scope: "machine" } }), NOW).docker;
  assert.strictEqual(d.cells[0].value, "unknown");
});

test("hlAgo and hlTook", () => {
  assert.strictEqual(hlAgo(ago(3), NOW), "3 s ago");
  assert.strictEqual(hlAgo(ago(40), NOW), "40 s ago");
  assert.strictEqual(hlAgo(ago(125), NOW), "2 min ago");
  assert.strictEqual(hlAgo(ago(-5), NOW), "0 s ago");
  assert.strictEqual(hlAgo("not a time", NOW), "unknown");
  assert.strictEqual(hlTook(2100), "2.1 s");
  assert.strictEqual(hlTook(340), "340 ms");
});

const disk = (roles, free, total, level, extra) =>
  Object.assign({ roles, free_bytes: free, total_bytes: total, level: level || "ok", at: ago(12) }, extra);

test("diskRowsModel: labels, paths, lines, meter pct, same-disk row", () => {
  const report = { disks: [
    disk(["data", "docker"], 8.4 * GiB, 96 * GiB, "low"),
    disk(["clones"], 212 * GiB, 458 * GiB),
  ] };
  const paths = { data: "~/.local/share/culibox", docker: "/var/lib/docker", clones: "/srv/work" };
  const rows = diskRowsModel(report, paths);
  assert.deepStrictEqual(rows, [
    { label: "Data folder", path: "~/.local/share/culibox", line: "8.4 GB free of 96 GB", level: "low", pct: 91, sub: "" },
    { label: "Docker", path: "/var/lib/docker", line: "", level: "", pct: null, sub: "same disk as the data folder" },
    { label: "Clone copies", path: "/srv/work", line: "212 GB free of 458 GB", level: "ok", pct: 54, sub: "" },
  ]);
});

test("diskRowsModel: unavailable shows its reason and no meter", () => {
  const rows = diskRowsModel({ disks: [
    disk(["data"], 0, 0, "", { unavailable: "could not read free space" }),
    disk(["vm-disk"], 0, 0, "", { unavailable: "box VM stopped" }),
  ] }, { data: "~/d" });
  assert.strictEqual(rows[0].line, "unavailable: could not read free space");
  assert.strictEqual(rows[0].pct, null);
  assert.strictEqual(rows[0].level, "unavailable");
  assert.strictEqual(rows[0].path, "~/d");
  assert.strictEqual(rows[1].label, "Box VM disk");
  assert.strictEqual(rows[1].line, "unavailable: box VM stopped");
  assert.strictEqual(rows[1].path, "");
});

test("diskRowsModel: null or missing pieces read as empty", () => {
  assert.deepStrictEqual(diskRowsModel(null, null), []);
  assert.deepStrictEqual(diskRowsModel({ disks: null }, {}), []);
  const rows = diskRowsModel({ disks: [{ roles: null, total_bytes: GiB, free_bytes: GiB, level: "ok" }] }, undefined);
  assert.deepStrictEqual(rows, []);
});

const cat = (key, bytes, extra) => Object.assign({ key, bytes }, extra);
const storage = (over) => Object.assign({
  at: ago(40), took_ms: 2100, partial: false, measuring: false,
  categories: [
    cat("boxstate.homes", 5.1 * GiB), cat("boxstate.conversations", 0), cat("accounts", 1.5 * GiB),
    cat("bundle", 311 * MiB), cat("other", 0), cat("clones", 638 * MiB, { count: 3 }),
  ],
  docker: null,
}, over);

test("storageModel: cells, hidden zero categories, when", () => {
  const m = storageModel(storage(), NOW);
  assert.strictEqual(m.when, "measured 40 s ago (took 2.1 s)");
  assert.deepStrictEqual(m.cells.map((c) => c.label), ["Box homes", "Agent accounts", "Bundle", "Other", "Clone copies"]);
  // The count is a muted part of the label (mockup 02 draws "(3)" grey), not label text.
  assert.deepStrictEqual(m.cells.map((c) => c.note), ["", "", "", "", "(3)"]);
  assert.strictEqual(m.cells[0].value, "5.1 GB");
  assert.strictEqual(m.cells[3].value, "0 B");
  assert.strictEqual(m.cells[4].value, "638 MB");
  assert.strictEqual(m.docker, null);
  assert.strictEqual(m.note, "Sizes are the blocks on disk. To free space, culibox box setup -prune-local removes the unused box images built here; see Docs for the rest.");
});

test("storageModel: unreadable and mounts are muted suffixes; a zero with unreadable stays visible", () => {
  const m = storageModel(storage({ categories: [
    cat("logs", 10 * MiB, { unreadable: 2 }), cat("vm", 0, { unreadable: 1 }),
    cat("databases", 5 * MiB, { mounts: 3 }), cat("backups", 1 * MiB, { unreadable: 1, mounts: 1 }),
  ] }), NOW);
  assert.deepStrictEqual(m.cells.map((c) => [c.label, c.muted]), [
    ["Logs", " (2 unreadable)"],
    ["Box VM disk", " (1 unreadable)"],
    ["Databases", " (3 mounts not measured)"],
    ["Backups", " (1 unreadable) (1 mount not measured)"],
  ]);
  assert.strictEqual(storageModel(storage(), NOW).cells[0].muted, "");
});

test("storageModel: partial with no sizes means the measure failed", () => {
  assert.strictEqual(storageModel(storage({ partial: true, categories: [] }), NOW).when, "could not be measured");
  assert.strictEqual(storageModel(storage({ partial: true, categories: null }), NOW).when, "could not be measured");
  assert.strictEqual(storageModel({ partial: true }, NOW).when, "could not be measured");
});

test("storageModel: an unreadable data folder says so, not 'stopped after 30 s'", () => {
  const zero = ["logs", "databases", "other"].map((k) => cat(k, 0, k === "other" ? { unreadable: 1 } : undefined));
  zero.push(cat("clones", 0, { count: 0 }));
  assert.strictEqual(storageModel(storage({ partial: true, categories: zero }), NOW).when, "could not read the data folder");
  // a walk that timed out after reading real sizes keeps the 30 s wording, even with an unreadable entry
  const some = [cat("logs", 3 * GiB), cat("other", 0, { unreadable: 1 })];
  assert.strictEqual(storageModel(storage({ partial: true, categories: some }), NOW).when, "stopped after 30 s: at least these sizes");
  // all zero but nothing unreadable: still the timeout wording
  assert.strictEqual(storageModel(storage({ partial: true, categories: [cat("other", 0)] }), NOW).when, "stopped after 30 s: at least these sizes");
  // not partial: the unreadable entry shows as a suffix, the when line is the normal one
  assert.strictEqual(storageModel(storage({ categories: zero }), NOW).when, "measured 40 s ago (took 2.1 s)");
});

test("storageModel: partial and measuring", () => {
  assert.strictEqual(storageModel(storage({ partial: true }), NOW).when, "stopped after 30 s: at least these sizes");
  const m = storageModel({ measuring: true, categories: null }, NOW);
  assert.strictEqual(m.when, "measuring…");
  assert.deepStrictEqual(m.cells, []);
  assert.strictEqual(storageModel(null, NOW).when, "measuring…");
});

const dock = (over) => Object.assign({
  at: ago(40), took_ms: 1200, scope: "machine",
  images: { bytes: 21.7e9, reclaimable: 14.5e9 }, containers: { bytes: 1.2e9, reclaimable: 0 },
  volumes: { bytes: 1.1e9, reclaimable: 0 }, build_cache: { bytes: 3.1e9, reclaimable: 0 },
  culibox_images: 8.2e9, box_containers: 0.9e9,
}, over);

test("storageModel: docker block uses decimal units and CuliBox's own part", () => {
  const d = storageModel(storage({ docker: dock() }), NOW).docker;
  assert.strictEqual(d.heading, "Docker");
  assert.strictEqual(d.sub, "all of Docker on this machine");
  assert.deepStrictEqual(d.cells, [
    { label: "Images", value: "21.7 GB", muted: " (14.5 GB reclaimable)", note: "" },
    { label: "Build cache", value: "3.1 GB", muted: "", note: "" },
    { label: "Containers", value: "1.2 GB", muted: "", note: "" },
    { label: "Volumes", value: "1.1 GB", muted: "", note: "" },
  ]);
  assert.deepStrictEqual(d.own, [
    { label: "CuliBox images", note: "(may share layers)", value: "8.2 GB", muted: "" },
    { label: "Box containers", value: "900 MB", muted: "", note: "" },
  ]);
});

test("storageModel: docker scope culibox has no own part; unavailable is shown", () => {
  const d = storageModel(storage({ docker: dock({ scope: "culibox", culibox_images: undefined, box_containers: undefined }) }), NOW).docker;
  assert.strictEqual(d.sub, "the box VM's Docker, all of it CuliBox's");
  assert.deepStrictEqual(d.own, []);
  const u = storageModel(storage({ docker: { scope: "machine", unavailable: "box VM stopped" } }), NOW).docker;
  assert.strictEqual(u.heading, "Docker");
  assert.strictEqual(u.sub, "unavailable: box VM stopped");
  assert.deepStrictEqual(u.cells, []);
  assert.deepStrictEqual(u.own, []);
});

const bannerReport = (d) => ({ schema: 1, disks: [], banner: d });

test("diskBannerModel: low and critical copy", () => {
  const low = diskBannerModel(bannerReport(disk(["data"], 8.4 * GiB, 96 * GiB, "low")), false);
  assert.deepStrictEqual(low, {
    level: "low", title: "Low disk space", dismissable: true,
    body: "Disk with CuliBox's data is almost full: 8.4 GB free of 96 GB. A full disk stops the store, the audit log and running sessions.",
  });
  const crit = diskBannerModel(bannerReport(disk(["data"], 0.9 * GiB, 96 * GiB, "critical")), true);
  assert.deepStrictEqual(crit, {
    level: "critical", title: "Disk almost out of space", dismissable: false,
    body: "Disk with CuliBox's data has 0.9 GB free of 96 GB. A full disk stops the store, the audit log and running sessions.",
  });
});

test("diskBannerModel: vm-disk wording", () => {
  const low = diskBannerModel(bannerReport(disk(["vm-disk"], 3 * GiB, 60 * GiB, "low")), false);
  assert.strictEqual(low.body, "Disk inside the box VM is almost full: 3 GB free of 60 GB. A full disk stops the store, the audit log and running sessions.");
  const crit = diskBannerModel(bannerReport(disk(["vm-disk"], 0.5 * GiB, 60 * GiB, "critical")), false);
  assert.strictEqual(crit.body, "Disk inside the box VM has 0.5 GB free of 60 GB. A full disk stops the store, the audit log and running sessions.");
});

test("diskBannerModel: nothing to show", () => {
  assert.strictEqual(diskBannerModel(bannerReport(null), false), null);
  assert.strictEqual(diskBannerModel(null, false), null);
  assert.strictEqual(diskBannerModel({}, false), null);
  assert.strictEqual(diskBannerModel(bannerReport(disk(["data"], 50 * GiB, 96 * GiB, "ok")), false), null);
  assert.strictEqual(diskBannerModel(bannerReport(disk(["data"], 0, 0, "low", { unavailable: "could not read free space" })), false), null);
  assert.strictEqual(diskBannerModel(bannerReport(disk(["data"], 8 * GiB, 96 * GiB, "low")), true), null);
});

// ---------------------------------------------------------------- CuliBox card

const srv = (over) => Object.assign({
  at: ago(3), rss: 210 * MiB, cpu_percent: 3, goroutines: 412, fds: 61, uptime_sec: 3 * 86400 + 600, version: "v0.51.2",
}, over);
const kids = (over) => Object.assign({
  at: ago(3), by_kind: { abduco: 14, docker: 2, git: 0, other: 1 }, sessions: 14, method: "process-tree",
  all: { rss: 4.1 * GiB, cpu_percent: 38, procs: 40 },
}, over);
const cb = (s, c, over) => Object.assign({ schema: 1, at: ago(3), server: s, children: c }, over);

test("hlUptime: days, hours, minutes", () => {
  assert.strictEqual(hlUptime(3 * 86400 + 5), "up 3 d");
  assert.strictEqual(hlUptime(5 * 3600 + 59), "up 5 h");
  assert.strictEqual(hlUptime(12 * 60 + 3), "up 12 min");
  assert.strictEqual(hlUptime(20), "up 0 min");
});

test("culiboxModel: the three rows, the age and the note, strings verbatim", () => {
  const m = culiboxModel(cb(srv(), kids()), NOW);
  assert.strictEqual(m.when, "checked 3 s ago");
  assert.deepStrictEqual(m.rows, [
    { k: "CuliBox server", sub: "", v: "210 MB · 3 % CPU · 412 goroutines · 61 open files · up 3 d · v0.51.2", vsub: "" },
    { k: "CuliBox + everything it runs", sub: "includes the agents of host sessions",
      v: "4.1 GB · 38 % CPU · 14 sessions", vsub: "Boxed sessions are counted per box, on their session." },
    { k: "Children now", sub: "", v: "abduco 14 · docker 2 · git 0 · other 1", vsub: "" },
  ]);
  assert.strictEqual(m.note, "Memory is each process's resident memory, added up: memory two processes share is counted for each. CPU is a share of the whole host (100 % = every core busy).");
});

test("culiboxModel: kinds in a fixed order, colima only above 0, a missing kind is 0", () => {
  const order = (by) => culiboxModel(cb(srv(), kids({ by_kind: by })), NOW).rows[2].v;
  assert.strictEqual(order({ other: 1, git: 2, docker: 3, abduco: 4 }), "abduco 4 · docker 3 · git 2 · other 1");
  assert.strictEqual(order({ abduco: 1, colima: 2 }), "abduco 1 · docker 0 · git 0 · colima 2 · other 0");
  assert.strictEqual(order({ abduco: 1, colima: 0 }), "abduco 1 · docker 0 · git 0 · other 0");
});

test("culiboxModel: one session is singular", () => {
  assert.match(culiboxModel(cb(srv(), kids({ sessions: 1 })), NOW).rows[1].v, /1 session$/);
});

test("culiboxModel: measuring, or no server yet, reads measuring… and shows no rows", () => {
  for (const s of [{ schema: 1, measuring: true }, { schema: 1 }, null, undefined]) {
    const m = culiboxModel(s, NOW);
    assert.strictEqual(m.when, "measuring…");
    assert.deepStrictEqual(m.rows, []);
  }
});

test("culiboxModel: CPU absent reads CPU measuring, never 0 %", () => {
  const m = culiboxModel(cb(srv({ cpu_percent: undefined }), kids({ all: { rss: 4.1 * GiB, procs: 3 } })), NOW);
  assert.match(m.rows[0].v, /^210 MB · CPU measuring · 412 goroutines/);
  assert.match(m.rows[1].v, /^4\.1 GB · CPU measuring · 14 sessions$/);
  assert.ok(!/ 0 % CPU/.test(m.rows[0].v + m.rows[1].v));
});

test("culiboxModel: a real 0 % CPU is shown as 0 %", () => {
  assert.match(culiboxModel(cb(srv({ cpu_percent: 0 }), kids()), NOW).rows[0].v, /· 0 % CPU ·/);
});

test("culiboxModel: absent rss and fds say not measured, never 0 B or 0 open files", () => {
  const m = culiboxModel(cb(srv({ rss: undefined, fds: undefined, unavailable: "open files not counted; memory not measured; cannot read /proc" }), kids()), NOW);
  assert.strictEqual(m.rows[0].v, "memory not measured · 3 % CPU · 412 goroutines · open files not counted · up 3 d · v0.51.2");
  assert.strictEqual(m.rows[0].vsub, "unavailable: cannot read /proc");
  assert.ok(!/0 B|0 open/.test(m.rows[0].v));
});

test("culiboxModel: a real 0 open files is shown", () => {
  assert.match(culiboxModel(cb(srv({ fds: 0 }), kids()), NOW).rows[0].v, /· 0 open files ·/);
});

test("culiboxModel: CPU not measured only when the server says so; an fds-only failure stays CPU measuring", () => {
  const fdsOnly = culiboxModel(cb(srv({ cpu_percent: undefined, fds: undefined, unavailable: "open files not counted" }), kids()), NOW).rows[0];
  assert.match(fdsOnly.v, /^210 MB · CPU measuring · 412 goroutines · open files not counted · /);
  assert.strictEqual(fdsOnly.vsub, "");
  const said = culiboxModel(cb(srv({ cpu_percent: undefined, unavailable: "CPU not measured" }), kids()), NOW).rows[0];
  assert.match(said.v, /^210 MB · CPU not measured · /);
  assert.strictEqual(said.vsub, "");
});

test("culiboxModel: a reason the value line already states is not repeated; others are kept", () => {
  const m = culiboxModel(cb(srv({ rss: undefined, cpu_percent: undefined, fds: undefined,
    unavailable: "open files not counted; memory not measured; CPU not measured" }), kids()), NOW).rows[0];
  assert.strictEqual(m.v, "memory not measured · CPU not measured · 412 goroutines · open files not counted · up 3 d · v0.51.2");
  assert.strictEqual(m.vsub, "");
  const t = culiboxModel(cb(srv({ rss: undefined, unavailable: "memory not measured; server not in the process table" }), kids()), NOW).rows[0];
  assert.strictEqual(t.vsub, "unavailable: server not in the process table");
});

test("culiboxModel: measuring with a server and children shows the rows (storage is still being walked)", () => {
  const m = culiboxModel(cb(srv(), kids(), { measuring: true }), NOW);
  assert.strictEqual(m.when, "checked 3 s ago");
  assert.strictEqual(m.rows.length, 3);
  assert.strictEqual(m.rows[0].v.slice(0, 6), "210 MB");
});

test("culiboxModel: children unavailable shows the reason in place of the counts", () => {
  const m = culiboxModel(cb(srv(), kids({ unavailable: "process table not available", sessions: 0, by_kind: {}, all: { rss: 0, procs: 0 } })), NOW);
  assert.strictEqual(m.rows[1].v, "unavailable: process table not available");
  assert.strictEqual(m.rows[1].vsub, "");
  assert.strictEqual(m.rows[2].v, "unavailable: process table not available");
  assert.ok(!/0 B|0 sessions|abduco 0/.test(JSON.stringify(m.rows.slice(1))));
});

test("culiboxModel: children missing while the server is there reads measuring, not 0", () => {
  const m = culiboxModel(cb(srv(), undefined), NOW);
  assert.strictEqual(m.rows[1].v, "measuring…");
  assert.strictEqual(m.rows[2].v, "measuring…");
});

test("culiboxModel: a partial total is a lower bound", () => {
  const m = culiboxModel(cb(srv(), kids({ all: { rss: 4.1 * GiB, cpu_percent: 38, procs: 40, partial: true } })), NOW);
  assert.strictEqual(m.rows[1].v, "at least 4.1 GB · at least 38 % CPU · 14 sessions");
});

test("culiboxModel: a partial total with no CPU keeps CPU measuring", () => {
  const m = culiboxModel(cb(srv(), kids({ all: { rss: 4.1 * GiB, procs: 40, partial: true } })), NOW);
  assert.strictEqual(m.rows[1].v, "at least 4.1 GB · CPU measuring · 14 sessions");
});

test("culiboxModel: CPU rounds to a whole percent", () => {
  assert.match(culiboxModel(cb(srv({ cpu_percent: 2.6 }), kids()), NOW).rows[0].v, /· 3 % CPU ·/);
});

test("culiboxModel: an empty version is left out", () => {
  assert.ok(culiboxModel(cb(srv({ version: "" }), kids()), NOW).rows[0].v.endsWith("up 3 d"));
});

// ---------------------------------------------------------------- host, VM (#130, Part C)

const host = (over) => Object.assign({ at: ago(3), mem_total: 11.7 * GiB, mem_available: 1.9 * GiB, cpu_percent: 41.2,
  load: [2.3, 1.94, 1.6], cores: 6, method: "proc" }, over);
const row = (k, v, over) => Object.assign({ k, sub: "", v, vsub: "", vtail: "", pct: null, meter: "" }, over);

test("hostModel: Memory with its meter, CPU of the cores, Load with its sub, strings verbatim", () => {
  const m = hostModel(host(), NOW);
  assert.strictEqual(m.when, "checked 3 s ago");
  assert.deepStrictEqual(m.rows, [
    row("Memory", "9.8 of 11.7 GB used", { pct: 84, meter: "84 % of memory used" }),
    row("CPU", "41 % of 6 cores"),
    row("Load", "2.3 · 1.9 · 1.6", { vtail: " 1, 5 and 15 min" }),
  ]);
});

test("hostModel: used and total in different units keep both units; one core is singular", () => {
  const m = hostModel(host({ mem_total: 2 * GiB, mem_available: 2 * GiB - 900 * MiB, cores: 1 }), NOW);
  assert.strictEqual(m.rows[0].v, "900 MB of 2 GB used");
  assert.strictEqual(m.rows[1].v, "41 % of 1 core");
});

test("hostModel: no core count prints the percent alone, never of 0 cores", () => {
  assert.strictEqual(hostModel(host({ cores: 0 }), NOW).rows[1].v, "41 %");
  assert.strictEqual(hostModel(host({ cores: undefined }), NOW).rows[1].v, "41 %");
});

test("hostModel: the macOS method marks Memory and CPU approximate", () => {
  const m = hostModel(host({ method: "sysctl+ps (approximate)" }), NOW);
  assert.deepStrictEqual(m.rows.map((r) => r.sub), ["approximate", "approximate", ""]);
  assert.deepStrictEqual(hostModel(host(), NOW).rows.map((r) => r.sub), ["", "", ""]);
});

test("hostModel: absent numbers read not measured with the server's reason, never 0", () => {
  const m = hostModel(host({ mem_total: undefined, mem_available: undefined, cpu_percent: undefined, load: undefined,
    unavailable: "MemAvailable missing; cpu not readable; load not readable" }), NOW);
  assert.deepStrictEqual(m.rows, [
    row("Memory", "not measured", { vsub: "unavailable: MemAvailable missing" }),
    row("CPU", "not measured", { vsub: "unavailable: cpu not readable" }),
    row("Load", "not measured", { vsub: "unavailable: load not readable" }),
  ]);
  assert.ok(!/\b0 (%|B|GB)/.test(JSON.stringify(m.rows)));
});

test("hostModel: an absent CPU with no reason is still being measured", () => {
  assert.strictEqual(hostModel(host({ cpu_percent: undefined }), NOW).rows[1].v, "measuring");
  assert.strictEqual(hostModel(host({ cpu_percent: 0 }), NOW).rows[1].v, "0 % of 6 cores");
});

test("hostModel: no host yet reads measuring with no rows", () => {
  assert.deepStrictEqual(hostModel(undefined, NOW), { when: "measuring…", rows: [] });
});

const vmRec = (over) => Object.assign({ at: ago(3), mem_configured: 8 * GiB, mem_used: 3.1 * GiB, disk_total: 60 * GiB, disk_free: 20 * GiB }, over);

test("vmLine: used inside the VM against what it was given", () => {
  assert.deepStrictEqual(vmLine(vmRec()), row("Box VM", "3.1 of 8 GB used inside (8 GB reserved, box_vm_memory_gib)"));
});

test("vmLine: unavailable and disk_unavailable are shown as text; no VM, no row", () => {
  const u = vmLine(vmRec({ mem_used: 0, disk_total: 0, disk_free: 0, unavailable: "box VM stopped" }));
  assert.deepStrictEqual(u, row("Box VM", "unavailable on macOS: box VM stopped"));
  const d = vmLine(vmRec({ disk_total: 0, disk_free: 0, disk_unavailable: "box VM disk not readable" }));
  assert.strictEqual(d.v, "3.1 of 8 GB used inside (8 GB reserved, box_vm_memory_gib)");
  assert.strictEqual(d.vsub, "disk inside: unavailable on macOS: box VM disk not readable");
  assert.strictEqual(vmLine(undefined), null);
});

// ---------------------------------------------------------------- session line, cap, OOM

const BOX = "ab-box-0123456789ab";
const bx = (over) => Object.assign({ name: BOX, at: ago(3), mem_bytes: 1.2 * GiB, mem_cap: 5.7 * GiB, cpu_percent: 34.4,
  cpu_cap: 2, cpu_of: "cap", cores: 6, oom_kills: 0, oom_rose: false, at_cap: false, pressure_measured: true, measuring: false }, over);
const su = (over) => Object.assign({ id: "sh-1", box: BOX, rss: 1.2 * GiB, cpu_percent: 34.4, shared: false }, over);
const hostSu = (over) => Object.assign({ id: "sh-2", rss: 640 * MiB, cpu_percent: 12, procs: 6, shared: false }, over);
const res = (sessions, boxes, top) => ({ schema: 1, at: ago(3), measuring: false, sessions, boxes: boxes || [], box_top: top || [] });
const line = (u, r) => resLineModel(u, r || res([u], [bx()]));
const BOX_TITLE = "The box's memory against its cap, and CPU as a share of the box's 2-CPU cap. Read from the kernel every 30 s.";
const CLICK = " Click to show the processes.";

test("resLineModel: a boxed session with both caps", () => {
  assert.deepStrictEqual(line(su()), {
    text: "1.2 / 5.7 GB · 34 % of 2 CPUs",
    title: BOX_TITLE + CLICK,
    aria: "1.2 / 5.7 GB · 34 % of 2 CPUs. Show processes",
  });
});

test("resLineModel: a box with no memory cap, or no CPU cap", () => {
  const noMem = line(su(), res([su()], [bx({ mem_cap: undefined })]));
  assert.strictEqual(noMem.text, "1.2 GB · 34 % of 2 CPUs");
  assert.strictEqual(noMem.title, "The box's memory (it has no memory cap), and CPU as a share of the box's 2-CPU cap. Read from the kernel every 30 s." + CLICK);
  const noCPU = line(su({ cpu_percent: 16.2 }), res([su()], [bx({ cpu_cap: undefined, cpu_of: "cores" })]));
  assert.strictEqual(noCPU.text, "1.2 / 5.7 GB · 16 % of 6 cores");
  assert.strictEqual(noCPU.title, "The box's memory against its cap, and CPU as a share of 6 cores (the box has no CPU cap). Read from the kernel every 30 s." + CLICK);
  assert.strictEqual(line(su(), res([su()], [bx({ cpu_cap: 1 })])).text, "1.2 / 5.7 GB · 34 % of 1 CPU");
  assert.strictEqual(line(su(), res([su()], [bx({ cpu_cap: 1.5 })])).text, "1.2 / 5.7 GB · 34 % of 1.5 CPUs");
});

test("resLineModel: a host session", () => {
  const u = hostSu();
  assert.deepStrictEqual(resLineModel(u, res([u])), {
    text: "640 MB · 12 % of host",
    title: "Memory of this session's processes, and CPU as a share of the whole host. Read every 30 s." + CLICK,
    aria: "640 MB · 12 % of host. Show processes",
  });
});

test("resLineModel: an absent CPU reads CPU measuring, an absent memory memory not measured, never 0", () => {
  assert.strictEqual(line(su({ cpu_percent: undefined }), res([su()], [bx({ cpu_percent: undefined, measuring: true })])).text,
    "1.2 / 5.7 GB · CPU measuring");
  const u = hostSu({ cpu_percent: undefined });
  assert.strictEqual(resLineModel(u, res([u])).text, "640 MB · CPU measuring");
  const v = hostSu({ rss: undefined });
  assert.strictEqual(resLineModel(v, res([v])).text, "memory not measured · 12 % of host");
});

test("resLineModel: a partial host session is a lower bound", () => {
  const u = hostSu({ partial: true });
  const m = resLineModel(u, res([u]));
  assert.strictEqual(m.text, "at least 640 MB · at least 12 % of host");
  assert.strictEqual(m.title, "Memory of this session's processes, and CPU as a share of the whole host. Read every 30 s. Some processes could not be read, so these are at least the numbers." + CLICK);
});

test("resLineModel: unavailable reads usage unavailable, the reason in the title", () => {
  const u = { id: "sh-1", box: BOX, shared: false, unavailable: "box numbers not read" };
  assert.deepStrictEqual(resLineModel(u, res([u], [])), {
    text: "usage unavailable",
    title: "Usage unavailable: box numbers not read." + CLICK,
    aria: "usage unavailable. Show processes",
  });
});

test("resLineModel: an unavailable box prints none of its numbers (they serialise as 0)", () => {
  const b = bx({ mem_bytes: 0, mem_cap: undefined, cpu_percent: undefined, unavailable: "needs cgroup v2" });
  const m = resLineModel(su(), res([su()], [b]));
  assert.strictEqual(m.text, "usage unavailable");
  assert.strictEqual(m.title, "Usage unavailable: needs cgroup v2." + CLICK);
  const gone = resLineModel(su(), res([su()], []));
  assert.strictEqual(gone.text, "usage unavailable");
  assert.strictEqual(gone.title, "Usage unavailable: box numbers not read." + CLICK);
});

test("resLineModel: a shared box says so in the title", () => {
  const a = su({ shared: true }), b = su({ id: "sh-3", shared: true }), c = su({ id: "sh-4", shared: true });
  assert.strictEqual(line(a, res([a, b], [bx()])).title, BOX_TITLE + CLICK + " Shared with 1 other session.");
  assert.strictEqual(line(a, res([a, b, c], [bx()])).title, BOX_TITLE + CLICK + " Shared with 2 other sessions.");
});

test("resLineModel: measuring before the first sample; nothing for a session the sample does not know", () => {
  assert.deepStrictEqual(resLineModel(undefined, { schema: 1, at: ago(0), measuring: true, sessions: [], boxes: [], box_top: [] }), {
    text: "measuring…", title: "Measuring CPU and memory." + CLICK, aria: "measuring. Show processes",
  });
  assert.strictEqual(resLineModel(undefined, res([])), null);
  assert.strictEqual(resLineModel(su(), null), null);
});

test("capLine: at cap, with and without the biggest process, and without pressure", () => {
  const top = { box: BOX, comm: "chromium", rss: 4.5 * GiB };
  const at = bx({ mem_bytes: 5.6 * GiB, at_cap: true });
  assert.strictEqual(capLine(at, top), "Box at its memory cap: slowed down, not hung. Biggest: " + FSI + "chromium" + PDI + " 4.5 GB");
  assert.strictEqual(capLine(at, undefined), "Box at its memory cap: slowed down, not hung.");
  assert.strictEqual(capLine(bx({ at_cap: true, pressure_measured: false }), undefined),
    "Box at its memory cap (pressure not measured): slowed down, not hung.");
  assert.strictEqual(capLine(bx({ at_cap: true, pressure_measured: false }), top),
    "Box at its memory cap (pressure not measured): slowed down, not hung. Biggest: " + FSI + "chromium" + PDI + " 4.5 GB");
});

test("capLine: not at cap, unavailable, or no box: no line", () => {
  assert.strictEqual(capLine(bx(), undefined), null);
  assert.strictEqual(capLine(bx({ at_cap: true, unavailable: "needs cgroup v2" }), undefined), null);
  assert.strictEqual(capLine(undefined, undefined), null);
});

test("oomLine: singular, plural, new since the last sample", () => {
  assert.deepStrictEqual(oomLine(bx({ oom_kills: 1 })), { text: "1 process in this box was killed for memory since it started", isNew: false });
  assert.deepStrictEqual(oomLine(bx({ oom_kills: 3, oom_rose: true })), { text: "3 processes in this box were killed for memory since it started", isNew: true });
  assert.strictEqual(oomLine(bx()), null);
  assert.strictEqual(oomLine(bx({ oom_kills: 2, unavailable: "needs cgroup v2" })), null);
  assert.strictEqual(oomLine(undefined), null);
});

// ---------------------------------------------------------------- process panel (#130 C7)

const { procRowsModel, procPanelHeadModel } = require("../static/healthmodel.js");
const prow = (over) => Object.assign({ pid: 4183, ppid: 4182, comm: "claude", state: "S", rss: 342 * MiB, cpu_percent: 6.2, age_sec: 3 * 3600 + 5, depth: 0 }, over);

test("procRowsModel: name, pid, state word, memory, CPU and age of each row, in the server's order", () => {
  const rows = procRowsModel({ procs: [prow(), prow({ pid: 5131, comm: "terraform", state: "R", rss: 96 * MiB, cpu_percent: 5, age_sec: 125, depth: 3 })] });
  assert.deepStrictEqual(rows[0], { name: FSI + "claude" + PDI, tree: "", indent: 0, pid: "4183", state: "sleeping", stateTitle: "", isD: false,
    mem: "342 MB", memTitle: "", cpu: "6 %", cpuTitle: "", age: "3 h" });
  assert.deepStrictEqual(rows[1], { name: FSI + "terraform" + PDI, tree: "└ ", indent: 20, pid: "5131", state: "running", stateTitle: "", isD: false,
    mem: "96 MB", memTitle: "", cpu: "5 %", cpuTitle: "", age: "2 m" });
});

test("procRowsModel: state words; D reads waiting (D) with its tooltip", () => {
  const st = (s) => procRowsModel({ procs: [prow({ state: s })] })[0];
  assert.strictEqual(st("R").state, "running");
  assert.strictEqual(st("S").state, "sleeping");
  assert.strictEqual(st("T").state, "stopped");
  assert.strictEqual(st("Z").state, "zombie");
  assert.strictEqual(st("I").state, "idle");
  const d = st("D");
  assert.strictEqual(d.state, "waiting (D)");
  assert.strictEqual(d.stateTitle, "waiting on disk or memory");
  assert.strictEqual(d.isD, true);
  assert.strictEqual(st("X").state, "X", "an unknown letter is shown as it is");
});

test("procRowsModel: age in s, m, h, d", () => {
  const age = (s) => procRowsModel({ procs: [prow({ age_sec: s })] })[0].age;
  assert.strictEqual(age(4), "4 s");
  assert.strictEqual(age(59), "59 s");
  assert.strictEqual(age(150), "2 m");
  assert.strictEqual(age(3 * 3600 + 3599), "3 h");
  assert.strictEqual(age(2 * 86400 + 5), "2 d");
});

test("procRowsModel: tree prefix and indent from depth (a box list is flat)", () => {
  const r = (depth) => procRowsModel({ procs: [prow({ depth })] })[0];
  assert.deepStrictEqual([r(0).tree, r(0).indent], ["", 0]);
  assert.deepStrictEqual([r(1).tree, r(1).indent], ["└ ", 0]);
  assert.deepStrictEqual([r(4).tree, r(4).indent], ["└ ", 30]);
});

test("procRowsModel: memory not measured is a dash with a tooltip, never 0; CPU absent is a dash (measuring)", () => {
  const noRSS = prow();
  delete noRSS.rss;
  const noCPU = prow();
  delete noCPU.cpu_percent;
  const [a, b] = procRowsModel({ measuring: true, procs: [noRSS, noCPU] });
  assert.strictEqual(a.mem, "—");
  assert.strictEqual(a.memTitle, "not measured");
  assert.strictEqual(b.cpu, "—");
  assert.strictEqual(b.cpuTitle, "measuring");
  assert.strictEqual(procRowsModel({ procs: [noCPU] })[0].cpuTitle, "not measured", "outside the first list: not measured");
  assert.strictEqual(procRowsModel({ procs: [prow({ rss: 0, cpu_percent: 0 })] })[0].mem, "0 B", "a real 0 stays 0");
  assert.deepStrictEqual(procRowsModel(null), []);
  assert.deepStrictEqual(procRowsModel({ procs: null }), []);
});

test("procPanelHeadModel: title by kind; sub is the count and the memory added up", () => {
  const two = [prow({ rss: 2 * MiB }), prow({ rss: 638 * MiB })];
  assert.deepStrictEqual(procPanelHeadModel({ procs: two }), { title: "Processes", sub: "2 · 640 MB",
    subTitle: "2 processes, 640 MB of memory between them", msg: "" });
  assert.strictEqual(procPanelHeadModel({ boxed: true, procs: two }).title, "Processes in this box");
  assert.strictEqual(procPanelHeadModel({ boxed: true, shared: true, procs: two }).title, "Processes in this box · all sessions");
  assert.strictEqual(procPanelHeadModel({ procs: [prow()] }).subTitle, "1 process, 342 MB of memory between them");
});

test("procPanelHeadModel: a truncated list says how many are not shown and that the sum is of the shown rows (F12)", () => {
  const h = procPanelHeadModel({ boxed: true, truncated: 12, procs: [prow({ rss: 4 * GiB }), prow({ rss: 1.6 * GiB })] });
  assert.strictEqual(h.sub, "2 · 5.6 GB shown · +12 not shown");
  assert.strictEqual(h.subTitle, "2 processes shown, 5.6 GB of memory between them; 12 more not shown");
});

test("procPanelHeadModel: unmeasured memory makes the sum a lower bound; none measured says so", () => {
  const noRSS = prow();
  delete noRSS.rss;
  assert.strictEqual(procPanelHeadModel({ procs: [prow({ rss: 2 * MiB }), noRSS] }).sub, "2 · at least 2 MB");
  assert.strictEqual(procPanelHeadModel({ procs: [noRSS] }).sub, "1 · memory not measured");
});

test("procPanelHeadModel: measuring with no rows, unavailable and empty become a message, with no sub", () => {
  assert.deepStrictEqual(procPanelHeadModel({ measuring: true, procs: [] }), { title: "Processes", sub: "", subTitle: "", msg: "measuring…" });
  assert.strictEqual(procPanelHeadModel({ measuring: true, procs: [prow()] }).msg, "", "measuring with rows shows the rows");
  assert.strictEqual(procPanelHeadModel({ boxed: true, unavailable: "box processes not read", procs: [] }).msg, "unavailable: box processes not read");
  assert.strictEqual(procPanelHeadModel({ procs: [] }).msg, "no processes");
  assert.strictEqual(procPanelHeadModel(null).msg, "measuring…");
});

test("process names are isolated (FSI..PDI) from the text around them: RTL override and emoji (Review Focus 1)", () => {
  const rlo = "ab\u202Efdp.exe"; // U+202E would reorder the size text after it if it were not isolated
  const emoji = "node \u{1F680}";
  const top = capLine(bx({ at_cap: true }), { box: BOX, comm: rlo, rss: 4.5 * GiB });
  assert.strictEqual(top, "Box at its memory cap: slowed down, not hung. Biggest: " + FSI + rlo + PDI + " 4.5 GB");
  assert.ok(top.endsWith(PDI + " 4.5 GB"), "the size text sits outside the isolates");
  assert.strictEqual(top.split(FSI).length, 2);
  assert.strictEqual(top.split(PDI).length, 2);
  const rows = procRowsModel({ procs: [prow({ comm: rlo }), prow({ comm: emoji })] });
  assert.strictEqual(rows[0].name, FSI + rlo + PDI);
  assert.strictEqual(rows[1].name, FSI + emoji + PDI);
  assert.strictEqual(rows[0].mem, "342 MB", "the other cells are not wrapped");
  assert.strictEqual(procRowsModel({ procs: [prow({ comm: undefined })] })[0].name, "", "no name: no empty isolate");
});
