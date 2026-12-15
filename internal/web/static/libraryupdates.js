"use strict";

// The Library page's update model (1c, design sections 22 and 23): what a skill row says about its updates, the dates and words of
// the "What is new" and confirmation dialogs, the check-off line, the nav count, the Health row and the step-2 Updates row.
// The model (everything down to libuBackText) has no DOM. The inputs are what GET /api/library,
// GET /api/library/entries/skill/{name}/update and GET /api/health return. At the end, "the page's flows" (libuUpdate, libuBack)
// are the dialogs and the posts the Library tab starts; they use librarypage.js' helpers (libpEl, libpPost, libpFileDialog, loadLibrary,
// setLibraryErr) and shell.js' askDialog by bare name, at call time (this file loads after librarypage.js).
//
// Every on-screen word is one LIBU_* const (the 1c plan's Words table W1-W39, docs/handover/box/2026-12-11-library-1c-plan.md).
// Mockup revision 2 of that plan wins over its older layout text: every update state of a row lives in the Name cell under the
// description, the Version cell shows only the current version, and the shipped MCP rows get ONE line under the table head (W7).
//
// Classic script: librarymodel.js reads libuVersionLabel by bare name behind a typeof guard (this file loads first); only under
// node, where the files are modules, is it required there.

// W1-W6: the row.
const LIBU_CHIP = "Update available"; // W1
const LIBU_UPDATE = "Update"; // W2: the update has only text changes
const LIBU_UPDATE_REVIEW = "Update…"; // W3: look at what changed first
const LIBU_GO_BACK_LINK = "Go back to the previous version"; // W4
const LIBU_SOURCE_CHANGED = "The source changed. The version you have still works; check before updating."; // W5 (amber)
const LIBU_UNREACHABLE = "could not check for updates"; // W6 (muted)
const LIBU_MCP_HEAD = "Servers from CuliBox are updated with CuliBox."; // W7: one line under the MCP servers head

// W10-W14: the state lines.
const LIBU_SEEN = (subject, ago) => subject + " seen " + ago + "."; // W10; the sentence is closed by the offer sentence's own period
const LIBU_NEWER = "A newer version"; // W12: the subject for a branch follower (its label is a date) and for W14 with no candidate
const LIBU_SEEN_TODAY = "today"; // W11
const LIBU_SEEN_ONE_DAY = "1 day ago"; // W11
const LIBU_SEEN_DAYS = (n) => n + " days ago"; // W10
const LIBU_OFFERED_ON = (date) => "Offered on " + date + "."; // W10
const LIBU_OFFERED_SOON = "Offered soon."; // W11: the offer date is past, the next pass fetches it
const LIBU_UPDATED_TODAY = "Updated today"; // W13
const LIBU_UPDATED_ONE_DAY = "Updated 1 day ago"; // W13
const LIBU_UPDATED_DAYS = (n) => "Updated " + n + " days ago"; // W13
const LIBU_CANNOT_OFFER = (subject, reason) => subject + " cannot be offered" + (reason !== "" ? ": " + reason : "") + "."; // W14

// W15-W30: "What is new" and the two confirmations.
const LIBU_NEW_TITLE = (name) => "What is new in " + name; // W15
const LIBU_FROM_TO = (from, to) => from + " → " + to; // W16
const LIBU_NEW_SCRIPT = (path) => "New script: " + path; // W17
const LIBU_CHANGED_SCRIPT = (path) => "Changed script: " + path; // W18
const LIBU_NEW_TOOLS = (list) => "New setting: runs these tools without asking: " + list; // W19
const LIBU_CHANGED_TOOLS = (list) => "Changed setting: runs these tools without asking: " + list; // W20
const LIBU_NEW_SETTING = (key) => "New setting: " + key; // W21
const LIBU_CHANGED_SETTING = (key) => "Changed setting: " + key; // W22
const LIBU_REMOVED_SETTING = (key) => "Removed setting: " + key; // W23
// A plugin's items (Library slice 2, Task 11; all draft). W24 is 1c's, now used. The two "Removes" lines and the part line are the
// controller's rulings (a removed hook, server or language server is an item too; a new command, agent or skill with settings is one).
const LIBU_NEW_MCP = (name) => "Adds an MCP server: " + name; // W24
const LIBU_CHANGED_MCP = (name) => "Changes an MCP server: " + name;
const LIBU_REMOVED_MCP = (name) => "Removes an MCP server: " + name;
const LIBU_NEW_HOOK = (event, command) => "Adds a hook: " + event + (command !== "" ? ": " + command : "");
const LIBU_CHANGED_HOOK = (event) => "Changes a hook: " + event;
const LIBU_REMOVED_HOOK = (event) => "Removes a hook: " + event;
const LIBU_NEW_PROGRAM = (name) => "Starts a new program: " + name; // a language server or a program the plugin starts, added or changed
const LIBU_REMOVED_LSP = (name) => "Removes a language server: " + name;
const LIBU_NEW_PART = (kind, name, keys, tools) =>
  "Adds " + kind + " " + name + " with settings: " + keys + (tools !== "" ? "; runs these tools without asking: " + tools : "");
const LIBU_TEXT_TOO = "Everything else that changed is text."; // W25
const LIBU_USED_BY = (names) => "Used by: " + [].concat(names).join(", ") + ". Sessions that are running keep the version they started with."; // W26
const LIBU_USED_BY_NONE = "No project uses it."; // W27: the same words as 1a's LIB_REMOVE_NONE
const LIBU_CANCEL = "Cancel"; // W28
const LIBU_CONFIRM_UPDATE = "Update"; // W28
const LIBU_CONFIRM_TITLE = (name, to) => "Update " + name + " to " + to + "?"; // W29
const LIBU_CONFIRM_TEXT_ONLY = "Only its text changed."; // W29
const LIBU_BACK_TITLE = (label) => "Go back to " + label + "?"; // W30
const LIBU_GO_BACK = "Go back"; // W30
const LIBU_VIEW = "View"; // 1a's word: the link after an item of "What is new"

// W31-W36: the check-off line, the nav count, the Health row, step 2.
const LIBU_OFF_LINE = "Updates are not checked. It is turned off in config.json."; // W31
const LIBU_COUNT_LABEL = (n) => n + (n === 1 ? " update available" : " updates available"); // W32 (the aria-label)
const LIBU_HEALTH_NAME = "Library"; // W33
const LIBU_HEALTH_OFFERS = (n) => n + (n === 1 ? " update available" : " updates available"); // W34
const LIBU_HEALTH_OFF = "Updates are not checked"; // W34
const LIBU_HEALTH_OK = "Up to date"; // W34
const LIBU_OPEN_LIBRARY = "Open Library"; // W34: desktop only; the phone has no Library tab
const LIBU_HEALTH_LOOK = (n) => n + (n === 1 ? " skill needs a look" : " skills need a look"); // W35
const LIBU_STEP2_NAME = "Updates"; // W36
const LIBU_STEP2_TAGS = "Newer versions, each after a 14-day wait"; // W36
const LIBU_STEP2_BRANCH = (branch) => "Changes to " + branch + ", after a 14-day wait"; // W36
const LIBU_STEP2_FIXED = "None: this address names one fixed version"; // W36

const libuStr = (v) => (typeof v === "string" ? v : "");
const libuObj = (v) => (v && typeof v === "object" ? v : {});

const LIBU_MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

// libuTime: the ms of an ISO time, NaN when it is not one.
function libuTime(iso) {
  return typeof iso === "string" && iso !== "" ? new Date(iso).getTime() : NaN;
}

// libuDateLabel: "12 Nov 2026", the local date, fixed English month names; "" for anything that is not a time.
function libuDateLabel(iso) {
  const ms = libuTime(iso);
  if (Number.isNaN(ms)) return "";
  const d = new Date(ms);
  return d.getDate() + " " + LIBU_MONTHS[d.getMonth()] + " " + d.getFullYear();
}

// libuOfferDate: when a waiting version is offered: "24 Dec" this year, "3 Jan 2027" another year, "soon" when the date is
// past (the next pass fetches it), "" when there is no date.
function libuOfferDate(iso, nowMs) {
  const ms = libuTime(iso);
  if (Number.isNaN(ms)) return "";
  if (ms <= nowMs) return "soon";
  const d = new Date(ms);
  const year = new Date(nowMs).getFullYear();
  return d.getDate() + " " + LIBU_MONTHS[d.getMonth()] + (d.getFullYear() === year ? "" : " " + d.getFullYear());
}

// libuDaysAgo: whole local calendar days from the time to now, never below 0.
function libuDaysAgo(iso, nowMs) {
  const ms = libuTime(iso);
  if (Number.isNaN(ms)) return -1;
  const day = (t) => { const d = new Date(t); return new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime(); };
  return Math.max(0, Math.round((day(nowMs) - day(ms)) / 86400000));
}

// libuVersionLabel (W8): the tag as it is; without one (a branch follower) the date this CuliBox first saw the version;
// "" when it has neither.
function libuVersionLabel(v) {
  const o = libuObj(v);
  if (libuStr(o.tag) !== "") return o.tag;
  return libuDateLabel(o.seen);
}

// libuSeenWords: "today" / "1 day ago" / "3 days ago" ("" when the time is not one).
function libuSeenWords(iso, nowMs) {
  const n = libuDaysAgo(iso, nowMs);
  if (n < 0) return "";
  return n === 0 ? LIBU_SEEN_TODAY : n === 1 ? LIBU_SEEN_ONE_DAY : LIBU_SEEN_DAYS(n);
}

// libuWaitingLine (W10-W12): what waits and when it is offered; "" when there is no candidate to name.
function libuWaitingLine(u, nowMs) {
  const to = libuObj(u.to);
  const ago = libuSeenWords(to.seen, nowMs);
  if (ago === "") return "";
  const subject = libuStr(to.tag) !== "" ? libuStr(to.tag) : LIBU_NEWER; // a branch follower's label is a date: not said twice
  const when = libuOfferDate(u.offer_at, nowMs);
  const offer = when === "" ? "" : when === "soon" ? " " + LIBU_OFFERED_SOON : " " + LIBU_OFFERED_ON(when);
  return LIBU_SEEN(subject, ago) + offer;
}

// libuBlockedLine (W14): the server sends the reason phrase only; the page names the version.
function libuBlockedLine(u) {
  const label = libuVersionLabel(u.to);
  return LIBU_CANNOT_OFFER(label !== "" ? label : LIBU_NEWER, libuStr(u.reason).replace(/\.\s*$/, ""));
}

// libuUpdatedLine (W13): "Updated 2 days ago" from the date the current version became current; "" when it is not known.
function libuUpdatedLine(version, nowMs) {
  const n = libuDaysAgo(libuObj(version).since, nowMs);
  if (n < 0) return "";
  return n === 0 ? LIBU_UPDATED_TODAY : n === 1 ? LIBU_UPDATED_ONE_DAY : LIBU_UPDATED_DAYS(n);
}

// libuCell: everything an update adds to a skill row, in the Name cell (mockup revision 2). The Version cell is drawn from libRowVersion
// (librarymodel.js) alone.
//   chip         W1 when the server says offer, else ""; chipVersion is the offered version's label (W9), drawn after the chip in the
//                row's normal muted text
//   nameLines    the state lines under the description, in this order: the state line (waiting W10-W12, blocked W14, source_changed
//                W5), W6 when the check could not reach the source, then W13 with the W4 link once an update was made. The
//                rare case of all three draws three lines; none is dropped.
//                [{text, muted?, amber?, link?}] (link: the text of the button, drawn on the line after text (no separator: mock C1); text is "" when
//                the date of the update is not known, then only the link is drawn)
//   action       "update" (W2) | "review" (W3) | "" (a small button on its own line under View and Remove...)
// A shipped entry, a url entry and an entry with no update member get an empty cell.
function libuCell(entry, nowMs) {
  const e = libuObj(entry);
  const v = libuObj(e.version);
  const out = { chip: "", chipVersion: "", nameLines: [], action: "" };
  const u = libuObj(e.update);
  const state = libuStr(u.state);
  if (state === "" || state === "shipped") return out;
  if (state === "offer") {
    out.chip = LIBU_CHIP;
    out.chipVersion = libuVersionLabel(u.to);
    out.action = u.review === true ? "review" : "update";
  } else if (state === "waiting") {
    const t = libuWaitingLine(u, nowMs);
    if (t !== "") out.nameLines.push({ text: t, muted: true });
  } else if (state === "blocked") {
    out.nameLines.push({ text: libuBlockedLine(u), muted: true });
  } else if (state === "source_changed") {
    out.nameLines.push({ text: LIBU_SOURCE_CHANGED, amber: true });
  }
  if (u.unreachable === true && state !== "off") out.nameLines.push({ text: LIBU_UNREACHABLE, muted: true });
  // Going back does not need the check: the line shows whatever the state is (the check off included).
  if (e.previous && typeof e.previous === "object") out.nameLines.push({ text: libuUpdatedLine(v, nowMs), muted: true, link: LIBU_GO_BACK_LINK });
  return out;
}

// libuMcpHeadLine (W7): the one muted line under the MCP servers head.
function libuMcpHeadLine() {
  return LIBU_MCP_HEAD;
}

// libuOffLine (W31): the muted line under the Skills head when the check is off; "" when it is on or there is no update service.
function libuOffLine(updates) {
  return updates && typeof updates === "object" && updates.on === false ? LIBU_OFF_LINE : "";
}

// libuCount: the offers, for the count on the Library nav item (hidden at 0); 0 when absent.
function libuCount(updates) {
  const n = Number(libuObj(updates).offers);
  return Number.isFinite(n) && n > 0 ? Math.floor(n) : 0;
}

// libuCountLabel (W32): the nav count chip's aria-label.
function libuCountLabel(n) {
  return LIBU_COUNT_LABEL(n);
}

// libuHealthRow (W33-W35): the Library row of the Health tab's CuliBox card (/api/health `library`) -> {k, v, link} or null when
// there is no Library or no added skill to check. An offer wins; with the check off the rows show no W5/W6 line, so the row says
// the check is off; then skills that need a look; else up to date. link is the desktop "Open Library": the phone does not draw it.
function libuHealthRow(lib) {
  if (!lib || typeof lib !== "object" || !(Number(lib.entries) > 0)) return null;
  const offers = libuCount({ offers: lib.offers });
  const look = libuCount({ offers: lib.look });
  let v = LIBU_HEALTH_OK;
  if (offers > 0) v = LIBU_HEALTH_OFFERS(offers);
  else if (lib.on === false) v = LIBU_HEALTH_OFF;
  else if (look > 0) v = LIBU_HEALTH_LOOK(look);
  return { k: LIBU_HEALTH_NAME, v, link: LIBU_OPEN_LIBRARY };
}

// libuUsedBy (W26, W27): the line the dialogs share.
function libuUsedBy(names) {
  const list = (Array.isArray(names) ? names : []).filter((x) => typeof x === "string" && x !== "");
  return list.length ? LIBU_USED_BY(list) : LIBU_USED_BY_NONE;
}

// libuHeaderKeyIs: a skill header key is `want` the way the engine reads it (internal/library/plugininv.go headerKeyIs): letter case does
// not count, and neither does any "-" or "_", so allowed_tools, Allowed-Tools and allowedTools are all allowed-tools.
function libuHeaderKeyIs(key, want) {
  const fold = (k) => libuStr(k).toLowerCase().replace(/[-_]/g, "");
  return fold(key) === fold(want);
}

// libuItem: one change of the "What is new" list -> {text, viewPath, viewVersion} or null for a kind this build does not know.
// View opens viewPath of the new version ("to"); a removed item is viewed in the version it was in ("from"). A skill's settings are all in
// SKILL.md; a plugin's item names its own file (path), and with none ("") there is nothing to view. kind is the entry's ("skill" when
// absent).
function libuItem(it, kind) {
  const o = libuObj(it);
  const path = libuStr(o.path);
  const key = libuStr(o.key);
  const name = libuStr(o.name);
  const value = libuStr(o.value);
  const tools = libuHeaderKeyIs(key, "allowed-tools") && value !== "";
  const file = kind === "plugin" ? path : "SKILL.md";
  const to = (text, viewPath) => ({ text, viewPath, viewVersion: "to" });
  const from = (text, viewPath) => ({ text, viewPath, viewVersion: "from" });
  switch (o.kind) {
    case "new_script": return to(LIBU_NEW_SCRIPT(path), path);
    case "changed_script": return to(LIBU_CHANGED_SCRIPT(path), path);
    case "new_setting": return to(tools ? LIBU_NEW_TOOLS(value) : LIBU_NEW_SETTING(key), file);
    case "changed_setting": return to(tools ? LIBU_CHANGED_TOOLS(value) : LIBU_CHANGED_SETTING(key), file);
    case "removed_setting": return from(LIBU_REMOVED_SETTING(key), file);
    case "new_hook": return to(LIBU_NEW_HOOK(key, value), path);
    case "changed_hook": return to(LIBU_CHANGED_HOOK(key), path);
    case "removed_hook": return from(LIBU_REMOVED_HOOK(key), path);
    case "new_mcp": return to(LIBU_NEW_MCP(name), path);
    case "changed_mcp": return to(LIBU_CHANGED_MCP(name), path);
    case "removed_mcp": return from(LIBU_REMOVED_MCP(name), path);
    case "new_lsp":
    case "changed_lsp":
    case "new_program":
    case "changed_program": return to(LIBU_NEW_PROGRAM(name), path);
    case "removed_lsp": return from(LIBU_REMOVED_LSP(name), path);
    case "new_part": return to(LIBU_NEW_PART(key, name, value, libuStr(o.tools)), path);
    default: return null;
  }
}

// libuWhatsNew (W15-W27): the "What is new" dialog from GET .../update's reply (doc) for an entry of kind `kind` -> {title, line, items, text, usedBy}
//   text is W25 when text changed too, else "".
function libuWhatsNew(doc, name, kind) {
  const d = libuObj(doc);
  return {
    title: LIBU_NEW_TITLE(name),
    line: LIBU_FROM_TO(libuVersionLabel(d.from), libuVersionLabel(d.to)),
    items: (Array.isArray(d.items) ? d.items : []).map((x) => libuItem(x, kind)).filter((x) => x !== null),
    text: d.text === true ? LIBU_TEXT_TOO : "",
    usedBy: libuUsedBy(d.used_by),
  };
}

// libuConfirmText (W29): the confirmation of an update that changed text only -> {title, body, usedBy}. The version is the reply's
// `to`, else the offer on the row.
function libuConfirmText(entry, doc) {
  const e = libuObj(entry);
  const d = libuObj(doc);
  const to = libuVersionLabel(d.to) || libuVersionLabel(libuObj(e.update).to);
  return { title: LIBU_CONFIRM_TITLE(libuStr(e.name), to), body: LIBU_CONFIRM_TEXT_ONLY, usedBy: libuUsedBy(d.used_by) };
}

// libuBackText (W30): the go-back confirmation -> {title, usedBy}; null when the entry has no previous version.
// usedBy is the list of projects that have the skill on (the row's on_in).
function libuBackText(entry, usedBy) {
  const e = libuObj(entry);
  if (!e.previous || typeof e.previous !== "object") return null;
  return { title: LIBU_BACK_TITLE(libuVersionLabel(e.previous)), usedBy: libuUsedBy(usedBy) };
}

// libuIsReleaseTag: a tag whose name is a release version (v1.2.3 or 1.2.3, no pre-release part). A copy of releaseTagRE in
// internal/library/gitfetch.go:637 (^v?([0-9]+)\.([0-9]+)\.([0-9]+)$); the test table in library-updates.test.js pins it.
function libuIsReleaseTag(tag) {
  return /^v?([0-9]+)\.([0-9]+)\.([0-9]+)$/.test(libuStr(tag));
}

// libuStep2Row (W36): the Updates row of step 2 of adding a skill. The server sends `follows` ({kind, name}) and `tag`, not the
// mode; it is derived here as FollowsOf does (internal/library/updates.go:105-121): a tag (kind tag or ref) that is a release name
// follows newer versions, a tag that is not one names one fixed version, a branch (kind branch or ref, no tag) follows the branch,
// and anything else is never checked, which the row says as fixed. -> {k, v}
function libuStep2Row(follows, tag) {
  const f = libuObj(follows);
  const kind = libuStr(f.kind);
  const name = libuStr(f.name);
  const t = libuStr(tag);
  let v = LIBU_STEP2_FIXED;
  if ((kind === "tag" || kind === "ref") && t !== "") v = libuIsReleaseTag(t) ? LIBU_STEP2_TAGS : LIBU_STEP2_FIXED;
  else if ((kind === "branch" || kind === "ref") && name !== "" && t === "") v = LIBU_STEP2_BRANCH(name);
  return { k: LIBU_STEP2_NAME, v };
}

// ---------------------------------------------------------------------------------------------------------------------------
// The page's flows (browser only; the model above is what node tests).

// One update or go back at a time: its dialogs follow each other, and a second click while the view loads asks nothing twice.
let libuRunning = false;

const libuEntryUrl = (entry) => "/api/library/entries/" + (entry.kind === "plugin" ? "plugin" : "skill") + "/" + encodeURIComponent(entry.name);

// libuAskNews: the "What is new" dialog (mock C2) for the view `doc`. A View closes it, shows that file of the new version (of the
// old one for a removed setting), and asks again with the same list, as step 2 of adding a skill does (askDialog holds one dialog at
// a time). Cancel is the focused button (J1). -> true when the user chose Update. Closing it any other way (Cancel, Esc, the cross) is
// recorded (libuDeclined, #446) with `to`, the commit the user saw.
async function libuAskNews(entry, doc, to) {
  const w = libuWhatsNew(doc, entry.name, entry.kind);
  const commitOf = (side) => libuStr(libuObj(libuObj(doc)[side]).commit);
  for (;;) {
    let viewing = null;
    let settled = false;
    const nodes = [libpEl("p", "lib-where", w.line)];
    if (w.items.length) {
      const list = libpEl("div", "lib-kvs lib-news");
      for (const it of w.items) {
        const row = libpEl("span", "t-md lib-warn");
        row.appendChild(document.createTextNode(it.text));
        if (it.viewPath === "") {
          list.appendChild(row); // a plugin item with no file to open (a folder of themes)
          continue;
        }
        const b = libpEl("button", "link", LIBU_VIEW);
        b.type = "button";
        b.onclick = async () => {
          const url = libuEntryUrl(entry) + "/file?path=" + encodeURIComponent(it.viewPath) + "&version=" + encodeURIComponent(commitOf(it.viewVersion));
          const items = await withPending(b, LIB_LOADING, async () => [Object.assign({ path: it.viewPath }, await libpFetchText(url))]);
          if (settled) return; // the dialog was closed while the file loaded
          viewing = { title: entry.name, items };
          libpCloseAsk();
        };
        row.appendChild(b);
        list.appendChild(row);
      }
      nodes.push(list);
    }
    const notes = (w.text ? [[w.text]] : []).concat([[w.usedBy]]);
    if (libpBusy()) return false; // opens nothing
    const asked = askDialog({
      title: w.title, body: "", extra: nodes, notes, confirmLabel: LIBU_CONFIRM_UPDATE, cancelLabel: LIBU_CANCEL,
      focusCancel: true, wide: true, cls: "lib-check",
    });
    libpScrollTop();
    const r = await asked;
    settled = true;
    if (viewing) {
      await libpFileDialog(viewing.title, viewing.items);
      continue;
    }
    if (r.outcome === "confirm") return true;
    libuDeclined(entry, to);
    return false;
  }
}

// libuDeclined (#446): tells the server the user closed "What is new" without updating, so the audit log has the answer. One POST
// {to}, not waited for, and any failure is dropped: it shows no error of its own and never holds the page (an expired sign-in
// still gets the app's usual signed-out note). The text-only confirmation and Go back send nothing.
function libuDeclined(entry, to) {
  try {
    const sent = api(libuEntryUrl(entry) + "/declined", libpPost({ to }));
    if (sent && typeof sent.catch === "function") sent.catch(() => {});
  } catch (e) {
    // dropped, as a failed request is
  }
}

// libuAskText: the confirmation of an update that changed text only (mock C3, W29). The default focus (the confirm button).
async function libuAskText(entry, doc) {
  const t = libuConfirmText(entry, doc);
  if (libpBusy()) return false;
  const r = await askDialog({ title: t.title, body: t.body, notes: [[t.usedBy]], confirmLabel: LIBU_CONFIRM_UPDATE, cancelLabel: LIBU_CANCEL });
  return r.outcome === "confirm";
}

// libuRefused: a refusal of the view, the update or the go back: the row may be stale (the offer is gone or changed), so the list is read
// again first; loadLibrary clears the message, so the server's words are set after it.
async function libuRefused(e) {
  await loadLibrary();
  setLibraryErr(e.message);
}

// libuUpdate: the row's Update / Update…: read what the update is (GET, cookie and same origin only; the pending line on the button),
// ask (What is new when the row said Update…, the text-only confirmation when it said Update), then POST {to, review} with the
// version and the review the page showed. Cancelling the text-only confirmation sends nothing; cancelling What is new posts
// .../declined once. A refusal (409 update_changed, no_update, library_newer, library_damaged, or any other) reads the list again and says the server's words under the page; it sends nothing more.
// Success reads the list again.
async function libuUpdate(entry, btn) {
  if (libuRunning || !entry || typeof entry.name !== "string") return;
  libuRunning = true;
  try {
    setLibraryErr("");
    let doc;
    try {
      doc = await withPending(btn, LIB_LOADING, () => api(libuEntryUrl(entry) + "/update"));
    } catch (e) {
      await libuRefused(e);
      return;
    }
    const to = libuStr(libuObj(libuObj(doc).to).commit) || libuStr(libuObj(libuObj(entry.update).to).commit);
    if (to === "") {
      await libuRefused(new Error(LIB_BAD_ANSWER));
      return;
    }
    // The reply says what this update is now: the dialog and the posted review follow it, not the row's flag, so a version that now adds
    // a script always gets What is new. A reply with no review (not sent) keeps the row's.
    const review = typeof libuObj(doc).review === "boolean" ? doc.review : libuObj(entry.update).review === true;
    if (!(review ? await libuAskNews(entry, doc, to) : await libuAskText(entry, doc))) return;
    try {
      await api(libuEntryUrl(entry) + "/update", libpPost({ to, review }));
    } catch (e) {
      await libuRefused(e);
      return;
    }
    await loadLibrary();
  } finally {
    libuRunning = false;
  }
}

// libuBack: the row's "Go back to the previous version": the W30 confirmation (default focus), then POST {to: the previous commit}
// and the list is read again. A refusal says the server's words under the page. Needs no update check (J4).
async function libuBack(entry) {
  if (libuRunning || !entry || typeof entry.name !== "string") return;
  const t = libuBackText(entry, libpNames(entry.on_in));
  const to = libuStr(libuObj(entry.previous).commit);
  if (!t || to === "") return;
  libuRunning = true;
  try {
    setLibraryErr("");
    if (libpBusy()) return;
    const r = await askDialog({ title: t.title, body: t.usedBy, confirmLabel: LIBU_GO_BACK, cancelLabel: LIBU_CANCEL });
    if (r.outcome !== "confirm") return;
    try {
      await api(libuEntryUrl(entry) + "/back", libpPost({ to }));
    } catch (e) {
      await libuRefused(e);
      return;
    }
    await loadLibrary();
  } finally {
    libuRunning = false;
  }
}

// ---------------------------------------------------------------------------------------------------------------------------
// The count on the Library nav item (W32). The chip is in index.html (hidden, no text); loadLibrary sets it from the view it just painted, so
// it goes away by itself after an update, and openSettings asks for it afresh (libuRefreshCount) because the tab itself may not be opened.

let libuCountGen = 0; // a newer count (set from a view) beats an older answer still on its way

// libuSetCount: show `updates.offers` on the chip, or hide it at 0 (and with no `updates`, the update service not being wired).
function libuSetCount(updates) {
  libuCountGen++;
  const chip = document.getElementById("lib-tab-count");
  if (!chip) return;
  const n = libuCount(updates);
  chip.hidden = n === 0;
  chip.textContent = n > 0 ? String(n) : "";
  if (n > 0) chip.setAttribute("aria-label", libuCountLabel(n));
  else chip.removeAttribute("aria-label");
}

// libuRefreshCount: GET /api/library and set the chip. A failed load leaves it as it was: the count is a hint, not a state to report.
function libuRefreshCount() {
  const gen = libuCountGen;
  api("/api/library").then((view) => {
    if (gen !== libuCountGen) return;
    libuSetCount(view && view.updates);
  }).catch(() => {});
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    libuDateLabel, libuOfferDate, libuVersionLabel, libuCell, libuMcpHeadLine, libuOffLine, libuCount, libuCountLabel, libuHealthRow,
    libuWhatsNew, libuConfirmText, libuBackText, libuIsReleaseTag, libuStep2Row, libuSetCount, libuRefreshCount,
    LIBU_CHIP, LIBU_UPDATE, LIBU_UPDATE_REVIEW, LIBU_GO_BACK_LINK, LIBU_SOURCE_CHANGED, LIBU_UNREACHABLE, LIBU_MCP_HEAD,
    LIBU_SEEN, LIBU_NEWER, LIBU_SEEN_TODAY, LIBU_SEEN_ONE_DAY, LIBU_SEEN_DAYS, LIBU_OFFERED_ON, LIBU_OFFERED_SOON,
    LIBU_UPDATED_TODAY, LIBU_UPDATED_ONE_DAY, LIBU_UPDATED_DAYS, LIBU_CANNOT_OFFER,
    LIBU_NEW_TITLE, LIBU_FROM_TO, LIBU_NEW_SCRIPT, LIBU_CHANGED_SCRIPT, LIBU_NEW_TOOLS, LIBU_CHANGED_TOOLS, LIBU_NEW_SETTING,
    LIBU_CHANGED_SETTING, LIBU_REMOVED_SETTING, LIBU_NEW_MCP, LIBU_CHANGED_MCP, LIBU_REMOVED_MCP, LIBU_NEW_HOOK, LIBU_CHANGED_HOOK, LIBU_REMOVED_HOOK,
    LIBU_NEW_PROGRAM, LIBU_REMOVED_LSP, LIBU_NEW_PART, LIBU_TEXT_TOO, LIBU_USED_BY, LIBU_USED_BY_NONE, LIBU_CANCEL, LIBU_CONFIRM_UPDATE,
    LIBU_CONFIRM_TITLE, LIBU_CONFIRM_TEXT_ONLY, LIBU_BACK_TITLE, LIBU_GO_BACK,
    LIBU_OFF_LINE, LIBU_COUNT_LABEL, LIBU_HEALTH_NAME, LIBU_HEALTH_OFFERS, LIBU_HEALTH_OFF, LIBU_HEALTH_OK, LIBU_OPEN_LIBRARY,
    LIBU_HEALTH_LOOK, LIBU_STEP2_NAME, LIBU_STEP2_TAGS, LIBU_STEP2_BRANCH, LIBU_STEP2_FIXED,
  };
}
