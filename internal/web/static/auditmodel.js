"use strict";

// The Audit page's pure model (spec §5.8, "Prove"): the query the page sends,
// how one audit row reads, the numbers beside the filters, the empty sentence and the footer texts. Descriptive only:
// every word shown is one the server returned. DOM wiring lives in auditpage.js.
//
// Classic script: accTone is a browser global from accessmodel.js; under node it
// is required.

const AUD_RANGES = { "24h": 86400, "7d": 604800, "30d": 2592000 };
const AUD_KINDS = {
  credential: "Credential", elevation: "Elevation", signin: "Sign-in",
  egress: "Egress", settings: "Settings", store: "Store",
};
const AUD_ELEV_BAD = new Set(["granted", "extended"]);
const AUD_OK = new Set(["allowed", "ok"]);
// A denied egress tunnel is the allowlist working, so it is not here: only an error is red.
const AUD_BAD = new Set(["dial_error", "failed"]);
// A write elevation is a live grant: one that opened or was extended. Only its row is tinted and its Kind red; a refused,
// dropped, expired or ended elevation opened nothing (UI plan 5, digest-design §B9).
const AUD_ELEV_LIVE = new Set(["granted", "extended"]);

// iconmap.js's lookup and maps: page globals in the browser, required under node (as accessmodel.js does for credentials.js).
const AUD_ICON_MAPS = typeof iconOf === "function" ? { iconOf, ICON_AUDIT_KIND, ICON_CRED_PROVIDER } : require("./iconmap.js");

// A refusal is containment working: neutral in colour, but the glyph says it was stopped (G2 21).
function audRefused(o) {
  return o === "denied" || o.startsWith("denied_") || o === "bad_auth" || o === "bad_method" || o === "private_addr" || o === "refused";
}

function audTone(outcome) {
  return (typeof accTone === "function" ? accTone : require("./accessmodel.js").accTone)(outcome);
}

// audFilters: the filters shared by the list and the export (no cursor).
function audFilters(state, nowS) {
  const s = state || {};
  const secs = AUD_RANGES[s.range] || AUD_RANGES["7d"];
  const p = [];
  if (s.filter) p.push("kind=" + encodeURIComponent(s.filter));
  if (s.session) p.push("session=" + encodeURIComponent(s.session));
  p.push("from=" + (nowS - secs), "to=" + nowS);
  return p;
}

// auditQuery: the /api/audit query string for the page state.
function auditQuery(state, nowS) {
  const p = audFilters(state, nowS);
  if (state && state.before) p.push("before=" + encodeURIComponent(state.before));
  return p.join("&");
}

// auditCsvHref: the export of the same filters. A page size and a cursor mean
// nothing to an export, so neither is sent.
function auditCsvHref(state, nowS) {
  return "/api/audit.csv?" + audFilters(state, nowS).join("&");
}

function audTime(ts) {
  if (!Number.isFinite(ts)) return "";
  const d = new Date(ts * 1000);
  const p = (n) => String(n).padStart(2, "0");
  return p(d.getMonth() + 1) + "-" + p(d.getDate()) + " " + p(d.getHours()) + ":" + p(d.getMinutes());
}

// AUD_STEP_ID: the session id an app step's egress rows and credential mints carry (internal/egress NewStepID: "step-" and 16
// hex). The page cannot name the project, app and step from it (the step may be gone), so it says what the id is.
const AUD_STEP_ID = /^step-([0-9a-f]{16})$/;
// An Open session's principal is step-<its id> too; its ids start with the reserved byte 0f (stepbox.OpenIDMark) that no
// step's ever does, so a row of an interactive session is not worded as an unattended step's.
const AUD_OPEN_MARK = "0f";

// auditSessionLabel: how a session id reads in the Session column and the session filter. A live session name first; then an
// app step's principal id as "app step · <first 8 hex>" (the 8 keep two steps apart); any other id as it is; none is a dash.
function auditSessionLabel(id, names) {
  const s = id ? String(id) : "";
  if (!s) return "\u2014";
  if (names && Object.prototype.hasOwnProperty.call(names, s) && names[s]) return names[s];
  const m = AUD_STEP_ID.exec(s);
  if (m && m[1].startsWith(AUD_OPEN_MARK)) return "Open session \u00b7 " + m[1].slice(2, 10);
  return m ? "app step \u00b7 " + m[1].slice(0, 8) : s;
}

// auditRowView: one table row. `names` maps a session id to its live name.
// tone is the colour role of the Outcome: an elevation that opened or was
// extended is red; a real error (the Access view's table plus the proxy's dial
// failure) is red; a denial or refusal is containment working and neutral, like
// anything else. elevated is the red row itself: an elevation that opened or was
// extended, and nothing else.
function auditRowView(ev, names) {
  const e = ev || {};
  const o = String(e.outcome || "");
  const isElevation = e.kind === "elevation";
  const elevated = isElevation && AUD_ELEV_LIVE.has(o);
  let tone;
  if (isElevation && AUD_ELEV_BAD.has(o)) tone = "bad";
  else if (AUD_OK.has(o)) tone = "ok";
  else if (AUD_BAD.has(o)) tone = "bad";
  else tone = audTone(o);
  let outcome = o.replace(/_/g, " ");
  if (e.actor) outcome += " · " + e.actor;
  if (Number.isFinite(e.count) && e.count > 1) outcome += " ×" + e.count;
  // The Outcome glyph pairs with the colour: a check where the tone is ok, an x where it is bad, a ban on a refusal. A granted
  // or extended elevation is red because it is a live write, not an error, so it gets none (G2 left-out l); every other
  // neutral outcome (created, unlocked, dropped, allowed_private ...) gets none too.
  let outcomeIcon = "";
  if (!elevated) {
    if (tone === "ok") outcomeIcon = "circle-check";
    else if (audRefused(o)) outcomeIcon = "ban";
    else if (tone === "bad") outcomeIcon = "circle-x";
  }
  const m = AUD_ICON_MAPS;
  const kindIcon = e.kind === "credential" ? m.iconOf(m.ICON_CRED_PROVIDER, e.provider, "key-round") : m.iconOf(m.ICON_AUDIT_KIND, e.kind);
  return {
    time: audTime(e.ts),
    session: auditSessionLabel(e.session, names),
    kind: AUD_KINDS[e.kind] || String(e.kind || ""),
    what: String(e.what || ""),
    reason: e.reason ? String(e.reason) : "",
    outcome, tone, elevated, kindIcon, outcomeIcon,
  };
}

// auditWhatRuns: the runs of an event's What cell (digest-design §B9). The server marks the identifiers (Event.parts, each
// { text, id }; id is absent when false); this only reads them. It never splits `what` and never guesses an identifier: no
// parts (an older server, or the server dropped them because it could not keep them faithful to `what`) or any part the
// page cannot read is one plain run equal to `what`. Joined, the texts of the parts are `what`, except a store unlock whose
// ttl the server spells in words ("for 7 days") while `what` keeps "ttl=168h0m0s".
function auditWhatRuns(ev) {
  const e = ev || {};
  const p = e.parts;
  if (Array.isArray(p) && p.length > 0 && p.every((x) => x !== null && typeof x === "object" && typeof x.text === "string")) {
    return p.map((x) => ({ text: x.text, id: x.id === true }));
  }
  return [{ text: String(e.what || ""), id: false }];
}

// The numbers beside the filters: what the five tiles gave that is not some filter's own count. [field, one, many]. A zero is not
// worth its words, except for what was refused: that one always says something.
const AUD_FACTS = [
  ["issued", "credential issued", "credentials issued"], ["elevations", "write elevation", "write elevations"],
  ["refused", "refused", "refused"], ["egress_allowed", "connection allowed", "connections allowed"],
];

// auditFacts: those numbers as words. No summary (not read yet, or a failed read) is nothing, never a zero that would pass
// for a measurement; a field the server did not send is a dash. bad marks the one red number: write elevations above zero. A
// refusal is containment working, so it is never bad, whatever its count (digest-design §B5). Refused counts requests and
// connections, and says in its own words how many of each (audRefusedText).
// audRefusedText: "18 refused (3 requests, 15 connections)"; with one kind only, that kind is named; none is "0 refused".
// Either number not sent makes the whole a dash.
function audRefusedText(requests, connections) {
  if (!Number.isFinite(requests) || !Number.isFinite(connections)) return "\u2014 refused";
  const n = (v, word) => v.toLocaleString("en-US") + " " + word + (v === 1 ? "" : "s");
  if (requests > 0 && connections > 0) {
    return (requests + connections).toLocaleString("en-US") + " refused (" + n(requests, "request") + ", " + n(connections, "connection") + ")";
  }
  if (requests > 0) return n(requests, "request") + " refused";
  if (connections > 0) return n(connections, "connection") + " refused";
  return "0 refused";
}

function auditFacts(summary) {
  if (!summary) return [];
  const known = (v) => Number.isFinite(v);
  const num = (v) => (known(v) ? v.toLocaleString("en-US") : "\u2014");
  const out = [];
  for (const [k, one, many] of AUD_FACTS) {
    if (k === "refused") {
      out.push({ text: audRefusedText(summary.refused, summary.egress_denied) });
      continue;
    }
    const v = summary[k];
    if (v === 0) continue;
    const fact = { text: num(v) + " " + (v === 1 ? one : many) };
    if (k === "elevations" && v > 0) fact.bad = true;
    out.push(fact);
  }
  return out;
}

// auditCounts: each filter's own count, by the filter's key ("" is All). Empty when the summary has none.
function auditCounts(summary) {
  const c = summary && summary.counts;
  const out = {};
  if (!c) return out;
  for (const [key, field] of [["", "all"], ["credentials", "credentials"], ["elevations", "elevations"], ["egress", "egress"], ["settings", "settings"]]) {
    if (Number.isFinite(c[field])) out[key] = c[field].toLocaleString("en-US");
  }
  return out;
}

const AUD_RANGE_WORDS = { "24h": "24 hours", "7d": "7 days", "30d": "30 days" };
const AUD_NEXT_RANGE = { "24h": "7d", "7d": "30d" };
const AUD_EMPTY_WHAT = {
  "": "Nothing recorded", credentials: "No credential events", elevations: "No elevation events",
  egress: "No egress events", settings: "No settings changes",
};

// auditEmpty: the one sentence of an empty range, and the next longer range with its button ("" at the longest).
function auditEmpty(state) {
  const s = state || {};
  const range = AUD_RANGE_WORDS[s.range] ? s.range : "7d";
  const next = AUD_NEXT_RANGE[range] || "";
  // Settings and store rows carry no session (internal/auditlog), so no range can show one.
  if (s.session && s.filter === "settings") return { text: "Settings changes are not recorded per session.", next: "", button: "" };
  return {
    text: (AUD_EMPTY_WHAT[s.filter || ""] || AUD_EMPTY_WHAT[""]) + (s.session ? " for this session" : "") + " in the last " + AUD_RANGE_WORDS[range] + ".",
    next,
    button: next ? "Show " + AUD_RANGE_WORDS[next] : "",
  };
}

function auditFootText(shown, total) {
  return "Showing " + Number(shown).toLocaleString("en-US") + " of " + Number(total).toLocaleString("en-US") + " · newest first";
}

function auditPolicyText(days) {
  return days > 0 ? "Egress kept " + days + " days · everything else kept forever" : "Everything kept forever";
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { auditQuery, auditCsvHref, auditRowView, auditFacts, auditCounts, auditEmpty, auditFootText, auditPolicyText, auditWhatRuns, auditSessionLabel };
}
