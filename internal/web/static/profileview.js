"use strict";

// The profile page's read view as data (spec 5.2-5.4, 5.6): the header, the note
// and one block per question "what will this agent be able to do?". Pure: no
// DOM, no fetch, and no page state read (only the helpers it depends on read their
// own: shortPath reads window.HOME_DIR), so the page script only has to draw it.
// Everything about Cloud and tokens, Also reachable and Network is reachModel's
// (spawnpreview.js), the one builder New session shares, so no wording of those
// blocks is invented here; the rest is the approved design's. Every top-level name is pfv/PFV_ prefixed:
// the page scripts share one scope. Classic script: reachModel, shortPath and the
// not-home words are browser globals; under node they are required.

// pfvPerm: spawnform.js's Permission mode rules (shared with New session). Its functions and consts are page globals (a classic
// script's const is in the shared scope, not on globalThis); under node they are required.
function pfvPerm() {
  return typeof PERM_MODE_KEY !== "undefined"
    ? { PERM_MODE_KEY, CRIT_RM_KEY, CRIT_RM_COPY, PERM_MODE_ARGS_LINE, permModeLabel, permModeLine, permModeUnsetAsks, legacyBypassKeyFromDefs, legacyKeysOwnedByEnum, optionDefApplies, effectiveMode, effectiveBypass, BYPASS_MODE, isLegacyBypassDef }
    : require("./spawnform.js");
}

function pfvDep(name, file) {
  return typeof globalThis[name] === "function" ? globalThis[name] : require(file)[name];
}

const PFV_CONFIG_NOTE = "Defined in config.json. Duplicate it to change it.";
// Q2: the Library block when nothing is turned on (rule R12: the one place this word lives).
const PFV_LIB_NOTHING_ON = "Nothing turned on";
// #485: a Host project's Library block: the line it always shows, and what stands beside every kind but Skills.
const PFV_LIB_HOST_RISK = "On Host nothing contains a skill: what it makes the agent run, runs as you.";
const PFV_LIB_BOX_SESSIONS = "box sessions only";
// P1: the Library block's read-view row for plugins, after the MCP and Skills rows.
const PFV_LIB_PLUGINS = "Plugins";
// The Desk button block's help line (Desk's page only); its control is desk.js'.
const PFV_DESK_BTN_HELP = "What one click on the Desk button starts: Desk, unless you pick another project.";
const PFV_MISSING = "Not found in Credentials";
// The options the Agent block shows; any other option that is set is Advanced.
// Kept in step with profileedit.js PFE_AGENT_OPTIONS (the keys the Agent block's form owns); a test pins that they agree.
const PFV_AGENT_OPTIONS = ["model", "effort", "effortLevel", "permission_mode", "skip_critical_rm_prompt"];
const PFV_HOST_SCOPE = "Read and write, like anything else you own";

const pfvText = (v) => (typeof v === "string" ? v.trim() : "");
const pfvList = (v) => (Array.isArray(v) ? v.filter((x) => typeof x === "string" && x !== "") : []);
const pfvBinName = (p) => String(p || "").split("/").filter(Boolean).pop() || "";
// An option counts as set when a bool is on or an enum has a value.
const pfvSet = (v) => v === true || (typeof v === "string" && v.trim() !== "");
const pfvRow = (kind, name, over) => Object.assign({ kind, name, sub: "", scope: "", tag: "", missing: false }, over);

// pfvTierOf: the tier the profile runs under, as the page shows it and as every save writes it. The stored
// profile's own runtime when it names "box" or "host" (the document the PUT is checked against by revision);
// only a profile that stores none takes the resolved tier, the list view's runtime (the instance default, else
// box). The list row can be stale (a failed list refetch after a save, a refetch that lands before the profile
// does), and a stale row must neither misdraw the page nor change where the profile runs on a save with no host
// confirm. Not the effective tier: without a box layer a boxed profile is still a boxed profile, it just cannot
// start (that is what the Folder block says).
function pfvTierOf(view, doc) {
  const v = view && typeof view === "object" ? view : {};
  const d = doc && typeof doc === "object" ? doc : {};
  if (d.runtime === "box" || d.runtime === "host") return d.runtime;
  return v.runtime === "host" ? "host" : "box";
}

// pfvField: a value the list view and the stored profile both carry. The view
// wins (it is what New session reads); the stored profile is the fallback.
function pfvField(view, doc, key) {
  return view[key] !== undefined && view[key] !== null ? view[key] : doc[key];
}

// pfvOptions: the profile's option defaults as {key: value}: the stored profile's
// map, else what the list view's options carry.
function pfvOptions(view, doc) {
  if (doc.options && typeof doc.options === "object" && !Array.isArray(doc.options)) return doc.options;
  const out = {};
  for (const o of Array.isArray(view.options) ? view.options : []) if (o && typeof o.key === "string") out[o.key] = o.value;
  return out;
}

// pfvAdvancedItems: what the Advanced settings hold that is not at their default,
// one row per setting. The starting environment counts on any tier (a box does not use it; the value is kept for when the
// project runs on Host). Environment variables are listed by name, never by value. tier is accepted for the callers that pass
// it and gates nothing.
function pfvAdvancedItems(doc, tier, defs, bin) {
  const d = doc && typeof doc === "object" ? doc : {};
  const rows = [];
  if (typeof d.base === "string" && d.base !== "" && d.base !== "inherit") {
    rows.push(pfvRow("Starting environment", d.base, { scope: d.base === "clean" ? "No secrets" : d.base === "login" ? "Source profile" : "" }));
  }
  const args = pfvList(d.args);
  if (args.length) rows.push(pfvRow("Arguments", args.join(" ")));
  const env = d.env && typeof d.env === "object" && !Array.isArray(d.env) ? Object.keys(d.env).sort() : [];
  if (env.length) rows.push(pfvRow("Environment", env.join(", ")));
  const secrets = pfvList(d.secrets);
  if (secrets.length) rows.push(pfvRow("Secrets", secrets.join(", ")));
  if (d.replyable === true) rows.push(pfvRow("Replies", "Allow replies by default"));
  if (d.imports_off === true) rows.push(pfvRow("Files", "CLAUDE.md imports", { scope: "Not given to the box" }));
  const opts = d.options && typeof d.options === "object" && !Array.isArray(d.options) ? d.options : {};
  // The older bypass bool is the Permission mode control's now (Agent block), whatever it holds.
  const owned = pfvPerm().legacyKeysOwnedByEnum(defs, typeof bin === "string" ? bin : pfvText(d.bin));
  for (const key of Object.keys(opts)) {
    if (PFV_AGENT_OPTIONS.includes(key) || owned.includes(key) || !pfvSet(opts[key])) continue;
    const def = (Array.isArray(defs) ? defs : []).find((x) => x && x.key === key);
    rows.push(pfvRow((def && def.label) || key, opts[key] === true ? "On" : String(opts[key])));
  }
  return rows;
}

// pfvAdvancedCount: how many Advanced settings are not at their default. tier is
// accepted for the callers that pass it and decides nothing: a stored starting
// environment counts on any tier.
function pfvAdvancedCount(doc, tier, defs) {
  return pfvAdvancedItems(doc, tier, defs || []).length;
}

// pfvBound: the list view says the profile holds a credential binding (the server's rule over the fields ProfileView carries:
// AWS inline, aws_connections, github owners, tokens).
function pfvBound(view) {
  return pfvList(view.aws_connections).length > 0 || !!view.aws_inline || pfvList(view.github_owners).length > 0 || pfvList(view.tokens).length > 0;
}

// pfvPosture: the network posture the profile has, for reachModel. The list
// view reports none for a boxed profile on a machine with no box layer, but the
// posture it will have once boxes exist is fixed by the profile alone (with a box
// layer every boxed spawn has egress: bound means an allowlist unless egress_open,
// unbound means open), so the block still reads from the builder.
function pfvPosture(view, doc, tier) {
  if (tier !== "box") return "";
  if (view.network === "allowlist" || view.network === "open") return view.network;
  return pfvBound(view) && doc.egress_open !== true ? "allowlist" : "open";
}

// pfvGithubLogins: how each GitHub owner of the stored profile signs in, {owner: "app:<name>" | "token:<name>"}, for
// reachModel's missing mark. ProfileView carries no App or token name, so it comes from the stored profile (names only).
function pfvGithubLogins(doc) {
  const gh = doc && typeof doc.github === "object" && doc.github ? doc.github : null;
  const out = {};
  for (const o of gh && Array.isArray(gh.owners) ? gh.owners : []) {
    if (!o || typeof o !== "object" || pfvText(o.owner) === "") continue;
    if (pfvText(o.token) !== "") out[o.owner] = "token:" + o.token;
    else if (pfvText(o.app) !== "") out[o.owner] = "app:" + o.app;
  }
  return out;
}

// pfvUnavailable: the two lines a box tier profile shows when there is no box
// layer. reason is /api/meta's box_unavailable_reason, already a clause
// ("Docker is not installed", "run `agent-box doctor` for details"). refused says
// a session of this profile is refused without a box (pfvReadView works it out): it
// asks for box, or it holds a readable folder or a private copy, which a session on
// this machine refuses. Then the line says so. A profile that asks for nothing and
// holds neither only RESOLVES to box: with no box layer such a session runs on this
// machine, with no container, so the line says that instead (internal/session runtimeFor).
// next: /api/meta's box_next_step, the server's one sentence for what to do now (absent or "" on an older
// server). A refused session says it in place of the "can't start until" tail; shown as it comes, backticks and all.
function pfvUnavailable(reason, refused, next) {
  const r = pfvText(reason);
  const m = /^(Docker|colima) is not installed$/i.exec(r);
  let consequence;
  const n = pfvText(next);
  if (refused && n) consequence = n;
  else if (refused) consequence = "Sessions of this project can't start until " + (m ? m[1] + " is installed" : "boxes are available") + ".";
  else consequence = (m ? "Until it is" : "Until boxes are available") + ", sessions start on this machine, uncontained.";
  return {
    line: "Boxes are unavailable on this machine" + (r ? ": " + r : "") + ".",
    consequence,
  };
}

// pfvDaemonRefuses: the daemon reason (/api/meta box_daemon_reason) is one the box layer's Prepare refuses every
// boxed session for. Any other (the doctor pointer) is not refused there: the spawn's own docker calls may still work.
function pfvDaemonRefuses(daemon) {
  return /^(Docker is not running|no permission to use Docker|Docker Desktop is not supported on Linux)$/.test(pfvText(daemon));
}

// pfvRefusedWithoutBox: a session of this profile is refused when there is no box layer. It asks for box: the stored profile's
// own tier comes first (doc, {} for a caller with no stored profile); only a profile that stores none takes what the instance's
// default_runtime asks (the list row's runtime_asked: runtime is the resolved tier, which ends in box when nobody said anything,
// so it cannot tell the two apart). Or it holds a readable folder or a private copy (copy, the caller's word for it): those are
// refused on this machine, and a profile that names no tier can hold them (the server saves it, because its default resolves
// to box), so such a session is refused rather than started uncontained. The read view and the New session dialog both ask it.
function pfvRefusedWithoutBox(view, doc, copy) {
  const v = view && typeof view === "object" ? view : {};
  const d = doc && typeof doc === "object" ? doc : {};
  const stored = d.runtime === "box" || d.runtime === "host";
  const asksBox = stored ? d.runtime === "box" : v.runtime_asked === "box";
  return asksBox || copy === true || pfvList(pfvField(v, d, "context_paths")).length > 0;
}

function pfvAgentParts(view, doc) {
  const o = pfvOptions(view, doc);
  const claude = view.claude === true;
  const bin = pfvBinName(pfvField(view, doc, "bin"));
  return { claude, bin, model: pfvText(o.model), effort: pfvText(o.effort) || pfvText(o.effortLevel) };
}

function pfvAgentModeRows(view, doc, defs, bin) {
  const sf = pfvPerm();
  const list = Array.isArray(defs) ? defs : [];
  const has = (key) => list.find((d) => d && d.key === key && sf.optionDefApplies(d, bin));
  const o = pfvOptions(view, doc);
  const rows = [];
  if (has(sf.PERM_MODE_KEY)) {
    const legacy = sf.legacyBypassKeyFromDefs(list, o, bin);
    const mode = sf.effectiveMode(o, legacy);
    if (mode !== "") {
      const via = !o[sf.PERM_MODE_KEY] ? list.find((d) => d && d.key === legacy) : null;
      const sub = [sf.permModeLine(mode), via ? sf.CRIT_RM_COPY.legacy(via.label || via.key) : ""].filter(Boolean).join(" ");
      rows.push(pfvRow("Mode", sf.permModeLabel(mode), { sub }));
    } else if (!o[sf.PERM_MODE_KEY]) {
      // The enum does not own the older bool (it cannot say Bypass), but a true one still runs Bypass: say so beside its Advanced row.
      const owned = sf.legacyKeysOwnedByEnum(list, bin);
      const un = list.find((d) => sf.isLegacyBypassDef(d) && sf.optionDefApplies(d, bin) && !owned.includes(d.key) && o[d.key] === true);
      if (un) {
        const sub = [sf.permModeLine(sf.BYPASS_MODE), sf.CRIT_RM_COPY.legacy(un.label || un.key)].join(" ");
        rows.push(pfvRow("Mode", sf.permModeLabel(sf.BYPASS_MODE), { sub }));
      }
    }
  }
  const crit = has(sf.CRIT_RM_KEY);
  if (crit && o[sf.CRIT_RM_KEY] === true) rows.push(pfvRow("Option", crit.label || sf.CRIT_RM_KEY));
  return rows;
}

const PFV_HOST_LOGIN = "Signs in on Host with your Claude login (~/.claude).";

// pfvHostToken: once this machine's Claude login has ended or was refused (acctHostLoginGone), a Host session on default runs on default's box token, unless the
// project has a Claude secret or folder of its own. "token" | "locked" (store locked), or "" when Host uses the login. acct is default's list entry.
function pfvHostToken(view, acct) {
  if (!acct || !pfvDep("acctHostLoginGone", "./accounts.js")(acct) || pfvDep("hostLoginIsOwn", "./boxlogin.js")(view)) return "";
  return pfvDep("boxLoginDefaultToken", "./boxlogin.js")([acct]);
}

// pfvAccountLoginTail: the words after a named account's name, from its login_state (the reach box and the account row say the same).
function pfvAccountLoginTail(st) {
  if (st === "token" || st === "token_unavailable") return " (setup-token)";
  if (st === "token_locked") return " (setup-token, store locked)";
  if (st === "token_missing") return " (token not found)";
  if (st === "logged_in") return " (Host only)";
  return " (no login yet)";
}
// pfvAgentLogin: the Agent block's second line, and whether it offers the token paste. A profile on the default account signs in
// with ~/.claude on Host (or with the box token, pfvHostToken); in a box it never does (a box cannot read it), so a Box profile
// says what its next box session uses (boxLogin, boxlogin.js' one rule: {account, state}) and offers the paste only where there is no token. A profile pinned to a
// named account says what that account's login is, from the account list.
function pfvAgentLogin(acct, host, accounts, boxLogin, view) {
  if (acct && acct !== "default") {
    const a = (Array.isArray(accounts) ? accounts : []).find((x) => !!x && x.name === acct);
    if (!a) return { line: "Signs in with the " + acct + " account", tokenAction: false };
    const tail = pfvAccountLoginTail(a.login_state);
    return { line: "Signs in with the " + acct + " account" + tail, tokenAction: false };
  }
  const mine = (Array.isArray(accounts) ? accounts : []).find((x) => !!x && x.name === "default");
  const token = pfvHostToken(view, mine);
  const onToken = "the box token" + (token === "locked" ? " once the store is unlocked" : "") + ": your Claude login (~/.claude) " + (token ? pfvDep("acctHostLoginGone", "./accounts.js")(mine) : "") + ".";
  if (host) return { line: token ? "Signs in with " + onToken : "Signs in with the default Claude login (~/.claude)", tokenAction: false };
  const onHost = token ? "Signs in on Host with " + onToken : PFV_HOST_LOGIN;
  const bl = boxLogin && typeof boxLogin === "object" ? boxLogin : {};
  const via = bl.account === "default" ? "" : bl.account;
  if (bl.state === "none") return { line: onHost + " In a box: no token yet; the box asks you to log in, and that login stays in that box.", tokenAction: true };
  if (bl.state === "token") {
    const what = via ? "the " + via + " account's setup-token, your last pick in New session."
      : pfvDep("boxLoginNamesSecret", "./boxlogin.js")(view) ? "the Claude token from this project's secrets."
      : pfvDep("boxLoginUsesDefaultToken", "./boxlogin.js")(view, accounts) ? "the default account's setup-token." : "";
    // With the accounts not read, nothing says whose token it is.
    return { line: what ? onHost + " In a box: " + what : onHost, tokenAction: false };
  }
  if (bl.state === "locked") return { line: onHost + " In a box: its setup-token, once the store is unlocked.", tokenAction: false };
  return { line: onHost, tokenAction: false };
}

function pfvAgentBlock(view, doc, a, edit, defs, host, accounts, boxLogin) {
  const withParts = [a.model || (a.claude ? "its default model" : ""), a.effort ? a.effort + " effort" : ""].filter(Boolean);
  const main = (a.claude ? "Claude Code" : a.bin || "agent") + (withParts.length ? " with " + withParts.join(", ") : "");
  if (!a.claude) return { id: "agent", label: "Agent", lines: [main], rows: [], edit, add: "", count: 0, note: "" };
  const login = pfvAgentLogin(pfvDep("acctCanonical", "./accounts.js")(pfvText(pfvField(view, doc, "account")), accounts), host, accounts, boxLogin, view);
  const bin = pfvText(pfvField(view, doc, "bin")) || a.bin;
  let rows = pfvAgentModeRows(view, doc, defs, bin);
  if (pfvPerm().effectiveBypass(view, pfvOptions(view, doc))) { // never a milder mode than the one it runs in, as in More settings
    const p = pfvPermRow(view, doc, defs, bin, rows.find((r) => r.kind === "Mode"));
    rows = [pfvRow("Mode", p.name, { sub: p.sub })].concat(rows.filter((r) => r.kind !== "Mode"));
  }
  const b = { id: "agent", label: "Agent", lines: [main, login.line], rows, edit, add: "", count: rows.length, note: "" };
  if (login.tokenAction) b.tokenAction = true;
  return b;
}

// pfvWorkspaceBlock: the folder the sessions work in. A private copy lists the folder it copies, where the copy lives, and says
// how much work did not come home (notHome).
function pfvWorkspaceBlock(view, doc, host, edit) {
  const short = pfvDep("shortPath", "./fsops.js");
  const cwd = pfvText(pfvField(view, doc, "default_cwd"));
  const cloneOf = host ? "" : pfvText(pfvField(view, doc, "clone_of"));
  const rows = [];
  let notHome = null;
  if (cloneOf) {
    const auto = view.auto_return === true;
    rows.push(pfvRow("Folder", "Private copy of " + short(cloneOf), {
      sub: auto ? "Its branches come home as box/<branch>, automatically" : "Its work stays in the copy until you bring it home (auto-return is off)",
      scope: "Untouched until work comes home",
    }));
    // The merge switch (#370): its line when on, then the last result (the merge, or why not). Toasts can be missed, so this is
    // the record to read. Text only: the branch and the paths came from a box.
    const mergeNote = pfvDep("mergeHomeLine", "./workhome.js")(view.merge_home);
    if (mergeNote) {
      const last = view.not_home && view.not_home.merge;
      const when = (at) => { const d = new Date(at); return Number.isNaN(d.getTime()) ? String(at || "") : d.toLocaleString(); };
      // A refusal whose reason has a panel carries its target: the row draws Review for it (#424).
      const target = pfvDep("mergeHomeTarget", "./workhome.js")(last, view.name || doc.name || "", view);
      rows.push(pfvRow("Merge", mergeNote, { sub: pfvDep("mergeLastLine", "./workhome.js")(last, when), soft: true, home: target ? { label: "Review", state: target.state, ctx: target.ctx } : undefined }));
    }
    const share = pfvList(pfvField(view, doc, "clone_share"));
    if (cwd) rows.push(pfvRow("Copy", short(cwd), { sub: share.length ? "Shares " + share.join(", ") + " from the original, read only" : "", scope: "Read and write" }));
    // Work that did not come home is one line of the project page (pfvReadView's came block); the Came home page has the branches.
    const label = pfvDep("notHomeLine", "./workhome.js")(view.not_home);
    if (label) notHome = { label, title: pfvDep("notHomeTitle", "./workhome.js")(view.not_home) };
  } else if (host) {
    rows.push(pfvRow("Folder", cwd ? short(cwd) : "No default folder", { sub: cwd ? "Sessions start here" : "Picked in New session", scope: PFV_HOST_SCOPE }));
  } else {
    rows.push(pfvRow("Folder", cwd ? short(cwd) : "No default folder", {
      sub: cwd ? "Edits the folder directly, not a private copy" : "Picked in New session", scope: "Read and write",
    }));
  }
  // Files a session handed back that are flagged for review (#346): the count, and what the link opens.
  const flagged = view.flagged > 0
    ? { text: pfvDep("handbackCountText", "./handbackmodel.js")(view.flagged), sel: pfvDep("handbackProfileSel", "./handbackmodel.js")(view) }
    : null;
  return { id: "workspace", label: "Workspace", lines: [], rows, edit, add: "", count: rows.length, note: "", notHome, flagged };
}

// pfvBoxStatus: what the Folder block says about boxes on this machine, after "New session opens on". host: the project is saved as
// Host (its sessions do not need a box, so the reason is said quietly). unavailable: there is no box layer (reason: /api/meta's
// box_unavailable_reason). refused: a session of this project is refused without a box layer (pfvRefusedWithoutBox). daemon:
// /api/meta's box_daemon_reason (#154), why a box layer that exists cannot be used right now ("" when it can, never given while there
// is no layer). next: /api/meta's box_next_step, the line a refused box project says in place of "can't start until ...".
// -> {lines, error}: error says the first line is the red one.
function pfvBoxStatus(host, unavailable, reason, refused, daemon, next) {
  const u = pfvUnavailable(reason, refused, next);
  const dline = daemon ? "Boxes can't start right now: " + daemon + "." : "";
  // Quiet, like the no-layer reason below: this project does not need a box.
  if (daemon && host) return { lines: [dline], error: false };
  if (daemon) {
    // The two named reasons refuse every session of a box project (the layer's Prepare). Any other (the doctor pointer) is not
    // refused there: the spawn's own docker calls may still work.
    const refusing = pfvDaemonRefuses(daemon);
    const step = refusing ? pfvText(next) : "";
    return { lines: [dline, refusing ? step || "Sessions of this project can't start until that is fixed." : "Sessions of this project may fail to start."], error: true };
  }
  if (host) return { lines: unavailable ? [u.line] : [], error: false };
  if (unavailable) return { lines: [u.line, u.consequence], error: true };
  return { lines: [], error: false };
}

// pfvOpensOnText: the words after "New session opens on: " in the Folder block: where New session opens for this project, by the one
// preselect rule (tierOpensOn). git: the folder check's answer for the project's folder ({repo, worktree, inside}, pfvFolderCheck on
// the page), null while there is none or for a folder that is not git. cloneUnavailable: /api/meta's reason private copies are off
// ("" when they work), which tierOpensOn weighs as the cards do.
function pfvOpensOnText(view, doc, tier, git, cloneUnavailable) {
  const p = {
    runtime: tier,
    clone_of: pfvText(pfvField(view, doc, "clone_of")),
    default_cwd: pfvText(pfvField(view, doc, "default_cwd")),
    host_drops: view.host_drops,
    host_guardrail: view.host_guardrail,
    host_block: view.host_block,
    saved_tier_unknown: view.saved_tier_unknown,
  };
  const home = (typeof window !== "undefined" && window.HOME_DIR) || "";
  const key = pfvDep("tierOpensOn", "./tierpick.js")({ profile: p, cwd: p.clone_of || p.default_cwd, home, git: git || null, cloneUnavailable: pfvText(cloneUnavailable) });
  return pfvDep("tierOpensOnText", "./tierpick.js")(key);
}

// pfvStaysHost: the project is saved as Host and New session opens it there: it holds its credentials on Host, where no list limits
// them. False for one that names no tier (its first credential moves it to Box), for one something keeps off Host (pfHostLock) and
// for one whose saved tier is not known (saved_tier_unknown, tierPreselect).
function pfvStaysHost(view, doc) {
  return !!doc && doc.runtime === "host" && !(view && view.saved_tier_unknown) && pfvDep("pfHostLock", "./profileform.js")(view).length === 0;
}

// pfvWebsitesLine: the Access block's Websites row (spec §8), over a ProfileView (or the stored profile): what a box of the project
// reaches. With no credentials the box reaches any public website; once it holds them, the built-in list plus the project's own
// websites; egress_open lifts the list. host (pfvStaysHost): nothing limits it, with credentials or without, so no list is named.
function pfvWebsitesLine(view, host) {
  if (host === true) return "Any public website";
  const v = view && typeof view === "object" ? view : {};
  const bound = pfvBound(v) || (v.aws !== null && typeof v.aws === "object") || (v.github !== null && typeof v.github === "object");
  if (!bound) return "Any public website (a list starts once it holds credentials)";
  // egress_open on the stored profile; network "open" on a bound list row is the same posture, as the server reports it.
  if (v.egress_open === true || v.network === "open") return "any public website";
  const more = pfvList(v.egress_allow);
  return "the built-in list" + (more.length ? " + " + more.length + " more: " + more.join(", ") : "");
}

// pfvLoginParts: the Claude login block's one line (spec §8: one line for both tiers) and whether it offers the token paste (#384).
// acct is the account New session signs this project in with: its entry in GET /api/accounts ({name, login_state}), or for the
// default login (~/.claude on Host) the default entry or null. A box never reads ~/.claude: the default login says what a box
// gets (box_claude_credential: the project's own secrets, else default's token), and offers the paste when that is nothing.
function pfvLoginParts(view, acct) {
  const v = view && typeof view === "object" ? view : {};
  if (acct && typeof acct.name === "string" && acct.name !== "" && acct.name !== "default") {
    const n = acct.name;
    const st = acct.login_state;
    if (st === "token" || st === "token_unavailable") return { text: n + " (token) · works on Host and in a box", paste: false };
    if (st === "token_locked") return { text: n + " (token, store locked) · works on Host and in a box once the store is unlocked", paste: false };
    if (st === "token_missing") return { text: n + " (token not found) · a box has no login", paste: false };
    if (st === "logged_in") return { text: n + " · its login on Host; a box has no login", paste: false };
    // Not read yet (the account list has not answered): the bare name, claiming nothing.
    if (st === undefined) return { text: n, paste: false };
    return { text: n + " (no login yet)", paste: false };
  }
  const named = pfvDep("boxLoginNamesSecret", "./boxlogin.js")(v);
  const token = pfvHostToken(v, acct);
  const host = "default · " + (!token ? "your login on Host" : "Host uses the box token" + (token === "locked" ? " once the store is unlocked" : ""));
  const cred = v.box_claude_credential;
  if (cred === "yes") {
    const from = named ? "the token from this project's secrets"
      : pfvDep("boxLoginUsesDefaultToken", "./boxlogin.js")(v, [acct]) ? "the default account's setup-token" : "";
    return { text: from ? host + "; a box uses " + from : host, paste: false };
  }
  if (cred === "locked") return { text: host + "; a box uses its token once the store is unlocked", paste: false };
  if (cred === "no") return { text: host + "; a box has no login", paste: true };
  return { text: host, paste: false };
}

// pfvLoginLine: the line as text, the paste link's words included.
function pfvLoginLine(view, acct) {
  const p = pfvLoginParts(view, acct);
  return p.text + (p.paste ? " · Paste a token" : "");
}

// pfvMoreNow: the first line of the closed More settings block: the model, effort and permissions in use, in the words of New session's
// options line (spawnopts.js), or the command where the agent has none of them; then the lock to Box while it is on, so a closed block
// never hides it. rows: pfvMoreRows, whose Permissions row it repeats; a mode that is not known yet is left out.
function pfvMoreNow(doc, a, rows) {
  const parts = [];
  if (pfvDep("profHasAgentOptions", "./spawnpreview.js")(a)) {
    parts.push(a.model ? a.model.replace(/^claude-/, "") : "model default", "effort " + (a.effort || "default"));
    const mode = rows.find((r) => r.kind === "Permissions");
    if (mode.unread !== true) parts.push("permissions " + mode.name);
  } else parts.push("Command " + rows.find((r) => r.kind === "Command").name);
  if (doc.box_only === true) parts.push("Never run on Host");
  return parts.join(" · ");
}

// pfvMoreSummary: the muted line under it (spec §8): the names of what else is inside, in the order the open block lists it.
// o.replies: the instance offers sidebar replies for this project's command (repliesEnabled and a claude command); o.boxOnly: the lock
// to Box is on, which pfvMoreNow says.
function pfvMoreSummary(view, o) {
  const v = view && typeof view === "object" ? view : {};
  const parts = [];
  if (pfvText(v.clone_of) !== "") parts.push("copy location", "shared files", "bring work home");
  parts.push("CLAUDE.md imports", "environment and args");
  if (!(o && o.boxOnly === true)) parts.push("never run on Host");
  if (o && o.replies === true) parts.push("replies");
  return "Also: " + parts.join(", ");
}

// The Advanced rows the More block lists under "Environment and args".
const PFV_ENV_KINDS = ["Starting environment", "Arguments", "Environment", "Secrets"];

// pfvPermRow: the Permissions row, also the words of the closed block (pfvMoreNow). Bypass first, by the rule the start itself follows
// (effectiveBypass): the project's arguments or the older option run it whatever the mode reads, and also while the option list is not
// here. m: pfvAgentModeRows' Mode row, if any. Then that row; then the arguments, when they pick a mode; then Manual where the option can
// say so (#472, config.UnsetModeAsksFirst), else the agent's own default. unread: the option list has not answered, so an unset mode is
// not known.
function pfvPermRow(view, doc, defs, bin, m) {
  const sf = pfvPerm();
  const v = view && typeof view === "object" ? view : {};
  const list = Array.isArray(defs) ? defs : [];
  const o = pfvOptions(v, doc);
  const row = (name, sub, over) => pfvRow("Permissions", name, Object.assign({ sub }, over));
  const bypass = sf.permModeLabel(sf.BYPASS_MODE);
  if (sf.effectiveBypass(v, o) && !(m && m.name === bypass)) {
    const old = (Array.isArray(v.options) ? v.options : []).find((d) => d && (d.bypass === true || d.key === v.legacy_bypass_key) && o[d.key] === true);
    const why = v.bypass_args === true ? sf.CRIT_RM_COPY.args : old && !o[sf.PERM_MODE_KEY] ? sf.CRIT_RM_COPY.legacy(old.label || old.key) : "";
    return row(bypass, [sf.permModeLine(sf.BYPASS_MODE), why].filter(Boolean).join(" "));
  }
  if (m) return row(m.name, m.sub);
  const stored = list.length ? "" : pfvText(o[sf.PERM_MODE_KEY]);
  if (stored) return row(sf.permModeLabel(stored), sf.permModeLine(stored));
  if (v.mode_args === true) return row("set by its arguments", sf.PERM_MODE_ARGS_LINE);
  if (!list.length) return row("not read yet", "", { unread: true });
  const def = list.find((d) => d && d.key === sf.PERM_MODE_KEY && sf.optionDefApplies(d, bin));
  return def && sf.permModeUnsetAsks(def.choices) ? row(sf.permModeLabel("manual"), sf.permModeLine("", def.choices)) : row("default", "");
}

// pfvMoreRows: what the open More settings block lists: one row per setting, its value in words. a: pfvAgentParts.
function pfvMoreRows(view, doc, a, x) {
  const short = pfvDep("shortPath", "./fsops.js");
  const rows = [];
  if (pfvDep("profHasAgentOptions", "./spawnpreview.js")(a)) {
    rows.push(pfvRow("Model", a.model || "agent's default"));
    rows.push(pfvRow("Effort", a.effort || "agent's default"));
    const bin = pfvText(pfvField(view, doc, "bin")) || a.bin;
    const mode = pfvAgentModeRows(view, doc, x.defs, bin);
    rows.push(pfvPermRow(view, doc, x.defs, bin, mode.find((r) => r.kind === "Mode")));
    for (const r of mode) if (r.kind === "Option") rows.push(pfvRow(r.name, "on"));
  } else {
    rows.push(pfvRow("Command", pfvText(pfvField(view, doc, "bin")) || a.bin || "agent"));
  }
  const cloneOf = pfvText(pfvField(view, doc, "clone_of"));
  if (cloneOf) {
    const cwd = pfvText(pfvField(view, doc, "default_cwd"));
    rows.push(cwd ? pfvRow("Copy location", short(cwd), { scope: "read and write", mono: true, copyDir: cwd }) : pfvRow("Copy location", "made on the first session"));
    const share = pfvList(pfvField(view, doc, "clone_share"));
    rows.push(share.length ? pfvRow("Shared files", share.join(", "), { scope: "read only", mono: true }) : pfvRow("Shared files", "none"));
    const merge = doc.clone_merge_home === true;
    const auto = doc.clone_no_auto_return !== true;
    rows.push(pfvRow("Bring work home", auto
      ? "automatically, as box/<branch> branches in your repo" + (merge ? ", merged into the branch you have checked out" : "")
      : "when you bring it home (automatic return is off)"));
  }
  // An account that does not bring personal config gets no imports, so the row says nothing (importsmodel.js' rule).
  if (pfvDep("importsAccountInherits", "./importsmodel.js")(pfvText(pfvField(view, doc, "account")), x.accounts)) {
    if (doc.imports_off === true) rows.push(pfvRow("CLAUDE.md imports", "not given to the box"));
    else if (x.bundleImports === true) rows.push(pfvRow("CLAUDE.md imports", "read-only copies"));
  }
  const adv = pfvAdvancedItems(doc, "", x.defs, pfvText(pfvField(view, doc, "bin")) || a.bin);
  const env = adv.filter((r) => PFV_ENV_KINDS.includes(r.kind));
  if (env.length) rows.push(...env);
  else rows.push(pfvRow("Environment and args", "none set"));
  // The options of Advanced (the rest of its rows but replies and the imports, which have their own rows here).
  for (const r of adv) if (!PFV_ENV_KINDS.includes(r.kind) && r.kind !== "Replies" && r.kind !== "Files") rows.push(r);
  rows.push(pfvRow("Never run on Host", doc.box_only === true ? "on" : "off"));
  if (x.replies === true || doc.replyable === true) rows.push(pfvRow("Replies", doc.replyable === true ? "on" : "off"));
  return rows;
}

// pfvAccessRows: the Access block's rows (spec §8), one per kind that has something: Cloud, GitHub, Tokens, Websites (always), Folders
// it can read. Each kind but Websites lists its grants as items {text, tag, scope, missing, danger, action, src}: src is the reachModel
// row the item is drawn from (what the read view's Remove opens the block with), scope its words with a small first letter.
// Websites also lists, after its line, "<host> through CuliBox" for each of `through` (1b: the hosts CuliBox reaches for the box, for the
// Library entries that need a token; the box itself does not reach them, so the line above stays as it is). Such an item has no src.
// GitHub ends with what only apps may read (`also`: the words of pfvDetailView's cloud block), an item with a Remove of its own (remove).
// host: pfvWebsitesLine's.
function pfvAccessRows(view, cloud, reachable, through, also, host) {
  const short = pfvDep("shortPath", "./fsops.js");
  const low = (t) => (typeof t === "string" && t !== "" ? t.charAt(0).toLowerCase() + t.slice(1) : "");
  const item = (r, text) => {
    const it = { text, tag: r.tag || "", scope: r.missing ? "" : low(r.scope), missing: r.missing === true, src: r };
    if (typeof r.danger === "string" && r.danger !== "") it.danger = String(r.scope).startsWith(r.danger) ? low(r.danger) : r.danger;
    if (r.action) it.action = r.action;
    return it;
  };
  const rows = [];
  const of = (kinds) => cloud.filter((r) => kinds.includes(r.kind));
  const aws = of(["AWS", "Old-style AWS"]).map((r) => item(r, r.kind === "AWS" ? "AWS " + r.name : "Old-style AWS setting" + (r.name ? " (" + r.name + ")" : "")));
  if (aws.length) rows.push({ kind: "Cloud", items: aws });
  const gh = of(["GitHub"]).map((r) => item(r, r.name + (r.sub ? " (" + String(r.sub).replace(/^repo /, "") + ")" : "")));
  if (also) gh.push({ text: also, tag: "", scope: "", missing: false, remove: true, src: { kind: "GitHub", name: also, also: true } });
  if (gh.length) rows.push({ kind: "GitHub", items: gh });
  const tok = of(["Token"]).map((r) => item(r, r.name));
  if (tok.length) rows.push({ kind: "Tokens", items: tok });
  const via = (Array.isArray(through) ? through : []).map((h) => ({ text: pfvDep("libThrough", "./librarymodel.js")(h), tag: "", scope: "", missing: false, src: null }));
  rows.push({ kind: "Websites", items: via, line: pfvWebsitesLine(view, host) });
  const folders = reachable.filter((r) => r.kind === "Folder").map((r) => item(r, short(r.name)));
  if (folders.length) rows.push({ kind: "Folders it can read", items: folders });
  return rows;
}

// pfvDetailView: what a profile holds, section by section, in the words of today's editors (the rows of reachModel, the agent line,
// the network sentence): workspace, agent, cloud, reachable, network, advanced. The page's four blocks are made from it (pfvReadView),
// the block editors draw their rows from it (pfv-cloud.js), and a copy lists it (profileedit.js pfvCopyList). o: pfvReadView's.
// -> {header: {name, tier, readOnly, source}, blocks}.
function pfvDetailView(o) {
  const x = o || {};
  const view = x.view && typeof x.view === "object" ? x.view : {};
  const doc = x.doc && typeof x.doc === "object" ? x.doc : {};
  const desk = view.desk === true && view.editable !== false;
  const readOnly = view.editable === false || view.source === "config" || (view.source === "builtin" && !desk);
  const edit = !readOnly;
  const fixed = (id) => desk && pfvDep("dkBlockLocked", "./desk.js")(view, id);
  const tier = pfvTierOf(view, doc);
  const host = tier === "host";
  const a = pfvAgentParts(view, doc);

  const blocks = [
    pfvWorkspaceBlock(view, doc, host, edit && !fixed("workspace")),
    pfvAgentBlock(view, doc, a, edit, x.defs, host, x.accounts, x.boxLogin),
  ];

  // Cloud, Also reachable and Network describe what a Box session of this profile gets, whatever tier it is stored with. Only a token's
  // hosts are said otherwise on a project that stays on Host (staysHost): nothing holds the token to them there.
  const short = pfvDep("shortPath", "./fsops.js");
  const profile = Object.assign({}, view, { network: pfvPosture(view, doc, "box") });
  const m = pfvDep("reachModel", "./spawnpreview.js")({
    profile, tier: "box", cwd: short(pfvText(pfvField(view, doc, "default_cwd"))), meta: x.meta, creds: x.creds, bundleImports: x.bundleImports,
    githubLogins: x.githubLogins || pfvGithubLogins(doc), staysHost: pfvStaysHost(view, doc),
  });
  const item = (it) => {
    const r = pfvRow(it.kind, it.name, { sub: it.sub, scope: it.scope, tag: it.tag, missing: it.missing === true, kindId: it.kindId });
    if (it.original === true) r.original = true;
    if (typeof it.danger === "string" && it.danger !== "") r.danger = it.danger;
    if (r.missing) r.scope = PFV_MISSING;
    if (it.kind === "Old-style AWS" && edit && !fixed("cloud")) r.action = "Move to a saved connection";
    if (it.kind === "Domain" && !pfvBound(view)) r.off = true;
    return r;
  };
  const cloud = m.cloud.map(item), reachable = m.reachable.map(item);
  const cloudEdit = edit && !fixed("cloud");
  blocks.push({
    id: "cloud", label: "Cloud and tokens", edit: cloudEdit, add: cloudEdit ? "+ Add access" : "", rows: cloud, count: cloud.length, note: m.tokenNote,
    // also: what only apps may read on GitHub (the binding's app_permissions), "" for nothing. No row: the block editor draws its own.
    also: cloud.some((r) => r.kind === "GitHub") ? pfvDep("appsGitHubAlso", "./appsmodel.js")(doc.github && doc.github.app_permissions) : "",
    // The value, then its helper line (frame M2.1): the page draws them as a value and a muted line, the block in edit as one sentence.
    lines: cloud.length ? [] : ["Nothing yet", "It cannot use AWS, GitHub or any token."],
  });
  blocks.push({
    // The block headings in the spec §6 words (F12): "Websites" replaces Also reachable / Network; this block also holds folders.
    id: "reachable", label: "Folders and websites", edit, add: edit ? "+ Add folder or website" : "", rows: reachable, count: reachable.length, note: "",
    lines: reachable.length ? [] : ["Nothing yet", "It cannot read other folders or reach other websites."],
  });
  blocks.push({ id: "network", label: "Websites", edit, add: "", rows: [], count: 0, note: "", lines: m.network ? [m.network.line, m.network.sub] : [] });

  const adv = pfvAdvancedItems(doc, tier, x.defs, pfvText(pfvField(view, doc, "bin")) || a.bin);
  const sentence = "Starting environment, arguments, environment variables, sidebar replies and CLAUDE.md imports.";
  blocks.push({
    id: "advanced", label: "Advanced", edit, add: "", rows: adv, count: adv.length, note: "",
    lines: [adv.length ? sentence : sentence + " All at their defaults."],
    status: adv.length ? adv.length + " set" : "none set",
  });
  return { header: { name: view.name || doc.name || "", tier, readOnly, source: view.source || "" }, blocks };
}

// pfvLibPicks: a project's `library` as picks, [{kind: one of librarymodel.js' LIB_PICK_KINDS, name, tokens?}] in its own order. Tokens are kept only on an MCP
// pick, as the names in the order they are saved, each once; none left is no key. Anything that is not a pick of a known kind, or that
// repeats one, is left out.
function pfvLibPicks(v) {
  const kinds = typeof LIB_PICK_KINDS !== "undefined" ? LIB_PICK_KINDS : require("./librarymodel.js").LIB_PICK_KINDS;
  const out = [];
  for (const p of Array.isArray(v) ? v : []) {
    if (!p || typeof p !== "object" || !kinds.includes(p.kind) || typeof p.name !== "string" || p.name === "") continue;
    if (out.some((q) => q.kind === p.kind && q.name === p.name)) continue;
    const pick = { kind: p.kind, name: p.name };
    const names = p.kind === "mcp" && Array.isArray(p.tokens) ? p.tokens.filter((n, i) => typeof n === "string" && n !== "" && p.tokens.indexOf(n) === i) : [];
    if (names.length) pick.tokens = names;
    out.push(pick);
  }
  return out;
}

// pfvSortPicks: a copy of the picks in the one order a project's library is saved in, by kind and then name. The phone's form (app.js
// readForm), the desktop's Library block (pfv-library.js) and its save (profileedit.js) all use it, so which page saved last never
// changes the order, and so never which of two servers with one name wins (the first pick keeps it).
function pfvSortPicks(picks) {
  return (Array.isArray(picks) ? picks : []).slice().sort((a, b) => (a.kind + "/" + a.name < b.kind + "/" + b.name ? -1 : 1));
}

// pfvLibDraft: the project as librarymodel.js libProblems reads it (its `draft`): the tokens, websites and credential fields of the
// stored project, the hosts its bindings reach (the list row's binding_hosts), and `tokens_chosen`, the names chosen for the pick ([] for none).
function pfvLibDraft(view, doc, chosen) {
  const v = view && typeof view === "object" ? view : {};
  const d = doc && typeof doc === "object" ? doc : {};
  const owners = pfvList(v.github_owners).length ? pfvList(v.github_owners)
    : pfvList((d.github && Array.isArray(d.github.owners) ? d.github.owners : []).map((o) => (o && typeof o === "object" ? o.owner : "")));
  return {
    tokens: pfvList(d.tokens), aws_connections: pfvList(d.aws_connections), aws_inline: d.aws && typeof d.aws === "object" ? d.aws : v.aws_inline,
    github_owners: owners, egress_allow: pfvList(d.egress_allow), binding_hosts: pfvList(v.binding_hosts), tokens_chosen: pfvList(chosen),
  };
}

// pfvLibraryBlock: the Library block (design section 5). x.library is {entries, tokens}: the library's
// entries (GET /api/library) and /api/meta's static_tokens; without it the page has no Library and neither has the model. The rows are
// the names of what is turned on (the project's own picks, so a name the library has lost still shows), MCP, Skills, Plugins, Program
// folders, then Tools, a kind with none left out; on the MCP row (the Skills row when no MCP server is on) the count of MCP and skill picks
// that need attention: the library lacks the entry, or libProblems says it cannot load as things stand. A plugin's, a folder's and a
// tool's counts are their own, under their rows; a folder that is gone from this machine and a tool a box cannot
// get (librarytools.js libtNeedsAttention) need attention.
// Nothing on is one line, PFV_LIB_NOTHING_ON.
// On Host (#485) only skills load: the block carries `risk` (PFV_LIB_HOST_RISK), every other row a `note` (PFV_LIB_BOX_SESSIONS) and no
// count, as nothing of it is going to load.
function pfvLibraryBlock(x, view, doc, edit) {
  const lib = x.library && typeof x.library === "object" ? x.library : null;
  if (!lib) return null;
  const picks = pfvLibPicks(doc.library);
  const host = pfvTierOf(view, doc) === "host";
  const entries = Array.isArray(lib.entries) ? lib.entries : [];
  const tokens = Array.isArray(lib.tokens) ? lib.tokens : [];
  const problems = pfvDep("libProblems", "./librarymodel.js");
  const attention = pfvDep("libAttention", "./librarymodel.js");
  const names = (kind) => picks.filter((p) => p.kind === kind).map((p) => p.name);
  // A pick counts when the library lacks its entry (entries known: a list not read yet counts nothing) or when libProblems says it cannot load.
  const needs = (p) => {
    if (host && p.kind !== "skill") return false;
    const e = entries.find((q) => q && q.kind === p.kind && q.name === p.name);
    if (!e) return entries.length > 0;
    if (p.kind === "folder") return e.programs < 0;
    if (p.kind === "tool") return pfvDep("libtNeedsAttention", "./librarytools.js")(e);
    // A muted line (its tool is installing) is not something to attend to.
    return (p.kind === "mcp" || p.kind === "plugin") && problems(e, pfvLibDraft(view, doc, p.tokens), tokens, entries).some((q) => !q.muted);
  };
  const attn = picks.filter((p) => (p.kind === "mcp" || p.kind === "skill") && needs(p)).length;
  const pluginAttn = picks.filter((p) => p.kind === "plugin" && needs(p)).length;
  const folderAttn = picks.filter((p) => p.kind === "folder" && needs(p)).length;
  const toolAttn = picks.filter((p) => p.kind === "tool" && needs(p)).length;
  // The count sits under the MCP names, or under the Skills when no MCP server is on (on Host it is the Skills' own).
  const rows = [];
  // An MCP pick that chose tokens reads "sentry: sentry-prod (PROD), sentry-staging". Their commas are the names' own, so the picks are
  // told apart by "; " as soon as one of them lists tokens.
  const prod = new Set(tokens.filter((t) => t && t.prod === true).map((t) => t.name));
  const mcpWords = picks.filter((p) => p.kind === "mcp").map((p) => (p.tokens ? p.name + ": " + p.tokens.map((n) => n + (prod.has(n) ? " (PROD)" : "")).join(", ") : p.name));
  if (names("mcp").length) rows.push({ kind: "MCP", line: mcpWords.join(picks.some((p) => p.kind === "mcp" && p.tokens) ? "; " : ", "), attn: host ? "" : attention(attn) });
  if (names("skill").length) rows.push({ kind: "Skills", line: names("skill").join(", "), attn: names("mcp").length && !host ? "" : attention(attn) });
  if (names("plugin").length) rows.push({ kind: PFV_LIB_PLUGINS, line: names("plugin").join(", "), attn: attention(pluginAttn) });
  if (names("folder").length) {
    const title = typeof LIBF_KIND === "string" ? LIBF_KIND : require("./libraryfolders.js").LIBF_KIND;
    rows.push({ kind: title, line: names("folder").join(", "), attn: attention(folderAttn) });
  }
  if (names("tool").length) {
    const title = typeof LIBT_KIND === "string" ? LIBT_KIND : require("./librarytools.js").LIBT_KIND;
    rows.push({ kind: title, line: names("tool").join(", "), attn: attention(toolAttn) });
  }
  const block = { id: "library", label: "Library", edit, add: "", lines: rows.length ? [] : [PFV_LIB_NOTHING_ON], rows, count: rows.length, note: "" };
  if (!host) return block;
  block.risk = PFV_LIB_HOST_RISK;
  for (const r of rows) if (r.kind !== "Skills") r.note = PFV_LIB_BOX_SESSIONS;
  return block;
}

// pfvReadView: the project page (spec §8), as data.
//   o.view                 the profile's ProfileView (GET /api/profiles)
//   o.doc                  the stored profile (GET /api/profiles/{name})
//   o.meta, o.creds        /api/meta and /api/credentials (reachModel's inputs; meta's
//                          github_apps and static_tokens say whether a GitHub owner's login still exists)
//   o.githubLogins         optional: {owner: "app:<name>" | "token:<name>"} in place of the stored
//                          profile's (an open editor says which login the form holds now)
//   o.boxRuntime           /api/meta box_runtime: "" means no box layer; anything
//                          else, or not loaded yet, means boxes can run
//   o.boxUnavailableReason /api/meta box_unavailable_reason, a clause
//   o.boxDaemonReason      /api/meta box_daemon_reason, a clause: the layer exists but its
//                          docker daemon cannot be used right now (#154); "" or absent when it can
//   o.boxNextStep          /api/meta box_next_step: the server's sentence for what to do about boxes now; absent or ""
//                          keeps today's words (the third line of a refused box project)
//   o.bundleImports        /api/meta bundle_imports
//   o.defs                 GET /api/options, to name an option
//   o.accounts, o.boxLogin GET /api/accounts and boxlogin.js' boxLoginNow for the project (the account New session signs it in with)
//   o.git                  the folder check's answer for the project's folder ({repo, worktree, inside}), null for none (yet)
//   o.cloneUnavailable     /api/meta's reason private copies are off, "" when they work
//   o.replies              the instance offers sidebar replies to this project's command
// Returns {header, note, came, blocks}:
//   header  {name, folder, tier, readOnly, source}, plus desk: true for the built-in Desk. folder is the project's folder as the page
//           shows it ("" for a template); tier the stored tier every save writes (pfvTierOf), never drawn as a chip.
//   note    the quiet line of a profile defined in config.json (or Desk's), else ""
//   came    the project has a private copy: the page has a Came home block and Kept from boxes is on the Came home page
//   blocks  [folder, deskbtn, came, access, library, apps, saved, login, more], each {id, label, lines, rows, edit, add, count, note}; library only
//           given x.library (pfvLibraryBlock: on Host with its risk line); apps only when x.apps.show (pfv-apps.js pfappInput), drawn by pfv-apps.js:
//     folder  lines: "<folder> · git repo", "New session opens on: …", then what boxes on this machine allow (tone "error", toneAt:
//             the red line); rows: the Merge row of a private copy, flagged {text, sel} or null
//     deskbtn only for Desk: what the Desk button starts (desk.js dkOneClickSlot draws the choice); lines: [its help]
//     came    only for a private copy: name, and notHome {label, title} or null
//     access  rows: [{kind, items, line}] (pfvAccessRows); cloud and reach: the rows of today's Cloud and tokens and Also
//             reachable (reachModel's), which the editor draws
//     saved   only given x.saved: name; the row is drawn and painted by savedlist.js (svRowBlock)
//     login   lines: [the one line]; tokenAction: the line ends with the token paste
//     more    lines: [the values in use, the names of the rest]; rows: what it holds, for when it is shown
// A read-only profile (config.json or built in) has edit false and no add action anywhere. Never an ARN, a token value or a
// reference: only names.
function pfvReadView(o) {
  const x = o || {};
  const view = x.view && typeof x.view === "object" ? x.view : {};
  const doc = x.doc && typeof x.doc === "object" ? x.doc : {};
  // Desk (#397) is a built-in you can edit, apart from the fields it fixes: those parts are read-only and the note says why.
  const desk = view.desk === true && view.editable !== false;
  const readOnly = view.editable === false || view.source === "config" || (view.source === "builtin" && !desk);
  const edit = !readOnly;
  const tier = pfvTierOf(view, doc);
  const host = tier === "host";
  const unavailable = typeof x.boxRuntime === "string" && x.boxRuntime === "";
  const cloneOf = pfvText(pfvField(view, doc, "clone_of"));
  const copy = !host && cloneOf !== "";
  const a = pfvAgentParts(view, doc);
  const short = pfvDep("shortPath", "./fsops.js");
  const detail = pfvDetailView(x);
  const part = (id) => detail.blocks.find((b) => b.id === id);

  const folder = cloneOf || pfvText(pfvField(view, doc, "default_cwd"));
  const git = x.git && typeof x.git === "object" && pfvText(x.git.repo) !== "" ? x.git : null;
  const status = pfvBoxStatus(host, unavailable, x.boxUnavailableReason, pfvRefusedWithoutBox(view, doc, copy), unavailable ? "" : pfvText(x.boxDaemonReason), pfvText(x.boxNextStep));
  const ws = part("workspace");
  const folderBlock = {
    id: "folder", label: "Folder", edit, add: "", note: "",
    lines: [folder ? short(folder) + (git ? " · git repo" : "") : "No folder: picked in New session", "New session opens on: " + pfvOpensOnText(view, doc, tier, git, x.cloneUnavailable)].concat(status.lines),
    // The merge switch's last result stays where the folder is.
    rows: ws.rows.filter((r) => r.kind === "Merge"), flagged: ws.flagged,
  };
  folderBlock.count = folderBlock.rows.length;
  if (status.error) { folderBlock.tone = "error"; folderBlock.toneAt = 2; }

  const cloud = part("cloud"), reach = part("reachable");
  // The Library entries that need a token and would load: the Websites row says CuliBox reaches their hosts for the box (box projects only).
  const lib = tier === "box" && x.library && typeof x.library === "object" ? x.library : null;
  const through = lib ? pfvDep("libBearerHosts", "./librarymodel.js")(pfvLibPicks(doc.library), lib.entries, lib.tokens) : [];
  const rows = pfvAccessRows(view, cloud.rows, reach.rows, through, cloud.also, pfvStaysHost(view, doc));
  const access = { id: "access", label: "Access", edit, add: edit ? "+ Add access" : "", lines: [], rows, count: rows.length, note: "", cloud: cloud.rows, reach: reach.rows };

  // The account New session signs the project in with: its pin, else the one it would carry from the last start (boxLogin).
  const accounts = Array.isArray(x.accounts) ? x.accounts : [];
  const pin = pfvDep("acctCanonical", "./accounts.js")(pfvText(pfvField(view, doc, "account")), accounts);
  const bl = x.boxLogin && typeof x.boxLogin === "object" ? x.boxLogin : {};
  const name = pin && pin !== "default" ? pin : pfvText(bl.account);
  const listed = accounts.find((e) => !!e && e.name === (name || "default"));
  const acct = listed || (name && name !== "default" ? { name } : null);
  const lp = pfvLoginParts(view, acct);
  const login = pfvDep("profHasAgentLogin", "./spawnpreview.js")(a)
    ? { id: "login", label: "Claude login", edit, add: "", lines: [lp.text], rows: [], count: 0, note: "", tokenAction: lp.paste && edit }
    : { id: "login", label: "Claude login", edit: false, add: "", lines: ["Not used: " + (a.bin || "this agent") + " does not sign in to Claude"], rows: [], count: 0, note: "" };

  const moreRows = pfvMoreRows(view, doc, a, x);
  const library = pfvLibraryBlock(x, view, doc, edit);
  // The Apps block (pfv-apps.js, apps phase 1): read-only here (R18), every project whatever its runtime (app steps always run in boxes),
  // and only when x.apps says there is something to show (an app of the project, a catalog app, or apps that cannot be read).
  const apps = x.apps && typeof x.apps === "object" && x.apps.show === true
    ? { id: "apps", label: "Apps", edit: false, add: "", lines: [], rows: [], count: 0, note: "" } : null;

  // The project's saved prompts and commands (savedlist.js draws the row and reads them): every project, also one from config.json,
  // whose file does not hold them.
  const saved = x.saved === true ? { id: "saved", label: "Saved", edit: false, add: "", lines: [], rows: [], count: 0, note: "", name: view.name || doc.name || "" } : null;

  const came = cloneOf !== "" ? { id: "came", label: "Came home", edit: false, add: "", lines: [], rows: [], count: 0, note: "", name: view.name || doc.name || "", notHome: ws.notHome } : null;

  const deskbtn = view.desk === true ? { id: "deskbtn", label: "Desk button", edit: false, add: "", lines: [PFV_DESK_BTN_HELP], rows: [], count: 0, note: "" } : null;

  const more = {
    id: "more", label: "More settings", edit, add: "", rows: moreRows, count: moreRows.length, note: "",
    lines: [pfvMoreNow(doc, a, moreRows), pfvMoreSummary(Object.assign({}, view, { clone_of: cloneOf }), { replies: x.replies === true, boxOnly: doc.box_only === true })],
  };

  return {
    header: { name: view.name || doc.name || "", folder: folder ? short(folder) : "", tier, readOnly, source: view.source || "", ...(desk ? { desk: true } : {}) },
    note: readOnly ? PFV_CONFIG_NOTE : desk ? pfvDep("dkLockModel", "./desk.js")(view).note : "",
    came: cloneOf !== "",
    blocks: [folderBlock, ...(deskbtn ? [deskbtn] : []), ...(came ? [came] : []), access, ...(library ? [library] : []), ...(apps ? [apps] : []), ...(saved ? [saved] : []), login, more],
  };
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    pfvReadView, pfvDetailView, pfvStaysHost, pfvWebsitesLine, pfvLoginLine, pfvLoginParts, pfvMoreSummary, pfvAdvancedCount, pfvAdvancedItems, pfvUnavailable,
    pfvRefusedWithoutBox, pfvDaemonRefuses, PFV_LIB_HOST_RISK, PFV_LIB_BOX_SESSIONS, pfvLibPicks, pfvSortPicks, pfvLibDraft, PFV_LIB_NOTHING_ON,
  };
}
