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
const srvRows = new Map(); // id ("" is this machine) -> {el, dot, name, state}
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

// srvAim: el opens the server, signed in while its code lives. A browser reads href after the click's own handlers, so the code is in
// the address for that click only: not under the pointer, not in "Copy link address".
function srvAim(el, id, url) {
  el.href = srvSignIn(url, "");
  el.rel = "noreferrer";
  const aim = () => {
    const c = srvCodes.get(id);
    if (!c || !c.code || Date.now() >= c.until) return;
    el.href = srvSignIn(url, c.code);
    setTimeout(() => { el.href = srvSignIn(url, ""); }, 0);
  };
  el.addEventListener("click", aim);
  el.addEventListener("auxclick", aim);
}

function srvSet(el, k, v) {
  if (el[k] !== v) el[k] = v;
}

function srvMakeRow(id, url) {
  const el = document.createElement(url ? "a" : "div");
  el.className = "srv-row";
  if (url) srvAim(el, id, url);
  else {
    el.setAttribute("aria-current", "true");
  }
  const part = (cls) => {
    const s = document.createElement("span");
    s.className = cls;
    el.appendChild(s);
    return s;
  };
  const dot = part("srv-dot");
  dot.setAttribute("aria-hidden", "true");
  return { el, dot, name: part("srv-name"), state: part("srv-state") };
}

// srvPaintRow: the row's words into its own elements. The browser itself drops a colour it does not know.
function srvPaintRow(id, look) {
  const r = srvRows.get(id);
  if (!r) return;
  srvSet(r.name, "textContent", look.name);
  srvSet(r.el, "title", look.name);
  srvSet(r.state, "textContent", look.text);
  if (r.color !== look.color) r.dot.style.backgroundColor = r.color = look.color;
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
    const head = document.createElement("div");
    head.className = "srv-h";
    head.textContent = "Servers";
    nav.replaceChildren(...(ids.length ? [head, ...[...srvRows.values()].map((r) => r.el)] : []));
  }
  nav.hidden = !ids.length;
  srvPaintSelf();
  srvList.forEach(srvPaintServer);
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
  module.exports = { srvAsk, srvStateOf, srvKeepCode, srvAim, srvLook, srvPaintSelf, srvReload, srvStart };
}
