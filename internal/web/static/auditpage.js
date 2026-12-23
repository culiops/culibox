"use strict";

// The Audit page (desktop only, spec §5.8): a descriptive, read-only table over
// the broker's audit trail. The dialog is re-parented into #page-host by
// pagehost.js; this file loads and paints it. Every audit string reaches the DOM
// through textContent. No polling: it loads when opened and on each filter,
// range, session or "Show more" action. Pure parts live in auditmodel.js.

const AUDIT_PAGE_ID = "audit-page";

// The page's state. before/nowS belong to the list in view: "Show more" reuses
// the nowS the first page was read with, so the range does not slide under it.
const auState = { range: "7d", filter: "", session: "", before: "", nowS: 0 };
// sumKey is the range and session auData.summary was read for: a count is shown only for the list it counted.
const auData = { summary: null, sumKey: "", sumFailed: false, events: [], total: 0, next: "", listState: "idle", moreFailed: false };
let auMoreHeld = false; // Show more was pressed with focus on it, and the load that follows has not finished (auPaintFoot)
let auListCtl = null; // the one list request in flight
let auSumCtl = null;  // the one summary request in flight

const auEl = (id) => document.getElementById(id);

function auNames() {
  const out = {};
  for (const s of lastSessions || []) if (s && s.id) out[s.id] = s.name || s.id;
  return out;
}

function auText(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

// --- paint -------------------------------------------------------------------

// auPaintControls: the pressed item of each switch is marked with aria-pressed alone: the kit's
// .seg-item[aria-pressed="true"] draws it, and a legacy .on class would bring primitives.css's weight 700
// back. The items are updated in place, never rebuilt, so the one the user clicked keeps keyboard focus.
function auPaintControls() {
  for (const b of document.querySelectorAll("#au-range .seg-item")) {
    b.setAttribute("aria-pressed", b.dataset.range === auState.range ? "true" : "false");
  }
  for (const b of document.querySelectorAll("#au-filters .seg-item")) {
    b.setAttribute("aria-pressed", b.dataset.filter === auState.filter ? "true" : "false");
  }
  const csv = auEl("au-csv");
  if (csv) csv.setAttribute("href", auditCsvHref(auState, auState.nowS || Math.floor(Date.now() / 1000)));
}

const auSumKey = () => auState.range + "|" + auState.session;

// auPaintCounts: each filter's own count, and beside them the numbers that have no filter (auditFacts). Both say nothing
// until the summary of the range and session in view has arrived; a failed read says so.
function auPaintCounts() {
  const mine = auData.summary && auData.sumKey === auSumKey() ? auData.summary : null;
  const counts = auditCounts(mine);
  for (const b of document.querySelectorAll("#au-filters .seg-item")) {
    const c = b.querySelector(".au-cnt");
    if (c) c.textContent = counts[b.dataset.filter] || "";
  }
  const box = auEl("au-facts");
  if (!box) return;
  const out = [];
  const add = (node) => { if (out.length) out.push(document.createTextNode(" \u00b7 ")); out.push(node); };
  for (const f of auditFacts(mine)) {
    const n = auText("span", f.bad ? "au-fact au-bad" : "au-fact", f.text);
    add(n);
  }
  // These numbers are the whole range's, whichever session the list is narrowed to.
  if (out.length && auState.session) add(document.createTextNode("all sessions"));
  if (auData.sumFailed) add(auText("span", "au-fact", mine ? "Counts could not be updated." : "Counts could not be read."));
  box.replaceChildren(...out);
}

// auPaintSessions: "All sessions" plus the range's session ids under their live
// names; the chosen session stays listed even when the range has no row for it.
function auPaintSessions() {
  const sel = auEl("au-session");
  if (!sel) return;
  const names = auNames();
  const ids = auData.summary && Array.isArray(auData.summary.sessions) ? auData.summary.sessions.slice() : [];
  if (auState.session && !ids.includes(auState.session)) ids.unshift(auState.session);
  const opts = [Object.assign(document.createElement("option"), { value: "", textContent: "All sessions" })];
  for (const id of ids) {
    opts.push(Object.assign(document.createElement("option"), { value: id, textContent: auditSessionLabel(id, names) }));
  }
  sel.replaceChildren(...opts);
  sel.value = auState.session;
}

const AU_TONE_CLASS = { ok: "au-ok", bad: "au-bad" };

// auWhatCell: sans text, with the server's identifiers in mono (digest-design §B9): each id run is the kit's
// span.mono.t-sm, every other run a text node, then the reason in its muted span. A run with no text draws nothing, and
// runs that draw nothing at all fall back to the plain `what`, so a row never reads blank.
function auWhatCell(ev, v) {
  const td = auText("td", "au-what");
  let drawn = false;
  for (const r of auditWhatRuns(ev)) {
    if (!r.text) continue;
    drawn = true;
    td.appendChild(r.id ? auText("span", "mono t-sm", r.text) : document.createTextNode(r.text));
  }
  if (!drawn && v.what) td.appendChild(document.createTextNode(v.what));
  if (v.reason) td.appendChild(auText("span", "au-reason", " · “" + v.reason + "”"));
  return td;
}

// auTimeCell: "MM-DD HH:MM". In a narrow card the cell wraps (desktop.css) and a hyphen is a break opportunity of its own, so the date
// is one unbreakable run: the cell wraps at its space only, date over time, never "11-" over "08". The text is unchanged.
function auTimeCell(time) {
  const td = auText("td", "au-time");
  const i = time.indexOf(" ");
  if (i < 0) { td.textContent = time; return td; }
  td.append(auText("span", "au-nb", time.slice(0, i)), document.createTextNode(time.slice(i)));
  return td;
}

// auCell: a Kind or Outcome cell. Its glyph (14, auditRowView's kindIcon / outcomeIcon: declared fields, never the words) comes
// before the word and inherits the cell's colour; "" draws none. The words are the cell's text, unchanged.
function auCell(cls, text, icon) {
  const td = auText("td", cls, text);
  if (icon) td.prepend(uiIcon(icon, { size: 14 }));
  return td;
}

function auRow(ev, names) {
  const v = auditRowView(ev, names);
  const tr = document.createElement("tr");
  // The red row is the kit's tr.is-elevated: a granted or extended write elevation. Its Kind is red too; the Outcome
  // takes its own tone from auditRowView (only a granted or extended elevation is red; a refused one is neutral).
  if (v.elevated) tr.className = "is-elevated";
  const what = auWhatCell(ev, v);
  tr.append(
    auTimeCell(v.time),
    auText("td", "au-sess", v.session),
    auCell(v.elevated ? "au-kind au-bad" : "au-kind", v.kind, v.kindIcon),
    what,
    auCell("au-out" + (AU_TONE_CLASS[v.tone] ? " " + AU_TONE_CLASS[v.tone] : ""), v.outcome, v.outcomeIcon),
  );
  return tr;
}

// auMessageRow: one centred cell. `what` is the text, or a node (the pending line) that is put in as it is.
function auMessageRow(what, cls) {
  const tr = document.createElement("tr");
  const td = typeof what === "string" ? auText("td", cls, what) : auText("td", cls);
  if (typeof what !== "string") td.appendChild(what);
  td.colSpan = 5;
  tr.appendChild(td);
  return tr;
}

// auEmptyNode: the empty sentence, and the next longer range in one click. Focus goes to that range's switch, which
// stays, not to the button, which the reload removes.
function auEmptyNode() {
  const e = auditEmpty(auState);
  const box = auText("div", "au-none");
  box.appendChild(auText("span", "", e.text));
  if (e.next) {
    const b = auText("button", "btn btn-sm", e.button);
    b.type = "button";
    b.addEventListener("click", () => {
      auState.range = e.next;
      auReload();
      for (const s of document.querySelectorAll("#au-range .seg-item")) if (s.dataset.range === e.next) s.focus();
    });
    box.appendChild(b);
  }
  return box;
}

function auPaintTable() {
  const body = auEl("au-body");
  if (!body) return;
  const empty = auData.listState === "ok" && !auData.events.length;
  // An empty range is a sentence and a button, not a table: its headings go.
  const head = auEl("au-head");
  if (head) head.hidden = empty;
  if (auData.listState === "loading" && !auData.events.length) {
    body.replaceChildren(auMessageRow(pendingLine("Loading…"), "au-empty"));
  } else if (auData.listState === "failed" && !auData.events.length) {
    body.replaceChildren(auMessageRow("Could not read the audit log.", "au-empty au-bad"));
  } else if (empty) {
    body.replaceChildren(auMessageRow(auEmptyNode(), "au-empty"));
  } else if (!auData.events.length) {
    body.replaceChildren();
  } else {
    const names = auNames();
    body.replaceChildren(...auData.events.map((e) => auRow(e, names)));
  }
}

function auPaintFoot() {
  const count = auEl("au-count");
  const more = auEl("au-more");
  const policy = auEl("au-policy");
  if (count) {
    count.textContent = auData.moreFailed ? "Could not load more."
      : auData.listState === "ok" && auData.total > 0 ? auditFootText(auData.events.length, auData.total) : "";
  }
  if (more) {
    const held = auMoreHeld || document.activeElement === more;
    more.hidden = !auData.next;
    more.disabled = auData.listState === "loading";
    // Show more has focus when it is pressed, and loses it twice over: the browser drops focus to <body> the moment the button
    // is disabled for the load, and the last page hides it. When the load is over the focus it had goes on: back to Show more if
    // it is still there, else to the count ("Showing N of N", tabindex -1 in the markup), so a keyboard user is never left on
    // <body> and is told where they are. Focus that has gone anywhere else is not touched.
    if (held && auData.listState !== "loading") {
      auMoreHeld = false;
      const a = document.activeElement;
      const to = more.hidden ? count : more;
      if (to && (!a || a === document.body || a === more)) to.focus();
    }
  }
  if (policy) {
    const days = auData.summary && Number.isFinite(auData.summary.retention_days) ? auData.summary.retention_days : null;
    policy.textContent = days === null ? "" : auditPolicyText(days);
  }
}

function auPaintAll() {
  auPaintControls();
  auPaintCounts();
  auPaintSessions();
  auPaintTable();
  auPaintFoot();
}

// --- load --------------------------------------------------------------------

// auFetch: one GET as data. undefined for anything that is not a 200 JSON body
// (including an abort); never throws.
async function auFetch(url, ctl) {
  try {
    const res = await fetch(url, { signal: ctl.signal, credentials: "same-origin", cache: "no-store" });
    return await accReadReply(res);
  } catch (_) { return undefined; }
}

async function auLoadSummary() {
  if (auSumCtl) auSumCtl.abort();
  const ctl = (auSumCtl = new AbortController());
  const key = auSumKey();
  const qs = auditQuery({ range: auState.range, session: auState.session }, auState.nowS);
  auData.sumFailed = false;
  const r = await auFetch("/api/audit/summary?" + qs, ctl);
  if (ctl !== auSumCtl) return; // a newer request owns the page now
  auSumCtl = null;
  // A failed read keeps the numbers it had for this range and session, and says they were not updated.
  if (r && typeof r === "object") { auData.summary = r; auData.sumKey = key; }
  else auData.sumFailed = true;
  auPaintCounts();
  auPaintSessions();
  auPaintFoot();
}

// auLoadList: the first page (append false) or the next one (append true, from
// the cursor the last reply gave).
async function auLoadList(append) {
  if (auListCtl) auListCtl.abort();
  const ctl = (auListCtl = new AbortController());
  if (!append) {
    auState.before = "";
    auData.events = [];
    auData.total = 0;
    auData.next = "";
  } else {
    auState.before = auData.next;
  }
  auData.moreFailed = false;
  auData.listState = "loading";
  auPaintTable();
  auPaintFoot();
  const r = await auFetch("/api/audit?" + auditQuery(auState, auState.nowS), ctl);
  if (ctl !== auListCtl) return;
  auListCtl = null;
  if (!r || typeof r !== "object" || !Array.isArray(r.events)) {
    auData.listState = append ? "ok" : "failed";
    auData.moreFailed = append;
  } else {
    auData.events = append ? auData.events.concat(r.events) : r.events;
    auData.total = Number.isFinite(r.total) ? r.total : auData.events.length;
    auData.next = typeof r.next === "string" ? r.next : "";
    auData.listState = "ok";
  }
  auPaintTable();
  auPaintFoot();
}

// auReload: a new range or session (or a window grown old): back to the top. The counts are read again with the same nowS as the list,
// so a filter's count and its rows are of one window.
function auReload() {
  auMoreHeld = false;
  auState.nowS = Math.floor(Date.now() / 1000);
  auPaintControls();
  auLoadSummary();
  auPaintCounts();
  auLoadList(false);
}

// The oldest window, in seconds, a filter click still reads its list in: past it, events since then would be missing.
const AUD_WINDOW_S = 30;

// auRefilter: a new filter. The summary counts every filter of the range and session, so only the list is read again, in
// the same window; a summary that failed or never came is asked again (one still on its way is left alone). A window older
// than AUD_WINDOW_S is read again whole, up to now.
function auRefilter() {
  if (Math.floor(Date.now() / 1000) - auState.nowS > AUD_WINDOW_S) { auReload(); return; }
  auMoreHeld = false;
  auPaintControls();
  const have = auData.summary && auData.sumKey === auSumKey() && !auData.sumFailed;
  if (!have && !auSumCtl) auLoadSummary();
  auPaintCounts();
  auLoadList(false);
}

function auAbortAll() {
  if (auListCtl) { auListCtl.abort(); auListCtl = null; }
  if (auSumCtl) { auSumCtl.abort(); auSumCtl = null; }
}

// openAudit: the sidebar link, the palette entry and the Access view's "full
// history" link. opts.session pre-selects a session. There is no Audit page on a
// phone.
function openAudit(opts) {
  if (typeof mobileActive === "function" && mobileActive(window.innerWidth)) return;
  const o = opts || {};
  auState.range = "7d";
  auState.filter = "";
  auState.session = typeof o.session === "string" ? o.session : "";
  auData.summary = null;
  auData.sumFailed = false;
  openDialog(AUDIT_PAGE_ID);
  auReload();
  auPaintAll();
}

// --- wiring ------------------------------------------------------------------

function initAuditPage() {
  const dlg = auEl(AUDIT_PAGE_ID);
  if (!dlg) return;
  dlg.addEventListener("close", auAbortAll);
  const range = auEl("au-range");
  if (range) range.addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-range]");
    if (!b) return;
    auState.range = b.dataset.range; // the pressed one too: it reads up to now
    auReload();
  });
  const filters = auEl("au-filters");
  if (filters) filters.addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-filter]");
    if (!b || b.dataset.filter === auState.filter) return;
    auState.filter = b.dataset.filter;
    auRefilter();
  });
  const sel = auEl("au-session");
  if (sel) sel.addEventListener("change", () => {
    auState.session = sel.value;
    auReload();
  });
  const more = auEl("au-more");
  if (more) more.addEventListener("click", () => {
    if (!auData.next) return;
    auMoreHeld = document.activeElement === more;
    auLoadList(true);
  });
  const csv = auEl("au-csv");
  // The download reads href after this handler, so a page left open for hours
  // still exports up to now.
  if (csv) csv.addEventListener("click", () => {
    csv.setAttribute("href", auditCsvHref(auState, Math.floor(Date.now() / 1000)));
  });
}

initAuditPage();
