"use strict";

// What the person picked on an agent's page and wrote about it, and the message that says so (spec "Agent pages", section 6). Pure: no
// DOM. PageBar (pagebar.js) holds the state and shows the message exactly as Paste types it.
//
// state = {groups: [{q, multi, names, on}], note, gone}: `groups` are pageClean's options with the picked names in `on`, in the page's
// order; `gone` says that a new version of the page no longer has something that was picked. Every function returns a new state.

function pickNew(options) {
  return { groups: (options || []).map((g) => ({ q: g.q, multi: !!g.multi, names: g.names.slice(), on: [] })), note: "", gone: false };
}

function pickPress(state, group, name) {
  const g = state.groups[group];
  if (!g || !g.names.includes(name)) return state;
  const was = g.on.includes(name);
  const on = g.multi ? g.names.filter((n) => (n === name ? !was : g.on.includes(n))) : was ? [] : [name];
  return Object.assign({}, state, { gone: false, groups: state.groups.map((x, i) => (i === group ? Object.assign({}, g, { on }) : x)) });
}

function pickNote(state, note) {
  return Object.assign({}, state, { note: String(note) });
}

// pickKeep: the agent wrote the page again. The note stays; a pick stays when its question still has it (the first group of that name).
function pickKeep(state, options) {
  const next = pickNew(options);
  let gone = state.gone;
  for (const g of state.groups) {
    if (!g.on.length) continue;
    const to = next.groups.find((x) => x.q === g.q);
    const on = to ? to.names.filter((n) => g.on.includes(n)).slice(0, to.multi ? undefined : 1) : [];
    if (to) to.on = on;
    if (on.length < g.on.length) gone = true;
  }
  return Object.assign(next, { note: state.note, gone });
}

// The control-character rule and the length of the review notes (notesmodel.js): one rule for everything the page pastes.
const pagePickNotes = () => (typeof stripControls === "function" ? { stripControls, MSG_MAX } : require("./notesmodel.js"));
const pagePickName = (s) => (typeof pageName === "function" ? pageName : require("./pageclean.js").pageName)(s);

function pagePickList(names) {
  const q = names.map((n) => '"' + n + '"');
  return q.length < 2 ? q.join("") : q.slice(0, -1).join(", ") + " and " + q[q.length - 1];
}

// pickMessage: {ok, text, why}. The page's words, a question too, stand in double quotes: the agent wrote them, and outside quotes they would
// read as the person's own ("I approve ..."). So does a file name that is more than one plain word. No newline at the end: a terminal
// could take it as Enter.
function pickMessage(state, file) {
  const { stripControls: strip, MSG_MAX: max } = pagePickNotes();
  const said = [];
  let own = "";
  for (const g of state.groups) {
    if (!g.on.length) continue;
    if (g.q === "") own = " I pick " + pagePickList(g.on) + ".";
    else said.push('"' + g.q + '": ' + pagePickList(g.on) + ".");
  }
  const note = strip(state.note).trim();
  if (!own && !said.length && !note) return { ok: false, text: "", why: "Pick an option or write a note first" };
  const name = pagePickName(file);
  const head = "In " + (/^[\p{L}\p{N}._-]+$/u.test(name) ? name : '"' + name + '"') + (own || ":") + (said.length ? " " + said.join(" ") : "");
  const text = head + (note ? "\nNote: " + note : "");
  return text.length > max ? { ok: false, text: "", why: "The note is too long to paste" } : { ok: true, text, why: "" };
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { pickNew, pickPress, pickNote, pickKeep, pickMessage };
}
