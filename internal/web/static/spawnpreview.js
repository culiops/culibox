"use strict";

// The New session dialog's pure decisions (spec 5.6): the one-line "touches"
// summary of a profile, the "What it gets" rows, which profile
// and workspace the dialog opens on. Everything here is built from names the
// server already sent (/api/profiles, /api/meta, /api/credentials): a field that
// is absent is left out, never guessed. DOM wiring lives in spawnpanel.js and
// app.js. Classic script: tier.js's defaultWorkspace is a browser global; under
// node it is required.

const SPAWN_SHELL_BINS = new Set(["bash", "sh", "zsh", "fish", "dash"]);

function spawnDep(name, file) {
  return typeof globalThis[name] === "function" ? globalThis[name] : require(file)[name];
}

// spawnFullText: sessionrow.js' label for an acknowledged full-access connection (a const there, so not on globalThis).
const spawnFullText = () => (typeof AWS_FULL_ACCESS_TEXT === "string" ? AWS_FULL_ACCESS_TEXT : require("./sessionrow.js").AWS_FULL_ACCESS_TEXT);
// spawnNothingOn: profileview.js' "Nothing turned on" (a const there, so not on globalThis; it loads after this file, read when called).
const spawnNothingOn = () => (typeof PFV_LIB_NOTHING_ON === "string" ? PFV_LIB_NOTHING_ON : require("./profileview.js").PFV_LIB_NOTHING_ON);
const spawnNames = (l) => (Array.isArray(l) ? l.filter((x) => typeof x === "string" && x !== "") : []);
// spawnAWS: the AWS entries a profile reaches, named connections first, then the
// legacy inline binding (profile.aws_inline) named like one. An unnamed inline
// entry is left out: a name is never guessed.
function spawnAWS(p) {
  const out = spawnNames(p && p.aws_connections).map((name) => ({ name }));
  const inl = p && p.aws_inline;
  if (inl && typeof inl.name === "string" && inl.name !== "") {
    out.push({ name: inl.name, inline: true, mode: inl.mode, prod: inl.prod === true, max: Number(inl.elevate_max_minutes) > 0 ? Number(inl.elevate_max_minutes) : 0 });
  }
  return out;
}
const spawnBase = (p) => String(p || "").split("/").filter(Boolean).pop() || "";
// spawnIsShellProfile: the profile runs a plain shell (its bin is one of SPAWN_SHELL_BINS), so a session of it has no agent.
// A capability test on what the profile runs, the one profileKind uses for the row's terminal icon, never "is it Claude".
function spawnIsShellProfile(p) {
  return !!p && SPAWN_SHELL_BINS.has(spawnBase(p.bin));
}

// The one-agent rule (CLAUDE.md): gate on what a project's command can do, never on "is it Claude". Until #91 lands the server's one
// `claude` flag (ProfileView.claude; pfvAgentParts' copy of it) is the only signal for each of these, so each is named for the
// capability it gates and reads the flag here, once. When #91 adds per-capability fields, only these bodies change. p: a profile
// view, or anything carrying the same `claude` flag (pfvAgentParts' result). Not the pre-#414 gates (repliesFieldVisible,
// promptFieldVisible, spawnTouchedPlan's option rows), which stay as they were.
// profHasAgentLogin: the command signs in to an agent account, so an account can be picked for it and the page shows its login.
function profHasAgentLogin(p) {
  return !!p && p.claude === true;
}
// profHasAgentOptions: the command has the agent's model, effort and permission options (another command has only its own arguments).
function profHasAgentOptions(p) {
  return !!p && p.claude === true;
}
// profOffersReplies: the command can post sidebar replies (the instance's repliesEnabled switch is the caller's to check).
function profOffersReplies(p) {
  return !!p && p.claude === true;
}
// profResumes: the command can continue a past conversation by its id.
function profResumes(p) {
  return !!p && p.claude === true;
}

// spawnTierOf: the tier a profile runs under. boxRuntime, when given, is the
// answer of /api/meta: without a box layer every session is host tier whatever
// the profile says.
function spawnTierOf(profile, boxRuntime) {
  if (typeof boxRuntime === "string" && boxRuntime === "") return "host";
  return profile && profile.runtime === "host" ? "host" : "box";
}

// profileTouchLine: what a session of this profile can reach, in a line:
//   aws culipulse-prod · gh culiops     (empty: nothing bound)     aws sandbox · box only
// With nothing bound and no private copy the line is "": "no credentials" read as "not signed in" (DC21). A lone "box only" has
// no leading separator. It says nothing of the tier: the New session dialog's cards say where a session runs (#340). "box only" is the server's
// host_block, the profile cannot run on the host. A private copy's source is written with the home prefix as ~ (frame M4.1,
// "private copy of ~/culiops-agent-box"), the way every other path on the page is: shortPath (fsops.js) reads the page's
// HOME_DIR and leaves a path outside home whole.
// Its callers are the New session list and the empty state, both desktop-only.
// opts.noCopy drops the "private copy of …" part: a Project's row already shows that folder as its own line (pfFolder).
// boxRuntime is passed only once /api/meta has answered (`metaLoaded ? boxRuntime : undefined`): its "" before that reads as
// "no box layer" and would call every box profile "needs a box · unavailable"; undefined falls back to the profile's own runtime.
function profileTouchLine(p, boxRuntime, opts) {
  const prof = p || {};
  // No box layer and the profile needs one (it asks for box, or holds a private copy or a readable folder): it will not run
  // on this machine, so it must not read like a host profile (#142).
  if (boxRuntime === "" && spawnNeedsBox(prof)) return "needs a box · unavailable";
  const parts = [];
  const aws = spawnAWS(prof).map((e) => e.name), gh = spawnNames(prof.github_owners), tok = spawnNames(prof.tokens);
  if (aws.length) parts.push("aws " + aws.join(", "));
  if (gh.length) parts.push("gh " + gh.join(", "));
  if (tok.length) parts.push("tok " + tok.join(", "));
  if (prof.clone_of && !(opts && opts.noCopy)) parts.push("private copy of " + spawnDep("shortPath", "./fsops.js")(prof.clone_of));
  // The server says Host is refused for this profile (S1 host_block): the row says so in a few words; the sentence is the dialog's.
  if (typeof prof.host_block === "string" && prof.host_block !== "") parts.push("Never run on Host");
  return parts.join(" · ");
}

// profileKind: what the row's icon says a profile is, by what it runs: "shell" (a terminal), "claude" (the mark) or "" (none).
// Identity for a picture, not a gate: nothing is allowed or refused on it.
function profileKind(p) {
  if (spawnIsShellProfile(p)) return "shell";
  return spawnDep("claudeKindOf", "./claudemark.js")(p) ? "claude" : "";
}

// The two groups the New session list, the phone's Start from select and the Settings nav draw (#414).
const PF_PROJECTS = "Projects";
const PF_TEMPLATES = "Templates";

// pfSamePath: two paths name the same folder: a leading ~ is expanded, a trailing slash ignored, an empty side never matches.
// The same rule as tierpick.js tierSamePath/tierNormPath, copied under its own name because that script loads after this one and
// a bare `require` of this file (the jstest) has no tierpick.js; projects.test.js checks the two agree.
function pfSamePath(a, b, home) {
  const norm = (v) => {
    let s = String(v == null ? "" : v).trim();
    if (s === "") return "";
    if (home && (s === "~" || s.startsWith("~/"))) s = String(home) + s.slice(1);
    s = s.replace(/\/+$/, "");
    return s === "" ? "/" : s;
  };
  const x = norm(a), y = norm(b);
  return x !== "" && y !== "" && x === y;
}

// pfFolder: the folder a Project is about: its private copy's source (clone_of), else its default_cwd; "" for none.
function pfFolder(profile) {
  const p = profile || {};
  return p.clone_of || p.default_cwd || "";
}

// pfKind: "project" or "template", derived from the folder, never stored (spec 6). A Template has no folder of its own: no
// clone_of, and a default_cwd that is empty or the home folder itself. Desk is always a Template. A config.json agent follows the
// same rule: with a folder it is a Project (read-only, with its lock).
function pfKind(profile, home) {
  const p = profile || {};
  if (p.desk === true) return "template";
  if (typeof p.clone_of === "string" && p.clone_of !== "") return "project";
  const cwd = typeof p.default_cwd === "string" ? p.default_cwd.trim() : "";
  if (cwd === "" || cwd.replace(/\/+$/, "") === "~" || pfSamePath(cwd, home, home)) return "template";
  return "project";
}

// pfTemplateRank: the order of the Templates group: config.json agents (API order), then the built-ins (the detected shell),
// then Desk, then the user's own templates (A-Z).
function pfTemplateRank(p) {
  if (p.desk === true) return 2;
  if (p.source === "config") return 0;
  if (p.source === "builtin") return 1;
  return 3;
}

// pfGroups: the profiles as {projects, templates}. Projects A-Z. Templates by pfTemplateRank; the first three ranks keep the
// order the API gave (Array.sort is stable), the user's templates sort by name. deskIn: Desk is the last Project instead (the
// desktop's New session list and Settings nav: a place to work, not one to copy); the phone and every other caller leave it out.
function pfGroups(profiles, home, deskIn) {
  const list = Array.isArray(profiles) ? profiles : [];
  const byName = (a, b) => String(a.name).localeCompare(String(b.name));
  const projects = list.filter((p) => pfKind(p, home) === "project").sort(byName);
  const templates = list.filter((p) => pfKind(p, home) === "template").sort((a, b) => {
    const ra = pfTemplateRank(a), rb = pfTemplateRank(b);
    return ra !== rb ? ra - rb : ra === 3 ? byName(a, b) : 0;
  });
  if (deskIn !== true) return { projects, templates };
  const isDesk = (p) => p.desk === true;
  return { projects: projects.concat(templates.filter(isDesk)), templates: templates.filter((p) => !isDesk(p)) };
}

// spawnNeedsBox: a session of this profile is refused without a box layer: the one rule of the profile page's Runs in block
// (profileview.js pfvRefusedWithoutBox). The list row has no stored profile behind it, so the private copy is its clone_of.
function spawnNeedsBox(p) {
  const prof = p && typeof p === "object" ? p : {};
  return spawnDep("pfvRefusedWithoutBox", "./profileview.js")(prof, {}, typeof prof.clone_of === "string" && prof.clone_of !== "");
}

// spawnBoxGate: what the New session dialog says about boxes for the profile on screen, and whether Spawn is blocked.
//   o.profile    the /api/profiles row
//   o.metaLoaded /api/meta has answered (until then nothing is claimed)
//   o.boxRuntime /api/meta box_runtime; "" = no box layer
//   o.boxUnavailableReason /api/meta box_unavailable_reason, o.boxDaemonReason box_daemon_reason (#154): a layer exists but its daemon
//                cannot be used right now
//   o.boxNextStep /api/meta box_next_step (absent or "" on an older server or when there is nothing to do): the sentence for what to do
//                now. It is `more` for a refused profile (no layer, or a daemon down for one of the two named reasons), in place of the
//                "can't start until" tail; shown as it comes, backticks and all. o.boxInstallUrl box_install_url: a link, Linux only.
//   o.tier       the Containment seg's value ("box", "host", "" while the seg is hidden)
// -> {show, tone: "error" | "quiet" | "", line, more, blocked, noLayer, text, link}; text is line and more as one sentence when blocked,
// the words a blocked Spawn shows. link is the install page ("" unless there is no layer and the server gave a next step too). The sentences are the profile page's (profileview.js), so the two pages cannot disagree.
//   no layer, the profile needs a box: blocked, red.   no layer, it does not: the reason only, quiet (it runs on this machine).
//   layer, daemon down, the box tier on screen: blocked for the two named reasons, a warning for any other.
function spawnBoxGate(o) {
  const x = o || {};
  const none = { show: false, tone: "", line: "", more: "", blocked: false, noLayer: false, text: "", link: "" };
  const p = x.profile;
  if (x.metaLoaded !== true || !p || typeof p !== "object") return none;
  const withText = (g) => Object.assign(g, { text: g.blocked ? g.line + " " + g.more : "" });
  if (x.boxRuntime === "") {
    const refused = spawnNeedsBox(p);
    const next = typeof x.boxNextStep === "string" ? x.boxNextStep.trim() : "";
    const u = spawnDep("pfvUnavailable", "./profileview.js")(x.boxUnavailableReason, refused, next);
    // A profile that names host says nothing more, as on its page: the reason alone.
    // A refused session's consequence already is the next step. A profile that names no runtime keeps its quiet line and then the same
    // next step Welcome shows, so the dialog says how to get boxes too (#385). A profile that names host chose host: it stays as it was.
    const quiet = refused || p.runtime_asked !== "host" ? u.consequence : "";
    const more = refused || !quiet ? quiet : [quiet, next].filter(Boolean).join(" ");
    // The install link rides only with the server's next step (a macOS server sends none), so without one the gate is today's.
    // Only an https link is ever an href (defense in depth: the value is the server's own constant).
    const url0 = typeof x.boxInstallUrl === "string" ? x.boxInstallUrl.trim() : "";
    const url = /^https:\/\//i.test(url0) ? url0 : "";
    return withText({ show: true, tone: refused ? "error" : "quiet", line: u.line, more, blocked: refused, noLayer: true, link: next ? url : "" });
  }
  const daemon = typeof x.boxDaemonReason === "string" ? x.boxDaemonReason.trim() : "";
  if (daemon && x.tier !== "host") {
    const refuses = spawnDep("pfvDaemonRefuses", "./profileview.js")(daemon);
    const step = refuses && typeof x.boxNextStep === "string" ? x.boxNextStep.trim() : "";
    return withText({
      show: true, tone: "error", line: "Boxes can't start right now: " + daemon + ".",
      more: refuses ? step || "Sessions of this project can't start until that is fixed." : "Sessions of this project may fail to start.",
      blocked: refuses, noLayer: false, link: "",
    });
  }
  return none;
}

// spawnPhoneGate: the phone's share of spawnBoxGate (F4/D15/#340: no new control, no new layout). Start waits, with the reason, only when
// there is no box layer and the profile needs one. The daemon cases are not gated here (the server re-checks them and its refusal comes
// back to the dialog), and the block is never drawn (the phone has no #spawn-nobox): the reason rides the dialog's error line.
function spawnPhoneGate(g) {
  const x = g || {};
  const blocked = x.blocked === true && x.noLayer === true;
  return { show: false, tone: "", line: "", more: "", blocked, noLayer: blocked, text: blocked ? x.text || "" : "", link: "" };
}

// spawnReachNeedsBox: the reach box's rows for a profile that needs a box when there is none. reachRows would describe the host
// ("Files: your whole user account", "Websites: not contained") for a session that will not start there.
function spawnReachNeedsBox(reason) {
  const r = typeof reason === "string" ? reason.trim() : "";
  return [
    { k: "Needs", v: "A box (unavailable" + (r ? ": " + r : "") + ")", tone: "warn" },
    { k: "Reach", v: "Nothing: it can't start without a box" },
  ];
}

// spawnBoxRefusalLine: the dialog's error line for the server's containment refusal (code box_unavailable). The sentence most such
// refusals carry names the remedy and is shown as it is; the one for a missing box layer talks about "runtime", "tier" and the boot log,
// so while the page knows why boxes are unavailable it says that in the profile page's words instead.
//   o.message the server's sentence; the rest as spawnBoxGate's (boxNextStep ends the line when the server gave one)
function spawnBoxRefusalLine(o) {
  const x = o || {};
  if (x.metaLoaded === true && x.boxRuntime === "") {
    const next = typeof x.boxNextStep === "string" ? x.boxNextStep.trim() : "";
    const u = spawnDep("pfvUnavailable", "./profileview.js")(x.boxUnavailableReason, true, next);
    return u.line + " " + u.consequence;
  }
  const daemon = typeof x.boxDaemonReason === "string" ? x.boxDaemonReason.trim() : "";
  // Only for the reasons the layer refuses for: the doctor pointer is vaguer than the server's own sentence, which is kept.
  if (x.metaLoaded === true && x.boxRuntime && daemon && spawnDep("pfvDaemonRefuses", "./profileview.js")(daemon)) {
    const step = typeof x.boxNextStep === "string" ? x.boxNextStep.trim() : "";
    return "Boxes can't start right now: " + daemon + "." + (step ? " " + step : "");
  }
  return String(x.message == null ? "" : x.message);
}

// spawnStoreLocked: the store is set up, locked, and not the macOS keychain (the
// same test the Credentials tab uses for its Locked state).
function spawnStoreLocked(creds) {
  const st = creds && creds.store;
  return !!(st && st.initialized && st.locked && st.platform !== "darwin");
}

// SPAWN_GH_PERM_ORDER: the order GitHub permissions are listed in words (the same
// order the profile editor lists them, profileform.js GH_PERMS); a key it does not
// know is listed after these, alphabetically.
const SPAWN_GH_PERM_ORDER = ["actions", "checks", "contents", "pull_requests", "issues", "metadata", "statuses"];
const SPAWN_TOKEN_NOTE = "Long-lived; the agent can read it while it runs";
const spawnJoin = (l) => l.filter((x) => typeof x === "string" && x !== "").join(", ");
const spawnItem = (kind, name, over) => Object.assign({ kind, name, sub: "", scope: "", tag: "", missing: false }, over);

// spawnAWSFacts: what one AWS binding reaches. ent is spawnAWS' entry, metaConns
// /api/meta's aws_connections, credConns /api/credentials' aws. The inline binding
// is not in meta/credentials (those list named connections), so its own flags
// from the profile view are what is known. found: meta lists it (an inline one is
// always found).
function spawnAWSFacts(ent, metaConns, credConns) {
  const name = ent.name;
  const found = ent.inline ? true : metaConns.some((c) => c && c.name === name);
  const m = ent.inline ? { prod: ent.prod, write_capable: ent.max > 0 } : metaConns.find((c) => c && c.name === name) || {};
  const c = ent.inline ? {} : credConns.find((e) => e && e.name === name) || {};
  // meta's false wins over the configured write role the credentials answer lists: on a machine without boxes no
  // window opens.
  const elevate = ent.inline ? (ent.max > 0 ? { max_minutes: ent.max } : null) : m.write_capable !== false && c.elevate && typeof c.elevate === "object" ? c.elevate : null;
  return {
    m, found,
    prod: m.prod === true || c.prod === true,
    write: m.write_capable === true || !!elevate,
    max: elevate && Number(elevate.max_minutes) > 0 ? Number(elevate.max_minutes) : 0,
    // sso_direct: no elevate; the gate admits a read-only permission set, or one the user acknowledged as full access (below).
    direct: ent.mode === "sso_direct" || m.mode === "sso_direct" || c.mode === "sso_direct",
    // The server's own boolean (the acknowledged full access, #374); nothing here derives it.
    fullAccess: m.full_access === true || c.full_access === true,
  };
}

function spawnAWSScope(f) {
  if (f.fullAccess) return spawnFullText() + ".";
  if (f.direct) return "Read only. Uses the SSO role directly.";
  if (!f.write) return "Read only";
  return "Read only. Write only after you grant a window" + (f.max ? ", max " + f.max + " min" : "") + ".";
}

// spawnGitHubScope: what a GitHub binding may do, from the EFFECTIVE permission set
// the server sends. A personal access token is not narrowed by CuliBox. With no
// set sent nothing is said about permissions, never a guess.
function spawnGitHubScope(p) {
  if (p.github_pat === true) return "Personal access token, not narrowed by CuliBox: it reaches whatever the token allows.";
  const perms = p.github_permissions && typeof p.github_permissions === "object" ? p.github_permissions : {};
  const at = (k) => (SPAWN_GH_PERM_ORDER.includes(k) ? SPAWN_GH_PERM_ORDER.indexOf(k) : SPAWN_GH_PERM_ORDER.length);
  const keys = Object.keys(perms).sort((a, b) => at(a) - at(b) || (a < b ? -1 : a > b ? 1 : 0));
  const words = (l) => l.map((k) => k.replace(/_/g, " ")).join(", ");
  const write = keys.filter((k) => perms[k] === "write");
  const read = keys.filter((k) => perms[k] !== "write");
  const out = [];
  if (write.length) out.push("Can write: " + words(write) + ".");
  if (read.length) out.push("Read only: " + words(read) + ".");
  out.push("1-hour tokens.");
  return out.join(" ");
}

// spawnTokenHosts: the hosts a token may go to, host:port when the port is not the
// TLS default.
function spawnTokenHosts(hosts) {
  return (Array.isArray(hosts) ? hosts : [])
    .filter((h) => h && typeof h.host === "string" && h.host !== "")
    .map((h) => (Number(h.port) > 0 && Number(h.port) !== 443 ? h.host + ":" + h.port : h.host));
}

// reachModel: everything the "What it gets" views say, as data, in
// the words of the profile page (spec 5.3). New session's box (reachRows, below)
// and the profile read view both draw from it, so neither invents wording.
//   o.profile       the ProfileView
//   o.tier          "box" | "host" as the form currently has it
//   o.staysHost     true from the project page, which asks for the box's view of any project (tier "box"), when this one stays on Host:
//                   its token rows then say what a token is for, as with tier "host"
//   o.cwd           the workspace as it is to be shown
//   o.meta          /api/meta: aws_connections [{name, prod, write_capable, mode,
//                   account_id, region}], static_tokens [{name, prod, description,
//                   env, hosts}]. A list that is absent means nothing is known of
//                   it, so no name in it is called missing.
//   o.creds         GET /api/credentials or null: store, aws [{name, prod, elevate}]
//   o.githubLogins  {owner: "app:<name>" | "token:<name>"}: how each GitHub owner signs in. ProfileView names no App or
//                   token, so a caller that holds the stored profile passes it; without it (New session) no owner is
//                   called missing. meta.github_apps (names) and meta.static_tokens are what the login is checked against.
//   o.bundleImports /api/meta bundle_imports: the CLAUDE.md imports item may appear
// Returns {files, original, cloud, reachable, tokenNote, network, account, store}:
//   files      the workspace line ("" never; the host says its whole account)
//   original   the read-only note about a private copy's original, "" when none
//   cloud      Item[]: AWS, Old-style AWS (the legacy inline binding), GitHub, Token
//   reachable  Item[]: Folder, Files (the original's shared files, original: true, and the imports item), Domain; none on host
//   tokenNote  once-per-list plain line when any token is bound, else ""
//   network    {line, sub, open} for a boxed profile with a posture, else null: an allowlist
//              (anything bound), open with nothing bound (any public website over HTTPS),
//              or egress_open on a bound profile (all internet hosts, no allowlist)
//   account    the agent account as shown ("" for a non-claude profile)
//   store      {v, tone:"warn"} when the credential store is locked and something is bound, else null
// Item = {kind, kindId, name, sub, scope, tag, missing}: kindId declares what the item is (aws_legacy, aws, github, token, folder,
// files, domain) and is what draws its glyph, the kind text being only the word; tag "PROD" | "production" | "";
// missing: the name is bound but /api/meta does not list it (sub, scope and tag
// are then blank: nothing is guessed about it; a GitHub owner whose App or token is gone
// keeps its sub, the repositories the profile itself names). AWS and GitHub items also carry
// `facts` (AWS: write, max, direct, prod; GitHub: write, pat), what reachRows needs
// for its one-line wording. facts.prod is meta OR credentials, so a connection that
// only /api/credentials marks prod still draws the red PROD flag in reachRows.
// Never an ARN, a token value or a reference: only what /api/meta and the profile
// view name.
function reachModel(o) {
  const x = o || {};
  const p = x.profile || {};
  const host = x.tier === "host";
  const metaConns = x.meta && Array.isArray(x.meta.aws_connections) ? x.meta.aws_connections : [];
  const credConns = x.creds && Array.isArray(x.creds.aws) ? x.creds.aws : [];
  const metaTokens = x.meta && Array.isArray(x.meta.static_tokens) ? x.meta.static_tokens : [];
  const awsKnown = !!x.meta && Array.isArray(x.meta.aws_connections);
  const tokensKnown = !!x.meta && Array.isArray(x.meta.static_tokens);
  const metaApps = x.meta && Array.isArray(x.meta.github_apps) ? x.meta.github_apps : null;

  const cloud = [];
  for (const ent of spawnAWS(p)) {
    const f = spawnAWSFacts(ent, metaConns, credConns);
    const facts = { write: f.write, max: f.max, direct: f.direct, prod: f.prod, fullAccess: f.fullAccess };
    if (ent.inline) {
      cloud.push(spawnItem("Old-style AWS", ent.name, { kindId: "aws_legacy", scope: spawnAWSScope(f), tag: f.prod ? "PROD" : "", facts }));
    } else if (awsKnown && !f.found) {
      cloud.push(spawnItem("AWS", ent.name, { kindId: "aws", missing: true, facts }));
    } else {
      cloud.push(spawnItem("AWS", ent.name, {
        kindId: "aws", sub: spawnJoin([f.m.account_id ? "account " + f.m.account_id : "", f.m.region]),
        scope: spawnAWSScope(f), tag: f.prod ? "PROD" : "", facts,
        // danger: the part of scope drawn red, the full-access label of a connection the server marks full_access.
        ...(f.fullAccess ? { danger: spawnFullText() } : {}),
      }));
    }
  }

  const repoOf = (owner) => {
    const e = (Array.isArray(p.github_repos) ? p.github_repos : []).find((r) => r && r.owner === owner);
    return e ? spawnNames(e.repos) : [];
  };
  const ghFacts = { write: p.github_write === true, pat: p.github_pat === true };
  const logins = x.githubLogins && typeof x.githubLogins === "object" ? x.githubLogins : {};
  // The login the owner signs in with is gone from /api/meta (an App by name; a token by entry name, the server asks no more of it).
  const loginGone = (owner) => {
    const pick = Object.prototype.hasOwnProperty.call(logins, owner) && typeof logins[owner] === "string" ? logins[owner] : "";
    const has = (list, n) => list.some((e) => (typeof e === "string" ? e : e && e.name) === n);
    if (pick.startsWith("app:")) return metaApps !== null && !has(metaApps, pick.slice(4));
    if (pick.startsWith("token:")) return tokensKnown && !has(metaTokens, pick.slice(6));
    return false;
  };
  for (const owner of spawnNames(p.github_owners)) {
    const repos = repoOf(owner);
    const sub = repos.length ? "repo " + repos.join(", ") : "";
    cloud.push(loginGone(owner)
      ? spawnItem("GitHub", owner, { kindId: "github", sub, missing: true, facts: ghFacts })
      : spawnItem("GitHub", owner, { kindId: "github", sub, scope: spawnGitHubScope(p), facts: ghFacts }));
  }

  const tokens = spawnNames(p.tokens);
  for (const name of tokens) {
    const t = metaTokens.find((e) => e && e.name === name);
    if (!t) {
      cloud.push(spawnItem("Token", name, { kindId: "token", missing: tokensKnown }));
      continue;
    }
    // A box's proxy holds a token's traffic to its hosts; on Host nothing does, so there they are only what the token is for.
    const hosts = spawnTokenHosts(t.hosts);
    cloud.push(spawnItem("Token", name, {
      kindId: "token", sub: spawnJoin([t.description].concat(Array.isArray(t.env) ? t.env : [])),
      scope: hosts.length ? (host || x.staysHost === true ? "For " : "Reaches ") + hosts.join(", ") : "",
      tag: t.prod === true ? "production" : "",
    }));
  }

  const reachable = [];
  if (!host) {
    for (const path of spawnNames(p.context_paths)) reachable.push(spawnItem("Folder", path, { kindId: "folder", scope: "Read only" }));
    // The original's shared files: a Files row like the imports item (the b-clone shot), told apart from it by `original`.
    for (const path of spawnNames(p.clone_share)) reachable.push(spawnItem("Files", path, { kindId: "files", scope: "From the original, read only", original: true }));
    // The imports ride the config bundle, which a box gets only when its account brings the personal config (session.go gates both on
    // the account's tick; Library slice 2 Part B: the default account too, and a new install's default is off). The account is the one
    // on screen, else the project's pin, else default; importsmodel.js' rule (an account the list lacks is not assumed to refuse).
    const acctName = String(x.chosen || p.account || "") || "default";
    if (x.bundleImports === true && !p.imports_off && spawnDep("importsAccountInherits", "./importsmodel.js")(acctName, x.accounts)) {
      reachable.push(spawnItem("Files", "CLAUDE.md imports", { kindId: "files", sub: "The files your CLAUDE.md pulls in with @", scope: "Read-only copies" }));
    }
    for (const d of spawnNames(p.egress_allow)) reachable.push(spawnItem("Domain", d, { kindId: "domain", scope: d.startsWith("*.") ? "HTTPS, its subdomains" : "HTTPS" }));
  }

  // Three postures, told apart by what the profile holds. "open" is two different
  // things: a box with nothing bound (the proxy's open mode: any public host on
  // 443, the port, private-address, tailnet and host-address checks still apply,
  // internal/egress/proxy.go) and a bound box whose profile sets egress_open (no
  // allowlist although it holds credentials). The cloud list says which.
  let network = null;
  if (!host && (p.network === "allowlist" || p.network === "open")) {
    const open = p.network === "open";
    if (open && cloud.length === 0) {
      network = {
        line: "Any public website over HTTPS, through CuliBox's proxy",
        sub: "A list of websites starts once it holds cloud access or a token. Private, tailnet and host addresses stay blocked.",
        open,
      };
    } else {
      network = {
        line: "Internet only through CuliBox's proxy, HTTPS to hostnames",
        sub: open
          ? "Any public website (Allow any public website is on)."
          : "Because this project holds cloud access and tokens, it is limited to Anthropic, AWS, GitHub and package registries, plus the websites and token hosts above.",
        open,
      };
    }
  }

  return {
    files: host ? "your whole user account" : (x.cwd || "the workspace") + " read/write · nothing else on this machine",
    // A private copy: the box edits its own copy; the original's history is mounted read-only.
    original: !host && typeof p.clone_of === "string" && p.clone_of !== ""
      ? spawnDep("shortPath", "./fsops.js")(p.clone_of) + "/.git read-only · the box cannot change your history" : "",
    cloud,
    reachable,
    tokenNote: tokens.length ? SPAWN_TOKEN_NOTE : "",
    network,
    account: p.claude ? spawnAccountLine(p, x.chosen, x.accounts, host) : "",
    // The desktop dialog says "starting"; the phone's words stay (Plan 7, founder call 1: `desktop` is set by the caller).
    store: spawnStoreLocked(x.creds) && cloud.length ? { v: "credential store locked — unlock before " + (x.desktop ? "starting" : "spawn"), tone: "warn" } : null,
  };
}

const SPAWN_CLAUDE_HOME = "~/.claude";
// spawnAccountLine: the reach box's Account row for a claude profile. `chosen` is the account the dialog has picked (it
// wins over the profile's pin as the name); boxLoginState still reads the profile's OWN pin, so a pinned profile with
// `default` chosen is never guessed at (it says "" and the row is the bare name). Host: the name, or the ~/.claude text.
function spawnAccountLine(p, chosen, accounts, host) {
  const name = spawnDep("acctCanonical", "./accounts.js")(String(chosen || p.account || "") || "default", accounts);
  if (host) return name === "default" ? "default (" + SPAWN_CLAUDE_HOME + ")" : name;
  const st = spawnDep("boxLoginState", "./boxlogin.js")(p, name, accounts);
  if (st === "none") return name + " · no token for boxes (a box asks you to log in)";
  if (st === "token") {
    if (name === "default") {
      if (spawnDep("boxLoginNamesSecret", "./boxlogin.js")(p)) return "default · token from this project's secrets";
      // With the accounts not read, nothing says whose token it is.
      if (!spawnDep("boxLoginUsesDefaultToken", "./boxlogin.js")(p, accounts)) return "default";
    }
    return name + " · setup-token";
  }
  if (st === "locked") return name + " · setup-token (store locked)";
  return name;
}
// spawnExpand: `text` with its leading `short` path put back as `full`; text that does not start with `short` (or an
// absent `full`) comes back as it was, so a tooltip never says more than the row does.
function spawnExpand(text, short, full) {
  return short && full && text.startsWith(short) ? full + text.slice(short.length) : text;
}

// reachWorkHome: where a private copy's work goes, for the Work home row. A copy that cannot push and brings its branches
// home says so in the spec's words; every other case is workHomeSuffix's (a PR copy, auto-return off), minus its " · ".
function reachWorkHome(p, repo) {
  const pr = !!(p && p.clone_of && p.github_write);
  if (p && p.auto_return && !pr) return "as box/<branch> branches in " + repo;
  return spawnDep("workHomeSuffix", "./workhome.js")(p, pr).replace(/^ · /, "");
}

// reachRows: the rows of the "What it gets" box, projected from
// reachModel (one line per fact; the profile page draws the same model in blocks).
//   profile  the ProfileView, as the server has it (its own account pin included)
//   chosen   the account the form currently shows, if any: the Account row's name (the profile's pin is still what the
//            login rule reads)
//   accounts GET /api/accounts: the Account row on Box says whether that account has a token
//   tier     "box" | "host" as the form currently has it
//   cwd      the workspace as it is to be shown (home written ~)
//   cwdFull  the same workspace as the field holds it: the row's tooltip says this one
//   clone    the desktop card's answer: false reads the profile without its copy (no Original, no shared files), true adds
//            Work home after Original, undefined (the phone) lets the profile decide
//   meta     /api/meta: aws_connections [{name, prod, write_capable}], static_tokens
//   creds    GET /api/credentials, or null when it could not be read:
//            store {initialized, locked, platform}, aws [{name, prod, elevate{max_minutes}}]
//   bundleImports  /api/meta bundle_imports: lists the CLAUDE.md imports row
// A row is {k, id, v, prod?, name?, tone?, full?, path?}: `id` declares the row's kind (files, original, workhome, aws, github,
// tokens, reads, imports, websites, account, store) and the glyph comes from it, never from the label `k`; `full` is the tooltip text when it is longer than `v` (a path
// not abbreviated), `path` the part of `v` drawn as machine text. An AWS row with prod set is drawn by the
// caller as name + a red PROD tag + the rest of v (v starts with name). `danger` is
// the part of v drawn red: the full-access label of a connection the server marks
// full_access. tone: "warn" (amber, needs you). Containment is never coloured: red
// is for PROD and write only (the PROD flag, full access), a host session is told
// in words.
// Reads, Imports and Websites come after Tokens; on host there are no Reads or Imports, and Websites says not contained.
// copyOf (reachRows only, with clone: true on a Box session whose profile holds no copy yet): the repo a private copy will be made
// of, as shown (~ for home). It turns Files into the copy and adds Original and Work home before the copy exists.
// signin (an AWS row only, never "this machine's login"): reachSignIn's line for that connection, read at x.nowMs
// (a number, else Date.now()).
// #375, #414: the per-kind choice on a Host start, which the Host card's Change opens (spec §7). A kind is offered when the
// project binds it, whether or not this machine's own login was detected (the server takes an explicit host_own_login for any bound
// kind; only the absent-field default reads the detection, ownLoginDefault). Tokens always go through the binding, so they never
// are. The words are the spec's: "your login" and "the project's binding", the GitHub one with OWN_LOGIN_NO_PUSH when it cannot
// push, the AWS one with its connections' names.
const OWN_LOGIN_YOURS = "your login";
const OWN_LOGIN_PROJECT = "the project's binding";
const OWN_LOGIN_NO_PUSH = " (read only, cannot push)";
const OWN_LOGIN_ONCE = "For this start only.";
const OWN_LOGIN_VALUE = "this machine's login";
// ownLoginChoices: -> [{kind, label, note}], GitHub then AWS; `note` is what follows OWN_LOGIN_PROJECT on the binding's radio.
function ownLoginChoices(profile) {
  const p = profile || {};
  const out = [];
  if (spawnNames(p.github_owners).length) {
    out.push({ kind: "github", label: "GitHub", note: p.github_write === true ? "" : OWN_LOGIN_NO_PUSH });
  }
  const aws = spawnNames(p.aws_connections);
  if (aws.length || p.aws_inline) out.push({ kind: "aws", label: "AWS", note: aws.length ? " " + aws.join(", ") : "" });
  return out;
}

// ownLoginDefault: the kinds a Host start takes from this machine's login when the request does not say (D8, the server's
// defaultOwnLogin, session/ownlogin.go): GitHub when the project binds it and this machine has its own GitHub login. AWS never.
function ownLoginDefault(profile, machine) {
  const p = profile || {};
  return spawnNames(p.github_owners).length && Array.isArray(machine) && machine.includes("github") ? ["github"] : [];
}

// reachInput: reachModel's input with the profile read for this session: clone: false is a session in the workspace itself (Box ·
// in place), so the profile is read as if it had no copy: no Original row and the original's shared files are not read.
// undefined is the profile deciding, as on the phone. Shared by reachRows and reachSummary, so the two never disagree.
function reachInput(o) {
  const x = o || {};
  if (x.clone === false && x.profile && (x.profile.clone_of || x.profile.clone_share)) {
    const bare = Object.assign({}, x.profile);
    delete bare.clone_of;
    delete bare.clone_share;
    return Object.assign({}, x, { profile: bare });
  }
  return x;
}

// The box's heading (spec §7): closed to one line, "What it gets: ...", by default.
const REACH_TITLE = "What it gets";

// reachWebsites: the websites a bound box reaches on top of the built-in list, for the summary line ("+ N") and the Websites row
// alike, so the two cannot disagree: the project's own (egress_allow), the hosts its bindings add (the view's binding_hosts: an AWS
// connection's or the legacy AWS binding's egress_allow, the GitHub binding's, its token entries' hosts; L1) and its tokens' hosts
// (/api/meta static_tokens, for a view without binding_hosts), once each. m is reachModel's, x its input.
function reachWebsites(m, x) {
  const hosts = new Set(m.reachable.filter((i) => i.kind === "Domain").map((i) => i.name));
  const p = x && x.profile && typeof x.profile === "object" ? x.profile : {};
  for (const h of Array.isArray(p.binding_hosts) ? p.binding_hosts : []) if (typeof h === "string" && h !== "") hosts.add(h);
  const tokens = x && x.meta && Array.isArray(x.meta.static_tokens) ? x.meta.static_tokens : [];
  for (const it of m.cloud.filter((i) => i.kind === "Token")) {
    const t = tokens.find((e) => e && e.name === it.name);
    for (const h of spawnTokenHosts(t && t.hosts)) hosts.add(h);
  }
  return [...hosts];
}

// reachMCP: the remote MCP servers a Box start would leave out (#409), as accessmodel.js' mcpLeftOutLines has them, or null: on
// Host nothing is left out, and no rows (the preview not asked or not answered) say nothing. x is reachInput's.
function reachMCP(x) {
  if (x.tier === "host" || !Array.isArray(x.mcpRows) || !x.mcpRows.length) return null;
  const p = x.profile && typeof x.profile === "object" ? x.profile : null;
  return spawnDep("mcpLeftOutLines", "./accessmodel.js")(x.mcpRows, p, p ? p.name : "");
}

// reachMcpNames: the servers the library preview says load, by server name: its `mcp` is [{name, entry}] (#448: an entry with several chosen
// tokens is one server each, named by the server-name rule, so the entry's name is not the server's). An item with no name is skipped.
function reachMcpNames(l) {
  return (l && Array.isArray(l.mcp) ? l.mcp : []).map((m) => (m && typeof m === "object" ? m.name : "")).filter((n) => typeof n === "string" && n !== "");
}

// The Library's words while a Box start has no preview (libraryState "waiting"), and after none came ("failed").
const REACH_LIB_WAIT = {
  waiting: { part: "library: loading…", row: "Loading the library…" },
  failed: { part: "library: not read", row: "Could not read the library. Reopen to retry." },
};
const reachLibWait = (x) => ((x.tier !== "host" || reachHasLibrary(x.profile)) && !x.library && REACH_LIB_WAIT[x.libraryState]) || null;

// reachHasLibrary: the project turns on a Library entry. On Host the Library is read and said of such a project only (#485).
function reachHasLibrary(p) {
  return !!p && Array.isArray(p.library) && p.library.length > 0;
}

// reachHostLibrary: reachLibrary for a Host start (#485), from the preview read with tier=host: the skills that load, each by the call
// name the server gives it (skill_calls), then everything left out (accessmodel.js accHostLibraryLeft). A Host session takes no other
// kind, so those lists are empty.
function reachHostLibrary(l) {
  const calls = l.skill_calls && typeof l.skill_calls === "object" ? l.skill_calls : {};
  const skills = (Array.isArray(l.skills) ? l.skills : []).filter((n) => typeof n === "string" && n !== "")
    .map((n) => (Object.prototype.hasOwnProperty.call(calls, n) && typeof calls[n] === "string" && calls[n] !== "" ? calls[n] : n));
  const left = spawnDep("accHostLibraryLeft", "./accessmodel.js")(l.left_out);
  if (!skills.length && !left.lines.length) return null;
  return { mcp: [], skills, plugins: [], folders: [], tools: [], lines: left.lines.length ? { lines: left.lines, note: "" } : null,
    skillLeft: left.skills, entryLeft: left.entries, pluginLeft: 0, folderLeft: 0, toolLeft: 0, notCarried: 0 };
}

// reachLibrary: what the Library adds to a start, as the preview /api/profiles/<name>/library answered, or null: no answer (not asked,
// failed, or empty) says nothing. The answer of one tier is never drawn for the other: a Host one is marked tier "host" (spawnpanel.js).
// x is reachInput's; x.library = {mcp, skills, plugins?, folders?,
// tools?, left_out, remote?, not_carried?}. folders is [{name, programs}] and so is tools (programs a list); their left_out entries are
// lines under the row too. A tool_shadow line is one program of a tool or folder that does load: it is never counted as left out.
// R14: its skill-kind and plugin left_out entries are drawn under the Library row (`lines`, accessmodel.js' mcpLeftOutLines model, never an Allow).
// A plugin's loaded server is an `mcp` item with plugin: true: it is the plugin's, so it is neither counted nor named as an MCP server (the
// plugin is: `plugins`). skillLeft and pluginLeft are the lines of each kind, for the two amber words (P30 counts plugin lines, not plugins).
// Library slice 2 Part B (Q6, R16): the account's own items its boxes no longer get (not_carried) are plain lines after those, phone words
// when x.desktop is not set; they alone make the row (notCarried: their lines, for the row's value and N3).
function reachLibrary(x) {
  const l = x.library && typeof x.library === "object" ? x.library : null;
  if (!l || (x.tier === "host") !== (l.tier === "host")) return null;
  if (x.tier === "host") return reachHostLibrary(l);
  const names = (v) => (Array.isArray(v) ? v.filter((n) => typeof n === "string" && n !== "") : []);
  const mcp = (Array.isArray(l.mcp) ? l.mcp : []).filter((m) => m && typeof m === "object" && m.plugin !== true).map((m) => m.name).filter((n) => typeof n === "string" && n !== "");
  const skills = names(l.skills);
  const plugins = names(l.plugins);
  const folders = names((Array.isArray(l.folders) ? l.folders : []).map((f) => f && f.name));
  const tools = names((Array.isArray(l.tools) ? l.tools : []).map((t) => t && t.name));
  const left = Array.isArray(l.left_out) ? l.left_out : [];
  const lineOf = spawnDep("mcpLeftOutLines", "./accessmodel.js");
  // mcpLeftOutLines takes MCP items; a skill entry's kind is dropped so its code and name give the line. A plugin's are named "<plugin>/<server>".
  const sk = lineOf(left.filter((e) => e && e.kind === "skill").map((e) => Object.assign({}, e, { kind: undefined })), null, "");
  const pl = lineOf(spawnDep("pluginLeftOutItems", "./accessmodel.js")(left), null, "");
  const fl = lineOf(left.filter((e) => e && e.kind === "folder").map((e) => Object.assign({}, e, { kind: undefined })), null, "");
  const tl = lineOf(left.filter((e) => e && e.kind === "tool").map((e) => Object.assign({}, e, { kind: undefined })), null, "");
  const gone = (m) => (m ? m.lines.filter((line) => line.code !== "tool_shadow") : []);
  const nc = spawnDep("notCarriedLines", "./accessmodel.js")(l.not_carried, !!x.desktop);
  const lines = sk || pl || fl || tl || nc.length ? { lines: (sk ? sk.lines : []).concat(pl ? pl.lines : [], fl ? fl.lines : [], tl ? tl.lines : [], nc), note: "" } : null;
  return mcp.length || skills.length || plugins.length || folders.length || tools.length || lines
    ? { mcp, skills, plugins, folders, tools, lines, skillLeft: sk ? sk.lines.length : 0, pluginLeft: pl ? pl.lines.length : 0, folderLeft: gone(fl).length, toolLeft: gone(tl).length, notCarried: nc.length }
    : null;
}

// reachVia: the Library servers that need a token and load, as lines of the MCP row ("<name> — <host> through CuliBox"),
// or []. CuliBox reaches them for the box, so these are loaded entries: they are never in the left-out rows (reachMCP) and never counted
// by the summary's "N MCP servers left out". x.library.remote is the preview's [{name, host}]; an item without both is skipped.
function reachVia(x) {
  const l = x.library && typeof x.library === "object" ? x.library : null;
  if (x.tier === "host" || !l || !Array.isArray(l.remote)) return [];
  return l.remote
    .filter((r) => r && typeof r === "object" && typeof r.name === "string" && r.name !== "" && typeof r.host === "string" && r.host !== "")
    .map((r) => spawnDep("accLoadedLine", "./accessmodel.js")(r.name, r.host));
}

// reachLeftOut: the New session's left-out MCP rows: what the project's own preview left out today, then the library preview's
// left_out (a credential, a token choice, an entry the image lacks) when it is an MCP server (a missing kind is one: an older server;
// skill-kind entries are the Library row's lines, reachLibrary). One row per server, reason, host, port and provider; null when none.
// A server of the project's own that the library replaces (its name is in the preview's loaded mcp list) is neither shown nor
// counted: the spawn uses the library's, so "not allowed" for the user's would be wrong. A library entry that is itself left out stays.
function reachLeftOut(rows, library) {
  const seen = new Set();
  const out = [];
  const lib = library && Array.isArray(library.left_out) ? library.left_out : [];
  const loaded = new Set(reachMcpNames(library));
  const own = (Array.isArray(rows) ? rows : []).filter((r) => !(r && typeof r === "object" && loaded.has(r.name)));
  for (const r of own.concat(lib)) {
    if (!r || typeof r !== "object") continue;
    // A skill's, a plugin's (a plugin's server too, kind "mcp" with plugin: true), a folder's and a tool's lines are the Library row's,
    // reachLibrary.
    if (r.kind === "skill" || r.kind === "plugin" || r.kind === "folder" || r.kind === "tool" || r.plugin === true) continue;
    const key = [r.name, r.code, r.host || "", r.port || "", r.provider || ""].join("\u0000");
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(r);
  }
  return out.length ? out : null;
}

// reachSummary: the one line the box shows while closed, as parts (spec §7): the AWS connections (a full-access one in the danger
// tone, "AWS prod-admin (full access)"), GitHub, each token, "N folders it can read", and the websites it can reach. The caller
// draws the title before and the chevron after. o is reachModel's input, plus ownLogin as reachRows reads it: on Host, a kind
// on this machine's login says "your login" and AWS then lists no connection (R4). Websites: "not contained" on Host, "any
// public website" for an open box, else "built-in list" plus the project's own websites and its tokens' hosts as "+ N"; a profile
// that says nothing about its network adds no websites part. R16: what needs the user is in the line too, in amber ("warn"): an AWS
// connection whose sign-in does ("AWS staging-read (sign-in: expired)", x.creds read at x.nowMs as reachRows does) and, last, the
// locked store. A Box start that adds Library entries says so after the websites ("library: 1 MCP server, 2 skills"), and one that
// would leave remote MCP servers out says so in amber after that (#409).
// -> [{t, tone?: "danger" | "warn"}]
function reachSummary(o) {
  const x = reachInput(o);
  const m = reachModel(x);
  const own = x.tier === "host" && Array.isArray(x.ownLogin) ? x.ownLogin : [];
  const nowMs = typeof x.nowMs === "number" ? x.nowMs : Date.now();
  const out = [];
  const aws = m.cloud.filter((i) => i.kind === "AWS" || i.kind === "Old-style AWS");
  if (aws.length && own.includes("aws")) out.push({ t: "AWS your login" });
  else {
    for (const it of aws) {
      // R16: a sign-in that needs the user says so in the line, as the row's own "Sign-in: ..." does, in amber (full access keeps red).
      const s = reachSignIn(it.name, x.creds, nowMs);
      const ask = reachSignInNeedsYou(s) ? " (sign-in: " + s.text + ")" : "";
      if (it.facts.fullAccess) out.push({ t: "AWS " + it.name + " (full access)" + ask, tone: "danger" });
      else out.push(ask ? { t: "AWS " + it.name + ask, tone: "warn" } : { t: "AWS " + it.name });
    }
  }
  const gh = m.cloud.filter((i) => i.kind === "GitHub");
  if (gh.length) out.push({ t: own.includes("github") ? "GitHub your login" : "GitHub " + gh.map((i) => i.name).join(", ") });
  for (const it of m.cloud.filter((i) => i.kind === "Token")) out.push({ t: "token " + it.name });
  const folders = m.reachable.filter((i) => i.kind === "Folder" || i.original === true).length;
  if (folders) out.push({ t: folders + (folders === 1 ? " folder" : " folders") + " it can read" });
  if (x.tier === "host") {
    out.push({ t: "websites: not contained" });
  } else if (m.network && m.network.open) {
    out.push({ t: "websites: any public website" });
  } else if (m.network) {
    const n = reachWebsites(m, x).length;
    out.push({ t: "websites: built-in list" + (n ? " + " + n : "") });
  }
  const lib = reachLibrary(x);
  if (lib) {
    const added = spawnDep("libCount", "./librarymodel.js")(lib.mcp, lib.skills, lib.plugins, lib.folders, lib.tools);
    if (added) out.push({ t: added });
    if (lib.skillLeft) out.push({ t: spawnDep("skillLeftOutWord", "./accessmodel.js")(lib.skillLeft), tone: "warn" });
    if (lib.pluginLeft) out.push({ t: spawnDep("pluginLeftOutWord", "./accessmodel.js")(lib.pluginLeft), tone: "warn" });
    if (lib.folderLeft) out.push({ t: spawnDep("libfLeftOutWord", "./libraryfolders.js")(lib.folderLeft), tone: "warn" });
    if (lib.toolLeft) out.push({ t: spawnDep("libtLeftOutWord", "./librarytools.js")(lib.toolLeft), tone: "warn" });
    if (lib.entryLeft) out.push({ t: spawnDep("entryLeftOutWord", "./accessmodel.js")(lib.entryLeft), tone: "warn" });
  }
  const wait = reachLibWait(x);
  if (wait) out.push({ t: wait.part, tone: "muted" });
  const mcp = reachMCP(x);
  if (mcp) out.push({ t: spawnDep("mcpLeftOutWord", "./accessmodel.js")(mcp.lines.length), tone: "warn" });
  // R16: the locked store is the Store row's "needs you", in amber.
  if (m.store && m.store.tone === "warn") out.push({ t: "credential store locked", tone: "warn" });
  // N3: the closed line ends with how many of the user's own items no longer come along, in amber: the Q6 lines are one
  // click away. `closed`: the part is drawn only while the box is closed (open, the lines say it there).
  const nc = lib && lib.notCarried ? spawnDep("notCarriedSum", "./accessmodel.js")(x.library.not_carried) : "";
  if (nc) out.push({ t: nc, tone: "warn", closed: true });
  return out;
}

// reachSignInNeedsYou: an AWS sign-in line (reachSignIn) that needs the user: amber (expired, ends within 15 minutes, never signed
// in, a broken SSO profile) or one that offers Sign in.
function reachSignInNeedsYou(s) {
  return !!s && (s.tone === "warn" || s.needsSignIn === true);
}

// reachNeedsYou: any of reachRows' rows needs the user (R16): a warn row (the locked store, a box that is needed) or an AWS sign-in
// that needs you. The closed "What it gets" box then opens by default, so the state is not one click away.
function reachNeedsYou(rows) {
  return (Array.isArray(rows) ? rows : []).some((r) => !!r && (r.tone === "warn" || reachSignInNeedsYou(r.signin)));
}

function reachRows(o) {
  const x = reachInput(o);
  const m = reachModel(x);
  const shortOf = spawnDep("shortPath", "./fsops.js");
  const files = { k: "Files", id: "files", v: m.files };
  // The workspace is drawn short (~/…), its tooltip long: `full` is the same text with the path as the field holds it,
  // `path` the part of `v` drawn as machine text. Neither is sent when there is no workspace, or on the host.
  if (x.tier !== "host" && x.cwd) {
    files.path = x.cwd;
    const full = spawnExpand(m.files, x.cwd, x.cwdFull);
    if (full !== m.files) files.full = full;
  }
  const rows = [files];
  // Box · clone picked on a git repo, before the copy exists (copyOf, the repo top): the session runs in a private copy made at
  // Start, so the repo itself is never "read/write" here. The caller sends copyOf only when Start will make a new copy, and that
  // includes a profile whose copy is of ANOTHER repo (its own rows would describe the wrong repo); a profile whose copy is of this
  // repo gets no copyOf and keeps its own rows below. The files row is the copy; the original's history is read-only.
  if (x.copyOf && x.clone === true && x.tier !== "host") {
    files.v = "a private copy of " + x.copyOf + ", made when you start · read/write";
    files.path = x.copyOf;
    delete files.full;
    rows.push({ k: "Original", id: "original", v: x.copyOf + "/.git read-only · the box cannot change your history", path: x.copyOf + "/.git" });
    rows.push({ k: "Work home", id: "workhome", v: "as box/<branch> branches in " + x.copyOf });
  } else if (m.original) {
    const clone = String(x.profile && x.profile.clone_of || "");
    const row = { k: "Original", id: "original", v: m.original, path: shortOf(clone) + "/.git" };
    const full = spawnExpand(m.original, shortOf(clone), clone);
    if (full !== m.original) row.full = full;
    rows.push(row);
    if (x.clone === true) rows.push({ k: "Work home", id: "workhome", v: reachWorkHome(x.profile, shortOf(clone)) });
  }

  // #375: on Host only, a kind on this machine's login is one row saying so (no connection, no full-access part).
  const own = x.tier === "host" && Array.isArray(x.ownLogin) ? x.ownLogin : [];
  const nowMs = typeof x.nowMs === "number" ? x.nowMs : Date.now();
  let ownAws = false;
  for (const it of m.cloud.filter((i) => i.kind === "AWS" || i.kind === "Old-style AWS")) {
    if (own.includes("aws")) {
      if (!ownAws) rows.push({ k: "AWS", id: "aws", v: OWN_LOGIN_VALUE });
      ownAws = true;
      continue;
    }
    const f = it.facts;
    let v = it.name + " · read";
    if (f.fullAccess) v = it.name + " · " + spawnFullText();
    else if (f.direct) v += " only · SSO role directly";
    else if (f.write) v += " · write only after you elevate" + (f.max ? " (max " + f.max + " min)" : "");
    else v += " only";
    const row = { k: "AWS", id: "aws", v, name: it.name };
    if (f.prod) row.prod = true;
    if (f.fullAccess) row.danger = spawnFullText(); // the server's full_access only
    const signin = reachSignIn(it.name, x.creds, nowMs);
    if (signin) row.signin = signin;
    rows.push(row);
  }

  const gh = m.cloud.filter((i) => i.kind === "GitHub");
  if (gh.length) rows.push({ k: "GitHub", id: "github", v: own.includes("github") ? OWN_LOGIN_VALUE : ghReachValue(gh.map((i) => i.name), gh[0].facts.write, gh[0].facts.pat) });

  const tokens = m.cloud.filter((i) => i.kind === "Token");
  if (tokens.length) rows.push({ k: "Tokens", id: "tokens", v: tokens.map((i) => i.name).join(", ") });

  const names = (kinds) => m.reachable.filter((i) => kinds.includes(i.kind)).map((i) => i.name);
  const reads = m.reachable.filter((i) => i.kind === "Folder" || i.original === true).map((i) => i.name);
  if (reads.length) rows.push({ k: "Reads", id: "reads", v: reads.join(", "), path: reads.join(", ") });
  if (m.reachable.some((i) => i.kind === "Files" && i.original !== true)) rows.push({ k: "Imports", id: "imports", v: "CLAUDE.md imports, read-only copies" });
  // One Websites row (spec §6 words: "Websites" replaces Domain / allowlist / Network), in the summary line's words: not contained on
  // Host, any public website for an open box, else the built-in list plus the same websites the summary counts (reachWebsites).
  const sites = reachWebsites(m, x);
  if (x.tier === "host") rows.push({ k: "Websites", id: "websites", v: "not contained" });
  else if (m.network && m.network.open) rows.push({ k: "Websites", id: "websites", v: "any public website" });
  else if (m.network) rows.push({ k: "Websites", id: "websites", v: "built-in list" + (sites.length ? " + " + sites.join(", ") : "") });
  else if (sites.length) rows.push({ k: "Websites", id: "websites", v: sites.join(", ") }); // no posture known (an old view): the list alone

  // What the Library adds to this start, right after Websites.
  const lib = reachLibrary(x);
  if (lib) {
    const row = { k: "Library", id: "library", v: spawnDep("libReachValue", "./librarymodel.js")(lib.mcp, lib.skills, lib.plugins, lib.folders, lib.tools) };
    // R16: a row made by the not-carried lines alone (nothing turned on, nothing left out) says so as the project's Library block does.
    if (!row.v && lib.notCarried && !lib.skillLeft && !lib.pluginLeft && !lib.folderLeft && !lib.toolLeft) row.v = spawnNothingOn();
    if (lib.lines) row.libLines = lib.lines; // R14: the skills, plugin parts, folders and tools it left out, one line each under the value
    rows.push(row);
  }

  const wait = reachLibWait(x);
  if (wait) rows.push({ k: "Library", id: "library", v: wait.row, tone: "muted" });

  // #409: the remote MCP servers this Box start leaves out, one line each (the row is closed with the box; it does not need you).
  // 1b: the servers CuliBox reaches for the box come first, then the left-out ones; the row is there for either.
  const mcp = reachMCP(x);
  const via = reachVia(x);
  if (mcp || via.length) {
    const lines = via.concat(mcp ? mcp.lines : []);
    rows.push({ k: "MCP", id: "mcp", v: lines.map((l) => l.text).join("; "), mcp: { lines, note: mcp ? mcp.note : "" }, project: x.profile && x.profile.name ? x.profile.name : "" });
  }

  if (m.account) {
    const row = { k: "Account", id: "account", v: m.account };
    if (m.account.includes(SPAWN_CLAUDE_HOME)) row.path = SPAWN_CLAUDE_HOME; // "default (~/.claude)": the folder is machine text
    rows.push(row);
  }
  if (m.store) rows.push({ k: "Store", id: "store", v: m.store.v, tone: m.store.tone });
  return rows;
}

// reachSignIn: the sign-in line of one AWS connection in the reach box, from the credentials list's entry of that
// name. Null when there is no list, no such entry, or its config is not "ok" (a broken connection has no sign-in worth
// offering). `profile` is the source profile Sign in would start; with none there is nothing to sign in to, so
// needsSignIn is false whatever the state says.
//  -> null | { text, tone, needsSignIn, profile }
function reachSignIn(name, creds, nowMs) {
  const list = creds && Array.isArray(creds.aws) ? creds.aws : [];
  const entry = list.find((a) => a && a.name === name);
  if (!entry || entry.status !== "ok") return null;
  const w = spawnDep("ssoSignInWhen", "./elevation.js")(entry.signin, nowMs);
  if (!w) return null;
  const profile = typeof entry.source_profile === "string" ? entry.source_profile : "";
  return { text: w.text, tone: w.tone, needsSignIn: w.needsSignIn && profile !== "", profile };
}

// pickSpawnProfile: the profile the dialog opens on. The last used one when it
// still exists, otherwise the first that is not the quick-shell profile; the
// shell profile is never the default pick, even when it was the last used (it
// is one click away in the list). `tried` (a profile the copy dialog made for a
// start that then failed) wins while it exists and is not the shell profile.
function pickSpawnProfile(profiles, last, shellProfile, tried) {
  const list = Array.isArray(profiles) ? profiles : [];
  if (typeof tried === "string" && tried !== "" && tried !== shellProfile && list.some((p) => p.name === tried)) return tried;
  const lastName = last && typeof last.agent === "string" ? last.agent : "";
  if (lastName && lastName !== shellProfile && list.some((p) => p.name === lastName)) return lastName;
  const first = list.find((p) => p.name !== shellProfile);
  if (first) return first.name;
  return list.length ? list[0].name : "";
}

// spawnCwdChoice: the workspace the dialog opens on, and where it came from (the help line under the field says
// so: "From the project", "Last used"). The profile's own default wins (it always did); then the last spawn's
// directory, but only when that spawn was of THIS profile, so a leftover directory of another profile is never
// prefilled; then o.configCwd (the config's top-level default_cwd, "" when unset); then the first workspace usable on the tier.
//   o.skipScratch (default false; the desktop passes true): a last directory under /tmp is not prefilled either (the
//   session of a throwaway run, F38: it reads as a leftover test path). Off, the answer is the one the dialog always
//   gave, which is what the phone keeps.
//   -> {cwd, source: "profile" | "last" | "config" | "default"}
function spawnCwdChoice(o) {
  const x = o || {};
  const p = x.profile || {};
  if (p.default_cwd) return { cwd: p.default_cwd, source: "profile" };
  const last = x.last;
  if (last && last.cwd && p.name && last.agent === p.name && !(x.skipScratch === true && spawnScratchCwd(last.cwd))) return { cwd: last.cwd, source: "last" };
  if (typeof x.configCwd === "string" && x.configCwd !== "") return { cwd: x.configCwd, source: "config" };
  return { cwd: spawnDep("defaultWorkspace", "./tier.js")(x.workspaces || [], x.tier), source: "default" };
}

// spawnCwdReselect: the profile was switched while the dialog was open and the new one has no default_cwd. What the field
// holds is only kept when the user put it there: a folder the dialog (or the previous profile) filled in is another
// profile's leftover, which spawnCwdChoice never prefills, so the choice made at open is made again for the new profile.
// The field counts as "filled in" while its source is "profile", "last" or "config" and both the resolved folder (o.cwd) and the text
// in the box (o.text) still equal what was filled (o.prefill); anything typed, picked or carried over (a Duplicate has no
// source) is the user's and stays: null. Takes spawnCwdChoice's fields too.
//   -> {cwd, source} | null
function spawnCwdReselect(o) {
  const x = o || {};
  if (x.source !== "profile" && x.source !== "last" && x.source !== "config") return null;
  const prefill = String(x.prefill == null ? "" : x.prefill);
  if (String(x.cwd == null ? "" : x.cwd) !== prefill || String(x.text == null ? "" : x.text) !== prefill) return null;
  return spawnCwdChoice(x);
}

// spawnGroupHolds: the folder is still the one a workspace group's + put in the field. Same test as spawnCwdReselect's
// "still holds its prefill", for the "group" source: the source is "group", something was prefilled, and both the resolved
// folder (o.cwd) and the text in the box (o.text) still equal it. A profile switch keeps such a folder.
//   -> boolean
function spawnGroupHolds(o) {
  const x = o || {};
  if (x.source !== "group") return false;
  const prefill = String(x.prefill == null ? "" : x.prefill);
  return prefill !== "" && String(x.cwd == null ? "" : x.cwd) === prefill && String(x.text == null ? "" : x.text) === prefill;
}

// spawnBoxOwnedHit: the box-owned copy a host-tier folder is in, from the profiles the page already has: the default_cwd of
// every profile with clone_of is a copy a box writes in. internal/clone BoxOwned is the server's check (it also follows
// symlinks and reads the clone-dirs record, which no profile list carries); this is the advance notice, so only the plain
// path is compared, by whole components ("/c/infra2" is not inside "/c/infra"). The deepest copy wins. Host tier only: a
// boxed session in a copy is what the copy is for.
//   -> {dir, of} | null
function spawnBoxOwnedHit(cwd, tier, profiles) {
  if (tier !== "host" || typeof cwd !== "string" || cwd.trim() === "") return null;
  const clean = (p) => String(p).trim().replace(/\/+/g, "/").replace(/(.)\/$/, "$1");
  const at = clean(cwd);
  let best = null;
  for (const p of Array.isArray(profiles) ? profiles : []) {
    if (!p || typeof p.clone_of !== "string" || p.clone_of === "" || typeof p.default_cwd !== "string" || p.default_cwd.trim() === "") continue;
    const dir = clean(p.default_cwd);
    if (at !== dir && !(dir === "/" || at.startsWith(dir + "/"))) continue;
    if (!best || dir.length > best.dir.length) best = { dir, of: p.clone_of };
  }
  return best;
}

// spawnBoxOwnedLine: the line under the Workspace field for a spawnBoxOwnedHit, before the server has to refuse it.
// locked: the folder is a past conversation's and cannot be another one.
function spawnBoxOwnedLine(hit, locked) {
  const short = spawnDep("shortPath", "./fsops.js");
  return "Host sessions can't run in a box's private copy (" + short(hit.dir) + ")." + (locked ? "" : " Use the original folder instead: " + short(hit.of) + ".");
}

// spawnScratchCwd: /tmp itself or anything under it, whole components ("/tmpfoo" is not scratch).
function spawnScratchCwd(p) {
  const t = String(p).replace(/\/+$/, "");
  return t === "/tmp" || t.startsWith("/tmp/");
}

// pickSpawnCwd: the workspace alone.
function pickSpawnCwd(o) {
  return spawnCwdChoice(o).cwd;
}

// spawnWsNoteFor: the help line under the Workspace field while it still holds what the dialog opened on (frames
// M4.1 and M4.2): "Last used · 48 project roots · type to filter · ↵ to pick", "From the project · type to
// filter · ↵ to pick" (no count: the profile named the folder, the roots are not what is being offered),
// "Default folder · type to filter · ↵ to pick" (source "config": the configured default folder, no count
// either), and the plain caption for a default. "group" (a group header's +) names the folder's last segment: the field shows the full path.
function spawnWsNoteFor(source, count, cwd) {
  const idle = spawnDep("spawnWsIdleNote", "./dirpicker.js");
  if (source === "group") {
    const seg = String(cwd || "").replace(/\/+$/, "").split("/").pop();
    return "From the " + seg + " group's + \u00b7 type to change";
  }
  if (source === "last") return "Last used · " + idle(count);
  if (source === "profile") return "From the project · type to filter · \u21b5 to pick";
  if (source === "config") return "Default folder · type to filter · ↵ to pick";
  return idle(count);
}

// spawnAcctHint: the one line under the Agent account row, or null. o = {profile, chosen, accounts, where}.
//   {kind:"locked", text}                    the chosen account's token is in the locked store, or (inside a box) the profile's own is;
//                                            default's own locked token matters to a Host session only once this machine's
//                                            login has ended;
//   {kind:"nologin", account, uses}          the account a box would use (`chosen`, any account) has no Claude token; `uses` are the
//                                            token accounts that would work instead, in list order (never `chosen`);
//   {kind:"combine", account, text}          a Host session on claude-box while its Combine question is unanswered: the chats
//                                            of ~/.claude are not in that account's folder.
// boxlogin.js' boxLoginState is the one rule: it says "" (draw nothing) when the page cannot tell, so a shell, any other agent or a
// pinned profile whose secrets hide the answer never gets the line. A host /login is no box token, so every account without one is
// said, not only `default`.
const SPAWN_ACCT_LOCKED = "This account needs the store unlocked.";
const SPAWN_ACCT_HOST_LOCKED = "Unlock the store and this session signs in with your box token.";
const SPAWN_ACCT_COMBINE = "Chats you had outside CuliBox are not listed here.";
function spawnAcctHint(o) {
  const x = o || {};
  const p = x.profile || {};
  const accounts = Array.isArray(x.accounts) ? x.accounts : [];
  const chosen = spawnDep("acctCanonical", "./accounts.js")(x.chosen || "default", accounts);
  const mine = accounts.find((a) => a && a.name === chosen);
  const inBox = !!x.where && x.where.runtime === "box";
  if (mine && mine.login_state === "token_locked") {
    if (chosen !== "default") return { kind: "locked", text: SPAWN_ACCT_LOCKED };
    if (!inBox) {
      // Unlocking changes nothing for a project with a Claude secret or folder of its own.
      const own = spawnDep("hostLoginIsOwn", "./boxlogin.js")(p);
      return p.box_claude_credential && !own && spawnDep("acctHostLoginGone", "./accounts.js")(mine) ? { kind: "locked", text: SPAWN_ACCT_HOST_LOCKED } : null;
    }
  }
  if (!inBox) {
    // Only the server's claude-box entry carries `combine`.
    return mine && mine.combine === "offer" && profHasAgentLogin(p) ? { kind: "combine", account: chosen, text: SPAWN_ACCT_COMBINE } : null;
  }
  const st = spawnDep("boxLoginState", "./boxlogin.js")(p, chosen, accounts);
  if (st === "locked") return { kind: "locked", text: SPAWN_ACCT_LOCKED };
  if (st !== "none") return null;
  const byName = new Map(accounts.map((a) => [a && a.name, a]));
  const uses = spawnDep("acctChoices", "./accounts.js")(accounts).filter((n) => {
    const ls = byName.get(n) && byName.get(n).login_state;
    return n !== chosen && (ls === "token" || ls === "token_locked");
  });
  return { kind: "nologin", account: chosen, uses };
}

// spawnShareHint: the line about a shared read-only path (clone_share) that the repo already tracks (#410), or null. The copy has the
// file already, so sharing it only makes it read-only for the box. o = {profile, isClone, tracked}: isClone is whether the clone card is
// the one on screen; `tracked` is the tracked-shares endpoint's array for this profile, null while it is not known. Only a path the
// profile still shares is named (an answer for an older clone_share is not). Returns
// {paths, text (the sentence after the names), action: "stop"|"open", label}; a profile that cannot be edited is sent to its page.
function spawnShareHint(o) {
  const x = o || {};
  const p = x.profile || {};
  if (!x.isClone || !Array.isArray(x.tracked)) return null;
  const shared = spawnNames(p.clone_share);
  const paths = [];
  for (const t of x.tracked) {
    const path = t && typeof t.path === "string" ? t.path : "";
    if (path !== "" && shared.includes(path) && !paths.includes(path)) paths.push(path);
  }
  if (paths.length === 0) return null;
  const one = paths.length === 1;
  return {
    paths,
    text: one ? " is in this repo, so the copy already has it. Shared read-only, the box cannot change it."
      : " are in this repo, so the copy already has them. Shared read-only, the box cannot change them.",
    action: p.editable === false ? "open" : "stop",
    label: p.editable === false ? "Open the project" : (one ? "Stop sharing it" : "Stop sharing them"),
  };
}

// shareRemoveBody: a copy of the profile document with `paths` taken out of clone_share; the key goes when none is left, as the profile
// page saves an empty list (profileedit.js pfeSet). The document is not changed.
function shareRemoveBody(doc, paths) {
  const out = Object.assign({}, doc);
  const drop = spawnNames(paths);
  const left = spawnNames(out.clone_share).filter((n) => !drop.includes(n));
  if (left.length) out.clone_share = left;
  else delete out.clone_share;
  return out;
}

// spawnHotkeyAction: what a submit of the New session form does (the Spawn button,
// Ctrl/Cmd+Enter from any field, Retry after unlock). The workspace field
// doubles as a live search box, so its text can differ from the directory that
// will really be used (a fuzzy query, a path not resolved yet) and its dropdown
// can be open. Spawning then would start the session in the PREVIOUS directory
// while the field shows another, so the submit does what plain Enter does (pick
// or resolve) and the next one spawns. A field that shows exactly the directory
// in use spawns, even with its list open (the caller closes it), unless a row is
// highlighted: then the keypress takes that row, as Enter would.
function spawnHotkeyAction(o) {
  const x = o || {};
  if (x.listOpen && x.highlighted) return "pick";
  return String(x.text == null ? "" : x.text).trim() === String(x.cwd == null ? "" : x.cwd).trim() ? "submit" : "pick";
}

// ghReachValue: the GitHub row of "What it gets". A PAT's reach is
// whatever the token was scoped to on GitHub, which CuliBox cannot read.
function ghReachValue(owners, write, pat) {
  const names = owners.map((n) => n + "/*").join(", ");
  if (pat) return names + " · personal access token: what the token allows";
  return names + (write ? " · read and write, 1-hour tokens" : " · read, 1-hour tokens");
}

// spawnNamePlaceholder: what the Name field says it will use when left empty.
function spawnNamePlaceholder(cwd) {
  const b = spawnBase(cwd);
  return b ? "auto: " + b : "auto: working dir name";
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { reachLeftOut, reachHasLibrary, OWN_LOGIN_YOURS, OWN_LOGIN_PROJECT, OWN_LOGIN_NO_PUSH, OWN_LOGIN_ONCE, OWN_LOGIN_VALUE, ownLoginChoices, ownLoginDefault, reachNeedsYou, spawnIsShellProfile, profHasAgentLogin, profHasAgentOptions, profOffersReplies, profResumes, profileTouchLine, profileKind, PF_PROJECTS, PF_TEMPLATES, pfSamePath, pfFolder, pfKind, pfGroups, REACH_TITLE, reachSummary, reachRows, reachSignIn, reachModel, pickSpawnProfile, pickSpawnCwd, spawnCwdChoice, spawnCwdReselect, spawnGroupHolds, spawnBoxOwnedHit, spawnBoxOwnedLine, spawnWsNoteFor, spawnAcctHint, spawnShareHint, shareRemoveBody, spawnNamePlaceholder, spawnHotkeyAction, spawnStoreLocked, spawnTierOf, ghReachValue, spawnNeedsBox, spawnBoxGate, spawnPhoneGate, spawnReachNeedsBox, spawnBoxRefusalLine };
}
