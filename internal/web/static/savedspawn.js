"use strict";

// Saved prompts and New session (desktop only): the "Saved" menu and "Save as prompt" beside First message, and Start, which begins a new
// session with a saved prompt as its first message.
//
// Start is not a second way to start: desk.js plans it as one click of the Desk button would be (dkRead, dkPlanFor). Only a plan that
// says "spawn" goes out directly, through the same dkSpawn. Every other answer opens New session with the project and the prompt, and the
// person goes through its own checks and questions there. A pick from the menu starts nothing.
//
// Nothing the person wrote is ever replaced: a pick goes in at the cursor, and openSpawnDialog's {prompt} does not open over a form that
// is open. Names and texts are text nodes only.
//
// Classic script: savedlist.js (svLoad, svItems, svSaveForm), savedmodel.js, savedtype.js (svHoldEnter), kitmenu.js, camehome.js, desk.js
// and app.js are page globals, read when a function runs.

const SVN_BUSY = "Another session is starting. Try again when it is open.";
const SVN_ONE_WORD = "One word works in a running session only";
const SVN_MENU_W = 380;

// --- the links beside First message ----------------------------------------------------------------------------

let svnMenu = null; // the open menu: {el, btn, key}
let svnWired = false;

// paintSpawnSaved: the two links, from the form as it is now (paintSpawnOpts calls it on every change). They are in First message's row,
// so they go where it goes: an agent that takes none, and a past conversation. The phone's row has none of it.
function paintSpawnSaved() {
  const row = $("spawn-prompt-row"), ta = $("spawn-prompt");
  if (!row || !ta) return;
  let acts = $("spawn-saved-acts");
  if (!drawerDesktop()) {
    svnClose(false);
    if (acts) acts.remove();
    return;
  }
  if (!acts) {
    acts = cameHomeMk("div", "spawn-saved-acts");
    acts.id = "spawn-saved-acts";
    const open = cameHomeBtn("Saved", "btn btn-ghost btn-sm", "Saved prompts", svnToggle);
    open.id = "spawn-saved-btn";
    open.setAttribute("aria-haspopup", "menu");
    open.setAttribute("aria-expanded", "false");
    const save = cameHomeBtn("Save as prompt", "btn btn-ghost btn-sm", "Save as prompt", svnSave);
    save.id = "spawn-save-btn";
    acts.append(open, save);
    row.insertBefore(acts, ta);
  }
  $("spawn-save-btn").disabled = ta.value.trim() === "";
  if (row.hidden) svnClose(false);
  else svnPaint();
}

// svnSave: the form of a new prompt over New session, with the message as it is. New session keeps its own copy.
function svnSave() {
  svnClose(false);
  svSaveForm({ kind: "prompt", project: $("agent").value, text: $("spawn-prompt").value });
}

function svnToggle() {
  if (svnMenu) { svnClose(true); return; }
  svnWire();
  const el = cameHomeMk("div", "sv-menu");
  el.id = "spawn-saved-menu";
  el.setAttribute("role", "menu");
  el.setAttribute("aria-label", "Saved prompts");
  el.tabIndex = -1;
  el.addEventListener("keydown", svnKey);
  // In the dialog, or nothing in it could be pressed; not in the form, whose scroll box moves what is in it.
  $("spawn-modal").append(el);
  svnMenu = { el, btn: $("spawn-saved-btn"), key: "" };
  svnMenu.btn.setAttribute("aria-expanded", "true");
  svnPaint();
  svLoad().then(svnPaint);
}

function svnClose(refocus) {
  if (!svnMenu) return;
  const m = svnMenu;
  svnMenu = null;
  m.el.remove();
  m.btn.setAttribute("aria-expanded", "false");
  if (refocus) m.btn.focus();
}

// svnWire: what closes the menu from outside, once.
function svnWire() {
  if (svnWired) return;
  svnWired = true;
  document.addEventListener("pointerdown", (e) => { if (svnMenu && !svnMenu.el.contains(e.target) && !svnMenu.btn.contains(e.target)) svnClose(false); }, true);
  document.addEventListener("focusin", (e) => { if (svnMenu && !svnMenu.el.contains(e.target) && e.target !== svnMenu.btn) svnClose(false); });
  $("spawn-modal").addEventListener("close", () => { if (!$("spawn-modal").open) svnClose(false); });
  $("spawn").addEventListener("scroll", svnPlace); // it follows its button
  window.addEventListener("resize", svnPlace);
}

function svnKey(e) {
  if (e.key === "Escape") { // the menu's own: the dialog stays
    e.preventDefault();
    e.stopPropagation();
    svnClose(true);
  } else if (e.key === "Tab") svnClose(true);
  else if (e.key === "Enter" && e.repeat) e.preventDefault(); // still held from the button that opened it
  else kitMenuKeys(svnMenu.el, e);
}

// svnPaint: the open menu, for the project that is picked now. A row that stays keeps the focus.
function svnPaint() {
  if (!svnMenu) return;
  const { el } = svnMenu, p = currentProfile();
  const items = svItems === null ? null : svFor(svItems.filter((it) => !it.gone), p ? p.name : "").prompts;
  const key = JSON.stringify([items, svlWhy !== null]);
  if (key === svnMenu.key) { svnPlace(); return; }
  svnMenu.key = key;
  const at = el.contains(document.activeElement) ? document.activeElement.dataset.id || "" : null;
  if (items && items.length) el.replaceChildren(...items.map(svnRow));
  else if (items) el.replaceChildren(cameHomeMk("p", "sv-msg", "No saved prompt for this project yet."));
  else if (svlWhy === null) el.replaceChildren(cameHomeMk("p", "sv-msg", "Reading…"));
  else el.replaceChildren(cameHomeMk("p", "sv-msg", "The saved list could not be loaded."), cameHomeBtn("Try again", "btn btn-sm", "Read the saved list again", () => svLoad().then(svnPaint)));
  svnPlace();
  const rows = Array.from(el.querySelectorAll(".menu-item"));
  const on = (at && rows.find((b) => b.dataset.id === at)) || rows.find((b) => b.getAttribute("aria-disabled") !== "true") || el.querySelector(".btn") || el;
  on.focus();
}

// A row holds the item it shows: that text is what a pick puts in, whatever was read since.
const svnRow = (it) => svRowEl(it, it.starts === true ? "" : SVN_ONE_WORD, () => svnPick(it.text));

// svRowEl: an item's row in a menu, here and in the panel under ⋯ (savedmenu.js). off: why it cannot be picked, "" when it can.
function svRowEl(it, off, pick) {
  const b = cameHomeMk("button", "menu-item sv-item");
  b.type = "button";
  b.setAttribute("role", "menuitem");
  b.dataset.id = it.id;
  const top = cameHomeMk("span", "sv-top");
  top.append(cameHomeMk("span", "sv-name", it.name));
  if (!it.project) top.append(cameHomeMk("span", "sv-tag", "all projects"));
  b.title = off || it.text;
  b.append(top, cameHomeMk("span", "sv-line", off || svFirstLine(it.text)));
  if (off) b.setAttribute("aria-disabled", "true");
  else b.onclick = pick;
  return b;
}

// svnPick: the text goes in at the cursor, and the cursor after it. A selection stays: what was typed is never replaced.
function svnPick(text) {
  svHoldEnter(); // the Enter that picked it is still down, and would break the line in the field
  svnClose(false);
  const ta = $("spawn-prompt"), was = ta.value;
  const at = typeof ta.selectionEnd === "number" ? ta.selectionEnd : was.length;
  ta.value = was.slice(0, at) + text + was.slice(at);
  ta.focus();
  ta.setSelectionRange(at + text.length, at + text.length);
  paintSpawnOpts();
}

// svnPlace: under its button, over it when there is more room there; it scrolls inside. Gone when the button has scrolled out of the form.
function svnPlace() {
  if (!svnMenu) return;
  const { el, btn } = svnMenu;
  const r = btn.getBoundingClientRect(), view = $("spawn").getBoundingClientRect();
  if (view.height && (r.bottom <= view.top || r.top >= view.bottom)) { svnClose(true); return; }
  const w = Math.min(SVN_MENU_W, window.innerWidth - 16);
  const under = window.innerHeight - (r.bottom || 0) - 12, over = (r.top || 0) - 12;
  const up = under < 200 && over > under;
  el.style.width = w + "px";
  el.style.maxHeight = Math.min(up ? over : under, Math.round(window.innerHeight * 0.6)) + "px";
  el.style.left = Math.max(8, Math.min((r.right || 0) - w, window.innerWidth - w - 8)) + "px";
  el.style.top = up ? "" : (r.bottom || 0) + 4 + "px";
  el.style.bottom = up ? window.innerHeight - r.top + 4 + "px" : "";
}

// --- Start -----------------------------------------------------------------------------------------------------

let svnStarting = false;

// svStartProject: the project a prompt starts in: its own; for an all-projects one the caller's (the page it is listed on), else that of
// the session in front when it takes a first message. "": nobody named one.
function svStartProject(item, project) {
  if (item.project || project) return item.project || project;
  const front = focusedTerminal(), row = front && lastSessions.find((s) => s && s.id === front.id);
  const name = row ? svProjectOf(row, lastSessions) : "";
  return promptFieldVisible(profiles.find((p) => p.name === name)) ? name : "";
}

// svStartWhy: "" when Start may be offered for this item, else why not. project: the page's, "" for none.
function svStartWhy(item, project) {
  if (item.kind !== "prompt") return "Only a prompt can start a session";
  if (item.gone) return "Its project no longer exists";
  if (item.starts !== true) return SVN_ONE_WORD;
  const name = item.project || project || "";
  const p = name && profiles.find((x) => x.name === name);
  if (p && !promptFieldVisible(p)) return svnTakesNone(name);
  if (!name && profilesLoaded === true && !profiles.some(promptFieldVisible)) return "No project takes a first message";
  return "";
}
const svnTakesNone = (name) => name + " takes no first message";

// svStart(item, project): a new session with this prompt as its first message. Resolves true when it is there, or New session is open with
// the project and the prompt; false when nothing happened, and then it was said why, unless the person called it off.
//   how.go()     asked once, right before anything opens or starts: false calls it off
//   how.say(why) says why it did not start; a toast without it
// With no project to name, New session opens on its own pick: nothing starts in a project the person has not seen.
async function svStart(item, project, how) {
  const { go, say } = how || {};
  const no = (why) => { if (say) say(why); else showToast(why, { error: true }); return false; };
  svHoldEnter(); // where the focus goes next, an Enter that is still down must press nothing
  if (!drawerDesktop()) return false;
  const text = item.text, why = svStartWhy(item, project);
  if (why) return no(why);
  if (svnStarting || spawnBusy || dkClickBusy) return no(SVN_BUSY);
  svnStarting = true;
  const wait = () => pendingToast("Starting…");
  let done = go ? null : wait(); // what called it shows the first half of the wait itself
  try {
    const name = svStartProject(item, project);
    let got = null;
    if (name) {
      const read = await dkRead();
      if (read.desk && read.profiles) got = await dkPlanFor(name);
      if (got && got.profile && !promptFieldVisible(got.profile)) return no(svnTakesNone(name));
    }
    if (go && !go()) return false;
    if (!done) done = wait();
    if (got && got.plan.action === "spawn") return await dkSpawn(got.plan.prefill, got.profile, text);
    return (await svnForm(name, text)) || no(SVN_BUSY);
  } finally {
    if (done) done();
    svnStarting = false;
  }
}

// svnForm: New session with the prompt. A project that is gone, or that nobody named: its own pick among those that take a first message.
async function svnForm(name, text) {
  if (name && profiles.some((p) => p.name === name)) return (await openSpawnDialog(name, { prompt: text })) !== false;
  const pick = pickSpawnProfile(profiles.filter(promptFieldVisible), loadLastSpawn(), window.shellProfile || "", loadSpawnTried());
  return (await openSpawnDialog(pick, Object.assign({ prompt: text }, name ? { agent: name } : {}))) !== false; // {agent}: it says that one is gone
}
