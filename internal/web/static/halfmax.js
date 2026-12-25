"use strict";

// A maximized pane, or one half of it (the agent, or the shell docked with it): what is stored, and what the strip that
// stands in for the hidden half says. Pure, no DOM; tabs.js holds the live state (maximized, maxInfo) and layout.js stores it.
//
// The live state beside the maximized cell:
//   half   "agent" or "shell": the half that fills the pane; null: the pane as a whole.
//   files  what the maximize hid of the Files dock, for Restore: {sid, pinned, full, off} (app.js drawerAside), true after a reload (only "it was open" is
//          stored), or null when Files was not open.
//   pane   {files} when the pane was already maximized before its half was, with what that maximize hid; else null.
//
// Everything consumed from sibling scripts is resolved at call time: globals in the page, required under node.

function halfDep(name) {
  const g = {
    needStripModel: typeof needStripModel === "function" ? needStripModel : null,
    stripLabel: typeof stripLabel === "function" ? stripLabel : null,
    bashCommand: typeof bashCommand === "function" ? bashCommand : null,
    deskDot: typeof deskDot === "function" ? deskDot : null,
  };
  return g[name] || require("./deskshell.js")[name];
}

// storedMax: the state as the layout snapshot keeps it. null (a pane maximized with nothing remembered) is a plain pane.
function storedMax(info) {
  const i = info || {};
  return { half: i.half || "pane", wasMax: !!i.pane, files: !!i.files, paneFiles: !!(i.pane && i.pane.files) };
}

// normalizeMax: a stored value -> the live state, or null for one this version does not know in full. The caller then
// restores nothing maximized: a half that cannot be trusted would hide a terminal for no reason the user can see.
function normalizeMax(raw) {
  if (!raw || typeof raw !== "object") return null;
  if (!["agent", "shell", "pane"].includes(raw.half)) return null;
  if (typeof raw.wasMax !== "boolean" || typeof raw.files !== "boolean" || typeof raw.paneFiles !== "boolean") return null;
  return {
    half: raw.half === "pane" ? null : raw.half,
    files: raw.files ? true : null,
    pane: raw.wasMax ? { files: raw.paneFiles ? true : null } : null,
  };
}

// agentStripModel -> {text, need, dot}: the strip that stands in for the agent's half. `need` draws it amber, and means what amber
// means everywhere on the desktop: the agent is blocked on you. A finished turn is said and stays neutral. An ask says what
// it asks to run, as the ask strip and the sidebar row do; one with no tool call claims none.
function agentStripModel(s, name) {
  const n = (s && (s.name || s.id)) || name || "agent";
  const m = s ? halfDep("needStripModel")(s) : null;
  const d = s ? halfDep("deskDot")(s) : { cls: "dot idle", title: "" }; // no record yet: the neutral dot
  if (!m || m.tone !== "block") {
    return { text: d.title ? n + " · " + d.title : n, need: false, dot: d.cls };
  }
  if (m.label === "asks") return { text: s.ask ? n + " asks to run " + (halfDep("bashCommand")(s.ask) || s.ask) : n + " asks: " + m.text, need: true, dot: d.cls };
  const label = halfDep("stripLabel")(m.label);
  return { text: n + " · " + label + (m.text && m.text !== label ? ": " + m.text : ""), need: true, dot: d.cls };
}

// shellStripModel -> {text, need}: the strip that stands in for the docked shell. `status` is its terminal's connection word.
function shellStripModel(label, s, status) {
  const state = s && s.exited ? "ended" : status && status !== "connected" ? status : "running";
  return { text: (label || "shell") + " · " + state, need: false };
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { storedMax, normalizeMax, agentStripModel, shellStripModel };
}
