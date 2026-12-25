"use strict";

// Settings > Telegram, the pure half: what the page shows for one answer of GET /api/channels (internal/channel/settings.go, View), in which
// words, and what a press sends. channels.js draws it. Nothing here touches the page or the server, so jstest/channelsmodel.test.js pins it.
//
// Everything a person reads is chosen here or is a name the server sends; channels.js puts it on the page as text, never as markup.
// Classic script: every top-level name starts with chan/CHAN_.

const CHAN_NAME = "telegram";

// CHAN_LEVELS: what a project may do, from nothing to everything; `help` is the legend's line.
const CHAN_LEVELS = [
  { value: "off", label: "Off", help: "" },
  { value: "name", label: "Name only", help: "which session waits for you" },
  { value: "read", label: "Read", help: "also what the agent says" },
  { value: "answer", label: "Read and answer", help: "you can answer it too" },
];

// What the page is for: its head on the desktop (settingshead.js has the same line), its first line on a phone, which has no head.
const CHAN_WHAT = "A message on your phone when an agent waits for you. You can answer it there.";
// The question of "Answer Host sessions too", word for word (spec 3).
const CHAN_HOST_ASK = "Text you send can run commands on this machine with your user's rights. Whoever can use your Telegram can do the same.";
const CHAN_REVOKE = "Then send /revoke to @BotFather, so the old token stops working.";
const CHAN_LEAVES = "At Read and above, what your agents say goes to Telegram's servers. They can read it. Secrets are masked, but not every one can be recognised.";
const CHAN_TWOSTEP = "Turn on two-step verification in Telegram: whoever has your Telegram account can answer your agents.";
const CHAN_TWOSTEP_URL = "https://telegram.org/faq#q-how-does-2-step-verification-work";
const CHAN_BOTFATHER_URL = "https://t.me/BotFather";
const CHAN_AWAY = [1, 5, 10, 15, 30, 60, 120, 240];

const chanObj = (v) => (v && typeof v === "object" && !Array.isArray(v) ? v : {});
const chanStr = (v) => (typeof v === "string" ? v : "");
const chanNum = (v) => (typeof v === "number" && isFinite(v) && v > 0 ? Math.floor(v) : 0);
const chanHas = (o, k) => Object.prototype.hasOwnProperty.call(o, k);

// chanName: a name someone chose in a chat product, for one line of the page: no control or text-direction characters, at most 64 long.
function chanName(v) {
  const t = Array.from(chanStr(v).replace(/[\p{Cc}\p{Cf}]/gu, " ").replace(/\s+/g, " ").trim());
  return t.length > 64 ? t.slice(0, 63).join("") + "…" : t.join("");
}

// chanHTTPS: an address of the server's that may be a link: https only, else "".
function chanHTTPS(v) {
  return /^https:\/\/[^\s]+$/i.test(chanStr(v)) ? v : "";
}

const chanIsView = (v) => Array.isArray(chanObj(v).channels);

// chanModel: an answer of the server as the page uses it, with what is missing filled in. `mode` is what the page shows:
// nostore | locked | connect (no bot yet) and store | unpaired | paused | on.
function chanModel(view, name = CHAN_NAME) {
  const v = chanObj(view);
  const c = chanObj((Array.isArray(v.channels) ? v.channels : []).find((x) => chanObj(x).name === name));
  const levels = chanObj(c.levels);
  const switches = chanObj(c.switches);
  const lowered = chanObj(c.lowered);
  const state = chanStr(c.state);
  const level = (p) => (chanHas(levels, p) && CHAN_LEVELS.some((l) => l.value === levels[p]) ? levels[p] : "off");
  const projects = (Array.isArray(v.projects) ? v.projects : []).map(chanObj).filter((p) => chanStr(p.name) !== "").map((p) => {
    const on = chanObj(chanHas(switches, p.name) ? switches[p.name] : null);
    return {
      name: p.name, known: p.known === true, mayHost: p.may_host === true, level: p.known === true ? level(p.name) : "off",
      lowered: chanHas(lowered, p.name) && chanStr(lowered[p.name]) !== "" ? chanLoweredText(lowered[p.name], level(lowered[p.name])) : "",
      apps: (Array.isArray(p.apps) ? p.apps : []).map(chanObj).filter((a) => chanStr(a.name) !== "")
        .map((a) => ({ name: a.name, title: chanStr(a.title) || a.name, on: chanHas(on, a.name) && on[a.name] === true })),
    };
  });
  const stats = chanObj(c.stats);
  let mode = ["store", "unpaired", "paused", "on"].includes(state) ? state : "connect";
  if (mode === "connect") mode = v.store_ready !== true ? "nostore" : v.store_locked === true ? "locked" : "connect";
  return {
    mode, known: chanStr(c.name) !== "", title: chanStr(c.title) || "Telegram", trouble: chanStr(c.trouble),
    bot: chanName(chanObj(c.bot).name), botURL: chanHTTPS(chanObj(c.bot).url),
    paired: chanStr(chanObj(c.person).id) !== "" || chanStr(chanObj(c.person).name) !== "",
    person: chanName(chanObj(c.person).name) || (chanStr(chanObj(c.person).id) ? "account " + chanObj(c.person).id : ""),
    address: chanStr(c.address), hostOK: c.host_ok === true, projects,
    away: chanNum(v.away_minutes) || 10, storeLocks: v.store_locks === true,
    stats: { sent: chanNum(stats.sent), answered: chanNum(stats.answered), refused: chanNum(stats.refused) },
  };
}

// chanStatus: the first line of the page once a bot is connected: { tone, text }. tone: ok | needs.
function chanStatus(m) {
  if (m.mode === "paused") return { tone: "needs", text: "Paused. Nothing is sent and no answer is taken." };
  if (m.mode === "store") return { tone: "needs", text: "Unlock the encrypted store to start Telegram again." };
  if (m.mode === "on") return { tone: "ok", text: "Connected to " + (m.person || "your Telegram") };
  return { tone: "needs", text: "" };
}

// chanStatsLine: what the last four weeks were; "" before the first message.
function chanStatsLine(s) {
  if (!s.sent && !s.answered && !s.refused) return "";
  const out = ["Last 28 days: " + s.sent + " sent", s.answered + " answered"];
  if (s.refused) out.push(s.refused + (s.refused === 1 ? " answer" : " answers") + " not taken");
  return out.join(", ") + ".";
}

// --- the projects ------------------------------------------------------------------------------------------------------------------------

// chanAllOff: nothing can be sent yet, because no project may.
const chanAllOff = (projects) => !projects.some((p) => p.level !== "off");

// chanHostShown: the Host switch means something: it is on, or a project may start sessions on Host.
const chanHostShown = (m) => m.hostOK || m.projects.some((p) => p.known && p.mayHost);

// chanSetAll: what "Set all" sends: the projects whose level is another one, of those that can have one. null when there is none.
function chanSetAll(projects, level) {
  if (!CHAN_LEVELS.some((l) => l.value === level)) return null;
  const out = {};
  let n = 0;
  for (const p of projects) if (p.known && p.level !== level) { out[p.name] = level; n++; }
  return n ? out : null;
}

// chanLoweredText: why a project sends less than its own list says: the sessions of both can read each other's box.
const chanLoweredText = (other, level) => "Shares a box with " + other + ", so the lower level counts: " + CHAN_LEVELS.find((l) => l.value === level).label + ".";

// chanShape: what the project table is made of, but for the levels and ticks in it: while it is the same the table stays on the page (a list
// that is open must not be taken away).
const chanShape = (projects) => JSON.stringify(projects.map((p) => [p.name, p.known, p.apps.map((a) => [a.name, a.title])]));

// --- the address and "away" --------------------------------------------------------------------------------------------------------------

// chanOnlyHere: an address that means "this machine" wherever it is opened: on a phone it is the phone.
function chanOnlyHere(address) {
  const host = (/^https?:\/\/(\[[^\]]*\]|[^/:?#]*)/i.exec(address) || [])[1] || "";
  return /^(localhost|.*\.localhost|127\.\d+\.\d+\.\d+|\[::1\]|0\.0\.0\.0)$/i.test(host);
}

// chanAddressNote: why a phone gets nowhere with this address, or "".
function chanAddressNote(address) {
  if (address === "") return "Not set, so a message has no link to CuliBox. Write the address your phone uses for CuliBox.";
  return chanOnlyHere(address) ? "A phone cannot open this address: it means this machine only. Write the one your phone uses for CuliBox." : "";
}

// chanAwayOptions: the choices of "away", with the one that is set.
function chanAwayOptions(minutes) {
  const all = CHAN_AWAY.includes(minutes) ? CHAN_AWAY : [...CHAN_AWAY, minutes].sort((a, b) => a - b);
  const hours = (n) => n / 60 + (n === 60 ? " hour" : " hours");
  return all.map((n) => ({ value: n, label: n % 60 === 0 ? hours(n) : n + (n === 1 ? " minute" : " minutes") }));
}

// --- the code ---------------------------------------------------------------------------------------------------------------------------

// chanCode: the answer of pair, or null when it holds no link.
function chanCode(r, nowMs) {
  const link = chanHTTPS(chanObj(r).link);
  const at = Date.parse(chanStr(chanObj(r).expires));
  // The two clocks can differ: a code is good for 10 minutes, so it is never shown for longer.
  return link ? { link, until: Math.min(isNaN(at) ? Infinity : at, nowMs + 10 * 60000), qr: chanQR(chanObj(r).qr) } : null;
}

const chanLeft = (code, nowMs) => Math.max(0, Math.ceil((code.until - nowMs) / 1000));

function chanCountdown(seconds) {
  return "This code works for " + Math.floor(seconds / 60) + ":" + String(seconds % 60).padStart(2, "0") + " more";
}

// chanQR: the rows of modules ("1" is dark, no quiet zone) as one path for an SVG, with the 4 modules of white around it that a
// scanner needs: { size, d }. null when the rows are not a QR code (21 to 177 modules a side).
function chanQR(rows) {
  if (!Array.isArray(rows) || rows.length < 21 || rows.length > 177) return null;
  const n = rows.length;
  if (rows.some((r) => typeof r !== "string" || r.length !== n || /[^01]/.test(r))) return null;
  const d = [];
  rows.forEach((r, y) => {
    for (const m of r.matchAll(/1+/g)) d.push("M" + (m.index + 4) + " " + (y + 4) + "h" + m[0].length + "v1h-" + m[0].length + "z");
  });
  return { size: n + 8, d: d.join("") };
}

// --- what went wrong ----------------------------------------------------------------------------------------------------------------------

// chanErrText: a refusal in this page's words where they can say what to do next, else the server's sentence. `e` is app.js's api error.
function chanErrText(e) {
  const err = chanObj(e);
  switch (err.code) {
    case "bad_token": return "This is not a bot token. Copy the whole line @BotFather gave you: numbers, a colon, then letters.";
    case "token_refused": return "Telegram does not take this token. Copy it again from @BotFather.";
    case "unreachable": return "Telegram cannot be reached from this machine. Check its network, then try again.";
    default:
  }
  if (err.status === 401) return "You are signed out. Sign in again.";
  if (err.timedOut) return "CuliBox did not answer. Try again.";
  if (!err.status) return "CuliBox cannot be reached. Try again.";
  return chanStr(err.message) || "That did not work. Try again.";
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    CHAN_NAME, CHAN_LEVELS, CHAN_WHAT, CHAN_HOST_ASK, CHAN_REVOKE, CHAN_LEAVES, CHAN_TWOSTEP, CHAN_TWOSTEP_URL, CHAN_BOTFATHER_URL,
    chanName, chanHTTPS, chanIsView, chanModel, chanStatus, chanStatsLine, chanAllOff, chanHostShown, chanSetAll, chanShape,
    chanOnlyHere, chanAddressNote, chanAwayOptions, chanCode, chanLeft, chanCountdown, chanQR, chanErrText,
  };
}
