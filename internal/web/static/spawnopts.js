"use strict";

// New session's options line (desktop; UI simplify, slice D): "opus-5-6 · effort high · permissions Auto" and Change. The name, the
// model, the effort, the permission mode, the replies box and the other options are the form's own controls: they stay where the
// readers find them (getOptions, spawnSyncValues) and desktop.css hides their rows while #spawn has no .opts-open. So a fold can
// never drop a value that is sent, and the line lists every value that is not the project's default.
// What must never hide (Bypass, an agent that can delete a live folder) is drawn under the line. The first part is pure.
// Loaded as a classic script: top-level names are shared globals.

function spawnOptsDep(name, file) {
  if (typeof module !== "undefined" && module.exports) return require(file)[name];
  return globalThis[name];
}

// SPAWN_DESK_ORDER: #spawn's rows as the desktop draws them (desktop.css `order`), by id (the last has only a class). spawnOptsPlace
// puts the DOM in this order, so Tab goes from Change into what it opened. index.html's own order is the phone's.
const SPAWN_DESK_ORDER = ["spawn-err", "spawn-resume", "spawn-agent-row", "spawn-nobox", "spawn-ws-row", "runtime-row", "spawn-prompt-row", "spawn-account-row",
  "spawn-share-hint", "spawn-acct-hint", "spawn-acct-paste", "spawn-opts", "spawn-name-row", "effort-row", "spawn-adv", "spawn-replies-row",
  "spawn-opt-notes", "spawn-warn-row", "spawn-carry-note", "spawn-reach", "spawn-unlock", "spawn-actions"];

// spawnOptsMode: the permission mode this start runs, in one or two words. Bypass wins wherever it comes from: the project's
// arguments and an older bypass option run it whatever the control reads.
function spawnOptsMode(profile, values, def) {
  if (spawnOptsDep("effectiveBypass", "./spawnform.js")(profile, values)) return "Bypass";
  const v = values.permission_mode || "";
  if (v !== "") return spawnOptsDep("permModeLabel", "./spawnform.js")(v);
  if (profile.mode_args === true) return "set by the project's arguments";
  return spawnOptsDep("permModeUnsetAsks", "./spawnform.js")(def.choices) ? "Manual" : "default";
}

// spawnOptsParts: the line as [{k, v}]: k the plain word before, v the value that stands out. Model, effort and permissions always (when
// the project has them), then what differs from the project's saved value.
//   o.profile  the project whose values the form shows; o.values  dialogOptions() (what is sent, the mode as shown)
//   o.boxed    the box tier: a box-only option is neither shown nor sent elsewhere; o.name  the name typed
//   o.replies  {on, dflt} while the replies box is offered, else null
function spawnOptsParts(o) {
  const p = o.profile || {}, values = o.values || {};
  const main = [], rest = [];
  for (const opt of Array.isArray(p.options) ? p.options : []) {
    if (p.legacy_bypass_key && opt.key === p.legacy_bypass_key) continue; // shown as Permission mode: Bypass
    if (opt.tier === "box" && !o.boxed) continue;
    const v = values[opt.key];
    if (opt.key === "model" && opt.type !== "bool") main[0] = v ? { k: "", v: String(v).replace(/^claude-/, "") } : { k: "model ", v: "default" };
    else if ((opt.key === "effort" || opt.key === "effortLevel") && opt.type !== "bool") main[1] = { k: "effort ", v: v || "default" };
    else if (opt.key === "permission_mode") main[2] = { k: "permissions ", v: spawnOptsMode(p, values, opt) };
    else if (opt.type === "bool") {
      if ((v === true) !== (opt.value === true)) rest.push({ k: (opt.label || opt.key) + " ", v: v === true ? "on" : "off" });
    } else if ((v || "") !== (opt.value || "")) rest.push({ k: (opt.label || opt.key) + " ", v: v || "default" });
  }
  if (o.replies && o.replies.on !== o.replies.dflt) rest.push({ k: "replies ", v: o.replies.on ? "on" : "off" });
  const name = String(o.name || "").trim();
  if (name) rest.push({ k: "name ", v: name });
  return main.filter(Boolean).concat(rest);
}

// spawnOptsNotes: the lines that never go inside Change: [{text, warn}]. With Change open a line is left out only when the Permission
// mode control itself reads Bypass, since it and the option under it then say the same.
function spawnOptsNotes(o) {
  const p = o.profile || {}, values = o.values || {}, w = o.where || {};
  if (!spawnOptsDep("effectiveBypass", "./spawnform.js")(p, values)) return [];
  const said = o.open === true && values.permission_mode === "bypassPermissions";
  if (said) return [];
  const out = [{ text: "Bypass: runs every action without asking.", warn: false }];
  if (o.open !== true && w.runtime === "box" && !w.clone && values.skip_critical_rm_prompt === true) {
    out.push({ text: "Your own folder is mounted live. The agent can delete it, and everything in it, without asking.", warn: true });
  }
  return out;
}

// spawnWhyShort: why Start is off, short enough to sit beside it. The full reason is where it belongs (the line under Folder, the
// boxes-unavailable line, the cards) and is this one's tooltip. o.locked: a past conversation's folder, which cannot be another one.
function spawnWhyShort(o) {
  const x = o || {};
  if (x.cause === "box") return x.noLayer ? "This project needs a box" : "Boxes can't start right now";
  if (x.cause === "tier") return x.hostOk ? "Pick Host or another folder to start" : "Pick another folder to start";
  if (x.cause === "folder") {
    const l = x.line || {};
    if (x.locked) return !l.share ? "This folder cannot go in a box" : l.listOnly ? "Apply the VM folders to resume" : "Share this folder to resume";
    if (l.share) return l.listOnly ? "Apply the VM folders to start" : "Share this folder or pick another to start";
    return /Pick a project folder\.$/.test(l.text || "") ? "Pick a project folder to start" : "Pick another folder to start";
  }
  return x.cause === "option" ? x.text || "" : "";
}

// --- the page part --------------------------------------------------------------------------------------------------------------

function spawnOptsIsOpen() { return $("spawn").classList.contains("opts-open"); }

// paintSpawnOpts: the line, its button and the notes, from the form as it is now. Called by syncSpawnGate (which every programmatic
// change of a control goes through) and on every input, change and click in the form.
function paintSpawnOpts() {
  const line = $("spawn-opts-line"), btn = $("spawn-opts-btn"), box = $("spawn-opt-notes");
  if (!line || !btn || !box) return;
  if (typeof paintSpawnSaved === "function") paintSpawnSaved(); // what can be saved, and which prompts are offered, follow the form too
  if (!drawerDesktop()) {
    line.replaceChildren();
    box.replaceChildren();
    return;
  }
  const p = profiles.find((x) => x.name === spawnValuesOf) || currentProfile() || {};
  const open = spawnOptsIsOpen(), values = dialogOptions(), where = spawnWhere();
  btn.textContent = open ? "Hide options" : "Change";
  btn.setAttribute("aria-expanded", open ? "true" : "false");
  const replies = $("spawn-replies-row").hidden ? null : { on: $("spawn-replyable").checked === true, dflt: !!p.replyable };
  const parts = open ? [] : spawnOptsParts({ profile: p, values, boxed: where.runtime === "box", name: $("sess-name").value, replies });
  const kids = [];
  parts.forEach((x, i) => {
    if (i > 0 || x.k) kids.push(document.createTextNode((i > 0 ? " · " : "") + x.k));
    const b = document.createElement("b");
    b.textContent = x.v;
    kids.push(b);
  });
  if (!kids.length) kids.push(document.createTextNode(open ? "For this session only" : "Named automatically"));
  line.replaceChildren(...kids);
  const notes = spawnOptsNotes({ profile: p, values, where, open });
  // Written only when the words change: a status region says every write out loud.
  const sig = notes.map((n) => n.text).join("\n");
  if (sig === box.dataset.sig) return;
  box.dataset.sig = sig;
  box.replaceChildren(...notes.map((n) => {
    const d = document.createElement("div");
    d.className = n.warn ? "so-note so-warn" : "so-note";
    d.textContent = n.text;
    return d;
  }));
}

// spawnOptsOpen: Change. It does not close over an "Other…" that waits for a model id: Start would be off for a reason nobody sees.
function spawnOptsOpen(on) {
  const form = $("spawn");
  if (!on && optCustomBlock() !== "") {
    spawnOptsFocusCustom();
    return;
  }
  if (spawnOptsIsOpen() === on) return;
  form.classList.toggle("opts-open", on);
  paintSpawnOpts();
}
// spawnOptsToggle: the button. What it opened comes on screen: the rows' end first, then their top line, which wins when both do not fit.
function spawnOptsToggle() {
  spawnOptsOpen(!spawnOptsIsOpen());
  if (!spawnOptsIsOpen()) return;
  for (const id of ["spawn-opt-notes", "spawn-replies-row", "spawn-adv", "effort-row", "spawn-name-row"]) {
    const n = $(id);
    if (n.hidden || !n.getClientRects().length) continue;
    n.scrollIntoView({ block: "nearest" });
    break;
  }
  $("spawn-opts").scrollIntoView({ block: "nearest" });
}
function spawnOptsReset() { $("spawn").classList.toggle("opts-open", false); }

// spawnOptsFocusCustom: the typed-id field that holds Start.
function spawnOptsFocusCustom() {
  for (const sel of Array.from($("spawn").querySelectorAll('[data-custom="1"]') || [])) {
    if (!optCustomReason(sel) || !sel.customWrap) continue;
    const input = sel.customWrap.querySelector("input");
    if (input) input.focus();
    return;
  }
}

function initSpawnOpts() {
  $("spawn-opts-btn").onclick = spawnOptsToggle;
  for (const type of ["input", "change", "click"]) $("spawn").addEventListener(type, paintSpawnOpts);
  // A window that crosses the phone edge with the dialog open: each layout has its own order, button and footer.
  if (typeof mobileMediaQuery === "function" && window.matchMedia) {
    window.matchMedia(mobileMediaQuery()).addEventListener("change", () => {
      // The phone has no form for a past conversation, as it has no page of them.
      if (globalThis.spawnResume && !drawerDesktop()) {
        closeDialog("spawn-modal");
        spawnResumeEnd();
      }
      paintSpawnChrome();
      if (!$("spawn-modal").open) return;
      renderTierPick(); // the cards are drawn from the seg the phone changed
      updateRuntimeWarning(); // the folder's refusal has its own place on each
    });
  }
}

// spawnSubmitKey: the form's Ctrl/Cmd+Enter, from any field. A button keeps its own Enter, Start excepted: it carries this shortcut and
// the dialog may open on it. The unlock form has its own submit.
function spawnSubmitKey(e) {
  if (!isSubmitHotkey(e, IS_MAC)) return;
  const t = e.target;
  if (t && ((t.tagName === "BUTTON" && t.type !== "submit") || (t.closest && t.closest("#spawn-unlock")))) return;
  e.preventDefault();
  $("spawn").requestSubmit();
}

// spawnOptsPlace: the form's rows in the order the layout draws them. The phone stacks them in DOM order, so it gets index.html's back.
let spawnOptsHome = null;
function spawnOptsPlace(desktop) {
  const form = $("spawn");
  if (!spawnOptsHome) spawnOptsHome = Array.from(form.children);
  const at = (n) => SPAWN_DESK_ORDER.indexOf(n.id || "spawn-actions");
  const want = desktop ? spawnOptsHome.slice().sort((a, b) => at(a) - at(b)) : spawnOptsHome;
  const now = Array.from(form.children);
  if (now.length === want.length && now.every((n, i) => n === want[i])) return;
  const had = document.activeElement;
  form.append(...want);
  if (had && form.contains(had) && typeof had.focus === "function") had.focus();
}

// spawnSubmitPaint: Start's words, with its shortcut inside it on the desktop (hidden from its name, told as aria-keyshortcuts).
function spawnSubmitPaint(btn, desktop) {
  if (!btn) return;
  btn.textContent = spawnSubmitLabel(desktop);
  if (globalThis.spawnResume) btn.textContent = "Resume";
  if (!desktop) {
    btn.removeAttribute("aria-keyshortcuts");
    return;
  }
  const key = document.createElement("span");
  key.className = "so-key";
  key.setAttribute("aria-hidden", "true");
  key.textContent = shortcutHint("spawn.submit", IS_MAC);
  btn.append(key);
  btn.setAttribute("aria-keyshortcuts", IS_MAC ? "Meta+Enter" : "Control+Enter");
}

// paintSpawnWhy: the reason beside Start (desktop), from syncSpawnGate's answer; "" while it can be pressed.
function paintSpawnWhy(g) {
  const foot = $("spawn-foot-hint"), go = $("spawn").querySelector('button[type="submit"]');
  if (!foot || !go) return;
  const why = g && g.blocked ? g.short || g.text || "" : "";
  if (foot.textContent !== why) foot.textContent = why;
  foot.title = why ? g.text || "" : "";
  if (why) go.setAttribute("aria-describedby", "spawn-foot-hint");
  else go.removeAttribute("aria-describedby");
}

// spawnWhyReveal: a press on a Start that is off. The reason is beside the button; this brings the place that says it in full, or the
// field to fill in, on screen.
function spawnWhyReveal(g) {
  // The words have not changed, so a status region would stay silent: empty it, then say them again.
  const foot = $("spawn-foot-hint"), why = foot.textContent;
  foot.textContent = "";
  setTimeout(() => { if (foot.textContent === "" && foot.title) foot.textContent = why; }, 60);
  if (g.cause === "option") {
    spawnOptsFocusCustom();
    return;
  }
  const el = $({ box: "spawn-nobox", tier: "tierpick", folder: "spawn-ws-row", resume: "spawn-resume" }[g.cause] || "spawn-ws-row");
  if (el && typeof el.scrollIntoView === "function") el.scrollIntoView({ block: "nearest" });
}

// spawnFocusOpen: where the dialog's focus starts. The name is inside Change on the desktop, so it is the first message, and without
// one (a shell) Start itself: Enter still starts it.
function spawnFocusOpen() {
  if (globalThis.spawnResume) { spawnResumeFocus(); return; }
  if (!drawerDesktop()) $("sess-name").focus();
  else if (!$("spawn-prompt-row").hidden) $("spawn-prompt").focus();
  else $("spawn").querySelector('button[type="submit"]').focus();
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { SPAWN_DESK_ORDER, spawnOptsParts, spawnOptsNotes, spawnWhyShort };
}
