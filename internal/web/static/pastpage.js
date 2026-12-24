"use strict";

// The Past sessions page (desktop only, pagehost.js): the conversations whose session is gone, newest first, each with one button that
// brings it back; and pastResume, the one way a past conversation is started again (the page's rows and the palette).
// pastmodel.js has the words; this file has the page around them, as camehomepage.js does for the branches: chSync keeps every node whose
// key stays, so a repaint (the sessions poll, an answer) leaves the focus, the open rows and the scroll where they are.
//
// Titles, first messages, branches and models come from files a box can write: text nodes only. Top-level names are ps-prefixed.
// Classic script: camehome.js (cameHomeMk, cameHomeBtn), camehomepage.js (chSync, chWhere, chRefocus, chPhone), pagehost.js, pending.js
// and app.js are page globals.

const PS_ID = "past-page";
const PS_TYPE_MS = 200; // after the last key of a search
const PS_LATE_MS = 1000; // a wait says what it does after this
const PS_AGAIN_MS = 5000; // the list is read again for a changed set of sessions at most this often
const PS_READ_TIMEOUT_MS = 20000;
const PS_PART_MS = 1500; // a list that lacks a place is read again after this
const PS_PART_MAX_MS = 60000; // for this long, then when asked to
const PS_KEEP_DOCS = "https://code.claude.com/docs/en/settings-reference#cleanupperioddays";

// rows: what is on screen. shown: the search and the project it answers (null: nothing was read yet). want: how many rows to show.
// partial: the server could not read every place in time. partUntil: when reading again for that ends (0: it has not begun); gaveUp: it did.
const psNew = () => ({ q: "", project: "", want: PS_PAGE, rows: [], total: 0, projects: [], unmatched: 0, unreadable: false, partial: false, partUntil: 0, gaveUp: false, shown: null, failed: false });
let psState = null; // from psReset, when the page opens
let psOpened = new Set(); // the open rows, by psKey
let psItems = new Map(); // psKey -> {data, failed, busy}: an open row's details
let psNotes = new Map(); // psKey -> {text, from, session}: why the last Resume did not start, until the server says something new of the row
const psBusy = new Map(); // what is being waited for (a psKey, "list") -> {late, done}
let psGen = 0; // the newest read, or keystroke, wins
let psTimer = 0;
let psReadAt = 0;
let psSeen = ""; // the live sessions at the last read
let psPaintAt = 0;
let psWired = false;

const psEl = (id) => document.getElementById(id);
const psUp = () => currentPage() === PS_ID;
const psQueryKey = () => JSON.stringify([psSearch(psState.q), psState.project]);
const psRowOf = (key) => psState.rows.find((r) => psKey(r) === key);

// psWait: run fn once per id: a second call while it runs gets the first one's promise. The controls that show the wait read psBusy: off
// at once, and with their "…ing" word after a second (rule 9 of the page rules).
function psWait(id, fn) {
  const on = psBusy.get(id);
  if (on) return on.done;
  const w = { late: false, done: null };
  psBusy.set(id, w);
  const timer = setTimeout(() => { w.late = true; psPaint(); }, PS_LATE_MS);
  w.done = (async () => {
    try {
      return await fn();
    } finally {
      clearTimeout(timer);
      psBusy.delete(id);
      psPaint();
    }
  })();
  psPaint();
  return w.done;
}

// psWaitPaint: a control's look while psWait(id) runs. aria-disabled, never disabled: a disabled button drops the keyboard's focus.
function psWaitPaint(btn, id, label, late) {
  const w = psBusy.get(id);
  const text = w && w.late ? late : label;
  if (btn.textContent !== text) btn.textContent = text;
  btn.classList.toggle("busy", !!(w && w.late));
  for (const a of ["aria-disabled", "aria-busy"]) {
    if (w) btn.setAttribute(a, "true");
    else btn.removeAttribute(a);
  }
}

// --- opening and reading ---------------------------------------------------------------------------------------

// openPastSessions: show the page. opts: {q, project} to open it on a search. Resolves true when it is on screen; false on a phone, and
// when another page keeps unsaved changes.
async function openPastSessions(opts) {
  const o = opts || {};
  if (chPhone()) return false;
  if (!psUp()) {
    const left = closePage();
    if (left !== true && !(await left)) return false;
    // The window may have crossed to a phone, or the page have been opened, while the question was open.
    if (chPhone()) return false;
    if (!psUp()) {
      psReset();
      psWire();
      if (!openPage(PS_ID)) return false;
      if (psUp()) psEl("past-q").focus(); // not the title, as on other pages: finding one is what this page is for, so typing searches
    }
  }
  if (typeof o.q === "string" || typeof o.project === "string") {
    psState.project = psText(o.project);
    psSetSearch(psText(o.q));
    psState.want = PS_PAGE;
  }
  psRead();
  return true;
}

function psReset() {
  psGen++;
  clearTimeout(psTimer);
  psState = psNew();
  psOpened = new Set();
  psItems = new Map();
  psNotes = new Map();
  psSetSearch("");
  psSay("");
}

function psSetSearch(q) {
  psState.q = q;
  if (psEl("past-q").value !== q) psEl("past-q").value = q;
}

// psLive: the set of live sessions, as one string.
function psLive() {
  return (Array.isArray(lastSessions) ? lastSessions : []).map((s) => s.id + (s.exited ? " x" : "")).sort().join("\n");
}

// psRead: the list from its top, as many rows as the page shows, so a row that came or went shifts nothing. A newer read, or a key typed
// meanwhile, drops this one's answer.
async function psRead() {
  const gen = ++psGen;
  clearTimeout(psTimer);
  const st = psState, key = psQueryKey(), q = psSearch(st.q), project = st.project;
  psReadAt = Date.now();
  psSeen = psLive();
  psPaint();
  const mine = () => gen === psGen && st === psState && psUp();
  let rows = [], got = 0, d = null;
  try {
    for (;;) {
      d = await api(psListPath(q, project, Math.min(PS_LIMIT, st.want - got), got), { timeoutMs: PS_READ_TIMEOUT_MS });
      if (!mine()) return;
      if (!d || !Array.isArray(d.rows)) throw new Error("not a list");
      got += d.rows.length;
      rows = psRows(rows.concat(d.rows));
      if (!d.rows.length || got >= st.want || got >= d.total) break;
    }
  } catch (_) {
    if (!mine()) return;
    st.failed = true;
    psPaint();
    return;
  }
  const top = st.shown !== key; // another search: from its first row
  Object.assign(st, {
    rows, total: typeof d.total === "number" ? d.total : rows.length, unmatched: d.unmatched, unreadable: d.unreadable === true, partial: d.partial === true,
    projects: (Array.isArray(d.projects) ? d.projects : []).filter((p) => psText(p)), shown: key, failed: false,
  });
  psPartNext(top);
  psPaint();
  if (top) psEl("past-body").scrollTop = 0;
}

// psPartNext: after an answer: a list that lacks a place is read again soon, for a minute. psTimer is the one timer of the list: any other
// read, a key typed or closing the page takes its place.
function psPartNext(fresh) {
  const st = psState;
  if (!st.partial) { st.partUntil = 0; st.gaveUp = false; return; }
  if (fresh || !st.partUntil) st.partUntil = Date.now() + PS_PART_MAX_MS;
  st.gaveUp = Date.now() >= st.partUntil;
  if (!st.gaveUp) psTimer = setTimeout(psPartRead, PS_PART_MS);
}

function psPartRead() {
  if (!psUp()) return;
  if (!document.hidden) { psRead(); return; }
  psState.partUntil = Date.now() + PS_PART_MAX_MS; // nobody looks: the minute starts when somebody does
  psTimer = setTimeout(psPartRead, PS_PART_MS);
}

// psOnSessions: from the sessions poll. A session that started or ended changes what the list says. The ages are painted again each minute.
function psOnSessions() {
  if (!psUp()) return;
  if (psLive() !== psSeen && Date.now() - psReadAt >= PS_AGAIN_MS) psRead();
  else if (Date.now() - psPaintAt >= 60000) psPaint();
}

// --- painting --------------------------------------------------------------------------------------------------

function psPaint() {
  if (!psUp()) return;
  psPaintAt = Date.now();
  const root = psEl("past-body");
  const was = chWhere(root, document.activeElement);
  psHead();
  chSync(root, psBody(Date.now()));
  chRefocus(root, was, "past-title");
}

// psHead: the project filter, in place: a list someone has open must not be rebuilt. The project it is on stays in it.
function psHead() {
  const pick = psEl("past-project");
  const names = psState.projects.includes(psState.project) || !psState.project ? psState.projects : [psState.project, ...psState.projects];
  const key = JSON.stringify(names);
  if (pick.dataset.key !== key) {
    pick.dataset.key = key;
    pick.replaceChildren(...["", ...names].map((n) => { const o = cameHomeMk("option", "", n || "All projects"); o.value = n; return o; }));
  }
  if (pick.value !== psState.project) pick.value = psState.project;
}

const psLine = (id, cls, text) => ({ id, key: cls + text, make: () => cameHomeMk("p", cls, text) });

function psBody(now) {
  const st = psState;
  const mine = st.shown === psQueryKey(); // the rows answer what is asked now
  if (st.failed && !mine) return [psFailed()];
  if (st.shown === null) return [psLine("reading", "ps-msg", "Reading the past sessions…")];
  // The rows of the search before stay until the new answer: the list does not flash empty at each key.
  const asked = st.shown !== JSON.stringify(["", ""]);
  const empty = asked ? "No past session matches." : st.unreadable ? "" : "No past session yet. A session you end shows up here.";
  const unmatched = psUnmatched(st.unmatched);
  return [
    ...(st.failed ? [psFailed()] : []),
    ...(st.unreadable ? [psLine("unreadable", "ps-status", "The list could not be read. This is what is on disk.")] : []),
    ...psGroups(st.rows, now).flatMap((g) => [
      { id: "group " + g.label, key: "", make: () => cameHomeMk("h2", "ps-group", g.label) },
      ...g.rows.map((r) => psRowItem(r, now)),
    ]),
    ...(st.partial ? (st.failed ? [] : [psPartial(st)]) : !st.rows.length && empty ? [psLine("empty", "ps-msg", empty)] : []),
    ...(st.rows.length < st.total && st.rows.length ? [{ id: "next", key: "", make: psMoreButton, update: (el) => psWaitPaint(el.querySelector("button"), "list", "Show more", "Reading…") }] : []),
    { id: "keep", key: "", make: psKeepLine },
    ...(unmatched ? [psLine("unmatched", "ps-status", unmatched)] : []),
  ];
}

// psPartial: in place of "No past session", or under the rows.
function psPartial(st) {
  const cls = st.rows.length ? "ps-status" : "ps-msg";
  if (!st.gaveUp) return psLine("partial", cls, PS_PARTIAL);
  return {
    id: "partial", key: cls + "again",
    make: () => {
      const p = cameHomeMk("p", cls);
      p.append(cameHomeMk("span", "", PS_PARTIAL), cameHomeBtn("Try again", "btn btn-sm ps-again", "Try again", () => { psState.partUntil = 0; psWait("list", psRead); }));
      return p;
    },
    update: (el) => psWaitPaint(el.querySelector("button"), "list", "Try again", "Reading…"),
  };
}

function psFailed() {
  return {
    id: "failed", key: "",
    make: () => {
      const p = cameHomeMk("p", "ps-msg");
      p.append(cameHomeMk("span", "", "Past sessions could not be loaded."), cameHomeBtn("Try again", "btn btn-sm ps-again", "Try again", () => { psWait("list", psRead); }));
      return p;
    },
    update: (el) => psWaitPaint(el.querySelector("button"), "list", "Try again", "Reading…"),
  };
}

function psMoreButton() {
  const p = cameHomeMk("p", "ps-next");
  p.append(cameHomeBtn("Show more", "btn", "Show more past sessions", () => {
    if (psBusy.has("list")) return;
    psState.want = psState.rows.length + PS_PAGE;
    psWait("list", psRead);
  }));
  return p;
}

function psKeepLine() {
  const p = cameHomeMk("p", "ps-status");
  const a = cameHomeMk("a", "link", "Claude Code's docs");
  a.href = PS_KEEP_DOCS;
  a.target = "_blank";
  a.rel = "noopener noreferrer";
  p.append(document.createTextNode("Claude Code deletes old conversations by itself. "), a);
  return p;
}

// psRowItem: one conversation: its line, and under it the details while it is open. The line's node stays for as long as the row does,
// and is written in place: a press always acts on the row of now.
function psRowItem(r, now) {
  const key = psKey(r);
  const open = psOpened.has(key);
  const note = psNote(r);
  return {
    id: "row " + key, key: "", make: () => cameHomeMk("div", "ps-row"),
    update: (el) => {
      chSync(el, [
        { id: "main " + key, key: "", make: () => psMain(key), update: (m) => psMainPaint(m, r, open, now) },
        ...(note && note.session ? [psLeftItem(key, note.session)] : []),
        ...(open ? [psDetailItem(key, r)] : []),
      ]);
    },
  };
}

function psMain(key) {
  const main = cameHomeMk("div", "ps-main");
  const fold = cameHomeMk("button", "ps-fold");
  fold.type = "button";
  fold.dataset.ctl = "fold";
  fold.append(cameHomeMk("span", "ps-arrow"), cameHomeMk("span", "ps-text"));
  fold.children[1].append(cameHomeMk("span", "ps-title"), cameHomeMk("span", "ps-sub"));
  fold.onclick = () => psToggle(key);
  main.append(fold);
  return main;
}

// psLeftItem: under a sentence about a session that is to be ended: the way to it. A line of its own: the sentence is in the fold's button.
function psLeftItem(key, session) {
  return {
    id: "left " + key, key: session,
    make: () => {
      const p = cameHomeMk("p", "ps-left");
      const b = cameHomeBtn(PS_LEFT_LINK, "btn btn-sm", PS_LEFT_LINK, () => { const r = psRowOf(key); if (r) psGoTo(session, r); });
      b.dataset.ctl = "left";
      p.append(b);
      return p;
    },
  };
}

// psNote: why the last Resume did not start this row ({text, session}), null when there is nothing to say. It goes when the server's own
// words about the row are others, and when the session it asks to end is gone.
function psNote(r) {
  const n = psNotes.get(psKey(r));
  if (!n || n.from !== JSON.stringify([r.state, r.reason])) return null;
  return n.session && !(Array.isArray(lastSessions) ? lastSessions : []).some((s) => s.id === n.session) ? null : n;
}

function psMainPaint(main, r, open, now) {
  const [fold, btn] = main.children;
  const [arrow, text] = fold.children;
  const set = (el, t) => { if (el.textContent !== t) el.textContent = t; };
  if (fold.getAttribute("aria-expanded") !== String(open)) {
    fold.setAttribute("aria-expanded", String(open));
    arrow.replaceChildren(uiIcon(open ? "chevron-down" : "chevron-right", { size: 14 }));
  }
  set(text.children[0], psTitle(r));
  set(text.children[1], psSub(r, now));
  const note = psNote(r);
  const why = note ? note.text : psText(r.reason);
  if (!why && text.children[2]) text.children[2].remove();
  if (why && !text.children[2]) text.append(cameHomeMk("span", "ps-why"));
  if (why) set(text.children[2], why);

  // No button is no node: focus on one that is only hidden would stay there.
  const b = psButton(r);
  if (!b) { if (btn) btn.remove(); return; }
  const el = btn || cameHomeMk("button", "btn btn-sm");
  if (!btn) {
    el.type = "button";
    el.dataset.ctl = "act";
    el.onclick = () => psAct(psKey(r), el);
    main.append(el);
  }
  el.setAttribute("aria-label", b.label + ": " + psTitle(r));
  psWaitPaint(el, psKey(r), b.label, b.act === "form" ? "Opening…" : "Resuming…");
}

// --- an open row -----------------------------------------------------------------------------------------------

function psToggle(key) {
  if (psOpened.has(key)) psOpened.delete(key);
  else { psOpened.add(key); psItemRead(key); }
  psPaint();
}

// psItemRead: the details, read each time a row is opened; what was read before stays on screen meanwhile.
async function psItemRead(key) {
  const r = psRowOf(key);
  const it = psItems.get(key) || { data: null, failed: false, busy: false };
  psItems.set(key, it);
  if (it.busy || !r) return;
  it.busy = true;
  let d = null;
  try { d = await api(psItemPath(r), { timeoutMs: PS_READ_TIMEOUT_MS }); } catch (_) { /* said in the row */ }
  it.busy = false;
  it.failed = !d || typeof d !== "object";
  if (!it.failed) it.data = d;
  if (psItems.get(key) === it) psPaint();
}

function psDetailItem(key, r) {
  const it = psItems.get(key) || { data: null, failed: false };
  const first = it.data ? psText(it.data.first_message) : "";
  const facts = it.data ? psFacts(it.data, r) : [];
  const state = it.failed ? "failed" : it.data ? "" : "reading";
  return {
    id: "more " + key, key: JSON.stringify([state, first, facts]),
    make: () => {
      const box = cameHomeMk("div", "ps-more");
      if (state === "reading") box.append(cameHomeMk("p", "ps-quiet", "Reading…"));
      if (state === "failed") {
        const p = cameHomeMk("p", "ps-quiet", "The details could not be loaded.");
        p.append(cameHomeBtn("Try again", "btn btn-sm ps-again", "Try again", () => psItemRead(key)));
        box.append(p);
      }
      if (first) box.append(...psFirst(first));
      if (facts.length) {
        const dl = cameHomeMk("dl", "ps-facts");
        for (const [k, v] of facts) dl.append(cameHomeMk("dt", "", k), cameHomeMk("dd", "", v));
        box.append(dl);
      }
      return box;
    },
  };
}

function psFirst(text) {
  const head = cameHomeMk("div", "ps-firsthead");
  const copy = cameHomeBtn("Copy", "btn btn-ghost btn-sm", "Copy the first message",
    () => copyText(text, (ok) => showToast(ok ? "First message copied" : "Could not copy. Select the message and copy it.", { error: !ok })));
  copy.dataset.ctl = "copy";
  head.append(cameHomeMk("h3", "ps-h", "First message"), copy);
  const box = cameHomeMk("div", "ps-first", text);
  // It scrolls by itself, so the keyboard must reach it.
  box.tabIndex = 0;
  box.setAttribute("role", "region");
  box.setAttribute("aria-label", "First message");
  return [head, box];
}

// --- the button ------------------------------------------------------------------------------------------------

function psAct(key, btn) {
  const r = psRowOf(key);
  const b = r && psButton(r);
  if (!b || psBusy.has(key)) return;
  if (b.act === "open") return psGoTo(r.session_id, r);
  if (b.act === "new") return psNewHere(r);
  return pastResume(r, btn);
}

// psGoTo: the session that has the conversation, in its pane (openTerminal closes the page).
function psGoTo(id, r) {
  const s = (Array.isArray(lastSessions) ? lastSessions : []).find((x) => x.id === id);
  openTerminal(id, (s && s.name) || psTitle(r));
}

// psNewHere: New session on the conversation's folder, with its project when there still is one.
function psNewHere(r) {
  return openSpawnDialog(profiles.some((p) => p.name === r.project) ? r.project : null, { cwd: r.cwd });
}

// pastResume: start a past conversation again. row: as the list gives it. trigger: the button on the page, or nothing when the press came
// from elsewhere (the palette): the wait and a refusal are then toasts. Resolves the started session, or null: refused, handed to New
// session, or the conversation is open and its session was shown. One conversation is started once, however many buttons ask.
function pastResume(row, trigger) {
  const b = psButton(row);
  if (chPhone() || !b || b.act === "new") return Promise.resolve(null);
  if (b.act === "open") { psGoTo(row.session_id, row); return Promise.resolve(null); }
  const key = psKey(row);
  const onPage = psUp() && !!trigger && psEl(PS_ID).contains(trigger);
  return psWait(key, async () => {
    psNotes.delete(key);
    const done = onPage ? null : pendingToast(b.act === "form" ? "Opening…" : "Resuming…");
    try {
      if (b.act === "form") return await psForm(row, psText(row.reason));
      // Its own page stays up until the session is there; any other page is asked first, as for every start.
      return await spawnSession({ place: row.place, id: row.id }, { resume: true, stay: psUp() });
    } catch (e) {
      const no = psRefusal(e);
      if (no.act === "open") { psGoTo(no.session, row); return null; }
      if (no.act === "form") return await psForm(row, no.text);
      psRefused(row, no.text, no.session);
      return null;
    } finally {
      if (done) done();
    }
  });
}

// psForm: New session, filled in and partly locked, with why it asks (spawnresume.js).
async function psForm(row, reason) {
  let d = null;
  try { d = await api(psItemPath(row), { timeoutMs: PS_READ_TIMEOUT_MS }); } catch (e) { psRefused(row, psRefusal(e).text); return null; }
  const form = d && d.form;
  // It changed since the list was read: what the server says of it now.
  if (!form) { psRefused(row, psText(d && d.reason) || reason); return null; }
  const opened = await openSpawnDialog(psText(form.agent), { resume: { place: row.place, id: row.id, title: psTitle(row), reason: reason || psText(form.reason), form } });
  if (opened === false && !chPhone()) psRefused(row, "Another session is starting. Try again when it is open.");
  return null;
}

// psRefused: say why it did not start: on its row, else (the page is closed, or the row is not in it) as a toast. The list is read again:
// something about the row is not what it said.
// session: the one the sentence asks to end, "" for none.
function psRefused(row, text, session) {
  const now = psUp() && psRowOf(psKey(row));
  if (!now) { psRefusedToast(text, session, row); return; }
  psNotes.set(psKey(row), { text, session: session || "", from: JSON.stringify([now.state, now.reason]) });
  psSay(text);
  psRead();
}

function psRefusedToast(text, session, row) {
  showToast(text, session ? { error: true, link: { label: PS_LEFT_LINK, run: () => psGoTo(session, row) } } : { error: true });
}

// psSay: for a screen reader: the sentence a sighted person sees appear on the row.
function psSay(text) {
  psEl("past-say").textContent = text;
}

// --- the page's own controls -----------------------------------------------------------------------------------

// psTyped: the search or the project changed: what was asked before does not count any more. The list is read after `ms`.
function psTyped(ms) {
  psGen++;
  clearTimeout(psTimer);
  psState.want = PS_PAGE;
  if (ms) psTimer = setTimeout(psRead, ms);
  else psRead();
}

// psWire: the static controls' listeners, once.
function psWire() {
  if (psWired) return;
  psWired = true;
  const q = psEl("past-q"), pick = psEl("past-project");
  q.addEventListener("input", () => { psState.q = q.value; psTyped(PS_TYPE_MS); });
  q.addEventListener("keydown", (e) => {
    // Esc clears a search first; the page closes on the next one.
    if (e.key !== "Escape" || q.value === "") return;
    e.preventDefault();
    psSetSearch("");
    psTyped(0);
  });
  pick.addEventListener("change", () => { psState.project = pick.value; psTyped(0); });
  psEl(PS_ID).addEventListener("close", () => { if (!psUp()) { psGen++; clearTimeout(psTimer); } }); // the event comes late: the page may be open again
}

// psStart: once, at page load: the sidebar's row. Not on a phone, which has no such page.
function psStart() {
  const side = psEl("side-past");
  if (!side) return;
  const show = () => { side.hidden = chPhone(); };
  side.onclick = () => { openPastSessions(); };
  show();
  if (typeof mobileMediaQuery === "function" && window.matchMedia) window.matchMedia(mobileMediaQuery()).addEventListener("change", show);
}
