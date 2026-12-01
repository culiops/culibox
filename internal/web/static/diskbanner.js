"use strict";

// The low-disk banner (#256, Part A): #disk-banner-slot under the system banner's, on every page. It polls
// GET /api/health/disk (statfs only, cached 30 s by the server) every 60 s while the browser tab is visible, and once
// at once when the tab comes back. What it says is diskBannerModel's (healthmodel.js); this file only paints it,
// every string as text. A low banner can be dismissed until the page reloads; a critical one cannot.
//
// Desktop only, like every banner in the sidebar's slots (sysbanner.js, store.js, vmapply.js): .banner is a
// desktop.css look, and the phone's layout is a later session's (spec §2).

const DISK_BANNER_POLL_MS = 60000;

let diskBannerTimer = null;
let diskBannerReport = null;
let diskBannerDismissed = false;
let diskBannerKey = null;

// paintDiskBanner(slot, model): the banner for a diskBannerModel result, or an empty hidden slot for null.
function paintDiskBanner(slot, model) {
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
  const open = document.createElement("button");
  open.type = "button";
  open.className = "btn btn-sm";
  open.textContent = "Open Health";
  open.onclick = () => openSettings("health");
  acts.appendChild(open);
  if (model.dismissable) {
    const x = document.createElement("button");
    x.type = "button";
    x.className = "btn btn-ghost btn-sm";
    x.textContent = "Dismiss";
    x.onclick = () => { diskBannerDismissed = true; diskBannerSync(); };
    acts.appendChild(x);
  }
  root.append(title, body, acts);
  slot.replaceChildren(root);
  slot.hidden = false;
}

// diskBannerSync: repaint from the last report. The banner is rebuilt only when what it says changes, so a screen
// reader hears it once, not every minute.
function diskBannerSync() {
  const slot = document.getElementById("disk-banner-slot");
  const phone = typeof mobileActive === "function" && mobileActive(window.innerWidth);
  const model = phone ? null : diskBannerModel(diskBannerReport, diskBannerDismissed);
  const key = model ? model.level + "|" + model.body : null;
  if (key === diskBannerKey) return;
  diskBannerKey = key;
  paintDiskBanner(slot, model);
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
