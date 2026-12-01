"use strict";
// healthmodel.js: the Health view's pure model (#256): byte/time formats, the
// Disks rows, the Storage cells and the low-disk banner copy.
const test = require("node:test");
const assert = require("node:assert");
const {
  hlBytes, hlBytesDec, hlAgo, hlTook, diskRowsModel, storageModel, diskBannerModel, culiboxModel, hlUptime,
} = require("../static/healthmodel.js");

const GiB = 2 ** 30;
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
