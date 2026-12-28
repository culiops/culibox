"use strict";

// The model of the Past sessions page (pastpage.js): what each row says and which button it has. Pure: no DOM, no network, no clock of
// its own (every time is handed in), so `node --test` reaches every state.
//
// A row is what GET /api/past-sessions answers: {place, id, title, project, tier, cwd, last_activity, state, name?, reason?, session_id?, can_new?}.
// Its title came from a file a box can write: it is only ever text.
// Classic script: names are ps-prefixed page globals, exported under node.

const PS_PAGE = 30; // rows in the first answer, and in each "Show more"
const PS_LIMIT = 100; // the most rows one request may ask for
const PS_PARTIAL = "Some conversations are still being read.";
const PS_LEFT_LINK = "Show that session"; // the ended session whose agent may still run, to end it
const PS_Q_BYTES = 200; // the longest search the server takes

// psDep: a page global in the browser, the module under node.
function psDep(name, file) {
  return typeof globalThis[name] === "function" ? globalThis[name] : require(file)[name];
}

const psText = (v) => (typeof v === "string" ? v : "");

// psKey: one conversation. An id belongs to its place: a box chooses the ids it reports.
function psKey(row) {
  return psText(row && row.place) + "\n" + psText(row && row.id);
}

// psRows: the rows of an answer that name a conversation, each conversation once (two pages of one list may overlap).
function psRows(list) {
  const seen = new Set();
  return (Array.isArray(list) ? list : []).filter((r) => {
    if (!r || typeof r !== "object" || !psText(r.place) || !psText(r.id) || seen.has(psKey(r))) return false;
    seen.add(psKey(r));
    return true;
  });
}

// psTime: an RFC 3339 time as unix ms, NaN when there is none (Go's zero time is none).
function psTime(iso) {
  const ms = Date.parse(psText(iso));
  return ms > 0 ? ms : NaN;
}

// psDaysAgo: local calendar days from `ms` to `now`. Counted on dates, not on 24-hour blocks: a day of a clock change has 23 or 25 hours.
function psDaysAgo(ms, now) {
  const day = (t) => { const d = new Date(t); return Date.UTC(d.getFullYear(), d.getMonth(), d.getDate()); };
  return Math.round((day(now) - day(ms)) / 86400000);
}

// psAgo: "just now", "40 min ago", "3 h ago", "1 day ago", "5 weeks ago"; "" when the time is not known.
function psAgo(iso, now) {
  const ms = psTime(iso);
  if (Number.isNaN(ms)) return "";
  const min = Math.floor((now - ms) / 60000);
  if (min < 1) return "just now"; // or a clock a little ahead of ours
  if (min < 60) return min + " min ago";
  const days = psDaysAgo(ms, now);
  if (min < 24 * 60 || days < 1) return Math.floor(min / 60) + " h ago";
  if (days < 21) return days + (days === 1 ? " day ago" : " days ago");
  return Math.floor(days / 7) + " weeks ago";
}

// psGroups: the rows under Today, Yesterday, Last 7 days and Older, in the server's order (newest first); a group with no row is left out.
function psGroups(rows, now) {
  const groups = ["Today", "Yesterday", "Last 7 days", "Older"].map((label) => ({ label, rows: [] }));
  for (const r of rows) {
    const ms = psTime(r.last_activity);
    const days = Number.isNaN(ms) ? Infinity : psDaysAgo(ms, now);
    groups[days < 1 ? 0 : days === 1 ? 1 : days <= 7 ? 2 : 3].rows.push(r);
  }
  return groups.filter((g) => g.rows.length);
}

// psButton: the row's one button as {label, act}, or null. A state this page does not know gets none.
//   "resume"  start it as it was          "form"  New session, filled in
//   "open"    go to the session that has it    "new"  a new session in its folder
function psButton(row) {
  const s = row && row.state;
  if (s === "ready") return { label: "Resume", act: "resume" };
  if (s === "form") return { label: "Resume…", act: "form" };
  if (s === "open" && psText(row.session_id)) return { label: "Open", act: "open" };
  if (s === "off" && row.can_new === true) return { label: "New session here", act: "new" };
  return null;
}

const PS_TIERS = { box: "box", copy: "private copy", host: "host" };
const psTier = (row) => (Object.prototype.hasOwnProperty.call(PS_TIERS, row.tier) ? PS_TIERS[row.tier] : "");

// psTitle: the row's first line, "ai-agent · Build the loop": the name a person gave the session, then what this conversation is about
// (a session can have had many).
function psTitle(row) {
  const title = psText(row && row.title).trim(), name = psText(row && row.name).trim();
  return [name, title === name ? "" : title].filter(Boolean).join(" · ") || "No title";
}

// psSub: the row's second line, "culipulse · box · ~/culipulse · 40 min ago". What is not known is left out.
function psSub(row, now) {
  return [psText(row.project), psTier(row), psDep("shortPath", "./fsops.js")(psText(row.cwd)), psAgo(row.last_activity, now)].filter(Boolean).join(" · ");
}

// psSearch: what was typed as the server takes it: at most PS_Q_BYTES of UTF-8, cut between characters.
function psSearch(text) {
  let out = "", n = 0;
  for (const ch of psText(text).trim()) {
    const cp = ch.codePointAt(0);
    if (cp >= 0xd800 && cp <= 0xdfff) continue; // half a pair: it cannot be put in a URL
    n += cp < 0x80 ? 1 : cp < 0x800 ? 2 : cp < 0x10000 ? 3 : 4;
    if (n > PS_Q_BYTES) break;
    out += ch;
  }
  return out.trim();
}

const psListPath = (q, project, limit, offset) => "/api/past-sessions?q=" + encodeURIComponent(q) + "&project=" + encodeURIComponent(project)
  + "&limit=" + limit + "&offset=" + offset;
const psItemPath = (row) => "/api/past-sessions/item?place=" + encodeURIComponent(row.place) + "&id=" + encodeURIComponent(row.id);

// psUnmatched: the line about box conversations that are not in the list, "" when there are none.
function psUnmatched(n) {
  if (!(typeof n === "number" && n > 0)) return "";
  return n === 1 ? "1 older box conversation is not listed: CuliBox cannot tell its project."
    : n + " older box conversations are not listed: CuliBox cannot tell their project.";
}

// psFacts: an open row's lines under the first message, [label, value]. d: the item's answer; row: the list's.
function psFacts(d, row) {
  const when = (iso) => (Number.isNaN(psTime(iso)) ? "" : new Date(psTime(iso)).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" }));
  const mode = psText(d.permission);
  return [
    ["Model", psText(d.model)],
    ["Permissions", mode && psDep("permModeLabel", "./spawnform.js")(mode)],
    ["Account", psText(d.account)],
    ["Branch", psText(d.branch)],
    ["Started", when(d.started)],
    ["Last activity", when(row.last_activity)],
  ].filter(([, v]) => v);
}

// PS_FORM_CODES: the refusals of a resume that New session has a step for: something changed, unlock the store, give the account a token,
// share the folder.
const PS_FORM_CODES = ["needs_form", "store_locked", "store_unavailable", "account_no_token", "not_shared"];

// psRefusal: what a refused or failed resume means (the error api() throws): {act, text, session}.
//   "open"  a session has the conversation: go to it (session)
//   "form"  New session, filled in, with the server's sentence
//   "say"   the sentence stays on the row; with a session, beside a link to it: it has ended, its agent may still run (PS_LEFT_LINK)
// `next` names the control New session shows for a refusal (#425), so it has a step for that one too. A bug report is no step: a start
// that failed for a reason nothing classifies stays on the row.
function psRefusal(e) {
  const body = (e && e.body) || {};
  const code = psText(e && e.code);
  const said = typeof (e && e.status) === "number" && psText(body.error).trim();
  const text = said ? said.charAt(0).toUpperCase() + said.slice(1) : "This session could not be resumed. Try again.";
  if (code === "conversation_open" && psText(body.session_id)) return { act: "open", text, session: body.session_id };
  const step = body.next && typeof body.next === "object" && body.next.kind !== "report";
  return { act: PS_FORM_CODES.includes(code) || step ? "form" : "say", text, session: code === "agent_left" ? psText(body.session_id) : "" };
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { PS_PAGE, PS_LIMIT, PS_PARTIAL, PS_LEFT_LINK, psKey, psRows, psAgo, psDaysAgo, psGroups, psButton, psTitle, psSub, psSearch, psListPath, psItemPath, psUnmatched, psFacts, psRefusal };
}
