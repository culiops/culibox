"use strict";

// The Health view's pure model (#256): byte and time formats, the Disks rows,
// the Storage cells and the low-disk banner copy. Field names are the ones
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
  module.exports = { hlBytes, hlBytesDec, hlAgo, hlTook, diskRowsModel, storageModel, diskBannerModel, culiboxModel, hlUptime };
}
