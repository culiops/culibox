"use strict";

// A session that is started again (Restart, Reopen all, a newer agent, the saved token, Resume) has a new id, and the page keeps
// panes, docks, files, notes and more by session id. This file is the one place that says which id took over from which, and the one
// call that moves what is kept (#495).
//
// The seat. The server gives a session a seat, "<first id>@<created ms>", and hands it on to the session that takes over from it.
// So two ids with one seat are one session to the person, and a number that is used again has another seat.
//
// The memory (SEAT_KEY): for each seat the id that has it, when that session was created, and the ids it had before. A page that was
// closed while the sessions were started again reads it on its first list and moves what is stored under any of the older ids.
//
// When. seatSync runs on every session list, right after the page takes it and before anything reads what is kept (app.js
// refreshSessionsRun); seatTook runs on the answer to a restart, which can be here before a list names the new session. Both end in
// sessionTook(from, to) for each move, then in one repaint (seatShow).
//
// What never moves: write windows, sign-ins, a grant being typed, notifications and requests on their way. The new session has none
// of its own, and starts as any other does.

const SEAT_KEY = "culibox:seats"; // {v:1, s:{<seat>: {id, at, was: [<earlier id>]}}}
const SEAT_WAS = 10;  // earlier ids kept for one seat
const SEAT_MAX = 200; // seats kept; the oldest go first, a listed one never

// --- which id took over from which ---------------------------------------------------------------------------------

function seatIds(a) {
  const out = [];
  if (Array.isArray(a)) for (const id of a) if (typeof id === "string" && id && !out.includes(id)) out.push(id);
  return out.slice(-SEAT_WAS);
}

// seatParse: the stored text -> Map(seat -> {id, at, was}); anything else in it is left out.
function seatParse(raw) {
  const out = new Map();
  let o = null;
  try { o = JSON.parse(raw || "null"); } catch (_) { return out; }
  if (!o || o.v !== 1 || !o.s || typeof o.s !== "object" || Array.isArray(o.s)) return out;
  for (const seat of Object.keys(o.s)) {
    const m = o.s[seat];
    if (m && typeof m.id === "string" && m.id && Number.isFinite(m.at)) out.set(seat, { id: m.id, at: m.at, was: seatIds(m.was) });
  }
  return out;
}

function seatText(mem) { return JSON.stringify({ v: 1, s: Object.fromEntries(mem) }); }

// seatHolders: Map(seat -> {id, at}) of a list: the newest session of each seat.
function seatHolders(sessions) {
  const out = new Map();
  for (const s of sessions || []) {
    if (!s || typeof s.id !== "string" || typeof s.seat !== "string" || !s.id || !s.seat) continue;
    const at = Date.parse(s.created) || 0;
    const h = out.get(s.seat);
    if (!h || at >= h.at) out.set(s.seat, { id: s.id, at });
  }
  return out;
}

// seatOlder: the list was asked for before a restart that `mem` knows of: a seat is held by a session older than the one it had.
function seatOlder(mem, sessions) {
  for (const [seat, h] of seatHolders(sessions)) {
    const m = mem.get(seat);
    if (m && m.id !== h.id && h.at < m.at) return true;
  }
  return false;
}

// seatSame: `mem`, with each entry under the seat the list gives its session. One id with one time is one session: a CuliBox from before the
// seats, run for a while in between, has dropped the seat, and the next one made another.
function seatSame(mem, holders) {
  const now = new Map([...holders].map(([seat, h]) => [h.id, { seat, at: h.at }]));
  const out = new Map(mem);
  for (const [seat, m] of mem) {
    const n = now.get(m.id);
    if (holders.has(seat) || !n || !n.at || n.at !== m.at) continue;
    const o = out.get(n.seat);
    out.delete(seat);
    out.set(n.seat, { id: m.id, at: m.at, was: seatIds([...m.was, ...(o ? o.was : [])]) });
  }
  return out;
}

// seatStep: a list that is not older -> the next memory and the moves it makes, [[from, to]], in the order they are to be made. `to` is
// "" when the number belongs to another session now and nothing here can say whose the kept things are. `boot`: the first list of the
// page, so what is stored may be under any id the seat had. A page that never saw the seat has its first id to go by. A list of only
// one session (seatTook) moves that one and leaves the rest as they are.
function seatStep(mem, sessions, boot) {
  const holders = seatHolders(sessions);
  mem = seatSame(mem, holders);
  const listed = new Map(); // id -> its seat, in this list
  for (const [seat, h] of holders) listed.set(h.id, seat);
  const owner = new Map(); // id -> the seat of the session the kept things under it are of
  for (const [seat, m] of mem) if (!owner.has(m.id) || mem.get(owner.get(m.id)).at < m.at) owner.set(m.id, seat);
  const mine = (id, seat) => (owner.has(id) ? owner.get(id) === seat : !listed.has(id) || listed.get(id) === seat);

  const next = new Map(mem);
  const moves = [];
  for (const [seat, h] of holders) {
    const m = mem.get(seat);
    const olds = m && !boot ? [m.id] : [seat.slice(0, Math.max(0, seat.lastIndexOf("@"))), ...(m ? [...m.was, m.id] : [])];
    const from = [...new Set(olds)].filter((id) => id && id !== h.id && mine(id, seat));
    for (const id of [...from].reverse()) moves.push([id, h.id]); // the latest first: what it kept is the one that stays
    // A list that is older even when it was asked for again (app.js) is right: the server's clock was set back. The later time stays, or
    // every list after it would look old too.
    next.set(seat, { id: h.id, at: Math.max(h.at, m ? m.at : 0), was: seatIds([...(m ? m.was : []), ...from].filter((id) => id !== h.id)) });
  }
  for (const [seat, m] of mem) {
    if (holders.has(seat) || !listed.has(m.id)) continue;
    if (owner.get(m.id) === seat) moves.push([m.id, ""]);
    next.delete(seat);
  }
  for (const [seat, m] of next) {
    const was = m.was.filter((id) => !listed.has(id) || listed.get(id) === seat);
    if (was.length !== m.was.length) next.set(seat, Object.assign({}, m, { was }));
  }
  return { mem: seatTrim(next, holders), moves: seatOrder(moves) };
}

// seatOrder: what goes for good first, then a move out of a number before the one into it. Numbers that go round in a ring are dropped.
function seatOrder(moves) {
  const out = moves.filter((m) => m[1] === "");
  let rest = moves.filter((m) => m[1] !== "");
  while (rest.length) {
    const from = new Set(rest.map((m) => m[0]));
    const free = rest.filter((m) => !from.has(m[1]));
    if (!free.length) return out.concat([...from].sort().map((id) => [id, ""]));
    out.push(...free);
    rest = rest.filter((m) => !free.includes(m));
  }
  return out;
}

function seatTrim(mem, holders) {
  if (mem.size <= SEAT_MAX) return mem;
  const rank = [...mem].sort((a, b) => holders.has(b[0]) - holders.has(a[0]) || b[1].at - a[1].at);
  return new Map(rank.filter((e, i) => i < SEAT_MAX || holders.has(e[0])));
}

// seatMerge: what this page knows, onto what another page of the browser may have stored since: the later holder, the earlier ids of both.
function seatMerge(stored, mem) {
  const out = new Map(stored);
  for (const [seat, m] of mem) {
    const o = stored.get(seat);
    if (!o) { out.set(seat, m); continue; }
    const [last, first] = o.at > m.at ? [o, m] : [m, o];
    out.set(seat, { id: last.id, at: last.at, was: seatIds([...new Set([...first.was, first.id, ...last.was])].filter((id) => id !== last.id)) });
  }
  const here = new Set([...mem.values()].map((m) => m.id + "@" + m.at));
  for (const [seat, m] of stored) if (!mem.has(seat) && here.has(m.id + "@" + m.at)) out.delete(seat); // seatSame gave it another seat
  return seatTrim(out, mem);
}

// --- what is kept by session id ------------------------------------------------------------------------------------
// `to` "" means the things under `from` go. A session that has something under its new id already keeps that.

// seatMove: `o` is an object keyed by session id. True when it changed.
function seatMove(o, from, to) {
  if (!o || typeof o !== "object" || !Object.prototype.hasOwnProperty.call(o, from)) return false;
  if (!to || !Object.prototype.hasOwnProperty.call(o, to)) { if (to) o[to] = o[from]; } else seatDropped = true;
  delete o[from];
  return true;
}

// seatMoveMap: the same for a Map (or a Set) on the page.
function seatMoveMap(m, from, to) {
  if (!m || !m.has(from)) return false;
  if (to && !m.has(to)) { if (m instanceof Set) m.add(to); else m.set(to, m.get(from)); }
  m.delete(from);
  return true;
}

// seatDirtyTook: `dirty` is the Set of the sessions whose things this page changed and has not stored yet. What was stored has moved
// already (seatStored), perhaps for another page of the browser that has written since: so a page stores only what it had not.
//
//
// But a page hears of the new number a few seconds after another one, and what it stores in between comes under the old number again,
// beside what has moved: the move then drops it (seatLost). So a page that has stored it does so once more. `key`: where it is stored.
function seatDirtyTook(dirty, from, to, key) {
  const lost = seatLost.has(key) && seatKept.has(dirty) && seatKept.get(dirty).has(from);
  if (to && (lost || dirty.has(from))) dirty.add(to); // `from` stays: nothing is left stored under it
}

// seatSaved: this page is storing what it changed (`dirty`, before it is cleared).
const seatKept = new Map(); // dirty Set -> Set of the ids this page has stored
let seatLost = new Set();   // the keys where the move that is being made found something under both ids
let seatDropped = false;    // seatMove has just dropped one
function seatSaved(dirty) {
  if (!seatKept.has(dirty)) seatKept.set(dirty, new Set());
  for (const id of dirty) seatKept.get(dirty).add(id);
}

// seatIdsTook: a list of ids, `from` in its place as `to`, or out of it. The list itself when it does not hold `from`.
function seatIdsTook(ids, from, to) {
  if (!Array.isArray(ids) || !ids.includes(from)) return ids;
  return to && !ids.includes(to) ? ids.map((id) => (id === from ? to : id)) : ids.filter((id) => id !== from);
}

// seatDockTook: a shell dock ({ids, active, closed, ...}: shelldock.js) of any session, with `from` one of its shells. A new one, or `st`.
function seatDockTook(st, from, to) {
  if (!st || typeof st !== "object") return st;
  const ids = seatIdsTook(st.ids, from, to), closed = seatIdsTook(st.closed, from, to);
  if (ids === st.ids && closed === st.closed) return st;
  const out = Object.assign({}, st, { ids });
  if (closed !== undefined) out.closed = closed;
  if (st.active === from) out.active = to || (Array.isArray(ids) && ids[0]) || null;
  return out;
}

// seatFilesTook: a session's file tabs ({tabs, active}: docktabs.js): the ones read inside `from`'s box, and its All changes tab. A new
// state, or `st`.
function seatFilesTook(st, from, to) {
  if (!st || !Array.isArray(st.tabs)) return st;
  const keys = new Map(); // old key -> new key, null when the tab goes
  const tabs = [];
  const taken = new Set(st.tabs.map((t) => t && t.key));
  for (const t of st.tabs) {
    const box = !!t && t.box === from, review = !!t && t.review === true && t.key === "r:" + from;
    if (!box && !review) { tabs.push(t); continue; }
    const key = box ? "b:" + to + ":" + t.path : "r:" + to;
    if (!to || taken.has(key)) { keys.set(t.key, to ? key : null); continue; }
    keys.set(t.key, key);
    tabs.push(Object.assign({}, t, { key }, box ? { box: to } : {}));
  }
  if (!keys.size) return st;
  const active = keys.has(st.active) ? keys.get(st.active) || (tabs[0] && tabs[0].key) || null : st.active;
  return Object.assign({}, st, { tabs, active });
}

// seatLayoutTook: the stored grid (layout.js). Changed in place; true when it did. An emptied pane stays, for the indexes beside it.
function seatLayoutTook(o, from, to) {
  if (!o || !Array.isArray(o.cells)) return false;
  const cells = o.cells.filter((c) => c && typeof c === "object" && Array.isArray(c.tabs));
  const isTerm = (t, id) => !!t && !t.path && t.id === id;
  const open = !!to && cells.some((c) => c.tabs.some((t) => isTerm(t, to)));
  let changed = false;
  for (const c of cells) {
    const act = c.tabs[c.active];
    const tabs = [];
    let hit = false;
    for (const t of c.tabs) {
      const term = isTerm(t, from), box = !!t && t.path && t.box === from;
      if (!term && !box) { tabs.push(t); continue; }
      hit = true;
      if (!to || (term && open)) continue;
      if (term) t.id = to; else t.box = to;
      tabs.push(t);
    }
    if (hit) { c.tabs = tabs; c.active = Math.max(0, tabs.indexOf(act)); }
    const dock = seatDockTook(c.dock, from, to); // a layout from before a dock was its session's
    if (dock !== c.dock) { c.dock = dock; hit = true; }
    changed = changed || hit;
  }
  return changed;
}

// SEAT_STORES: every stored text that holds something by session id, and how it changes. A key that holds none is named in
// jstest/sessionseat.test.js, so a new one cannot be forgotten.
const SEAT_STORES = [
  { key: "agent-box:layout", took: seatLayoutTook },
  { key: "agent-box:shellDocks", took: (o, from, to) => seatEachTook(o && o.s, seatDockTook, from, to) },
  { key: "agent-box:dockTabs", took: (o, from, to) => seatEachTook(o && o.sessions, seatFilesTook, from, to) },
  { key: "agent-box:notes", took: (o, from, to) => seatMove(o && o.sessions, from, to) },
  { key: "agent-box:reviewed", took: (o, from, to) => seatMove(o && o.sessions, from, to) },
  { key: "agent-box:dockFollow", took: seatMove },
  { key: "agent-box:changesScope", took: seatMove },
];

// seatEachTook: `o` is keyed by session id and each entry names other sessions too: `fn` changes the entries, then the key moves.
function seatEachTook(o, fn, from, to) {
  if (!o || typeof o !== "object" || Array.isArray(o)) return false;
  let changed = false;
  for (const k of Object.keys(o)) {
    const n = fn(o[k], from, to);
    if (n !== o[k]) { o[k] = n; changed = true; }
  }
  return seatMove(o, from, to) || changed;
}

// seatStored moves what is stored. Written only where something changed.
function seatStored(storage, from, to) {
  seatLost = new Set();
  for (const s of SEAT_STORES) {
    seatDropped = false;
    try {
      const raw = storage.getItem(s.key);
      if (!raw || !raw.includes(from)) continue;
      const o = JSON.parse(raw);
      if (s.took(o, from, to)) storage.setItem(s.key, JSON.stringify(o));
      if (seatDropped) seatLost.add(s.key);
    } catch (_) { /* storage off or full, or not this page's text: what reads it says what it makes of it */ }
  }
}

// --- the page --------------------------------------------------------------------------------------------------------

let seatMem = null;   // the memory; null until the first list
let seatWrote = null; // what this page stored last

function seatStorage() {
  try { return typeof localStorage !== "undefined" ? localStorage : null; } catch (_) { return null; }
}

function seatRead() {
  try { return seatParse(seatStorage().getItem(SEAT_KEY)); } catch (_) { return new Map(); }
}

function seatSave() {
  if (seatText(seatMem) === seatWrote) return;
  seatMem = seatMerge(seatRead(), seatMem);
  seatWrote = seatText(seatMem);
  try { seatStorage().setItem(SEAT_KEY, seatWrote); } catch (_) { /* storage off or full: this page still knows */ }
}

// seatListOld: the list was asked for before a restart that this page, or another of the browser, has seen: it is asked for again (app.js).
function seatListOld(sessions) { return seatOlder(seatMem || seatRead(), sessions); }

// seatSync: a session list is here. An empty one says nothing about who has which id.
function seatSync(sessions) {
  if (!Array.isArray(sessions) || !sessions.length) return;
  const step = seatStep(seatMem || seatRead(), sessions, seatMem === null);
  seatMem = step.mem;
  for (const [from, to] of step.moves) sessionTook(from, to, sessions.find((s) => s && s.id === to) || null);
  if (step.moves.length) seatShow();
  seatSave();
}

// seatTook: `ns` is what a restart answered with. Until a list names it the page's own list does, in the place of the session it took over from.
function seatTook(ns) {
  if (!ns || !ns.id || !ns.seat || seatMem === null || seatOlder(seatMem, [ns])) return;
  if (typeof lastSessions !== "undefined" && Array.isArray(lastSessions)) lastSessions = seatList(lastSessions, ns);
  seatSync([ns]);
}

function seatList(sessions, ns) {
  return sessions.filter((s) => s && s.id !== ns.id).map((s) => (s.seat === ns.seat ? ns : s.parent_seat === ns.seat ? Object.assign({}, s, { parent_id: ns.id }) : s));
}

// sessionTook: session `from` goes on as `to` (`s`, its record), in everything the page keeps; `to` "" (and no `s`): what is kept goes.
// Names only: nothing is drawn, connected or closed before seatShow, when every part of the page has the new one. And nothing is stored
// but by seatStored: every page of the browser gets here, and one that lies behind the others would write what it has over theirs.
function sessionTook(from, to, s) {
  seatStored(seatStorage(), from, to);
  if (typeof drawerTook === "function") seatTry(drawerTook, from, to, s);
  if (typeof dockTook === "function") seatTry(dockTook, from, to, s);
  if (typeof ftTook === "function") seatTry(ftTook, from, to, s);
  if (typeof dkcTook === "function") seatTry(dkcTook, from, to, s);
  if (typeof editorFollowTook === "function") seatTry(editorFollowTook, from, to, s);
  if (typeof notesTook === "function") seatTry(notesTook, from, to, s);
  if (typeof reviewMarksTook === "function") seatTry(reviewMarksTook, from, to, s);
  if (typeof seenTook === "function") seatTry(seenTook, from, to, s);
  if (typeof tabsTook === "function") seatTry(tabsTook, from, to, s);
}

// seatShow: the page is drawn under the new names, and the terminals go on with the new sessions.
function seatShow() {
  if (typeof tabsTookShow === "function") seatTry(tabsTookShow);
  if (typeof dockTookShow === "function") seatTry(dockTookShow);
  if (typeof ntChanged === "function") seatTry(ntChanged, null);
  if (typeof editorReviewChanged === "function") seatTry(editorReviewChanged);
}

// seatTry: one part that fails must not keep the others, or the session list, from going on.
function seatTry(fn, ...args) {
  try { fn(...args); } catch (e) { console.error("session took over, " + fn.name + ":", e); }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    SEAT_KEY, SEAT_STORES, seatParse, seatText, seatOlder, seatStep, seatMerge, seatMove, seatMoveMap, seatDirtyTook, seatSaved, seatIdsTook, seatDockTook, seatFilesTook, seatLayoutTook, seatStored, seatList,
  };
}
