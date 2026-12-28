"use strict";

// Saved prompts and commands, the half that types: it puts an item at the prompt the person sees, and the person presses Enter.
//
// A prompt goes to an agent's prompt, a command to a shell's (savedmodel.js's gates say which session is which, and whether it waits for
// text now). svPasteNow is the only place that types. In one tick, with nothing awaited in between, it reads the session and its
// terminal again, asks the gate, asks insertDecision (the terminal is on screen) and checks the text. Then it hands the text to xterm's
// paste, which wraps it as one bracketed block. This file sends no Enter and no line break outside that block.
// Every doubt refuses with a sentence; a command is then offered as Copy.
// What it cannot know: a program that turned bracketed paste on and does not read the markers all the same. bash in vi command mode
// (set -o vi, then Esc) takes the characters of the text as editing keys, and they can run a line that was half typed. Any paste in a
// terminal does that, and the page cannot see that mode (docs/SECURITY.md, Known limits).
//
// Measured with Claude Code 2.1.357 (2026-12-23): no pasted block answered a permission question or a question with choices, whatever
// it starts with ("1", "y", "1. Read the plan"); it went into a text field. A typed "1" does answer. Bracketed paste stays on while a
// question shows, so only the session's state says that it asks; and with a paste on a question, a second Enter would approve it. So no
// first character is refused here, and svWatchAsk warns when a question shows up right after the paste.
//
// Desktop only, as the menus that call it. Loaded after savedmodel.js, insertdecision.js and editorselbar.js; dialogsOpen, copyText,
// drawerDesktop, revealShell and spawnShellIn are app.js's, tabs.js's openTerminal and shell.js's toasts, all read at run time.

const SV_SHELL_WAIT_MS = 5000;  // for a new shell to reach its prompt
const SV_SHELL_POLL_MS = 100;
const SV_HOLD_MS = 3000;        // after the last repeat of a held Enter
const SV_ASK_WATCH_MS = 5000;   // after a prompt was typed

const SV_NOT_READY = "The new shell did not get ready. Copy the command and paste it.";
const SV_AWAY = "You went on working while the shell started, so nothing was typed. Copy the command and paste it.";
const SV_NARROW = "The window is too narrow now, so nothing was typed. Copy the command and paste it.";
const SV_WRONG_KIND = "This item cannot be typed there";
const SV_STARTING = "A shell is starting";

// --- the text --------------------------------------------------------------

// The server's rules for the text (savedprompts.go checkPrompt, checkCommand), asked again because the page has held it since: a
// character that is not seen, or that changes how the text around it reads, is refused, never removed. One of them ends a pasted block
// (ESC[201~), after which the rest of the text would be keys. Default_Ignorable_Code_Point holds Go's Other_Default_Ignorable_Code_Point.
const SV_HIDDEN = /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}\p{Variation_Selector}\p{Default_Ignorable_Code_Point}\u2800]/u;
// One U+FE0E or U+FE0F right after an emoji is part of it.
const SV_EMOJI = /\p{Extended_Pictographic}[\uFE0E\uFE0F]/gu;
// What a decoder leaves for bytes it could not read, and half of a character.
const SV_DAMAGED = /[\uFFFD\p{Surrogate}]/u;
// A space that a shell does not split words at.
const SV_OTHER_SPACE = /(?! )\p{Zs}/u;

// svTextWhy: "" when the item's text may be typed, else the sentence. It never repeats the text.
function svTextWhy(item) {
  const command = item.kind === "command";
  const what = command ? "The command" : "The prompt";
  const t = item.text;
  if (typeof t !== "string" || !t.trim()) return what + " is empty";
  if (SV_DAMAGED.test(t)) return what + " has a damaged character";
  if (command && /\n/.test(t)) return "A command is one line";
  const bare = t.replace(SV_EMOJI, ""); // first: a line break between an emoji and a selector keeps them apart
  if (SV_HIDDEN.test(command ? bare : bare.replace(/[\n\t]/g, ""))) return what + " has a control or invisible character";
  if (command && SV_OTHER_SPACE.test(t)) return "The command has a special space, which a shell does not read as a space";
  return "";
}

// --- the key that picked it ------------------------------------------------

let svHoldEnd = null; // ends the hold that is on, or null

// svHoldEnter: a pick with the keyboard moves the focus to the terminal while Enter is still down, and the browser repeats the key
// there, which would send the text. So the rest of this press is dropped: its repeats and its keypress. An Enter pressed before this
// moment is dropped too: the page was busy, so it arrives only now, and the person had not seen what it would answer.
// The hold is over when Enter is released, when a new press arrives (the release was missed, or the pick was a click), when the window
// loses the focus, and SV_HOLD_MS after the last repeat.
function svHoldEnter() {
  if (svHoldEnd) svHoldEnd();
  const from = performance.now(); // the clock of an event's timeStamp
  let timer = null;
  const late = (e) => e.timeStamp < from;
  const on = {
    keydown: (e) => {
      if (e.key !== "Enter") return;
      if (!e.repeat && !late(e)) { end(); return; }
      drop(e);
      wait();
    },
    keypress: (e) => { if (e.key === "Enter") drop(e); },
    keyup: (e) => { if (e.key === "Enter" && !late(e)) end(); }, // the release of an earlier press may have a second one behind it
    blur: (e) => { if (e.target === window) end(); }, // every element's blur comes by here, also the one of moving the focus
  };
  const drop = (e) => { e.preventDefault(); e.stopImmediatePropagation(); };
  const wait = () => { clearTimeout(timer); timer = setTimeout(end, SV_HOLD_MS); };
  const end = () => {
    clearTimeout(timer);
    for (const type of Object.keys(on)) window.removeEventListener(type, on[type], true);
    svHoldEnd = null;
  };
  for (const type of Object.keys(on)) window.addEventListener(type, on[type], true);
  svHoldEnd = end;
  wait();
}

// --- refusing ---------------------------------------------------------------

// The item as it was picked: a list that loads again, or an edit, changes nothing of what is typed (D5).
function svPicked(item) {
  const it = item || {};
  return { kind: it.kind, name: String(it.name || ""), text: it.text };
}

let svRefused = null; // the toast of the last refusal: the next pick takes it away, or old reasons pile up beside what was typed

function svUnsay() {
  if (svRefused !== null) dismissToast(svRefused);
  svRefused = null;
}

// svRefuse says why nothing was typed and answers false. A command whose text is fine can be copied; its text is not in the toast.
function svRefuse(item, why) {
  svUnsay();
  if (item.kind !== "command") { svRefused = showToast(why, { error: true }); return false; }
  const copy = () => copyText(item.text, (ok) => showToast(ok ? "Copied the command" : "Could not copy the command", { error: !ok }));
  const opt = { error: true };
  if (!svTextWhy(item)) opt.link = { label: "Copy", run: copy };
  svRefused = showToast(/\.$/.test(why) ? why : why + ".", opt);
  return false;
}

// svRow: the session's row now, or null. For a command it has the name the shell has on screen ("shell 1").
function svRow(sid, kind) {
  const row = lastSessions.find((s) => s && s.id === sid) || null;
  return row && kind === "command" ? Object.assign({}, row, { name: shellLabel(row, lastSessions) }) : row;
}

// --- the one paste ----------------------------------------------------------

// svPasteNow: is everything right now, in this tick? Then paste. `gate` is svPromptGate or svShellGate, and must be the one of the item's
// kind. Answers whether it pasted. The terminal must be on screen already: the callers bring it up.
function svPasteNow(sid, item, gate) {
  if (!drawerDesktop()) return false;
  const own = item.kind === "prompt" ? svPromptGate : item.kind === "command" ? svShellGate : null;
  if (!own || gate !== own) return svRefuse(item, SV_WRONG_KIND);
  const bad = svTextWhy(item);
  if (bad) return svRefuse(item, bad);
  const row = svRow(sid, item.kind);
  const term = terminalTabFor(sid);
  const g = own(row, term);
  if (!g.ok) return svRefuse(item, g.why);
  if (dialogsOpen() > 0) return svRefuse(item, "A dialog is open; close it first"); // it has the keyboard: Enter would answer it
  const seen = insertDecision(term);
  if (!seen.ok) return svRefuse(item, seen.why);
  term.term.paste(item.text);
  const at = insertPlace(term);
  if (at) setFocusedCell(at.cell);
  term.grabFocus();
  svHoldEnter(); // no event comes in between: an Enter that is down now, or on its way, was pressed before the text was there
  const name = row.name || row.id;
  const toast = showToast("\"" + item.name + "\" is at " + name + "'s prompt. Press Enter to " + (item.kind === "command" ? "run" : "send") + " it.");
  if (item.kind === "prompt") svWatchAsk(sid, name, toast);
  return true;
}

// svWatchAsk: a question that shows up right after the paste. The first Enter then sends the text and a second one would answer the
// question, so the toast says to read it. One watch per toast: each says to press Enter until it is told otherwise.
function svWatchAsk(sid, name, toast) {
  const until = Date.now() + SV_ASK_WATCH_MS;
  const look = () => {
    const row = svRow(sid, "prompt");
    if (!row || row.exited) return;
    if (!agentAtPrompt(row) && (row.need ? !["sso", "store_locked", "login"].includes(row.need) : row.activity === "waiting")) {
      resolveToast(toast, name + " is asking something. Read it before you press Enter.", { warn: true });
      return;
    }
    if (Date.now() < until) setTimeout(look, 250);
  };
  setTimeout(look, 250);
}

// --- a prompt ----------------------------------------------------------------

// svTypePrompt(sid, item) -> true when it was typed. What refuses it is asked first, so a refusal moves nothing. A page that has unsaved
// edits asks its question, and Discard starts here again.
function svTypePrompt(sid, item) {
  svHoldEnter();
  svUnsay();
  if (!drawerDesktop()) return false;
  const it = svPicked(item);
  if (it.kind !== "prompt") return svRefuse(it, SV_WRONG_KIND);
  const row = svRow(sid, "prompt");
  const why = svTextWhy(it) || svPromptGate(row, terminalTabFor(sid)).why;
  if (why) return svRefuse(it, why);
  if (closePageHolds(() => svTypePrompt(sid, it))) return false;
  let typed = false;
  editorRunLeavingFull(() => {
    openTerminal(sid, row.name || sid, { agent: true });
    typed = svPasteNow(sid, it, svPromptGate);
  });
  return typed;
}

// --- a command ---------------------------------------------------------------

let svShellPending = false; // a command waits for a shell

// svTypeCommand(sid, item) -> a promise of whether it was typed: into the session's shell (svShellFor says which), or into a new one.
async function svTypeCommand(sid, item) {
  svHoldEnter();
  svUnsay();
  if (!drawerDesktop()) return false;
  const it = svPicked(item);
  if (it.kind !== "command") return svRefuse(it, SV_WRONG_KIND);
  const bad = svTextWhy(it);
  if (bad) return svRefuse(it, bad);
  if (svShellPending) { showToast(SV_STARTING); return false; }

  const at = insertPlace(terminalTabFor(sid));
  const front = at && at.cell.activeTab && at.cell.activeTab.id === sid ? at.cell.dock : null;
  const to = svShellFor(sid, lastSessions, front || shellDockOf(sid)).id;
  const row = svRow(to || sid, "command");
  const term = to ? terminalTabFor(to) : null;
  if (to) {
    // One that is on no pane has no terminal to ask yet: it is shown, and asked then.
    const g = svShellGate(row, term);
    if (!g.ok && (term || g.why !== SV_OFF)) return svRefuse(it, g.why);
    if (!term && row.attached) return svRefuse(it, row.name + " is open in another window"); // showing it here would take it over
  } else {
    if (!at) return svRefuse(it, row.name + " is not open in a pane; open it first");
    if (!window.shellProfile) return svRefuse(it, "There is no shell template, so no shell can be opened");
    if (shellStarting(at.cell)) { showToast(SV_STARTING); return false; }
  }
  if (closePageHolds(() => svTypeCommand(sid, it))) return false;

  if (term) {
    let typed = false;
    editorRunLeavingFull(() => { revealShell(to); typed = svPasteNow(to, it, svShellGate); });
    return typed;
  }
  svShellPending = true;
  const person = svWatchPerson();
  try {
    let shown = false;
    // A new shell opens beside the session in front of its pane, so that is this one.
    editorRunLeavingFull(() => { if (to) revealShell(to); else openTerminal(sid, row.name || sid); shown = true; });
    if (!shown) return false;
    if (to) return await svTypeWhenReady(to, it, person, false);
    const s = await spawnShellIn(at.cell, "dock");
    if (person.acted) person.giveBack(s);
    // Its pane may have come to show another session meanwhile, or this one ended: then the shell is not this session's.
    if (!s || s.parent_id !== sid) return svRefuse(it, SV_NOT_READY);
    return await svTypeWhenReady(s.id, it, person, true);
  } finally {
    person.end();
    svShellPending = false;
  }
}

// svTypeWhenReady waits for the shell's prompt, then types: at most SV_SHELL_WAIT_MS, and only while the person waits too.
async function svTypeWhenReady(id, it, person, isNew) {
  const until = Date.now() + SV_SHELL_WAIT_MS;
  let why = "";
  for (let listed = false; ;) {
    const row = svRow(id, "command");
    const term = terminalTabFor(id);
    person.shell = term;
    if (!drawerDesktop()) return svRefuse(it, SV_NARROW);
    if (person.acted || (term && focusedTerminal() !== term)) return svRefuse(it, SV_AWAY);
    const g = svShellGate(row, term);
    if (g.ok && insertDecision(term).ok) return svPasteNow(id, it, svShellGate);
    why = g.why || insertDecision(term).why;
    if ((listed && !row) || (row && row.exited) || Date.now() >= until) break;
    listed = listed || !!row;
    await new Promise((done) => setTimeout(done, SV_SHELL_POLL_MS));
  }
  return svRefuse(it, isNew ? SV_NOT_READY : why);
}

// svWatchPerson: does the person go on with something else while a shell starts? Any key or press says so, except a modifier alone and a
// press on that shell. Text typed at a moment they do not wait for would get the Enter they mean for something else.
//   acted      it happened
//   giveBack   starting a shell takes the keyboard: hand it back to where they were
function svWatchPerson() {
  const w = { acted: false, shell: null, giveBack: () => {}, end: () => {} };
  let was = null;
  const on = (e) => {
    if (e.type === "keydown" && ["Shift", "Control", "Alt", "Meta"].includes(e.key)) return;
    if (e.type === "pointerdown" && w.shell && w.shell.el.contains(e.target)) return;
    w.acted = true;
    setTimeout(() => { if (!w.shell) was = { term: focusedTerminal(), el: document.activeElement }; }, 0); // after the press moved the focus
  };
  const types = ["keydown", "pointerdown", "input"];
  for (const t of types) window.addEventListener(t, on, true);
  w.end = () => { for (const t of types) window.removeEventListener(t, on, true); };
  w.giveBack = (s) => {
    const now = focusedTerminal();
    if (!was || !s || !now || now.id !== s.id) return;
    if (was.term && was.term !== now && insertPlace(was.term)) openTerminal(was.term.id, was.term.name);
    if (was.el && was.el.isConnected && was.el !== document.body) was.el.focus({ preventScroll: true });
  };
  return w;
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { svTextWhy, SV_SHELL_WAIT_MS };
}
