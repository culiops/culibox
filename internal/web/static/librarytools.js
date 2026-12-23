"use strict";

// Library slice 3b: tools, desktop. A tool is a program CuliBox downloads into its own store: a row
// says how it stands on this computer, a download is checked in the background (the check outlives its dialog), and an added tool can
// become an MCP server. This file holds the words, the Tools table's row and those flows; the tables, the dialogs' parts and the add
// flow itself are librarypage.js'.
//
// Classic script: loads BEFORE librarypage.js. Everything of another file (libpEl, libpKv, askDialog, api, libState, libfNeedsLine,
// ...) is read at call time only. Every top-level name here begins LIBT_ or libt.

// ---------------------------------------------------------------------------------------------------------------------------
// The words. Each is one constant.
const LIBT_KIND = "Tools"; // the table and the group
const LIBT_HEAD = "Tools from CuliBox are updated with CuliBox.";
const LIBT_NOT_INSTALLED = "Not installed";
const LIBT_INSTALLING = "Installing…";
const LIBT_READY = "Ready";
const LIBT_FAILED = "Install failed";
const LIBT_INSTALL = "Install";
const LIBT_CANCEL = "Cancel";
const LIBT_RETRY = "Try again";
const LIBT_LOG = "Show what happened";
const LIBT_UNINSTALL = "Uninstall…";
const LIBT_MCP = "Use as an MCP server…";
const LIBT_FROM_HOST = (host) => "Download from " + host;
const LIBT_NEWER = (version) => "CuliBox has " + version; // the installed version is older than CuliBox's
const LIBT_NO_SIGNIN = "CuliBox cannot sign gcloud in to Google Cloud yet, and gives it no credential.";
const LIBT_GOOGLE_HOSTS = "It reaches Google Cloud at hosts ending in googleapis.com. Add the ones a command needs to the project's Websites.";
const LIBT_ONE_HOST = (host) => "It reaches " + host + ". Add it to the project's Websites when it needs it.";
const LIBT_HOSTS = (hosts) => "It reaches " + hosts + ". Add them to the project's Websites when it needs them.";
const LIBT_NO_ARCH = "Not available for this computer's processor.";

// Under a tool a project turns on (the project page and the phone), and in New session.
const LIBT_NOT_YET = "Not installed yet.";
const LIBT_ITS_FAILED = "Its install failed.";
const LIBT_NOT_IN_BOX = "Not available in this box."; // the store cannot say why
const LIBT_COUNT = (n) => n + (n === 1 ? " tool" : " tools");
const LIBT_LEFT_OUT = (n) => LIBT_COUNT(n) + " left out";

const LIBT_UNINSTALL_TITLE = (name) => "Uninstall " + name + "?";
const LIBT_UNINSTALL_BTN = "Uninstall";
const LIBT_UNINSTALL_ON = (projects) => "It is on in: " + projects + '. Those projects keep it ticked and show "Not installed yet." until you install it again.';
const LIBT_UNINSTALL_KEEP = "Sessions that are running keep it.";

const LIBT_FP = "Fingerprint";
const LIBT_FP_HELP = "The publisher lists it next to the download, often in a file of checksums. Paste it, or the address of that file.";
const LIBT_CHECKING_FILE = "CuliBox is downloading and checking this file. This can take a few minutes.";
const LIBT_CAN_CLOSE = "You can close this. The check goes on.";
const LIBT_MB_OF = (done, total) => done + " MB of " + total + " MB";
const LIBT_MB = (n) => n + " MB"; // the size of the download is not known
const LIBT_SEE_RESULT = "See the check result…";

const LIBT_ROW_KIND = "Kind";
const LIBT_KIND_ONE = "Tool";
const LIBT_ROW_FROM = "Downloaded from";
const LIBT_ROW_SIZE = "Size";
const LIBT_ROW_VERSION = "Version";
const LIBT_ROW_PUBLISHED = "Published";
const LIBT_ROW_PROGRAMS = "Programs it adds";
const LIBT_ROW_SCRIPTS = "Runs install scripts";
const LIBT_SCRIPTS_NO = "no"; // a release file runs none
const LIBT_RECENT = "This version is less than two weeks old. Problems in a new release are often found in its first two weeks.";
const LIBT_NO_DATE = "CuliBox could not tell when this was published.";
const LIBT_NO_PROGRAM = "No program was found in this download.";
const LIBT_NOTE = "CuliBox keeps this exact version and never updates it by itself. It starts turned off in every project.";

const LIBT_MCP_TITLE = (tool) => "Use " + tool + " as an MCP server";
const LIBT_MCP_PROGRAM = "Program";
const LIBT_MCP_ARGS = "Arguments";
const LIBT_MCP_TOKEN = "Token it needs";
const LIBT_MCP_SPLIT = "Split at spaces; quotes are not read.";
const LIBT_MCP_NONE = "none";
const LIBT_MCP_ADD = "Add MCP server";

const LIBT_POLL_MS = 2000;
const LIBT_POLL_MAX_MS = 30000; // while CuliBox does not answer, ask twice as far apart each time, up to this
const LIBT_ASK_MS = 10000; // a request with no answer by then has failed
const LIBT_BYTES_MB = 1048576; // the server's "MB" (its limits are shifted by 20 bits)

const libtSlower = (ms) => Math.min(ms * 2, LIBT_POLL_MAX_MS);
const libtStr = (v) => (typeof v === "string" ? v : "");
const libtStrs = (v) => (Array.isArray(v) ? v.filter((x) => typeof x === "string" && x !== "") : []);
const libtObjs = (v) => (Array.isArray(v) ? v.filter((x) => x && typeof x === "object") : []);
const libtTool = (e) => (e && e.tool && typeof e.tool === "object" ? e.tool : {});

// ---------------------------------------------------------------------------------------------------------------------------
// The model of a row (no DOM).

// libtState: how a tool stands, "" without a tool store. A cancelled install is what the user wanted, never a failure.
function libtState(tool) {
  const state = libtStr(tool.state);
  return state === "failed" && tool.failed_code === "cancelled" ? "not_installed" : state;
}

// libtInstallFailed: the last install failed: of the tool itself, or (with state "ready") of a newer version while the old one works.
function libtInstallFailed(tool) {
  const state = libtState(tool);
  if (state === "failed") return true;
  return state === "ready" && tool.failed_code !== "cancelled" && (libtStr(tool.failed_code) !== "" || libtStr(tool.failed_text) !== "");
}

// libtNeedsAttention: a box of a project cannot get this tool as things stand.
function libtNeedsAttention(entry) {
  const tool = libtTool(entry);
  return ["not_installed", "failed", "no_arch", "unknown"].includes(libtState(tool)) || libtNotShared(tool);
}

// libtNeed: why a box of a project that turns the tool on would not get it, as a problem for librarymodel.js libProblems: its words
// and, where one click helps, the action's. null for a tool a box gets, and where there is no tool store to say. name: the tool's, for
// the Mac line, which names what it is about.
function libtNeed(tool, name) {
  switch (libtState(tool)) {
    case "not_installed": return { code: "tool_missing", text: LIBT_NOT_YET, action: LIBT_INSTALL };
    case "installing": return { code: "tool_installing", text: LIBT_INSTALLING, muted: true };
    case "failed": return { code: "tool_failed", text: LIBT_ITS_FAILED, action: LIBT_LOG };
    case "no_arch": return { code: "tool_arch", text: LIBT_NO_ARCH };
    case "unknown": return { code: "tool_unknown", text: libtStr(tool.failed_text) || LIBT_NOT_IN_BOX };
    default: return libtNotShared(tool) ? { code: "vm_not_shared", text: libtVMLine(name) } : null;
  }
}

// libtNotShared: the tool is ready, and on this Mac the box VM does not see its files before a restart (the list's not_shared).
const libtNotShared = (tool) => libtState(tool) === "ready" && tool.not_shared === true;
// libtVMLine: accessmodel.js' line for it, the words a left-out line has, a bare name behind typeof (see librarymodel.js libHolds).
function libtVMLine(name) {
  const line = typeof mcpLineText === "function" ? mcpLineText : require("./accessmodel.js").mcpLineText;
  return line({ name, code: "vm_not_shared" }, false);
}

// For librarymodel.js and spawnpreview.js: the New session summary's part, the Library row's part and the summary's amber part.
function libtCountPart(n) { return LIBT_COUNT(n); }
function libtReachPart(names) { return LIBT_KIND + " " + names.join(", "); }
function libtLeftOutWord(n) { return LIBT_LEFT_OUT(n); }

// libtRow: what librarymodel.js libRowsFor adds to a tool's row. `versionNew`: CuliBox was updated and pins a newer version than the
// one installed, which keeps working. `lines`: what runs across the whole row. `actions`: in the order they stack.
function libtRow(e) {
  const t = libtTool(e);
  const shipped = e.origin === "shipped";
  const state = libtState(t);
  const version = libtStr(t.version);
  const installed = libtStr(t.installed);
  const older = installed !== "" && version !== "" && installed !== version;
  const host = libtStr(t.host);
  const sub = shipped ? libtStr(e.description) : host !== "" ? LIBT_FROM_HOST(host) : "";

  let chip = null;
  if (state === "ready") chip = { text: LIBT_READY, cls: "chip-ok" };
  else if (state === "installing") chip = { text: LIBT_INSTALLING, cls: "chip-dot libt-installing" };
  else if (state === "failed") chip = { text: LIBT_FAILED, cls: "chip-error" };
  else if (state === "not_installed") chip = { text: LIBT_NOT_INSTALLED, cls: "" };

  const lines = [];
  const hosts = libtStrs(t.hosts);
  if (t.notice === "no_signin") lines.push({ text: LIBT_NO_SIGNIN, amber: true }, { text: LIBT_GOOGLE_HOSTS, amber: false });
  else if (hosts.length) lines.push({ text: hosts.length === 1 ? LIBT_ONE_HOST(hosts[0]) : LIBT_HOSTS(hosts.join(", ")), amber: false });
  if (state === "no_arch") lines.push({ text: LIBT_NO_ARCH, amber: true });
  if (libtNotShared(t)) lines.push({ text: libtVMLine(e.name), amber: true });
  const failedBeside = state === "ready" && libtInstallFailed(t);
  if ((state === "unknown" || failedBeside) && libtStr(t.failed_text) !== "") lines.push({ text: t.failed_text, amber: true });

  const actions = [];
  if (state === "not_installed") actions.push("install");
  else if (state === "installing") actions.push("cancel");
  else if (state === "failed") actions.push("retry", "log");
  else if (state === "ready") {
    // A newer version that failed to install is tried again, in the words its line under the row ends with.
    if (shipped && older) actions.push(failedBeside ? "retry" : "install");
    if (failedBeside) actions.push("log");
    if (shipped) actions.push("uninstall");
  }
  if (!shipped) actions.push(...(state === "ready" ? ["remove", "mcp"] : ["remove"]));

  return {
    sub, subMono: false, chip, lines, actions,
    version: older ? installed : version, versionNew: older ? LIBT_NEWER(version) : "",
  };
}

// ---------------------------------------------------------------------------------------------------------------------------
// The row (browser only).

// The actions of a row: the word, the button's look, the words of its accessible name around the tool's, and what it does.
const LIBT_ACTIONS = {
  install: { text: LIBT_INSTALL, cls: "btn btn-sm", name: (n) => "Install " + n, run: (e, b) => libtPost(e.name, "install", b, LIBT_INSTALLING) },
  retry: { text: LIBT_RETRY, cls: "btn btn-sm", name: (n) => "Try again to install " + n, run: (e, b) => libtPost(e.name, "install", b, LIBT_INSTALLING) },
  cancel: { text: LIBT_CANCEL, cls: "btn btn-ghost btn-sm", name: (n) => "Cancel the install of " + n, run: (e, b) => libtPost(e.name, "cancel", b, LIBT_CANCEL) },
  log: { text: LIBT_LOG, cls: "btn btn-ghost btn-sm", name: (n) => "Show what happened to " + n, run: (e, b) => libtShowLog(e, b, () => libtRowControl(e.name)) },
  uninstall: { text: LIBT_UNINSTALL, cls: "btn btn-ghost btn-sm", name: (n) => "Uninstall " + n, run: (e, b) => libtUninstall(e, b) },
  mcp: { text: LIBT_MCP, cls: "btn btn-ghost btn-sm", name: (n) => "Use " + n + " as an MCP server", run: (e, b) => libtMcp(e, b) },
};

function libtActionButton(action, entry) {
  let b;
  let run;
  if (action === "remove") {
    b = libpActionButton("remove", entry);
    run = b.onclick;
  } else {
    const a = LIBT_ACTIONS[action];
    b = libpEl("button", a.cls, a.text);
    b.type = "button";
    b.setAttribute("aria-label", a.name(entry.name));
    run = () => a.run(entry, b);
  }
  // A refused click's reason is about that click: the next one on the row takes it away.
  b.onclick = () => { libtForget(entry.name); return run(); };
  return b;
}

// ---- "N more" -------------------------------------------------------------------------------------------------------------
// The desktop table shows LIBT_SHOWN rows, then folds the rest. A row is never folded when there is something to see or do in
// it: installed, installing, failed, unknown or not for this computer, added by the user (it can be removed), on in a project or
// in every box, carrying an amber line or a refusal.
const LIBT_SHOWN = 3;
const LIBT_MORE = (n) => n + " more";
const LIBT_NONE_INSTALLED = "none installed";
let libtMoreOpen = false; // kept through a repaint, not stored

function libtPinned(r) {
  const entry = libpEntryOf("tool", r.name);
  const t = libtTool(entry);
  const state = libtState(t);
  return (state !== "" && state !== "not_installed") || libtStr(t.installed) !== "" || r.actions.includes("remove") ||
    entry.every_box === true || libtStrs(entry.on_in).length > 0 || r.lines.some((l) => l.amber) || libtRefused.has(r.name);
}

// libtSplit: the rows to show and the rows to fold, each in the list's order. One row alone is not folded.
function libtSplit(rows) {
  let room = LIBT_SHOWN - rows.filter(libtPinned).length;
  const shown = [];
  const folded = [];
  for (const r of rows) {
    if (libtPinned(r) || room-- > 0) shown.push(r);
    else folded.push(r);
  }
  return folded.length > 1 ? { shown, folded } : { shown: rows, folded: [] };
}

// libtMoreRow: the "N more" row over the folded rows' <tbody>s, which it shows and hides.
function libtMoreRow(rows, tbodies, span) {
  const tb = libpEl("tbody", "lib-more");
  const tr = libpEl("tr");
  const td = libpEl("td");
  td.setAttribute("colspan", String(span));
  const b = libpEl("button", "btn btn-ghost btn-sm lib-more-t");
  b.type = "button";
  const chev = libpEl("span", "lib-chev", "\u203a");
  chev.setAttribute("aria-hidden", "true");
  b.append(chev, document.createTextNode(LIBT_MORE(rows.length)));
  const paint = () => {
    b.setAttribute("aria-expanded", libtMoreOpen ? "true" : "false");
    for (const x of tbodies) x.hidden = !libtMoreOpen;
  };
  b.onclick = () => { libtMoreOpen = !libtMoreOpen; paint(); };
  paint();
  td.appendChild(b);
  if (rows.every((r) => libtState(libtTool(libpEntryOf("tool", r.name))) === "not_installed")) td.appendChild(libpEl("span", "t-sm muted", LIBT_NONE_INSTALLED));
  tr.appendChild(td);
  tb.appendChild(tr);
  return tb;
}

// libtRowNode: one tool's <tbody>, from its libRowsFor row: the five cells, then the lines that run across all of them.
function libtRowNode(r, entry, noFrom) {
  const tb = libpEl("tbody", "crow");
  tb.setAttribute("data-tool", r.name);
  const tr = libpEl("tr");
  const name = libpCell({ text: r.name, mono: true, sub: libpShowHidden(r.sub) });
  if (r.chip) name.children[0].appendChild(libpEl("span", ("chip " + r.chip.cls).trim(), r.chip.text));
  tr.appendChild(name);
  if (!noFrom) tr.appendChild(libpCell({ text: r.from }));
  tr.appendChild(libpCell({ text: libpShowHidden(r.version), sub: libpShowHidden(r.versionNew) }));
  tr.appendChild(libpCell({ text: r.on, muted: r.onMuted }));
  const act = libpEl("td", "ctab-act");
  const wrap = libpEl("div", "ent-act");
  for (const a of r.actions) wrap.appendChild(libtActionButton(a, entry));
  act.appendChild(wrap);
  tr.appendChild(act);
  tb.appendChild(tr);
  if (r.lines.length) {
    const long = libpEl("tr", "libt-long");
    const td = libpEl("td");
    td.setAttribute("colspan", String(tr.children.length));
    for (const l of r.lines) td.appendChild(libpEl("div", l.amber ? "c-sub lib-warn" : "c-sub", libpShowHidden(l.text)));
    long.appendChild(td);
    tb.appendChild(long);
  }
  const said = libtRefusalRow(entry, tr.children.length);
  if (said) tb.appendChild(said);
  return tb;
}

// ---- A refused click ----------------------------------------------------------------------------------------------------------
// The server's reason stands on the tool's own row, where the click was: the page's foot is far below the table. It goes with the next
// click on the row, with a change of the tool's state, and with the tab (shell.js selectSettingsTab).

const libtRefused = new Map(); // tool name -> {text, state: the tool's when it was refused}
const libtStateKey = (entry) => { const t = libtTool(entry); return [libtState(t), libtStr(t.installed), libtStr(t.failed_code)].join(" "); };

// libtRowOf: a tool's row as the table draws it now, null with none.
function libtRowOf(name) {
  const body = document.getElementById("library-body");
  return (body && Array.from(body.querySelectorAll("tbody.crow")).find((r) => r.getAttribute("data-tool") === name)) || null;
}

// libtRefusalRow: the reason's line for a tool's row, null with none to say.
function libtRefusalRow(entry, span) {
  const said = libtRefused.get(entry.name);
  if (!said) return null;
  if (said.state !== libtStateKey(entry)) { libtRefused.delete(entry.name); return null; }
  const tr = libpEl("tr", "libt-long libt-refused");
  const td = libpEl("td");
  td.setAttribute("colspan", String(span));
  td.appendChild(libpEl("div", "c-sub lib-warn", libpShowHidden(said.text)));
  tr.appendChild(td);
  return tr;
}

function libtForget(name) {
  libtRefused.delete(name);
  const tb = libtRowOf(name);
  const line = tb && tb.querySelector("tr.libt-refused");
  if (line) line.remove();
}

// libtRefuse: put the reason on the tool's row. false when the table has no such row.
function libtRefuse(name, text) {
  const tb = libtRowOf(name);
  const entry = libtEntries().find((e) => e.name === name);
  if (!tb || !entry) return false;
  libtForget(name);
  libtRefused.set(name, { text, state: libtStateKey(entry) });
  const line = libtRefusalRow(entry, tb.children[0].children.length);
  line.querySelector("div").setAttribute("role", "alert"); // said once: a redraw draws it without
  tb.appendChild(line);
  return true;
}

// libtLeave: the tab is left, or shown afresh.
function libtLeave() {
  libtCancelled.clear();
  for (const name of Array.from(libtRefused.keys())) libtForget(name);
}

// Tools whose Cancel was taken and whose row has not settled yet: the server does not wait for the job, so a read right
// after may still say installing.
const libtCancelled = new Set();

// libtSettleCancelled: after a read. A cancelled tool that settled by folding under "N more" took the focus its Cancel had
// with it, so "N more" takes it, unless the user has focused something else since (which also forgets the tool).
function libtSettleCancelled() {
  for (const name of Array.from(libtCancelled)) {
    const row = libtRowOf(name);
    const at = document.activeElement;
    const idle = !at || at === document.body;
    if (row && libtState(libtTool(libpEntryOf("tool", name))) === "installing") {
      if (!idle && !row.contains(at)) libtCancelled.delete(name);
      continue;
    }
    libtCancelled.delete(name);
    if (row && row.hidden && idle) libtFocusRow(name, "", { preventScroll: true });
  }
}

// libtFocusRow: the focus back on a row's button by its accessible name, else on the row's first one; a row folded under a
// closed "N more" has no button to take it, so "N more" does. how: focus()'s options.
function libtFocusRow(name, label, how) {
  const tb = libtRowOf(name);
  if (tb && tb.hidden) {
    const more = document.getElementById("library-body").querySelector("button.lib-more-t");
    if (more) more.focus(how);
    return;
  }
  const buttons = tb ? Array.from(tb.querySelectorAll("button")) : [];
  const to = buttons.find((b) => b.getAttribute("aria-label") === label) || buttons[0];
  if (to) to.focus(how);
}

// libtHeldFocus: which row's button has the focus inside `box`, for a redraw to give it back; null when none has.
function libtHeldFocus(box) {
  const at = document.activeElement;
  if (!at || !box.contains(at)) return null;
  for (let n = at; n && n !== box; n = n.parentNode) {
    const name = n.getAttribute("data-tool");
    if (name) return { name, label: at.getAttribute("aria-label") };
  }
  return null;
}

const libtPath = (name, action) => "/api/library/entries/tool/" + encodeURIComponent(name) + "/" + action;

// libtPost: a click on Install, Cancel or Uninstall. A refusal says its words on the tool's row; the list is read again either way.
async function libtPost(name, action, btn, pending) {
  setLibraryErr("");
  try {
    await withPending(btn, pending, () => api(libtPath(name, action), { method: "POST" }));
    if (action === "cancel") libtCancelled.add(name);
  } catch (e) {
    if (!libtRefuse(name, e.message)) setLibraryErr(e.message);
    // The button was disabled while the request was out, which drops its focus. Back to it, unless the user went elsewhere.
    const at = document.activeElement;
    if (!at || at === document.body || at === btn) libtFocusRow(name, btn.getAttribute("aria-label"));
  }
  await libtRefresh();
  // The list no longer has the tool: its reason has no row to stand on.
  const said = libtRefused.get(name);
  if (said && !libtRowOf(name)) {
    libtRefused.delete(name);
    setLibraryErr(said.text);
  }
}

async function libtUninstall(entry, btn) {
  const on = libtStrs(entry.on_in);
  const first = on.length ? LIBT_UNINSTALL_ON(on.join(", ")) : LIB_REMOVE_NONE;
  const r = await askDialog({ danger: true, title: LIBT_UNINSTALL_TITLE(entry.name), body: first + " " + LIBT_UNINSTALL_KEEP, confirmLabel: LIBT_UNINSTALL_BTN });
  if (r.outcome !== "confirm") return;
  await libtPost(entry.name, "uninstall", btn, LIBT_UNINSTALL_BTN);
}

// libtRowControl: a tool's "Show what happened" as the table draws it now, else its row's first button; null with no row.
function libtRowControl(name) {
  const tb = libtRowOf(name);
  if (!tb) return null;
  const buttons = Array.from(tb.querySelectorAll("button"));
  return buttons.find((b) => b.textContent === LIBT_LOG) || buttons[0] || null;
}

// libtShowLog: why the last install failed, then the last lines of what it said, as plain text. again: what to focus on close when a
// redraw replaced `btn` meanwhile.
async function libtShowLog(entry, btn, again) {
  const log = await withPending(btn, LIB_LOADING, () => libpFetchText(libtPath(entry.name, "log")));
  const t = libtTool(entry);
  const nodes = [];
  if (libtInstallFailed(t) && libtStr(t.failed_text) !== "") nodes.push(libpHelp(libpShowHidden(t.failed_text), true));
  nodes.push(log.err !== undefined ? libpHelp(log.err, true) : libpEl("pre", "mono lib-file-text", libpShowHidden(log.text)));
  await askDialog({ title: entry.name, info: true, cls: "lib-file", extra: nodes, confirmLabel: LIB_BACK });
  // The button was disabled while the log was read, so the dialog did not see it as its opener and gives the focus back to nothing.
  const to = btn.isConnected === false ? again && again() : btn;
  if (to) to.focus();
}

// ---------------------------------------------------------------------------------------------------------------------------
// The list while something is installing.

let libtTimer = null;
let libtListMs = LIBT_POLL_MS; // how long the next look at the list waits
let libtSeq = 0;
// What the Tools table was last drawn from: it is drawn again only when this changes, so a button does not lose focus every 2 s.
let libtDrawn = "";

const libtEntries = () => libState.entries.filter((e) => e.kind === "tool");

// libtWatch: ask again while a tool is installing.
function libtWatch() {
  if (libtTimer !== null || !libtEntries().some((e) => libtState(libtTool(e)) === "installing")) return;
  libtTimer = setTimeout(() => { libtTimer = null; libtRefresh(); }, libtListMs);
}

// libtAnswered: the list was read, so a long wait that was set while it could not be is over.
function libtAnswered() {
  if (libtListMs === LIBT_POLL_MS) return;
  libtListMs = LIBT_POLL_MS;
  if (libtTimer !== null) clearTimeout(libtTimer);
  libtTimer = null;
}

// libtShare: the project page keeps a list of its own (pfv-library.js pflAdopt): it gets each one the tab reads.
function libtShare() {
  if (typeof pflAdopt === "function") pflAdopt(libState.entries);
}

// libtAfterRender: renderLibrary drew GET /api/library's answer.
function libtAfterRender(view) {
  libtShare();
  libtAnswered();
  libtDrawn = JSON.stringify(libtEntries());
  libtAdopt(view.checking);
  libtWatch();
}

// libtRefresh: read the list again without loadLibrary's "Loading…", and keep what is under the page.
async function libtRefresh() {
  const load = libLoadSeq;
  const seq = ++libtSeq;
  let view;
  try {
    view = await api("/api/library", { timeoutMs: LIBT_ASK_MS });
  } catch (e) {
    if (e.status === 401) return;
    libtListMs = libtSlower(libtListMs);
    libtWatch(); // a blip is not an end
    return;
  }
  libtAnswered();
  // A newer read, this one's or the tab's own, paints instead. It may fail, so this one still goes on asking.
  if (load !== libLoadSeq || seq !== libtSeq || !view) {
    libtWatch();
    return;
  }
  libState.entries = libtObjs(view.entries);
  libtShare();
  const now = JSON.stringify(libtEntries());
  const body = document.getElementById("library-body");
  const old = body && Array.from(body.children).find((s) => s.getAttribute("data-group") === "tools");
  if (old && now !== libtDrawn) {
    libtDrawn = now;
    const group = LIB_GROUPS.find((g) => g.key === "tools");
    const held = libtHeldFocus(old);
    const more = libpHeldFocus(old);
    old.replaceChildren(...Array.from(libpSection(group, libRowsFor(libState.entries, group.kind), LIBT_HEAD).children));
    if (held) libtFocusRow(held.name, held.label, { preventScroll: true }); // not the user's doing: the page stays where it is
    else if (more) libpRestoreFocus(old, more); // "N more"
  }
  libtSettleCancelled();
  libtAdopt(view.checking);
  libtWatch();
}

// ---------------------------------------------------------------------------------------------------------------------------
// The check of a download. The page holds one until its result was shown: {id, address, fingerprint, tool (the last answer), gone}.

let libtCheck = null;
let libtCheckTimer = null;
let libtCheckMs = LIBT_POLL_MS; // how long the next question about the check waits
// Checks whose result was shown, or that were stopped: the list may name them again, and the page does not take them back.
const libtSeen = new Set();
// The dialog of the running check while it is open: its progress nodes.
let libtWaiting = null;
// Step 2's Add, or a Cancel, is out. No other add can start until it returns, so the head's button is off.
let libtAdding = false;
let libtStopping = false;

const libtHeld = () => libtCheck;

// libtHeadState: what the page head's add button says while the page holds a check; null for its own words (settingshead.js).
function libtHeadState() {
  if (libtAdding || libtStopping) return { label: LIB_CHECKING, busy: true, off: true };
  if (!libtCheck) return null;
  return libtCheck.tool.state === "working" ? { label: LIB_CHECKING, busy: true } : { label: LIBT_SEE_RESULT, busy: false };
}

function libtPaintHead() {
  if (typeof paintSettingsHead === "function") paintSettingsHead("library");
}

function libtHold(id, address, fingerprint, tool) {
  // A check held before (the folder's step took a download) leaves its timer and its pace behind.
  if (libtCheckTimer !== null) clearTimeout(libtCheckTimer);
  libtCheckTimer = null;
  libtCheckMs = LIBT_POLL_MS;
  libtCheck = { id, address, fingerprint, tool, gone: "" };
  libtPaintHead();
  libtPoll();
}

// libtAdopt: the list names a check, so a page that was loaded again goes on with it.
function libtAdopt(c) {
  if (!c || !libtStr(c.id) || libtCheck || libpAdding || libtSeen.has(c.id)) return;
  libtCheck = { id: c.id, address: libtStr(c.address), fingerprint: "", tool: { state: "working" }, gone: "" };
  const check = libtCheck;
  libtPaintHead();
  libtAsk(check).then((goOn) => { if (goOn) libtPoll(); });
}

function libtPoll() {
  if (libtCheckTimer !== null || !libtCheck || libtCheck.tool.state !== "working") return;
  libtCheckTimer = setTimeout(async () => {
    libtCheckTimer = null;
    if (libtCheck && (await libtAsk(libtCheck))) libtPoll();
  }, libtCheckMs);
}

// libtAskNow: CuliBox was not answering and the next question is far off: ask without waiting for it.
async function libtAskNow(check) {
  if (libtCheckTimer !== null) clearTimeout(libtCheckTimer);
  libtCheckTimer = null;
  if (await libtAsk(check)) libtPoll();
}

// libtAsk: how the check stands now. An answer that the check is gone ends it; any other failure keeps the last answer. false: stop
// asking (the sign-in is gone).
async function libtAsk(check) {
  let res;
  try {
    res = await api("/api/library/check/" + encodeURIComponent(check.id), { timeoutMs: LIBT_ASK_MS });
  } catch (e) {
    if (e.status !== 410 && e.status !== 404) {
      libtCheckMs = libtSlower(libtCheckMs);
      return e.status !== 401;
    }
    check.gone = e.message;
    res = { tool: { state: "expired" } };
  }
  libtCheckMs = LIBT_POLL_MS;
  if (check !== libtCheck || !res || !res.tool) return true;
  check.tool = res.tool;
  if (check.tool.state === "working") {
    if (libtWaiting) libtProgress(libtWaiting, check.tool);
    return true;
  }
  // It ended. The open dialog closes and the flow goes on; a closed one waits for a click.
  if (libtWaiting) libpCloseAsk();
  else libtPaintHead();
  return true;
}

// libtRelease: the page is done with the check, and the button has its own words again.
function libtRelease(check) {
  libtSeen.add(check.id);
  if (libtCheck === check) libtCheck = null;
  if (libtCheckTimer !== null) clearTimeout(libtCheckTimer);
  libtCheckTimer = null;
  libtCheckMs = LIBT_POLL_MS;
  libtPaintHead();
}

// libtStop: the Cancel button, the only thing that stops a check or drops its files. A stop that did not arrive leaves the check
// running, so the page takes it back.
async function libtStop(check) {
  libtStopping = true;
  libtRelease(check);
  try {
    await api("/api/library/check/" + encodeURIComponent(check.id), { method: "DELETE", timeoutMs: LIBT_ASK_MS });
  } catch (e) {
    if (e.status === 410) return;
    setLibraryErr(e.message);
    if (libtCheck) return;
    libtSeen.delete(check.id);
    libtCheck = check;
    libtPoll();
  } finally {
    libtStopping = false;
    libtPaintHead();
  }
}

// libtOnCancel: askDialog answers "cancel" for ×, Esc and the backdrop too, so the button itself says it was the one.
function libtOnCancel(fn) {
  const b = document.getElementById("ask-cancel");
  if (!b) return;
  const close = b.onclick;
  b.onclick = () => { fn(); if (close) close(); };
}

function libtProgress(nodes, tool) {
  const total = Number(tool.total) || 0;
  const done = Number(tool.done) || 0;
  nodes.meter.hidden = !(total > 0);
  if (total > 0) nodes.fill.style.width = Math.min(100, Math.round((done * 100) / total)) + "%";
  const mb = Math.floor(done / LIBT_BYTES_MB);
  nodes.count.textContent = total > 0 ? LIBT_MB_OF(mb, Math.max(1, Math.round(total / LIBT_BYTES_MB))) : LIBT_MB(mb);
}

// libtWait: the dialog of a running check: no OK, and only Cancel stops. -> "closed" | "stop" | "ended"
async function libtWait(check) {
  const nodes = { meter: libpEl("div", "meter"), fill: libpEl("i"), count: libpEl("p", "lib-help libt-count") };
  nodes.meter.appendChild(nodes.fill);
  libtProgress(nodes, check.tool);
  const extra = [libpEl("p", "lib-where", libpShowHidden(check.address)), libpEl("p", "pending-line libt-line", LIBT_CHECKING_FILE), nodes.meter, nodes.count];
  if (libpBusy()) return "closed";
  const asked = askDialog({ title: LIB_ADD_TITLE, extra, cancelLabel: "Cancel", hint: LIBT_CAN_CLOSE, wide: true, cls: "lib-check" });
  const ok = document.getElementById("ask-ok");
  const x = document.getElementById("ask-x");
  if (ok) ok.hidden = true;
  if (x) x.focus(); // Enter must not be a way to stop the check
  let stopped = false;
  libtOnCancel(() => { stopped = true; });
  libtWaiting = nodes;
  if (libtCheckMs > LIBT_POLL_MS) libtAskNow(check); // the dialog is open already, so an end of the check closes it
  try {
    await asked;
  } finally {
    libtWaiting = null;
    if (ok) ok.hidden = false;
  }
  if (stopped) return "stop";
  return check.tool.state === "working" ? "closed" : "ended";
}

// libtShow: show the check the page holds: the running dialog, then what it came to.
// -> "cancel" | "added" | {again: words, under?: the words are about the fingerprint, askFingerprint?} (back to step 1)
async function libtShow(check) {
  // A result that waited behind a closed dialog may have expired since.
  if (check.tool.state !== "working" && check.tool.state !== "expired") await libtAsk(check);
  if (check.tool.state === "working") {
    const how = await libtWait(check);
    if (how === "stop") await libtStop(check);
    if (how !== "ended") return "cancel";
  }
  libtRelease(check);
  const t = check.tool;
  if (t.state === "expired") return { again: check.gone };
  if (t.state === "refused") return { again: libtStr(t.text), under: t.code === "checksum" || t.code === "no_fingerprint", askFingerprint: true };
  return libtStep(check);
}

// ---------------------------------------------------------------------------------------------------------------------------
// Step 1's Fingerprint field: only for an address that looks like a download, or one CuliBox asked a fingerprint for (dl.askFor).

function libtLooksDownload(address) {
  const a = libtStr(address).trim().split(/[?#]/)[0];
  return /\.(tar\.gz|tgz|tar\.xz|zip)$/i.test(a) || /^https:\/\/github\.com\/[^/]+\/[^/]+\/releases\/download\/[^/]+\/[^/]+$/i.test(a);
}

// libtFingerprintField: the field under step 1's help line. take() removes it and returns what to send ("" while it is hidden).
//   dl {fingerprint: what was typed, kept for the next ask; askFor: the address that needs one; }   refusal: words in place of its help
function libtFingerprintField(input, after, ok, dl, refusal) {
  const label = libpEl("label", "libt-lbl libt-fp-label", LIBT_FP);
  label.setAttribute("for", "libt-fp");
  const box = libpEl("input", "libt-fp");
  box.id = "libt-fp";
  box.type = "text";
  box.autocomplete = "off";
  box.spellcheck = false;
  box.value = dl.fingerprint;
  const help = libpHelp(refusal || LIBT_FP_HELP, !!refusal);
  const shown = () => libtLooksDownload(input.value) || (dl.askFor !== "" && input.value.trim() === dl.askFor);
  // In the dialog only while it applies: a hidden help line would still be a second one under the address.
  let on = false;
  const sync = () => {
    if (shown() === on) return;
    on = !on;
    if (on) { after.after(label); label.after(box); box.after(help); } else { label.remove(); box.remove(); help.remove(); }
  };
  const gate = input.oninput;
  input.oninput = () => { if (gate) gate(); sync(); };
  box.onkeydown = (e) => {
    if (e.key !== "Enter" || (ok && ok.disabled)) return;
    e.preventDefault();
    document.getElementById("ask-modal").close("confirm");
  };
  sync();
  return {
    take: () => {
      dl.fingerprint = box.value.trim();
      const send = shown() ? dl.fingerprint : "";
      label.remove();
      box.remove();
      help.remove();
      on = false;
      return send;
    },
  };
}

// ---------------------------------------------------------------------------------------------------------------------------
// Step 2.

// libtPrograms: a tick each, with what speaks against a program under it. One that cannot run is off.
function libtPrograms(programs, ticked, changed) {
  const { box, add } = libfLines();
  if (!programs.length) add(LIBT_NO_PROGRAM);
  for (const p of programs) {
    const name = libpShowHidden(p.name);
    const row = libpEl("div", "libt-prog");
    const label = libpEl("label", "libt-tick");
    const tick = libpEl("input");
    tick.type = "checkbox";
    tick.checked = ticked.has(p.name);
    tick.disabled = !!p.refuse;
    tick.onchange = () => { if (tick.checked) ticked.add(p.name); else ticked.delete(p.name); changed(); };
    label.append(tick, libpEl("span", p.refuse ? "libf-mono libf-muted" : "libf-mono", name));
    row.appendChild(label);
    const why = (text, cls) => row.appendChild(libpEl("div", "libt-why " + cls, text));
    if (p.refuse) why(libpShowHidden(libtStr(p.refuse_text)), "lib-warn");
    if (libtStr(p.needs) !== "") why(libfNeedsLine(name, libpShowHidden(p.needs)), "lib-warn");
    if (p.box_has === true) why(libfBoxOwnLine(name), "libf-muted");
    box.appendChild(row);
  }
  return box;
}

// libtKvs: step 2's grid. view() shows the whole fingerprint.
function libtKvs(t, version, programs, view) {
  const kvs = libpEl("div", "ac-kvs lib-kvs libt-kvs");
  libpKv(kvs, LIBT_ROW_KIND, LIBT_KIND_ONE);
  libpKv(kvs, LIBT_ROW_FROM, libpShowHidden(libtStr(t.host)));
  if (Number(t.size) > 0) libpKv(kvs, LIBT_ROW_SIZE, LIBT_MB(Math.max(1, Math.round(t.size / LIBT_BYTES_MB))));
  libpKv(kvs, LIBT_ROW_VERSION, libpShowHidden(version));
  const published = libfLines();
  const date = libtStr(t.published) !== "" ? libW8({ seen: t.published }) : "";
  published.add(date || LIBT_NO_DATE);
  if (date && t.recent === true) published.add(LIBT_RECENT, "lib-warn");
  libpKv(kvs, LIBT_ROW_PUBLISHED, published.box);
  libpKv(kvs, LIBT_FP, libpEl("span", "libf-mono", libtStr(t.fingerprint).slice(0, 12)), { view });
  libpKv(kvs, LIBT_ROW_PROGRAMS, programs);
  libpKv(kvs, LIBT_ROW_SCRIPTS, LIBT_SCRIPTS_NO);
  return kvs;
}

// libtStep: step 2 for a tool. A View closes the dialog, shows the fingerprint, and asks again with the ticks and the name kept.
// -> "cancel" | "added" | {again: words} (back to step 1 with these words)
async function libtStep(check) {
  const t = check.tool;
  const programs = libtObjs(t.programs).filter((p) => libtStr(p.name) !== "");
  const ticked = new Set(programs.filter((p) => !p.refuse).map((p) => p.name));
  const fingerprint = libtStr(t.fingerprint);
  // The server names a version by the start of the fingerprint when the address names none: show what will be kept.
  const version = libtStr(t.version) || fingerprint.slice(0, 7);
  const title = LIB_STEP2_TITLE(libpShowHidden(libtStr(t.name) || libtStr(t.file)));
  let name = libtStr(t.name);
  let note = "";
  for (;;) {
    let viewing = false;
    let stopped = false;
    let sync = () => {};
    const view = () => { viewing = true; libpCloseAsk(); };
    const nodes = [libpEl("p", "lib-where", libpShowHidden(check.address)), libtKvs(t, version, libtPrograms(programs, ticked, () => sync()), view)];
    const refusal = note ? libpHelp(note, true) : null;
    if (refusal) nodes.push(refusal);
    if (libpBusy()) return "cancel"; // opens nothing: the gate below must not touch another dialog's input
    const asked = askDialog({
      title, body: "", extra: nodes, notes: [[LIBT_NOTE]], input: true, label: LIB_NAME_LABEL, value: name,
      confirmLabel: LIB_ADD_CONFIRM, cancelLabel: "Cancel", wide: true, cls: "lib-check",
    });
    const input = document.getElementById("ask-input");
    const ok = document.getElementById("ask-ok");
    if (input && ok) sync = libpGate(ok, input, () => ticked.size === 0, programs.length ? "" : LIBT_NO_PROGRAM);
    libtOnCancel(() => { stopped = true; });
    libpScrollTop();
    if (refusal && refusal.scrollIntoView) refusal.scrollIntoView({ block: "nearest" });
    const r = await asked;
    if (ok) ok.title = ""; // the next dialog's OK must not keep this reason
    name = String(r.value).trim();
    if (viewing) {
      await libpFileDialog(title, [{ path: LIBT_FP, text: fingerprint }]);
      continue;
    }
    if (r.outcome !== "confirm") {
      if (stopped) await libtStop(check);
      return "cancel";
    }
    note = "";
    libtAdding = true;
    libtPaintHead();
    try {
      // Placing the files takes a while: the page's Add button carries the pending line, as it does for the check.
      const btn = document.getElementById("set-act-library") || document.createElement("span");
      const picked = programs.filter((p) => ticked.has(p.name)).map((p) => p.name);
      await withPending(btn, LIB_CHECKING, () => api("/api/library/add", libpPost({ check: check.id, name, version: libtStr(t.version), programs: picked })));
    } catch (e) {
      // A name, a pick or a queue that is full (busy, 429): the check is still there.
      if (!libpPartial(e) && (libfKeeps(e) || e.status === 429)) { note = e.message; continue; }
      return libpAddFailed(e);
    } finally {
      libtAdding = false;
      libtPaintHead();
    }
    return "added";
  }
}

// ---------------------------------------------------------------------------------------------------------------------------
// An added tool as an MCP server.

// libtProviders: what "Token it needs" offers: the providers Credentials has a token form for, each once.
async function libtProviders() {
  if (typeof credLoadTemplates !== "function") return [];
  let templates;
  try {
    templates = await credLoadTemplates();
  } catch (_) {
    return []; // "none" alone: the server is what checks the choice
  }
  const out = [];
  for (const t of libtObjs(templates)) {
    const provider = libtStr(t.provider);
    if ((t.group !== "tokens" && t.group !== "github") || provider === "" || provider === "other") continue;
    if (!out.some((p) => p.value === provider)) out.push({ value: provider, text: libtStr(t.label) || provider });
  }
  return out;
}

// libtMcpForm: the four fields, filled from `v`, which they write back to.
// The field each refusal of the route is about; any other (the tool itself, a full Library, a busy tool) is said at the foot.
const LIBT_MCP_FIELD = { bad_name: "name", name_reserved: "name", name_taken: "name", no_program: "program", bad_args: "args", secret_arg: "args", variable_arg: "args", bad_provider: "token" };

// err: {code, text} of the last refusal, or null. `bad` is the field it was drawn under.
function libtMcpForm(v, programs, providers, err) {
  const form = libpEl("div", "libt-mcp");
  const said = err ? libpHelp(err.text, true) : null;
  if (said) said.id = "libt-mcp-err";
  let bad = null;
  const field = (label, key, node) => {
    const l = libpEl("label", "libt-lbl", label);
    node.id = "libt-mcp-" + key;
    l.setAttribute("for", node.id);
    form.append(l, node);
    if (said && LIBT_MCP_FIELD[err.code] === key) {
      bad = node;
      node.setAttribute("aria-describedby", said.id);
      node.setAttribute("aria-invalid", "true");
      form.appendChild(said);
    }
    return node;
  };
  const text = (cls, key) => {
    const i = libpEl("input", cls);
    i.type = "text";
    i.autocomplete = "off";
    i.spellcheck = false;
    i.value = v[key];
    return i;
  };
  const select = (cls, key, options) => {
    const s = libpEl("select", "pfv-ctl pfv-select fld " + cls);
    for (const o of options) {
      const node = libpEl("option", "", o.text);
      node.value = o.value;
      s.appendChild(node);
    }
    s.value = v[key];
    s.onchange = () => { v[key] = s.value; };
    return s;
  };
  const name = field(LIB_NAME_LABEL, "name", text("libt-name", "name"));
  field(LIBT_MCP_PROGRAM, "program", select("libt-program", "command", programs.map((p) => ({ value: p, text: p }))));
  const args = field(LIBT_MCP_ARGS, "args", text("libt-args", "args"));
  const split = libpHelp(LIBT_MCP_SPLIT);
  split.id = "libt-mcp-args-help";
  form.appendChild(split);
  args.setAttribute("aria-describedby", bad === args ? said.id + " " + split.id : split.id);
  field(LIBT_MCP_TOKEN, "token", select("libt-token", "provider", [{ value: "", text: LIBT_MCP_NONE }].concat(providers)));
  if (said && !bad) form.appendChild(said);
  return { form, name, args, bad };
}

async function libtMcp(entry, btn) {
  const programs = libtStrs(libtTool(entry).programs);
  const providers = await withPending(btn, LIB_LOADING, libtProviders);
  const v = { name: entry.name, command: programs[0] || "", args: "", provider: "" };
  let err = null;
  for (;;) {
    const f = libtMcpForm(v, programs, providers, err);
    if (libpBusy()) return;
    const asked = askDialog({ title: LIBT_MCP_TITLE(entry.name), extra: [f.form], confirmLabel: LIBT_MCP_ADD, cancelLabel: "Cancel", wide: true });
    const ok = document.getElementById("ask-ok");
    const sync = () => { v.name = f.name.value; v.args = f.args.value; ok.disabled = v.name.trim() === ""; };
    const enter = (e) => {
      if (e.key !== "Enter" || ok.disabled) return;
      e.preventDefault();
      document.getElementById("ask-modal").close("confirm");
    };
    for (const i of [f.name, f.args]) { i.oninput = sync; i.onkeydown = enter; }
    sync();
    (f.bad || f.name).focus();
    const r = await asked;
    if (r.outcome !== "confirm") return;
    sync();
    setLibraryErr("");
    try {
      // Arguments are split at spaces; there is no quoting.
      const body = { tool: entry.name, name: v.name.trim(), command: v.command, args: v.args.split(/\s+/).filter(Boolean), provider: v.provider };
      await withPending(btn, LIB_LOADING, () => api(libtPath(entry.name, "mcp"), libpPost(body)));
    } catch (e) {
      // 429: the tool is being changed. The dialog and what was typed stay, to try again.
      if (libfKeeps(e) || e.status === 429) { err = { code: e.code, text: e.message }; continue; }
      setLibraryErr(e.message);
      return;
    }
    await loadLibrary();
    return;
  }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { LIBT_KIND, libtState, libtNeedsAttention, libtNeed, libtCountPart, libtReachPart, libtLeftOutWord, libtRow, libtLooksDownload };
}
