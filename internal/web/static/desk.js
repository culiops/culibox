"use strict";

// Desk (#397, spec 3, 6.1-6.5, 8.2): the button that starts a session at Desk (or at the profile chosen for one click), the notices
// it opens when Desk is not ready, and the setting of what the button starts ("One-click starts" at the top of the phone's
// Settings › Projects, the "Desk button" row of Desk's page on the desktop).
//
// deskClick is the single entry point of every Desk button (sidebar, rail, phone, Welcome, palette). It asks oneClickPlan
// (oneclick.js) what to do, and spawns directly only when the plan says "spawn"; anything else goes to the New session dialog, to a
// notice, or to a toast. No confirmation is written here: the dialog keeps its own.
//
// Classic script, loaded after oneclick.js and before app.js. The names are dk-prefixed (deskshell.js already owns desk* names for
// the desktop shell). The pure rules come first and are exported for node; the page part reads app.js's names (api, profiles,
// spawnSession, ...) by bare name at call time, after every script has loaded. A top-level const of another classic script is not a
// globalThis property, so nothing here reads one through globalThis.

const DK_LOCKED_NOTE = "Desk's folder and credentials are fixed; the other changes are kept.";
// The tier (runtime, box_only) is not here: Desk runs boxed by default and the user may run it on the host (desk.LockedFields).
const DK_LOCKED_DEFAULT = ["default_cwd", "clone_of", "aws", "aws_connections", "github", "tokens", "secrets"];
// The profile page's blocks that edit only locked fields (profileedit.js PFE_FIELD_BLOCK names the same fields per block). secrets
// lives in Advanced next to editable fields: that block stays open and its "+ Add secret" is closed instead.
const DK_BLOCK_FIELDS = {
  runs: ["runtime", "box_only"],
  workspace: ["default_cwd", "clone_of"],
  cloud: ["aws", "aws_connections", "github", "tokens"],
};
// The phone form's containers of those fields (index.html, #manage .ped).
const DK_PHONE_FIELD_IDS = [
  ["runtime", "pf-runtime-col"], ["default_cwd", "pf-cwd-col"], ["clone_of", "pf-mode-block"], ["clone_of", "pf-copy-block"],
  ["aws_connections", "pf-awsc-block"], ["aws", "pf-aws-block"], ["github", "pf-gh-block"], ["tokens", "pf-st-block"],
];
const DK_CREATE_TEXT = "Desk is a folder CuliBox makes for notes and its guides: {path}. CuliBox will create it and start a boxed session there with no credentials.";
// Desk set to Host (its tier is the user's): after the create the Desk click opens New session (oneClickPlan), never a direct start.
const DK_CREATE_TEXT_HOST = "Desk is a folder CuliBox makes for notes and its guides: {path}. CuliBox will create it, then open New session for a session on this machine, which is not contained. It has no credentials.";
const DK_VM_RESTART = "This restarts the box VM.";
const DK_SEL_NAME = "What the Desk button starts";
const DK_SEL_ID = "pfv-oneclick-sel"; // the select on Desk's page
const DK_AGAIN_ID = "pfv-oneclick-again"; // its Try again
const DK_FOREIGN_PATH_LABEL = "Choose another folder for Desk";

// The one-time notice of a Desk profile not called desk (spec 6.1: the user already had a desk profile), said once per name.
const DK_NAME_SEEN_KEY = "agent-box:deskNameSeen:";

const dkText = (v) => (typeof v === "string" ? v.trim() : "");
// The words of oneclick.js ocGone: desktop says where the setting is there.
const dkGone = (name, desktop) => "One-click start " + (dkText(name) || "(unnamed)") + " no longer exists; choose one " +
  (desktop === true ? "on Desk's page in Settings › Projects" : "in Settings › Projects");
const dkShortDefault = (p) => (typeof shortPath === "function" ? shortPath(p) : p);

// dkButtonModel: what every Desk button shows.
//   o.desk      GET /api/desk ({path, state, reason, profile, one_click_profile, needs_vm_restart}), null when there is no Desk on
//               this server or it has not answered yet
//   o.profiles  /api/profiles
//   o.meta      {metaLoaded, boxRuntime, boxUnavailableReason, boxNextStep}: the page's box globals
//   o.short     a path shortener (~/...)
//   o.desktop   the desktop layout is up (where a deleted one-click profile's words send the user)
// -> {shown, disabled, label, title, gated, isDesk, name}
function dkButtonModel(o) {
  const x = o || {};
  const desk = x.desk && typeof x.desk === "object" ? x.desk : null;
  const short = typeof x.short === "function" ? x.short : dkShortDefault;
  if (!desk) return { shown: false, disabled: true, label: "Desk", title: "", gated: false, isDesk: true, name: "" };
  const deskName = dkText(desk.profile);
  // No Desk profile (no Claude agent configured): shown, disabled, with the server's reason (spec 6.1).
  if (!deskName) return { shown: true, disabled: true, label: "Desk", title: dkText(desk.reason) || "Desk is not available.", gated: false, isDesk: true, name: "" };
  const name = dkText(desk.one_click_profile) || deskName;
  const isDesk = name === deskName;
  const list = Array.isArray(x.profiles) ? x.profiles : [];
  const p = list.find((q) => q && q.name === name) || null;
  let title;
  let tier = "";
  if (isDesk) {
    // Desk's tier is the user's (box by default): a Desk set to Host says so, and no box layer does not grey it out.
    tier = (p && dkText(p.runtime)) || "box";
    title = "Start a session at Desk (" + short(dkText(desk.path)) + (tier === "host" ? ", host" : "") + ")";
  } else if (!p) {
    return { shown: true, disabled: false, label: name, title: dkGone(name, x.desktop), gated: false, isDesk: false, name };
  } else {
    tier = dkText(p.runtime) || "box";
    const folder = dkText(p.default_cwd);
    title = "Start a session with " + name + " (" + (folder ? short(folder) : "no folder set") + ", " + tier + ")";
  }
  // No box layer (spec 6.5): the button says why before the click; the click says it again in a toast.
  const m = x.meta || {};
  const gated = tier === "box" && m.metaLoaded === true && !dkText(m.boxRuntime);
  if (gated) {
    const why = dkText(m.boxUnavailableReason);
    const line = (why ? "Boxes are unavailable on this machine: " + why + "." : "Boxes are unavailable on this machine.") + (dkText(m.boxNextStep) ? " " + dkText(m.boxNextStep) : "");
    title += "\n" + line;
  }
  return { shown: true, disabled: false, label: isDesk ? "Desk" : name, title, gated, isDesk, name };
}

// dkNameNotice: the one-time toast for a Desk profile whose name is not "desk" (a user profile already had it: desk-culibox, ...).
// store is localStorage (or a stand-in with getItem/setItem); the name is marked seen there as the text is returned, so the next call
// says nothing. "" when the name is desk, absent, or already seen. A store that cannot be read or written says nothing: once is better
// than on every click.
function dkNameNotice(desk, store) {
  const name = dkText(desk && desk.profile);
  if (!name || name === "desk" || !store) return "";
  const key = DK_NAME_SEEN_KEY + name;
  try {
    if (store.getItem(key)) return "";
    store.setItem(key, "1");
  } catch (_) {
    return "";
  }
  return "You already had a project named desk, so CuliBox's Desk project is called " + name + ".";
}

// dkStartLabel: the words of a Desk command that is not the button itself (Welcome, the palette).
function dkStartLabel(m) {
  return m && m.label && m.label !== "Desk" ? "Start " + m.label : "Start at Desk";
}

// dkWelcomeModel: Welcome step 1's primary (spec 6.4), or null when there is no Desk button. guides: the guides folder, only for a
// Desk that is CuliBox's (it is written at create).
function dkWelcomeModel(m, desk, short) {
  if (!m || !m.shown) return null;
  const sh = typeof short === "function" ? short : dkShortDefault;
  const path = desk && desk.state === "ours" ? dkText(desk.path) : "";
  return { label: dkStartLabel(m), title: m.title, disabled: !!m.disabled, guides: path ? sh(path) + "/guides" : "" };
}

// dkRoute: where a oneClickPlan answer goes. "spawn" | "dialog" | "create" | "repair" | "foreign" (the not-ours notice) | "gone" (the
// one-click profile was deleted: a toast, then New session) | "refuse" (a toast). The plan refuses a foreign Desk with Desk's own
// reason; the box gate refuses first with its own, which stays a toast.
function dkRoute(plan, desk, isDesk) {
  const p = plan || {};
  switch (p.action) {
    case "spawn": case "create": case "repair": return p.action;
    case "dialog": return p.prefill ? "dialog" : "gone";
    case "refuse": {
      if (isDesk && desk && desk.state === "foreign") {
        const own = dkText(desk.reason) || "The Desk folder was not made by CuliBox.";
        if (dkText(p.reason) === own) return "foreign";
      }
      return "refuse";
    }
  }
  return "refuse";
}

// dkNoticeKind: the notice a desk_not_ready answers with, from a fresh GET /api/desk; "" when Desk is ready after all.
function dkNoticeKind(desk) {
  const st = desk && desk.state;
  if (st === "absent") return "create";
  if (st === "foreign") return "foreign";
  if (st === "invalid") return "repair";
  return "";
}

// dkFolderToMake: path is Desk's folder and CuliBox has not made it yet: Start opens the create notice, so New session does not call
// it missing (app.js spawnFolderLine).
function dkFolderToMake(desk, path) {
  return dkNoticeKind(desk) === "create" && dkText(desk.path) !== "" && desk.path === path;
}

// dkNoticeModel: the notice's words (spec 8.2, 5.3). o.mac: the server has VM folders (macOS), so another folder may need a VM restart.
function dkNoticeModel(kind, desk, o) {
  const x = o || {};
  const short = typeof x.short === "function" ? x.short : dkShortDefault;
  const d = desk || {};
  const restart = d.needs_vm_restart === true;
  const host = x.host === true; // Desk's profile runs on the host: the notice opens New session, it starts nothing itself
  if (kind === "foreign") {
    const reason = dkText(d.reason) || "The Desk folder was not made by CuliBox.";
    const tail = x.mac === true ? " If that folder is not shared with the box VM yet, this restarts the box VM." : "";
    return {
      title: "Desk's folder is not CuliBox's", text: reason + " CuliBox will not touch it. Choose another folder, and CuliBox will create Desk there and " +
        (host ? "open New session for a session on this machine, which is not contained. It has no credentials." : "start a boxed session with no credentials.") + tail,
      pathField: true, pathLabel: DK_FOREIGN_PATH_LABEL, primary: host ? "Create and continue" : "Create and start",
    };
  }
  if (kind === "repair") {
    return {
      title: "Repair Desk", text: (dkText(d.reason) || "Desk's ownership mark is damaged.") + " Repair writes a new ownership mark in the folder and changes nothing else, then " + (host ? "opens New session." : "starts the session."),
      pathField: false, pathLabel: "", primary: host ? "Repair and continue" : "Repair and start",
    };
  }
  return {
    title: "Create Desk", text: (host ? DK_CREATE_TEXT_HOST : DK_CREATE_TEXT).replace("{path}", short(dkText(d.path))) + (restart ? " " + DK_VM_RESTART : ""),
    pathField: false, pathLabel: "", primary: host ? "Create and continue" : "Create and start",
  };
}

// dkSpawnErrKind: what a refused POST /api/sessions of a direct spawn does. "notice": Desk is not ready (the create, not-ours or
// repair notice); "guides": Desk's guides could not be made (a toast with the server's sentence); "dialog": a refusal the New session
// dialog handles at its own step (needs_copy, no box, locked store, VM not shared or restarting, a refused folder); "toast" otherwise.
function dkSpawnErrKind(e) {
  const s = e && e.status, c = e && e.code;
  if (s === 409 && c === "desk_not_ready") return "notice";
  if (s === 500 && c === "desk_guides") return "guides";
  if (s === 423) return "dialog";
  if (s === 400 && ["needs_copy", "box_unavailable", "not_shared", "box_owned", "unboxable_workspace", "account_no_token", "bin_not_found", "desk_guides_workspace"].includes(c)) return "dialog";
  if (s === 503 && (c === "vm_restarting" || c === "store_unavailable")) return "dialog";
  return "toast";
}

// dkReadFailText: the toast of a click whose GET /api/desk failed.
function dkReadFailText(e) {
  return "Could not read Desk: " + ((e && e.message) || "no answer") + ". Try again.";
}

// dkRestartNamed: a restart refusal whose message the restart toast shows as it is. desk_busy (#404: a boxed and a Host session
// on overlapping folders of Desk at once) and desk_git are 409 too, and the row is ended, so the generic "only an ended session" line would be false.
function dkRestartNamed(status, code) {
  return (status === 409 && ["desk_not_ready", "desk_busy", "desk_git"].includes(code)) || (status === 500 && code === "desk_guides");
}

// dkOneClickModel: the select of what the Desk button starts (spec 6.2): every profile, Desk's first, on the effective value; a value
// that names a deleted profile is kept as its own option and the gap is said. o.here: it is drawn on Desk's page (the desktop).
function dkOneClickModel(o) {
  const x = o || {};
  const desk = x.desk || {};
  const deskName = dkText(desk.profile);
  const list = (Array.isArray(x.profiles) ? x.profiles : []).filter((p) => p && typeof p.name === "string" && p.name !== "");
  const names = list.map((p) => p.name);
  const ordered = deskName && names.includes(deskName) ? [deskName, ...names.filter((n) => n !== deskName)] : names;
  const options = ordered.map((n) => ({ value: n, label: n === deskName ? n + " (Desk)" : n }));
  const value = dkText(desk.one_click_profile) || deskName;
  let gap = "";
  if (value && !names.includes(value)) {
    options.push({ value, label: value + " (deleted)", disabled: true });
    gap = x.here === true ? "One-click start " + value + " no longer exists; choose another" : dkGone(value);
  }
  return { options, value, gap, deskName };
}

// dkOneClickBody: the PUT body for a choice; Desk's own profile is stored as "" (it follows Desk's name).
function dkOneClickBody(choice, desk) {
  const c = dkText(choice);
  return { profile: desk && c === dkText(desk.profile) ? "" : c };
}

// dkPutOneClick: PUT /api/desk/one-click through the page's api(); resolves to the new GET /api/desk.
function dkPutOneClick(api, body) {
  return api("/api/desk/one-click", { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
}

// dkOneClickRow: the setting's row: a label, the select, and the gap line. onPick(body) saves (a promise); the select is disabled
// while it runs. here: on Desk's page, whose row has the label already: the select says its name to a screen reader only.
function dkOneClickRow(doc, m, onPick, here) {
  const row = doc.createElement("div");
  row.className = "desk-oneclick";
  const id = here === true ? DK_SEL_ID : "desk-oneclick-" + Math.random().toString(36).slice(2, 8);
  const lab = doc.createElement("label");
  lab.className = "desk-oneclick-lab";
  lab.textContent = "One-click starts";
  lab.setAttribute("for", id);
  const sel = doc.createElement("select");
  // fld is the phone form's field, pfv-ctl pfv-select the profile page's (each look is scoped to its own screen).
  sel.className = "fld pfv-ctl pfv-select desk-oneclick-sel";
  sel.id = id;
  sel.setAttribute("title", DK_SEL_NAME);
  for (const o of m.options) {
    const opt = doc.createElement("option");
    opt.value = o.value;
    opt.textContent = o.label;
    if (o.value === m.value) opt.selected = true;
    if (o.disabled === true) opt.disabled = true; // shown so the gap is visible, never picked again
    sel.appendChild(opt);
  }
  sel.value = m.value;
  const hint = doc.createElement("p");
  hint.className = "desk-oneclick-gap";
  hint.textContent = m.gap;
  hint.hidden = m.gap === "";
  sel.addEventListener("change", () => {
    sel.disabled = true;
    Promise.resolve(onPick(dkOneClickBody(sel.value, { profile: m.deskName || "" })))
      .catch(() => {})
      .then(() => { sel.disabled = false; });
  });
  if (here === true) {
    sel.setAttribute("aria-label", DK_SEL_NAME);
    row.append(sel, hint);
  } else row.append(lab, sel, hint);
  return row;
}

// dkLockModel: a locked built-in (Desk): its locked fields and the sentence; null for any other profile.
function dkLockModel(view) {
  if (!view || view.desk !== true) return null;
  const locked = new Set(Array.isArray(view.locked) && view.locked.length ? view.locked : DK_LOCKED_DEFAULT);
  return { locked, note: DK_LOCKED_NOTE };
}

// dkBlockLocked: the profile page's block edits only fields Desk fixes.
function dkBlockLocked(view, id) {
  const m = dkLockModel(view);
  const fields = DK_BLOCK_FIELDS[id];
  return !!m && !!fields && fields.some((f) => m.locked.has(f));
}

// dkPhoneLockIds: the phone form's containers whose controls Desk fixes.
function dkPhoneLockIds(view) {
  const m = dkLockModel(view);
  if (!m) return [];
  return DK_PHONE_FIELD_IDS.filter(([f]) => m.locked.has(f)).map(([, id]) => id);
}

// dkPhoneLock: disable the phone form's locked controls (after syncEditorActions' own pass, which re-enables everything). byId is
// document.getElementById. Querying one tag at a time works on a real NodeList and on the test DOM alike.
function dkPhoneLock(byId, view) {
  const m = dkLockModel(view);
  if (!m) return;
  const off = (n) => { n.disabled = true; if (n.classList) n.classList.add("off"); };
  const inside = (el) => { for (const t of ["input", "select", "textarea", "button"]) Array.from(el.querySelectorAll(t)).forEach(off); };
  for (const id of dkPhoneLockIds(view)) {
    const el = byId(id);
    if (el) inside(el);
  }
  if (m.locked.has("secrets")) {
    const add = byId("pf-secret-add");
    if (add) off(add);
    const rows = byId("pf-env-rows");
    if (rows) Array.from(rows.querySelectorAll(".kvrow")).filter((r) => r.classList.contains("ref")).forEach(inside);
  }
}

// dkProfileRemove: the profile menu's destructive item. Desk has no Delete: Reset drops the override (DELETE on the profile).
function dkProfileRemove(view) {
  return view && view.desk === true ? { label: "Reset to default…", reset: true } : { label: "Delete…", reset: false };
}

// dkResetOutcome: what a refused Reset says. desk_builtin is a Desk with no stored changes: nothing to drop, which is information
// (a plain toast), not an error.
function dkResetOutcome(e) {
  if (e && e.status === 409 && e.code === "desk_builtin") return { info: true, text: "Desk has no changes to reset." };
  return { info: false, text: "Reset failed: " + ((e && e.message) || "unknown error") };
}

// ---- the page (browser only) ------------------------------------------------------------------------------------------------------

// dkResetAsk: the confirm before a Reset (askConfirm, shell.js).
function dkResetAsk(name) {
  return askConfirm({
    title: "Reset Desk",
    body: 'Reset the project "' + name + '" to its defaults? Your changes to it (tier, model, effort, account, permission mode, network and readable folders) are dropped, so it runs in a box again. Its folder and credentials never change. Running sessions are unaffected.',
    confirmLabel: "Reset",
    danger: true,
  });
}

// dkResetProfile: drop Desk's stored override (DELETE on the profile, which the server answers 409 desk_builtin when there is none).
// Resolves to null when not confirmed, "" when done or there was nothing to drop (said in a toast), else the error line to show.
async function dkResetProfile(name, doc) {
  if (!(await dkResetAsk(name))) return null;
  try {
    await api(deletePath(name, doc), { method: "DELETE" });
  } catch (e) {
    const out = dkResetOutcome(e);
    if (!out.info) return out.text;
    showToast(out.text);
    return "";
  }
  await loadProfiles(false);
  return "";
}

let dkDesk = null;     // the last GET /api/desk; null while there is none
let dkReadFailed = false; // the last GET /api/desk failed (not a 404: a server without Desk)
let dkReady = false;   // dkInit has run: app.js's names are all declared, so painting may read them
let dkClickBusy = false;
let dkNotice = null;   // {kind, desk} of the open notice

// dkModelNow: the button model from what the page holds.
function dkModelNow() {
  return dkButtonModel({
    desk: dkDesk,
    profiles: typeof profiles !== "undefined" && Array.isArray(profiles) ? profiles : [],
    meta: { metaLoaded, boxRuntime, boxUnavailableReason, boxNextStep },
    desktop: dkDesktop(),
  });
}

function dkDesktop() {
  return typeof drawerDesktop === "function" && drawerDesktop() === true;
}

// dkWelcome: Welcome's model now (app.js emptyFirstEl), null without a Desk button.
function dkWelcome() {
  return dkWelcomeModel(dkModelNow(), dkDesk);
}

// dkRefresh: GET /api/desk, then every Desk surface repaints. A server without Desk answers 404: no button. Resolves false when
// Desk could not be read (the page keeps what it had); o.loud: a click is waiting on it, so the failure is said in a toast.
async function dkRefresh(o) {
  let ok = true;
  try {
    dkDesk = await api("/api/desk");
  } catch (e) {
    if (e && e.status === 404) dkDesk = null;
    else {
      ok = false;
      if (o && o.loud) showToast(dkReadFailText(e), { error: true });
    }
  }
  dkReadFailed = !ok;
  if (ok && dkDesk) dkSayName();
  dkPaint();
  return ok;
}

// dkSayName: the one-time toast of a Desk profile not called desk (dkNameNotice), after a read of /api/desk.
function dkSayName() {
  let store = null;
  try { store = typeof localStorage !== "undefined" ? localStorage : null; } catch (_) { store = null; }
  const note = dkNameNotice(dkDesk, store);
  if (note) showToast(note);
}

// dkPaintButton: one button from the model. A disabled Desk keeps its reason hoverable (aria-disabled, the click explains).
function dkPaintButton(el, m, label) {
  if (!el) return;
  el.hidden = !m.shown;
  // The sidebar's button keeps its glyph (shown alone in a narrow sidebar) and puts the word in its own span. Not while the
  // click's "Starting…" is on it (withPending puts the button's own nodes back when the click ends).
  const word = el.querySelector(".desk-lbl");
  if (el.getAttribute("aria-busy") === "true") { /* the pending label stays */ }
  else if (word) word.textContent = label;
  else el.textContent = label;
  el.title = m.title;
  el.setAttribute("aria-label", m.title.split("\n")[0] || label);
  if (m.disabled) el.setAttribute("aria-disabled", "true");
  else el.removeAttribute("aria-disabled");
  el.classList.toggle("desk-gated", m.gated === true);
}

// dkPaint: the sidebar's and the phone's buttons, the rail, Welcome and an open Settings › Projects.
function dkPaint() {
  if (!dkReady) return;
  const m = dkModelNow();
  dkPaintButton(document.getElementById("side-desk"), m, m.label);
  dkPaintButton(document.getElementById("desk-go-mobile"), m, m.label);
  if (typeof renderRail48 === "function") renderRail48();
  if (typeof refreshEmptyState === "function") refreshEmptyState();
  dkPaintSettings();
}

// dkPaintSettings: the setting: "One-click starts" at the top of the phone's Settings › Projects, and the "Desk button" row of Desk's
// page. Rebuilt only when what it shows changed, so an open select is never replaced under the pointer.
function dkPaintSettings() {
  for (const slot of [document.getElementById("pf-oneclick"), document.getElementById("pfv-oneclick")]) if (slot) dkFillSlot(slot);
}

// dkFillSlot: one slot of the setting, from the Desk the page holds; the phone's is empty and hidden without a Desk profile, the one on
// Desk's page says that it is being read or could not be.
function dkFillSlot(slot) {
  const here = slot.id === "pfv-oneclick";
  const m = dkReady && dkDesk && dkText(dkDesk.profile) ? dkOneClickModel({ desk: dkDesk, profiles: typeof profiles !== "undefined" ? profiles : [], here }) : null;
  if (!m && !here) { slot.replaceChildren(); slot.hidden = true; slot.dataset.key = ""; return slot; }
  const key = m ? JSON.stringify([m.options, m.value, m.gap]) : dkReadFailed ? "failed" : "reading";
  if (slot.dataset.key === key && slot.children.length) return slot;
  slot.dataset.key = key;
  slot.hidden = false;
  if (m) slot.replaceChildren(dkOneClickRow(document, m, dkSaveOneClick, here));
  else slot.replaceChildren(...dkUnreadRow(dkReadFailed));
  return slot;
}

// dkUnreadRow: Desk's row while there is no Desk to show. A failed read is never drawn as a choice.
function dkUnreadRow(failed) {
  const p = document.createElement("p");
  p.className = failed ? "pfv-main pfv-red" : "pfv-main";
  p.textContent = failed ? "Could not read what it starts." : "Reading…";
  if (!failed) return [p];
  const again = document.createElement("button");
  again.type = "button";
  again.id = DK_AGAIN_ID;
  again.className = "pfv-link";
  again.textContent = "Try again";
  again.onclick = async () => {
    const was = document.activeElement;
    dkReadFailed = false; // it is being read: the row says so, and there is no second button to press
    dkPaintSettings();
    await dkRefresh({ loud: true });
    if (was === again) dkKeepFocus(was);
  };
  return [p, again];
}

// dkKeepFocus: Desk's row was drawn again under the keyboard: focus goes to its select (or Try again), unless the user has moved on.
function dkKeepFocus(was) {
  const el = document.getElementById(DK_SEL_ID) || document.getElementById(DK_AGAIN_ID), cur = document.activeElement;
  if (el && (!cur || cur === was || cur === document.body)) el.focus();
}

// dkOneClickSlot: a new slot for Desk's page, which draws its page afresh (profilepage.js pfvRender).
function dkOneClickSlot() {
  const slot = document.createElement("div");
  slot.id = "pfv-oneclick";
  slot.className = "desk-oneclick-slot";
  return dkFillSlot(slot);
}

async function dkSaveOneClick(body) {
  // The row is drawn again with the answer: a keyboard user on Desk's page stays on the select.
  const at = document.getElementById("pfv-oneclick"), was = document.activeElement;
  const held = !!at && !!was && at.contains(was);
  try {
    dkDesk = await dkPutOneClick(api, body);
    showToast(body.profile ? "The Desk button now starts " + body.profile + "." : "The Desk button starts Desk again.");
  } catch (e) {
    showToast("Could not change the one-click project: " + e.message, { error: true });
  }
  for (const slot of [document.getElementById("pf-oneclick"), document.getElementById("pfv-oneclick")]) if (slot) slot.dataset.key = "";
  dkPaint();
  if (held) dkKeepFocus(was);
}

// dkStoreLocked: the credential store is set up and locked (store.js storeState), the dialog's own test.
function dkStoreLocked() {
  return typeof storeState !== "undefined" && spawnStoreLocked({ store: storeState });
}

// dkRead: what a direct start is planned from (dkPlanFor), read again: Desk, the projects and the box fields. {desk, profiles}: false for
// one that could not be read; the page then still has the older copy.
async function dkRead(o) {
  const [desk, list] = await Promise.all([dkRefresh(o), loadProfiles(false), refreshBoxMeta()]);
  return { desk, profiles: list === true };
}

// dkPlanFor: may a session of this project start directly, from what the page holds now (dkRead first)? oneClickPlan decides.
async function dkPlanFor(name) {
  const desk = dkDesk;
  const profile = profiles.find((p) => p.name === name) || null;
  const isDesk = !!profile && profile.desk === true;
  const folder = profile ? (isDesk ? dkText(desk && desk.path) : dkText(profile.default_cwd)) : "";
  let check = null;
  // Desk's folder is asked about only once it is CuliBox's: before that the plan answers with a notice and never reads the check.
  if (profile && folder && (!isDesk || desk.state === "ours")) {
    try { check = await api("/api/workspace/check?path=" + encodeURIComponent(folder) + "&profile=" + encodeURIComponent(name)); } catch (_) { check = null; }
  }
  const meta = metaLoaded ? { box_runtime: boxRuntime, box_unavailable_reason: boxUnavailableReason, box_daemon_reason: boxDaemonReason, box_next_step: boxNextStep } : null;
  const plan = oneClickPlan({ profile, profileName: name, desk, meta, check, boxReady: metaLoaded && !!boxRuntime, storeLocked: dkStoreLocked(), desktop: dkDesktop() });
  return { plan, profile, desk, isDesk };
}

// deskClick: every Desk button. Reads Desk, the profiles and the box fields fresh, asks oneClickPlan, and does what it says.
// want: the profile to start instead of the one-click one. The notice passes Desk's own: it promised a boxed session at Desk with no
// credentials, so after a create or a repair the start is Desk's whatever one click is set to.
async function deskClick(want) {
  if (dkClickBusy) return;
  dkClickBusy = true;
  try {
    if (!(await dkRead({ loud: true })).desk) return;
    const desk = dkDesk;
    const m = dkModelNow();
    if (!desk || !m.shown) return;
    if (m.disabled) { showToast(m.title, { error: true }); return; }
    const { plan, profile, isDesk } = await dkPlanFor(dkText(want) || m.name);
    switch (dkRoute(plan, desk, isDesk)) {
      case "spawn": await dkSpawn(plan.prefill, profile); break;
      case "dialog": await openSpawnDialog(plan.prefill.agent, plan.prefill); break;
      case "gone": showToast(plan.reason, { error: true }); await openSpawnDialog(); break;
      case "create": dkOpenNotice("create"); break;
      case "repair": dkOpenNotice("repair"); break;
      case "foreign": dkOpenNotice("foreign"); break;
      default: showToast(plan.reason, { warn: true });
    }
  } finally {
    dkClickBusy = false;
  }
}

// dkSpawn: the direct start, through spawnSession (last used, the undo toast and start_notice are its). A refusal goes where the
// dialog's own Start handler would take it. prompt: a saved prompt, sent as the first message (savedspawn.js); a refusal then opens New
// session with it. Resolves true when the session is there, or New session is open instead.
async function dkSpawn(prefill, profile, prompt) {
  const req = spawnPayload({ agent: prefill.agent, cwd: prefill.cwd, runtime: prefill.runtime, clone: false, options: prefill.options || {}, prompt, profile, replyable: !!(profile && profile.replyable === true) });
  try {
    return !!(await spawnSession(req, {}));
  } catch (e) {
    const kind = dkSpawnErrKind(e);
    // Only a start the server refused: after any other failure the session may be running, and the form would start it twice.
    if (prompt && (kind === "dialog" || cdRollbackOK(e))) {
      if (kind === "notice") await dkRefresh();
      if ((await openSpawnDialog(prefill.agent, { prompt })) === false) { showToast("Start failed: " + e.message, { error: true }); return false; }
      if (kind === "dialog") dkDialogRefusal(e);
      else setDialogError("spawn-modal", spawnFailedLine(e.message));
      return true;
    }
    if (kind === "notice") {
      await dkRefresh();
      const n = dkNoticeKind(dkDesk);
      if (n) dkOpenNotice(n);
      else showToast(e.message, { error: true });
    } else if (kind === "guides") {
      showToast(e.message, { error: true });
    } else if (kind === "dialog") {
      await openSpawnDialog(prefill.agent, prefill);
      dkDialogRefusal(e);
    } else {
      const f = toastFailText("start the session", e);
      showToast("Start failed: " + e.message, { error: true, human: f.text, detail: f.detail });
    }
    return false;
  }
}

// dkDialogRefusal: the New session dialog, just opened at the profile and folder, says what the direct start was refused for, as
// its Start handler does (a git folder needs no line: the dialog's tier cards already offer the private copy).
function dkDialogRefusal(e) {
  if (spawnRefusedLocked(e.status, e.code)) showSpawnUnlock(e.message);
  else if (spawnRefusedNotShared(e.status, e.code)) showSpawnNotShared(e.body || { error: e.message }, () => closeDialog("spawn-modal"));
  else if (spawnRefusedBoxUnavailable(e.status, e.code)) setDialogError("spawn-modal", spawnBoxRefusalLine({ message: e.message, metaLoaded, boxRuntime, boxUnavailableReason, boxDaemonReason, boxNextStep }));
  else if (!spawnRefusedNeedsCopy(e.status, e.code)) setDialogError("spawn-modal", spawnInputRefusalLine(e.code, e.message));
}

// ---- the notice dialog ------------------------------------------------------------------------------------------------------------

// dkOpenNotice: the create (spec 8.2), not-ours or repair notice, from the Desk the page holds.
function dkOpenNotice(kind) {
  const dlg = document.getElementById("desk-modal");
  if (!dlg) return;
  const own = typeof profiles !== "undefined" && Array.isArray(profiles) ? profiles.find((p) => p && p.name === dkText(dkDesk && dkDesk.profile)) : null;
  const n = dkNoticeModel(kind, dkDesk, { mac: globalThis.vmFoldersOn === true, host: !!own && own.runtime === "host" });
  dkNotice = { kind };
  document.getElementById("desk-title").textContent = n.title;
  document.getElementById("desk-text").textContent = n.text;
  const row = document.getElementById("desk-path-row");
  row.hidden = !n.pathField;
  document.getElementById("desk-path-lab").textContent = n.pathLabel;
  const input = document.getElementById("desk-path");
  input.value = "";
  const go = document.getElementById("desk-go");
  go.textContent = n.primary;
  go.disabled = false;
  document.getElementById("desk-progress").hidden = true;
  setDialogError("desk-modal", "");
  if (!dlg.open) dlg.showModal();
  (n.pathField ? input : go).focus();
}

// dkNoticeGo: Create and start / Repair and start. Errors stay in the notice; a VM apply is waited for before the start. Closing the
// notice (Cancel, Esc, the ✕) while it works cancels the start: Desk stays made and the VM restart goes on (the sidebar banner follows
// it), but no session starts. The notice it ran for is its token: one opened again since is another run's.
async function dkNoticeGo() {
  if (!dkNotice) return;
  const token = dkNotice;
  const kind = token.kind;
  const dlg = document.getElementById("desk-modal");
  const live = () => dkNotice === token && !!dlg && dlg.open === true;
  // Desk was made or repaired but the notice was closed: the page shows the new Desk, and nothing starts.
  const cancelled = () => {
    if (typeof loadWorkspaceRoots === "function") loadWorkspaceRoots();
    dkPaint();
  };
  const go = document.getElementById("desk-go");
  const prog = document.getElementById("desk-progress");
  const say = (t) => { prog.textContent = t; prog.hidden = !t; };
  setDialogError("desk-modal", "");
  let body = {};
  if (kind === "foreign") {
    const p = dkText(document.getElementById("desk-path").value);
    if (!p) { setDialogError("desk-modal", "Type the folder for Desk."); return; }
    body = { path: p };
  }
  go.disabled = true;
  try {
    say(kind === "repair" ? "Repairing Desk…" : "Creating Desk…");
    const url = kind === "repair" ? "/api/desk/repair" : "/api/desk/create";
    const got = await api(url, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
    dkDesk = got;
    if (got && got.vm_apply && live()) {
      say("Restarting the box VM so it can see Desk…");
      if (typeof startVMApplyPoll === "function") startVMApplyPoll(got.vm_apply);
      const job = await dkWaitApply(got.vm_apply, live);
      if (!live()) { cancelled(); return; }
      if (!job || job.state !== "done") {
        setDialogError("desk-modal", "Desk was made, but the box VM restart did not finish: " + ((job && (job.error || job.detail)) || "it is still running or its state is unknown") + ". Press the button again to retry.");
        return;
      }
    }
    if (!live()) {
      if (got && got.vm_apply && typeof startVMApplyPoll === "function") startVMApplyPoll(got.vm_apply);
      cancelled();
      return;
    }
    say("");
    closeDialog("desk-modal");
    dkNotice = null;
    if (typeof loadWorkspaceRoots === "function") loadWorkspaceRoots();
    dkPaint();
    // Desk's own profile, never the one-click one: the notice promised a session at Desk with no credentials (boxed, or New
    // session for a host run when Desk's tier is Host).
    await deskClick(dkText(dkDesk && dkDesk.profile));
  } catch (e) {
    if (live()) setDialogError("desk-modal", e.message || "Could not change Desk.");
  } finally {
    // Not over a notice opened again since: that one is another run's.
    if (dkNotice === token || !(dlg && dlg.open)) {
      say("");
      go.disabled = false;
    }
  }
}

// dkWaitApply: follow the VM apply a create started (vmapply.js polls the same route for the sidebar banner) until it is no longer
// running, at most five minutes, or until live() says the notice was closed. Resolves to the last job seen.
async function dkWaitApply(job, live) {
  let last = job;
  const t0 = Date.now();
  const on = typeof live === "function" ? live : () => true;
  while (last && last.state === "running" && on() && Date.now() - t0 < 5 * 60 * 1000) {
    await new Promise((r) => setTimeout(r, 1000));
    try { last = await api("/api/vm-folders/apply"); } catch (e) { if (e && e.status === 404) return null; }
  }
  return last;
}

// dkInit: the buttons' clicks and the notice's controls. Called once from app.js boot.
function dkInit() {
  dkReady = true;
  const run = (el) => () => {
    if (el && el.getAttribute("aria-disabled") === "true") { showToast(el.title, { error: true }); return; }
    return el ? withPending(el, "Starting…", () => deskClick()) : deskClick();
  };
  const side = document.getElementById("side-desk");
  if (side) side.addEventListener("click", run(side));
  const mob = document.getElementById("desk-go-mobile");
  if (mob) mob.addEventListener("click", run(mob));
  const go = document.getElementById("desk-go");
  if (go) go.addEventListener("click", () => dkNoticeGo());
  const form = document.getElementById("desk-form");
  if (form) form.addEventListener("submit", (ev) => { ev.preventDefault(); dkNoticeGo(); });
  dkRefresh();
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    DK_LOCKED_NOTE, dkButtonModel, dkNameNotice, dkStartLabel, dkWelcomeModel, dkRoute, dkNoticeKind, dkNoticeModel, dkSpawnErrKind, dkRestartNamed,
    dkOneClickModel, dkOneClickBody, dkPutOneClick, dkOneClickRow, dkLockModel, dkBlockLocked, dkPhoneLockIds, dkPhoneLock, dkProfileRemove, dkResetOutcome, dkReadFailText,
  };
}
