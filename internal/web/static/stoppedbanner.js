"use strict";

// The stopped-sessions notice (reboot session restore, spec §5.4): a row of the sidebar's list (sidenotices.js) on the
// desktop, a banner in #stopped-banner-slot on the phone. When sessions stopped because the machine restarted or the user logged out, it says how many and
// offers Reopen all (one server run, polled until it ends) and End all (one confirm, then the existing kill per id).
// The phone's slot is part of the Sessions screen, which is the phone's list.
//
// It is driven by the sessions poll: refreshSessions calls stoppedBannerSync() after every new list, and the banner is
// rebuilt only when what it says changes. Every string is set as text; every button is wired with addEventListener.
// Every name another script calls is a function declaration (a top-level const of a classic script is not on globalThis).

const STOPPED_POLL_MS = 2000;
const STOPPED_POST_MS = 30000;
// The status GET's deadline (the sessions poll's SESSIONS_DEADLINE_MS, app.js): a request that never answers must count as a
// failed poll, or the loop hangs with the buttons locked.
const STOPPED_STATUS_MS = 10000;
// Consecutive failed status polls after which the poll stops quietly: the rows keep showing the truth, the timer must end.
const STOPPED_POLL_MAX_FAILS = 5;

let stoppedStarted = false;
let stoppedBusy = false; // a Reopen-all request or its poll is going
let stoppedAsked = [];   // the seats of the sessions it was pressed for (sessionseat.js), while it goes
let stoppedPolling = false;
let stoppedTimer = null;
let stoppedFails = 0;
let stoppedEndBusy = false;
let stoppedKey = null;
// The phone's one-row build is open (its paragraph and End all shown): kept across repaints while the banner shows, closed again
// when it goes away.
let stoppedBannerOpen = false;

// stoppedBannerModel(sessions): null with no stopped row, else { count, reopening, ids }. Only rows the server marked
// `stopped` count (nested shells included, as the server counts them): an ended row that merely came back from disk is
// plain exited and is never offered here. One that opens by itself (reopen_at) is not either, nor its shells, which come back with it (also when it is there already): nobody has to do a thing. `reopening` is true while any of them is being reopened by a run.
function stoppedBannerModel(sessions) {
  const list = (Array.isArray(sessions) ? sessions : []).filter(Boolean);
  const all = list.filter((s) => s.stopped);
  const there = new Set(list.filter((s) => !s.stopped).map((s) => s.id));
  const later = new Set(all.filter((s) => s.reopen_at).map((s) => s.id));
  const rows = all.filter((s) => !later.has(s.id) && !later.has(s.parent_id) && !(s.reopening && there.has(s.parent_id)));
  if (!rows.length) return null;
  return { count: rows.length, reopening: rows.some((s) => !!s.reopening), ids: rows.map((s) => s.id) };
}

// stoppedBannerText(model, running, ending): the words. `running` is this page's own run (request or poll) on top of
// what the rows say; `ending` is this page's End-all loop. While a run goes, Reopen all reads "Reopening…" and both
// buttons are disabled: ending a row a run is about to reopen would race it. While End all goes both are disabled too
// (a reopen on rows being ended would race the kills), but the label stays "Reopen all": nothing is reopening.
function stoppedBannerText(model, running, ending) {
  const n = model.count;
  const busy = !!(model.reopening || running);
  const locked = busy || !!ending;
  return {
    title: n + (n === 1 ? " session" : " sessions") + " stopped while CuliBox was off",
    body: "The machine restarted or you logged out. Reopen continues each Claude conversation; other sessions start fresh in the same folder.",
    reopenLabel: busy ? "Reopening…" : "Reopen all",
    reopenDisabled: locked,
    endDisabled: locked,
  };
}

// stoppedReopenSummary(status): the toast when a run ends. Counts are per session row (nested shells included), straight
// from GET /api/sessions/reopen-stopped. "" when the run had nothing in it.
function stoppedReopenSummary(st) {
  if (!st || !(st.total > 0 || st.reopened > 0 || st.failed > 0)) return "";
  const parts = [st.reopened + " reopened"];
  if (st.waiting > 0) parts.push(st.waiting + (st.waiting === 1 ? " opens later by itself" : " open later by themselves"));
  if (st.failed > 0) parts.push(st.failed + " failed");
  return parts.join(", ") + (parts.length > 1 ? " — see the stopped rows" : "");
}

// stoppedReopenFailText: the error toast for a Reopen-all request that was refused or got no answer. `msg` is the
// server's sentence when it sent one (a locked store names the way out).
function stoppedReopenFailText(status, msg) {
  if (msg) return "Reopen failed: " + msg;
  if (status === 0) return "No connection or no answer in time — the rows show what happened.";
  return "Reopen failed (" + status + ").";
}

// stoppedNotHomeItems(sessions, ids, lineOf): the stopped clones among `ids` with work not home, as { name, line, profile }.
// lineOf is the page's sessionNotHomeLine (the one confirmKill uses).
function stoppedNotHomeItems(sessions, ids, lineOf) {
  const want = new Set(ids || []);
  const out = [];
  for (const s of Array.isArray(sessions) ? sessions : []) {
    if (!s || !want.has(s.id) || !s.clone_of) continue;
    const line = lineOf(s);
    if (line) out.push({ name: s.name || s.id, line, profile: s.agent });
  }
  return out;
}

// stoppedOnNamedAccount(sessions, ids): any of these rows ran on an account other than the default. Its chats are in that
// account's folder, so /resume finds them only there.
function stoppedOnNamedAccount(sessions, ids) {
  const want = new Set(ids || []);
  // A combined account's old name is default: its chats are in ~/.claude like any other.
  const canon = typeof acctCanonical === "function" ? acctCanonical : require("./accounts.js").acctCanonical;
  return (Array.isArray(sessions) ? sessions : []).some((s) => s && want.has(s.id) && !!s.account && canon(s.account) !== "default");
}

// stoppedEndAllOpts(count, notHome, phone, named): the End all confirm (askConfirm's options). The not-home notes are confirmKill's
// own sentence (notHomeNote, shellnest.js); with several clones each is named. named: stoppedOnNamedAccount's answer.
function stoppedEndAllOpts(count, notHome, phone, named) {
  const note = typeof notHomeNote === "function" ? notHomeNote : require("./shellnest.js").notHomeNote;
  const items = notHome || [];
  const one = count === 1;
  const q = "End " + count + (one ? " stopped session?" : " stopped sessions?");
  const where = named ? " on the same account." : ".";
  const opts = {
    title: q,
    body: (one ? "Its conversation stays on disk and /resume can still open it" : "Their conversations stay on disk and /resume can still open them") + where,
    notes: items.map((it) => [(items.length > 1 ? it.name + ": " : "") + note(it.line)]),
    confirmLabel: "End all",
    danger: true,
  };
  // One link per clone with work not home (#424): each closes this question and opens the home of that work (Came home; a phone: the project's Branches).
  if (items.length) {
    const link = typeof notHomeAskLink === "function" ? notHomeAskLink : typeof module !== "undefined" && module.exports ? require("./shellnest.js").notHomeAskLink : () => null;
    const links = items.map((it) => link(it.profile, phone === true, items.length > 1 ? it.name : "")).filter(Boolean);
    if (links.length) opts.tail = links;
  }
  return opts;
}

// paintStoppedBanner(slot, model, handlers, running, ending, phone): the phone's banner for a model; an empty hidden
// slot for null and on the desktop, which has the row. handlers: { onReopen, onEnd }. One row (screen-budget design
// §2.3): the title as a disclosure button and Reopen all; the paragraph and End all sit in .banner-more, shown while
// the banner has .open.
function paintStoppedBanner(slot, model, handlers, running, ending, phone) {
  if (!slot) return;
  if (!model) stoppedBannerOpen = false;
  if (!model || !phone) { slot.replaceChildren(); slot.hidden = true; return; }
  const t = stoppedBannerText(model, running, ending);
  const h = handlers || {};
  const root = document.createElement("div");
  root.className = "banner is-needs";
  root.setAttribute("role", "status");
  const body = document.createElement("p");
  body.className = "t-sm";
  body.textContent = t.body;
  const reopen = document.createElement("button");
  reopen.type = "button";
  reopen.className = "btn btn-sm pri";
  reopen.textContent = t.reopenLabel;
  reopen.disabled = t.reopenDisabled;
  reopen.addEventListener("click", () => { if (h.onReopen) h.onReopen(); });
  const end = document.createElement("button");
  end.type = "button";
  end.className = "btn btn-ghost btn-sm";
  end.textContent = "End all";
  end.disabled = t.endDisabled;
  end.addEventListener("click", () => { if (h.onEnd) h.onEnd(); });
  const row = document.createElement("div");
  row.className = "banner-row";
  const tog = document.createElement("button");
  tog.type = "button";
  tog.className = "banner-title banner-tog";
  tog.setAttribute("aria-controls", "stopped-banner-more");
  tog.textContent = t.title;
  const sync = () => {
    root.classList.toggle("open", stoppedBannerOpen);
    tog.setAttribute("aria-expanded", stoppedBannerOpen ? "true" : "false");
  };
  // A toggle flips the open state in place: no rebuild, so the banner is not announced again.
  tog.addEventListener("click", () => { stoppedBannerOpen = !stoppedBannerOpen; sync(); });
  sync();
  row.append(tog, reopen);
  const more = document.createElement("div");
  more.className = "banner-more";
  more.setAttribute("id", "stopped-banner-more");
  const acts = document.createElement("div");
  acts.className = "banner-acts";
  acts.appendChild(end);
  more.append(body, acts);
  root.append(row, more);
  slot.replaceChildren(root);
  slot.hidden = false;
}

// stoppedNotice(model): the desktop row: how many, Reopen all, and End all in its menu. Why they stopped is the tooltip.
function stoppedNotice(model) {
  const t = stoppedBannerText(model, stoppedBusy, stoppedEndBusy);
  return {
    key: [model.count, t.reopenLabel, t.reopenDisabled, t.endDisabled].join("|"), tone: "amber", icon: "rotate-cw", live: "status",
    running: t.reopenLabel !== "Reopen all",
    text: model.count + (model.count === 1 ? " session stopped" : " sessions stopped"), tip: t.title + ". " + t.body,
    action: { label: t.reopenLabel, disabled: t.reopenDisabled, run: stoppedReopenAll },
    menu: [{ label: "End all", danger: true, disabled: t.endDisabled, run: stoppedEndAll }],
  };
}

// stoppedBannerSync: repaint from the page's last session list, only when what the banner says has changed.
function stoppedBannerSync() {
  const slot = document.getElementById("stopped-banner-slot");
  if (!slot) return;
  const model = stoppedBannerModel(typeof lastSessions !== "undefined" ? lastSessions : null);
  const phone = typeof mobileActive === "function" && mobileActive(window.innerWidth);
  if (typeof noticeSet === "function") noticeSet("stopped", model && !phone ? stoppedNotice(model) : null);
  // The layout is part of the key: crossing the phone edge repaints (the one-row build differs from the desktop's).
  const key = model ? (phone ? "p|" : "d|") + model.count + "|" + model.reopening + "|" + stoppedBusy + "|" + stoppedEndBusy : null;
  if (key === stoppedKey) return;
  stoppedKey = key;
  paintStoppedBanner(slot, model, { onReopen: stoppedReopenAll, onEnd: stoppedEndAll }, stoppedBusy, stoppedEndBusy, phone);
}

// stoppedBannerStart: once, from app start-up. The list poll drives it from then on.
function stoppedBannerStart() {
  if (stoppedStarted) return;
  stoppedStarted = true;
  stoppedBannerSync();
  // Crossing the phone breakpoint repaints at once, from the last list (the list poll may be seconds away).
  if (typeof mobileMediaQuery === "function" && window.matchMedia) {
    window.matchMedia(mobileMediaQuery()).addEventListener("change", stoppedBannerSync);
  }
}

function stoppedPollStop() {
  if (stoppedTimer !== null) clearTimeout(stoppedTimer);
  stoppedTimer = null;
  stoppedPolling = false;
  stoppedBusy = false;
  stoppedBannerSync();
}

// One poll step: the run's status, the list (so the rows repaint), then either the next step or the end.
async function stoppedPollTick() {
  stoppedTimer = null;
  let st;
  try {
    st = await api("/api/sessions/reopen-stopped", { timeoutMs: STOPPED_STATUS_MS });
  } catch (_) {
    stoppedFails++;
    if (stoppedFails >= STOPPED_POLL_MAX_FAILS) { stoppedPollStop(); return; }
    stoppedTimer = setTimeout(stoppedPollTick, STOPPED_POLL_MS);
    return;
  }
  stoppedFails = 0;
  try { await refreshSessions(); } catch (_) { /* the next step tries again */ }
  if (st && st.running) {
    stoppedTimer = setTimeout(stoppedPollTick, STOPPED_POLL_MS);
    return;
  }
  stoppedPollStop();
  const msg = stoppedReopenSummary(st);
  if (msg) showToast(msg, st.failed > 0 ? { warn: true } : undefined);
}

// Starts the one polling loop; a second call while one goes does nothing.
function stoppedPollStart() {
  if (stoppedPolling) return;
  stoppedPolling = true;
  stoppedFails = 0;
  stoppedTimer = setTimeout(stoppedPollTick, STOPPED_POLL_MS);
}

// stoppedRowsNow: refresh the list at once; a failure is the next poll's to retry.
async function stoppedRowsNow() {
  try { await refreshSessions(); } catch (_) { /* the poll tries again */ }
}

// stoppedAskedHere: session `s` came back because Reopen all was pressed on this page, so it is this page's, also when another one is on it
// already (terminal-tab.js take).
function stoppedAskedHere(s) { return stoppedBusy && !!s && !!s.seat && stoppedAsked.includes(s.seat); }

// stoppedReopenAll: the Reopen all button. POST sent as the restart POST is (method only, same-origin credentials).
// 202 {queued}: poll until the run ends (queued 0 is nothing to reopen: no poll, no toast). 409 reopen_running: a run
// already goes (another tab): poll it, no error. 423 store_locked: the server's sentence and the Unlock banner.
async function stoppedReopenAll() {
  if (stoppedBusy) return;
  stoppedBusy = true;
  const model = stoppedBannerModel(lastSessions);
  stoppedAsked = model ? lastSessions.filter((s) => s && model.ids.includes(s.id)).map((s) => s.seat) : [];
  stoppedBannerSync();
  let res;
  try {
    res = await withDeadline(STOPPED_POST_MS, (signal) => fetch("/api/sessions/reopen-stopped", { signal, method: "POST" }));
  } catch (_) {
    showToast(stoppedReopenFailText(0, ""), { error: true });
    stoppedBusy = false;
    stoppedBannerSync();
    await refreshSessions();
    return;
  }
  let body = null;
  try { body = (await res.json()) || null; } catch (_) { body = null; }
  // The rows say "reopening…" from the server's state; the first poll is 2 s away, so a short run would never show it.
  if (res.ok && body && body.queued > 0) { stoppedPollStart(); await stoppedRowsNow(); return; }
  if (res.ok) { stoppedBusy = false; stoppedBannerSync(); return; }
  if (res.status === 409 && body && body.code === "reopen_running") { stoppedPollStart(); await stoppedRowsNow(); return; }
  stoppedBusy = false;
  stoppedBannerSync();
  showToast(stoppedReopenFailText(res.status, res.status === 423 && body ? body.error || "" : ""), { error: true });
  if (res.status === 423 && typeof refreshStore === "function") refreshStore();
  await refreshSessions();
}

// stoppedEndAll: the End all button. One confirm; then killSession per id, in one batch whose collector swaps the
// per-session toasts for one summary, and an id that is already gone (404) is skipped quietly. Each stopped row is its own
// id (a stopped parent does not take its shells with it: the server's DELETE ends one session), so the list is the
// banner's own ids. The list refreshes once more at the end.
async function stoppedEndAll() {
  if (stoppedEndBusy) return;
  const model = stoppedBannerModel(lastSessions);
  if (!model) return;
  stoppedEndBusy = true;
  stoppedBannerSync(); // both buttons off until the loop ends: a Reopen all now would race the kills
  try {
    const items = stoppedNotHomeItems(lastSessions, model.ids, sessionNotHomeLine);
    const phone = typeof mobileActive === "function" && mobileActive(window.innerWidth);
    if (!(await askConfirm(stoppedEndAllOpts(model.count, items, phone, stoppedOnNamedAccount(lastSessions, model.ids))))) return;
    const now = Date.now();
    if (typeof endedMark === "function" && typeof endedByMe !== "undefined") {
      for (const id of model.ids) if (typeof killing === "undefined" || !killing.has(id)) endedMark(endedByMe, id, now);
    }
    const done = pendingToast("Ending " + model.count + (model.count === 1 ? " stopped session" : " stopped sessions") + "…");
    const results = [];
    const batch = { skipGone: true, collect: (sid) => (result) => results.push(result) };
    for (const id of model.ids) await killSession(id, batch);
    const ok = results.filter((r) => !(r.opts && (r.opts.error || r.opts.gone)));
    const bad = results.filter((r) => r.opts && r.opts.error);
    if (ok.length) done({ msg: "Ended " + ok.length + (ok.length === 1 ? " stopped session" : " stopped sessions"), opts: { desktopOnly: true } });
    else if (bad.length) done(bad.shift());
    else done();
    for (const r of bad) showToast(r.msg, r.opts);
    await refreshSessions();
  } finally {
    stoppedEndBusy = false;
    stoppedBannerSync();
  }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    stoppedBannerModel, stoppedBannerText, stoppedReopenSummary, stoppedReopenFailText, stoppedNotHomeItems, stoppedEndAllOpts,
    paintStoppedBanner, stoppedBannerSync, stoppedBannerStart, stoppedAskedHere,
  };
}
