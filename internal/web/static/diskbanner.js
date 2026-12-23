"use strict";

// The low-disk notice (#256, Part A), on every page. It polls GET /api/health/disk (statfs only, cached 30 s by the
// server) every 60 s while the browser tab is visible, and once at once when the tab comes back. What it says is
// diskBannerModel's (healthmodel.js); this file only paints it, every string as text. A low notice can be dismissed
// until the page reloads; a critical one cannot.
//
// On the desktop it is a row of the sidebar's list (sidenotices.js). On the phone it is a banner in #disk-banner-slot
// (the Sessions and Files screens show the sidebar; Terminal does not), without "Open Health": Settings > Health has no
// phone target (phone-kit spec §6.4). A full disk already broke a host, so it is a safety warning, not a desktop
// nicety. The disk report comes from the one poll above: the phone has no poll of its own, and crossing the phone edge
// repaints from the last report.

const DISK_BANNER_POLL_MS = 60000;

let diskBannerTimer = null;
let diskBannerReport = null;
let diskBannerDismissed = false;
let diskBannerKey = null;
// The phone's one-row build is open (its paragraph shown): kept across repaints while the banner shows, closed again when it goes away.
let diskBannerOpen = false;

// paintDiskBanner(slot, model, phone): the phone's banner for a diskBannerModel result; an empty hidden slot for null
// and on the desktop, which has the row. A low banner is one row (paintDiskBannerRow below); a critical one stays
// whole (design §3.7), with no button (nothing to dismiss, and no phone target for Health).
function paintDiskBanner(slot, model, phone) {
  if (!slot) return;
  if (!model) diskBannerOpen = false;
  if (!model || !phone) { slot.replaceChildren(); slot.hidden = true; return; }
  if (model.level !== "critical") { paintDiskBannerRow(slot, model); return; }
  diskBannerOpen = false; // a full disk paints the whole banner: the low one's disclosure starts closed when it returns
  const root = document.createElement("div");
  root.className = "banner is-needs hl-crit";
  root.setAttribute("role", "alert");
  const title = document.createElement("div");
  title.className = "banner-title";
  title.append(uiIcon("hard-drive", { size: 14 }), document.createTextNode(model.title));
  const body = document.createElement("p");
  body.className = "t-sm";
  body.textContent = model.body;
  root.append(title, body);
  slot.replaceChildren(root);
  slot.hidden = false;
}

// diskBannerNotice: the desktop row. The sentence gives the space left; which disk and why it matters is the tooltip.
function diskBannerNotice(model, report) {
  const crit = model.level === "critical";
  const free = hlBannerBytes(report.banner.free_bytes);
  return {
    key: model.level, tone: crit ? "red" : "amber", icon: "hard-drive", live: crit ? "alert" : "status",
    text: (crit ? "Disk almost full: " : "Disk low: ") + free + " left", tip: model.body,
    action: { label: "Open", aria: "Open Health", run: () => openSettings("health") },
    menu: model.dismissable ? [{ label: "Dismiss", run: () => { diskBannerDismissed = true; diskBannerSync(); } }] : [],
  };
}

// paintDiskBannerRow(slot, model): the phone's low-disk banner (screen-budget design §2.3): one row, the title as a disclosure
// button and Dismiss; the paragraph is in .banner-more, shown while the banner has .open. A tap on the title toggles .open and
// aria-expanded in place (no rebuild); the open state outlives a repaint (diskBannerOpen).
function paintDiskBannerRow(slot, model) {
  const root = document.createElement("div");
  root.className = "banner is-needs";
  root.setAttribute("role", "status");
  const row = document.createElement("div");
  row.className = "banner-row";
  const tog = document.createElement("button");
  tog.type = "button";
  tog.className = "banner-title banner-tog";
  tog.setAttribute("aria-controls", "disk-banner-more");
  tog.append(uiIcon("hard-drive", { size: 14 }), document.createTextNode(model.title));
  const sync = () => {
    root.classList.toggle("open", diskBannerOpen);
    tog.setAttribute("aria-expanded", diskBannerOpen ? "true" : "false");
  };
  tog.onclick = () => { diskBannerOpen = !diskBannerOpen; sync(); };
  sync();
  row.appendChild(tog);
  if (model.dismissable) {
    const x = document.createElement("button");
    x.type = "button";
    x.className = "btn btn-ghost btn-sm";
    x.textContent = "Dismiss";
    x.onclick = () => { diskBannerDismissed = true; diskBannerSync(); };
    row.appendChild(x);
  }
  const more = document.createElement("div");
  more.className = "banner-more";
  more.setAttribute("id", "disk-banner-more");
  const body = document.createElement("p");
  body.className = "t-sm";
  body.textContent = model.body;
  more.appendChild(body);
  root.append(row, more);
  slot.replaceChildren(root);
  slot.hidden = false;
}

// diskBannerSync: repaint from the last report. The banner is rebuilt only when what it says changes, so a screen
// reader hears it once, not every minute.
function diskBannerSync() {
  const slot = document.getElementById("disk-banner-slot");
  const phone = typeof mobileActive === "function" && mobileActive(window.innerWidth);
  const model = diskBannerModel(diskBannerReport, diskBannerDismissed);
  if (typeof noticeSet === "function") noticeSet("disk", model && !phone ? diskBannerNotice(model, diskBannerReport) : null);
  // The width side is part of the key: crossing the phone edge repaints (the buttons differ).
  const key = model ? (phone ? "p|" : "d|") + model.level + "|" + model.body : null;
  if (key === diskBannerKey) return;
  diskBannerKey = key;
  paintDiskBanner(slot, model, phone);
}

function diskBannerTick() {
  if (document.hidden) return;
  api("/api/health/disk").then((r) => {
    diskBannerReport = r;
    diskBannerSync();
  }).catch(() => { /* keep what the banner said; the system banner tells about a lost server */ });
}

// diskBannerStart: once, from app start-up. A second call is a no-op.
function diskBannerStart() {
  if (diskBannerTimer !== null) return;
  diskBannerTick();
  diskBannerTimer = setInterval(diskBannerTick, DISK_BANNER_POLL_MS);
  document.addEventListener("visibilitychange", () => { if (!document.hidden) diskBannerTick(); });
  // Crossing the phone breakpoint shows or clears it at once, from the last report.
  if (typeof mobileMediaQuery === "function" && window.matchMedia) {
    window.matchMedia(mobileMediaQuery()).addEventListener("change", diskBannerSync);
  }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { paintDiskBanner, diskBannerStart };
}
