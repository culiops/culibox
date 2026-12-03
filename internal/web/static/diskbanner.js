"use strict";

// The low-disk banner (#256, Part A): #disk-banner-slot under the system banner's, on every page. It polls
// GET /api/health/disk (statfs only, cached 30 s by the server) every 60 s while the browser tab is visible, and once
// at once when the tab comes back. What it says is diskBannerModel's (healthmodel.js); this file only paints it,
// every string as text. A low banner can be dismissed until the page reloads; a critical one cannot.
//
// On the phone it is the same banner in the same slot (the Sessions and Files screens show the sidebar; Terminal does
// not), without "Open Health": Settings > Health has no phone target (phone-kit spec §6.4). A full disk already broke a
// host, so it is a safety warning, not a desktop nicety. The disk report comes from the one poll above: the phone has no
// poll of its own, and crossing the phone edge repaints from the last report.

const DISK_BANNER_POLL_MS = 60000;

let diskBannerTimer = null;
let diskBannerReport = null;
let diskBannerDismissed = false;
let diskBannerKey = null;

// paintDiskBanner(slot, model, phone): the banner for a diskBannerModel result, or an empty hidden slot for null. On the
// phone there is no Open Health button (it has no phone target); Dismiss stays for a low banner.
function paintDiskBanner(slot, model, phone) {
  if (!slot) return;
  if (!model) { slot.replaceChildren(); slot.hidden = true; return; }
  const crit = model.level === "critical";
  const root = document.createElement("div");
  root.className = "banner is-needs" + (crit ? " hl-crit" : "");
  root.setAttribute("role", crit ? "alert" : "status");
  const title = document.createElement("div");
  title.className = "banner-title";
  title.append(uiIcon("hard-drive", { size: 14 }), document.createTextNode(model.title));
  const body = document.createElement("p");
  body.className = "t-sm";
  body.textContent = model.body;
  const acts = document.createElement("div");
  acts.className = "banner-acts";
  if (!phone) {
    const open = document.createElement("button");
    open.type = "button";
    open.className = "btn btn-sm";
    open.textContent = "Open Health";
    open.onclick = () => openSettings("health");
    acts.appendChild(open);
  }
  if (model.dismissable) {
    const x = document.createElement("button");
    x.type = "button";
    x.className = "btn btn-ghost btn-sm";
    x.textContent = "Dismiss";
    x.onclick = () => { diskBannerDismissed = true; diskBannerSync(); };
    acts.appendChild(x);
  }
  root.append(title, body);
  if (acts.children.length) root.appendChild(acts);
  slot.replaceChildren(root);
  slot.hidden = false;
}

// diskBannerSync: repaint from the last report. The banner is rebuilt only when what it says changes, so a screen
// reader hears it once, not every minute.
function diskBannerSync() {
  const slot = document.getElementById("disk-banner-slot");
  const phone = typeof mobileActive === "function" && mobileActive(window.innerWidth);
  const model = diskBannerModel(diskBannerReport, diskBannerDismissed);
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
