"use strict";
// safetyhome.js: the one opener for each safety state's home (#424). Every other place that mentions a state (a toast, a row
// line, an ask dialog, a banner) links here instead of opening a panel of its own. Classic script: the helpers it calls are
// page globals from other files, looked up bare at call time; one that is missing makes the opener answer false, never throw.
const SAFETY_STATES = ["nothome", "flagged", "hostrun", "vmfolder", "mcp", "image"];

// shScroll: bring an element on the page into view when it is there.
function shScroll(el, block) {
  if (el && typeof el.scrollIntoView === "function") el.scrollIntoView({ block });
}

// shNeed: every helper named is a function (a script that did not load leaves a name undefined).
function shNeed(...fns) {
  return fns.every((f) => typeof f === "function");
}

// shPhone: the phone layout, read at click time so a window that crossed 700 px after the link was drawn still gets the right home.
function shPhone() {
  return typeof mobileActive === "function" && mobileActive(window.innerWidth);
}

// shNotHome: the project's Branches row (Settings tab on the desktop page, the editor on the phone).
async function shNotHome(profile) {
  if (typeof profile !== "string" || profile === "") return false;
  if (!shPhone() && shNeed(openSettings, pfvOnPage, pfvSwitch, pfvSetTab)) {
    openSettings("manage");
    if (pfvOnPage()) {
      // pfvSwitch runs the page's own unsaved-changes check; on "keep editing" the page stays on the other project.
      await pfvSwitch(profile);
      if (pfvState.name !== profile) return false;
      if (!pfvSetTab("settings")) return false; // false: an open block keeps its edits (the page nudges), so no scroll
      shScroll(document.querySelector(".pfv-nhome"), "center");
      return true;
    }
  }
  if (!shNeed(editProfile)) return false;
  if ((await editProfile(profile)) === false) return false;
  shScroll(document.getElementById("pf-nothome"), "center");
  return true;
}

// openSafetyHome: open the home of one safety state. ctx by state:
//   nothome {profile}  flagged {sel}  hostrun {profile, branch, of}  vmfolder {path, mode, from}  mcp {sid}  image {}
// Resolves true when a home opened, false when it did not (unknown state, a project that is gone, unsaved edits kept, a helper
// missing or throwing). Never throws: the caller's own line stays on screen.
async function openSafetyHome(state, ctx) {
  ctx = ctx || {};
  try {
    switch (state) {
      case "nothome":
        return await shNotHome(ctx.profile);
      case "flagged":
        if (!shNeed(openHandback)) return false;
        await openHandback(ctx.sel);
        return true;
      case "hostrun":
        if (!shNeed(openHandback)) return false;
        await openHandback({ profile: ctx.profile, branch: ctx.branch, of: ctx.of });
        return true;
      case "vmfolder": {
        if (globalThis.vmFoldersOn !== true) return false;
        if (typeof ctx.path !== "string" || ctx.path === "") {
          if (!shNeed(openSettings)) return false;
          openSettings("vmfolders");
          return true;
        }
        // With a path: the profile page's unsaved-changes question first (settingsLeave), so nothing opens under an unanswered one; then
        // Settings is opened here, always. openVMFoldersAdd only opens it when #vmfolders is hidden, and that panel stays un-hidden
        // after Settings is closed, so leaving it to openVMFoldersAdd built the card inside a closed dialog.
        if (!shNeed(openSettings, openVMFoldersAdd)) return false;
        if (typeof settingsLeave === "function") {
          const leave = settingsLeave("vmfolders");
          if (leave !== true && !(await leave)) return false;
        }
        openSettings("vmfolders");
        openVMFoldersAdd(ctx.path, ctx.mode || "rw", ctx.from || "");
        return true;
      }
      case "mcp": {
        if (!shPhone()) return shNeed(openPaneView) ? openPaneView(ctx.sid, "access") === true : false;
        if (!shNeed(openActionsSheet)) return false;
        const s = (typeof lastSessions !== "undefined" && lastSessions || []).find((x) => x.id === ctx.sid);
        if (!s) return false;
        openActionsSheet(s);
        return true;
      }
      case "image":
        if (!shNeed(imageBannerSync)) return false;
        if (typeof imageBannerUndismiss === "function") imageBannerUndismiss();
        imageBannerSync();
        // The desktop's row may be under "N more"; the phone's banner is in its slot.
        if (shPhone()) shScroll(document.getElementById("image-banner-slot"), "nearest");
        else if (shNeed(noticeReveal)) noticeReveal("image");
        return true;
      default:
        return false;
    }
  } catch (e) {
    return false;
  }
}

// safetyHomeLink: a ghost button that opens a state's home. The label is text (textContent), whatever it holds. A link inside
// an ask dialog closes that dialog first with outcome "cancel" (it ends and deletes nothing), then opens the home.
function safetyHomeLink(label, state, ctx, opts) {
  opts = opts || {};
  const b = document.createElement("button");
  b.type = "button";
  b.className = "btn btn-ghost btn-sm safety-home" + (opts.cls ? " " + opts.cls : "");
  b.textContent = label;
  b.title = opts.title || "";
  b.onclick = (e) => {
    if (e && typeof e.stopPropagation === "function") e.stopPropagation();
    const ask = opts.inAsk ? document.getElementById("ask-modal") : null;
    if (ask && typeof ask.close === "function") {
      // close() queues the dialog's close event as a later task. The home can ask its own question (unsaved edits) through this
      // same dialog, and the old event would answer that new question as a cancel, so the home opens from the close event.
      if (ask.open === false) openSafetyHome(state, ctx);
      else {
        ask.addEventListener("close", () => { openSafetyHome(state, ctx); }, { once: true });
        ask.close("cancel");
      }
      return;
    }
    openSafetyHome(state, ctx);
  };
  return b;
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { SAFETY_STATES, openSafetyHome, safetyHomeLink };
}
