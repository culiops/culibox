"use strict";

// The Library page's pure model (design section 5): the rows of the two tables in Settings > Library, the counts and words
// the project page and New session draw, and the problem lines under a ticked entry. No DOM here. The inputs are what
// GET /api/library returns (entries), GET /api/meta (static_tokens as tokensMeta) and the project's own view (draft).
//
// Classic script: names from accessmodel.js are read by bare name behind a typeof guard (they are globals in the browser, where
// that file loads first); only under node, where the file is a module, are they required.

// The kinds a project's pick may name: the server's config.LibraryPickKinds (internal/web/caps_test.go keeps the two equal). The phone's
// editor (app.js renderLibPicker) and the project page (profileview.js pfvLibPicks) drop a pick of any other kind, so a kind the server
// takes and this list lacks is turned off by the next save. Read by both, whether or not the page draws rows for the kind.
const LIB_PICK_KINDS = ["mcp", "skill", "plugin", "folder", "tool"];

// Every [Qn] word lives in one const so it can change in one place (rule R12).
// #448: an entry's choice is a set of tokens, a tick each (the project page and the phone); the add dialog still picks one, so it keeps its
// own word.
const LIB_TOKEN_LABEL = "Tokens";
const LIB_TOKEN_ONE = "Token";
// More than one token of a provider is bound and none is chosen.
const LIB_TOKEN_CHOICE_PROBLEM = (label) => "This project has more than one " + label + " token. Choose which ones it uses.";
// Every saved token is gone and one token of the provider is bound: the choice is made again (never picked silently), as Go's token_choice
// drop (draft words).
const LIB_TOKEN_CHOOSE_ONE = (label) => "Choose the " + label + " token it uses.";
// A remote entry whose saved tokens can no longer all be sent to its host while another token can: Go's ReasonBearerTokenChoiceFmt
// (library/compose.go), as a sentence (draft words).
const LIB_BEARER_TOKEN_CHOICE = (host) => "Choose which tokens for " + host + " it uses.";
// A saved token that is no longer bound (or no longer sends to the entry's host): the line sits by its tick, which stays ticked so the user
// can untick it. The other ticks still count.
const LIB_TOKEN_STALE_LINE = (name) => name + ": no longer in this project";
// A bearer entry always has a token: the last tick cannot go, and the reason is the tick's title.
const LIB_LAST_TOKEN_REASON = "Turn the entry off to stop using it";
// The most tokens one entry's choice may name: config.MaxPickTokens, which the server refuses a save past (internal/web/caps_test.go
// keeps the two equal).
const LIB_MAX_TOKENS = 8;
// Once LIB_MAX_TOKENS are ticked, every unticked box is off with this reason (draft words).
const LIB_TOKEN_CAP_REASON = "At most " + LIB_MAX_TOKENS + " tokens per entry";
// The action on a left-out row whose choice has to be made (a saved token that is no longer in the project, or tokens to choose): it opens
// the project at its Library block, where the ticks are.
const LIB_CHOOSE_TOKENS = "Choose tokens";

// 1b, the token step of the add dialog (design 17.3). "Credentials" is the name of the Settings tab the link opens, a label of its own.
const LIB_ASKS_TOKEN = "This server asks for a token.";
const LIB_TOKEN_STAYS = "The token stays on this computer. The box does not get it.";
const LIB_SENDS_TOKEN = (host) => "CuliBox sends this token to " + host;
const LIB_ADD_TOKEN_LEAD = (host) => "Add a token for " + host + " in ";
const LIB_CREDENTIALS_LINK = "Credentials";
const LIB_ADD_TOKEN_FOR = (host) => LIB_ADD_TOKEN_LEAD(host) + LIB_CREDENTIALS_LINK;
// #445: the entry's own token entry is gone (deleted or renamed): the line names it. A token that is there but lists no way to the host keeps the pair above.
const LIB_ADD_NAMED_TOKEN_LEAD = (token, host) => "Add the token " + token + " for " + host + " in ";
const LIB_ADD_NAMED_TOKEN_FOR = (token, host) => LIB_ADD_NAMED_TOKEN_LEAD(token, host) + LIB_CREDENTIALS_LINK;

const LIB_FROM_SHIPPED = "CuliBox";
const LIB_FROM_ADDED = "Added by you";
const LIB_LIVE_SERVICE = "live service";
const LIB_COPIED = (date) => "copied " + date; // Q3: the Version cell of a skill or plugin copied from this machine
const LIB_EVERY_BOX = "every box";
const LIB_NO_PROJECT = "no project";
// An app of the catalog is listed read-only (kind "app"): it is not a pick, so its row has no View or Remove; the words say where it is
// turned on, as a link to the project's Apps block (librarypage.js). Its On cell is on_in, which the server fills from the app instances
// (library_api.go), never from picks.
const LIB_APP_TURN_ON = "Turn on from the project's Apps block";
// An MCP server that runs from a tool, under its tick, when that tool would keep it out of a box (drafts).
const LIB_SERVER_TOOL = {
  tool_missing: (tool) => "Its tool " + tool + " is not installed.",
  tool_installing: (tool) => "Its tool " + tool + " is installing.",
  tool_failed: (tool) => "The install of its tool " + tool + " failed.",
  tool_arch: (tool) => "Its tool " + tool + " is not available for this computer's processor.",
  tool_unknown: (tool) => "Its tool " + tool + " is not available in this box.",
};
const LIB_SERVER_TOOL_GONE = (tool) => "Its tool " + tool + " is no longer in your Library."; // the server side's words for it
const LIB_SERVER_TOOL_PROGRAM = (tool, command) => "Its tool " + tool + " has no program " + command + ".";
const LIB_ACTION_CREDENTIAL = "Add access";
const LIB_ACTION_WEBSITES = "Add to Websites";

// libHolds / libListed: accessmodel.js' accHoldsCredentials and accListed. A bare name behind typeof, so a context with no
// require (the page) works; the require is a node-only fallback.
function libHolds(p) {
  if (typeof accHoldsCredentials === "function") return accHoldsCredentials(p);
  return typeof module !== "undefined" && module.exports ? require("./accessmodel.js").accHoldsCredentials(p) : false;
}
function libListed(p, host) {
  if (typeof accListed === "function") return accListed(p, host);
  return typeof module !== "undefined" && module.exports ? require("./accessmodel.js").accListed(p, host) : false;
}

// libArticle: accessmodel.js' accArticle ("a" / "an"), a bare name behind typeof (see libHolds).
function libArticle(word) {
  if (typeof accArticle === "function") return accArticle(word);
  return typeof module !== "undefined" && module.exports ? require("./accessmodel.js").accArticle(word) : "a";
}
// libThrough: accessmodel.js' accThrough ("<host> through CuliBox"), a bare name behind typeof (see libHolds).
function libThrough(host) {
  if (typeof accThrough === "function") return accThrough(host);
  return typeof module !== "undefined" && module.exports ? require("./accessmodel.js").accThrough(host) : host;
}
// libNeedsToken: the credential problem line, "Needs a Sentry token in this project."
const libNeedsToken = (label) => "Needs " + libArticle(label) + " " + label + " token in this project.";

const libStr = (v) => (typeof v === "string" ? v : "");
const libList = (v) => (Array.isArray(v) ? v.filter((x) => typeof x === "string" && x !== "") : []);
// libN: a count given as a number or as the list it counts.
const libN = (v) => (Array.isArray(v) ? v.length : Number.isFinite(v) && v > 0 ? Math.floor(v) : 0);

// libScriptChip: the chip a skill that holds scripts carries wherever it appears; "" for none.
function libScriptChip(n) {
  if (!(n > 0)) return "";
  return n === 1 ? "runs 1 script" : "runs " + n + " scripts";
}

// libUrlHost: the host of an address, "" when it is not one.
function libUrlHost(u) {
  const m = /^[a-z][a-z0-9+.-]*:\/\/([^/?#]*)/i.exec(libStr(u));
  return m ? m[1].replace(/^.*@/, "").replace(/:\d+$/, "") : "";
}

// libpKindWord / libpChipWord: libraryplugins.js' LIBP_KIND (P2) and LIBP_CHIP_HOOKS (P25), bare names behind typeof (see libW8).
function libpKindWord() {
  if (typeof LIBP_KIND !== "undefined") return LIBP_KIND;
  return typeof module !== "undefined" && module.exports ? require("./libraryplugins.js").LIBP_KIND : "";
}
function libpChipWord() {
  if (typeof LIBP_CHIP_HOOKS !== "undefined") return LIBP_CHIP_HOOKS;
  return typeof module !== "undefined" && module.exports ? require("./libraryplugins.js").LIBP_CHIP_HOOKS : "";
}

// libRowSub: the line under a name: its description, else where it lives (the repository without https://, or the address's
// host), in the mono face. A plugin's line opens with P2 ("Claude Code plugin") and is not mono. -> {sub, subMono}
function libRowSub(e) {
  const desc = libStr(e.description);
  let out = { sub: "", subMono: false };
  const src = e.source && typeof e.source === "object" ? e.source : {};
  const repo = libStr(src.repo).replace(/^https:\/\//, "");
  const host = libStr(src.host) || libUrlHost(src.url);
  if (desc !== "") out = { sub: desc, subMono: false };
  else if (src.type === "tool" && libStr(src.tool) !== "") out = { sub: src.tool, subMono: true }; // a server from a tool: the tool's name
  else if (repo !== "") out = { sub: repo, subMono: true };
  else if (host !== "") out = { sub: host, subMono: true };
  if (e.kind === "plugin") return { sub: libpKindWord() + (out.sub !== "" ? " · " + out.sub : ""), subMono: false };
  return out;
}

// libW8: libraryupdates.js' libuVersionLabel (the W8 label: the tag, else the date CuliBox first saw the version), a bare name behind
// typeof (see libHolds; libraryupdates.js loads before this file).
function libW8(v) {
  if (typeof libuVersionLabel === "function") return libuVersionLabel(v);
  return typeof module !== "undefined" && module.exports ? require("./libraryupdates.js").libuVersionLabel(v) : "";
}

// libRowVersion: the Version cell. A copy from this machine says "copied <date>" (Q3; the date is when CuliBox copied it, `seen`) and
// wraps in its column (versionWrap, R14). A shipped label as is; the W8 label (the tag, else the date it was first seen) when the entry has
// a tag or a seen time; otherwise a commit as its 7 characters (mono); a live service says so, muted, because a running service
// cannot be pinned.
function libRowVersion(e) {
  const v = e.version && typeof e.version === "object" ? e.version : {};
  const src = e.source && typeof e.source === "object" ? e.source : {};
  if (src.type === "url") return { version: LIB_LIVE_SERVICE, versionMono: false, versionMuted: true };
  if (src.type === "host" && libStr(v.seen) !== "") {
    const date = libW8({ seen: v.seen }); // no tag: the date label alone
    if (date !== "") return { version: LIB_COPIED(date), versionMono: false, versionMuted: false, versionWrap: true };
  }
  if (libStr(v.label) !== "") return { version: v.label, versionMono: false, versionMuted: false };
  const w8 = libStr(v.tag) !== "" || libStr(v.seen) !== "" ? libW8(v) : "";
  if (w8 !== "") return { version: w8, versionMono: false, versionMuted: false };
  if (libStr(v.commit) !== "") return { version: v.commit.slice(0, 7), versionMono: true, versionMuted: false };
  return { version: "", versionMono: false, versionMuted: false };
}

// libPluginChip: P25 when a plugin has hooks (its entry's plugin.hooks lists the events); "" for none.
function libPluginChip(e) {
  const p = e.plugin && typeof e.plugin === "object" ? e.plugin : {};
  return Array.isArray(p.hooks) && p.hooks.length > 0 ? libpChipWord() : "";
}

// libPluginManifest: the plugin has its own .claude-plugin/plugin.json (the file is optional; absent or unknown reads as none).
function libPluginManifest(e) {
  return !!(e.plugin && typeof e.plugin === "object" && e.plugin.manifest === true);
}

// libraryfolders.js' words for a folder, a bare name behind typeof (see libHolds).
function libFolderCell(n) {
  if (typeof libfProgramsCell === "function") return libfProgramsCell(n);
  return typeof module !== "undefined" && module.exports ? require("./libraryfolders.js").libfProgramsCell(n) : { text: "", gone: false };
}
function libFolderCount(n) {
  if (typeof libfCountPart === "function") return libfCountPart(n);
  return typeof module !== "undefined" && module.exports ? require("./libraryfolders.js").libfCountPart(n) : "";
}
function libFolderReach(names) {
  if (typeof libfReachPart === "function") return libfReachPart(names);
  return typeof module !== "undefined" && module.exports ? require("./libraryfolders.js").libfReachPart(names) : "";
}

// librarytools.js' row of a tool, a bare name behind typeof (see libHolds).
function libToolRow(e) {
  if (typeof libtRow === "function") return libtRow(e);
  return typeof module !== "undefined" && module.exports ? require("./librarytools.js").libtRow(e) : { sub: "", version: "", lines: [], actions: [] };
}

// librarytools.js' words for a project's tools, bare names behind typeof (see libHolds).
function libToolNeed(e) {
  const tool = e.tool && typeof e.tool === "object" ? e.tool : {};
  if (typeof libtNeed === "function") return libtNeed(tool, e.name);
  return typeof module !== "undefined" && module.exports ? require("./librarytools.js").libtNeed(tool, e.name) : null;
}
function libToolCount(n) {
  if (typeof libtCountPart === "function") return libtCountPart(n);
  return typeof module !== "undefined" && module.exports ? require("./librarytools.js").libtCountPart(n) : "";
}
function libToolReach(names) {
  if (typeof libtReachPart === "function") return libtReachPart(names);
  return typeof module !== "undefined" && module.exports ? require("./librarytools.js").libtReachPart(names) : "";
}

// libRowsFor: the rows of one table, in the entries' order.
//   entries: the /api/library entries; kind: "mcp" | "skill" | "plugin" | "folder" | "tool" | "app". A tool's row is libtRow's (its
//   state chip, versions, long lines and actions) with its From and On in. A folder's row is its path and its
//   program count (`path`, `programs`, `programsGone`) in place of where it came from and its version; Remove is its one action.
//   -> [{name, sub, subMono, chip, from, version, versionMono, versionMuted, on, onMuted, actions}]; an app's row also has `note`
//   (LIB_APP_TURN_ON), the words of its action, and no action buttons
function libRowsFor(entries, kind) {
  const list = Array.isArray(entries) ? entries : [];
  return list.filter((e) => e && typeof e === "object" && e.kind === kind && libStr(e.name) !== "").map((e) => {
    const shipped = e.origin === "shipped";
    const onIn = libList(e.on_in);
    let on = LIB_NO_PROJECT;
    let onMuted = true;
    if (e.every_box === true) { on = LIB_EVERY_BOX; onMuted = false; }
    else if (onIn.length) { on = onIn.join(", "); onMuted = false; }
    if (kind === "folder") {
      const programs = libFolderCell(e.programs);
      return { name: e.name, path: libStr(e.path), programs: programs.text, programsGone: programs.gone, on, onMuted, actions: ["remove"] };
    }
    if (kind === "tool") return Object.assign({ name: e.name, from: shipped ? LIB_FROM_SHIPPED : LIB_FROM_ADDED, on, onMuted }, libToolRow(e));
    let actions = [];
    // View: a skill's SKILL.md, a plugin's plugin.json (an optional file: the list says whether it is there, plugin.manifest).
    if (!shipped) actions = kind === "skill" || (kind === "plugin" && libPluginManifest(e)) ? ["view", "remove"] : ["remove"];
    // A plugin's chip says it has hooks (P25); a skill's (and an MCP row's) says it runs scripts; an app row has none.
    let chip = "";
    if (kind === "plugin") chip = libPluginChip(e);
    else if (kind !== "app") chip = libScriptChip(Number(e.scripts));
    const row = Object.assign({ name: e.name }, libRowSub(e), {
      chip, from: shipped ? LIB_FROM_SHIPPED : LIB_FROM_ADDED,
    }, libRowVersion(e), { on, onMuted, actions });
    // An app is read-only here: no View, no Remove (a catalog app is shipped, so `actions` is already empty); its action is words.
    if (kind === "app") row.note = LIB_APP_TURN_ON;
    return row;
  });
}

// libCount: the New session summary part, "library: 1 MCP server, 2 skills, 1 plugin" (a zero kind left out); "" when all are zero.
// Each argument is a count or the list of names it counts. plugins (P28), folders and tools are optional.
function libCount(mcp, skills, plugins, folders, tools) {
  const m = libN(mcp);
  const s = libN(skills);
  const g = libN(plugins);
  const parts = [];
  if (m > 0) parts.push(m + (m === 1 ? " MCP server" : " MCP servers"));
  if (s > 0) parts.push(s + (s === 1 ? " skill" : " skills"));
  if (g > 0) parts.push(g + (g === 1 ? " plugin" : " plugins"));
  const f = libN(folders);
  if (f > 0) parts.push(libFolderCount(f));
  const t = libN(tools);
  if (t > 0) parts.push(libToolCount(t));
  return parts.length ? "library: " + parts.join(", ") : "";
}

// libReachValue: the New session Library row, "MCP grafana · Skills pre-flight, terraform-review · Plugins deploy-tools"; "" when nothing
// is on (P29).
function libReachValue(mcp, skills, plugins, folders, tools) {
  const m = libList(mcp);
  const s = libList(skills);
  const g = libList(plugins);
  const parts = [];
  if (m.length) parts.push("MCP " + m.join(", "));
  if (s.length) parts.push("Skills " + s.join(", "));
  if (g.length) parts.push("Plugins " + g.join(", "));
  const f = libList(folders);
  if (f.length) parts.push(libFolderReach(f));
  const t = libList(tools);
  if (t.length) parts.push(libToolReach(t));
  return parts.join(" · ");
}

// libAttention: the amber count on the project page's read view.
function libAttention(n) {
  if (!(n > 0)) return "";
  return n === 1 ? "1 needs attention" : n + " need attention";
}

// libTokenHosts: the hosts the project's bound tokens reach on 443 (the meta's `hosts`), as spawnpreview.js' reachWebsites
// counts them: a token ticked in an unsaved draft is not in binding_hosts yet.
function libTokenHosts(p, tokensMeta) {
  const bound = libList(p.tokens);
  const out = [];
  for (const t of Array.isArray(tokensMeta) ? tokensMeta : []) {
    if (!t || !bound.includes(t.name)) continue;
    for (const h of Array.isArray(t.hosts) ? t.hosts : []) {
      if (h && libStr(h.host) !== "" && (!(Number(h.port) > 0) || Number(h.port) === 443)) out.push(h.host);
    }
  }
  return out;
}

// libNormHost: a host name as the server reads it (hostmatch.Normalize): ASCII lower case, one trailing dot dropped.
const libNormHost = (h) => libStr(h).replace(/\.$/, "").replace(/[A-Z]/g, (c) => c.toLowerCase());

// libEntryHost: the host of an entry that has an address, normalised as the server does, "" when it has none. The one place the
// entry's host is read for a token: libBearerProblem and libBearerHosts both use it.
function libEntryHost(entry) {
  const src = entry && typeof entry === "object" && entry.source && typeof entry.source === "object" ? entry.source : {};
  return libNormHost(libStr(src.host) || libUrlHost(src.url));
}

// libBearerProblem: what stops an entry that needs a token (auth "bearer") from loading: the token entry it names is gone (the line names
// it: {token}; an entry that names none gets the line without a name), or lists no
// way to send a token to the entry's host (443, not private; host names compare as the server's do, libNormHost). The project's own
// tokens and websites do not come into it: CuliBox reaches the server, not the box. null when nothing stops it. An entry with no host
// at all (the server never stores one) gets no problem: there is no host to name in "Add a token for <host> in Credentials".
function libBearerProblem(entry, tokensMeta) {
  const host = libEntryHost(entry);
  if (host === "") return null;
  const name = libStr(entry.token);
  const t = (Array.isArray(tokensMeta) ? tokensMeta : []).find((m) => m && m.name === name && name !== "");
  if (!t && name !== "") return { code: "credential", host, token: name, text: LIB_ADD_NAMED_TOKEN_FOR(name, host), action: LIB_CREDENTIALS_LINK };
  const lists = !!t && (Array.isArray(t.hosts) ? t.hosts : []).some((h) => h && libNormHost(h.host) === host && (!(Number(h.port) > 0) || Number(h.port) === 443) && h.private !== true);
  return lists ? null : { code: "credential", host, text: LIB_ADD_TOKEN_FOR(host), action: LIB_CREDENTIALS_LINK };
}

// libBearerHosts: the hosts CuliBox reaches for a box of this project: the ticked entries that need a token and would load (their
// token is there and lists the host, or a token it chose does), each host once. picks: [{kind, name, tokens?}] (the project's library list).
function libBearerHosts(picks, entries, tokensMeta) {
  const out = [];
  for (const p of Array.isArray(picks) ? picks : []) {
    const e = (Array.isArray(entries) ? entries : []).find((q) => q && q.kind === "mcp" && p && p.kind === "mcp" && q.name === p.name);
    if (!e || e.auth !== "bearer") continue;
    // A saved choice loads when one of its tokens may be sent to the host; without one, the entry's own token must.
    const chosen = libList(p.tokens);
    if (chosen.length ? !libTokenCands(e, {}, tokensMeta).some((n) => chosen.includes(n)) : libBearerProblem(e, tokensMeta) !== null) continue;
    const host = libEntryHost(e);
    if (host !== "" && !out.includes(host)) out.push(host);
  }
  return out;
}

// libPlainHost: a host name as Go's hostmatch.Normalize accepts it, in its normal form; "" for anything else (an IP literal, one label, a
// bad label, a numeric last label). libSendsBearerTo compares two of these, so it never matches what the server would refuse.
function libPlainHost(h) {
  const x = libStr(h).replace(/\.$/, "").replace(/[A-Z]/g, (c) => c.toLowerCase());
  if (x === "" || x.length > 253 || /[:[\]]/.test(x) || /^\d+\.\d+\.\d+\.\d+$/.test(x)) return "";
  const labels = x.split(".");
  if (labels.length < 2 || !labels.every((l) => /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(l))) return "";
  return /^[a-z]/.test(labels[labels.length - 1]) ? x : "";
}

// libSendsBearerTo: config.StaticToken.SendsBearerTo over a token's meta (the /api/meta static_tokens entry): one of its hosts names `host`
// exactly, on port 443 (an unset port is 443), and is not a private row. internal/testdata/sends-bearer-448.json feeds this and the Go rule
// the same rows.
function libSendsBearerTo(tokenMeta, host) {
  const want = libPlainHost(host);
  if (want === "" || !tokenMeta || typeof tokenMeta !== "object") return false;
  return (Array.isArray(tokenMeta.hosts) ? tokenMeta.hosts : []).some((h) => h && h.private !== true && (!(Number(h.port) > 0) || Number(h.port) === 443) && libPlainHost(h.host) === want);
}

// libTokenCands: the token names an entry's choice is made from, in the meta's order. A stdio entry: the project's bound tokens of the
// entry's provider. A bearer entry: every token that may be sent to its host (it need not be bound: the token never enters the box).
// Anything else has none.
//   draft  the project (libProblems' draft): `tokens` is what it binds
function libTokenCands(entry, draft, tokensMeta) {
  if (!entry || typeof entry !== "object" || entry.kind !== "mcp") return [];
  const meta = (Array.isArray(tokensMeta) ? tokensMeta : []).filter((t) => t && typeof t === "object" && libStr(t.name) !== "");
  if (entry.auth === "bearer") {
    const host = libEntryHost(entry);
    return host === "" ? [] : meta.filter((t) => libSendsBearerTo(t, host)).map((t) => t.name);
  }
  const provider = libStr(entry.provider);
  if (provider === "") return [];
  const bound = libList(draft && typeof draft === "object" ? draft.tokens : []);
  return meta.filter((t) => t.provider === provider && bound.includes(t.name) && libKindLeftOut(entry, t) === "").map((t) => t.name);
}

// libKindLeftOut (#460): the entry's reason for leaving out a token of this kind ("" when it does not). The entry's `leave_out` is
// [{kind, reason}] (a shipped entry's; /api/library); only an exact match of a token meta's non-empty `kind` counts, so the first kind
// (no `kind`) and a kind the entry does not name are never left out. Go: library.Needs.leaveOutReason.
function libKindLeftOut(entry, tokenMeta) {
  const kind = tokenMeta && typeof tokenMeta === "object" ? libStr(tokenMeta.kind) : "";
  if (kind === "" || !entry || !Array.isArray(entry.leave_out)) return "";
  const row = entry.leave_out.find((r) => r && typeof r === "object" && libStr(r.kind) === kind);
  return row ? libStr(row.reason) : "";
}

// libProblems: what stops a ticked entry from loading in a box of this project, as lines to draw under its tick. A line with
// an action has a button that fixes it; token_choice and token_stale have none (the tick group under the entry is the fix).
//   entry        an /api/library entry (an MCP server; a plugin has only the Websites line of each remote server's host; a tool has
//                the one line of its state, librarytools.js libtNeed, whatever the project)
//   draft        the project as the page has it (its view, or the form's draft): tokens (names), egress_allow, binding_hosts and
//                the credential fields accHoldsCredentials reads; plus `tokens_chosen`, the names chosen for this entry (an array; [] for none)
//   tokensMeta   /api/meta static_tokens: [{name, provider, label, hosts: [{host, port, private}]}]
//   entries      the Library's list, for a server that runs from a tool (libServerToolProblem): that line comes first
//   -> [] | [{code: "credential" | "token_choice" | "token_stale" | "token_kind" | "not_allowed", text, action?, host?, token?}]
//   token_kind (#460): a token of the project's is of a kind the entry leaves out; text is the entry's own reason. With a token, it sits
//   by that token's tick as a stale line does; without one, it is the entry's line, in place of "needs a token" (no candidate is left).
//   An entry that needs a token (auth "bearer") with no choice has one problem at most, {code: "credential", host, text, action: "Credentials"} (libBearerProblem):
//   text is the whole sentence (the phone shows it alone); the page draws it without its last word and then the action as the link.
//   token is set when the entry's own token entry is gone (LIB_ADD_NAMED_TOKEN_FOR), or on a token_stale line, which names the saved token.
//   With a choice, a saved name that is not a candidate is a token_stale line each; the others still load. All of them stale: with a
//   candidate the entry also asks for the choice (a token_choice line first, as Go's drop); with none it needs a token. The choice is the
//   candidates (libTokenCands).
function libProblems(entry, draft, tokensMeta, entries) {
  if (entry && typeof entry === "object" && entry.kind === "plugin") return libPluginProblems(entry, draft, tokensMeta);
  if (entry && typeof entry === "object" && entry.kind === "tool") {
    const need = libToolNeed(entry);
    return need ? [need] : [];
  }
  if (!entry || typeof entry !== "object" || entry.kind !== "mcp") return [];
  const tool = libServerToolProblem(entry, entries);
  const own = libServerProblems(entry, draft, tokensMeta);
  return tool ? [tool].concat(own) : own;
}

// libServerToolProblem: a server that runs from a tool (source.type "tool") is left out of a box with that tool, so the tool's state
// is the server's problem. null without the list, or when a box gets the tool. No action: the tool's own line has it.
function libServerToolProblem(entry, entries) {
  const src = entry.source && typeof entry.source === "object" ? entry.source : {};
  const name = src.type === "tool" ? libStr(src.tool) : "";
  const list = Array.isArray(entries) ? entries : [];
  if (name === "" || !list.length) return null;
  const tool = list.find((e) => e && e.kind === "tool" && e.name === name);
  if (!tool) return { code: "tool_gone", text: LIB_SERVER_TOOL_GONE(name) };
  // The Mac line names what is left out: the server.
  const need = libToolNeed(Object.assign({}, tool, { name: entry.name }));
  if (need) return need.code === "vm_not_shared" ? need : { code: need.code, text: LIB_SERVER_TOOL[need.code](name), muted: need.muted === true };
  // A tool a box gets, but not the server's program: the box leaves the server out too (library/compose_tool.go MCPTool.command).
  const info = tool.tool && typeof tool.tool === "object" ? tool.tool : {};
  const command = libStr(src.command);
  if (info.state !== "ready" || command === "" || libList(info.programs).includes(command)) return null;
  return { code: "tool_program", text: LIB_SERVER_TOOL_PROGRAM(name, command) };
}

// libServerProblems: libProblems' lines of an MCP server's own: its token and its website.
function libServerProblems(entry, draft, tokensMeta) {
  const p = draft && typeof draft === "object" ? draft : {};
  const src = entry.source && typeof entry.source === "object" ? entry.source : {};
  const saved = libList(p.tokens_chosen);
  if (entry.auth === "bearer") {
    if (saved.length === 0) {
      const bad = libBearerProblem(entry, tokensMeta);
      return bad ? [bad] : [];
    }
    const host = libEntryHost(entry);
    if (host === "") return [];
    const cands = libTokenCands(entry, p, tokensMeta);
    const stale = saved.filter((n) => !cands.includes(n)).map((n) => ({ code: "token_stale", token: n, text: LIB_TOKEN_STALE_LINE(n) }));
    if (stale.length < saved.length) return stale;
    // Every saved token is stale (Go: resolveBearer). Never a fall back to the default: with a token that may be sent the user chooses
    // again, with none they add one.
    if (cands.length === 0) return [{ code: "credential", host, text: LIB_ADD_TOKEN_FOR(host), action: LIB_CREDENTIALS_LINK }].concat(stale);
    return [{ code: "token_choice", host, text: LIB_BEARER_TOKEN_CHOICE(host) }].concat(stale);
  }
  const provider = libStr(entry.provider);
  if (provider !== "") {
    const label = libStr(entry.provider_label) || provider;
    const cands = libTokenCands(entry, p, tokensMeta);
    // #460: a bound token of a kind the entry leaves out (libKindLeftOut) is no candidate. With none left, the entry's own reason is
    // the line (Go: CodeTokenKind), in place of "needs a token", when a token was bound and left out.
    const metaOf = (n) => (Array.isArray(tokensMeta) ? tokensMeta : []).find((t) => t && t.name === n && t.provider === provider);
    const bound = libList(p.tokens);
    const firstOut = bound.map((n) => libKindLeftOut(entry, metaOf(n))).find((r) => r !== "") || "";
    const needs = firstOut !== "" && cands.length === 0 ? { code: "token_kind", text: firstOut } : { code: "credential", text: libNeedsToken(label), action: LIB_ACTION_CREDENTIAL };
    const choose = { code: "token_choice", text: LIB_TOKEN_CHOICE_PROBLEM(label) };
    // A saved name that is no candidate: left out by its kind (its own reason, by its tick) or no longer in the project.
    const stale = saved.filter((n) => !cands.includes(n)).map((n) => {
      const why = bound.includes(n) ? libKindLeftOut(entry, metaOf(n)) : "";
      return why !== "" ? { code: "token_kind", token: n, text: why } : { code: "token_stale", token: n, text: LIB_TOKEN_STALE_LINE(n) };
    });
    if (saved.length === 0) return cands.length === 0 ? [needs] : cands.length === 1 ? [] : [choose];
    // Some saved tokens still load: only the stale ones are told, and the rest start.
    if (stale.length < saved.length) return stale;
    // Every saved token is stale. Never a silent pick: with none to choose from the user adds one, else chooses again (Go drops it as
    // token_choice whatever the count). When a saved token was left out by its kind, its own line by its tick says so: not said twice.
    if (cands.length === 0) return needs.code === "token_kind" && stale.some((q) => q.code === "token_kind") ? stale : [needs].concat(stale);
    return [cands.length > 1 ? choose : { code: "token_choice", text: LIB_TOKEN_CHOOSE_ONE(label) }].concat(stale);
  }
  if (src.type === "url") {
    const bad = libWebsitesProblem(libStr(src.host) || libUrlHost(src.url), p, tokensMeta);
    return bad ? [bad] : [];
  }
  return [];
}

// libWebsitesProblem: the Websites line of a remote server's host (1a's: a url entry, and a plugin's remote server): null when the host is
// empty, the project holds no credential (nothing limits its websites), or the project reaches the host (its own list, a binding, or a
// bound token's host).
function libWebsitesProblem(host, p, tokensMeta) {
  if (host === "" || !libHolds(p)) return null;
  if (libListed(p, host) || libList(p.binding_hosts).includes(host) || libTokenHosts(p, tokensMeta).includes(host)) return null;
  return { code: "not_allowed", host, text: host + " is not in this project's websites, so a box cannot reach it.", action: LIB_ACTION_WEBSITES };
}

// libPluginProblems: what stops a ticked plugin from loading in a box of this project: one Websites line per distinct host of its remote
// servers (the list view's plugin.mcp: [{name, host?, left_out?}]), by the rule of a url entry. A server the engine already leaves out
// (left_out) never connects, so it makes no Websites line; a plugin has no token to choose or add.
function libPluginProblems(entry, draft, tokensMeta) {
  const p = draft && typeof draft === "object" ? draft : {};
  const pl = entry.plugin && typeof entry.plugin === "object" ? entry.plugin : {};
  const out = [];
  for (const s of Array.isArray(pl.mcp) ? pl.mcp : []) {
    if (!s || typeof s !== "object" || libStr(s.left_out) !== "") continue;
    const bad = libWebsitesProblem(libStr(s.host), p, tokensMeta);
    if (bad && !out.some((q) => q.host === bad.host)) out.push(bad);
  }
  return out;
}

// libTokenGroup: the tick group of a ticked MCP entry, the one the project page (pfv-library.js) and the phone editor (app.js) draw, so the
// two cannot differ. null when there is nothing to choose: fewer than two candidates and no saved token gone stale.
//   draft  as libProblems': `tokens` (bound) and `tokens_chosen` (saved for this entry)
//   -> null | {rows: [name], on: [name], bearer, stale: [{code: "token_stale", token, text}], last}
//   rows: the candidates in their order, then the saved names that are no longer one (ticked, each with its stale line).
//   on: what is ticked as things stand: the saved names; for a bearer entry with none saved, its own token (the default it uses).
//   last: a bearer entry's only ticked name, whose tick stays (LIB_LAST_TOKEN_REASON); "" for none.
function libTokenGroup(entry, draft, tokensMeta) {
  if (!entry || typeof entry !== "object" || entry.kind !== "mcp") return null;
  const p = draft && typeof draft === "object" ? draft : {};
  const saved = libList(p.tokens_chosen);
  const cands = libTokenCands(entry, p, tokensMeta);
  // A saved name that is no candidate keeps its row, ticked, with its line: no longer in the project, or left out by its kind (#460).
  const stale = libProblems(entry, p, tokensMeta).filter((q) => (q.code === "token_stale" || q.code === "token_kind") && libStr(q.token) !== "");
  if (cands.length < 2 && !stale.length) return null;
  const bearer = entry.auth === "bearer";
  const dflt = bearer && typeof entry.token === "string" && cands.includes(entry.token) ? [entry.token] : [];
  const on = saved.length ? saved : dflt;
  return { rows: cands.concat(saved.filter((n) => !cands.includes(n))), on, bearer, stale, last: bearer && on.length === 1 ? on[0] : "" };
}

// libTokenOff: why the tick of `name` in a group (libTokenGroup's) cannot change, "" when it can: a bearer entry's last tick
// (LIB_LAST_TOKEN_REASON), or an unticked box once LIB_MAX_TOKENS are ticked (LIB_TOKEN_CAP_REASON; a stale saved name counts, as the
// server counts every saved name). The project page and the phone editor both draw it.
function libTokenOff(group, name) {
  if (!group || typeof group !== "object") return "";
  if (group.last === name) return LIB_LAST_TOKEN_REASON;
  if (!group.on.includes(name) && group.on.length >= LIB_MAX_TOKENS) return LIB_TOKEN_CAP_REASON;
  return "";
}

// libTokenNext: the choice to save after the tick of `name` is set to `checked` in a group (libTokenGroup's), in the order drawn; null saves no
// choice (a stdio entry with nothing ticked). A bearer entry whose list is back to its own token alone, with no choice saved when the editor
// opened (hadChoice false), saves none either: [default] would make the grant a chosen one and mark the page changed with nothing different
// on it. A choice saved before stays, as the user's own.
function libTokenNext(entry, group, name, checked, hadChoice) {
  // A tick past LIB_MAX_TOKENS (its box is off, libTokenOff) leaves the choice as it was.
  if (checked && !group.on.includes(name) && group.on.length >= LIB_MAX_TOKENS) return group.on.slice();
  const next = group.rows.filter((x) => (x === name ? checked : group.on.includes(x)));
  const dflt = group.bearer && !hadChoice && next.length === 1 && next[0] === entry.token;
  return next.length && !dflt ? next : null;
}

// libPhoneProblemText: the shorter words the phone editor shows (no action buttons there).
function libPhoneProblemText(p) {
  if (!p || typeof p !== "object") return "";
  if (p.code === "not_allowed") return libStr(p.host) + " is not in this project's websites.";
  return libStr(p.text);
}

// libTokenStep: what step 2 of the add dialog shows for an MCP server that asks for a token (the check's auth is "bearer"). The server
// lists the token entries that may be sent to the host (res.tokens: [{name, label}], fixed at check time).
//   one choice   -> pick is it and canAdd is true (the select opens with it chosen)
//   several      -> pick is "" and canAdd is false until one is chosen
//   none         -> line is the "Add a token" sentence, canAdd is false
//   -> {rows: [{label, value}] (the plain rows above the Token row; no Websites row: the box does not connect to the server),
//       lead, note (the muted line: only when there is a token to send), line, need, choices: [{name, label}], pick, canAdd}
function libTokenStep(res) {
  const r = res && typeof res === "object" ? res : {};
  const host = libStr(r.host);
  const choices = (Array.isArray(r.tokens) ? r.tokens : [])
    .filter((t) => t && typeof t === "object" && typeof t.name === "string" && t.name !== "")
    .map((t) => ({ name: t.name, label: libStr(t.label) }));
  const pick = choices.length === 1 ? choices[0].name : "";
  return {
    rows: [{ label: "Kind", value: "MCP server" }],
    lead: LIB_ASKS_TOKEN,
    note: choices.length ? LIB_TOKEN_STAYS : "",
    line: choices.length ? LIB_SENDS_TOKEN(host) : LIB_ADD_TOKEN_FOR(host),
    need: choices.length ? "" : LIB_ADD_TOKEN_LEAD(host), // the amber line's text before the "Credentials" link
    choices, pick, canAdd: pick !== "",
  };
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    LIB_PICK_KINDS, libTokenStep, LIB_ASKS_TOKEN, LIB_TOKEN_STAYS, LIB_SENDS_TOKEN, LIB_ADD_TOKEN_LEAD, LIB_CREDENTIALS_LINK, LIB_ADD_TOKEN_FOR,
    libEntryHost, LIB_ADD_NAMED_TOKEN_LEAD, LIB_ADD_NAMED_TOKEN_FOR, libBearerProblem, libBearerHosts, libThrough, libRowsFor, LIB_APP_TURN_ON, libRowVersion, libScriptChip, libPluginChip, libPluginManifest, libCount, libReachValue, libProblems, libAttention, libPhoneProblemText,
    LIB_TOKEN_LABEL, LIB_TOKEN_ONE, LIB_TOKEN_CHOICE_PROBLEM, LIB_TOKEN_CHOOSE_ONE, LIB_BEARER_TOKEN_CHOICE, LIB_TOKEN_STALE_LINE, LIB_LAST_TOKEN_REASON, LIB_MAX_TOKENS, LIB_TOKEN_CAP_REASON, libTokenOff, LIB_CHOOSE_TOKENS, libSendsBearerTo, libTokenCands, libKindLeftOut, libTokenGroup, libTokenNext,
  };
}
