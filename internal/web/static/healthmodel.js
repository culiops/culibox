"use strict";

// The Health view's pure model (#256, #130): byte and time formats, the Disks rows,
// the Storage cells, the low-disk banner copy, the Host card and the Box VM line,
// and the CPU and memory line on each session row with its cap and OOM warnings. Field names are the ones
// internal/health/snapshot.go and internal/web/health_api.go emit. Anything
// the server did not measure arrives as "unavailable" free text and is shown,
// never matched; a null or missing list reads as empty. DOM wiring lives in
// healthtab.js and diskbanner.js.

const HL_GIB = 1024 ** 3;
const HL_MIB = 1024 ** 2;

// hlFmt prints n in units of 1 GB / 1 MB / 1 KB (base = 1024 or 1000): GB with
// one decimal under 100 and an integer from 100, a trailing ".0" dropped, MB
// and KB whole. A missing or non-numeric n is "unknown", a real 0 is "0 B".
function hlFmt(n, base) {
  const v = n === null || n === undefined || n === "" ? NaN : Number(n);
  if (!Number.isFinite(v)) return "unknown";
  if (!(v > 0)) return "0 B";
  const gb = base * base * base, mb = base * base;
  if (v >= gb) {
    const g = v / gb;
    return (g < 100 ? g.toFixed(1).replace(/\.0$/, "") : String(Math.round(g))) + " GB";
  }
  if (v >= mb) return Math.round(v / mb) + " MB";
  if (v >= base) return Math.round(v / base) + " KB";
  return Math.round(v) + " B";
}

// hlBytes: binary units (1 GB = 2^30), as the rest of the UI labels them.
function hlBytes(n) { return hlFmt(n, 1024); }

// hlBytesDec: decimal units (1 GB = 1e9), the way `docker system df` prints
// them; the Docker block uses this for every number.
function hlBytesDec(n) { return hlFmt(n, 1000); }

// hlAgo: "3 s ago", "40 s ago", "2 min ago", "3 h ago".
function hlAgo(atISO, nowMs) {
  const t = Date.parse(atISO);
  if (Number.isNaN(t)) return "unknown";
  const s = Math.max(0, Math.floor((nowMs - t) / 1000));
  if (s < 60) return s + " s ago";
  if (s < 3600) return Math.floor(s / 60) + " min ago";
  return Math.floor(s / 3600) + " h ago";
}

// hlTook: how long a measurement took, "2.1 s" or "340 ms".
function hlTook(ms) {
  const v = Number(ms) || 0;
  return v < 1000 ? Math.round(v) + " ms" : (v / 1000).toFixed(1) + " s";
}

// ---------------------------------------------------------------- disks

const HL_DISK_ROLES = [
  { role: "data", label: "Data folder", same: "the data folder" },
  { role: "docker", label: "Docker", same: "Docker" },
  { role: "clones", label: "Clone copies", same: "the clone copies" },
  { role: "vm-disk", label: "Box VM disk", same: "the box VM disk" },
];

// diskRowsModel: one row per role, in a fixed order. The first role of a disk
// carries the numbers and the meter; the others only say they share it.
// `pct` is the used share (null = no meter); `level` is "unavailable" for an
// unreadable disk and "" on a same-disk row (the level belongs to the first row).
function diskRowsModel(report, paths) {
  const disks = (report && report.disks) || [];
  const where = paths || {};
  const rows = [];
  for (const spec of HL_DISK_ROLES) {
    const d = disks.find((x) => ((x && x.roles) || []).includes(spec.role));
    if (!d) continue;
    const row = { label: spec.label, path: where[spec.role] || "", line: "", level: "", pct: null, sub: "" };
    const first = HL_DISK_ROLES.find((r) => d.roles.includes(r.role));
    if (d.unavailable) {
      row.line = "unavailable: " + d.unavailable;
      row.level = "unavailable";
    } else if (first !== spec) {
      row.sub = "same disk as " + first.same;
    } else {
      const total = Number(d.total_bytes) || 0, free = Number(d.free_bytes) || 0;
      row.line = hlBytes(d.free_bytes) + " free of " + hlBytes(d.total_bytes);
      row.level = d.level || "";
      row.pct = total > 0 ? Math.max(0, Math.min(100, Math.round(((total - free) / total) * 100))) : null;
    }
    rows.push(row);
  }
  return rows;
}

// healthProblems(snapshot, paths): what the desktop's Health page puts on top (UI simplify U12), worst first: a disk the
// server rated critical, a disk or the box VM that could not be read, then a disk it rated low. The level is the
// server's (internal/health), never worked out here. `action` is what one press does: "free" (the docs section),
// "vm" (Settings > VM folders) or "" (`next` says what to do).
const HL_DISK_WHY = {
  data: "A full disk stops the store, the audit log and running sessions.",
  "vm-disk": "A full disk stops the store, the audit log and running sessions.",
  docker: "Box images and containers are on this disk.",
  clones: "Clone copies are on this disk.",
};
const HL_PROBLEM_RANK = { critical: 0, unreadable: 1, low: 2 };
// The server's reasons for a box VM that is off or not asked (unavailVMStopped, unavailVMUnknown in
// internal/health/storage.go). Stopping the VM is normal on macOS (docs/MACOS.md): the Box VM row says it, and it is
// no problem. The snapshot has no state field, so the words are matched; a test reads them from the Go source.
const HL_VM_OFF = ["box VM stopped", "box VM state unknown"];

function healthProblems(snapshot, paths) {
  const out = [];
  const where = paths || {};
  let vmDiskSaid = false;
  const disks = (snapshot && snapshot.disks) || [];
  for (const d of disks) {
    const spec = d && HL_DISK_ROLES.find((r) => (d.roles || []).includes(r.role));
    if (!spec) continue;
    // The server sends one path per role: with a second disk in that role, nothing says which of them it is on.
    const twins = disks.filter((x) => ((x && x.roles) || []).includes(spec.role)).length > 1;
    const at = twins ? "" : where[spec.role] || "";
    const item = { key: spec.role, title: "", body: [], next: "", pct: null, action: "" };
    if (d.unavailable) {
      if (spec.role === "vm-disk") vmDiskSaid = true;
      Object.assign(item, { kind: "unreadable", title: spec.label + ": free space not readable",
        body: [at, "unavailable: " + d.unavailable].filter(Boolean), next: "Check that the folder exists and that CuliBox can read it." });
    } else if (d.level === "low" || d.level === "critical") {
      const total = Number(d.total_bytes) || 0, free = Number(d.free_bytes) || 0;
      Object.assign(item, { kind: d.level, action: "free",
        title: (d.level === "critical" ? "Disk almost out of space: " : "Disk almost full: ") + hlBytes(d.free_bytes) + " free of " + hlBytes(d.total_bytes),
        body: [spec.label + (at ? " · " + at : ""), HL_DISK_WHY[spec.role]],
        pct: total > 0 ? Math.max(0, Math.min(100, Math.round(((total - free) / total) * 100))) : null });
    } else continue;
    out.push(item);
  }
  const vm = snapshot && snapshot.vm;
  if (vm && vm.unavailable && !HL_VM_OFF.includes(vm.unavailable)) {
    out.push({ key: "vm", kind: "unreadable", title: "Box VM not readable", body: ["unavailable on macOS: " + vm.unavailable], next: "", pct: null, action: "vm" });
  } else if (vm && !vm.unavailable && vm.disk_unavailable && !vmDiskSaid) {
    out.push({ key: "vm", kind: "unreadable", title: "Disk inside the box VM not readable", body: ["unavailable on macOS: " + vm.disk_unavailable], next: "", pct: null, action: "vm" });
  }
  return out.sort((a, b) => HL_PROBLEM_RANK[a.kind] - HL_PROBLEM_RANK[b.kind]);
}

// ---------------------------------------------------------------- storage

const HL_CATEGORY_LABELS = {
  "boxstate.homes": "Box homes",
  "boxstate.conversations": "Conversations",
  "boxstate.kept": "Kept box folders",
  "boxstate.other": "Box state, other",
  accounts: "Agent accounts",
  bundle: "Bundle",
  store: "Credential store",
  databases: "Databases",
  backups: "Backups",
  logs: "Logs",
  vm: "Box VM disk",
  clone: "Clone work",
  other: "Other",
  clones: "Clone copies",
};

const HL_STORAGE_NOTE = "Sizes are the blocks on disk. To free space, culibox box setup -prune-local removes the unused box images built here; see Docs for the rest.";

function hlCategoryCell(c) {
  const unreadable = Number(c.unreadable) || 0, mounts = Number(c.mounts) || 0;
  const label = HL_CATEGORY_LABELS[c.key] || String(c.key);
  // `note` is the muted part of the label (the clone count), drawn grey after it.
  const note = c.key === "clones" ? "(" + (Number(c.count) || 0) + ")" : "";
  let muted = "";
  if (unreadable > 0) muted += " (" + unreadable + " unreadable)";
  if (mounts > 0) muted += " (" + mounts + (mounts === 1 ? " mount" : " mounts") + " not measured)";
  return { label, note, value: hlBytes(c.bytes), muted };
}

function hlDockerCell(label, use) {
  const reclaimable = use && Number(use.reclaimable) > 0 ? " (" + hlBytesDec(use.reclaimable) + " reclaimable)" : "";
  return { label, note: "", value: hlBytesDec(use ? use.bytes : undefined), muted: reclaimable };
}

function hlDockerModel(d) {
  if (!d) return null;
  const out = { heading: "Docker", sub: "", cells: [], own: [] };
  if (d.unavailable) {
    out.sub = "unavailable: " + d.unavailable;
    return out;
  }
  if (d.scope === "machine") out.sub = "all of Docker on this machine";
  else if (d.scope === "culibox") out.sub = "the box VM's Docker, all of it CuliBox's";
  out.cells = [
    hlDockerCell("Images", d.images),
    hlDockerCell("Build cache", d.build_cache),
    hlDockerCell("Containers", d.containers),
    hlDockerCell("Volumes", d.volumes),
  ];
  const own = (label, note, n) => ({ label, note, value: hlBytesDec(n), muted: "" });
  if (d.culibox_images != null) out.own.push(own("CuliBox images", "(may share layers)", d.culibox_images));
  if (d.box_containers != null) out.own.push(own("Box containers", "", d.box_containers));
  return out;
}

// hlRootUnreadable: a partial result whose sizes are all (about) zero and whose
// `other` category counts an unreadable entry is what the server emits when the
// data folder itself could not be read (the walk reports "." as unreadable, and
// "." belongs to `other`). A walk that timed out has read real sizes by then.
function hlRootUnreadable(categories) {
  const total = categories.reduce((n, c) => n + (Number(c.bytes) || 0), 0);
  const other = categories.find((c) => c.key === "other");
  return total < HL_MIB && !!other && other.unreadable >= 1;
}

// storageModel: what CuliBox itself stores. A zero category is hidden unless
// it is `other` or `clones`, or part of it could not be read or entered (that
// zero would not be the truth). nowMs defaults to the clock.
function storageModel(storage, nowMs) {
  const now = nowMs === undefined ? Date.now() : nowMs;
  const s = storage || { measuring: true };
  const model = { when: "", cells: [], docker: null, note: HL_STORAGE_NOTE };
  if (s.measuring) {
    model.when = "measuring…";
    return model;
  }
  const categories = s.categories || [];
  // partial with no sizes at all is what the server keeps after a failed or
  // panicked first measure; it is not "stopped after 30 s".
  if (s.partial && categories.length === 0) model.when = "could not be measured";
  else if (s.partial && hlRootUnreadable(categories)) model.when = "could not read the data folder";
  else model.when = s.partial
    ? "stopped after 30 s: at least these sizes"
    : "measured " + hlAgo(s.at, now) + " (took " + hlTook(s.took_ms) + ")";
  for (const c of categories) {
    const shown = Number(c.bytes) > 0 || c.key === "other" || c.key === "clones" || c.unreadable > 0 || c.mounts > 0;
    if (shown) model.cells.push(hlCategoryCell(c));
  }
  model.docker = hlDockerModel(s.docker);
  return model;
}

// ---------------------------------------------------------------- CuliBox

const HL_CULIBOX_NOTE = "Memory is each process's resident memory, added up: memory two processes share is counted for each. CPU is a share of the whole host (100 % = every core busy).";
// The order the kinds are listed in; colima only when something runs under it.
const HL_KINDS = ["abduco", "docker", "git", "colima", "other"];

// hlUptime: "up 3 d", "up 5 h", "up 12 min".
function hlUptime(sec) {
  const s = Math.max(0, Number(sec) || 0);
  if (s >= 86400) return "up " + Math.floor(s / 86400) + " d";
  if (s >= 3600) return "up " + Math.floor(s / 3600) + " h";
  return "up " + Math.floor(s / 60) + " min";
}

const hlPresent = (n) => n !== null && n !== undefined && Number.isFinite(Number(n));

// culiboxModel: the CuliBox card from a snapshot. A field the server left out is
// never printed as 0: it reads "not measured" / "not counted" / "measuring",
// and a children failure shows its reason in place of the counts.
function culiboxModel(snapshot, nowMs) {
  const now = nowMs === undefined ? Date.now() : nowMs;
  const model = { when: "measuring…", rows: [], note: HL_CULIBOX_NOTE };
  const s = snapshot || {};
  const srv = s.server;
  // snapshot.measuring is also true while the storage walk's first run is going,
  // with server and children already there: only a missing server means "measuring".
  if (!srv) return model;
  model.when = "checked " + hlAgo(srv.at, now);

  // The server's reasons are "; "-joined; "CPU not measured" is its exact phrase for two
  // samples without a rate. Any other absent CPU is still being measured.
  const reasons = srv.unavailable ? String(srv.unavailable).split("; ") : [];
  const cpuText = hlPresent(srv.cpu_percent) ? Math.round(Number(srv.cpu_percent)) + " % CPU"
    : (reasons.includes("CPU not measured") ? "CPU not measured" : "CPU measuring");
  const server = [
    hlPresent(srv.rss) ? hlBytes(srv.rss) : "memory not measured",
    cpuText,
    (Number(srv.goroutines) || 0) + " goroutines",
    hlPresent(srv.fds) ? Number(srv.fds) + " open files" : "open files not counted",
    hlUptime(srv.uptime_sec),
  ];
  if (srv.version) server.push(srv.version);
  // A reason the value line already states is not said twice.
  const extra = reasons.filter((r) => !server.includes(r));
  model.rows.push({ k: "CuliBox server", sub: "", v: server.join(" · "), vsub: extra.length ? "unavailable: " + extra.join("; ") : "" });

  const ch = s.children;
  const all = { k: "CuliBox + everything it runs", sub: "includes the agents of host sessions", v: "", vsub: "Boxed sessions are counted per box, on their session." };
  const children = { k: "Children now", sub: "", v: "", vsub: "" };
  if (!ch) {
    all.v = children.v = "measuring…";
  } else if (ch.unavailable) {
    all.v = children.v = "unavailable: " + ch.unavailable;
    all.vsub = "";
  } else {
    const total = ch.all || {};
    const lower = total.partial ? "at least " : "";
    const n = Number(ch.sessions) || 0;
    all.v = [
      lower + hlBytes(total.rss),
      hlPresent(total.cpu_percent) ? lower + Math.round(Number(total.cpu_percent)) + " % CPU" : "CPU measuring",
      n + (n === 1 ? " session" : " sessions"),
    ].join(" · ");
    const by = ch.by_kind || {};
    children.v = HL_KINDS.filter((k) => k !== "colima" || Number(by[k]) > 0)
      .map((k) => k + " " + (Number(by[k]) || 0)).join(" · ");
  }
  model.rows.push(all, children);
  return model;
}

// ---------------------------------------------------------------- host, VM (#130)

// hlPair: "9.8 of 11.7 GB" when both print in the same unit, else "900 MB of 2 GB" (sep " of " or " / ").
function hlPair(a, b, sep) {
  const fa = hlBytes(a), fb = hlBytes(b);
  const ua = fa.slice(fa.lastIndexOf(" ")), ub = fb.slice(fb.lastIndexOf(" "));
  return (ua === ub ? fa.slice(0, -ua.length) : fa) + sep + fb;
}

const hlCount = (n, one, many) => n + " " + (n === 1 ? one : many);

// hlRes: a label | value row of the Host card or the Box VM line. `vtail` is a muted inline part after the value;
// `pct` a meter under it (null: none), `meter` the meter's label.
const hlRes = (k, v, over) => Object.assign({ k, sub: "", v, vsub: "", vtail: "", pct: null, meter: "" }, over);

// The method the server names for the macOS reads (internal/health/host.go): memory and CPU are approximate.
const HL_HOST_APPROX = "sysctl+ps (approximate)";

// hostModel: the Host card. An absent number is "not measured" with the server's reason for it (its reasons are
// fixed phrases, "; "-joined: memory ones start "Mem"/"memory", then "cpu …", "load …"); an absent CPU with no
// reason is still being measured (the first sample has nothing to compare with).
function hostModel(host, nowMs) {
  const now = nowMs === undefined ? Date.now() : nowMs;
  if (!host) return { when: "measuring…", rows: [] };
  const reasons = host.unavailable ? String(host.unavailable).split("; ") : [];
  const why = (re) => {
    const own = reasons.filter((r) => re.test(r));
    return "unavailable: " + (own.length ? own : reasons).join("; ");
  };
  const sub = host.method === HL_HOST_APPROX ? "approximate" : "";
  const cores = Number(host.cores) || 0;
  const rows = [];

  if (hlPresent(host.mem_total) && hlPresent(host.mem_available) && Number(host.mem_total) > 0) {
    const total = Number(host.mem_total), used = Math.max(0, total - Number(host.mem_available));
    const pct = Math.max(0, Math.min(100, Math.round((used / total) * 100)));
    rows.push(hlRes("Memory", hlPair(used, total, " of ") + " used", { sub, pct, meter: pct + " % of memory used" }));
  } else {
    rows.push(hlRes("Memory", "not measured", { sub, vsub: why(/^mem/i) }));
  }

  if (hlPresent(host.cpu_percent)) {
    const pct = Math.round(Number(host.cpu_percent)) + " %";
    rows.push(hlRes("CPU", cores > 0 ? pct + " of " + hlCount(cores, "core", "cores") : pct, { sub }));
  } else if (reasons.some((r) => /^cpu/i.test(r))) {
    rows.push(hlRes("CPU", "not measured", { sub, vsub: why(/^cpu/i) }));
  } else {
    rows.push(hlRes("CPU", "measuring", { sub }));
  }

  const load = Array.isArray(host.load) && host.load.length === 3 && host.load.every(hlPresent) ? host.load : null;
  if (load) rows.push(hlRes("Load", load.map((x) => Number(x).toFixed(1)).join(" · "), { vtail: " 1, 5 and 15 min" }));
  else rows.push(hlRes("Load", "not measured", { vsub: why(/^load/i) }));

  return { when: "checked " + hlAgo(host.at, now), rows };
}

// vmLine: the Box VM row of the CuliBox card (macOS): memory used inside the VM against what it was given. Its disk
// is a row of the Disks card when read; when not, the reason is said here.
function vmLine(vm) {
  if (!vm) return null;
  if (vm.unavailable) return hlRes("Box VM", "unavailable on macOS: " + vm.unavailable);
  const conf = Number(vm.mem_configured) || 0;
  const v = conf > 0
    ? hlPair(vm.mem_used, conf, " of ") + " used inside (" + hlBytes(conf) + " reserved, box_vm_memory_gib)"
    : hlBytes(vm.mem_used) + " used inside";
  return hlRes("Box VM", v, { vsub: vm.disk_unavailable ? "disk inside: unavailable on macOS: " + vm.disk_unavailable : "" });
}

// ---------------------------------------------------------------- session line (#130)

const HL_RES_CLICK = " Click to show the processes.";
// The server's reason when a boxed session's box is missing from the answer (internal/health/resources.go).
const HL_BOX_NOT_READ = "box numbers not read";

// hlCPUNum: a CPU cap as "2" or "1.5"; hlCPUs: as "2 CPUs", "1 CPU", "1.5 CPUs".
const hlCPUNum = (n) => (Number.isInteger(Number(n)) ? String(Number(n)) : Number(n).toFixed(1).replace(/\.0$/, ""));
const hlCPUs = (n) => hlCPUNum(n) + (Number(n) === 1 ? " CPU" : " CPUs");

function hlResLine(text, title) {
  return { text, title: title + HL_RES_CLICK, aria: text.replace(/…$/, "") + ". Show processes" };
}

// resLineModel(u, resources): the line on a session row, from its SessionUsage `u` in a GET /api/resources answer.
// A boxed session shows its box's memory against the cap and CPU of the box's basis; a host session its processes'
// memory and CPU of the whole host. Nothing is printed from an unavailable box (it still serialises 0s). null: no
// answer yet, or a session the sample does not know.
function resLineModel(u, resources) {
  const r = resources;
  if (!r) return null;
  if (r.measuring) return hlResLine("measuring…", "Measuring CPU and memory.");
  if (!u) return null;
  const unavailable = (why) => hlResLine("usage unavailable", "Usage unavailable: " + why + ".");
  if (u.unavailable) return unavailable(u.unavailable);
  const lower = u.partial ? "at least " : "";
  const cpu = hlPresent(u.cpu_percent) ? lower + Math.round(Number(u.cpu_percent)) + " % of " : "";
  if (!u.box) {
    const text = (hlPresent(u.rss) ? lower + hlBytes(u.rss) : "memory not measured") + " · " + (cpu ? cpu + "host" : "CPU measuring");
    const title = "Memory of this session's processes, and CPU as a share of the whole host. Read every 30 s." +
      (u.partial ? " Some processes could not be read, so these are at least the numbers." : "");
    return hlResLine(text, title);
  }
  const b = (r.boxes || []).find((x) => x && x.name === u.box);
  if (!b) return unavailable(HL_BOX_NOT_READ);
  if (b.unavailable) return unavailable(b.unavailable);
  const capped = hlPresent(b.mem_cap);
  const mem = !hlPresent(u.rss) ? "memory not measured" : capped ? hlPair(u.rss, b.mem_cap, " / ") : hlBytes(u.rss);
  const byCap = b.cpu_of === "cap" && hlPresent(b.cpu_cap);
  const basis = byCap ? hlCPUs(b.cpu_cap) : hlCount(Number(b.cores) || 0, "core", "cores");
  const title = (capped ? "The box's memory against its cap" : "The box's memory (it has no memory cap)") + ", and CPU as a share of " +
    (byCap ? "the box's " + hlCPUNum(b.cpu_cap) + "-CPU cap" : basis + " (the box has no CPU cap)") +
    ". Read from the kernel every 30 s.";
  const line = hlResLine(mem + " · " + (cpu ? cpu + basis : "CPU measuring"), title);
  if (u.shared) {
    const others = Math.max(1, (r.sessions || []).filter((x) => x && x.box === u.box && x.id !== u.id).length);
    line.title += " Shared with " + hlCount(others, "other session", "other sessions") + ".";
  }
  return line;
}

// A process name comes from the box or the host and is not ours to trust: a name with a right-to-left override
// (U+202E) would reorder the text after it. hlIsolate wraps it in a first-strong isolate (U+2068 ... U+2069), so
// the name is laid out on its own and the size beside it stays where it is. An empty name stays empty.
const HL_FSI = "\u2068";
const HL_PDI = "\u2069";
function hlIsolate(name) {
  const n = String(name == null ? "" : name);
  return n === "" ? "" : HL_FSI + n + HL_PDI;
}

// capLine(box, top): the warning under every session of a box at its memory cap, with the box's biggest process
// (BoxTop) when the server read it. null when the box is not at its cap or its numbers are unavailable.
function capLine(box, top) {
  if (!box || box.unavailable || !box.at_cap) return null;
  let t = "Box at its memory cap" + (box.pressure_measured === false ? " (pressure not measured)" : "") + ": slowed down, not hung.";
  if (top) t += " Biggest: " + hlIsolate(top.comm) + " " + hlBytes(top.rss);
  return t;
}

// oomLine(box): processes the kernel killed for memory in this box since it started; isNew when the count rose
// since the last sample.
function oomLine(box) {
  const n = box && !box.unavailable ? Number(box.oom_kills) || 0 : 0;
  if (n <= 0) return null;
  return { text: n === 1 ? "1 process in this box was killed for memory since it started"
    : n + " processes in this box were killed for memory since it started", isNew: !!box.oom_rose };
}

// ---------------------------------------------------------------- process panel (#130)

// The state letter ps and docker top print (the first letter only), as a word. D is the one that matters when a
// session looks hung, so it keeps its letter and says what it waits on in a tooltip.
const HL_PROC_STATES = { R: "running", S: "sleeping", T: "stopped", Z: "zombie", I: "idle" };
const HL_DASH = "—";

// hlAge: a process's age, "4 s", "2 m", "3 h", "2 d" (whole units, rounded down).
function hlAge(sec) {
  const s = Math.max(0, Math.floor(Number(sec) || 0));
  if (s < 60) return s + " s";
  if (s < 3600) return Math.floor(s / 60) + " m";
  if (s < 86400) return Math.floor(s / 3600) + " h";
  return Math.floor(s / 86400) + " d";
}

// procRowsModel(list): one row per process of a GET /api/sessions/<id>/procs answer, in the server's order. A memory
// the server did not measure is a dash ("not measured"), never 0; a missing CPU is a dash too, "measuring" while the
// list has no earlier one to take rates from. `tree` and `indent` (px) draw a host list's parent tree from `depth`.
function procRowsModel(list) {
  const procs = (list && list.procs) || [];
  return procs.map((p) => {
    const depth = Number(p.depth) || 0;
    const isD = p.state === "D";
    return {
      name: hlIsolate(p.comm || ""),
      tree: depth > 0 ? "└ " : "",
      indent: depth > 1 ? (depth - 1) * 10 : 0,
      pid: String(p.pid),
      state: isD ? "waiting (D)" : HL_PROC_STATES[p.state] || String(p.state || ""),
      stateTitle: isD ? "waiting on disk or memory" : "",
      isD,
      mem: hlPresent(p.rss) ? hlBytes(p.rss) : HL_DASH,
      memTitle: hlPresent(p.rss) ? "" : "not measured",
      cpu: hlPresent(p.cpu_percent) ? Math.round(Number(p.cpu_percent)) + " %" : HL_DASH,
      cpuTitle: hlPresent(p.cpu_percent) ? "" : list.measuring ? "measuring" : "not measured",
      age: hlAge(p.age_sec),
    };
  });
}

// procPanelHeadModel(list): the panel's title, its "<count> · <memory added up>" sub and the sub's tooltip, or the
// one message that stands in for the rows (msg). A list cut at the server's cap (truncated) says how many it left out
// and that the sum is of the rows shown; memory not measured on some row makes the sum a lower bound. null (no
// answer yet) reads as measuring.
function procPanelHeadModel(list) {
  const l = list || { measuring: true };
  const title = l.boxed ? "Processes in this box" + (l.shared ? " · all sessions" : "") : "Processes";
  const procs = l.procs || [];
  const msg = l.unavailable ? "unavailable: " + l.unavailable : !procs.length ? (l.measuring ? "measuring…" : "no processes") : "";
  if (msg) return { title, sub: "", subTitle: "", msg };
  const measured = procs.filter((p) => hlPresent(p.rss));
  const sum = measured.reduce((a, p) => a + Number(p.rss), 0);
  const mem = !measured.length ? "memory not measured" : (measured.length < procs.length ? "at least " : "") + hlBytes(sum);
  const cut = Number(l.truncated) || 0;
  const n = procs.length;
  const sub = n + " · " + mem + (cut > 0 ? " shown · +" + cut + " not shown" : "");
  const subTitle = hlCount(n, "process", "processes") + (cut > 0 ? " shown" : "") + ", " +
    (measured.length ? mem + " of memory between them" : "memory not measured") + (cut > 0 ? "; " + cut + " more not shown" : "");
  return { title, sub, subTitle, msg: "" };
}

// ---------------------------------------------------------------- banner

// hlBannerBytes: like hlBytes, but a free space between 0.1 and 1 GB reads as
// "0.9 GB" so the sentence keeps one unit.
function hlBannerBytes(n) {
  const g = Number(n) / HL_GIB;
  if (g >= 0.1 && g < 1) {
    const t = g.toFixed(1);
    return (t === "1.0" ? "1" : t) + " GB";
  }
  return hlBytes(n);
}

// diskBannerModel: the banner for the /api/health/disk response (its `banner`
// field is the disk that deserves one). A low banner can be dismissed; a
// critical one cannot and ignores dismissedLow.
function diskBannerModel(report, dismissedLow) {
  const d = report && report.banner;
  if (!d || d.unavailable) return null;
  if (d.level !== "low" && d.level !== "critical") return null;
  if (d.level === "low" && dismissedLow) return null;
  const roles = d.roles || [];
  const what = roles.includes("vm-disk") && !roles.includes("data") ? "Disk inside the box VM" : "Disk with CuliBox's data";
  const free = hlBannerBytes(d.free_bytes), total = hlBytes(d.total_bytes);
  const tail = " A full disk stops the store, the audit log and running sessions.";
  if (d.level === "critical") {
    return { level: "critical", title: "Disk almost out of space", dismissable: false,
      body: what + " has " + free + " free of " + total + "." + tail };
  }
  return { level: "low", title: "Low disk space", dismissable: true,
    body: what + " is almost full: " + free + " free of " + total + "." + tail };
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    hlBytes, hlBytesDec, hlAgo, hlTook, diskRowsModel, storageModel, diskBannerModel, culiboxModel, hlUptime,
    hostModel, vmLine, healthProblems, resLineModel, capLine, oomLine, procRowsModel, procPanelHeadModel, hlIsolate,
  };
}
