"use strict";

// The rows of the person's other CuliBox machines, the pure half: the link that adds one, what its answer may say, and the words of a
// row. No DOM and no fetch, so `node --test` reaches it; servers.js asks and paints, serverspage.js is the Settings page.
//
// Everything another machine says is untrusted: a name is plain text of at most 40 characters, a colour is #rrggbb or nothing, a
// count is a whole number from 0 to 999.

const SRV_HASH = "#server=";
const SRV_KEY_RE = /^cbs_[0-9A-Za-z]{28}$/;
const SRV_CODE_RE = /^cbl_[0-9A-Z]{26}$/; // logincode.go makes it
const SRV_CODE_PART = "&login=";
const SRV_ZERO = { working: 0, waiting: 0, finished: 0 };

// The origin of an address the way the list keeps it, or null. The same rule as internal/servers CleanURL: https, or http to this
// machine or a private network (a tailnet included), and no user name, path, query or fragment. The key travels to that address.
function srvCleanURL(raw) {
  const text = typeof raw === "string" ? raw.trim() : "";
  if (!/^https?:\/\/[^/]/i.test(text) || /[\s@?#\\%]/.test(text)) return null;
  let u;
  try { u = new URL(text); } catch { return null; }
  if (u.pathname !== "/" || u.port === "0") return null;
  const host = u.hostname;
  const v6 = host.startsWith("[");
  if (v6 ? /^\[::(ffff:.*)?\]$/.test(host) : !/^[a-z0-9]([a-z0-9._-]*[a-z0-9])?$/.test(host) || host === "0.0.0.0") return null;
  if (u.protocol === "http:" && !srvNearby(host)) return null;
  return u.origin;
}

// Only this device: a page may ask it over http even when the page itself is https.
function srvLoopback(host) {
  return host === "localhost" || host === "[::1]" || /^127\.\d+\.\d+\.\d+$/.test(host);
}

// This device or a private network. host is URL.hostname, so an IP is already in its normal form.
function srvNearby(host) {
  if (srvLoopback(host) || /^\[f([cd][0-9a-f]|e[89ab])[0-9a-f]:/.test(host)) return true;
  const ip = /^(\d+)\.(\d+)\.\d+\.\d+$/.exec(host);
  if (!ip) return false;
  const a = Number(ip[1]), b = Number(ip[2]);
  return a === 10 || (a === 192 && b === 168) || (a === 172 && b >= 16 && b < 32) || (a === 169 && b === 254) || (a === 100 && b >= 64 && b < 128);
}

// A pasted link -> {url, key, code}, or null when it is not one. code signs one browser in there, once; "" in a link without it.
function srvParseLink(text) {
  const s = typeof text === "string" ? text.trim() : "";
  const at = s.indexOf(SRV_HASH);
  if (at < 0) return null;
  const url = srvCleanURL(s.slice(0, at)), [key, code, ...more] = s.slice(at + SRV_HASH.length).split(SRV_CODE_PART);
  if (!url || !SRV_KEY_RE.test(key) || more.length || (code !== undefined && !SRV_CODE_RE.test(code))) return null;
  return { url, key, code: code || "" };
}

// Where a click on a server goes: its login page with the one-time code, which that page posts itself, or CuliBox there.
function srvSignIn(url, code) {
  return url + (code ? "/login#token=" + code : "/");
}

// Pasted where a link belongs, but it is only where the machine is: from the address bar, or typed.
function srvIsAddress(text) {
  const s = typeof text === "string" ? text.trim() : "";
  return !s.includes(SRV_HASH) && /^(https?:\/\/\S+|[a-z0-9.-]+:\d+\/?)$/i.test(s);
}

// The link that shows the machine at address elsewhere, and signs one browser in with code. Both sit after "#": a browser never sends
// that part. null when the other machine would not take it.
function srvMakeLink(address, key, code) {
  const url = srvCleanURL(address);
  if (!url || !SRV_KEY_RE.test(key) || (code && !SRV_CODE_RE.test(code))) return null;
  return url + "/" + SRV_HASH + key + (code ? SRV_CODE_PART + code : "");
}

function srvCleanName(v) {
  return typeof v === "string" ? [...v.replace(/\p{C}/gu, "").trim()].slice(0, 40).join("") : "";
}

// What /api/server-status said -> {name, color, working, waiting, finished}, or null when it is not such an answer.
function srvCleanStatus(json) {
  if (!json || typeof json !== "object" || Array.isArray(json) || !Number.isInteger(json.v) || json.v < 1) return null;
  const count = (n) => (Number.isInteger(n) && n > 0 ? Math.min(n, 999) : 0);
  return {
    name: srvCleanName(json.name),
    color: typeof json.color === "string" && /^#[0-9a-fA-F]{6}$/.test(json.color) ? json.color : "",
    working: count(json.working), waiting: count(json.waiting), finished: count(json.finished),
  };
}

// This machine's own row, counted as countAgents (serverstatus_api.go) counts for the others; testdata/server-counts.json pins both.
function srvCountAgents(sessions) {
  const c = { ...SRV_ZERO };
  for (const s of Array.isArray(sessions) ? sessions : []) {
    if (!s || typeof s !== "object" || s.exited || s.shell_prompt || s.parent_id) continue;
    if (s.attention === "block") c.waiting++;
    else if (s.attention === "done") c.finished++;
    else if (s.attention === "background" || (!s.attention && s.activity === "working")) c.working++;
  }
  return c;
}

// An https page cannot read an http address (mixed content), except on this device. A click still opens it.
function srvMixed(pageProtocol, url) {
  if (pageProtocol !== "https:") return false;
  const u = new URL(url);
  return u.protocol === "http:" && !srvLoopback(u.hostname);
}

// One answer (or none) on top of a row's state {status, misses, goodAt, code}; null is a server not asked yet. One miss changes
// nothing on screen: a phone that changes network drops a request now and then.
function srvStep(state, result, now) {
  const s = state || { status: null, misses: 0, goodAt: 0, code: 0 };
  if (result.ok && result.status) return { status: result.status, misses: 0, goodAt: now, code: 200 };
  const code = result.ok ? 0 : result.code || 0;
  return { status: s.status, misses: s.misses + 1, goodAt: s.goodAt, code };
}

function srvAge(ms) {
  const m = Math.floor(ms / 60e3);
  if (m < 60) return m + "m";
  return m < 24 * 60 ? Math.floor(m / 60) + "h" : Math.floor(m / (24 * 60)) + "d";
}

// The words of a row, the first that applies. Finished comes last of the counts: a finished session keeps that state until its next
// prompt, so it would hide the rest. state.mixed is srvMixed's answer for the row. kind is the state's glyph (ICON_SERVER).
function srvRowText(state, now) {
  const row = (text, kind, amber = false, off = false) => ({ text, kind, amber, off });
  if (!state) return row("", "");
  if (state.code === 401) return row("link removed", "gone", false, true);
  if (state.mixed) return row("state needs https", "locked", false, true);
  if (state.misses >= 2) {
    const age = state.goodAt ? now - state.goodAt : 0;
    return row(age >= 60e3 ? "no answer for " + srvAge(age) : "no answer", "off", false, true);
  }
  const s = state.status;
  if (!s) return row("", "");
  if (s.waiting) return row(s.waiting + " waiting for you", "waiting", true);
  if (s.working) return row(s.working + " working", "working");
  if (s.finished) return row(s.finished + " finished", "ok");
  return row("nothing running", "ok");
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { srvCleanURL, srvLoopback, srvParseLink, srvIsAddress, srvMakeLink, srvSignIn, srvCleanName, srvCleanStatus, srvCountAgents, srvMixed, srvStep, srvRowText };
}
