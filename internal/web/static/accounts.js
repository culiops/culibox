"use strict";
// Agent accounts: pure helpers (node-tested) + the Settings tab (DOM, below).
// Names are ACCT_/acct-prefixed: classic scripts share one global scope.

const ACCT_DEFAULT = "default";
const ACCT_STALE_SEC = 5 * 3600;

// The Log in button on an account row starts Claude Code on this machine, outside any box. The words are the Host
// card's: the consequence is said before anything starts, and Cancel starts nothing. Boxes cannot use this login.
const ACCT_LOGIN_LABEL = "Log in on this machine (not for boxes)";
const ACCT_LOGIN_TITLE = "Starts Claude Code on this machine, not contained, so you can run /login. Boxes cannot use this login.";
const ACCT_LOGIN_CONFIRM = {
  title: "Log in on this machine?",
  body: "This starts Claude Code on this machine, not in a box. It runs as you: your whole account, every file, key and network this machine has. It opens in an empty folder of its own, in Manual permission mode, so it asks before it acts. Run /login in it, then end the session. Boxes cannot use this login: for boxes, paste a setup-token.",
  confirmLabel: "Start on this machine",
};
const ACCT_LOGIN_TOAST = "Run /login in the new session, then end it.";

// The desktop page's token line (#384): pasting a setup-token for boxes is each claude account's first action, and a
// `default` row without one says boxes cannot use its login (it holds the one made on this machine) and offers to set one up.
const ACCT_PASTE_LABEL = "Paste a setup-token (for boxes)";
const ACCT_DEFAULT_LINE = "Boxes cannot use this login.";
const ACCT_DEFAULT_ACTION = "Set up a token for boxes";
// With a box token, the `default` row says which login each tier uses instead.
const ACCT_HOST_OWN = "Host: your Claude login";
const ACCT_HOST_TOKEN = "Host: box token";
const ACCT_HOST_SOME_TOKEN = "; box token in projects whose login was refused";
const ACCT_HOST_TOKEN_LOCKED = "Host: box token, once the store is unlocked";
const ACCT_OWN_LOGIN = "Use my login again";
const ACCT_MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
// What keeps a saved token from being used, after the words for the token itself.
const ACCT_TOKEN_TAIL = { token_locked: " · unlock the store to start sessions", token_unavailable: " · the macOS Keychain did not give the store key" };
// Library slice 2 Part B (Q7, Q8, N4): every account's tick, the default's included, and the line under it. The tick brings CLAUDE.md,
// settings, agents and commands; skills, MCP servers and plugins come from the Library.
const ACCT_INHERIT_LABEL = "Bring my own CLAUDE.md, settings, agents and commands into boxes";
const ACCT_INHERIT_HELP = "Skills, MCP servers and plugins now come from the Library. Add yours with Add from this machine.";

// Combine (claude-box and default become one account): the question on the claude-box row, the run's progress, and its
// result line on `default`. The question is the design's; the result line is the server's own and is shown as it comes.
const ACCT_OFFER_LINES = [
  "Is this you, the same Claude login as default?",
  "Combine them: one account, and /resume on Host finds all your chats.",
  "Boxes will also read your Claude notes about the project they work on.",
  "Claude on Host also reads the notes your boxes write.",
];
const ACCT_COMBINING = "Combining ...";
const ACCT_COMBINE_LOST = "Combining ... The progress could not be read; trying again.";
const ACCT_COMBINE_POLL_MS = 1500;
// The status GET's deadline: a request that never answers must count as a failed poll, or the loop stops for good.
const ACCT_COMBINE_READ_MS = 10000;
function acctBoxSavedNote(name) {
  return 'Token saved for "' + name + '". New session now picks this account for claude.';
}

// acctLimitsMap accepts /api/meta.rate_limits in either shape: the per-account
// map, or the pre-accounts flat object (one poll can straddle a deploy).
function acctLimitsMap(rl) {
  if (!rl) return {};
  if (rl.five_hour || rl.seven_day || rl.updated_at) return { default: rl };
  return rl;
}

// acctCanonical: the account a stored name means now. Combine makes claude-box another name for default (default's `aka`).
// A stored name (a session, a project, a remembered choice) is read through this and never rewritten. accounts absent: the
// page's own list.
function acctCanonical(name, accounts) {
  const list = accounts === undefined ? accountsCache : accounts;
  const d = (Array.isArray(list) ? list : []).find((x) => !!x && x.name === ACCT_DEFAULT);
  return d && Array.isArray(d.aka) && d.aka.includes(name) ? ACCT_DEFAULT : name;
}

// acctPickerValue: a stored account as the project's account selects hold it: "" is the default account.
function acctPickerValue(name) {
  const n = acctCanonical(name || "");
  return n === ACCT_DEFAULT ? "" : n;
}

function acctFor(session) {
  return acctCanonical((session && session.account) || ACCT_DEFAULT);
}

function acctLimitsAge(updatedAt, nowSec) {
  if (!updatedAt) return { text: "no data", stale: true };
  const age = Math.max(0, nowSec - updatedAt);
  const stale = age > ACCT_STALE_SEC;
  if (age < 60) return { text: "just now", stale };
  if (age < 3600) return { text: Math.floor(age / 60) + "m ago", stale };
  return { text: Math.floor(age / 3600) + "h ago", stale };
}

function acctBadge(session) {
  const a = acctFor(session);
  if (a === ACCT_DEFAULT) return null;
  return { text: a, title: "Agent account: " + a };
}

// acctOptionLabel: the spawn select's text for one account. A reading older than
// ACCT_STALE_SEC (or with no timestamp) carries its age, so a stale reading is
// never mistaken for a current one. The age belongs to each window's own reading
// (acctBestLimits can mix a fresh five-hour number with a two-day-old weekly
// one): one trailing note when every live window is equally old, else per window.
function acctOptionLabel(name, limits, nowSec) {
  limits = acctBestLimits(limits, nowSec);
  const wins = [];
  if (limits && limits.five_hour) wins.push(["5h", limits.five_hour]);
  if (limits && limits.seven_day) wins.push(["wk", limits.seven_day]);
  if (!wins.length) return name + " · no quota data";
  // A window past its reset shows no number, so it carries no age either.
  const notes = wins.map(([, w]) => (acctWinReset(w, nowSec) ? "" : acctAgeNote(acctWinAge(w, limits, nowSec))));
  const live = notes.filter((_, i) => !acctWinReset(wins[i][1], nowSec));
  if (live.length && live.every((n) => n && n === live[0])) {
    return name + " · " + wins.map(([l, w]) => acctWinText(l, w, nowSec)).join(" · ") + " (" + live[0] + ")";
  }
  return name + " · " + wins.map(([l, w], i) => acctWinText(l, w, nowSec) + (notes[i] ? " (" + notes[i] + ")" : "")).join(" · ");
}

// acctWinAge: the age of one window's reading. acctBestLimits stamps each window
// with its own updated_at; a window without one (a legacy snapshot) takes the
// snapshot's.
function acctWinAge(win, limits, nowSec) {
  const at = win && win.updated_at !== undefined ? win.updated_at : limits && limits.updated_at;
  return acctLimitsAge(at, nowSec);
}

// acctWinReset: the window's reset time has passed (see meterModel).
function acctWinReset(win, nowSec) {
  return win.resets_at > 0 && win.resets_at <= nowSec;
}

// acctAgeNote: the visible age text for a stale reading ("7h old", "no data"),
// "" for a fresh one. A tooltip alone is not enough: the number must not be
// mistaken for a current one.
function acctAgeNote(age) {
  return age && age.stale ? age.text.replace(" ago", " old") : "";
}

// acctWinText: one window's text in the spawn select. A window past its reset
// time has rolled over, so its old percentage is not shown (see meterModel).
function acctWinText(label, win, nowSec) {
  if (acctWinReset(win, nowSec)) return label + " reset";
  return label + " " + Math.round(win.used_percentage) + "%";
}

// acctBestLimits: the one reading of an account's quota that every meter shows
// (header, mobile/side band, rail bars, spawn picker, Settings). Models that
// report the same resets_at share one quota in every file measured (#486), but
// two models have also reported different resets_at (#78), and the snapshot's top
// level is only whichever session wrote last, so two sessions on one token made
// the meters flip. Each window therefore shows the HIGHEST used_percentage among
// the current readings (acctCurrentReadings: one per resets_at) of the top level
// and every limits.by_model bucket whose window has not reset yet, with that
// reading's own resets_at: it is the most constraining limit. updated_at is the
// oldest reading shown. A window no reading of which is live is returned as the
// top level has it (or the freshest bucket's), so meterModel renders it as reset.
//
// The readings the daemon remembered (limits.seen, one per bucket and resets_at)
// join the candidates: a host file written by sessions on different models only
// ever holds the last writer's numbers, and by_model is absent from it.
function acctBestLimits(limits, nowSec) {
  if (!limits) return limits;
  const byModel = limits.by_model && typeof limits.by_model === "object" ? limits.by_model : null;
  const seen = limits.seen && typeof limits.seen === "object" ? limits.seen : null;
  if (!byModel && !seen) return limits;
  const pick = (key) => {
    const cands = [];
    const add = (w, at, bucket) => {
      if (w && typeof w.used_percentage === "number") cands.push({ w, at: Number(at) || 0, bucket: typeof bucket === "string" ? bucket : "" });
    };
    add(limits[key], limits.updated_at, limits.model_family);
    for (const [name, b] of Object.entries(byModel || {})) if (b && typeof b === "object") add(b[key], b.updated_at, name);
    for (const r of Array.isArray(seen && seen[key]) ? seen[key] : []) if (r && typeof r === "object") add(r, r.updated_at, r.bucket);
    const live = acctCurrentReadings(cands.filter((c) => !(c.w.resets_at > 0 && c.w.resets_at <= nowSec)), key);
    if (live.length) return live.reduce((m, c) => (c.w.used_percentage > m.w.used_percentage || (c.w.used_percentage === m.w.used_percentage && c.at > m.at) ? c : m));
    if (limits[key]) return cands.find((c) => c.w === limits[key]) || null;
    return cands.length ? cands.reduce((m, c) => (c.at > m.at ? c : m)) : null;
  };
  const out = {};
  const ats = [];
  for (const key of ["five_hour", "seven_day"]) {
    const c = pick(key);
    if (!c) continue;
    out[key] = Object.assign({}, c.w, { updated_at: c.at }); // each window keeps its own age
    ats.push(c.at);
  }
  out.updated_at = ats.length ? Math.min(...ats) : limits.updated_at; // the oldest shown
  return out;
}

// acctCurrentReadings: of the live readings ({w, at, bucket}) of one window (key
// "five_hour" or "seven_day"), those a usage reset has not outdated (#417). The
// daemon's remember and predates (ratelimits.go) apply the same rules to
// limits.seen, except the last one, and list the known limits. A bucket is a
// model family: a by_model name, or the top level's model_family ("" when the
// writer named none). Usage does not only rise within a window: a reset either
// zeroes the counters and keeps resets_at, or starts a new window with a later
// resets_at. So a reading taken before a newer reading's window began (its resets_at minus the window
// length) is dropped, judged against the newest of each bucket and resets_at.
// Last, of the readings with one resets_at only the newest counts (the higher of
// two equally new ones), whichever model wrote it: they are one quota, and a
// model not used since a reset kept its old number for days (#486). Readings with
// different resets_at are different quotas (#78). This step is the last one
// because the slack below needs every bucket's own newest reading.
// resets_at is a whole hour and may be rounded down, so within one bucket
// the start is an hour later: for a named bucket on both windows, for unnamed
// readings on the weekly window only (founder 2026-12-09). Across buckets, and
// for unnamed five-hour readings, it is exact, or another bucket's reading from
// the first hour of a window would flip in and out with each write.
function acctCurrentReadings(cands, key) {
  const spanSec = key === "five_hour" ? 5 * 3600 : 7 * 86400;
  const newestPer = (list, keyOf) => {
    const m = new Map();
    for (const c of list) {
      const cur = m.get(keyOf(c));
      if (!cur || c.at > cur.at || (c.at === cur.at && c.w.used_percentage > cur.w.used_percentage)) m.set(keyOf(c), c);
    }
    return [...m.values()];
  };
  const kept = newestPer(cands, (c) => c.bucket + "\u0000" + c.w.resets_at);
  const slack = (a, b) => (a.bucket === b.bucket && (a.bucket !== "" || key === "seven_day") ? 3600 : 0);
  const current = kept.filter((a) => !kept.some((b) => b.at > a.at && a.at < b.w.resets_at - spanSec + slack(a, b)));
  return newestPer(current, (c) => c.w.resets_at);
}

// acctChoices: the names an account <select> offers, default first. `keep` is
// the value the select must be able to show; it is added when the list lacks
// it, so an empty or failed /api/accounts fetch can never quietly turn a
// pinned profile back into a default-account one on its next Save.
function acctChoices(list, keep) {
  const out = [ACCT_DEFAULT];
  for (const a of list || []) if (a && !a.default && a.name && !out.includes(a.name)) out.push(a.name);
  const kept = keep ? acctCanonical(keep, list) : "";
  if (kept && !out.includes(kept)) out.push(kept);
  return out;
}

// acctPutBody: PUT /api/accounts/{name} replaces token_secret AND
// inherit_personal wholesale, so every update sends both, the untouched one
// copied from the row as last listed. The default account takes its tick and
// nothing else (PUT /api/accounts/default refuses any other member, token_secret
// included), so its body is {inherit_personal} alone.
function acctPutBody(a, patch) {
  const body = Object.assign({ token_secret: (a && a.token_secret) || "", inherit_personal: !!(a && a.inherit_personal) }, patch || {});
  return a && a.name === ACCT_DEFAULT ? { inherit_personal: body.inherit_personal === true } : body;
}

// acctSpawnPick: the spawn select's starting value. A Duplicate's prefill
// (string, "" = the default account) wins over the profile's own account;
// either way the default is the explicit "default" (ruling C2), so a pick of
// it overrides a profile pinned elsewhere.
function acctSpawnPick(prefillAccount, profileAccount) {
  return acctCanonical((prefillAccount !== undefined ? prefillAccount : profileAccount) || ACCT_DEFAULT);
}

// acctLoginProfile: the profile "Log in" spawns under the account — the bare
// claude profile, else any claude profile not pinned to an account. The spawn
// is sent with login:true, so the server drops the profile's own auth secrets
// rather than refusing them; any other refusal is shown by the caller. Log in
// spawns on the host, so a profile the server would refuse there (host_block
// set, e.g. locked to the box) is skipped, and so is one whose Host run drops
// bindings (host_guardrail) or box settings (host_drops): that spawn needs the confirm this click does not ask.
function acctLoginProfile(profiles) {
  const ps = profiles || [];
  const some = (a) => Array.isArray(a) && a.length > 0;
  const hostOK = (x) => !x.host_block && !some(x.host_drops) && !some(x.host_guardrail);
  return ps.find((x) => x.claude && x.name === "claude" && hostOK(x))
    || ps.find((x) => x.claude && !x.account && hostOK(x)) || null;
}

function acctLoginText(state) {
  if (!state) return "login unknown";
  return {
    token: "token", token_locked: "token (store locked)", token_unavailable: "token (Keychain unavailable)",
    token_missing: "token not found",
    logged_in: "logged in on this machine (Host only)", unknown: "login unknown",
  }[state] || state;
}

// acctTokenId mirrors account.TokenID (Go): the store id an account's pasted
// token lives under. The server reads only this id straight from the store, so
// the client never chooses another one.
function acctTokenId(name) {
  return "ACCT_" + String(name || "").replace(/-/g, "_").toUpperCase() + "_TOKEN";
}

// acctTokenOwned: the account's token is the one this tab stored (its own id),
// so Remove may delete the value too. A token_secret set by hand names a value
// something else may read; Remove only unlinks it.
function acctTokenOwned(a) {
  return !!(a && a.name && a.token_secret && a.token_secret === acctTokenId(a.name));
}

// acctSavedDay: the day the token was saved (YYYY-MM-DD), as the server stamped it ("" for none or the zero time).
function acctSavedDay(iso) {
  const m = /^(\d{4}-\d{2}-\d{2})/.exec(typeof iso === "string" ? iso : "");
  return m && m[1] !== "0001-01-01" ? m[1] : "";
}

// acctTokenStateText: the token line's sentence for a linked token. savedAt: the account's token_saved_at, when the server
// has one (a token from a secret_sources env or file source has none).
function acctTokenStateText(state, id, savedAt) {
  const day = acctSavedDay(savedAt);
  const saved = "Token saved" + (day ? " " + day : "");
  if (state === "token") return saved;
  if (ACCT_TOKEN_TAIL[state]) return saved + ACCT_TOKEN_TAIL[state];
  return "Token not found" + (id ? " (" + id + ")" : "");
}

// acctHostLoginGone: what became of this machine's own login, "" while Host sessions of default sign in with it. "ended": it has no
// time left. "aside": Claude refused it and the person chose the token instead (claudelogin.js), until a new login. "elsewhere": either
// of them, and the person's Claude settings keep the token from Host (another key, another address).
function acctHostLoginGone(a) {
  if (!a) return "";
  return a.host_login === "ended" ? "has ended" : a.host_login === "aside" ? "was refused" : "";
}

// acctDefaultHostText: which login a Host session of default gets. A token that is missing or unreadable stands in for
// nothing (a locked one does once the store is unlocked). A project can have another Claude program or folder, with a login of its own.
function acctDefaultHostText(a) {
  const gone = acctHostLoginGone(a);
  const token = a.login_state === "token_locked" ? ACCT_HOST_TOKEN_LOCKED : a.login_state === "token" ? ACCT_HOST_TOKEN : "";
  if (!token) return ACCT_HOST_OWN;
  if (gone) return token + " (your login " + gone + ")";
  return ACCT_HOST_OWN + (a.host_login_set_aside && a.host_login !== "elsewhere" ? ACCT_HOST_SOME_TOKEN : "");
}

// acctHostPartDraw: the words that say which login Host uses, and after them the way back while a refused login is set aside.
// slot holds `said`, the words' element.
function acctHostPartDraw(slot, said, a) {
  said.textContent = acctDefaultHostText(a);
  const has = slot.querySelector(".acct-own");
  const want = said.textContent !== ACCT_HOST_OWN && a.host_login !== "ended"; // ended: it works in no project
  if (has && !want) has.remove();
  if (!want || has) return;
  const b = acctBtn(ACCT_OWN_LOGIN, "btn acct-own", () => acctUseOwnLogin(b));
  b.title = "New Host sessions sign in with your Claude login (~/.claude)";
  said.after(b);
}

// acctUseOwnLogin takes a refused login back. A new login does it by itself; this is for one that works again without one.
async function acctUseOwnLogin(b) {
  setAcctErr("");
  setAcctNote("");
  b.disabled = true;
  try {
    await api("/api/accounts/default/use-own-login", { method: "POST" });
  } catch (e) {
    b.disabled = false;
    setAcctErr("Could not change the login: " + e.message);
    return;
  }
  await loadAccounts();
  setAcctNote("New Host sessions sign in with your Claude login again.");
}

// acctSavedShort: ", saved 3 Dec", or "" with no stamp.
function acctSavedShort(iso) {
  const day = acctSavedDay(iso);
  return day ? ", saved " + Number(day.slice(8)) + " " + ACCT_MONTHS[Number(day.slice(5, 7)) - 1] : "";
}

// acctDefaultBoxesText: what boxes sign in with, the day short ("3 Dec").
function acctDefaultBoxesText(a) {
  const st = a.login_state;
  if (st !== "token" && !ACCT_TOKEN_TAIL[st]) return "Boxes: token not found" + (a.token_secret ? " (" + a.token_secret + ")" : "");
  return "Boxes: token" + acctSavedShort(a.token_saved_at) + (ACCT_TOKEN_TAIL[st] || "");
}

// acctRowTokenText: a named account's token line. Under the Combine question it reads as the design draws that row.
function acctRowTokenText(a) {
  const st = a.login_state;
  if (a.combine === "offer" && (st === "token" || ACCT_TOKEN_TAIL[st])) return "token for boxes" + acctSavedShort(a.token_saved_at) + (ACCT_TOKEN_TAIL[st] || "");
  return acctTokenStateText(st, a.token_secret, a.token_saved_at);
}

// acctCanToken: the account's provider signs in with a pasted token and an
// interactive login (claude). Any other stored provider is listed and deletable only.
function acctCanToken(a) {
  return !!a && a.provider === "claude";
}

// acctTokenMode: what the token line of an account row shows. "set": a token
// is linked (Replace / Remove). "paste": the paste field. "store": the store
// must be created first. A locked store still takes a new value.
function acctTokenMode(a, store) {
  if (a && a.token_secret) return "set";
  return store && store.initialized ? "paste" : "store";
}

// ---- DOM (browser only) -----------------------------------------------------
// Declarations stay top-level so the other page scripts can see them (a
// function declared inside a block is block-scoped in strict mode); only the
// boot wiring at the foot is guarded, so node can still require this file.

let accountsCache = [];   // GET /api/accounts, as last fetched
let lastRateLimits = null; // /api/meta.rate_limits (per-account map), as last polled
let acctHeaderShown = null; // the account the header meters were last drawn for

// fetchAccounts refreshes accountsCache. A failed fetch keeps the previous
// list rather than wiping it (a transient error must not hide every account
// from the spawn form) and reports false. An answer that comes after a later
// request's is dropped.
let acctFetchSeq = 0;  // the last request sent
let acctFetchSeen = 0; // the request accountsCache is from
async function fetchAccounts() {
  const seq = ++acctFetchSeq;
  try {
    const list = (await api("/api/accounts")) || [];
    if (seq > acctFetchSeen) {
      acctFetchSeen = seq;
      accountsCache = list;
    }
    return true;
  } catch (_) {
    return false;
  }
}

function setAcctErr(msg) {
  const el = document.getElementById("acct-err");
  if (el) el.textContent = msg || "";
}

// setAcctNote is the success line. Not a toast: one would paint beneath the
// Settings dialog's backdrop and never be seen.
function setAcctNote(msg) {
  const el = document.getElementById("acct-note");
  if (!el) return;
  el.textContent = msg || "";
  el.hidden = !msg;
}

// acctBadgeEl is the one account badge: sidebar row, mobile sheet header and
// terminal tab all draw it. Null for the default account (no badge at all).
// The full name is in the title; a long one is ellipsized (.bdg.acct).
function acctBadgeEl(s) {
  const ab = acctBadge(s);
  if (!ab) return null;
  const b = document.createElement("span");
  b.className = "bdg acct";
  b.textContent = ab.text;
  b.title = ab.title;
  return b;
}

// awsBadgeEl is the AWS binding chip, drawn beside acctBadgeEl on every surface
// that names a session (sidebar row, mobile sheet headers, terminal tab). It
// lives here only because this is the file that already builds the other badge;
// the verdict (text, prod, title) is sessionrow.js's awsBadge. The label is
// operator-typed, so it goes in through textContent.
function awsBadgeEl(s) {
  const ab = awsBadge(s);
  if (!ab) return null;
  const b = document.createElement("span");
  // write is a separate axis from prod: an open write window is amber, and a
  // production binding that is writing is red with the amber ring. rolew (dashed
  // amber) is the base role being able to write with no window open.
  b.className = "bdg aws" + (ab.prod ? " prod" : "") + (ab.write ? " write" : "") + (ab.roleWrite ? " rolew" : "") + (hasConns(s) ? " conns" : "");
  b.title = ab.title;
  const parts = badgeParts(ab);
  const lab = document.createElement("span");
  lab.className = "awslab";
  lab.textContent = parts.label;
  b.appendChild(lab);
  // The write state is its own element so a long label ellipsizes first and the
  // word "write" is never the part that is cut.
  if (parts.write) {
    const w = document.createElement("span");
    w.className = "awsw";
    w.textContent = " · write";
    b.appendChild(w);
  } else if (parts.roleWrite) {
    const w = document.createElement("span");
    w.className = "awsw";
    w.textContent = ROLE_WRITE_SUFFIX;
    b.appendChild(w);
  }
  return b;
}

let acctCombine = null;       // GET /api/accounts/combine, as last read
let acctCombineRan = false;   // this page started the run: its result line shows even with nothing left
let acctCombineLost = false;  // the last poll failed
let acctCombineTimer = null;
let acctCombineGen = 0;       // bumped by acctLeave: an answer from an earlier poll does nothing
let acctCombineEl = null;     // the progress line on screen
let acctRowWanted = "";       // acctOpenRow: the row to scroll to once it is drawn

function acctCombining() {
  return !!acctCombine && acctCombine.state === "running";
}

function acctReadCombine() {
  return api("/api/accounts/combine", { timeoutMs: ACCT_COMBINE_READ_MS });
}

// acctShowing: the Agent accounts tab is on screen.
function acctShowing() {
  const dlg = document.getElementById("settings-modal");
  const panel = document.getElementById("accounts");
  return !!dlg && dlg.open === true && !!panel && !panel.hidden;
}

// acctStoreUnlocked: the store was unlocked in the sidebar, next to this page. The rows say what the lock did, so they
// are read again, all but one whose token field is open.
async function acctStoreUnlocked() {
  if (!acctShowing()) return;
  const open = (li) => Array.from(li.querySelectorAll("input")).some((i) => i.type === "password");
  await loadAccounts(Array.from(document.getElementById("acct-list").children).filter((li) => !open(li)).map((li) => li.dataset.acct));
}

// acctCombinePoll: one loop, and only while the tab is on screen.
function acctCombinePoll() {
  if (acctCombineTimer !== null || !acctShowing()) return;
  acctCombineTimer = setTimeout(acctCombineTick, ACCT_COMBINE_POLL_MS);
}

// acctCombineTick: one poll. A failed one says so and tries again: it is no end. When the run has ended the accounts and
// the profile list are read again. The handle stays set while the request is out, so no second loop starts.
async function acctCombineTick() {
  if (!acctShowing()) { acctCombineTimer = null; return; }
  const gen = acctCombineGen;
  let st = null;
  try { st = await acctReadCombine(); } catch (_) { /* said below */ }
  if (gen !== acctCombineGen) return;
  acctCombineTimer = null;
  acctCombineLost = !st;
  if (st) acctCombine = st;
  if (acctCombining()) {
    if (acctCombineEl) acctCombineEl.textContent = acctCombineLost ? ACCT_COMBINE_LOST : ACCT_COMBINING;
    acctCombinePoll();
    return;
  }
  await loadAccounts(ACCT_COMBINE_ROWS);
  if (typeof refreshProfilesQuiet === "function") await refreshProfilesQuiet();
}

// acctLeave: the tab is left or Settings closed. No timer stays behind. A finished run's line is said once: after this it
// shows only while something is left.
function acctLeave() {
  if (acctCombineTimer !== null) clearTimeout(acctCombineTimer);
  acctCombineTimer = null;
  acctCombineGen++;
  acctCombineLost = false;
  if (!acctCombining()) acctCombineRan = false;
  if (!acctSpawnShowing()) acctLoginStop();
}

// The sign-in check of `default` can take longer than the list waits: the server then sends its last answer with
// host_login_checking. While the page that shows it is open the list is read again, at most ACCT_LOGIN_ASKS times (a check
// ends within 10 s).
const ACCT_LOGIN_ASK_MS = 1500;
const ACCT_LOGIN_ASKS = 8;
let acctLoginTimer = null; // set from the first wait to the last answer, so one loop runs
let acctLoginLeft = 0;     // how many more times to ask
let acctLoginGen = 0;      // bumped by acctLoginStop: an answer on its way does nothing

// acctSpawnShowing: New session is open; its account hint reads the same answer.
function acctSpawnShowing() {
  const dlg = document.getElementById("spawn-modal");
  return !!dlg && dlg.open === true;
}

function acctLoginStop() {
  if (acctLoginTimer !== null) clearTimeout(acctLoginTimer);
  acctLoginTimer = null;
  acctLoginGen++;
}

// acctLoginWatch: the accounts were just read for a page that shows them. A check that runs is asked about again.
function acctLoginWatch() {
  acctLoginLeft = ACCT_LOGIN_ASKS;
  if (acctLoginTimer === null) acctLoginNext();
}

function acctLoginNext() {
  const d = accountsCache.find((a) => a.default);
  const more = !!d && d.host_login_checking === true && acctLoginLeft > 0 && (acctShowing() || acctSpawnShowing());
  acctLoginTimer = more ? setTimeout(acctLoginTick, ACCT_LOGIN_ASK_MS) : null;
}

async function acctLoginTick() {
  if (!acctShowing() && !acctSpawnShowing()) { acctLoginTimer = null; return; }
  acctLoginLeft--;
  const gen = acctLoginGen;
  await fetchAccounts();
  if (gen !== acctLoginGen) return;
  acctLoginDraw();
  acctLoginNext();
}

// acctLoginDraw: only the words that say which login Host uses, so a token half pasted in the row, and the focus, stay.
function acctLoginDraw() {
  const d = accountsCache.find((a) => a.default);
  const row = acctRowEl(ACCT_DEFAULT);
  const said = row && Array.from(row.querySelectorAll(".acct-token-state")).find((e) => e.dataset.part === "host");
  if (d && said) acctHostPartDraw(row, said, d);
  if (acctSpawnShowing() && typeof paintSpawnAcctHint === "function") paintSpawnAcctHint();
}

// acctCombineResult: the server's line for the `default` row, while chats wait, or something was left, or this page ran it.
// A tick that Combine turned off counts as left while it is off: nothing else says why.
function acctCombineResult() {
  const c = acctCombine;
  if (!c || !c.line) return "";
  const r = c.result || {};
  const d = accountsCache.find((a) => a.default);
  const left = !!((r.taken && r.taken.length) || (r.kept_aside && r.kept_aside.length) || (r.inherit_off && d && !d.inherit_personal));
  return c.state === "waiting" || (c.state === "done" && (acctCombineRan || left)) ? c.line : "";
}

// acctCombineStart: the click is the answer (the question is on the row). Buttons are off from the click on. A request
// that fails may still have started a run (a lost answer, another tab), so what the server says next decides.
async function acctCombineStart() {
  setAcctErr("");
  setAcctNote("");
  const before = acctCombine;
  acctCombine = { state: "running" };
  acctCombineLost = false;
  acctDrawRows(["claude-box"]);
  if (acctCombineEl) acctFocus(acctCombineEl);
  try {
    await api("/api/accounts/claude-box/combine", { method: "POST" });
  } catch (e) {
    acctCombine = before;
    acctDrawRows(["claude-box"]);
    acctCombineRan = true;
    await loadAccounts(ACCT_COMBINE_ROWS);
    if (!acctCombine || acctCombine.state === "none") {
      acctCombineRan = false;
      setAcctErr("Combine failed: " + e.message);
    } else if (!acctCombining() && typeof refreshProfilesQuiet === "function") await refreshProfilesQuiet();
    return;
  }
  acctCombineRan = true;
  acctCombinePoll();
}

// acctCombineKeepSeparate: btn is off while the request is out. The focus ends on the row the answer was about.
async function acctCombineKeepSeparate(btn) {
  setAcctErr("");
  setAcctNote("");
  btn.disabled = true;
  let failed = "";
  try {
    await api("/api/accounts/claude-box/keep-separate", { method: "POST" });
  } catch (e) {
    failed = "Keep separate failed: " + e.message;
  }
  await loadAccounts(["claude-box"]);
  btn.disabled = false; // the row could not be read again: the answer can be given once more
  const row = acctRowEl("claude-box");
  if (row) acctFocus(row);
  if (failed) setAcctErr(failed);
}

// acctOfferParts: the question on the claude-box row, one paragraph with a line break between its sentences, then its two
// answers on a line of their own. keep: what Keep separate does.
function acctOfferParts(keep) {
  const answers = document.createElement("div");
  answers.className = "acct-token";
  const no = acctBtn("Keep separate", "btn", () => keep(no));
  answers.append(acctBtn("Combine", "btn", acctCombineStart), no);
  const question = acctLine("");
  ACCT_OFFER_LINES.forEach((words, i) => {
    if (i) question.append(document.createElement("br"));
    question.append(document.createTextNode(words));
  });
  return [question, answers];
}

// acctCombineAgain: the row's button after Keep separate. One tap does not combine: it opens the same question under the
// row, so what changes is read before the click that runs it. Focus goes to the question, not to a button.
// The answer is "separate" already, so Keep separate there only closes it.
function acctCombineAgain(li) {
  let open = null;
  const opener = acctBtn("Combine with default", "btn", () => {
    if (!open) {
      open = acctOfferParts(() => {
        for (const el of open) el.remove();
        open = null;
        opener.focus();
      });
      open[0].setAttribute("tabindex", "-1");
      li.append(...open);
    }
    open[0].focus();
  });
  return opener;
}

function acctLine(words) {
  const p = document.createElement("p");
  p.className = "hint";
  p.textContent = words;
  return p;
}

// acctOpenRow: Settings, Agent accounts, scrolled to one account's row once the list is drawn.
function acctOpenRow(name) {
  acctRowWanted = name;
  openSettings("accounts");
}

// The rows a run changes: the old name's goes, default's takes its result.
const ACCT_COMBINE_ROWS = ["claude-box", ACCT_DEFAULT];

// acctFocus: the keyboard goes to a line or a row that is not a control, not to the page.
function acctFocus(el) {
  el.setAttribute("tabindex", "-1");
  el.focus();
}

// acctRowEl: the drawn row of one account, or null.
function acctRowEl(name) {
  const list = document.getElementById("acct-list");
  return (list && Array.from(list.children).find((li) => li.dataset.acct === name)) || null;
}

// loadAccounts: read and draw. rows: draw again only these accounts' rows, so a token half pasted in another row, and
// the focus there, stay.
async function loadAccounts(rows) {
  const list = document.getElementById("acct-list");
  if (!list) return;
  setAcctErr("");
  // The token line depends on whether the store exists: read it fresh, in
  // parallel with the list.
  const [, ok] = await Promise.all([typeof refreshStore === "function" ? refreshStore() : null, fetchAccounts()]);
  if (!ok) {
    setAcctErr("Could not load agent accounts.");
    // The old list stays. A run seen going is polled on; one seen ended gives its row's buttons back.
    if (acctCombining()) {
      acctCombineLost = true;
      acctCombinePoll();
    }
    if (acctCombineEl) acctDrawRows(ACCT_COMBINE_ROWS);
    return;
  }
  // The run is asked about only when there is something to combine or something combined.
  if (acctCombining() || accountsCache.some((a) => a.combine || (a.aka && a.aka.length))) {
    const was = acctCombining();
    try {
      acctCombine = await acctReadCombine();
      acctCombineLost = false;
    } catch (_) {
      // A run last seen going, or a combined install never read, may be mid-run: say so and poll. Else what was last
      // read stands.
      if (acctCombining() || (!acctCombine && accountsCache.some((a) => a.aka && a.aka.length))) {
        acctCombine = { state: "running" };
        acctCombineLost = true;
      }
    }
    // It ended while the tab was away: the profile list is as old as the run.
    if (was && !acctCombining() && typeof refreshProfilesQuiet === "function") await refreshProfilesQuiet();
  }
  if (rows) acctDrawRows(rows);
  else acctDraw();
  if (acctCombining()) acctCombinePoll();
  acctLoginWatch();
}

// acctRowNow: an account's row with the quota as last polled.
function acctRowNow(a) {
  const now = Math.floor(Date.now() / 1000);
  return acctRow(a, acctBestLimits(acctLimitsMap(lastRateLimits)[a.name], now), now);
}

// acctDraw: the list from what was last read.
function acctDraw() {
  const list = document.getElementById("acct-list");
  if (!list) return;
  acctCombineEl = null;
  list.replaceChildren();
  for (const a of accountsCache) {
    const li = acctRowNow(a);
    list.appendChild(li);
    if (a.name !== acctRowWanted) continue;
    acctRowWanted = "";
    if (typeof shScroll === "function") shScroll(li, "center");
  }
}

// acctDrawRows: draws these accounts' rows again, or drops one whose account is gone. A focus that was in such a row goes
// to its new row, else to default's.
function acctDrawRows(names) {
  const list = document.getElementById("acct-list");
  if (!list) return;
  acctCombineEl = null;
  let held = "";
  for (const li of Array.from(list.children)) {
    const name = li.dataset.acct;
    if (!names.includes(name)) continue;
    if (li.contains(document.activeElement)) held = name;
    const a = accountsCache.find((x) => x.name === name);
    if (a) li.after(acctRowNow(a));
    li.remove();
  }
  const to = held && (acctRowEl(held) || acctRowEl(ACCT_DEFAULT));
  if (to) acctFocus(to);
}

function acctRow(a, limits, now) {
  const li = document.createElement("li");
  li.className = "acct-row";
  li.dataset.acct = a.name;
  const head = document.createElement("div");
  head.className = "acct-head";
  const nm = document.createElement("b");
  nm.textContent = a.name;
  const meta = document.createElement("span");
  meta.className = "acct-meta";
  // default with a box token: the line below says which login is used, so a bare "token" here would mislead.
  const rest = (a.default && a.token_secret ? "" : acctLoginText(a.login_state) + " · ") + a.config_dir;
  // An account from an older server may carry no provider (or an empty / whitespace-only one): then there is no word, no mark and no leading separator.
  if (a.provider == null || String(a.provider).trim() === "") meta.textContent = rest;
  else {
    // The provider's mark (#168 G2 13) keys on the declared provider, at chip size 12 (the frame's); one with no mark
    // keeps the plain word. The glyph is the desktop page's (app.css hides it on the phone), the words are the same on both.
    const mark = iconOf(ICON_AGENT_PROVIDER, a.provider);
    if (mark) {
      const pv = document.createElement("span");
      pv.className = "acct-prov";
      pv.append(uiIcon(mark, { size: 12 }), document.createTextNode(a.provider));
      meta.append(pv, document.createTextNode(" · " + rest));
    } else meta.textContent = a.provider + " · " + rest;
  }
  head.append(nm, meta);
  li.appendChild(head);

  const meters = document.createElement("div");
  meters.className = "acct-meters";
  const n = renderRateLimitsInto(meters, limits || null);
  const age = acctLimitsAge(limits && limits.updated_at, now);
  const ag = document.createElement("span");
  ag.className = "acct-age";
  ag.textContent = n ? "updated " + age.text : "no quota data yet: it appears after a session runs under this account";
  meters.appendChild(ag);
  li.appendChild(meters);

  const page = acctPageMode();
  if (a.default && a.token_secret) {
    li.appendChild(acctDeskSlot((slot) => acctDefaultTokenFill(a, slot)));
  } else if (a.default) {
    const line = document.createElement("p");
    line.className = "hint";
    line.textContent = ACCT_DEFAULT_LINE;
    li.appendChild(line);
    // The phone gets the line only (#340 freeze): the paste form is the desktop page's.
    if (page) li.appendChild(acctDeskSlot(acctDefaultSlotFill));
  }
  // On the desktop page the token line comes first: pasting a token for boxes is the account's main action. The phone keeps
  // today's line (acctTokenBox) after the actions.
  if (!a.default && page && acctCanToken(a)) li.appendChild(acctDeskSlot((slot) => acctDeskTokenFill(a, slot)));
  // The Combine question follows the token line it is about.
  const offer = a.combine === "offer" ? acctOfferParts(acctCombineKeepSeparate) : [];
  if (page) li.append(...offer);
  const result = a.default ? acctCombineResult() : "";
  if (result) {
    const line = acctLine(result);
    line.setAttribute("role", "status");
    li.appendChild(line);
  }

  const row = document.createElement("div");
  row.className = "acct-actions";
  row.appendChild(acctTick(a));
  // The default account's row has the tick alone (N4): it has no Log in and cannot be deleted.
  if (a.default) li.appendChild(row);
  else {
    // Only a claude account signs in, so any other stored provider gets no
    // Log in button.
    if (acctCanToken(a)) {
      const login = document.createElement("button");
      login.type = "button";
      login.className = "btn";
      login.textContent = ACCT_LOGIN_LABEL;
      login.title = ACCT_LOGIN_TITLE;
      login.onclick = () => acctLogin(a.name);
      row.appendChild(login);
    }
    if (a.combine === "separate") row.appendChild(acctCombineAgain(li));
    const del = document.createElement("button");
    del.type = "button";
    del.className = "btn dgr";
    del.textContent = "Delete…";
    del.setAttribute("aria-label", "Delete agent account " + a.name);
    del.onclick = () => acctDelete(a.name);
    row.appendChild(del);
    li.appendChild(row);
    if (!page && acctCanToken(a)) li.appendChild(acctTokenBox(a, false));
    if (!page) li.append(...offer);
  }
  // A run shows on the row it is about: claude-box while it is listed, default once it carries the old name.
  if (acctCombining() && (a.combine || (a.aka && a.aka.length))) {
    acctCombineEl = acctLine(acctCombineLost ? ACCT_COMBINE_LOST : ACCT_COMBINING);
    acctCombineEl.setAttribute("role", "status");
    li.appendChild(acctCombineEl);
    for (const el of [...li.querySelectorAll("button"), ...li.querySelectorAll("input")]) el.disabled = true;
  }
  return li;
}

// acctTick: the account's tick (Q7) with its line (Q8) right under it, one block, so the line stays by the tick when the row's buttons wrap
// below it on the phone.
function acctTick(a) {
  const wrap = document.createElement("div");
  wrap.className = "acct-tick";
  const inh = document.createElement("label");
  const cb = document.createElement("input");
  cb.type = "checkbox";
  cb.checked = !!a.inherit_personal;
  cb.onchange = () => acctUpdate(a, { inherit_personal: cb.checked });
  inh.append(cb, document.createTextNode(" " + ACCT_INHERIT_LABEL));
  const help = document.createElement("p");
  help.className = "acct-help";
  help.textContent = ACCT_INHERIT_HELP;
  wrap.append(inh, help);
  return wrap;
}

// acctDeskSlot: a token line that is one stable host (the desktop page's, and the default row's on the phone too). fill(slot)
// draws its resting state; the shared component (boxLoginMount) replaces the slot's children, and its Cancel calls fill again.
function acctDeskSlot(fill) {
  const slot = document.createElement("div");
  slot.className = "acct-token";
  fill(slot);
  return slot;
}

// acctBoxLoginOpts: what every mount on this page passes to boxLoginMount. The account it saves for is `account` (absent:
// boxLoginTarget decides).
function acctBoxLoginOpts(account, slot, fill) {
  const o = {
    rememberFor: BOX_LOGIN_PROFILE,
    onSaved: async (name) => {
      await loadAccounts();
      setAcctNote(acctBoxSavedNote(name));
    },
    onCancel: () => { slot.replaceChildren(); fill(slot); },
  };
  if (account) o.account = account;
  return o;
}

function acctDeskTokenFill(a, slot) {
  const fill = (s) => acctDeskTokenFill(a, s);
  const open = () => boxLoginMount(slot, acctBoxLoginOpts(a.name, slot, fill));
  if (acctTokenMode(a, null) === "set") {
    const t = document.createElement("span");
    t.className = "acct-token-state";
    t.textContent = acctRowTokenText(a);
    slot.append(t, acctBtnGroup(acctBtn("Replace token", "btn", open), acctBtn("Remove token", "btn dgr", () => acctTokenRemove(a))));
    return;
  }
  slot.appendChild(acctBtn(ACCT_PASTE_LABEL, "btn", open));
}

// acctDefaultTokenFill: the default row's line once it has a box token, on the desktop page and the phone.
function acctDefaultTokenFill(a, slot) {
  // Cancel of the paste form draws from the list as last read: a login check can have ended meanwhile.
  const fill = (s) => acctDefaultTokenFill(accountsCache.find((x) => x.default && x.token_secret) || a, s);
  const text = (words) => {
    const t = document.createElement("span");
    t.className = "acct-token-state";
    t.textContent = words;
    return t;
  };
  const host = text("");
  host.dataset.part = "host"; // acctLoginDraw
  const part = document.createElement("span");
  part.className = "acct-host";
  part.append(host);
  acctHostPartDraw(part, host, a);
  slot.append(part, text(acctDefaultBoxesText(a)),
    acctBtnGroup(acctBtn("Replace", "btn", () => {
      const o = acctBoxLoginOpts(ACCT_DEFAULT, slot, fill);
      // A replaced token changes nothing about which account New session picks.
      delete o.rememberFor;
      o.onSaved = async (name) => { await loadAccounts(); setAcctNote('Token saved for "' + name + '".'); };
      boxLoginMount(slot, o);
    }),
    acctBtn("Remove", "btn dgr", () => acctTokenRemove(a))));
}

function acctDefaultSlotFill(slot) {
  slot.appendChild(acctBtn(ACCT_DEFAULT_ACTION, "btn", () => boxLoginMount(slot, acctBoxLoginOpts("", slot, acctDefaultSlotFill))));
}

// acctPageMode: Settings is the desktop page (#settings-modal.as-page), not the
// modal the phone uses.
function acctPageMode() {
  const m = document.getElementById("settings-modal");
  return !!m && m.classList.contains("as-page");
}

// acctDeskNote(text): on the desktop page the paragraph at the top of Agent accounts is split. Its first sentence is
// the page head's description (settingshead.js accountsLead) and the rest, `text`, stays here as a note of its own.
// index.html's paragraph is shared with the phone, which shows all four sentences as written, so the note is a
// sibling built after it and the paragraph is never rewritten; the note is hidden outside the page (app.css) and
// the paragraph is hidden on it (desktop.css). settingshead.js paints it with the head.
function acctDeskNote(text) {
  const panel = document.getElementById("accounts");
  const src = panel ? panel.querySelector(".hint") : null;
  if (!src) return;
  let note = document.getElementById("acct-desk-note");
  if (!note) {
    if (!text) return;
    note = document.createElement("p");
    note.id = "acct-desk-note";
    note.className = "hint";
    src.after(note);
  }
  note.textContent = text || "";
  note.hidden = !text;
}

function acctBtn(text, cls, onclick) {
  const b = document.createElement("button");
  b.type = "button";
  b.className = cls;
  b.textContent = text;
  b.onclick = onclick;
  return b;
}

// acctBtnGroup: buttons that go to the next line together when the line is too narrow for its words and them.
function acctBtnGroup(...buttons) {
  const g = document.createElement("div");
  g.className = "acct-actions";
  g.append(...buttons);
  return g;
}

// acctTokenBox: the row's token line. `editing` shows the paste field on an
// account that already has a token (Replace). The field is write-only: it
// is never filled from the server and is emptied after every attempt.
function acctTokenBox(a, editing) {
  const box = document.createElement("div");
  box.className = "acct-token";
  const store = typeof storeState === "undefined" ? null : storeState;
  const mode = editing ? (store && store.initialized ? "paste" : "store") : acctTokenMode(a, store);
  if (mode === "set") {
    const t = document.createElement("span");
    t.className = "acct-token-state";
    t.textContent = acctRowTokenText(a);
    box.append(t, acctBtnGroup(
      acctBtn("Replace token", "btn", () => box.replaceWith(acctTokenBox(a, true))),
      acctBtn("Remove token", "btn dgr", () => acctTokenRemove(a))));
    return box;
  }
  if (mode === "store") {
    const p = document.createElement("span");
    p.className = "hint";
    p.textContent = "To use a token from claude setup-token, create the encrypted store first.";
    box.append(p, acctBtn("Open Credentials", "btn", () => {
      if (typeof selectSettingsTab === "function") selectSettingsTab("creds");
    }));
    if (editing) box.appendChild(acctBtn("Cancel", "btn", () => box.replaceWith(acctTokenBox(a, false))));
    return box;
  }
  const inp = document.createElement("input");
  inp.type = "password";
  inp.autocomplete = "new-password";
  inp.setAttribute("autocorrect", "off");
  inp.spellcheck = false;
  inp.className = "fld";
  inp.name = "agent-box-acct-token";
  inp.placeholder = "Paste a setup-token";
  inp.title = "A token printed by claude setup-token";
  inp.setAttribute("aria-label", "Token for agent account " + a.name);
  // A row action, one per account without a token: on the desktop page a
  // secondary, so the view keeps one primary (F11). The modal keeps it primary.
  const save = acctBtn("Save token", acctPageMode() ? "btn" : "btn pri", () => acctTokenSave(a, inp, save));
  inp.onkeydown = (e) => { if (e.key === "Enter") { e.preventDefault(); save.click(); } };
  box.append(inp, save);
  if (editing) box.appendChild(acctBtn("Cancel", "btn", () => { inp.value = ""; box.replaceWith(acctTokenBox(a, false)); }));
  return box;
}

// acctTokenSave stores the pasted token under the account's own id, then links
// it. The value is only ever in the field and the one request body.
async function acctTokenSave(a, inp, btn) {
  setAcctErr("");
  setAcctNote("");
  const value = inp.value.trim();
  if (!value) { setAcctErr("Paste the token first."); return; }
  const id = acctTokenId(a.name);
  btn.disabled = true;
  try {
    await api("/api/store/values/" + encodeURIComponent(id), {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ value }),
    });
  } catch (e) {
    btn.disabled = false;
    setAcctErr("Saving the token failed: " + (e.code === "store_missing"
      ? "the encrypted store is not created yet. Create it on the Credentials tab."
      : e.message));
    return;
  } finally {
    inp.value = "";
  }
  if (a.token_secret !== id) {
    try {
      await api("/api/accounts/" + encodeURIComponent(a.name), {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(acctPutBody(a, { token_secret: id })),
      });
    } catch (e) {
      await loadAccounts();
      setAcctErr("The token is stored but could not be linked to \"" + a.name + "\": " + e.message);
      return;
    }
  }
  await loadAccounts(); // also re-reads the store, which is in use now
  setAcctNote("Token saved for \"" + a.name + "\". New sessions under it use the token. The quota meter can keep showing the old token's numbers while its sessions run, until that window resets.");
}

// acctTokenRemove unlinks the token and, when it is the account's own value,
// deletes it from the store. Running sessions keep the token they started with.
// The default account's is one request, which does both.
async function acctTokenRemove(a) {
  setAcctErr("");
  setAcctNote("");
  const owned = a.default || acctTokenOwned(a);
  const ok = await askConfirm({
    title: "Remove token",
    body: "Remove the token from \"" + a.name + "\"" + (owned ? " and delete it from the encrypted store" : "") +
      ". Running sessions keep working; new sessions under this account need a token or a login.",
    confirmLabel: "Remove",
    danger: true,
  });
  if (!ok) return;
  try {
    if (a.default) await api("/api/accounts/default/token", { method: "DELETE" });
    else {
      await api("/api/accounts/" + encodeURIComponent(a.name), {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(acctPutBody(a, { token_secret: "" })),
      });
    }
  } catch (e) {
    await loadAccounts();
    setAcctErr("Remove failed: " + e.message);
    return;
  }
  if (owned && !a.default) {
    try {
      await api("/api/store/values/" + encodeURIComponent(a.token_secret), { method: "DELETE" });
    } catch (e) {
      await loadAccounts();
      setAcctErr("The token is unlinked, but its stored value " + a.token_secret + " could not be deleted: " + e.message);
      return;
    }
  }
  await loadAccounts();
  // The profile list says whether a box on default still has a login.
  if (a.default && typeof refreshProfilesQuiet === "function") await refreshProfilesQuiet();
  setAcctNote("Token removed from \"" + a.name + "\".");
}

async function acctUpdate(a, patch) {
  setAcctErr("");
  setAcctNote("");
  try {
    await api("/api/accounts/" + encodeURIComponent(a.name), {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(acctPutBody(a, patch)),
    });
  } catch (e) {
    await loadAccounts(); // repaint the checkbox from the server's truth first
    setAcctErr("Update failed: " + e.message);
    return;
  }
  loadAccounts();
}

async function acctNew() {
  setAcctErr("");
  setAcctNote("");
  const name = await askPrompt({
    title: "New agent account",
    body: "A separate claude login. Lowercase letters, digits and '-'. Example: work",
    label: "Name",
    placeholder: "work",
    confirmLabel: "Create",
  });
  if (name === null) return; // dismissed
  if (!name) { setAcctErr("A name is required."); return; }
  try {
    await api("/api/accounts", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ name: name, provider: "claude" }),
    });
  } catch (e) {
    setAcctErr("Create failed: " + e.message);
    return;
  }
  loadAccounts();
}

async function acctDelete(name) {
  setAcctErr("");
  setAcctNote("");
  const acct = accountsCache.find((x) => x.name === name);
  const owned = acctTokenOwned(acct);
  const ok = await askConfirm({
    title: "Delete agent account",
    body: "Unregister \"" + name + "\". Its folder (login + transcripts) stays on disk; you can delete it by hand." +
      (owned ? " Its saved token is deleted from the encrypted store." : ""),
    confirmLabel: "Delete",
    danger: true,
  });
  if (!ok) return;
  let r;
  try {
    r = await api("/api/accounts/" + encodeURIComponent(name), { method: "DELETE" });
  } catch (e) {
    // 409 while a profile or a live session uses it: the server's message
    // says which, and it must stay on screen.
    setAcctErr("Delete failed: " + e.message);
    return;
  }
  // The account's own token goes with it, so an account created later under
  // the same name never inherits it. The account no longer reads it, so the
  // store allows the delete.
  let tokenLeft = "";
  if (owned) {
    try {
      await api("/api/store/values/" + encodeURIComponent(acct.token_secret), { method: "DELETE" });
    } catch (e) {
      tokenLeft = " Its stored token " + acct.token_secret + " could not be deleted (" + e.message + "); remove it on the Credentials tab.";
    }
  }
  await loadAccounts();
  setAcctNote("Deleted \"" + name + "\". Its folder is left at " + ((r && r.left_on_disk) || "its old path") + "." + tokenLeft);
}

// acctLogin starts a claude login-mode session under the account, on the host
// tier (a box keeps its own config dir, so a login there would not land in
// the account); the user runs /login in it. login:true makes the launcher drop
// the profile's personal auth so only the account's CLAUDE_CONFIG_DIR applies.
// It asks first, in the Host card's words (focus on Cancel); Cancel starts nothing. The session runs in the account's own
// empty folder (the server picks it: cwd stays ""), and is no "successful start": record:false keeps it out of the last
// spawn, recent folders and profile, and remembered choices.
// A refusal stays in the dialog rather than vanishing.
async function acctLogin(name) {
  setAcctErr("");
  setAcctNote("");
  const p = acctLoginProfile(profiles);
  if (!p) { setAcctErr("Log in needs a claude template or project that has no agent account set and can run on this machine."); return; }
  if (!(await askConfirm(Object.assign({ focusCancel: true }, ACCT_LOGIN_CONFIRM)))) return;
  let started;
  try {
    started = await spawnSession(spawnPayload({
      agent: p.name, account: name, runtime: "host", login: true, name: "login: " + name,
      cwd: "", options: {}, profile: p,
    }), { toast: false, record: false });
  } catch (e) {
    setAcctErr("Log in failed: " + e.message);
    return;
  }
  // null: the open profile page asked about unsaved changes and they were kept, so no session was started.
  if (!started) return;
  closeDialog("settings-modal");
  showToast(ACCT_LOGIN_TOAST);
}

// syncRateLimitsAccount redraws the header meters when the account they
// should show (the focused session's) differs from the one drawn. Called on
// every focus change (renderSteerRail) and every session poll, so a session
// list that arrives after the focus still lands the right account.
function syncRateLimitsAccount() {
  if (typeof renderRateLimits !== "function") return;
  if (headerAccount() !== acctHeaderShown) renderRateLimits(lastRateLimits);
}

// headerAccount: whose quota the header shows — the focused session's
// account, else the default.
function headerAccount() {
  const t = typeof focusedTerminal === "function" ? focusedTerminal() : null;
  const s = t ? (lastSessions || []).find((x) => x.id === t.id) : null;
  return acctFor(s);
}

function initAccounts() {
  const b = document.getElementById("acct-new");
  if (b) b.onclick = acctNew;
  // Warm the cache so the first New-session dialog can offer the accounts
  // without waiting on a fetch.
  fetchAccounts();
}

if (typeof document !== "undefined") {
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", initAccounts);
  } else {
    initAccounts();
  }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    ACCT_DEFAULT, ACCT_STALE_SEC, ACCT_LOGIN_LABEL, ACCT_LOGIN_TITLE, ACCT_LOGIN_CONFIRM, ACCT_LOGIN_TOAST, ACCT_PASTE_LABEL, ACCT_DEFAULT_LINE, ACCT_DEFAULT_ACTION, ACCT_INHERIT_LABEL, ACCT_INHERIT_HELP, acctBoxSavedNote, acctLimitsMap, acctFor, acctLimitsAge, acctBadge, acctOptionLabel,
    acctAgeNote, acctBestLimits, acctWinAge,
    acctChoices, acctPutBody, acctSpawnPick, acctLoginProfile, acctLoginText,
    acctTokenId, acctTokenOwned, acctTokenMode, acctTokenStateText, acctCanToken, acctCanonical, acctPickerValue, acctHostLoginGone,
  };
}
