"use strict";

// Settings > Library (design 2026-12-10 section 5): the MCP servers and skills an agent can use in a box, as the same
// two-table page Credentials draws. loadLibrary fetches GET /api/library and paints `section.sec.ctab-sec` per kind from the
// rows librarymodel.js computes (libRowsFor: every cell's words live there, not here). The DOM is Credentials' own shape
// (credSecHead, credCellNode, credTable) built here, so desktop.css's table skin reaches it; no Credentials function is called.
//
// The add, view and remove flows are below the loader: libpAddStart (step 1 asks for an address, step 2 shows what
// the check found), libpView (a file as plain text) and libpRemove. All of them are shell.js's askDialog; a View inside step 2 closes
// that dialog, shows the file, and asks step 2 again with its state kept (askDialog holds one dialog at a time).
// The update states, Update / Update…, "What is new" and Go back (1c) draw from libraryupdates.js: the row's update lines and its
// action line are built here from that file's model (libuCell), and the flows it starts are in that file too.
// The program folders table's row and the add step of a folder are libraryfolders.js'; a tool's row, the check of a download and its
// step 2 are librarytools.js'.
// The tab is desktop-only (phone.css hides its button); there is no phone layout of this page.

// What the last GET /api/library returned: the entries, the update rows, and whether "Add from this machine" is wired.
let libState = { entries: [], updates: null, fromHost: false };
// Each load takes a number; only the newest paints, so a slow earlier answer cannot overwrite a later one.
let libLoadSeq = 0;

const LIB_COLUMNS = ["Name", "From", "Version", "On in", ""];
// The tables: data-group, the title, the glyph (icons.js), and the entry kind libRowsFor takes.
const LIB_GROUPS = [
  { key: "mcp", title: "MCP servers", glyph: "server", kind: "mcp" },
  { key: "skills", title: "Skills", glyph: "puzzle", kind: "skill" },
  { key: "plugins", title: "Plugins", glyph: "plug", kind: "plugin" },
  { key: "folders", title: LIBF_KIND, glyph: "folder", kind: "folder" },
  { key: "tools", title: LIBT_KIND, glyph: "wrench", kind: "tool" },
];

// The Apps table of the catalog's apps, drawn after those above and only when the Library lists an app (an empty catalog draws no table): its
// rows are read-only (librarymodel.js libRowsFor, kind "app").
const LIB_APPS_GROUP = { key: "apps", title: "Apps", glyph: "layout-grid", kind: "app" };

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
//   o: {text, mono, muted, sub, subMono, chip, lines, cls}   lines: nodes drawn after the sub-line (the update states of a skill row);
//   cls: one more class on the td (the copied row's Version cell, R14)
function libpCell(o) {
  const td = libpEl("td", [o.muted ? "muted" : "", o.cls || ""].filter(Boolean).join(" "));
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
  if (o.lines) for (const n of o.lines) td.appendChild(n);
  return td;
}

// libpStateLines: a skill row's update states (libuCell), each one `.c-sub.lib-ustate` line under the description: the chip with the offered version after it, then the waiting / amber / muted lines, then "Updated 2 days ago" and
// the go-back link on the next line. The amber one is a class (`lib-warn`) so desktop.css's own rule colours it.
function libpStateLines(cell, entry) {
  const nodes = [];
  if (cell.chip) {
    const line = libpEl("div", "c-sub lib-ustate");
    line.appendChild(libpEl("span", "chip chip-needs", cell.chip));
    if (cell.chipVersion) line.appendChild(document.createTextNode(" " + cell.chipVersion));
    nodes.push(line);
  }
  for (const l of cell.nameLines) {
    if (l.text) nodes.push(libpEl("div", "c-sub lib-ustate" + (l.amber ? " lib-warn" : ""), l.text));
    if (l.link) {
      // The go-back link is a line of its own under "Updated N days ago", named for its row as the Update button is.
      const line = libpEl("div", "c-sub lib-ustate");
      const b = libpEl("button", "link", l.link);
      b.type = "button";
      b.setAttribute("aria-label", l.link + " of " + entry.name);
      b.onclick = () => libuBack(entry);
      line.appendChild(b);
      nodes.push(line);
    }
  }
  return nodes;
}

// libpUpdateButton: Update… (review first) or Update (text only): the app's small secondary button on a line of its own under View
// and Remove… (the actions column holds two on one line).
function libpUpdateButton(action, entry) {
  const wrap = libpEl("div", "ent-act lib-act2");
  const b = libpEl("button", "btn btn-sm", action === "review" ? LIBU_UPDATE_REVIEW : LIBU_UPDATE);
  b.type = "button";
  b.setAttribute("aria-label", "Update " + entry.name);
  b.onclick = () => libuUpdate(entry, b);
  wrap.appendChild(b);
  return wrap;
}

// libpActionButton: View (a ghost button) or Remove… (the danger one), each named for its row.
function libpActionButton(action, entry) {
  const remove = action === "remove";
  const b = libpEl("button", remove ? "btn btn-danger btn-sm" : "btn btn-ghost btn-sm", remove ? "Remove…" : "View");
  b.type = "button";
  b.setAttribute("aria-label", (remove ? "Remove " : "View ") + entry.name);
  b.onclick = () => (remove ? libpRemove(entry) : libpView(entry, b));
  return b;
}

// libpEntryOf: the API entry a row was made from (rows carry cells, not the entry).
function libpEntryOf(kind, name) {
  return libState.entries.find((e) => e && e.kind === kind && e.name === name) || { kind, name };
}

// libDesk: the desktop's own layout (one line for empty kinds, no From column of one value, the tools' fold). At 700px and below
// the page is as before.
function libDesk() {
  return typeof drawerDesktop !== "function" || drawerDesktop();
}

const LIB_FROM_HEAD = "From CuliBox, updated with it"; // said once, by the section head, in place of the From column
const LIB_NONE = "None added yet.";
const LIB_ADD_SOMEWHERE = "Add from somewhere else\u2026";
const LIB_ADD_MACHINE = "Add from this machine\u2026";
// The kinds that share one line while they have nothing.
const LIB_NONE_KINDS = ["skill", "plugin", "folder"];

// --- the Add menu (the page head's, and the empty kinds' line) ------------------------------------------------------------
// The pattern is Credentials' head menu (credAddMenuAttach): kitMenuButton rows, kitMenuKeys for the arrows, Esc closes and gives
// focus back to the trigger without also closing the page, a click elsewhere closes.
let libpMenu = null; // the open menu, { wrap, btn, pop }
let libpMenuWired = false;

function libpMenuClose(refocus) {
  if (!libpMenu) return;
  const m = libpMenu;
  libpMenu = null;
  m.pop.hidden = true;
  m.btn.setAttribute("aria-expanded", "false");
  if (refocus) m.btn.focus();
}

// libpMenuAttach(btn, label, items): wrap `btn`, which must have a parent, and give it a menu of [{label, run}].
function libpMenuAttach(btn, label, items) {
  libpMenuClose(false);
  const wrap = libpEl("div", "lib-addmenu");
  btn.parentElement.insertBefore(wrap, btn);
  const pop = libpEl("div", "menu");
  pop.setAttribute("role", "menu");
  pop.setAttribute("aria-label", label);
  pop.hidden = true;
  for (const it of items) {
    // Focus goes to the trigger first: a dialog the row opens gives focus back to it.
    pop.appendChild(kitMenuButton(it.label, "", false, () => { libpMenuClose(true); it.run(); }));
  }
  wrap.append(btn, pop);
  btn.setAttribute("aria-haspopup", "menu");
  btn.setAttribute("aria-expanded", "false");
  btn.onclick = () => {
    const open = libpMenu && libpMenu.wrap === wrap;
    libpMenuClose(false);
    if (open) return;
    libpMenu = { wrap, btn, pop };
    pop.hidden = false;
    btn.setAttribute("aria-expanded", "true");
    const first = pop.querySelector(".menu-item");
    if (first) first.focus();
  };
  wrap.addEventListener("keydown", (ev) => {
    if (!libpMenu || libpMenu.wrap !== wrap) return;
    if (ev.key === "Escape") { ev.preventDefault(); libpMenuClose(true); return; }
    kitMenuKeys(pop, ev);
  });
  if (!libpMenuWired && typeof document !== "undefined" && typeof document.addEventListener === "function") {
    libpMenuWired = true;
    document.addEventListener("click", (ev) => { if (libpMenu && !libpMenu.wrap.contains(ev.target)) libpMenuClose(false); });
  }
}

// libpAddMenuAttach: both ways to add, on a trigger (settingshead.js hands it the head's).
function libpAddMenuAttach(btn) {
  if (!btn || !btn.parentElement || btn.parentElement.classList.contains("lib-addmenu")) return;
  libpMenuAttach(btn, "Add to the library", [
    { label: LIB_ADD_SOMEWHERE, run: () => libpAddStart() },
    { label: LIB_ADD_MACHINE, run: () => libhAddStart() },
  ]);
}

// libpNone: the one line for the kinds with nothing in them, naming only those. `note`: the updates-off line, when Skills is one.
function libpNone(groups, note) {
  const sec = libpEl("section", "sec ctab-sec lib-none");
  sec.dataset.group = "none";
  const names = groups.map((g, i) => (i ? g.title.toLowerCase() : g.title));
  const title = names.length > 1 ? names.slice(0, -1).join(", ") + " and " + names[names.length - 1] : names[0];
  sec.setAttribute("aria-label", title);
  const row = libpEl("div", "lib-none-row");
  const text = libpEl("div", "lib-none-t");
  text.append(libpEl("b", null, title), libpEl("span", "t-sm muted", LIB_NONE));
  if (note) text.appendChild(libpEl("span", "t-sm muted", note));
  const b = libpEl("button", "btn btn-sm lib-none-add", "Add");
  b.type = "button";
  b.setAttribute("aria-label", "Add to the library");
  row.append(text, b);
  if (libpHostAvailable()) libpAddMenuAttach(b);
  else b.onclick = () => libpAddStart();
  sec.appendChild(row);
  return sec;
}

// libpRow: one <tbody class="crow"> per entry, its five cells (four without From). A folder has no version and no update state: its row is its own.
function libpRow(r, kind, noFrom) {
  const entry = libpEntryOf(kind, r.name);
  if (kind === "folder") return libfRow(r, entry);
  if (kind === "tool") return libtRowNode(r, entry, noFrom);
  const tb = libpEl("tbody", "crow");
  const tr = libpEl("tr");
  // An added skill or plugin carries its update states (the Version cell below is libRowVersion's alone); an MCP row has none.
  const upd = kind === "skill" || kind === "plugin" ? libuCell(entry, Date.now()) : null;
  tr.appendChild(libpCell({ text: r.name, mono: true, sub: r.sub, subMono: r.subMono, chip: r.chip, lines: upd ? libpStateLines(upd, entry) : null }));
  if (!noFrom) tr.appendChild(libpCell({ text: r.from }));
  // A copy from this machine says "copied <date>" (Q3), which is wider than the column: only that cell wraps (R14, desktop.css).
  tr.appendChild(libpCell({ text: r.version, mono: r.versionMono, muted: r.versionMuted, cls: r.versionWrap ? "lib-copied" : "" }));
  tr.appendChild(libpCell({ text: r.on, muted: r.onMuted }));
  const act = libpEl("td", "ctab-act");
  const wrap = libpEl("div", "ent-act");
  for (const a of r.actions) wrap.appendChild(libpActionButton(a, entry));
  // An app row has no View or Remove: its action is the words that say where it is turned on, as the link that goes there (the Apps block of
  // the first project it is on, pfv-apps.js pfappOpenFromLibrary).
  if (kind === "app") {
    wrap.classList.add("lib-act-app"); // its links stack and wrap inside the Actions column (desktop.css)
    const go = libpEl("button", "link", r.note);
    go.type = "button";
    go.onclick = () => { if (typeof pfappOpenFromLibrary === "function") pfappOpenFromLibrary(entry); };
    wrap.appendChild(go);
    // Then Turn on in each project the app fits, or a new project made for it when none does (pfv-appsenable.js, apps phase 1 F3).
    const make = typeof pfappenLibraryOffer === "function" ? pfappenLibraryOffer(entry) : null;
    if (make) wrap.appendChild(make);
  }
  act.appendChild(wrap);
  if (upd && upd.action) act.appendChild(libpUpdateButton(upd.action, entry));
  tr.appendChild(act);
  tb.appendChild(tr);
  return tb;
}

// libpTable: the group's table with one colgroup for the head and every row (desktop.css writes the column shares on it).
function libpTable(rows, kind, noFrom) {
  const table = libpEl("table", "ctab tbl");
  const columns = kind === "folder" ? LIBF_COLUMNS : LIB_COLUMNS.filter((c) => !(noFrom && c === "From"));
  if (noFrom) table.className += " lib-nofrom";
  const cols = libpEl("colgroup");
  for (let i = 0; i < columns.length; i++) cols.appendChild(libpEl("col"));
  table.appendChild(cols);
  const tr = libpEl("tr");
  for (const h of columns) {
    const th = libpEl("th", null, h);
    // The actions column has no heading to see; a screen reader still needs a name.
    if (!h) th.appendChild(libpEl("span", "sr-only", "Actions"));
    tr.appendChild(th);
  }
  table.appendChild(libpEl("thead")).appendChild(tr);
  // The tools' table shows a few, then "N more" (librarytools.js).
  const split = kind === "tool" && libDesk() && typeof libtSplit === "function" ? libtSplit(rows) : { shown: rows, folded: [] };
  for (const r of split.shown) table.appendChild(libpRow(r, kind, noFrom));
  if (split.folded.length) {
    const folded = split.folded.map((r) => libpRow(r, kind, noFrom));
    table.appendChild(libtMoreRow(split.folded, folded, columns.length));
    for (const tb of folded) table.appendChild(tb);
  }
  return table;
}

// libpSection: one card: the head (the glyph, the title, the count chip), an optional muted line under it (`note`: W7, W31) and its
// table, as credSecHead and credSection.
function libpSection(g, rows, note) {
  const sec = libpEl("section", "sec ctab-sec");
  sec.dataset.group = g.key;
  sec.setAttribute("aria-label", g.title);
  const h = libpEl("div", "sec-h card-head");
  const title = libpEl("h2", "t-md w-600");
  title.appendChild(uiIcon(g.glyph, { size: 16 }));
  title.appendChild(document.createTextNode(g.title));
  h.append(title, libpEl("span", "chip tnum", String(rows.length)));
  const noFrom = libDesk() && g.kind !== "folder" && rows.length > 0 && rows.every((r) => r.from === LIB_FROM_SHIPPED);
  if (noFrom) h.appendChild(libpEl("span", "lib-from t-sm muted", LIB_FROM_HEAD));
  sec.appendChild(h);
  // The MCP and Tools lines say what the head now says; the Skills line is about the updates check and stays.
  if (note && !(noFrom && (g.kind === "mcp" || g.kind === "tool"))) sec.appendChild(libpEl("p", "lib-headnote", note));
  sec.appendChild(libpTable(rows, g.kind, noFrom));
  return sec;
}

// renderLibrary: paint the page from GET /api/library's answer.
function renderLibrary(view) {
  const v = view && typeof view === "object" ? view : {};
  const hadHostButton = libState.fromHost === true;
  libState = {
    entries: Array.isArray(v.entries) ? v.entries.filter((e) => e && typeof e === "object") : [],
    updates: v.updates && typeof v.updates === "object" ? v.updates : null,
    fromHost: v.from_host === true, // "Add from this machine" is wired on the server: its head button is drawn (settingshead.js)
  };
  const body = document.getElementById("library-body");
  if (!body) return;
  // One line under a head: under MCP servers (W7) and under Skills when the check is off (W31), both only where the update service is
  // wired (`updates` is in the answer); under Tools always.
  const up = libState.updates;
  const notes = { mcp: up ? libuMcpHeadLine() : "", skills: libuOffLine(up), tools: typeof LIBT_HEAD === "string" ? LIBT_HEAD : "" };
  const nodes = [];
  const none = [];
  for (const g of LIB_GROUPS) {
    const rows = libRowsFor(libState.entries, g.kind);
    if (!rows.length && libDesk() && LIB_NONE_KINDS.includes(g.kind)) none.push(g);
    else nodes.push(libpSection(g, rows, notes[g.key]));
  }
  const appRows = libRowsFor(libState.entries, LIB_APPS_GROUP.kind);
  if (appRows.length) nodes.push(libpSection(LIB_APPS_GROUP, appRows, ""));
  if (none.length) nodes.push(libpNone(none, none.some((g) => g.kind === "skill") ? notes.skills : ""));
  const held = libDesk() ? libpHeldFocus(body) : "";
  body.replaceChildren(...nodes);
  if (held) libpRestoreFocus(body, held);
  // The head was painted before the answer came: draw it again when the answer changes whether its second button is there.
  if (libState.fromHost !== hadHostButton && typeof paintSettingsHead === "function") paintSettingsHead("library");
  // A check of a download that the list names, and an install to follow (librarytools.js).
  if (typeof libtAfterRender === "function") libtAfterRender(v);
}

// libpFocusKey: what names a button of the page across a repaint: its section, its tool and its accessible name ("N more" by its
// class: its number may change).
function libpFocusKey(body, el) {
  let group = "";
  let tool = "";
  for (let n = el; n && n !== body; n = n.parentElement) {
    group = group || n.getAttribute("data-group") || "";
    tool = tool || n.getAttribute("data-tool") || "";
  }
  const name = el.classList.contains("lib-more-t") ? "more" : el.getAttribute("aria-label") || el.textContent;
  return [group, tool, name].join("|");
}

// libpHeldFocus: the key of the focused button in the body, "" when focus is elsewhere.
function libpHeldFocus(body) {
  const at = document.activeElement;
  if (!at || at === body || typeof body.contains !== "function" || !body.contains(at)) return "";
  return libpFocusKey(body, at);
}

function libpRestoreFocus(body, key) {
  const to = Array.from(body.querySelectorAll("button")).find((b) => libpFocusKey(body, b) === key);
  if (to) to.focus({ preventScroll: true });
}

// libpHostAvailable: the page's head draws "Add from this machine…" only when the server says it can (GET /api/library from_host).
function libpHostAvailable() {
  return libState.fromHost === true;
}

function setLibraryErr(msg) {
  const el = document.getElementById("library-err");
  if (el) el.textContent = msg || "";
}

// loadLibrary: the tab's loader (shell.js selectSettingsTab calls it whenever the tab is shown). A failed fetch leaves what is
// drawn and says why under it.
async function loadLibrary() {
  const seq = ++libLoadSeq;
  // The tab is shown again: what the box VM can read may have changed since a folder row last asked (vmfolders.js).
  if (typeof vmrpForget === "function") vmrpForget();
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
  // An app row offers the projects the app fits (pfappenLibraryOffer), from the apps catalog: read it first, fresh each time (they move
  // with the projects; pfv-apps.js; a failure keeps the last read, or leaves it unread and the row offers nothing).
  const hasApp = view && Array.isArray(view.entries) && view.entries.some((e) => e && e.kind === "app");
  if (hasApp && typeof pfappLoadCatalog === "function") {
    await pfappLoadCatalog(true);
    if (seq !== libLoadSeq) return;
  }
  renderLibrary(view);
  // The nav item's count comes from the same answer, so it goes away by itself after an update (libraryupdates.js loads after this file).
  if (typeof libuSetCount === "function") libuSetCount(view && view.updates);
}

// ---------------------------------------------------------------------------------------------------------------------------
// The add, view and remove dialogs.

// The words. Each [Qn] string (proposals waiting on the founder, rule R12) is one constant, so it changes in one place.
const LIB_CHECKING = "Checking…"; // Q2: the pending line while an address is checked
const LIB_ADD_SKILLS_TITLE = "Add skills to the library?"; // Q2: several skills in one repository
const LIB_ADD_SKILLS_BTN = (n) => "Add " + n + (n === 1 ? " skill" : " skills"); // Q2
const LIB_SCRIPTS_NONE = "none"; // Q2
const LIB_BACK = "Back"; // Q2: closes a file view, back to the dialog it came from
const LIB_REMOVE_TITLE = (name) => "Remove " + name + " from the library?"; // Q2
const LIB_REMOVE_ON = (projects) => "It is on in: " + projects.join(", ") + ". Removing it turns it off there for new sessions."; // Q2
const LIB_REMOVE_NONE = "No project uses it."; // Q2
// An MCP server that runs from a tool (source.tool) outlives it: it stops working, and runs the program of a later tool of that name.
const LIB_REMOVE_SERVERS = (names) => (names.length === 1 ? "The MCP server " + names[0] + " runs from it and will stop working." :
  "The MCP servers " + names.join(", ") + " run from it and will stop working.");
// tokens: how many of the n servers have one.
const LIB_REMOVE_LATER = (n, tokens) => "If you add a tool under the same name with the same program later, " +
  (n === 1 ? "that server will run it" : "those servers will run it") +
  (tokens === 0 ? "." : n === 1 ? ", with its token." : tokens === n ? ", with their tokens." : ", with any token they have.");
const LIB_NOTE_MCP = "This is a live service: its owner can change what it offers at any time. It starts turned off in every project."; // Q1
const LIB_RUN_TITLE = (title, i, n) => title + " (" + i + " of " + n + ")"; // N2: step 2's title when several items are ticked in "Add from this machine"
const LIB_TAKEN = (name) => "The library already has an entry named " + name + "."; // Q5: a skill whose name is taken, unticked

// The rest of the dialogs' words.
const LIB_ADD_TITLE = "Add from somewhere else";
const LIB_ADD_LABEL = "Where is it?";
const LIB_ADD_PLACEHOLDER = "https://github.com/owner/repo, https://mcp.example.com/mcp or https://example.com/tool.tar.gz";
const LIB_ADD_HELP = "A git repository that holds skills or Claude Code plugins, the address of an MCP server, or a download of a program for Linux. " + LIBF_ADD_HELP; // P5, 3b, W4
const LIB_ADD_CHECK = "Check";
const LIB_ADD_CONFIRM = "Add to library";
const LIB_STEP2_TITLE = (name) => "Add " + name + " to the library?";
const LIB_NOTE_PINNED = "CuliBox keeps this exact version until you choose an update.";
const LIB_NOTE_OFF = "It starts turned off in every project.";
const LIB_NOTE_SKILL = LIB_NOTE_PINNED + " " + LIB_NOTE_OFF;
const LIB_NAME_LABEL = "Name";
const LIB_LOADING = "Loading…";
const LIB_FILE_FAIL = "Could not read this file.";
const LIB_BAD_ANSWER = "CuliBox could not read the answer to this check. Try again.";

// libpPost: the options of a JSON POST.
const libpPost = (body) => ({ method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
const libpNames = (v) => (Array.isArray(v) ? v.filter((x) => typeof x === "string" && x !== "") : []);

// libpHelp: the line under an input or a dialog's rows. `err` draws the server's words in the error tone.
function libpHelp(text, err) {
  return libpEl("p", err ? "lib-help err" : "lib-help", text);
}

// libpCloseAsk: close the open ask dialog as a cancel (a View inside step 2 leaves it to show the file).
function libpCloseAsk() {
  const d = document.getElementById("ask-modal");
  if (d && typeof d.close === "function") d.close("cancel");
}

// libpFetchText: GET a file as plain text. -> {text} | {err}
async function libpFetchText(url) {
  let res;
  try {
    res = await fetch(url);
  } catch (e) {
    return { err: (e && e.message) || LIB_FILE_FAIL };
  }
  if (!res.ok) {
    let msg = "";
    try { const b = await res.json(); msg = b && typeof b.error === "string" ? b.error : ""; } catch (_) { /* a body that is not JSON */ }
    if (res.status === 401 && typeof sysNoteSignedOut === "function") sysNoteSignedOut();
    return { err: msg || res.statusText || LIB_FILE_FAIL };
  }
  return { text: await res.text() };
}

// libpHidden: a character the reader cannot see or that changes how text reads: every Unicode format character (\p{Cf}: tag
// characters, zero-width, bidi and invisible-operator controls, soft hyphen), variation selectors, the Hangul fillers that draw
// blank, and the C0/C1 controls other than newline and tab. A variation selector is marked, except one U+FE0E or U+FE0F directly
// after an emoji-type character (\p{Extended_Pictographic}): that is the emoji's own presentation selector and hides nothing; a
// second selector after it, or one after any other character, is marked. A carriage return directly before a newline is a CRLF line end and
// is not marked; a lone one is. View shows each one as a marker built from its code point, so a skill cannot hide an instruction
// from the review. Text only; the stored file is not changed.
const libpHidden = /\p{Extended_Pictographic}[\uFE0E\uFE0F]?|[\u0000-\u0008\u000B\u000C\u000E-\u001F\u007F-\u009F\u115F\u1160\u3164\uFFA0\uFE00-\uFE0F]|\r(?!\n)|\p{Cf}|[\u{E0000}-\u{E007F}\u{E0100}-\u{E01EF}]/gu;
// The pattern's first branch takes an emoji-type character with the one selector that follows it, and the replacer hands that
// back as it was (no lookbehind: page scripts run on browsers without it); the selector's own run would otherwise be marked.
const libpEmoji = /^\p{Extended_Pictographic}/u;
function libpShowHidden(text) {
  return String(text).replace(libpHidden, (ch) => libpEmoji.test(ch) ? ch : "\u27E6U+" + ch.codePointAt(0).toString(16).toUpperCase().padStart(4, "0") + "\u27E7");
}

// libpFileDialog: files as plain text, one pre.mono each under its path, and one button that goes back. An info dialog has no Cancel.
//   items: [{path, text} | {path, err}]
function libpFileDialog(title, items) {
  const nodes = [];
  for (const it of items) {
    nodes.push(libpEl("p", "lib-file-path mono", it.path));
    nodes.push(it.err !== undefined ? libpHelp(it.err, true) : libpEl("pre", "mono lib-file-text", libpShowHidden(it.text)));
  }
  return askDialog({ title, info: true, cls: "lib-file", extra: nodes, confirmLabel: LIB_BACK });
}

// libpViewFiles: fetch each path (urlFor builds the URL) and show them; resolves when the dialog is closed. `btn` shows the pending
// line while the files load.
async function libpViewFiles(title, paths, urlFor, btn) {
  const load = () => Promise.all(paths.map(async (path) => Object.assign({ path }, await libpFetchText(urlFor(path)))));
  const items = btn ? await withPending(btn, LIB_LOADING, load) : await load();
  return libpFileDialog(title, items);
}

// The View of an added skill's or plugin's row: a skill's SKILL.md, a plugin's plugin.json, from the stored copy.
async function libpView(entry, btn) {
  if (!entry || (entry.kind !== "skill" && entry.kind !== "plugin") || typeof entry.name !== "string") return;
  const base = "/api/library/entries/" + entry.kind + "/" + encodeURIComponent(entry.name) + "/file?path=";
  const file = entry.kind === "plugin" ? ".claude-plugin/plugin.json" : "SKILL.md";
  await libpViewFiles(entry.name, [file], (path) => base + encodeURIComponent(path), btn);
}

// libpRemoveWords: what the Remove dialog says goes with the entry. LIB_REMOVE_NONE only when no project has the entry, or a server
// that runs from it, turned on.
function libpRemoveWords(entry) {
  const on = libpNames(entry.on_in);
  const servers = entry.kind !== "tool" ? [] : libState.entries.filter((e) => e && e.kind === "mcp" && e.source && e.source.type === "tool" && e.source.tool === entry.name);
  const words = [];
  if (on.length) words.push(LIB_REMOVE_ON(on));
  else if (!servers.some((s) => libpNames(s.on_in).length)) words.push(LIB_REMOVE_NONE);
  if (servers.length) {
    const named = servers.map((s) => (libpNames(s.on_in).length ? s.name + " (on in: " + libpNames(s.on_in).join(", ") + ")" : s.name));
    words.push(LIB_REMOVE_SERVERS(named), LIB_REMOVE_LATER(servers.length, servers.filter((s) => !!s.provider).length));
  }
  return words.join(" ");
}

// libpRemove: the Remove dialog of an added entry. A refusal (an entry a config.json project names, 409 library_in_config) says its
// words under the page; the list is read again after a removal.
async function libpRemove(entry) {
  if (!entry || typeof entry.name !== "string" || typeof entry.kind !== "string") return;
  const r = await askDialog({ danger: true, title: LIB_REMOVE_TITLE(entry.name), body: libpRemoveWords(entry), confirmLabel: "Remove" });
  if (r.outcome !== "confirm") return;
  setLibraryErr("");
  try {
    await api("/api/library/entries/" + encodeURIComponent(entry.kind) + "/" + encodeURIComponent(entry.name), { method: "DELETE" });
  } catch (e) {
    setLibraryErr(e.message);
    return;
  }
  await loadLibrary();
}

// libpScrollTop: a card that opens scrolled up is unreadable: askDialog's focus (Cancel, in step 2) scrolls a long list to the button
// row. After the dialog is asked, the list and its body go back to the top.
function libpScrollTop() {
  const list = document.getElementById("ask-extra");
  if (!list) return;
  list.scrollTop = 0;
  if (list.parentNode) list.parentNode.scrollTop = 0;
}

// libpGate: the dialog's OK is off while the typed text is empty, and while `blocked` (when given) says so. One function owns
// ok.disabled, so the name and the token step never overwrite each other. `reason` (when given) is OK's hover title while `blocked`
// holds: the words already on screen, never new ones. A real ok.disabled stays the gate (setDisabledReason would leave the button
// enabled on the desktop, and the ask dialog's click is unguarded). -> sync, for a control that changes what `blocked` says.
function libpGate(ok, input, blocked, reason) {
  const sync = () => {
    const off = typeof blocked === "function" && blocked();
    ok.disabled = String(input.value).trim() === "" || off;
    ok.title = off && reason ? reason : "";
  };
  input.oninput = sync;
  sync();
  return sync;
}

// libpBusy: another dialog is open. askDialog holds one at a time and answers a cancel at once when one is open; a step that
// went on anyway would let its ok-button sync or input gate touch that dialog's #ask-ok and #ask-input.
function libpBusy() {
  const open = document.getElementById("ask-modal");
  return !!(open && open.open);
}

// libpAskAddress: step 1. The help line sits under the input (askDialog has no slot there) and leaves with the dialog; after a
// refusal the server's words take its place. Under them sits the Fingerprint field of a download (librarytools.js, `dl`); a refusal
// about the fingerprint (dl.under) is said there. -> {outcome, value, fingerprint}
async function libpAskAddress(address, note, dl) {
  const opts = {
    title: LIB_ADD_TITLE, input: true, label: LIB_ADD_LABEL, placeholder: LIB_ADD_PLACEHOLDER,
    confirmLabel: LIB_ADD_CHECK, cancelLabel: "Cancel", wide: true,
  };
  if (address !== "") opts.value = address;
  // askDialog answers a cancel at once when another dialog is open (it holds one at a time): then this call opened nothing, and
  // its help line and gate must not touch that dialog's #ask-input.
  if (libpBusy()) return { outcome: "cancel", value: "" };
  const asked = askDialog(opts);
  const input = document.getElementById("ask-input");
  const ok = document.getElementById("ask-ok");
  const under = !!dl && dl.under && typeof libtFingerprintField === "function";
  const help = libpHelp((!under && note) || LIB_ADD_HELP, !under && !!note);
  let field = null;
  if (input) {
    input.after(help);
    if (ok) libpGate(ok, input);
    if (dl && typeof libtFingerprintField === "function") field = libtFingerprintField(input, help, ok, dl, under ? note : "");
  }
  const r = await asked;
  help.remove();
  return Object.assign({ fingerprint: field ? field.take() : "" }, r);
}

// libpKv: one row of the step 2 grid: the label, the value (a string, or a node when the cell holds more: the token step; amber when it
// asks for attention) and an optional View.
function libpKv(kvs, label, value, o) {
  const opt = o || {};
  kvs.appendChild(libpEl("span", "t-sm muted", label));
  const v = libpEl("span", "t-md" + (opt.warn ? " lib-warn" : ""));
  if (value && typeof value === "object") v.appendChild(value);
  else v.appendChild(document.createTextNode(value));
  if (opt.view) {
    const b = libpEl("button", "link", "View");
    b.type = "button";
    b.onclick = () => opt.view(b);
    v.appendChild(b);
  }
  kvs.appendChild(v);
}

const libpPlural = (n, one, many) => n + " " + (n === 1 ? one : many);

// Add from this machine (libraryhost.js) hands each ticked item to the same step 2 as an address does; these three are what differs.
// libpIsHost: the check answer says the files came from this machine (source "host").
const libpIsHost = (res) => !!(res && typeof res === "object" && res.source === "host");
// libpStepNotes: the note under step 2 of a skill or plugin. A copy from this machine has no update to choose (Q4: add it again), so it
// keeps only the second sentence.
const libpStepNotes = (res) => [[libpIsHost(res) ? LIB_NOTE_OFF : LIB_NOTE_SKILL]];
// libpRunTitle: N2, `<title> (<i> of <n>)` when several items were ticked (run = {i, n}); the plain title for one or no run.
const libpRunTitle = (title, run) => (run && run.n > 1 ? LIB_RUN_TITLE(title, run.i, run.n) : title);
// libpHostFacts: what the copy holds that looks like a secret, one amber line each, in the words Go sends (R26). They are facts, not a
// block: Add still works. Nodes for a check from this machine, none otherwise.
function libpHostFacts(res) {
  if (!libpIsHost(res)) return [];
  return libpNames(res.secrets).map((t) => libpEl("p", "lib-secret", t));
}

// libpSkillRows: the rows a skill adds to the step 2 grid (a skill declares no websites and no token: design 6.2). `view(paths, btn)`
// shows files of this skill.
function libpSkillRows(kvs, sk, view) {
  const instr = libpNames(sk.instructions);
  const scripts = libpNames(sk.scripts);
  const extra = libpNames(sk.extra);
  libpKv(kvs, "Instructions", libpPlural(instr.length, "file", "files") + ", " + libpPlural(Number(sk.lines) || 0, "line", "lines"), { view: (b) => view(instr, b) });
  if (scripts.length) libpKv(kvs, "Scripts", libpPlural(scripts.length, "script", "scripts") + " the agent can run: " + scripts.join(", "), { warn: true, view: (b) => view(scripts, b) });
  else libpKv(kvs, "Scripts", LIB_SCRIPTS_NONE);
  if (extra.length) libpKv(kvs, "Extra settings", extra.join(", "), { warn: true, view: (b) => view(["SKILL.md"], b) });
}

// libpCheckFile: the path of a skill's file in a check: the skill's name (the engine stages each skill under <check>/<name>/, and the
// name can differ from its repository folder), then the path within the skill folder.
const libpCheckFile = (sk, file) => sk.name + "/" + file;

// libpPartial: an add error that carries "added": some entries did go in before it failed (the answer's own status and code, R16).
const libpPartial = (e) => !!(e && e.body && Array.isArray(e.body.added) && e.body.added.length);

// libpAddFailed: what an add error leads to: back to step 1 with the server's words. After a partial add the list is read again first
// (what went in is on the page), and the check is gone on the server, so the same check is not offered again.
async function libpAddFailed(e) {
  if (libpPartial(e)) await loadLibrary();
  return { again: e.message };
}

// libpSkillStep: step 2 for a repository of skills. A View closes the dialog, shows the files, and asks again with the ticks kept.
// -> "cancel" | "added" | {again: words} (back to step 1 with these words)
async function libpSkillStep(res, run) {
  const skills = res.skills.filter((s) => s && typeof s === "object" && typeof s.name === "string");
  if (!skills.length) return { again: LIB_BAD_ANSWER }; // an answer whose entries are all unusable: nothing to ask about
  const many = skills.length > 1;
  const ticked = new Set(skills.filter((s) => !s.taken).map((s) => s.name));
  for (;;) {
    let viewing = null;
    let settled = false;
    let ok = null;
    const sync = () => {
      if (!ok) return;
      ok.disabled = ticked.size === 0;
      if (many) ok.textContent = LIB_ADD_SKILLS_BTN(ticked.size);
    };
    const viewOf = (sk) => async (files, btn) => {
      const items = await withPending(btn, LIB_LOADING, () => Promise.all(files.map(async (f) => {
        const path = libpCheckFile(sk, f);
        return Object.assign({ path: f }, await libpFetchText("/api/library/check/" + encodeURIComponent(res.check) + "/file?path=" + encodeURIComponent(path)));
      })));
      if (settled) return; // the dialog was closed while the files loaded
      viewing = { title: sk.name, items };
      libpCloseAsk();
    };
    const nodes = [libpEl("p", "lib-where", libpStr(res.where)), ...libpHostFacts(res)];
    const top = libpEl("div", "ac-kvs lib-kvs");
    libpKv(top, "Kind", "Skill");
    if (!libpIsHost(res)) {
      const upRow = libuStep2Row(res.follows, res.tag); // W36: how the address is followed (a string value: libpKv's text path)
      libpKv(top, upRow.k, upRow.v);
    } // a copy from this machine follows nothing (R13): no Updates row
    nodes.push(top);
    for (const sk of skills) {
      if (!many && !sk.taken) {
        libpSkillRows(top, sk, viewOf(sk));
        continue;
      }
      const block = libpEl("div", "lib-skill");
      const label = libpEl("label", "pfv-check");
      const box = libpEl("input");
      box.type = "checkbox";
      box.checked = ticked.has(sk.name);
      box.disabled = !!sk.taken;
      box.onchange = () => { if (box.checked) ticked.add(sk.name); else ticked.delete(sk.name); sync(); };
      label.append(box, libpEl("span", "pfv-check-t", sk.name));
      block.appendChild(label);
      if (sk.taken) {
        label.appendChild(libpEl("span", "pfv-check-d", LIB_TAKEN(sk.name)));
      } else {
        const kvs = libpEl("div", "ac-kvs lib-kvs");
        libpSkillRows(kvs, sk, viewOf(sk));
        block.appendChild(kvs);
      }
      nodes.push(block);
    }
    if (libpBusy()) return "cancel"; // opens nothing: sync() and the scroll below must not touch another dialog
    const asked = askDialog({
      title: libpRunTitle(many ? LIB_ADD_SKILLS_TITLE : LIB_STEP2_TITLE(skills[0].name), run), body: "", extra: nodes, notes: libpStepNotes(res),
      confirmLabel: many ? LIB_ADD_SKILLS_BTN(ticked.size) : LIB_ADD_CONFIRM, cancelLabel: "Cancel", focusCancel: true, wide: true, cls: "lib-check",
    });
    ok = document.getElementById("ask-ok");
    sync();
    libpScrollTop();
    const r = await asked;
    settled = true;
    if (viewing) {
      await libpFileDialog(viewing.title, viewing.items);
      continue;
    }
    if (r.outcome !== "confirm") return "cancel";
    try {
      await api("/api/library/add", libpPost({ check: res.check, skills: skills.filter((s) => ticked.has(s.name)).map((s) => s.name) }));
    } catch (e) {
      return libpAddFailed(e);
    }
    return "added";
  }
}

// libpTokenCell: the Token row's cell of a step 2 that asks for a token: the lead line, then the select of the tokens
// that may be sent to the host with the line that says where it goes and the muted line (one or several), or the amber "Add a token"
// line whose "Credentials" is a link (none). `pick` is the chosen token ("" = none); onPick(value) runs when the select changes; a
// refusal of the token (`err`) is the cell's last line in the error tone. -> {cell, select, clearErr}
function libpTokenCell(tok, pick, err, onPick) {
  const cell = libpEl("div", "lib-tokcell");
  cell.appendChild(libpEl("span", "", tok.lead));
  let select = null;
  if (tok.choices.length) {
    select = libpEl("select", "pfv-ctl pfv-select fld");
    select.setAttribute("aria-label", LIB_TOKEN_ONE);
    for (const c of [{ name: "" }].concat(tok.choices)) {
      const o = libpEl("option", "", c.name);
      o.value = c.name;
      select.appendChild(o);
    }
    select.value = pick;
    select.onchange = () => onPick(select.value);
    cell.appendChild(select);
    cell.appendChild(libpEl("span", "", tok.line));
    cell.appendChild(libpEl("span", "lib-muted", tok.note));
  } else {
    // The link opens Credentials > Tokens and closes this dialog (the same cancel a View inside step 2 gives).
    const need = libpEl("span", "lib-warn");
    need.appendChild(document.createTextNode(tok.need));
    const link = libpEl("button", "link", LIB_CREDENTIALS_LINK);
    link.type = "button";
    link.onclick = () => {
      libpCloseAsk();
      if (typeof openSettings === "function") openSettings("creds", "tokens");
    };
    need.appendChild(link);
    cell.appendChild(need);
  }
  let errNode = null;
  if (err) { errNode = libpHelp(err, true); cell.appendChild(errNode); }
  // clearErr: a refusal belongs to the token that was sent; choosing another one takes it away.
  return { cell, select, clearErr: () => { if (errNode) { errNode.remove(); errNode = null; } } };
}

// The add's refusals that keep step 2 open with the server's words under the Token row (C3). token_choice is not one of them: its
// token list was fixed when the address was checked, so it returns to step 1 (libpAddFailed) with the address kept.
const LIB_TOKEN_KEEPS = ["token_refused", "token_check_failed", "store_locked", "busy"];

// libpMcpStep: step 2 for an MCP server: the Name field takes the host's name; a name refusal (taken, reserved or bad_name: R15) asks again with the server's words.
// A server that asks for a token (res.auth "bearer": design 17.3) has a Token row of the tokens that list its host: Add waits for the name and for a
// token. The add then carries {check, name, token} and verifies the token with the server (up to ~15 s: the page's Add button carries the pending line).
// -> "cancel" | "added" | {again: words} (back to step 1 with these words)
async function libpMcpStep(res, run) {
  const tok = res.auth === "bearer" ? libTokenStep(res) : null;
  let name = libpStr(res.name);
  let note = "";
  let tokenNote = "";
  let pick = tok ? tok.pick : "";
  for (;;) {
    const where = libpEl("p", "lib-where", libpStr(res.url));
    const kvs = libpEl("div", "ac-kvs lib-kvs");
    let sync = () => {};
    let blocked = null;
    if (tok) {
      for (const r of tok.rows) libpKv(kvs, r.label, r.value);
      const t = libpTokenCell(tok, pick, tokenNote, (v) => { pick = v; t.clearErr(); sync(); });
      libpKv(kvs, LIB_TOKEN_ONE, t.cell);
      blocked = () => pick === "";
    } else {
      libpKv(kvs, "Kind", "MCP server");
      libpKv(kvs, "Websites", libpStr(res.host));
      libpKv(kvs, LIB_TOKEN_ONE, "none needed");
    }
    const nodes = [where, kvs];
    if (note) nodes.push(libpHelp(note, true));
    if (libpBusy()) return "cancel"; // opens nothing: the gate below must not touch another dialog's input
    const asked = askDialog({
      title: libpRunTitle(LIB_STEP2_TITLE(libpStr(res.name) || libpStr(res.host)), run), body: "", extra: nodes, notes: [[LIB_NOTE_MCP]], input: true, label: LIB_NAME_LABEL, value: name,
      confirmLabel: LIB_ADD_CONFIRM, cancelLabel: "Cancel", wide: true, cls: "lib-check",
    });
    const input = document.getElementById("ask-input");
    const ok = document.getElementById("ask-ok");
    // One gate for Add: a name, and (for a token server) a token that is chosen. A real ok.disabled stops both the click and Enter.
    // With no token to choose, the amber sentence on screen is Add's reason; with several, nothing existing says it, so there is no title.
    if (input && ok) sync = libpGate(ok, input, blocked, tok && !tok.choices.length ? tok.line : "");
    libpScrollTop();
    const r = await asked;
    if (ok) ok.title = ""; // the next dialog's Add must not keep this reason
    if (r.outcome !== "confirm") return "cancel";
    name = String(r.value).trim();
    note = "";
    tokenNote = "";
    try {
      if (tok) {
        // The dialog is closed while the server verifies the token: the page's Add button carries the pending line, as it does for the check.
        const btn = document.getElementById("set-act-library") || document.createElement("span");
        await withPending(btn, LIB_CHECKING, () => api("/api/library/add", libpPost({ check: res.check, name, token: pick })));
      } else {
        await api("/api/library/add", libpPost({ check: res.check, name }));
      }
    } catch (e) {
      if (!libpPartial(e)) {
        if (e.code === "name_taken" || e.code === "name_reserved" || e.code === "bad_name") { note = e.message; continue; }
        if (tok && LIB_TOKEN_KEEPS.includes(e.code)) { tokenNote = e.message; continue; }
      }
      return libpAddFailed(e);
    }
    return "added";
  }
}

const libpStr = (v) => (typeof v === "string" ? v : "");

// One Add from somewhere else at a time: its dialogs follow each other, and the page's button is pending between them.
let libpAdding = false;

// libpAddStart: the page head's one action. Step 1 asks for an address; a refusal asks again with the typed address; step 2 shows
// what the check found (skills, an MCP server, a plugin, a folder of programs or a tool); adding reloads the list. A marketplace answer first asks which plugin
// (libraryplugins.js): what it returns is the next request to check, which goes the same way as a typed address. A download's check runs
// on in the server, so the page holds it (librarytools.js): while it does, this action shows that check instead of asking for an address.
// opts.folder: asked for from "Add a folder by its path…": a held check does not take the place of the step.
async function libpAddStart(opts) {
  if (libpAdding) return;
  libpAdding = true;
  try {
    let address = "";
    let note = "";
    let next = null; // a request to check without asking for an address first
    // Step 1's Fingerprint field: what was typed, the address CuliBox wants one for, and whether `note` is about it.
    const dl = { fingerprint: "", askFor: "", under: false };
    let folder = !!(opts && opts.folder);
    for (;;) {
      let out;
      const held = !folder && typeof libtHeld === "function" ? libtHeld() : null;
      if (held) {
        address = held.address;
        dl.fingerprint = held.fingerprint;
        out = await libtShow(held);
      } else {
        if (next === null) {
          const r = await libpAskAddress(address, note, dl);
          if (r.outcome !== "confirm") return;
          address = String(r.value).trim();
          next = r.fingerprint ? { address, fingerprint: r.fingerprint } : { address };
        } else if (typeof next.address === "string") {
          address = next.address; // a refusal below asks again with the address that was checked
        }
        const body = next;
        next = null;
        // The page's Add button carries the pending line (the dialog is closed while the server checks).
        const btn = document.getElementById("set-act-library") || document.createElement("span");
        let res;
        try {
          res = await withPending(btn, LIB_CHECKING, () => api("/api/library/check", libpPost(body)));
        } catch (e) {
          note = e.message;
          dl.under = e.code === "no_fingerprint";
          if (dl.under) dl.askFor = address;
          continue;
        }
        if (res && res.kind === "tool" && res.tool && typeof libtHold === "function") {
          libtHold(res.check, address, dl.fingerprint, res.tool);
          folder = false; // a download was typed: it is the check to show
          continue;
        }
        if (res && res.kind === "mcp") out = await libpMcpStep(res);
        else if (res && res.kind === "marketplace") out = await libp2Which(res, address);
        else if (res && res.kind === "plugin") out = await libp2Step(res);
        else if (res && res.kind === "folder") out = await libfStep(res);
        else if (res && Array.isArray(res.skills) && res.skills.length) out = await libpSkillStep(res);
        else out = { again: LIB_BAD_ANSWER };
      }
      if (out === "cancel") return;
      if (out === "added") {
        await loadLibrary();
        return;
      }
      if (out.check) {
        next = out.check;
        continue;
      }
      note = out.again;
      dl.under = out.under === true;
      if (out.askFingerprint) dl.askFor = address;
    }
  } finally {
    libpAdding = false;
  }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { LIB_COLUMNS, LIB_GROUPS, LIB_APPS_GROUP };
}
