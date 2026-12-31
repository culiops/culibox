"use strict";

// The Servers block of the sidebar: this machine and the person's other CuliBox machines, one state per row. The page asks each
// machine itself (GET /api/server-status there, with the key its link gave), and a click opens that CuliBox: a plain link in the same
// tab, so Ctrl-click opens a new one and the unsaved-text question still comes first. The servers never talk to each other. What an
// answer may say and what a row says are serversmodel.js's; this file asks and paints, every server string as text.
//
// One timer serves all of them, 10 s after the last round ended, and none runs while the page is hidden or nobody is left to ask. A
// round is one request per server, and there is only ever one round: a slow answer delays the next one, it does not double it.

const SRV_EVERY_MS = 10000;
const SRV_TIMEOUT_MS = 5000;
const SRV_MAX_BYTES = 4096; // an answer has six short fields
const SRV_CODE_MS = 10 * 60e3; // as long as the other machine takes a sign-in code

let srvList = []; // GET /api/servers: {id, url, key, name, label, color}
let srvListRead = false;
const srvStates = new Map(); // id -> srvStep's state, plus mixed
const srvStopped = new Set(); // ids whose link was removed: not asked until the list is read again
const srvCodes = new Map(); // id -> {code, until}: a server just added opens signed in. In this page only: a reload forgets it
const SRV_FOLD_KEY = "culibox:serversFolded";
const srvRows = new Map(); // id ("" is this machine) -> {el, name, signs}
let srvHead = null; // {el, arrow, sum, count, rows}: the head that folds the list, made once
let srvFolded = false;
let srvSelfCounts = null; // null until the first session list
let srvTimer = null;
let srvBusy = false; // a round is out
let srvAgain = false; // something changed during that round: the next one follows at once

// srvReadJSON: the body as JSON. It reads no further than an answer can be long: a machine that is not what it was could send without end.
async function srvReadJSON(r) {
  const reader = r.body.getReader(), utf8 = new TextDecoder();
  let text = "", size = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) return JSON.parse(text + utf8.decode());
    size += value.length;
    if (size > SRV_MAX_BYTES) {
      reader.cancel().catch(() => {});
      throw new Error("not an answer");
    }
    text += utf8.decode(value, { stream: true });
  }
}

// srvAsk: one question to one server. code is the HTTP status, or 0 when there was no answer or it was not a CuliBox's.
async function srvAsk(url, key) {
  try {
    const r = await fetch(url + "/api/server-status", {
      headers: { Authorization: "Bearer " + key }, credentials: "omit", cache: "no-store", redirect: "error",
      referrerPolicy: "no-referrer", signal: deadlineSignal(SRV_TIMEOUT_MS),
    });
    if (!r.ok) return { ok: false, code: r.status };
    const status = srvCleanStatus(await srvReadJSON(r));
    return status ? { ok: true, status } : { ok: false, code: 0 };
  } catch (_) {
    return { ok: false, code: 0 };
  }
}

// srvStateOf: what is known of one server, or null when it was not asked yet or is not in the list.
function srvStateOf(id) {
  return srvStates.get(id) || null;
}

function srvKeepCode(id, code) {
  srvCodes.set(id, { code, until: Date.now() + SRV_CODE_MS });
}

// srvLiveCode: that server's sign-in code, "" when there is none or its ten minutes are over.
function srvLiveCode(id) {
  const c = srvCodes.get(id);
  return c && Date.now() < c.until ? c.code : "";
}

// srvAim: el opens the server, signed in while its code lives. A browser reads href after the click's own handlers, so the code is in
// the address for that click only: not under the pointer, not in "Copy link address". The right button is no click: on Windows its
// menu opens before the address is back.
function srvAim(el, id, url) {
  el.href = srvSignIn(url, "");
  el.rel = "noreferrer";
  const aim = (e) => {
    const code = e.button > 1 ? "" : srvLiveCode(id);
    if (!code) return;
    el.href = srvSignIn(url, code);
    setTimeout(() => { el.href = srvSignIn(url, ""); }, 0);
  };
  el.addEventListener("click", aim);
  el.addEventListener("auxclick", aim);
}

function srvSet(el, k, v) {
  if (el[k] !== v) el[k] = v;
}

function srvSpan(cls) {
  const e = document.createElement("span");
  e.className = cls;
  return e;
}

// srvSigns: the two marks of a server, here and in Settings: the machine, in its colour, and its state in glyph and words. The words
// say it all; the glyphs are decoration (uiIcon hides them from a screen reader).
function srvSigns(self, cls) {
  const signs = { mach: srvSpan("srv-mach"), state: srvSpan(cls), glyph: srvSpan("srv-glyph"), words: srvSpan("srv-words"), kind: "", color: "" };
  signs.mach.append(uiIcon(self ? ICON_SERVER.self : ICON_SERVER.other, { size: 16 }));
  signs.state.append(signs.glyph, signs.words);
  return signs;
}

// srvPaintSigns: look is srvLook's. Nothing is drawn anew that says the same. The browser itself drops a colour it does not know.
function srvPaintSigns(signs, look) {
  const color = look.off ? "" : look.color; // a machine that does not answer is grey
  srvSet(signs.words, "textContent", look.text);
  if (signs.color !== color) signs.mach.style.color = signs.color = color;
  if (signs.kind === look.kind) return;
  signs.kind = look.kind;
  signs.glyph.className = "srv-glyph is-" + look.kind;
  signs.glyph.replaceChildren(...(look.kind ? [uiIcon(ICON_SERVER[look.kind], { size: 13 })] : []));
}

// srvMakeHead: "Servers", a button that folds the list. The browser remembers it.
function srvMakeHead() {
  const el = document.createElement("button"), words = document.createElement("span"), rows = document.createElement("div");
  const head = srvHead = { el, rows, arrow: srvSpan("srv-arrow"), sum: srvSpan("srv-sum"), count: document.createElement("span") };
  el.type = "button";
  el.className = "srv-h";
  words.textContent = "Servers";
  head.sum.append(uiIcon(ICON_SERVER.waiting, { size: 13 }), head.count);
  el.append(head.arrow, words, head.sum);
  rows.id = "srv-rows";
  rows.className = "srv-rows";
  el.setAttribute("aria-controls", rows.id);
  el.onclick = () => {
    srvFold(!srvFolded);
    try { localStorage.setItem(SRV_FOLD_KEY, srvFolded ? "1" : ""); } catch (_) { /* storage off: until the next load */ }
  };
  let was = "";
  try { was = localStorage.getItem(SRV_FOLD_KEY); } catch (_) { /* open */ }
  srvFold(was === "1");
}

function srvFold(on) {
  srvFolded = on;
  srvHead.rows.hidden = on;
  srvHead.el.setAttribute("aria-expanded", String(!on));
  srvHead.el.title = on ? "Show the servers" : "Hide the servers";
  srvHead.arrow.replaceChildren(uiIcon(on ? ICON_LOCKED.expand : ICON_LOCKED.collapse, { size: 14 }));
  srvPaintSum();
}

// srvPaintSum: folded, the head still says how many agents wait on the other machines. This one's own are in the list below it.
function srvPaintSum() {
  if (!srvHead) return;
  let n = 0;
  if (srvFolded) for (const s of srvList) if (srvLook(s).kind === "waiting") n += srvStateOf(s.id).status.waiting;
  srvHead.sum.hidden = !n;
  srvSet(srvHead.count, "textContent", n ? n + " waiting for you" : "");
}

function srvMakeRow(id, url) {
  const el = document.createElement(url ? "a" : "div");
  el.className = "srv-row";
  if (url) srvAim(el, id, url);
  else {
    el.setAttribute("aria-current", "true");
  }
  const signs = srvSigns(!id, "srv-state"), name = srvSpan("srv-name");
  el.append(signs.mach, name, signs.state);
  return { el, name, signs };
}

// srvPaintRow: the row's words and marks, into its own elements.
function srvPaintRow(id, look) {
  const r = srvRows.get(id);
  if (!r) return;
  srvSet(r.name, "textContent", look.name);
  srvSet(r.el, "title", look.name);
  srvPaintSigns(r.signs, look);
  r.el.classList.toggle("is-waiting", look.amber);
  r.el.classList.toggle("is-off", look.off);
}

// srvLook: what a server's row shows, here and in Settings: the person's own name for it, else the one it gives (own), its colour as
// it last said it, and the words of its state.
function srvLook(s) {
  const state = srvStateOf(s.id), live = state && state.status;
  const own = (live && live.name) || srvCleanName(s.name) || new URL(s.url).host;
  return { name: srvCleanName(s.label) || own, own, color: live ? live.color : s.color || "", ...srvRowText(state, Date.now()) };
}

function srvPaintServer(s) {
  srvPaintRow(s.id, srvLook(s));
  srvPaintSum();
}

// srvPaintSelf: this machine's own row, from the page's session list. Without a list (the label came first) only the name is painted.
function srvPaintSelf(sessions) {
  if (Array.isArray(sessions)) srvSelfCounts = srvCountAgents(sessions);
  const state = srvSelfCounts && { status: srvSelfCounts, misses: 0, code: 200 };
  srvPaintRow("", { name: window.__envLabel || "This machine", color: window.__envColor || "", ...srvRowText(state, 0) });
}

// srvBuild: the rows for the list, once per change of it. A row that stays keeps its elements, and its place unless the order moved.
function srvBuild() {
  const nav = document.getElementById("servers");
  if (!nav) return;
  const ids = srvList.length ? ["", ...srvList.map((s) => s.id)] : [];
  if (ids.join() !== [...srvRows.keys()].join()) {
    const old = new Map(srvRows);
    srvRows.clear();
    for (const id of ids) srvRows.set(id, old.get(id) || srvMakeRow(id, id && srvList.find((s) => s.id === id).url));
    if (!srvHead) srvMakeHead();
    srvHead.rows.replaceChildren(...[...srvRows.values()].map((r) => r.el));
    nav.replaceChildren(...(ids.length ? [srvHead.el, srvHead.rows] : []));
  }
  nav.hidden = !ids.length;
  srvPaintSelf();
  srvList.forEach(srvPaintServer);
  srvPaintSum();
}

// srvReload: the list again, after Add, Rename and Remove in Settings and at load. It also asks a server again whose link was removed.
async function srvReload() {
  let r;
  try { r = await api("/api/servers"); } catch (_) {
    if (!srvListRead) srvLater(); // at load: without the list there is no block at all
    return;
  }
  srvListRead = true;
  srvList = (r && Array.isArray(r.servers) && r.servers) || [];
  srvStopped.clear();
  for (const id of [...srvStates.keys()]) if (!srvList.some((s) => s.id === id)) srvStates.delete(id);
  for (const s of srvList) if (srvMixed(location.protocol, s.url)) srvStates.set(s.id, { ...srvStep(null, { ok: false }, 0), mixed: true });
  srvBuild();
  srvRound();
}

function srvLater() {
  clearTimeout(srvTimer);
  srvTimer = document.hidden ? null : setTimeout(srvTick, SRV_EVERY_MS);
}

function srvTick() {
  clearTimeout(srvTimer);
  srvTimer = null;
  if (document.hidden) return; // coming back starts it again
  if (srvListRead) srvRound(); else srvReload();
}

async function srvRound() {
  if (srvBusy) { srvAgain = true; return; }
  clearTimeout(srvTimer);
  srvTimer = null;
  const ask = document.hidden ? [] : srvList.filter((s) => !srvStopped.has(s.id) && !srvMixed(location.protocol, s.url));
  if (!ask.length) return;
  srvBusy = true;
  srvAgain = false;
  try { await Promise.all(ask.map(async (s) => {
    const result = await srvAsk(s.url, s.key);
    if (!srvList.some((x) => x.id === s.id)) return; // removed while it was asked
    if (result.code === 401) srvStopped.add(s.id);
    srvStates.set(s.id, srvStep(srvStateOf(s.id), result, Date.now()));
    srvPaintServer(s);
    if (typeof serversPageTick === "function") serversPageTick(); // Settings > Servers shows the same words
  })); } finally { srvBusy = false; }
  if (srvAgain) srvRound(); else if (srvList.some((s) => !srvStopped.has(s.id))) srvLater();
}

// srvDropLink: a server link opened as a page: its key goes from the address bar, and nothing else happens. login.html does the same.
function srvDropLink() {
  if (String(location.hash || "").startsWith("#server=")) history.replaceState(history.state, "", location.pathname + location.search);
}

// srvStart: once, from app start-up.
function srvStart() {
  srvDropLink();
  window.addEventListener("hashchange", srvDropLink); // the link pasted into this open page
  document.addEventListener("visibilitychange", srvTick);
  srvTick();
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { srvAsk, srvStateOf, srvKeepCode, srvLiveCode, srvAim, srvSigns, srvPaintSigns, srvLook, srvPaintSelf, srvReload, srvStart };
}
