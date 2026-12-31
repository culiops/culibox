"use strict";

// Where a new session runs, on the desktop New session dialog: three cards (Box · in place, Box · clone, Host).
// The first part is pure: it decides which card is picked, which are disabled and why, and what each card says.
// The part after it (renderTierPick and the picks) is the only code that reads the page.
//
// Loaded as a classic script, so top-level names are shared globals: they are tier-/tp-prefixed on purpose.

const TP_KEYS = ["box", "clone", "host"];

const TP_NO_CLONE = "This project has no private-copy setup (Settings ⚙ › project › Folder).";
const TP_VM_LINE = "Box VM is stopped; starting it takes about a minute.";
// A git repo boxes only as a private copy (#371): the in-place card says so, and the clone card makes the copy first.
const TP_GIT_COPY = "A git repo boxes as a private copy";
// No card can start a git folder here (#371 C1): Host is never chosen for the user, so Start waits with this reason.
const TP_NO_CARD = "A git repo boxes as a private copy, which is not available here";

// What a private copy leaves out (#387): the one list copydialog.js's CD_NOT_SEE is made from, so the wording cannot drift.
const TP_LEAVES = ["uncommitted", "untracked", "gitignored"];
// tierLeaves: "uncommitted, untracked or gitignored files" (conj "or").
function tierLeaves(conj) {
  return TP_LEAVES.slice(0, -1).join(", ") + " " + conj + " " + TP_LEAVES[TP_LEAVES.length - 1] + " files";
}
// What each card says, one line each (spec §7). The copy card's line is built in tierModel: its branch name is machine text.
const TP_LINE_BOX = "Edits your folder live; the rest of the machine is hidden.";
const TP_LINE_HOST = "Edits your folder live, as you, with your whole account.";
// The first line inside the Host card once it is picked (#360: the credentials are a default, not a limit).
const TP_HOST_CRED = "Credentials are the default, not a limit; your shell's rc files can override them.";
// The link after the Host card's Uses line that opens the per-kind own-login radios for this start (spec §7, mock-D3).
const TP_CHANGE = "Change";

// tierWhere: a card's request fields. Box · clone sends the same runtime as Box · in place; `clone` is what differs.
function tierWhere(key) {
  if (key === "box") return { runtime: "box", clone: false };
  if (key === "clone") return { runtime: "box", clone: true };
  if (key === "host") return { runtime: "host", clone: false };
  return {};
}

function tierNormPath(p, home) {
  let s = String(p == null ? "" : p).trim();
  if (s === "") return "";
  if (home && (s === "~" || s.startsWith("~/"))) s = String(home) + s.slice(1);
  s = s.replace(/\/+$/, "");
  return s === "" ? "/" : s;
}

// tierSamePath: two paths name the same folder, with a leading ~ expanded and a trailing slash ignored. An empty side never matches.
function tierSamePath(a, b, home) {
  const x = tierNormPath(a, home);
  const y = tierNormPath(b, home);
  return x !== "" && y !== "" && x === y;
}

// tierWhy: a server reason as a sentence: first letter upper-cased, a full stop unless it already ends one.
function tierWhy(s) {
  const t = String(s == null ? "" : s).trim();
  if (t === "") return "";
  const cap = t.charAt(0).toUpperCase() + t.slice(1);
  return /[.!?]$/.test(cap) ? cap : cap + ".";
}

// tierJoin: tier.js's prose join, a global in the page and its export under node.
function tierJoin(words) {
  return (typeof tierJoinWords === "function" ? tierJoinWords : require("./tier.js").tierJoinWords)(words);
}

// tierHostDrops: what a Host run of the profile leaves out (ProfileView.host_drops: "context paths", box-only settings and options;
// never a binding since #360). Empty when it leaves nothing.
function tierHostDrops(profile) {
  const d = profile && profile.host_drops;
  return Array.isArray(d) ? d.filter((x) => typeof x === "string" && x !== "") : [];
}

// tierHostKeeps: the profile's own secrets and env a Host run still passes (ProfileView.host_keeps, "GH_TOKEN secret"...).
function tierHostKeeps(profile) {
  const k = profile && profile.host_keeps;
  return Array.isArray(k) ? k.filter((x) => typeof x === "string" && x !== "") : [];
}

// tierHostGuardrail: the bindings a Host run of the profile keeps (ProfileView.host_guardrail, "AWS binding"...). Empty when it has none.
function tierHostGuardrail(profile) {
  const g = profile && profile.host_guardrail;
  return Array.isArray(g) ? g.filter((x) => typeof x === "string" && x !== "") : [];
}

// tierLeftOutLine: the Host card's line about what a Host run leaves out ("" when nothing is).
function tierLeftOutLine(drops) {
  if (!Array.isArray(drops) || !drops.length) return "";
  return "Left out on Host: " + tierJoin(drops) + ".";
}

// tierUsesParts: what a Host run of the project uses, as parts for the Host card's "Uses:" line (spec §7): each AWS connection
// (a full-access one in the danger tone), the old-style inline AWS binding, GitHub, each token, then what Host still passes from the
// project's own secrets and env (ProfileView.host_keeps, "GH_TOKEN secret" -> "secret GH_TOKEN"). A kind on this machine's login
// (o.own: "aws", "github") reads "your login"; AWS on it lists no connection or binding, because the server drops the project's
// AWS entries for that start (R4). o.conns is /api/meta's aws_connections, which marks full_access.
// -> [{t, tone?: "danger"}]
function tierUsesParts(profile, o) {
  const p = profile || {};
  const own = o && Array.isArray(o.own) ? o.own : [];
  const names = (l) => (Array.isArray(l) ? l.filter((x) => typeof x === "string" && x !== "") : []);
  const out = [];
  if (own.includes("aws")) {
    out.push({ t: "AWS your login" });
  } else {
    const full = tierHostFullAccess(p, o && o.conns);
    for (const n of names(p.aws_connections)) out.push(full.includes(n) ? { t: "AWS " + n + " (full access)", tone: "danger" } : { t: "AWS " + n });
    if (p.aws_inline) out.push({ t: "AWS binding" });
  }
  if (own.includes("github")) out.push({ t: "GitHub your login" });
  else if (names(p.github_owners).length) out.push({ t: "GitHub the project's binding" });
  for (const n of names(p.tokens)) out.push({ t: "token " + n });
  for (const k of tierHostKeeps(p)) {
    const m = /^(.+) (secret|env)$/.exec(k);
    out.push({ t: m ? m[2] + " " + m[1] : k });
  }
  return out;
}

// tierUsesText: the Uses line as text ("" when there is nothing to use).
function tierUsesText(parts) {
  return Array.isArray(parts) && parts.length ? "Uses: " + parts.map((x) => x.t).join(" · ") : "";
}

// tierLineText: a card line (segs of {t}, {code} or {b}) as the text the user reads.
function tierLineText(line) {
  return line.map((s) => (s.t !== undefined ? s.t : s.b !== undefined ? s.b : s.code)).join("");
}

// tierPhoneLines: the phone's lines under its seg: the picked card's line and, on Host, the credentials line, Uses (no Change: the
// phone takes the server default) and Left out (spec §12). -> string[] ([] with no card picked).
function tierPhoneLines(model) {
  const c = model && Array.isArray(model.cards) ? model.cards.find((x) => x.on) : null;
  if (!c) return [];
  const out = [tierLineText(c.line)];
  if (c.key === "host" && model.host) {
    out.push(model.host.cred);
    const uses = tierUsesText(model.host.uses);
    if (uses) out.push(uses);
    if (model.host.leftOut) out.push(model.host.leftOut);
  }
  return out;
}

// tierHostState: Host is off when the server says the profile may not run there (ProfileView.host_block). host_drops does not
// turn it off: Host runs with the box settings dropped and the bindings as its default credentials (host_guardrail); the Host card
// says so and the request carries the ack (host_drops_bindings), with no confirm (#414).
function tierHostState(profile) {
  const b = profile && profile.host_block;
  if (typeof b === "string" && b !== "") return { ok: false, why: tierWhy(b) };
  return { ok: true, why: "" };
}

// tierGitRepo: the repo a workspace check found the folder in ("" for a folder that is not git). git = {repo, worktree, inside} or null.
function tierGitRepo(git) {
  return git && typeof git.repo === "string" ? git.repo : "";
}

// tierCloneState: Box · clone needs the server to offer clone mode and a clone setup that is for this workspace: its repo or its
// clone dir, or a folder inside either (the session then starts in the copy). A git folder the profile's clone setup is
// not for (none yet, or one for another repo) is offered the conversion instead (convert: true): the card opens the private-copy
// dialog, which says what it does: converts the profile, or makes a new one when the profile must stay as it is.
// o = {profile, cwd, home, cloneUnavailable, short, git}.
function tierCloneState(o) {
  const p = o.profile || {};
  if (o.cloneUnavailable) return { ok: false, why: tierWhy(o.cloneUnavailable) };
  const repo = tierGitRepo(o.git);
  const mine = tierSamePath(o.cwd, p.clone_of, o.home) || tierSamePath(o.cwd, p.default_cwd, o.home) ||
    tierSamePath(repo, p.clone_of, o.home) || tierSamePath(repo, p.default_cwd, o.home);
  if (p.clone_of && mine) return { ok: true, why: "" };
  if (tierGitRepo(o.git)) return { ok: true, why: "", convert: true };
  if (!p.clone_of) return { ok: false, why: TP_NO_CLONE };
  const short = typeof o.short === "function" ? o.short : (x) => x;
  return { ok: false, why: "This project's private copy is of " + short(p.clone_of) + "." };
}

// tierPreselect: the card the profile and workspace point at, before any fallback (spec §5): a clone profile whose repo
// (or clone dir) is the workspace, else a profile saved as host, else in place. A host profile whose Host run drops box settings
// opens on Box (#359): Host is one click away, and never what a stray Enter starts. Bindings do not move it: saving it as Host was
// the acknowledgement. While the saved tier is not known (saved_tier_unknown: profiles.json cannot be read) nobody gave it, so it
// opens on Box too. Never a "last used" tier.
// o = {profile, cwd, home}.
function tierPreselect(o) {
  const p = o.profile || {};
  if (p.clone_of && (tierSamePath(o.cwd, p.clone_of, o.home) || tierSamePath(o.cwd, p.default_cwd, o.home))) return "clone";
  if (p.runtime === "host" && p.saved_tier_unknown !== true && tierHostDrops(p).length === 0) return "host";
  return "box";
}

// tierOpensOn: the card New session opens on with no pick yet (what tierModel's pick is then): the preselect, but Host only while Host is
// on, and in place becomes the private copy on a git folder (in place is off there, so the copy card, which converts, is the fallback).
// With private copies off on this instance (cloneUnavailable, tierCloneState's) the copy card is off as well: then in place is the
// fallback without git, and on a git folder no card is ("": Start waits, tierModel's `none`). Never Host as a fallback (#371 C1).
// o = {profile, cwd, home, git, cloneUnavailable}. Returns "clone", "box", "host" or "".
function tierOpensOn(o) {
  const p = o.profile || {};
  const pre = tierPreselect({ profile: p, cwd: o.cwd, home: o.home });
  let key = pre;
  if (pre === "host" && !tierHostState(p).ok) key = tierGitRepo(o.git) ? "clone" : "box";
  else if (pre === "box" && tierGitRepo(o.git)) key = "clone";
  if (key === "clone" && o.cloneUnavailable) return tierGitRepo(o.git) ? "" : "box";
  return key;
}

// tierOpensOnText: the words after "New session opens on: " on the project page, for a card key from tierOpensOn ("" for none).
function tierOpensOnText(key) {
  if (key === "") return "no card (" + TP_NO_CARD.charAt(0).toLowerCase() + TP_NO_CARD.slice(1) + ")";
  return key === "clone" ? "Box · clone (automatic)" : key === "host" ? "Host" : "Box · in place (automatic)";
}

// tierConvert: Start would send a clone from a profile whose copy is not of this folder's repo (none yet, or another repo's), so the
// private-copy dialog comes first. o = {profile, cwd, home, git, pick}.
function tierConvert(o) {
  return o.pick === "clone" && tierCloneState({ profile: o.profile, cwd: o.cwd, home: o.home, git: o.git }).convert === true;
}

// tierModel: everything the cards need. o = {profile, cwd, home, picked, cloneUnavailable, vmStopped, short, git, ownLogin, conns}.
// ownLogin: the kinds on this machine's login for this start; conns: /api/meta's aws_connections. Both only shape the Host lines.
// Returns {pick, dflt, cards, none, host}: each card is {key, title, line, dflt, on, disabled, why, vm} and `host` is
// {cred, uses, leftOut}, the lines drawn with the Host card while it is picked. Whether the clone card converts is tierConvert's.
// `picked` is the user's own choice ("" when they have not made one); it stands unless its card is now disabled.
// `git` is the workspace check's answer for the folder ({repo, worktree, inside}), null for a folder that is not git: Box · in place
// is then off, and the pick falls to the clone card (which converts). Never to Host: Host is preselected only for a profile saved
// as Host (tierPreselect), and a box profile whose Box cards are both off gets no pick (pick "") and `none`, the reason Start waits.
function tierModel(o) {
  const p = o.profile || {};
  const short = typeof o.short === "function" ? o.short : (x) => x;
  const host = tierHostState(p);
  const git = tierGitRepo(o.git) ? o.git : null;
  const cl = tierCloneState({ profile: p, cwd: o.cwd, home: o.home, cloneUnavailable: o.cloneUnavailable, short, git });
  const state = { box: git ? { ok: false, why: TP_GIT_COPY } : { ok: true, why: "" }, clone: cl, host };

  const pre = tierPreselect({ profile: p, cwd: o.cwd, home: o.home });
  // In place is always on without git, so "box" is the fallback there; with git the clone card (it converts) if it is on. Never
  // Host: an uncontained run is the user's click, not a fallback (#371 C1).
  const dflt = state[pre].ok ? pre : ["box", "clone"].find((k) => state[k].ok) || "";
  const pick = TP_KEYS.includes(o.picked) && state[o.picked].ok ? o.picked : dflt;
  let none = "";
  if (pick === "") {
    const why = state.clone.why ? " (" + state.clone.why.replace(/\.$/, "") + ")" : "";
    none = TP_NO_CARD + why + "." + (host.ok ? " Pick Host to run it outside a box." : "");
  }

  // One line per card (spec §7). A card that is off says why instead, as a sentence.
  const lines = {
    box: [{ t: TP_LINE_BOX }],
    clone: [{ t: "Works on its own copy; your folder is not touched. Work comes home as " }, { code: "box/<branch>" }, { t: "." }],
    host: [{ t: TP_LINE_HOST }],
  };
  const titles = { box: "Box · in place", clone: "Box · clone", host: "Host · not contained" };

  const cards = TP_KEYS.map((key) => ({
    key,
    title: titles[key],
    line: state[key].ok ? lines[key] : [{ t: tierWhy(state[key].why) }],
    dflt: key === dflt,
    on: key === pick,
    disabled: !state[key].ok,
    why: state[key].why,
    vm: o.vmStopped && key !== "host" ? TP_VM_LINE : "",
  }));
  // The lines inside the Host card once it is picked: the credentials line always, Uses and Left out when there is something to say.
  const hostLines = {
    cred: TP_HOST_CRED,
    uses: tierUsesParts(p, { own: o.ownLogin, conns: o.conns }),
    leftOut: tierLeftOutLine(tierHostDrops(p)),
  };
  return { pick, dflt, cards, none, host: hostLines };
}

// --- the DOM part -------------------------------------------------------------------------------------------------
// Everything below reads the page (the dialog's globals from app.js, spawnpanel.js, profileform.js and svgicon.js) and draws
// #tierpick. Strings go in through textContent only.

// The card the user picked, "" until they do. It stands unless its card becomes disabled (tierModel), and a profile change forgets it.
let tierPicked = "";
// Why no card is picked (tierModel's `none`), "" while one is: the reason Start waits.
let tierNone = "";
// The Box VM is stopped (the S1 /api/vm-state); a Box card then says starting it takes about a minute.
let tierVmStopped = false;

function tierEl(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

// tierGitNow: what the workspace check found for the folder in the field ({repo, worktree, inside}), null for a folder that is not
// git or no check yet. The phone asks too (R2): its answer feeds the box line and the reach box (spawnPhoneGitRepo) and the start line
// (tierPhoneConvertNow, R28), never its cards or its Start gate, so a git folder is still refused at a phone Start (needs_copy) and the
// plan the line said is done from there.
function tierGitNow() {
  const c = typeof spawnWsCheck !== "undefined" ? spawnWsCheck : null;
  return c && typeof c.git_repo === "string" && c.git_repo !== "" ? { repo: c.git_repo, worktree: c.git_worktree === true, inside: c.git_inside === true } : null;
}

// tierGitHere: tierGitNow, and the repo a project's own private copy is of while the folder is that copy: the check of a copy that
// is not made yet names no repo. In place there means the repo itself, where it is off for git, so its card is off from the start.
// Without this a click on it moved the folder to the repo, whose check turned the card off, which moved the folder back, without end. With private copies off on
// this instance the copy is no way out, so nothing is added.
function tierGitHere() {
  const git = tierGitNow(), p = currentProfile() || {}, home = window.HOME_DIR || "";
  if (git || cloneUnavailable || !p.clone_of) return git;
  if (tierSamePath(p.clone_of, p.default_cwd, home) || !tierSamePath(getCwd(), p.default_cwd, home)) return null;
  return { repo: p.clone_of, worktree: false, inside: false };
}

// tierConvertNow: Start would send a clone from a profile with no copy yet, so the private-copy dialog comes first (desktop cards).
// The submit's card path reads it: the phone's Start keeps its own way in (a needs_copy refusal), tierPhoneConvertNow.
function tierConvertNow() {
  if (globalThis.spawnResume) return false; // a past conversation runs where it ran
  const el = $("tierpick");
  return !!el && drawerDesktop() && boxRuntime !== "" &&
    tierConvert({ profile: currentProfile(), cwd: getCwd(), home: window.HOME_DIR || "", git: tierGitNow(), pick: el.dataset.value });
}

// tierPhoneConvertNow: the phone's form of tierConvertNow (R28). The phone has no cards: Box on its seg with a git folder the project's
// copy is not of is the clone card that converts there (the server refuses the start in place, needs_copy, and Start makes, uses or
// converts the project, app.js spawnNeedsCopy). Read from the same workspace check (tierGitNow). Never with private copies off on this
// instance (the desktop's clone card is off then), and never on the desktop.
function tierPhoneConvertNow() {
  return !drawerDesktop() && boxRuntime !== "" && !cloneUnavailable && spawnWhere().runtime === "box" &&
    tierConvert({ profile: currentProfile(), cwd: getCwd(), home: window.HOME_DIR || "", git: tierGitNow(), pick: "clone" });
}

// tierStartPlan: what Start does with the project for the git folder of the live dialog (copydialog.js cdStartPlan, #414 spec 7), from
// the workspace check's answer and the profile list; null when Start needs no plan (not the clone card, or the phone's seg not on Box;
// no git folder, a project that already has its copy, no box layer) and when no copy can be made at all (a linked worktree, a folder in
// the repo at home: app.js's spawnCopyPossible, the rule the reach box keeps too), so nothing promises one. copydialog.js and app.js
// load after this file: their names are read when this runs.
function tierStartPlan() {
  const check = typeof spawnWsCheck !== "undefined" ? spawnWsCheck : null;
  if (!check || !(tierConvertNow() || tierPhoneConvertNow()) || !spawnCopyPossible()) return null;
  const refusal = cdRefusalFromCheck(check);
  if (!refusal) return null;
  const prof = currentProfile() || {};
  const list = typeof profiles !== "undefined" && Array.isArray(profiles) ? profiles : [];
  const shellProfile = typeof window.shellProfile === "string" ? window.shellProfile : "";
  const plan = cdStartPlan({ profile: prof, profileName: prof.name || "", refusal, list, home: window.HOME_DIR || "", shellProfile });
  return Object.assign(plan, { lfs: refusal.lfs === true });
}

// tierStartLine: the muted line under the cards (#tp-start-line, mock-D1; on the phone it sits right under the seg, R28, as the cards
// are not drawn there) that says before Start what Start does with the project: makes
// it, uses it or converts it, the name in bold; then "Git LFS files arrive as pointer files." when the repo uses LFS. Hidden and empty
// when Start makes and changes no project, and for choose and dialog, whose dialog says it. "What it gets" is drawn again with it, so
// the two always describe the same plan (R27: the project Start runs).
function tierStartLine() {
  const el = $("tp-start-line");
  if (!el) return;
  const plan = tierStartPlan();
  el.replaceChildren();
  if (!plan || plan.line === "") {
    el.hidden = true;
  } else {
    tierSegs(el, plan.segs);
    if (plan.lfs) el.append(tierEl("div", "", CD_LFS));
    el.hidden = false;
  }
  // R29: the form's account and options follow the project Start runs (app.js spawnSyncValues), before "What it gets" reads them.
  if (typeof spawnSyncValues === "function") spawnSyncValues();
  if (typeof renderSpawnReach === "function") renderSpawnReach();
}

// tierStartLineShown: the start line on screen as the user reads it, without the LFS line under it; "" while it is hidden (another card,
// Host on the phone's seg, no plan). R26: Start is quiet only when this is the line of the plan it runs (copydialog.js cdQuietStart).
function tierStartLineShown() {
  const el = $("tp-start-line");
  if (!el || el.hidden) return "";
  const text = String(el.textContent || "");
  const lfs = el.querySelector("div");
  return lfs ? text.slice(0, text.length - String(lfs.textContent || "").length) : text;
}

// tierPlannedProfile: the project Start runs when it is not the one in the form (R27): the plan uses another project, or converts a
// Template's one project for this repo. -> {profile, used} (used: its copy exists) or null. "What it gets" shows that project's
// credentials before Start; the form keeps the Template picked, and its account and options show that project's values (R29,
// app.js spawnSyncValues).
function tierPlannedProfile() {
  const plan = tierStartPlan();
  const cur = currentProfile() || {};
  if (!plan || (plan.mode !== "use" && plan.mode !== "convert") || plan.name === cur.name) return null;
  const list = typeof profiles !== "undefined" && Array.isArray(profiles) ? profiles : [];
  const p = list.find((x) => x.name === plan.name);
  return p ? { profile: p, used: plan.mode === "use" } : null;
}

// tierSegs: a line's segs as nodes into `into`: {b} bold, {code} machine text, {t} text.
function tierSegs(into, segs) {
  for (const s of segs) {
    if (s.b !== undefined) into.append(tierEl("b", "", s.b));
    else if (s.code !== undefined) into.append(tierEl("code", "", s.code));
    else into.append(document.createTextNode(s.t));
  }
}

// tierHostLines: the picked Host card's own lines (tierModel's `host`), drawn in #tierpick-host: the credentials line, then "Uses: ..."
// with a full-access connection in the danger tone and Change after it, the per-kind radios while Change is open, then what Host
// leaves out. `change` is spawnOwnLoginView()'s (null: nothing to choose, so no Change). Text goes in through nodes only.
function tierHostLines(h, change) {
  const out = [tierEl("div", "tp-host-l", h.cred)];
  if (h.uses.length) {
    const l = tierEl("div", "tp-host-l");
    l.append(document.createTextNode("Uses: "));
    h.uses.forEach((part, i) => {
      if (i > 0) l.append(document.createTextNode(" · "));
      l.append(part.tone ? tierEl("span", "tone-" + part.tone, part.t) : document.createTextNode(part.t));
    });
    if (change) {
      const b = tierEl("button", "tp-change", TP_CHANGE);
      b.type = "button";
      b.setAttribute("type", "button");
      b.setAttribute("aria-expanded", change.open ? "true" : "false");
      if (change.open) b.setAttribute("aria-controls", "tp-own");
      b.dataset.tpFocus = "change";
      b.onclick = () => spawnOwnLoginToggle();
      l.append(document.createTextNode(" "), b);
    }
    out.push(l);
  }
  if (change && change.open) out.push(tierOwnRadios(change.groups));
  if (h.leftOut) out.push(tierEl("div", "tp-host-l", h.leftOut));
  return out;
}

// tierOwnRadios: Change opened (mock-D3): one native radio pair per kind, "GitHub:" then its two options (the default first), and
// the muted "For this start only." Each pair is its own radiogroup (one name), so arrow keys move within it.
function tierOwnRadios(groups) {
  const box = tierEl("div", "tp-own");
  box.id = "tp-own";
  for (const g of groups) {
    const row = tierEl("div", "tp-own-g");
    row.setAttribute("role", "radiogroup");
    row.setAttribute("aria-label", g.label);
    const opts = tierEl("span", "tp-own-opts");
    row.append(tierEl("span", "tp-own-k", g.label + ":"), opts);
    for (const o of g.opts) {
      const lab = tierEl("label", "spawn-check");
      const r = tierEl("input");
      r.type = "radio";
      r.setAttribute("name", "tp-own-" + g.kind);
      r.setAttribute("value", o.mine ? "mine" : "binding");
      r.checked = o.on;
      r.dataset.tpFocus = "own-" + g.kind + "-" + (o.mine ? "mine" : "binding");
      r.onchange = () => spawnOwnLoginSet(g.kind, o.mine);
      lab.append(r, tierEl("span", "", o.text));
      opts.append(lab);
    }
    box.append(row);
  }
  box.append(tierEl("div", "tp-own-once", OWN_LOGIN_ONCE));
  return box;
}

// tierCard: one radio for one model card: the title and its one line. A div with role="radio", not a button, and nothing
// interactive inside it: the picked Host card's lines, Change and its radios are drawn after the radiogroup (#tierpick-host), and
// `joined` lets that block read as the card's lower half (R17). `locked`: a past conversation's tier, shown and
// not to be picked. Click, Space or Enter picks an enabled card; a disabled one is out
// of the tab order and says why in its line and tooltip. It reads the card and never changes it.
function tierCard(c, joined, locked) {
  // tp-host is the one card with a class of its own; tp-joined says its lines are drawn under it, which desktop.css joins to it.
  const b = tierEl("div", "tp" + (c.key === "host" ? " tp-host" : "") + (c.on ? " on" : "") + (c.disabled ? " dis" : "") + (joined ? " tp-joined" : "") + (locked ? " locked" : ""));
  b.setAttribute("role", "radio");
  b.setAttribute("aria-checked", c.on ? "true" : "false");
  b.dataset.tpFocus = "card-" + c.key;
  if (c.disabled || locked) {
    b.setAttribute("aria-disabled", "true");
    if (c.why) b.title = c.why;
  } else {
    b.tabIndex = 0;
    b.onclick = () => tierPick(c.key);
    // A button's own keys: Space and Enter, with no modifier (Ctrl/Cmd+Enter is the form's Start). Space must not scroll the dialog.
    b.onkeydown = (e) => {
      if (!e || e.ctrlKey || e.metaKey || e.altKey || (e.key !== " " && e.key !== "Enter")) return;
      e.preventDefault();
      tierPick(c.key);
    };
  }
  const ic = tierEl("span", "tp-i");
  ic.append(uiIcon(ICON_LOCKED["tier-" + c.key], { size: 14 }));
  const name = tierEl("span", "tp-n", c.title);
  const line = tierEl("span", "tp-l");
  tierSegs(line, c.line);
  b.append(tierEl("span", "tp-rb"), ic, name, line);
  if (c.dflt) b.append(tierEl("span", "tp-dflt", "default"));
  if (c.vm) b.append(tierEl("div", "tp-vm", c.vm));
  return b;
}

// tierHostBlock: #tierpick-host holds `nodes` (the Host card's lines), or is emptied and hidden for null.
function tierHostBlock(nodes) {
  const box = $("tierpick-host");
  if (!box) return;
  if (nodes) box.replaceChildren(...nodes); else box.replaceChildren();
  box.hidden = !nodes;
}

// tierFocusKey / tierRefocus: a redraw replaces the card, Change or radio the user just used; its data-tp-focus names it, so the
// focus goes to its twin and Tab order and arrow keys keep working. Only when the focus was in the cards or the Host lines.
function tierFocusKey() {
  const ae = typeof document !== "undefined" && document ? document.activeElement : null;
  if (!ae || typeof ae.getAttribute !== "function") return "";
  const inside = ["tierpick", "tierpick-host"].some((id) => { const r = $(id); return !!r && r.contains(ae); });
  return inside ? ae.getAttribute("data-tp-focus") || "" : "";
}
function tierRefocus(key) {
  if (!key) return;
  for (const id of ["tierpick", "tierpick-host"]) {
    const r = $(id);
    const n = r && r.querySelector('[data-tp-focus="' + key + '"]');
    if (n && typeof n.focus === "function") { n.focus(); return; }
  }
}

// tierDocLink: "How containment works" under the cards, in #tierpick-doc: its own element after the radiogroup, never a child of it
// (a link inside role="radiogroup" is wrong, and the cards are the group's only children). Desktop with a box layer only; anything
// else empties it. docslinks.js is a page global (a vm test that does not load it draws no link).
function tierDocLink(show) {
  const slot = $("tierpick-doc");
  if (!slot) return;
  const a = show && typeof docsLinkEl === "function" ? docsLinkEl("How containment works", "docs/SECURITY.md") : null;
  if (a) slot.replaceChildren(a); else slot.replaceChildren();
}

// tierResumePick: a past conversation's tier: its one card, with nothing to press. It is drawn as it was recorded, whatever the project
// or this machine would offer now: the reason above the form and the gate say when it no longer runs. A Host card keeps its lines and
// Change, which is about the logins of this run and not about where it runs.
function tierResumePick(el, rs) {
  const focus = tierFocusKey();
  const key = rs.where.runtime === "host" ? "host" : rs.where.clone ? "clone" : "box";
  const p = currentProfile() || {};
  el.dataset.value = key;
  const own = spawnOwnLoginPicked();
  const m = tierModel({
    // A copy's folder is the conversation's own, so its card is on.
    profile: Object.assign({}, p, { clone_of: key === "clone" ? rs.cwd : "", host_block: "" }), cwd: rs.cwd, home: window.HOME_DIR || "",
    picked: key, vmStopped: tierVmStopped, short: shortPath, git: null, conns: typeof awscEntries !== "undefined" ? awscEntries : [], ownLogin: own,
  });
  const card = m.cards.find((c) => c.key === key);
  const lines = key === "host" ? tierHostLines(m.host, spawnOwnLoginView()) : null;
  spawnOwnLoginShown("desktop", lines ? own : null);
  el.replaceChildren(tierCard(Object.assign({}, card, { dflt: false }), !!lines, true));
  tierHostBlock(lines);
  tierNone = "";
  tierRefocus(focus);
  tierStartLine(); // nothing is made: the line goes
  syncCritRmRow();
  if (typeof syncSpawnGate === "function") syncSpawnGate();
}

// renderTierPick: redraw the three cards from the live dialog. Not drawn without a box layer.
function renderTierPick() {
  const el = $("tierpick");
  if (!el) return;
  tierDocLink(!!boxRuntime && drawerDesktop());
  if (globalThis.spawnResume) { tierResumePick(el, globalThis.spawnResume); return; }
  if (!boxRuntime) {
    // No box layer: nothing is drawn, and nothing of an earlier draw stays.
    el.replaceChildren();
    tierHostBlock(null);
    spawnOwnLoginShown("desktop", null);
    el.dataset.value = "";
    tierNone = "";
    tierStartLine(); // no box: nothing is made
    syncCritRmRow(); // no box: the box-only rows are hidden
    return;
  }
  const focus = tierFocusKey();
  const input = {
    profile: currentProfile(), cwd: getCwd(), home: window.HOME_DIR || "", picked: tierPicked,
    cloneUnavailable, vmStopped: tierVmStopped, short: shortPath, git: drawerDesktop() ? tierGitHere() : null,
    conns: typeof awscEntries !== "undefined" ? awscEntries : [], // /api/meta aws_connections: marks the full-access ones
  };
  // The pick first (it never depends on the logins): the own-login kinds and Change read the tier from it (spawnWhere).
  el.dataset.value = tierModel(input).pick;
  // #375, #414: the kinds on this machine's login for this start (the default until Change), shaping the Host card's Uses line.
  const own = spawnOwnLoginPicked();
  const m = tierModel(Object.assign(input, { ownLogin: own }));
  const hostCard = m.cards.find((c) => c.key === "host");
  const hostLines = hostCard.on && !hostCard.disabled ? tierHostLines(m.host, spawnOwnLoginView()) : null;
  spawnOwnLoginShown("desktop", hostLines ? own : null); // C3: a Host start sends the list these lines show
  el.replaceChildren(...m.cards.map((c) => tierCard(c, c.key === "host" && !!hostLines)));
  tierHostBlock(hostLines);
  el.dataset.value = m.pick;
  tierNone = m.none;
  tierRefocus(focus);
  tierStartLine(); // what Start does with the project, under the cards (#414 spec 7)
  // The seg is the phone's control and spawnWhere reads it there, so on the desktop it follows the cards: a window narrowed below
  // the breakpoint with the dialog open then submits what the cards showed (a host profile Host is blocked for shows Box, not the
  // seg's own default). The phone never has its seg touched from here.
  if (drawerDesktop() && m.pick) {
    const seg = $("runtime-seg");
    const rt = tierWhere(m.pick).runtime;
    if (seg && segValue(seg) !== rt) setSegValue(seg, rt);
    // In place says "each change lands in the repo", so the folder sent must be the repo: whichever way the pick ended on in place
    // (a click, the clone card unavailable, a seg tap) with the workspace still the clone dir, the workspace moves. The move
    // redraws through onSpawnCwdChanged, which is the last word on the DOM; this call has nothing more to draw.
    // Not while the user types in the workspace field: the picker reports every keystroke, so a path typed under the clone dir
    // would be swapped for the repo halfway through. A click (tierPick) and an open or fallback render still move it.
    if (m.pick !== "clone" && !tierTypingCwd()) tierLeaveCloneDir(currentProfile());
    // The clone card picked again with the workspace still the repo: back to the clone dir (the field and the request agree). Same typing rule.
    if (m.pick === "clone" && !tierTypingCwd() && !tierConvertNow()) tierEnterCloneDir(currentProfile());
  }
  // The critical-rm row's line and visibility follow the card shown (clone, in place, host), however the pick came about.
  syncCritRmRow();
  // No card picked: Start waits, with the reason (syncSpawnGate reads tierBlock).
  if (typeof syncSpawnGate === "function") syncSpawnGate();
}

// tierBlock: why Start waits because no card can be picked ("" when one is), for syncSpawnGate. Desktop cards only.
function tierBlock() {
  return boxRuntime && drawerDesktop() ? tierNone : "";
}

// tierTypingCwd: the workspace field has the focus. activeElement is guarded: the fake document of the tests has none.
function tierTypingCwd() {
  const input = $("spawn-ws-input");
  return !!input && typeof document !== "undefined" && !!document && document.activeElement === input;
}

// tierVmFetch: ask whether the Box VM is stopped (macOS colima; "" elsewhere) and let the Box cards say so when it answers. Not awaited
// by the dialog: the cards draw first. The server caps its colima call at 30 s, so the page waits a little longer. Only the latest
// call's answer counts, and a failed request leaves "not stopped"; it never throws for a network or API error.
let tierVmSeq = 0;
async function tierVmFetch() {
  // Cleared first, on every call: "stopped" is never shown on a guess, so a call that asks nothing (no box layer, the phone) leaves no old answer.
  tierVmStopped = false;
  const seq = ++tierVmSeq;
  if (!boxRuntime || !drawerDesktop()) return;
  let r;
  try {
    r = await api("/api/vm-state", { signal: deadlineSignal(35000) });
  } catch (_) {
    return; // no answer, or one that is not usable: no line
  }
  if (seq !== tierVmSeq) return;
  tierVmStopped = !!r && r.state === "stopped";
  renderTierPick();
}

// tierLeaveCloneDir: a clone profile whose workspace is its clone dir, and the session will not be a clone: the workspace becomes the
// repo the clone was made from. True when it moved. Not re-entrant: the redraw the move causes cannot move again, and a clone dir
// that is the repo itself has nowhere to move to.
let tierMoving = false;
function tierLeaveCloneDir(p) {
  if (tierMoving || !p || !p.clone_of || tierSamePath(p.clone_of, p.default_cwd, window.HOME_DIR || "")) return false;
  if (!tierSamePath(getCwd(), p.default_cwd, window.HOME_DIR || "")) return false;
  tierMoving = true;
  try {
    setSpawnCwd(p.clone_of, "");
    onSpawnCwdChanged();
  } finally {
    tierMoving = false;
  }
  return true;
}

// tierEnterCloneDir: the mirror of tierLeaveCloneDir. A clone profile whose workspace is the repo it was cloned from, and the clone
// card is picked again: the workspace becomes the clone dir, which is what a clone session sends (spawnCwdFor). True when it moved.
// Shares tierMoving, so the redraw the move causes cannot move again.
function tierEnterCloneDir(p) {
  if (tierMoving || !p || !p.clone_of || tierSamePath(p.clone_of, p.default_cwd, window.HOME_DIR || "")) return false;
  if (!tierSamePath(getCwd(), p.clone_of, window.HOME_DIR || "")) return false;
  tierMoving = true;
  try {
    setSpawnCwd(p.default_cwd, "");
    onSpawnCwdChanged();
  } finally {
    tierMoving = false;
  }
  return true;
}

// tierShownRuntime: the runtime of the card on screen ("" before the first draw), the "before" of a runtime change.
function tierShownRuntime() {
  const el = $("tierpick");
  return el && el.dataset.value ? tierWhere(el.dataset.value).runtime : "";
}

// tierPick: a click on a card. Box · in place on a clone profile whose workspace is the clone dir moves the workspace to the repo
// the clone was made from (that is what "in place" edits), in the field and in the request.
function tierPick(key) {
  if (globalThis.spawnResume) return;
  // #375: the kinds put on this machine's login belong to one stay on Host: a runtime change forgets them.
  if (tierWhere(key).runtime !== tierShownRuntime()) spawnOwnLoginReset();
  tierPicked = key;
  const convert = key === "clone" && tierConvert({
    profile: currentProfile(), cwd: getCwd(), home: window.HOME_DIR || "", git: drawerDesktop() ? tierGitNow() : null, pick: key,
  });
  if (key !== "clone") tierLeaveCloneDir(currentProfile());
  else if (!convert) tierEnterCloneDir(currentProfile());
  setSegValue($("runtime-seg"), tierWhere(key).runtime);
  renderTierPick();
  updateRuntimeWarning();
  syncSpawnCopyLine();
  syncSpawnPreview();
  paintSpawnAcctHint();
  // The clone card of a git folder whose Start is a dialog anyway (choose among the projects for this repo, or a new project from this
  // one's settings): a click on the card asks it now (Cancel changes nothing). Make, use and convert are said by the line under the
  // cards and done by Start, never by a click on a card (#414 spec 7).
  const plan = convert ? tierStartPlan() : null;
  if (plan && (plan.mode === "dialog" || plan.mode === "choose")) $("spawn").requestSubmit();
}

// tierSegChanged: the phone's seg changed. Host is host; Box keeps a clone card.
function tierSegChanged(v) {
  if (globalThis.spawnResume) return;
  if (v !== tierShownRuntime()) spawnOwnLoginReset(); // #375, as tierPick
  // Box keeps a clone card: the one picked, or the one the cards show (a tap on the seg's selected Box fires this too).
  const el = $("tierpick");
  const shown = tierPicked === "clone" || (el && el.dataset.value === "clone");
  tierPicked = v === "host" ? "host" : (shown ? "clone" : "box");
  renderTierPick();
  updateRuntimeWarning();
  paintSpawnAcctHint();
}

// tierReset: a profile change forgets the pick; the cards pre-select again.
function tierReset() {
  tierPicked = "";
}

// tierApplyRuntime: a Duplicate keeps its card. `clone` is whether the session it copies was a clone.
function tierApplyRuntime(rt, clone) {
  if (rt === "host") tierPicked = "host";
  else if (rt === "box" && clone === true) tierPicked = "clone";
  else if (rt === "box" && clone === false) tierPicked = "box";
  else tierPicked = "";
  renderTierPick();
  paintSpawnAcctHint(); // the hint reads the card just applied
}

// spawnWhere: the ONE reader of where the dialog's session runs. No box layer: {}, nothing about the tier is sent. The desktop reads
// the cards ({runtime, clone}); the phone reads its seg, runtime only, so the profile still decides clone.
function spawnWhere() {
  if (globalThis.spawnResume) return globalThis.spawnResume.where;
  if (!boxRuntime) return {};
  if (drawerDesktop()) return tierWhere($("tierpick").dataset.value);
  const v = segValue($("runtime-seg"));
  return v ? { runtime: v } : {};
}

// tierHostFullAccess: the names of the profile's AWS connections the server marks full_access (/api/meta aws_connections). Only the
// boolean true counts; a name /api/meta does not list is left out.
function tierHostFullAccess(profile, entries) {
  const names = profile && Array.isArray(profile.aws_connections) ? profile.aws_connections : [];
  const list = Array.isArray(entries) ? entries : [];
  return names.filter((n) => list.some((c) => c && c.name === n && c.full_access === true));
}

// spawnCwdFor: the folder the request names. A clone session starts in the profile's clone dir; every other card in the workspace.
function spawnCwdFor(w) {
  if (globalThis.spawnResume) return globalThis.spawnResume.cwd;
  if (w && w.clone) return (currentProfile() || {}).default_cwd || getCwd();
  return getCwd();
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    TP_KEYS, TP_NO_CARD, tierLeaves, tierConvert, tierGitRepo, tierWhere, tierSamePath, tierWhy, tierHostState, tierCloneState, tierPreselect, tierOpensOn, tierOpensOnText, tierModel, tierVmFetch,
    tierHostDrops, tierHostKeeps, tierHostGuardrail, tierHostFullAccess,
    tierUsesParts, tierUsesText, tierLeftOutLine, tierPhoneLines, TP_CHANGE, tierStartPlan, tierStartLine, tierStartLineShown, tierPlannedProfile, tierPhoneConvertNow,
  };
}
