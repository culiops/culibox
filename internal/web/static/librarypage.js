"use strict";

// Settings > Library (design 2026-12-10 section 5, mock D1): the MCP servers and skills an agent can use in a box, as the same
// two-table page Credentials draws. loadLibrary fetches GET /api/library and paints `section.sec.ctab-sec` per kind from the
// rows librarymodel.js computes (libRowsFor: every cell's words live there, not here). The DOM is Credentials' own shape
// (credSecHead, credCellNode, credTable) built here, so desktop.css's table skin reaches it; no Credentials function is called.
//
// The add, view and remove flows are Task 19's: libpAddStart, libpView and libpRemove below are marked stubs it fills in.
// The tab is desktop-only (phone.css hides its button); there is no phone layout of this page.

// What the last GET /api/library returned: the entries, and the host counts ({skills, mcp}) or null when no bundle.
let libState = { entries: [], host: null };
// Each load takes a number; only the newest paints, so a slow earlier answer cannot overwrite a later one.
let libLoadSeq = 0;

const LIB_COLUMNS = ["Name", "From", "Version", "On in", ""];
// The two tables: data-group, the title, the glyph (icons.js), and the entry kind libRowsFor takes.
const LIB_GROUPS = [
  { key: "mcp", title: "MCP servers", glyph: "server", kind: "mcp" },
  { key: "skills", title: "Skills", glyph: "puzzle", kind: "skill" },
];

function libpEl(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text != null) e.textContent = text;
  return e;
}

// libpMonoSub: a machine value's sub-line. Where its column is too narrow it breaks after a "/" rather than inside a word: a
// <wbr> after each slash gives the line those places first. The text is unchanged.
function libpMonoSub(text, mono) {
  const d = libpEl("div", mono ? "c-sub mono" : "c-sub");
  const segs = String(text).split("/");
  segs.forEach((s, i) => {
    const last = i === segs.length - 1;
    d.appendChild(document.createTextNode(last ? s : s + "/"));
    if (!last) d.appendChild(document.createElement("wbr"));
  });
  return d;
}

// libpCell: one cell, as credCellNode draws one: the main text in .c-main (mono when it is a machine word), a muted cell for
// a state with nothing to say ("no project"), and an optional sub-line that may end in the chip.
//   o: {text, mono, muted, sub, subMono, chip}
function libpCell(o) {
  const td = libpEl("td", o.muted ? "muted" : "");
  const main = libpEl("div", "c-main" + (o.mono ? " mono" : ""));
  main.appendChild(libpEl("span", "c-nm", o.text));
  td.appendChild(main);
  if (o.sub) {
    const sub = libpMonoSub(o.sub, o.subMono);
    if (o.chip) sub.appendChild(libpEl("span", "chip chip-needs", o.chip));
    td.appendChild(sub);
  } else if (o.chip) {
    // A chip with no sub-line still sits in a .c-sub, so it takes the same place and gap.
    const sub = libpEl("div", "c-sub");
    sub.appendChild(libpEl("span", "chip chip-needs", o.chip));
    td.appendChild(sub);
  }
  return td;
}

// libpActionButton: View (a ghost button) or Remove… (the danger one), each named for its row. The handlers are Task 19's.
function libpActionButton(action, entry) {
  const remove = action === "remove";
  const b = libpEl("button", remove ? "btn btn-danger btn-sm" : "btn btn-ghost btn-sm", remove ? "Remove…" : "View");
  b.type = "button";
  b.setAttribute("aria-label", (remove ? "Remove " : "View ") + entry.name);
  b.onclick = () => (remove ? libpRemove(entry) : libpView(entry));
  return b;
}

// libpEntryOf: the API entry a row was made from (rows carry cells, not the entry).
function libpEntryOf(kind, name) {
  return libState.entries.find((e) => e && e.kind === kind && e.name === name) || { kind, name };
}

// libpRow: one <tbody class="crow"> per entry, its five cells.
function libpRow(r, kind) {
  const tb = libpEl("tbody", "crow");
  const tr = libpEl("tr");
  tr.appendChild(libpCell({ text: r.name, mono: true, sub: r.sub, subMono: r.subMono, chip: r.chip }));
  tr.appendChild(libpCell({ text: r.from }));
  tr.appendChild(libpCell({ text: r.version, mono: r.versionMono, muted: r.versionMuted }));
  tr.appendChild(libpCell({ text: r.on, muted: r.onMuted }));
  const act = libpEl("td", "ctab-act");
  const wrap = libpEl("div", "ent-act");
  const entry = libpEntryOf(kind, r.name);
  for (const a of r.actions) wrap.appendChild(libpActionButton(a, entry));
  act.appendChild(wrap);
  tr.appendChild(act);
  tb.appendChild(tr);
  return tb;
}

// libpTable: the group's table with one colgroup for the head and every row (desktop.css writes the column shares on it).
function libpTable(rows, kind) {
  const table = libpEl("table", "ctab tbl");
  const cols = libpEl("colgroup");
  for (let i = 0; i < LIB_COLUMNS.length; i++) cols.appendChild(libpEl("col"));
  table.appendChild(cols);
  const tr = libpEl("tr");
  for (const h of LIB_COLUMNS) {
    const th = libpEl("th", null, h);
    // The actions column has no heading to see; a screen reader still needs a name.
    if (!h) th.appendChild(libpEl("span", "sr-only", "Actions"));
    tr.appendChild(th);
  }
  table.appendChild(libpEl("thead")).appendChild(tr);
  for (const r of rows) table.appendChild(libpRow(r, kind));
  return table;
}

// libpSection: one card: the head (the glyph, the title, the count chip) and its table, as credSecHead and credSection.
function libpSection(g, rows) {
  const sec = libpEl("section", "sec ctab-sec");
  sec.dataset.group = g.key;
  sec.setAttribute("aria-label", g.title);
  const h = libpEl("div", "sec-h card-head");
  const title = libpEl("h2", "t-md w-600");
  title.appendChild(uiIcon(g.glyph, { size: 16 }));
  title.appendChild(document.createTextNode(g.title));
  h.append(title, libpEl("span", "chip tnum", String(rows.length)));
  sec.append(h, libpTable(rows, g.kind));
  return sec;
}

// libpHostLine: the foot line: what the machine's own agent setup adds to a box of the default account. "" with no host counts.
function libpHostLine(host) {
  if (!host || typeof host !== "object") return "";
  const n = (v) => (Number.isFinite(v) && v > 0 ? Math.floor(v) : 0);
  const skills = n(host.skills);
  const mcp = n(host.mcp);
  return "Your own Claude setup on this machine also reaches boxes of the default agent account: " +
    skills + (skills === 1 ? " skill, " : " skills, ") + mcp + (mcp === 1 ? " MCP server." : " MCP servers.");
}

// renderLibrary: paint the page from GET /api/library's answer.
function renderLibrary(view) {
  const v = view && typeof view === "object" ? view : {};
  libState = {
    entries: Array.isArray(v.entries) ? v.entries.filter((e) => e && typeof e === "object") : [],
    host: v.host && typeof v.host === "object" ? { skills: v.host.skills, mcp: v.host.mcp } : null,
  };
  const body = document.getElementById("library-body");
  if (!body) return;
  const nodes = LIB_GROUPS.map((g) => libpSection(g, libRowsFor(libState.entries, g.kind)));
  const line = libpHostLine(libState.host);
  if (line) nodes.push(libpEl("p", "lib-foot", line));
  body.replaceChildren(...nodes);
}

function setLibraryErr(msg) {
  const el = document.getElementById("library-err");
  if (el) el.textContent = msg || "";
}

// loadLibrary: the tab's loader (shell.js selectSettingsTab calls it whenever the tab is shown). A failed fetch leaves what is
// drawn and says why under it.
async function loadLibrary() {
  const seq = ++libLoadSeq;
  setLibraryErr("");
  const done = pendingRegion(document.getElementById("library-body"), "Loading the library…");
  let view;
  try {
    view = await api("/api/library");
  } catch (e) {
    if (seq === libLoadSeq) setLibraryErr("Could not load the library: " + e.message);
    return;
  } finally {
    done();
  }
  if (seq !== libLoadSeq) return;
  renderLibrary(view);
}

// STUB (Task 19): the Add from somewhere else… flow (the page head's one action).
function libpAddStart() {}
// STUB (Task 19): the View dialog of an added skill (its files as plain text, with Back).
function libpView(entry) { void entry; }
// STUB (Task 19): the Remove dialog of an added entry.
function libpRemove(entry) { void entry; }

if (typeof module !== "undefined" && module.exports) {
  module.exports = { libpHostLine, LIB_COLUMNS, LIB_GROUPS };
}
