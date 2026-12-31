"use strict";

// The GitHub part of the Turn on dialog and of its "confirm again" form, for an app that reads GitHub (the preview's `github`,
// internal/web/apps_github.go):
//   - what it reads, in how many repositories of whom, with the names behind See; who does not get the alerts;
//   - what the project does not let it do yet, each line with the one press that allows it: "Allow for apps" posts …/allow-github with the rev
//     of that very need, "Allow it" (a website) saves the project itself, at the rev of the preview, and one saved as Host goes to Box with it;
//   - the repositories of other projects it does not cover: "Add them" posts …/add-repos with the ones that can be added, at the preview's rev;
//   - what GitHub says (POST …/github-check): asked when the dialog opens and on "Check again". It never stops Turn on.
// Every press widens what the project may reach, so it is bound to the project as it is on screen: one that was changed meanwhile is refused, and
// the preview is read again, with one line that says so. A confirm says here what the answer on screen has and the approval does not.
//
// appsenable.js asks appsGhBlocked, appsGhTrim and appsGhOwn; pfv-appsenable.js draws appsGhNodes and appsGhConfirmNodes and asks appsGhCheck;
// pfv-apps.js says appsGhWaits after a save of the project. An app that reads no GitHub has nothing of it.
// Classic script: every top-level name starts with appsGh/APPS_GH_. No require in the page: appsmodel.js's names are read bare, and at call time
// pfv-appsenable.js's pfappen*, pfv-apps.js's pfapp*, copydialog.js's cdSendProfile, profileform.js's withRev, withSchema, staleSave, pfAutoBox,
// pfBoxReasons, pfMovedLine and pfHostLock, deadline.js's withDeadline, and app.js's api, profiles and pfSchema.

const APPS_GH_CHANGED = "This project was changed meanwhile, so nothing was saved. This is how it is now.";
const APPS_GH_NOT_ASKED = "GitHub could not be asked now.";
const APPS_GH_ALERTS = "Only apps of this project that you approved get the alerts, not its sessions.";
const APPS_GH_ALERTS_KEY = "vulnerability_alerts";
const APPS_GH_NEED_CONN = "This project needs a GitHub App connection first";
const APPS_GH_HOST_WEBSITE = "This project opens on Host, which keeps no website list. Allowing it makes New session open on Box.";
// What the sessions of the project get in a repository that is added (the preview's `sessions`); any other word is one this page does not know.
const APPS_GH_SESSIONS = new Map([
  ["read", "Sessions of this project can then read them too."],
  ["write", "Sessions of this project can then read and push to them too."],
  ["issues", "Sessions of this project can then read them too, and write to their issues and pull requests."],
]);
const APPS_GH_SESSIONS_ANY = "Sessions of this project get them too.";
// How long a press waits for the project to be read again before the preview is read anyway: the dialog cannot be closed meanwhile.
const APPS_GH_MOVED_MS = 5000;
// A confirm names this many repositories in its sentence; more stand behind See.
const APPS_GH_NAMED = 3;

const appsGhStr = (v) => (typeof v === "string" ? v : "");
const appsGhStrs = (v) => (Array.isArray(v) ? v.filter((x) => typeof x === "string" && x !== "") : []);
const appsGhObjs = (v) => (Array.isArray(v) ? v.filter((x) => x && typeof x === "object") : []);
const appsGhCap = (s) => (s ? s.charAt(0).toUpperCase() + s.slice(1) : "");
// appsGhSaid: a server's words as a sentence of their own.
const appsGhSaid = (s) => (s === "" ? "" : appsGhCap(s.replace(/[.\s]+$/, "")) + ".");
const appsGhJoin = (list) => (list.length > 1 ? list.slice(0, -1).join(", ") + " and " + list[list.length - 1] : list.join(""));

// appsGhNew: this part's state in the dialog's (appsEnNew's `gh`). o.repos: the repositories the card asks a confirm for; o.approved: the targets
// of its approval, null when it has none. busy: the press that is out. locked: the server said that the project cannot be changed. see: which lists
// are open. check: what GitHub said, about these owners and Apps (appsGhAbout). said: what the last press did beside what was asked of it.
function appsGhNew(o) {
  const x = o && typeof o === "object" ? o : {};
  return {
    repos: appsGhStrs(x.repos), approved: Array.isArray(x.approved) ? appsGhObjs(x.approved).filter(appsGhTarget) : null, busy: "", locked: false,
    see: { reads: false, elsewhere: false, repos: false }, check: { state: "none", about: "", owners: [] }, said: "",
  };
}

const appsGhTarget = (t) => t.provider === "github";

const appsGhOf = (r) => (r && typeof r === "object" && r.github && typeof r.github === "object" ? r.github : null);
const appsGhOwners = (g) => appsGhObjs(g.owners).filter((o) => appsGhStr(o.owner) !== "");

// appsGhReads: "Reads Dependabot alerts, code and metadata of 10 repositories (acme)", as the server's summary has it. "" when it reads nothing now.
function appsGhReads(g) {
  const owners = appsGhOwners(g);
  const words = appsGhObjs(g.permissions).map((p) => appsGhStr(p.words) || appsGhStr(p.key)).filter(Boolean);
  if (!owners.length || !words.length) return "";
  const n = owners.reduce((sum, o) => sum + appsGhStrs(o.repos).length, 0);
  return "Reads " + appsGhJoin(words) + " of " + n + (n === 1 ? " repository (" : " repositories (") + appsGhJoin(owners.map((o) => o.owner)) + ")";
}

// appsGhTrim: the summary's lines without those this part says itself. "Reads no cloud account" goes too: it is what the summary has while the project
// has no GitHub connection the app can use, and it is no answer to what the app reads.
function appsGhTrim(r, lines) {
  const g = appsGhOf(r);
  if (!g) return lines;
  const reads = appsGhReads(g).toLowerCase();
  return lines.filter((l) => l.toLowerCase() !== reads && !/^(does not cover |reads no cloud account$)/i.test(l));
}

// appsGhOwn: a need this part draws with its press, so the list "Before it can run" does not say it as well. A website only in a project with a
// GitHub App: any other has to get one first.
function appsGhOwn(r, u) {
  const g = appsGhOf(r);
  if (!g) return false;
  return (u.kind === "github_permission" && u.fix === "allow_github") || (u.kind === "egress" && u.fix === "add_host" && appsGhOwners(g).length > 0);
}

// appsGhBlocked: why the server would refuse a turn on or a confirm for GitHub's part of what is missing, "" when it would not. A website is not
// one of these: the app can be on without it, and every run says that it is missing.
function appsGhBlocked(r) {
  const missing = appsGhObjs(r && r.unmet);
  if (missing.some((u) => u.kind === "github" || u.kind === "github_token")) return APPS_GH_NEED_CONN;
  const perms = missing.filter((u) => u.kind === "github_permission");
  if (!perms.length) return "";
  if (!perms.every((u) => u.fix === "allow_github")) return "It asks GitHub for more than an app may have";
  const words = new Map(appsGhObjs(r.github && r.github.permissions).map((p) => [p.key, appsGhStr(p.words)]));
  const keys = [...new Set(perms.flatMap((u) => appsGhStrs(u.permissions)))];
  return "Let apps read " + (appsGhJoin(keys.map((k) => words.get(k) || k)) || "this") + " first";
}

// appsGhList: what stands behind the See of the reads: the preview's own targets, which the press is bound to. Without a digest it has none: then
// what the project has, with no word on how the token is limited. Who it signs in as has a line of its own in the dialog.
function appsGhList(r, g) {
  let see = appsSeeList({ targets: appsGhObjs(r.targets).filter(appsGhTarget) });
  if (!see.groups.length) {
    const actions = appsGhObjs(g.permissions).map((p) => appsGhStr(p.key));
    see = appsSeeList({ targets: appsGhOwners(g).map((o) => ({ provider: "github", account: o.owner, repos: o.repos, actions })) });
    for (const x of see.groups) x.note = "";
  }
  for (const x of see.groups) x.signs = null;
  return see;
}

function appsGhSkipped(r, g) {
  const skipped = appsGhStrs(g.skipped);
  if (!skipped.length || appsGhObjs(r.unmet).some((u) => u.kind === "github_token")) return "";
  return "The repositories of " + appsGhJoin(skipped) + " are not watched: "
    + (skipped.length === 1 ? "it uses a personal access token" : "they use personal access tokens") + ", and an app needs a GitHub App connection.";
}

// appsGhLink: an address of GitHub's own pages, "" for any other: it comes from an answer of GitHub, and becomes a link.
const appsGhLink = (url) => (appsGhStr(url).startsWith("https://github.com/") ? url : "");

// appsGhAbout: whom a check asks about: each owner on screen with its App.
const appsGhAbout = (g) => appsGhOwners(g).map((o) => o.owner.toLowerCase() + " " + appsGhStr(o.app)).sort().join("\n");

// appsGhNames: the server's words say whose they are: they name an owner as "for acme".
const appsGhNames = (text, owner) => text.toLowerCase().split("for " + owner.toLowerCase()).slice(1).some((rest) => !/^[a-z0-9-]/.test(rest));

// appsGhCheckLine: what is not well with one owner: {text, link: {label, url} | null, named: the text says whose it is}. c: GitHub's answer for it,
// undefined when there is none.
function appsGhCheckLine(o, c) {
  const app = appsGhStr(o.app);
  const the = app ? 'The GitHub App "' + app + '"' : "The GitHub App of " + o.owner;
  const missing = appsGhJoin(appsGhStrs(c && c.missing)) || "what this app reads";
  const line = (text, named, label) => {
    const url = label ? appsGhLink(c.url) : "";
    return { text, named, link: url ? { label, url } : null };
  };
  const state = c ? c.state : "";
  if (state === "app_lacks") return line(the + " does not ask for " + missing + " yet.", !app, "Open its settings");
  if (state === "not_accepted") return line(the + " asks for " + missing + ". " + o.owner + " has not accepted it yet.", true, "Open on GitHub");
  if (state === "not_installed") return line(the + " is not installed on " + o.owner + ".", true, "Install it on GitHub");
  const text = appsGhStr(c && c.text);
  return line(appsGhSaid(text) || APPS_GH_NOT_ASKED, appsGhNames(text, o.owner), "");
}

// appsGhCheckView: what GitHub said of the owners on screen: {asking, ok, lines: [{text, link: {label, url} | null}], again}. An answer about other
// owners, or another App of one, is none; an owner without an answer was not asked. With more than one owner a line says whose it is, and the same
// words are said once, for all it is true of. The check looks at the permissions of the App only, not at the repositories, and ok says no more than
// that; it is "" while the project itself still lacks something (lacks): the app cannot read then, whatever GitHub gives.
function appsGhCheckView(check, g, lacks) {
  const out = { asking: false, ok: "", lines: [], again: false };
  if (check.about !== appsGhAbout(g)) return out;
  out.asking = check.state === "asking";
  if (check.state !== "done" && check.state !== "failed") return out;
  const owners = appsGhOwners(g);
  const answers = new Map(check.owners.map((c) => [appsGhStr(c.owner).toLowerCase(), c]));
  const lines = new Map();
  for (const o of owners) {
    const c = answers.get(o.owner.toLowerCase());
    if (c && c.state === "ok") continue;
    const line = appsGhCheckLine(o, c);
    const id = line.text + "\n" + (line.link ? line.link.url : "");
    if (!lines.has(id)) lines.set(id, Object.assign(line, { of: [] }));
    lines.get(id).of.push(o.owner);
  }
  out.lines = [...lines.values()].map((l) => ({ text: (owners.length > 1 && !l.named ? appsGhJoin(l.of) + ": " : "") + l.text, link: l.link }));
  if (!out.lines.length && !lacks) {
    out.ok = new Set(owners.map((o) => appsGhStr(o.app))).size > 1 ? "The GitHub Apps have the permissions this app needs." : "The GitHub App has the permissions this app needs.";
  }
  out.again = out.ok !== "" || out.lines.length > 0;
  return out;
}

// appsGhOnHost: New session opens the project on Host (its row of the list), so allowing a website moves it to Box. A project that names no tier
// cannot hold the GitHub connection this part needs, so a row that reads Host here is one saved as Host.
const appsGhOnHost = (profile) => !!profile && profile.runtime === "host" && !profile.saved_tier_unknown && pfHostLock(profile).length === 0;

// appsGhView: this part as data, null for an app that reads no GitHub. profile: the project's row of the list (null: not known), for a project
// that cannot be changed here.
//   -> {reads: {text, see, open} | null, alerts, skipped, needs: [{text, note, locked, press: {id, label, out} | null, need}],
//       elsewhere: {text, items: [{repo, where, why}], open, note, add: [repo]} | null, check}
function appsGhView(st, profile) {
  const r = st.shown ? st.shown.reply : null;
  const g = appsGhOf(r);
  if (!g) return null;
  const locked = st.gh.locked || (!!profile && profile.editable === false);
  const reads = appsGhReads(g);
  const v = {
    reads: reads ? { text: reads + ".", see: appsGhList(r, g), open: st.gh.see.reads } : null,
    alerts: reads && appsGhObjs(g.permissions).some((p) => p.key === APPS_GH_ALERTS_KEY) ? APPS_GH_ALERTS : "",
    skipped: appsGhSkipped(r, g), needs: [], elsewhere: null, check: appsGhCheckView(st.gh.check, g, appsGhObjs(r.unmet).length > 0),
  };
  for (const u of appsGhObjs(r.unmet).filter((x) => appsGhOwn(r, x))) {
    const host = u.kind === "egress" ? appsGhStr(u.host) : "";
    v.needs.push({
      text: appsGhSaid(appsGhStr(u.text)) + (host ? " Without it, every run fails." : ""), note: !host || locked ? "" : appsGhOnHost(profile) ? APPS_GH_HOST_WEBSITE : "Its sessions can then reach it too.",
      locked: host ? appsAddHostLocked(profile, host) : appsGitHubLocked(profile, u.permissions),
      press: locked || (host === "" && u.kind === "egress") ? null
        : host ? { id: "host:" + host, label: "Allow it", out: "Allowing…" } : { id: "allow", label: "Allow for apps", out: "Allowing…" },
      need: u,
    });
  }
  const other = appsGhObjs(g.elsewhere).filter((e) => appsGhStr(e.repo) !== "");
  if (other.length) {
    const add = locked ? [] : other.filter((e) => e.can_add === true).map((e) => e.repo);
    const left = other.length - add.length;
    v.elsewhere = {
      text: other.length === 1 ? "1 repository of your other projects is not covered." : other.length + " repositories of your other projects are not covered.",
      items: other.map((e) => ({ repo: e.repo, where: appsGhStrs(e.projects).length ? "In " + appsGhJoin(appsGhStrs(e.projects)) : "", why: e.can_add === true ? "" : appsGhCap(appsGhStr(e.why)) })),
      open: st.gh.see.elsewhere, add,
      note: !add.length ? "" : (APPS_GH_SESSIONS.get(g.sessions) || APPS_GH_SESSIONS_ANY) + (left ? " " + left + " of them cannot be added: See says why." : ""),
    };
  }
  return v;
}

// appsGhGrown: what the answer on screen has and the approval does not, over all owners and without letter case: {repos: ["owner/repository"],
// lines: what else is new}. It is the preview's own list, the one the press is bound to; without a digest that has none, and the repositories
// the project has now stand for it.
function appsGhGrown(r, g, approved) {
  const same = (s) => appsGhStr(s).toLowerCase();
  let now = appsGhObjs(r.targets).filter(appsGhTarget);
  if (!now.length) now = appsGhOwners(g).map((o) => ({ account: o.owner, repos: o.repos }));
  const repos = [], owners = [], signs = [], perms = [];
  for (const t of now) {
    const was = approved.filter((a) => same(a.account) === same(t.account));
    const had = (list) => new Set(was.flatMap((a) => appsGhStrs(a[list]).map(same)));
    const read = had("repos"), may = had("actions");
    repos.push(...appsGhStrs(t.repos).filter((n) => !read.has(same(n))).map((n) => t.account + "/" + n));
    if (!was.length) {
      owners.push(t.account);
      continue;
    }
    if (t.identity !== undefined && !was.some((a) => a.identity === t.identity)) signs.push(appsGitHubSigning(was[0], t, "before"));
    perms.push(...appsGhStrs(t.actions).filter((p) => !may.has(same(p))));
  }
  const asks = [...new Set(perms)];
  return {
    repos: [...new Set(repos)],
    lines: [
      owners.length ? appsGhJoin(owners) + (owners.length === 1 ? " is a new owner" : " are new owners") + ": this app was not allowed to read anything there yet." : "",
      ...signs, asks.length ? "It asks for " + (asks.length === 1 ? "a new permission" : "new permissions") + " too: " + appsGitHubList(asks) + "." : "",
    ].filter(Boolean),
  };
}

// appsGhConfirm: what a confirm says of GitHub, null when there is nothing to compare: {lead, items: the names behind See (none when the sentence has
// them), open, more: what else is new, wait}. The names are worked out from the answer on screen, never kept from the card: "Add them", a refused
// press and a card that was read earlier all give the press more to approve than the card names. Only before the first answer, when nothing can be
// confirmed, they are the card's. "No new trial" only where the server says that the approval goes on.
function appsGhConfirm(st) {
  if (st.mode !== "reconfirm") return null;
  const r = st.shown ? st.shown.reply : null;
  const g = appsGhOf(r);
  const asked = st.gh.repos.length > 0;
  if (r ? !g || (!asked && !st.gh.approved) : !asked) return null;
  const { repos, lines } = r ? appsGhGrown(r, g, st.gh.approved || []) : { repos: st.gh.repos, lines: [] };
  const named = repos.length <= APPS_GH_NAMED;
  const goesOn = !!r && r.keeps_approval === true && appsGhStr(r.power_digest) !== "";
  return {
    lead: !repos.length ? "" : "This project has " + (repos.length === 1 ? "a repository" : repos.length + " repositories") + " this app was not allowed to read yet" + (named ? ": " + appsGhJoin(repos) + "." : "."),
    items: named ? [] : repos.slice(), open: st.gh.see.repos, more: lines,
    wait: repos.length ? "Nothing is watched until you confirm." + (goesOn ? " No new trial is needed." : "") : "",
  };
}

// appsGhWaits: after a save of the project: a line for each app that now waits for a confirm, because a repository it was not allowed to read was
// added. was and now: the project's github before and after; only an owner reached with a GitHub App is read by apps. cards: the project's.
function appsGhWaits(cards, was, now) {
  const read = (b) => new Set(appsGhObjs(b && b.owners).filter((o) => appsGhStr(o.app) !== "")
    .flatMap((o) => appsGhStrs(o.repos).map((n) => (appsGhStr(o.owner) + "/" + n).toLowerCase())));
  const had = read(was);
  if (![...read(now)].every((n) => had.has(n))) {
    return appsGhObjs(cards).filter((c) => {
      const a = c.approval && typeof c.approval === "object" ? c.approval : {};
      return c.enabled !== false && !["off", "project_missing"].includes(c.state)
        && appsGhObjs(a.targets).concat(appsGhObjs(a.live_targets)).some((t) => t.provider === "github");
    }).map((c) => appsGhStr(c.app) + " will wait for you to confirm the new repositories.");
  }
  return [];
}

// --- the presses ---------------------------------------------------------------------------------------------------------------------------

const appsGhProfile = (name) => (typeof profiles !== "undefined" && Array.isArray(profiles) ? profiles : []).find((p) => p && p.name === name) || null;

// appsGhOut: a press is out, or the answer on screen is being read again: nothing else can be pressed on it.
const appsGhOut = (st) => st.gh.busy !== "" || st.posting || st.inflight;

const appsGhMoved = (e) => !!e && (e.code === "project_changed" || e.code === "profile_changed");

// appsGhRefusal: why a press was refused. A project changed meanwhile is told in the page's own words: it is on screen again, as it is now.
function appsGhRefusal(e) {
  if (appsGhMoved(e)) return APPS_GH_CHANGED;
  const msg = e && e.message ? String(e.message) : "";
  return e && e.status ? appsGhCap(msg) : "The project could not be changed" + (msg ? ": " + msg : "");
}

// appsGhPress: one press that changes the project (go), then the project's row and page (pfappProjectMoved), then the preview again, whatever
// came of it: in that order, as what the preview is drawn with (appsGhOnHost) reads the row. The press is out until the row is read, or
// APPS_GH_MOVED_MS, so nothing else is pressed on the answer that is about to go. A dialog that is gone by then gets no preview, and a
// refusal goes to the app's card.
async function appsGhPress(st, id, go) {
  if (appsGhOut(st)) return;
  st.gh.busy = id;
  st.gh.said = "";
  st.err = "";
  pfappenPaint();
  let err = null;
  try {
    await go();
  } catch (e) {
    err = e || new Error("");
  }
  if (err) {
    st.err = appsGhRefusal(err);
    if (err.code === "project_read_only") st.gh.locked = true;
  }
  if ((!err || appsGhMoved(err)) && typeof pfappProjectMoved === "function") {
    try { await withDeadline(APPS_GH_MOVED_MS, () => pfappProjectMoved(st.project)); } catch (_) { /* the press is done; the preview says what the project allows now */ }
  }
  st.gh.busy = "";
  if (pfappenSt !== st) {
    if (err && typeof pfappLate === "function") pfappLate(st.project, st.app, st.err);
    return;
  }
  await pfappenPreview();
  if (!err || pfappenSt !== st) return;
  // The refusal stands at the end of the dialog, which a phone may not show.
  const said = pfappenFind(document.getElementById("appen-body"), "err");
  if (said && typeof said.scrollIntoView === "function") said.scrollIntoView({ block: "nearest" });
}

// appsGhAllowHost: the website joins the project's own list, in a save of the project as it was shown (its rev is the preview's). The server
// takes a website on Box only, so a project saved as Host goes to Box in the same save (pfAutoBox), and the dialog says so after it.
async function appsGhAllowHost(st, host, rev) {
  const path = "/api/profiles/" + encodeURIComponent(st.project);
  const doc = await api(path);
  if (!doc || rev === "" || doc.rev !== rev) throw Object.assign(new Error("changed"), { code: "project_changed" });
  const have = appsGhStrs(doc.egress_allow);
  const hostKeeps = doc.runtime === "host";
  const sent = pfAutoBox(Object.assign({}, doc, { egress_allow: have.includes(host) ? have : have.concat(host) }), hostKeeps);
  const opened = appsGhOnHost(appsGhProfile(st.project));
  await cdSendProfile(path, "PUT", withSchema(withRev(sent.doc, doc), pfSchema.get()));
  if (sent.moved && opened) st.gh.said = pfMovedLine(pfBoxReasons(sent.doc, hostKeeps));
}

// appsGhCheck: ask GitHub, once for the owners on screen and their Apps, and again when a preview has others. Only the newest question's answer is
// drawn, and only in the dialog that asked. again: Check again was pressed.
async function appsGhCheck(st, again) {
  const g = appsGhOf(st.shown && st.shown.reply);
  if (!g || !appsGhOwners(g).length) return;
  const about = appsGhAbout(g);
  if (st.gh.check.about === about && !again) return;
  const check = { state: "asking", about, owners: [] };
  st.gh.check = check;
  pfappenPaint();
  try {
    const r = await api(pfappenPath(st.project, st.app, "github-check"), pfappenPost({}));
    check.owners = appsGhObjs(r && r.owners);
    check.state = "done";
  } catch (_) {
    check.state = "failed";
  }
  if (pfappenSt === st) pfappenPaint();
}

// --- drawing -------------------------------------------------------------------------------------------------------------------------------

// appsGhBtn: a button of this part. One that is out, or waits for another, stays where it is and keeps the keyboard: aria-disabled, not disabled.
function appsGhBtn(st, o, go) {
  const mine = o.id === st.gh.busy;
  const b = pfappenMk("button", "btn btn-sm", mine ? o.out : o.label);
  b.type = "button";
  b.dataset.k = "gh:" + o.id;
  if (mine) b.setAttribute("aria-busy", "true");
  if (o.press && appsGhOut(st)) b.setAttribute("aria-disabled", "true");
  b.onclick = go;
  return b;
}

// appsGhSee: See, or Hide, for one of this part's lists.
function appsGhSee(st, which, what) {
  const b = pfappenMk("button", "btn btn-ghost btn-sm appgh-see");
  b.type = "button";
  b.dataset.k = "gh:see:" + which;
  b.onclick = () => {
    st.gh.see[which] = !st.gh.see[which];
    pfappenPaint();
  };
  return pfappSeeButton(b, st.gh.see[which], what);
}

// appsGhRow: a line with its buttons at its end; they stay together, and go under the line where there is no room beside it.
function appsGhRow(p, ...btns) {
  const row = pfappenMk("div", "appgh-row");
  row.append(p);
  if (!btns.length) return row;
  const acts = pfappenMk("span", "appgh-acts");
  acts.append(...btns);
  row.append(acts);
  return row;
}

function appsGhLines(cls, items, one) {
  const ul = pfappenMk("ul", cls + "-list t-sm");
  for (const x of items) {
    const li = pfappenMk("li", cls + "-item");
    li.append(...one(x));
    ul.append(li);
  }
  return ul;
}
const appsGhRepo = (name) => pfappenMk("span", "mono", name);

function appsGhNeedNode(st, n) {
  const box = pfappenMk("div", "appgh-need");
  const press = n.press ? [appsGhBtn(st, Object.assign({ press: true }, n.press), () => appsGhPress(st, n.press.id, () => (n.need.kind === "egress"
    ? appsGhAllowHost(st, n.need.host, appsGhStr(st.shown.reply.rev))
    : api(pfappenPath(st.project, st.app, "allow-github"), pfappenPost({ rev: appsGhStr(n.need.rev) })))))] : [];
  box.append(appsGhRow(pfappenMk("p", "appgh-need-t c-amber t-sm", n.text), ...press));
  if (n.note) box.append(pfappenMk("p", "appgh-need-note muted t-sm", n.note));
  if (n.locked) box.append(pfappenMk("p", "appgh-locked muted t-sm", n.locked));
  return box;
}

function appsGhElsewhereNode(st, e) {
  const box = pfappenMk("div", "appgh-else");
  const add = e.add.length ? [appsGhBtn(st, { id: "add", label: "Add them", out: "Adding…", press: true }, () => appsGhPress(st, "add", () =>
    api(pfappenPath(st.project, st.app, "add-repos"), pfappenPost({ rev: appsGhStr(st.shown.reply.rev), repos: e.add }))))] : [];
  box.append(appsGhRow(pfappenMk("p", "appgh-else-t t-sm", e.text), appsGhSee(st, "elsewhere", "the repositories of your other projects"), ...add));
  if (e.open) {
    box.append(appsGhLines("appgh-else", e.items, (x) => [appsGhRepo(x.repo)]
      .concat(x.where ? pfappenMk("span", "appgh-where muted", x.where) : [], x.why ? pfappenMk("span", "appgh-whynot muted", x.why) : [])));
  }
  if (e.note) box.append(pfappenMk("p", "appgh-else-note muted t-sm", e.note));
  return box;
}

function appsGhCheckNode(st, c) {
  if (!c.asking && !c.again) return null;
  const box = pfappenMk("div", "appgh-check");
  box.setAttribute("role", "status");
  const again = c.again ? [appsGhBtn(st, { id: "check", label: "Check again", out: "" }, () => appsGhCheck(st, true))] : [];
  // Beside the one line there is, when that has no link of its own; else under the lines.
  const beside = c.ok !== "" || (c.lines.length === 1 && !c.lines[0].link);
  if (c.asking) box.append(pfappenMk("p", "appgh-asking muted t-sm", "Asking GitHub…"));
  if (c.ok) box.append(appsGhRow(pfappenMk("p", "appgh-check-ok muted t-sm", c.ok), ...again));
  for (const l of c.lines) {
    const btns = beside ? again : [];
    if (l.link) {
      const a = pfappenMk("a", "btn btn-sm", l.link.label);
      a.setAttribute("href", l.link.url);
      a.setAttribute("target", "_blank");
      a.setAttribute("rel", "noopener noreferrer");
      a.dataset.k = "gh:link:" + l.text;
      btns.push(a);
    }
    box.append(appsGhRow(pfappenMk("p", "appgh-check-t c-amber t-sm", l.text), ...btns));
  }
  if (!beside) box.append(...again);
  return box;
}

// appsGhNodes: this part of the dialog, in two pieces, for the summary to stand between them: what it reads, and what is still to do. [] for an app
// that reads no GitHub.
function appsGhNodes(st) {
  const v = appsGhView(st, appsGhProfile(st.project));
  if (!v) return { reads: [], rest: [] };
  const reads = pfappenMk("div", "appgh appgh-top");
  if (v.reads) {
    reads.append(appsGhRow(pfappenMk("p", "appgh-reads t-sm", v.reads.text), appsGhSee(st, "reads", "what it reads, and in which repositories")));
    if (v.reads.open) reads.append(pfappSeeBox(v.reads.see));
  }
  if (v.alerts) reads.append(pfappenMk("p", "appgh-alerts muted t-sm", v.alerts));
  if (v.skipped) reads.append(pfappenMk("p", "appgh-skipped muted t-sm", v.skipped));
  const rest = pfappenMk("div", "appgh appgh-rest");
  if (st.gh.said) {
    const said = pfappenMk("p", "appen-said t-sm", st.gh.said);
    said.setAttribute("role", "status");
    rest.append(said);
  }
  for (const n of v.needs) rest.append(appsGhNeedNode(st, n));
  if (v.elsewhere) rest.append(appsGhElsewhereNode(st, v.elsewhere));
  const check = appsGhCheckNode(st, v.check);
  if (check) rest.append(check);
  const some = (n) => (n.children.length ? [n] : []);
  return { reads: some(reads), rest: some(rest) };
}

// appsGhConfirmNodes: what a confirm says of GitHub, null for one that has nothing of it.
function appsGhConfirmNodes(st) {
  const c = appsGhConfirm(st);
  if (!c) return null;
  const out = [];
  if (c.lead) {
    const lead = pfappenMk("p", "appen-lead c-amber t-sm", c.lead);
    out.push(c.items.length ? appsGhRow(lead, appsGhSee(st, "repos", "the repositories that were added")) : lead);
    if (c.items.length && c.open) out.push(appsGhLines("appgh-new", c.items, (n) => [appsGhRepo(n)]));
  }
  for (const line of c.more) out.push(pfappenMk("p", "appgh-more c-amber t-sm", line));
  if (c.wait) out.push(pfappenMk("p", "appgh-wait t-sm", c.wait));
  return out;
}

if (typeof module !== "undefined" && module.exports) {
  // Under node these are appsmodel.js's (the page reads them bare).
  if (typeof appsSeeList === "undefined") {
    const { appsSeeList, appsGitHubLocked, appsAddHostLocked, appsGitHubSigning, appsGitHubList } = require("./appsmodel.js");
    Object.assign(globalThis, { appsSeeList, appsGitHubLocked, appsAddHostLocked, appsGitHubSigning, appsGitHubList });
  }
  if (typeof pfHostLock === "undefined") globalThis.pfHostLock = require("./profileform.js").pfHostLock;
  module.exports = { appsGhNew, appsGhView, appsGhConfirm, appsGhTrim, appsGhOwn, appsGhBlocked, appsGhCheck, appsGhNodes, appsGhConfirmNodes, appsGhWaits, APPS_GH_CHANGED };
}
