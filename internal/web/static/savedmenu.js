"use strict";

// Saved prompts and commands in a running session (desktop only): the panel under a pane's ⋯, and the palette's SAVED rows.
//
// Neither types: savedtype.js does, after it has asked again whether it may. What is kept here is which session a pick goes to. The panel
// holds the session it was opened for. A palette row says where its text goes, holds that session's id, and runs only what it says: when
// the answer has changed since it was drawn, palette.js draws it again and the pick does nothing.
//
// The panel is #session-menu with other children, so the ⋯ menu's placing, arrows, Esc and outside click are its own too (app.js). A row
// holds the item it shows: that text is what is typed (D5). Names and texts are text nodes only.
//
// Classic script: savedmodel.js, savedtype.js, savedlist.js, savedspawn.js, camehome.js, kitmenu.js and app.js are page globals, read when
// a function runs.

// --- which session takes what --------------------------------------------------------------------------------------

// svmShell: the shell a command picked for this session goes to, "" for a new one. svTypeCommand asks the same way.
function svmShell(sid) {
  const at = insertPlace(terminalTabFor(sid));
  const front = at && at.cell.activeTab && at.cell.activeTab.id === sid ? at.cell.dock : null;
  return svShellFor(sid, lastSessions, front || shellDockOf(sid)).id;
}

// svmOffers: {prompts, commands} for a session's row: svOffers, and a shell that is there or can be opened.
function svmOffers(row) {
  const o = svOffers(row, lastSessions);
  return { prompts: o.prompts, commands: o.commands && (!!window.shellProfile || svmShell(row.id) !== "") };
}

// svmWhy: "" when an item of this kind may be typed for this session now, else why not. The answer for a row that is on screen;
// savedtype.js asks its own right before it types.
function svmWhy(kind, sid) {
  if (kind === "prompt") return svPromptGate(svRow(sid, kind), terminalTabFor(sid)).why;
  const to = svmShell(sid);
  if (!to) return "";
  const term = terminalTabFor(to), why = svShellGate(svRow(to, kind), term).why;
  return why === SV_OFF && !term ? "" : why; // one that is on no pane is shown first, and asked then
}

// --- the palette's rows ---------------------------------------------------------------------------------------------

// svPaletteRows(items, front, projects): every item that has a place, in the order of the list. `front` is the row of the session that was
// in front when the palette opened, or null; `projects` the profiles. A row:
//   hint       where the text goes, or why it cannot
//   off        that reason, "" when it can; why() is the reason now
//   run        types it, starts it, or offers a command that cannot be typed as Copy
//   runNew     Ctrl/Cmd+Enter: a new session with it; null when it takes none
function svPaletteRows(items, front, projects) {
  const list = (items || []).filter((it) => it && !it.gone);
  const can = front ? svmOffers(front) : { prompts: false, commands: false };
  const own = front ? svProjectOf(front, lastSessions) : "";
  const starts = promptFieldVisible(projects.find((p) => p.name === own)) ? own : ""; // where an all-projects prompt starts
  const row = (it, hint, why, does) => {
    const off = why();
    return Object.assign({ kind: "saved", label: it.name, sub: svFirstLine(it.text), title: it.text, hint: off || hint, item: it, off, why, types: false, runNew: null }, does);
  };
  const start = (it) => {
    const p = it.project || starts;
    const run = () => svStart(it, p);
    return row(it, p ? "new session in " + p : "new session", () => svStartWhy(it, p), { run, runNew: run });
  };
  const type = (it) => {
    const p = it.project || starts;
    return row(it, "in " + (front.name || front.id), () => svmWhy("prompt", front.id),
      { types: true, run: () => svTypePrompt(front.id, it), runNew: svStartWhy(it, p) ? null : () => svStart(it, p) });
  };
  const command = (it) => {
    const r = row(it, front.shell_prompt === true ? "in " + shellLabel(front, lastSessions) : "shell of " + (front.name || front.id), () => svmWhy("command", front.id), { types: true });
    r.run = () => {
      if (!r.off) return svTypeCommand(front.id, it);
      svHoldEnter(); // the terminal has the keyboard again, and the Enter may still be down
      return svRefuse(svPicked(it), r.off);
    };
    return r;
  };
  const { prompts, commands } = svFor(list, own);
  const others = list.filter((it) => it.kind === "prompt" && it.project && it.project !== own)
    .sort((a, b) => String(a.project).localeCompare(String(b.project)) || String(a.name).localeCompare(String(b.name)));
  const rows = can.prompts ? prompts.map(type) : prompts.filter((it) => it.starts === true).map(start);
  return rows.concat(others.filter((it) => it.starts === true).map(start), can.commands ? commands.map(command) : []);
}

// --- the panel under ⋯ ----------------------------------------------------------------------------------------------

let svmPanel = null; // the open panel: {el, cell, sid, project, offers, key, reading}
let svmWired = false;

// svMenuRow: the row of a pane's ⋯ that opens the panel, or null when the session takes no saved item.
function svMenuRow(cell, sid) {
  const row = drawerDesktop() ? svRow(sid) : null;
  const o = row && svmOffers(row);
  return o && (o.prompts || o.commands) ? { label: "Saved", icon: "saved", run: (e) => svmOpen(cell, sid, e) } : null;
}

// The pane's ⋯ as it is now: the header is drawn again under an open panel.
const svmBtn = (cell) => cell.bar.querySelector(".ph-more");

function svmOpen(cell, sid, e) {
  if (e) e.stopPropagation(); // the row that was pressed is gone, so the page would take this click for one outside the menu
  const el = $("session-menu"), btn = svmBtn(cell), row = svRow(sid);
  if (!el || !btn || !row) return;
  svmWire(el);
  svPanelDrop();
  svmPanel = { el, cell, sid, project: svProjectOf(row, lastSessions), offers: svmOffers(row), key: "", reading: false };
  el.classList.add("sv-panel");
  el.setAttribute("aria-label", "Saved prompts and commands");
  el.setAttribute("tabindex", "-1"); // holds the keyboard while there is no row to put it on
  el.replaceChildren();
  sessionMenuSid = sid;
  svmPaint();
  placeSessionMenu(el, btn);
  if (!el.contains(document.activeElement)) el.focus();
  svLoad().then(svmPaint);
}

// svPanelDrop: #session-menu is a plain menu again; answers the ⋯ the panel hung from, null when it was not open. app.js calls it when the
// menu closes and before another one is drawn in it.
function svPanelDrop() {
  if (!svmPanel) return null;
  const { el, cell } = svmPanel;
  svmPanel = null;
  el.classList.remove("sv-panel");
  el.setAttribute("aria-label", "Session actions");
  el.removeAttribute("tabindex");
  el.replaceChildren();
  return svmBtn(cell);
}

function svmWire(el) {
  if (svmWired) return;
  svmWired = true;
  // Enter is taken here, not left to the button: the pick moves the keyboard to a terminal, where the rest of the press would arrive. One
  // that is still held from the row that opened the panel picks nothing.
  el.addEventListener("keydown", (e) => {
    if (!svmPanel || e.key !== "Enter") return;
    e.preventDefault();
    if (!e.repeat && document.activeElement !== el && el.contains(document.activeElement)) document.activeElement.click();
  });
  // The keyboard went elsewhere (a terminal, a dialog): the arrows are not the panel's any more.
  document.addEventListener("focusin", (e) => {
    if (!svmPanel || svmPanel.el.contains(e.target)) return;
    const b = svmBtn(svmPanel.cell);
    if (!b || !b.contains(e.target)) closeSessionMenu(false);
  });
}

function svmPick(it) {
  if (!svmPanel) return;
  const { sid } = svmPanel;
  closeSessionMenu(true); // refused, the keyboard is on ⋯; typed, it goes to the terminal
  if (it.kind === "prompt") svTypePrompt(sid, it);
  else svTypeCommand(sid, it);
}

// svmPaint: the open panel, from the list as it is. A row that stays keeps the keyboard; when it is gone no other row gets it, or an Enter
// on its way would pick that one.
function svmPaint() {
  if (!svmPanel) return;
  const { el, project, offers } = svmPanel;
  const got = svItems === null ? null : svFor(svItems.filter((it) => !it.gone), project);
  const prompts = got && offers.prompts ? got.prompts : [], commands = got && offers.commands ? got.commands : [];
  const key = JSON.stringify([!got, prompts, commands, svlWhy !== null]);
  if (key === svmPanel.key) return;
  svmPanel.key = key;
  const at = el.contains(document.activeElement) ? document.activeElement : null, id = at && at !== el ? at.dataset.id : "";
  const was = el.querySelector(".sv-scroll"), top = was ? was.scrollTop : 0, read = svmPanel.reading;
  svmPanel.reading = !got && svlWhy === null;
  el.replaceChildren(...svmNodes(prompts, commands, !!got));
  const box = el.querySelector(".sv-scroll");
  if (box) box.scrollTop = top;
  svmPlace();
  if (!at) return;
  const rows = Array.from(el.querySelectorAll(".menu-item"));
  (rows.find((b) => id && b.dataset.id === id) || (read && rows[0]) || el).focus();
}

function svmNodes(prompts, commands, got) {
  const act = (id, label, aria, run) => { const b = cameHomeBtn(label, "menu-item sv-act", aria, run); b.setAttribute("role", "menuitem"); b.dataset.id = id; return b; };
  const say = (text, b) => { const p = cameHomeMk("div", "sv-say"); p.append(cameHomeMk("p", "sv-msg", text)); if (b) p.append(b); return [p]; };
  if (!got && svlWhy === null) return say("Reading…");
  if (!got) return say("The saved list could not be loaded.", act(" again", "Try again", "Read the saved list again", () => svLoad().then(svmPaint)));
  if (!prompts.length && !commands.length) {
    const kind = svmPanel.offers.prompts ? "prompt" : "command";
    return say("Nothing saved for this project yet.", act(" add", "Add", "Add " + kind, () => svmList({ add: kind })));
  }
  const box = cameHomeMk("div", "sv-scroll"), foot = cameHomeMk("div", "sv-foot");
  for (const [label, items] of [["Prompts", prompts], ["Commands", commands]]) {
    if (!items.length) continue;
    const g = cameHomeMk("div", "sv-group"), h = cameHomeMk("div", "grp-label sv-head", label);
    g.setAttribute("role", "group");
    g.setAttribute("aria-label", label);
    h.setAttribute("aria-hidden", "true"); // the group's name says it
    g.append(h, ...items.map((it) => svRowEl(it, "", () => svmPick(it))));
    box.append(g);
  }
  foot.append(cameHomeMk("span", "sv-how", "You press Enter to run it"), act(" edit", "Edit list", "Edit the saved list", () => svmList()));
  return [box, foot];
}

function svmList(o) {
  if (!svmPanel) return;
  const { project } = svmPanel;
  closeSessionMenu(false);
  svOpenList(project, o);
}

// svmPlace: at the pane's ⋯ again, now that the panel has another height.
function svmPlace() {
  const btn = svmBtn(svmPanel.cell);
  if (!btn || !svmPanel.el.classList.contains("open")) return;
  const { el } = svmPanel;
  const pos = menuPlace(btn.getBoundingClientRect(), el.offsetWidth, el.offsetHeight, window.innerWidth, window.innerHeight, MENU_GAP);
  el.style.left = pos.left + "px";
  el.style.top = pos.top + "px";
}
