"use strict";

// The system banner (UI plan 7, #177; DD§A8 M8.6/6b/6c, §B1): at most ONE system notice, the first row of the
// sidebar's list (sidenotices.js), for the first of signed out, can't reach, paused, updated (R19). What it says and
// when is sysBannerModel (notifymodel.js, pure); this file only turns it into a row. The store row (store.js) is its
// own and signed out hides it; sysBannerSync only asks it to repaint and gives the rail its input.
//
// Desktop only: there is no row while mobileActive(). The row is built once per kind (the model's key) and only its
// second line moves between polls (the age), so a screen reader hears it once, not every 3 s.
//
// It also marks the list: while the model says `stale` (signed out or can't reach) #sessions wears
// `sess-stale` and the CSS draws hollow dots, muted names and no amber (R17). Groups and order are untouched.
//
// The collapsed rail has no room for a row: it shows ONE 32 px marker above its list (sysRailMarkerModel /
// sysRailMarkerEl, called by renderRail48), named and titled with the notice's title, that opens the sidebar.

let sysBannerRailKey = null;

// The banner `sys` says now, or null. Reads app.js's `sys` and bugreport.js's versionLabel at call time.
function sysBannerCurrent() {
  if (typeof mobileActive === "function" && mobileActive(window.innerWidth)) return null;
  return sysBannerModel(sys, Date.now(), typeof versionLabel === "function" ? versionLabel : null);
}

function sysBannerAct(id) {
  if (id === "retry") refreshSessions();
  else if (id === "signin") window.location.href = "/login?reason=expired";
  else if (id === "reload") window.location.reload(); // only ever from the button, never automatic
}

// sysBannerRow: the model as a row. "Updated" alone can be dismissed, from the row's menu.
function sysBannerRow(model) {
  const a = model.actions[0];
  return {
    key: model.key, tone: "plain", icon: iconOf(ICON_SYS_BANNER, model.kind) || "refresh-cw",
    text: model.title, second: model.body, quiet: model.kind === "unreachable", live: "status",
    action: a ? { label: a.label, act: a.id, run: () => sysBannerAct(a.id) } : null,
    menu: model.dismiss ? [{ label: "Hide until the next update", run: () => { sys.dismissedVersion = sys.version || ""; sysBannerSync(); } }] : [],
  };
}

// sysBannerSync: cheap (one model call), run on every session poll, the 30 s tick, a 401, a visibility change.
function sysBannerSync() {
  const model = sysBannerCurrent();
  const list = document.getElementById("sessions");
  const stale = !!(model && model.stale);
  if (list) list.classList.toggle("sess-stale", stale);
  // The collapsed rail's dots go stale with the list (R17): same class, same toggle.
  const rail = document.getElementById("rail48");
  if (rail) rail.classList.toggle("sess-stale", stale);
  if (typeof noticeSet === "function") noticeSet("system", model ? sysBannerRow(model) : null);
  const key = model ? model.key : null;
  // The rail's marker follows the same model, then the store's; renderRail48 skips an unchanged rail.
  // The store row repaints on the same beats: a poll moves its count, a 401 hides it.
  if (typeof paintStoreBanner === "function") paintStoreBanner();
  if (typeof paintVMApplyBanner === "function") paintVMApplyBanner();
  const sr = typeof storeRailBanner === "function" ? storeRailBanner() : null;
  const vr = typeof vmApplyRailBanner === "function" ? vmApplyRailBanner() : null;
  const rk = (key || "") + "|" + (sr ? "store" : "") + "|" + (vr ? vr.title : "");
  if (rk !== sysBannerRailKey) {
    sysBannerRailKey = rk;
    if (typeof renderRail48 === "function") renderRail48();
  }
}

// sysBannerFocusSignIn: a store strip's Unlock… while signed out (R23) has no field to reach; it lands on the
// signed-out row's "Sign in again" button instead. False when that row is not drawn.
function sysBannerFocusSignIn() {
  const row = typeof noticeEl === "function" ? noticeEl("system") : null;
  const b = row ? row.querySelector('[data-act="signin"]') : null;
  if (!b) return false;
  b.focus();
  return true;
}

// The rail marker's model: the first banner in display order (the system one, else the store's, R19).
function sysRailMarkerModel() {
  return railMarkerModel(sysBannerCurrent(), typeof storeRailBanner === "function" ? storeRailBanner() : null,
    typeof vmApplyRailBanner === "function" ? vmApplyRailBanner() : null);
}

function sysRailMarkerEl(marker) {
  const b = document.createElement("button");
  b.type = "button";
  b.className = "ri ri-banner";
  b.setAttribute("aria-label", marker.title);
  b.title = marker.title;
  const d = document.createElement("span");
  d.className = marker.tone === "amber" ? "dot dot-needs" : "dot dot-detached";
  d.setAttribute("aria-hidden", "true");
  b.appendChild(d);
  b.onclick = () => toggleSidebar();
  return b;
}
