"use strict";

// The project page's Apps block as data (apps phase 1, task F2): one card per app instance of the project, from the card JSON of
// GET /api/projects/{p}/apps (internal/web/apps_api.go appCard). The state, its words, the approval and the problems are the server's:
// nothing here re-derives them. This file maps them to the lines a card shows and the one button each state or problem gets:
//   trial            -> Run trial (runs left today)
//   waiting_approval -> Approve (posts exactly approve_run + needs_hash from the server)
//   approved         -> Run now (runs left today)
//   ended            -> Renew, on the line that says so
//   anything else    -> no run button
// A problem's fix: add_host, open_accounts, add_connection, check_aws_config, choose_connection and reconfirm (both open F3's confirm),
// raise_ceiling (to the server's raise_to_usd), accept-not-narrowed (asks once more: appsWidenAsk), allow_github (posts the problem's own rev),
// choose_folder (opens the project's Folder block; not on the phone).
// migration_failed has words and no button; every other kind is words only.
// pfv-apps.js draws the model. Classic script: no require in the page; the names below are page globals (apps-model.test.js, vm test).

// The founder's line for an instance that uses an AWS connection signing in through IAM Identity Center (plan §8, F2, exact text).
const APPS_SSO_NOTE = "Unattended runs need your AWS sign-in to still be live. The default sign-in lasts 8 hours; your admin can extend it in IAM Identity Center (up to 90 days).";
// The founder's line for a box VM stopped by hand (plan §8, F5, exact text). The server sends it as vm_off_text; this is the same words.
const APPS_VM_OFF_TEXT = "Box VM is off: scheduled runs are skipped";
// A migration that failed is fixed by the next release (controller resolution 2).
const APPS_MIGRATION_NOTE = "Fixed in the next CuliBox release";
const APPS_NEXT_RELEASE_RE = /\bnext (?:CuliBox )?(?:release|version)\b/i;
// The store a newer CuliBox made: the server's own words (apps_api.go, code read_only), said once on the block; every power button waits.
const APPS_READ_ONLY_TEXT = "A newer CuliBox made the apps store, so apps can be looked at but not changed";
// Delete while a run is going: the server's refusal (code busy), said before the click.
const APPS_RUNNING_WHY = "This app is running; wait for the run to end";
// Renew while a run is going: the server's refusal, said before the click.
const APPS_RENEW_RUNNING_WHY = "This app is running now: try again when it is done";
// How long an approval lasts: the words the server takes, and what the person reads. The first is preselected.
const APPS_TERM_LABEL = "Allow this for";
const APPS_TERMS = [{ value: "90d", label: "90 days, then ask me again" }, { value: "until_stopped", label: "Until I stop it" }];
const APPS_TERM_DAYS = 90;
// Where an approval was given that was taken over from a CuliBox without records (internal/apps/requests.go adoptApproval): its approved_at is
// the day it was taken over, not the day a person approved it.
const APPS_OLDER = "an older CuliBox";
// The ways of narrowing that limit a step to the app's own reads. Any other word, or none, is shown as not limited.
const APPS_LIMITED = ["per_task", "premade_role"];
// The editor's lock sentence for a built-in template (app.js PF_LOCK_TEXT).
const APPS_BUILTIN_TEXT = "Built-in template \u2014 read only. Duplicate it to make one you own.";
const APPS_MISSED_TEXT = "Last run missed: your AWS sign-in had expired.";
const APPS_NONE_LEFT_WHY = "No runs left today: the limit counts Run now and Run trial together";

const APPS_CHIP = {
  trial: "Trial", waiting_approval: "Waiting for approval", approved: "Approved", running: "Running", paused: "Paused", held: "Held", off: "Off", ended: "Ended",
  project_missing: "Project deleted",
};
// The chip's colour: the kit's chip-ok, chip-needs (the person has something to do), or the plain chip.
const APPS_TONE = { approved: "ok", waiting_approval: "needs", paused: "needs", held: "needs", project_missing: "needs", ended: "needs" };

// A problem's fix as the button that does it. confirm is F3's dialog (reconfirm, or choose another connection).
const APPS_FIX = {
  add_host: { id: "add_host", label: "Add to Websites" },
  open_accounts: { id: "open_accounts", label: "Open Accounts" },
  add_connection: { id: "add_connection", label: "Add AWS access" },
  check_aws_config: { id: "check_aws_config", label: "Open Credentials" },
  choose_connection: { id: "confirm", label: "Choose a connection" },
  reconfirm: { id: "confirm", label: "Review and confirm" },
  "accept-not-narrowed": { id: "widen", label: "Allow it without the limit" },
  allow_github: { id: "allow_github", label: "Allow for apps" },
  choose_folder: { id: "choose_folder", label: "Choose a folder" },
};
// GitHub's permissions in the server's words (internal/config/github.go githubPermissionWords).
const APPS_GITHUB_WORDS = new Map([
  ["actions", "Actions"], ["checks", "checks"], ["contents", "code"], ["pull_requests", "pull requests"], ["issues", "issues"],
  ["metadata", "metadata"], ["statuses", "commit statuses"], ["vulnerability_alerts", "Dependabot alerts"],
]);
const APPS_LOST_TEXT = "AWS no longer lets CuliBox limit this connection, so the app does not run.";

const APPS_OWN_ON = "Runs without you.";
// What could not start, by what asked for the run.
const APPS_NOT_STARTED = { trial: "The trial", schedule: "The scheduled run", catch_up: "The catch-up run" };

// How a run ended, in plain words, by class (the runner's classes.go and the scheduler's skipped rows). A class not listed: the state's word.
const APPS_CLASS_WORDS = {
  ok: "finished",
  auth: "stopped, the AWS sign-in had ended",
  denied_tool: "stopped, the agent asked for a tool it may not use",
  budget_hit: "stopped, a spending cap was reached",
  quota: "stopped, the agent account's usage limit is used up",
  schema_invalid: "failed, the agent's answer had the wrong shape",
  missing_file: "failed, a step did not write a file it promised",
  crash: "failed, a step stopped with an error",
  timeout: "failed, a step ran past its time limit",
  need_unmet: "did not run, something it needs is missing",
  check_failed: "finished, but the check of the agent's answer failed",
  skipped_missed: "skipped, CuliBox was off or the computer was asleep",
  skipped_overlap: "skipped, the run before it was still going",
  skipped_reconfirm: "skipped, waiting for you to confirm",
  skipped_paused: "skipped, the app was paused",
  skipped_vm_off: "skipped, the box VM was off",
  skipped_ended: "skipped, the approval had ended",
};
const APPS_STATE_WORDS = { running: "running", succeeded: "finished", failed: "failed", skipped: "skipped", not_run: "did not run" };
const APPS_TRIGGER_WORDS = { trial: "trial", now: "Run now", catch_up: "catch-up" };
const APPS_DAYS = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
const APPS_MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

const appsStr = (v) => (typeof v === "string" ? v : "");
const appsNum = (v) => (typeof v === "number" && isFinite(v) ? v : 0);
const appsUp = (s) => (s ? s.charAt(0).toUpperCase() + s.slice(1) : "");

// appsMoney: "$1.23"; a cost above zero that rounds to nothing is "under $0.01".
function appsMoney(usd) {
  const n = appsNum(usd);
  if (n > 0 && n < 0.005) return "under $0.01";
  return "$" + n.toFixed(2);
}

// appsHostTime: "Mon 21 Dec 07:00" from an RFC 3339 time the server wrote in the host's zone. The clock is read off the string, never
// moved to the browser's zone: the schedule runs on host time (plan D7), so every time on the card is host time. "" for anything else.
function appsHostTime(rfc) {
  const m = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})/.exec(appsStr(rfc));
  if (!m) return "";
  const day = new Date(Date.UTC(Number(m[1]), Number(m[2]) - 1, Number(m[3])));
  if (isNaN(day.getTime())) return "";
  return APPS_DAYS[day.getUTCDay()] + " " + Number(m[3]) + " " + APPS_MONTHS[Number(m[2]) - 1] + " " + m[4] + ":" + m[5];
}

// appsHostDay: "24 Mar 2027", the host's day of a time the server wrote (read off the string, as appsHostTime does). "" for anything else.
function appsHostDay(rfc) {
  const m = /^(\d{4})-(\d{2})-(\d{2})T\d{2}:\d{2}/.exec(appsStr(rfc));
  const month = m ? APPS_MONTHS[Number(m[2]) - 1] : "";
  return month ? Number(m[3]) + " " + month + " " + m[1] : "";
}

// appsOtherSignIn: a run that stopped for a sign-in names one that is not AWS's. An auth stop is not always the AWS sign-in: the runner also
// writes "the agent account is not signed in" (runner/success.go). The run's own reason says which; an AWS reason (runner/broker.go) or none
// counts as AWS.
function appsOtherSignIn(run) {
  const reason = appsStr(run.reason).trim();
  return reason !== "" && !/\bAWS\b/.test(reason);
}

// appsRunWords: how a run ended ("finished", "skipped, the box VM was off"), "" for no run. A run can fail with every step done (what it found
// could not be read, say): its reason then names no step (the runner writes "step <id>: ..." for one), and is what is said. The row of a step
// (it has `step`) is a step, whatever its reason.
function appsRunWords(run) {
  if (!run || typeof run !== "object") return "";
  const st = appsStr(run.state);
  if (st === "running") return APPS_STATE_WORDS.running;
  const why = appsStr(run.reason).trim();
  if (appsStr(run.class) === "crash" && appsStr(run.step) === "" && why !== "" && !why.startsWith("step ")) return "failed, " + why;
  if (appsStr(run.class) === "auth" && appsOtherSignIn(run)) return "stopped, " + appsStr(run.reason).trim();
  return APPS_CLASS_WORDS[appsStr(run.class)] || APPS_STATE_WORDS[st] || st;
}

// appsRunLine: "Last run (trial), Fri 18 Dec 14:09: finished".
function appsRunLine(run) {
  const trig = APPS_TRIGGER_WORDS[appsStr(run.trigger)];
  const when = appsHostTime(run.ended) || appsHostTime(run.created);
  return "Last run" + (trig ? " (" + trig + ")" : "") + (when ? ", " + when : "") + ": " + appsRunWords(run);
}

// appsLeftLabel: a run button's words with the runs left today; null (the scheduler is not there) shows no count.
function appsLeftLabel(label, left) {
  if (typeof left !== "number") return label;
  return label + " (" + (left > 0 ? left + " left today" : "none left today") + ")";
}

function appsRunAction(id, label, left) {
  const none = typeof left === "number" && left <= 0;
  return { id, label: appsLeftLabel(label, left), left: typeof left === "number" ? left : null, off: none, why: none ? APPS_NONE_LEFT_WHY : "" };
}

// appsActions: the one run button of the state (the server's state, never the approved flag on its own).
function appsActions(c) {
  switch (c.state) {
    case "trial":
      // An approval that starts in the future (a wrong clock) is a trial with a renewal: the server refuses a trial there, and Renew is the way on.
      if ((appsApproval(c) || {}).renew === true) return [];
      return [appsRunAction("trial", "Run trial", c.run_now_left)];
    case "approved":
      return [appsRunAction("run", "Run now", c.run_now_left)];
    case "waiting_approval":
      // Approve posts the run and the hash the server showed; without both there is nothing to approve.
      if (appsStr(c.approve_run) === "" || appsStr(c.needs_hash) === "") return [];
      return [{ id: "approve", label: "Approve", left: null, off: false, why: "", run: c.approve_run, hash: c.needs_hash, digest: appsStr((appsApproval(c) || {}).power_digest) }];
  }
  return [];
}

// --- the approval: what the app may read, until when, and its renewal ---------------------------------------------------------------------

// appsApproval: the card's approval, null when it has none (an older server, or an app that waits for a confirm).
function appsApproval(c) {
  const a = c && typeof c === "object" ? c.approval : null;
  return a && typeof a === "object" && !Array.isArray(a) ? a : null;
}

const appsList = (v) => (Array.isArray(v) ? v : []);
const appsObjs = (v) => appsList(v).filter((x) => x && typeof x === "object");
const appsStrs = (v) => appsList(v).filter((x) => typeof x === "string" && x !== "");
const appsCount = (n, one) => n + " " + one + (n === 1 ? "" : "s");
const appsOffOrGone = (c) => c.state === "off" || c.state === "project_missing" || c.enabled === false;
const appsHasProblem = (c) => appsObjs(c.problems).length > 0 || appsOwnProblems(c).length > 0;

// appsOwnTroubles: of the connections that an app opens with its own role (`unattended` of the card or of the preview), those that do not work:
// [{connection, text}], each named in its text. Only "on" works; a state this page does not know does not.
function appsOwnTroubles(list) {
  return appsObjs(list).filter((u) => u.state !== "on").map((u) => {
    const connection = appsStr(u.connection);
    const name = '"' + connection + '"';
    const said = appsUp(appsStr(u.text));
    return { connection, said, text: said === "" ? "This app cannot get into the connection " + name + " without you now" : said.includes(name) ? said : "The connection " + name + ": " + said };
  });
}

// appsOwnProblems: the same as problems of the card, each with Fix (the dialog of that connection) and Turn off beside it. text is "" when it
// is the card's state line.
function appsOwnProblems(c, readOnly) {
  if (appsOffOrGone(c)) return [];
  return appsOwnTroubles(c.unattended).map((u) => {
    const buttons = !readOnly && u.connection !== "";
    return {
      kind: "own_role", text: u.said !== "" && u.said === appsUp(appsStr(c.state_text)) ? "" : u.text,
      fix: buttons ? { id: "own_role", label: "Fix", connection: u.connection } : null, off: buttons ? { label: "Turn off" } : null, note: "",
    };
  });
}

// appsUntil: "until 24 Mar 2027" or "until you stop it". "" when the end cannot be read: that is never told as an approval without an end.
function appsUntil(a) {
  const day = appsHostDay(a.ends);
  if (day) return "until " + day;
  return a.term === "until_stopped" && a.ends === "" ? "until you stop it" : "";
}

// appsEnd: the end of an approval, to compare: ms, Infinity for one with no end, NaN (later than nothing) when it cannot be read.
const appsEnd = (a) => (a.term === "until_stopped" && a.ends === "" ? Infinity : Date.parse(a.ends));

// --- an app on GitHub: a target of its approval is one owner, read through a GitHub App ---

const appsOnGitHub = (t) => t.provider === "github";
const appsJoin = (list) => (list.length > 1 ? list.slice(0, -1).join(", ") + " and " + list[list.length - 1] : list.join(""));

// appsGitHubWords: a permission in GitHub's own words; a name nobody knows is said as it is.
const appsGitHubWords = (key) => APPS_GITHUB_WORDS.get(key) || key;

// appsGitHubReads: these permissions ("contents" or "contents:read") in words, in the order of the server's sentence. One that is not only read says so.
function appsGitHubReads(perms) {
  return appsStrs(perms).map((p) => {
    const [key, level] = p.split(":");
    return appsGitHubWords(key) + (level && level !== "read" ? " (" + level + ")" : "");
  }).sort();
}
// appsGitHubList: the same as one phrase: "Dependabot alerts, code and metadata".
const appsGitHubList = (perms) => appsJoin(appsGitHubReads(perms));

// appsGitHubAlso: what apps of a project may read and its sessions may not (app_permissions), for both editors of a project. "" for none.
function appsGitHubAlso(perms) {
  const keys = perms && typeof perms === "object" ? Object.keys(perms) : [];
  return keys.length ? "Apps may also read: " + appsGitHubReads(keys).join(", ") : "";
}

// appsGitHubAs: the words after "signs in" for a target on GitHub: 'to acme as the GitHub App "main"'. Its identity is "github-app:<name>:<client id>";
// whole: with the id, which tells two Apps of one name apart.
function appsGitHubAs(t, whole) {
  const [kind, name, ...id] = appsStr(t.identity).split(":");
  if (kind !== "github-app" || !name) return "";
  return "to " + appsStr(t.account) + ' as the GitHub App "' + name + '"' + (whole ? " (" + id.join(":") + ")" : "");
}

// appsGitHubSigning: appsSigningLines for one owner on GitHub.
function appsGitHubSigning(was, now, then) {
  if (appsStr(was.identity) === appsStr(now.identity)) return "";
  const whole = appsGitHubAs(was) === appsGitHubAs(now);
  const said = appsGitHubAs(now, whole);
  return "It signed in " + (appsGitHubAs(was, whole) || "as someone CuliBox cannot read") + " " + then + ", and signs in "
    + (said === "" ? "as someone CuliBox cannot read" : said.slice(said.indexOf(" as ") + 1)) + " now.";
}

// appsGitHubMayRead: "3 things in 10 repositories of acme and 2 of acme-labs". "" for no read.
function appsGitHubMayRead(targets) {
  const reads = new Set(targets.flatMap((t) => appsStrs(t.actions)));
  if (!reads.size) return "";
  const of = targets.map((t, i) => {
    const n = appsStrs(t.repos).length;
    return n + (i ? "" : n === 1 ? " repository" : " repositories") + " of " + appsStr(t.account);
  });
  return appsCount(reads.size, "thing") + " in " + appsJoin(of) + (targets.every(appsLimited) ? "" : ", but its runs are not limited to them");
}

// appsGitHubLocked: why "Allow for apps" is not offered: the project cannot be changed from here ("" when it can, or is not known). perms: the
// permissions it would have added.
function appsGitHubLocked(profile, perms) {
  if (!profile || typeof profile !== "object" || profile.editable !== false) return "";
  if (profile.source !== "config") return APPS_BUILTIN_TEXT;
  return appsStr(profile.name) + " is set in config.json: add " + appsJoin(appsStrs(perms)) + " to app_permissions of its github there, or Duplicate it to change it.";
}

// appsPast: the past skill runs an approval's app reads ({source, folder}), null for none.
const appsPast = (a) => (a.past_conversations && typeof a.past_conversations === "object" ? a.past_conversations : null);

// appsMayRead: 'May read 5 things in account "sandbox", until 24 Mar 2027', only for an approval in force ("" for any other). The count is
// of different reads (the case of an action does not make another one), over every account the app reads. Where AWS does not limit its runs to
// those reads the sentence says so: they get all that the permission set allows. What it reads on GitHub follows, with its own count. Past
// conversations are named first: they are in no account, so the count and the limit words that follow do not speak of them.
function appsMayRead(a) {
  const until = appsUntil(a);
  if (a.state !== "approved" || until === "") return "";
  const reads = new Set();
  const accounts = new Set();
  const wide = new Set();
  const also = appsPast(a) ? "past conversations and " : "";
  const onGitHub = appsGitHubMayRead(appsObjs(a.targets).filter(appsOnGitHub));
  for (const t of appsObjs(a.targets).filter((x) => !appsOnGitHub(x))) {
    const actions = appsStrs(t.actions);
    for (const x of actions) reads.add(appsStr(t.provider) + " " + x.toLowerCase());
    if (!actions.length) continue;
    const name = '"' + (appsStr(t.connection) || appsStr(t.account)) + '"';
    accounts.add(name);
    if (!appsLimited(t)) wide.add(name);
  }
  if (reads.size) {
    const names = [...accounts];
    const last = names.pop();
    const but = !wide.size ? "" : ", but its runs" + (wide.size < accounts.size ? " on " + [...wide].join(" and ") : "") + " are not limited to them";
    return "May read " + also + appsCount(reads.size, "thing") + (names.length ? " in accounts " + names.join(", ") + " and " : " in account ") + last + but
      + (onGitHub ? " and " + onGitHub : "") + ", " + until;
  }
  if (onGitHub) return "May read " + also + onGitHub + ", " + until;
  if (also) return "May read past conversations, " + until;
  const hosts = appsStrs(a.hosts).length;
  return hosts ? "May reach " + appsCount(hosts, "website") + ", " + until : "";
}

// appsPrice: the price of one request as it is: "$0.01", and "$0.0004" where cents would round it away. Rounded to 6 places first, so a
// value floating point left a hair off its cents is still told in cents.
function appsPrice(usd) {
  const n = Number(appsNum(usd).toFixed(6)) || appsNum(usd);
  return "$" + (Number(n.toFixed(2)) === n ? n.toFixed(2) : String(n));
}

const appsLimited = (t) => APPS_LIMITED.includes(t.narrowed_by);

// appsSignsAs: the words after "signs in" for a target's identity ("" when there is none). whole: its full name, not the role's short one.
function appsSignsAs(t, whole) {
  const id = appsStr(t.identity);
  if (id === "") return "";
  const role = /^arn:[^:]*:iam::\d*:role\/(?:.*\/)?([^/]+)$/.exec(id);
  if (role) return (t.narrowed_by === "premade_role" ? "as its own role " : "as the role ") + (whole ? id : role[1]);
  if (id.startsWith("AWSReservedSSO_") && !whole) return "with the permission set " + id.slice("AWSReservedSSO_".length);
  return "as " + id;
}

// appsSignsLine: who the app signs in as on one connection: {text, full}. named: the line says which connection (one on GitHub always names its
// owner). full is the whole name, "" when the text has all of it.
function appsSignsLine(t, named) {
  if (appsOnGitHub(t)) {
    const on = appsGitHubAs(t);
    return { text: on === "" ? "CuliBox cannot read who it signs in to " + appsStr(t.account) + " as" : "Signs in " + on, full: "" };
  }
  const on = named ? 'On "' + appsStr(t.connection) + '" ' : "";
  const as = appsSignsAs(t);
  if (as === "") return { text: on + "CuliBox cannot read who it signs in as", full: "" };
  const id = appsStr(t.identity);
  return { text: (on ? on + "it signs in " : "Signs in ") + as + (t.narrowed_by === "premade_role" ? ", without you" : ""), full: id.startsWith("arn:") && !as.endsWith(id) ? id : "" };
}

// appsSigningLines: what changed in how the app signs in, a line for each connection: the server's record against what is there now (signing, on
// the card and in the preview). named: each line says which connection.
function appsSigningLines(signing, named) {
  return appsObjs(signing).map((c) => {
    const [was, now] = [c.was, c.now].map((t) => (t && typeof t === "object" ? t : {}));
    const then = c.approved === true ? "when you approved it" : "before";
    if (appsStr(c.connection).startsWith("github:")) return appsGitHubSigning(was, now, then);
    const on = named ? 'On "' + appsStr(c.connection) + '" it ' : "It ";
    const moved = appsStr(was.account) !== appsStr(now.account);
    const out = [];
    if (moved || appsStr(was.identity) !== appsStr(now.identity) || appsSignsAs(was) !== appsSignsAs(now)) {
      const whole = !moved && appsSignsAs(was) === appsSignsAs(now); // two roles with one short name
      const say = (t) => (appsSignsAs(t, whole) || "as someone CuliBox cannot read") + (moved ? " in account " + (appsStr(t.account) || "unknown") : "");
      out.push(on + "signed in " + say(was) + " " + then + ", and signs in " + say(now) + " now.");
    }
    if (appsLimited(was) !== appsLimited(now)) {
      out.push(appsLimited(was) ? "AWS limited it to this app's reads then, and does not now." : "AWS did not limit it to this app's reads then, and does now.");
    }
    return out.join(" ");
  }).filter((x) => x !== "");
}

// appsSeeList: what stands behind See, and in the renew dialog.
//   -> {groups: [{kind: "past" | "actions" | "github" | "hosts" | "paid", head, signs: {text, full} | null, items: [text], limited: true | false | null, note, repos?}], approved}
// One "actions" group for each account and one "github" group for each owner: who the app signs in as there, and its note says whether a step gets
// these reads only. repos ({head, items}) are the repositories of a "github" group, which has its reads in words. approved is "" before it is approved.
// The "past" group is first: whose conversations are read, which is no power of the approval.
function appsSeeList(approval) {
  const a = approval && typeof approval === "object" ? approval : {};
  const groups = [];
  const past = appsPast(a);
  if (past) {
    // Without a folder of the Host there are no Host conversations, notes or rules files.
    const folder = appsStr(past.folder);
    groups.push({
      kind: "past", head: "Past conversations", signs: null, items: (folder ? [folder] : []).concat("This project's boxes"), limited: null,
      note: folder ? "Also the notes agents saved here and this project's rules files" : "",
    });
  }
  for (const t of appsObjs(a.targets)) {
    const name = appsStr(t.connection);
    const id = appsStr(t.account);
    const limited = appsLimited(t);
    if (appsOnGitHub(t)) {
      const repos = appsStrs(t.repos);
      groups.push({
        kind: "github", head: id + " on GitHub", signs: appsSignsLine(t), items: appsGitHubReads(t.actions).map(appsUp), limited,
        note: limited ? "Limited to these reads in these repositories" : "Not limited to these reads",
        repos: { head: repos.length === 1 ? "1 repository" : repos.length + " repositories", items: repos },
      });
      continue;
    }
    groups.push({
      kind: "actions", head: "Account " + (name ? '"' + name + '"' + (id ? " (" + id + ")" : "") : id), signs: appsSignsLine(t), items: appsStrs(t.actions),
      limited, note: limited ? "Limited to these reads" : "Not limited to these reads",
    });
  }
  const hosts = appsStrs(a.hosts);
  if (hosts.length) groups.push({ kind: "hosts", head: "Websites", signs: null, items: hosts, limited: null, note: "" });
  const paid = appsObjs(a.paid).map((p) => appsStr(p.name) + ": " + appsPrice(p.usd_per_request) + " a request, up to " + appsCount(appsNum(p.per_run_requests), "request")
    + " a run, at most " + appsMoney(p.per_month_usd) + " a month");
  if (paid.length) groups.push({ kind: "paid", head: "Paid APIs", signs: null, items: paid, limited: null, note: "" });
  const day = appsHostDay(a.approved_at);
  const where = appsStr(a.approved_where);
  return { groups, approved: day === "" ? "" : where === APPS_OLDER ? "Approved in " + where + "." + (a.term === "90d" ? " Its " + APPS_TERM_DAYS + " days count from " + day + "." : "")
    : "Approved " + day + (where ? " in " + where : "") };
}

// appsLive: the approval as a press on this card would give it: with the targets of now (live_targets), which can be more than were approved. null when
// they could not be read: the old ones are never shown in their place. An older server sends none: the approval as it is.
function appsLive(a) {
  if (!a || a.live_targets === undefined) return a;
  return Array.isArray(a.live_targets) ? Object.assign({}, a, { targets: a.live_targets }) : null;
}

// appsTermField: the choice of how long, for the Turn on and the renew dialog.
function appsTermField(value) {
  return { label: APPS_TERM_LABEL, value, options: APPS_TERMS.map((t) => Object.assign({}, t)) };
}

const appsIsTerm = (term) => APPS_TERMS.some((t) => t.value === term);

// appsApprovalNotice: the one sentence about an approval that ends soon or has ended, with Renew, for the card and for the run page above the
// report: {kind: "ends" | "ended" | "future", text, button: {id: "renew", label, off, why} | null}, or null when there is nothing to say. With a problem
// on the card there is none: the problem is said first, and Renew comes when it is fixed. The same for a paused card (the server refuses to renew it).
// Whether it may be renewed is the server's (approval.renew). The button needs the hash and the digest it posts. An ended
// card with no Renew keeps the server's sentence, which says what to do; so does one that was stopped, or whose end is still to come (o.now, ms):
// its end did not happen. "future": it starts later (a wrong clock), in the server's words. o.readOnly: no Renew, and the block says why.
function appsApprovalNotice(card, o) {
  const c = card && typeof card === "object" ? card : {};
  const a = appsApproval(c);
  const readOnly = !!(o && o.readOnly === true);
  if (!a || appsOffOrGone(c) || appsHasProblem(c) || c.state === "paused" || appsStr(c.paused) !== "") return null;
  const now = o && typeof o.now === "number" ? o.now : Date.now();
  const day = appsHostDay(a.ends);
  const server = appsUp(appsStr(c.state_text));
  let button = null;
  if (!readOnly && a.renew === true && appsStr(c.needs_hash) !== "" && appsStr(a.power_digest) !== "") {
    const off = appsRunning(c);
    button = { id: "renew", label: "Renew", off, why: off ? APPS_RENEW_RUNNING_WHY : "" };
  }
  // A card held for another reason has a problem of its own, or no renewal.
  if ((c.state === "held" || c.state === "trial") && a.renew === true && server) return { kind: "future", text: server, button };
  if (c.state === "ended") {
    const past = day !== "" && a.state === "ended" && Date.parse(a.ends) <= now;
    const own = past ? "The approval ended on " + day + ", so it does not run." : "";
    const text = own && (button || readOnly) ? own : server || own;
    return text ? { kind: "ended", text, button } : null;
  }
  if (day === "") return null;
  if (a.state === "approved" && a.renew === true && !readOnly) return { kind: "ends", text: "This approval ends on " + day + ".", button };
  return null;
}

// appsRenewNew: the renew dialog's state, from the card it is opened on; null when the card offers no Renew. It keeps the list, the hash and
// the digest of that card, so a card read again under the open dialog never changes what the press agrees to.
function appsRenewNew(card, o) {
  const n = appsApprovalNotice(card, o);
  if (!n || !n.button || n.button.off) return null;
  const a = appsApproval(card);
  const live = appsLive(a);
  if (!live) return null;
  return {
    project: appsStr(card.project), app: appsStr(card.app), id: appsStr(a.id), end: appsEnd(a), see: appsSeeList(live), hash: card.needs_hash, digest: a.power_digest,
    term: APPS_TERMS[0].value, posting: false, err: "", said: "", gone: false,
  };
}

// appsRenewAgain: the renewal was refused with `msg`, and this is the card as it is now: the dialog shows its list, and keeps the choice and the
// words. A card that offers no Renew any more leaves nothing to press; one that could not be read (null) changes nothing. A card with another
// approval in force that lasts longer was renewed after all (the answer was lost on the way, or another page did it): that is said instead.
// One with the old end was not: confirming the app again, or another way to sign in, also makes a new approval.
function appsRenewAgain(st, card, msg, o) {
  st.posting = false;
  st.err = appsStr(msg);
  if (!card) return st;
  const a = appsApproval(card);
  if (a && a.state === "approved" && st.id !== "" && appsStr(a.id) !== "" && a.id !== st.id && appsEnd(a) > st.end) {
    const until = appsUntil(a);
    return Object.assign(st, { said: "The approval is renewed" + (until ? ", " + until : "") + ".", err: "", gone: true });
  }
  const now = appsRenewNew(card, o);
  if (now) return Object.assign(now, { term: st.term, err: st.err });
  st.gone = true;
  return st;
}

function appsRenewTerm(st, term) {
  if (appsIsTerm(term)) st.term = term;
}

function appsRenewView(st) {
  return { title: "Renew " + st.app + " in " + st.project, see: st.see, term: appsTermField(st.term), confirmLabel: st.posting ? "Renewing…" : "Renew", ready: !st.posting && !st.gone, err: st.err, said: st.said };
}

// appsRenewBody: what POST …/renew is sent.
function appsRenewBody(st) {
  return { needs_hash: st.hash, power_digest: st.digest, term: st.term };
}

// appsApproveSentence: the approve panel's last line: until when the approval would last. The days start at the press, so the end is counted
// from now (ms) on the host's calendar; the host's offset is read off a time the server wrote on this card. A card without an approval, or
// with a term this page does not know, keeps the words it had.
function appsApproveSentence(card, now) {
  const c = card && typeof card === "object" ? card : {};
  const a = appsApproval(c);
  const lead = "Approving lets it run on its schedule and with Run now";
  if (a && a.term === "until_stopped") return lead + " until you stop it.";
  if (!a || a.term !== "90d") return lead + ", inside the same limits.";
  const trial = c.last_trial && typeof c.last_trial === "object" ? c.last_trial : {};
  const sch = c.schedule && typeof c.schedule === "object" ? c.schedule : {};
  const at = new Date(now + appsHostOffset([trial.ended, trial.created, sch.next], now));
  const end = new Date(Date.UTC(at.getUTCFullYear(), at.getUTCMonth(), at.getUTCDate() + APPS_TERM_DAYS));
  return lead + " until " + appsHostDay(end.toISOString()) + ".";
}

// appsApproveSee: what stands behind See where a trial is approved: the press approves exactly this list. null when the card has none.
function appsApproveSee(card) {
  const a = appsLive(appsApproval(card));
  const see = a ? appsSeeList(a) : null;
  return see && see.groups.length ? see : null;
}

// appsHostOffset: the host's offset from UTC in ms, off the first of these times that carries one; none: the browser's own.
function appsHostOffset(times, now) {
  for (const t of times) {
    const m = /T[\d:.]+(?:(Z)|([+-])(\d{2}):(\d{2}))$/.exec(appsStr(t));
    if (m) return m[1] ? 0 : (m[2] === "-" ? -1 : 1) * (Number(m[3]) * 60 + Number(m[4])) * 60000;
  }
  return -new Date(now).getTimezoneOffset() * 60000;
}

// appsApproveBody: what POST …/approve is sent: the run, the hash and the digest of the Approve action (appsActions) the panel was opened
// with. An older server knows no digest and refuses a field it does not know, so there is none in its body.
// null without an action: the card has nothing to approve now (a problem hides it).
function appsApproveBody(action) {
  if (!action) return null;
  const b = { run: action.run, needs_hash: action.hash };
  if (appsStr(action.digest) !== "") b.power_digest = action.digest;
  return b;
}

// --- a run or a trial that needs a sign-in first --------------------------------------------------------------------------------------------

// appsWaitNew: the wait for a sign-in, from the server's refusal (code sign_in_needed) of o.op ("run" | "trial") on o.app of o.project, o.gen
// being the page's count of projects it held. null when it is another refusal, or names no sign-in to open: its words are then the card's
// refusal as today. start: the sign-in opens by itself; not when `prev`, the wait just done, was for the very same sign-in, so a host that
// keeps refusing one never makes the page go round.
function appsWaitNew(o, prev) {
  const r = o.reply && typeof o.reply === "object" ? o.reply : {};
  const from = appsStr(r.source_profile);
  if (r.code !== "sign_in_needed" || from === "" || (o.op !== "run" && o.op !== "trial")) return null;
  return { op: o.op, project: appsStr(o.project), app: appsStr(o.app), gen: o.gen, profile: from, text: appsUp(appsStr(r.error)), start: !(prev && prev.profile === from), over: false };
}

// appsWaitView: what the card draws while it waits; null once it is over. flow: the sign-in as credentials.js holds it (its link and code are
// drawn by ssoFlowNodes); with none, or one that is gone, signIn asks for the Sign in button.
// A sign-in the page could not start here ("cmd": a command for the host) is not watched, so nothing would start by itself after it.
function appsWaitView(w, flow) {
  if (!w || w.over) return null;
  const trial = w.op === "trial";
  const note = flow && flow.state === "cmd" ? "Sign in on the host, then press " + (trial ? "Run trial" : "Run now") + " again."
    : (trial ? "The trial" : "The run") + " starts by itself when the sign-in is done.";
  return {
    text: w.text, note, profile: w.profile,
    signIn: !flow || flow.state === "gone", cancelLabel: "Cancel",
  };
}

// appsWaitDone: the sign-in `profile` is done: the POST to make now ("run" | "trial"), or "". It is answered once, and only on the page that
// asked: here is {project, gen} as they are now, and a page that left the project, even if it came back, starts nothing.
function appsWaitDone(w, profile, here) {
  if (!w || w.over || profile !== w.profile) return "";
  w.over = true;
  return here && here.project === w.project && here.gen === w.gen ? w.op : "";
}

function appsWaitCancel(w) {
  if (w) w.over = true;
}

// appsWaitMissed: the sign-in is done, and nothing started by itself: the page was elsewhere. The card says what to press.
function appsWaitMissed(w) {
  return w.op === "trial" ? "The trial did not start: press Run trial." : "The run did not start: press Run now.";
}

// appsPower: the card's Turn off (Stop, on a card with an approval) / Turn on (POST …/disable, or F3's Turn on dialog). An instance that is off is turned on again from its
// card (its data kept: it was never taken out of the list); one whose project is gone has neither (nothing could run, the card's way out is
// Delete). A problem does not hide it: turning an app off is also the way out of one the person does not want to fix.
function appsPower(c) {
  if (c.state === "off") return { id: "on", label: "Turn on" };
  if (c.state === "project_missing" || c.enabled === false) return null;
  return { id: "off", label: appsApproval(c) ? "Stop" : "Turn off" };
}

// appsRunning: a run is going now (the engine's busy check is on the run, whatever the card's state says first).
function appsRunning(c) {
  return c.state === "running" || !!(c.running && typeof c.running === "object" && c.running.state === "running");
}

// appsOffAsk: the Stop confirm (askConfirm's options). Stopping ends the approval, so a run in progress gets no new access; what a run was
// given before that ends by itself, and the dialog says when, for each kind of connection: also with no run going, since one that ended a
// moment ago can have left some.
// On a card without an approval (an older server) it is Turn off: future runs only, a run in progress is left to finish.
function appsOffAsk(card) {
  const c = card && typeof card === "object" ? card : {};
  const a = appsApproval(c);
  if (a) {
    const github = appsObjs(a.targets).some(appsOnGitHub);
    const targets = appsObjs(a.targets).filter((t) => !appsOnGitHub(t));
    // Only a role's access is always short. AWS may limit a permission set only since the last run, and the record does not keep that.
    const wide = targets.filter((t) => !appsLimited(t));
    const either = targets.filter((t) => appsLimited(t) && !appsStr(t.identity).startsWith("arn:"));
    const short = targets.length - wide.length - either.length;
    const on = (list) => " on " + list.map((t) => '"' + (appsStr(t.connection) || appsStr(t.account)) + '"').join(" and ");
    const notes = [], has = "Access a run already has";
    if (wide.length) notes.push(has + on(wide) + " is not limited, and can last for hours after this.");
    if (either.length) notes.push(has + (either.length < targets.length || github ? on(either) : "") + " ends within 15 minutes, or can last for hours if AWS did not limit it yet when the run got it.");
    if (short) notes.push(has + (short < targets.length ? " on the other connections" : github ? " on AWS" : "") + " ends within 15 minutes.");
    // A step's token is ended with the step; GitHub ends one that could not be after an hour.
    if (github) notes.push(has + " on GitHub ends with its step, after an hour at most.");
    const access = !github ? "AWS access" : targets.length ? "access to AWS or GitHub" : "access to GitHub";
    return {
      title: "Stop " + appsStr(c.app) + "?",
      body: "It stops now: nothing starts after this, and a run in progress gets no new " + access + ". Its data, runs and settings stay.",
      notes, confirmLabel: "Stop",
    };
  }
  return {
    title: "Turn off " + appsStr(c.app) + "?",
    body: "It stops running on its schedule, and Run now stops working. Its data, runs and settings stay. Turning it on again asks you to confirm what it needs, and it continues where it stopped.",
    notes: appsRunning(c) ? ["The run in progress finishes; nothing starts after it."] : [],
    confirmLabel: "Turn off",
  };
}

// appsWidenAsk: the second question of "Allow it without the limit" (askConfirm's options). A trial that ran with the limit proves nothing about
// a run without it, so the server starts the trial anew.
function appsWidenAsk(card, connection) {
  const trial = card.state === "trial" || card.state === "waiting_approval";
  return {
    title: "Allow " + appsStr(card.app) + " without the limit?",
    body: 'Its runs then get everything the permission set of "' + connection + "\" allows, not only this app's reads. AWS gives that access for hours, and it lasts past Stop or the end of the approval.",
    notes: trial ? ["The trial has to run again before you can approve it."] : [], confirmLabel: APPS_FIX["accept-not-narrowed"].label, danger: true,
  };
}

// appsProblem: one problem as {kind, text, fix, note, repos}. text is "" when it would repeat the state line (a paused or held card's words). profile:
// the project's row of the list, for a fix that would change it. repos: the repositories a confirm is about.
function appsProblem(p, c, phone, readOnly, profile) {
  const kind = appsStr(p.kind);
  const fix = appsStr(p.fix);
  // The server's words for a lost connection end "...: choose another"; the card's button says "Choose a connection" right after them, so the
  // card leaves those two words off (the enable dialog's lead keeps the server's line whole).
  let text = appsStr(p.text);
  if (fix === "choose_connection") text = text.replace(/:\s*choose another\s*$/i, "");
  // The server's words for a connection with no other end "...and it has no other": the desktop's "Add AWS access" button finishes the
  // sentence. The phone has no such button, so its line ends itself and says where to add one (as the Library's phone lines do).
  if (fix === "add_connection" && phone === true) text = text.replace(/,?\s*and it has no other\s*$/i, ", and it has no other connection. Add one on a computer in Settings, Projects, Access.");
  if (kind === "narrowing_lost" && text === "") text = APPS_LOST_TEXT;
  text = appsUp(text);
  const out = { kind, text: text === appsUp(appsStr(c.state_text)) ? "" : text, fix: null, note: "", repos: appsStrs(p.repos) };
  if (fix === "raise_ceiling") {
    const b = c.budget && typeof c.budget === "object" ? c.budget : null;
    // The amount is the server's (Budget.RaiseToUSD); with none to read there is no button rather than a guess.
    if (b && appsNum(b.raise_to_usd) > 0) out.fix = { id: "raise", label: "Raise this month's limit to " + appsMoney(b.raise_to_usd), usd: b.raise_to_usd, month: appsStr(b.month) };
  } else if (fix === "accept-not-narrowed") {
    // The press names what was on screen: the record the limit was lost under, and what the app gets without it. The digest is the problem's,
    // not the approval's.
    const body = { request_id: appsStr(p.request_id), needs_hash: appsStr(c.needs_hash), power_digest: appsStr(p.power_digest) };
    if (!readOnly && Object.values(body).every(Boolean)) out.fix = Object.assign({}, APPS_FIX[fix], { connection: appsStr(p.connection), body });
  } else if (fix === "allow_github") {
    // The rev is the problem's: it is of the project and of the permissions that this problem names.
    out.note = readOnly ? "" : appsGitHubLocked(profile, p.permissions);
    if (!readOnly && out.note === "" && appsStr(p.rev) !== "") out.fix = Object.assign({}, APPS_FIX[fix], { body: { rev: p.rev } });
  } else if (APPS_FIX[fix]) {
    out.fix = Object.assign({}, APPS_FIX[fix]);
    if (fix === "add_host") out.fix.host = appsStr(p.host);
    if (p.connection) out.fix.connection = appsStr(p.connection);
  }
  // A failed migration has no fix but the next release. Its line is said once: the server's words when they already say the next
  // version does it (the fallback pause words), else the plan's note under the cause the server names.
  if (kind === "migration_failed") {
    out.fix = null;
    out.note = APPS_NEXT_RELEASE_RE.test(text) || APPS_NEXT_RELEASE_RE.test(appsStr(c.state_text)) ? "" : APPS_MIGRATION_NOTE;
  }
  return out;
}

// appsCardModel: one card. o: {vmOff, vmOffText (the list's), phone (the words of a fix the phone does not have), now (ms, for the token's end),
// profile (the project's row of the list, null when it is not known)}.
//   -> {app, project, version, summary, state, chip, tone, stateText, lines: [{kind, text, button?}], own, see, time, signIn, problems, actions, reportRun, power, del}
// Lines about the approval carry their one button (null when there is none now): "approval" has See, which opens `see` (appsSeeList) in place;
// "ends", "ended" and "future" have Renew; "missed" has Run now, the very object that is also in actions, to be drawn once. signIn.here: the sign-in
// can open in this card, whatever the width (button is the desktop's only).
// o.unattended: {connection: unattOffer(...)}: what the missed line offers beside Run now, as its offer: {button, text} or null.
// own: every AWS connection of the approval is one where the app signs in as its own role, so it never waits for a person's sign-in.
// Where such a role does not work, that is a problem of the card (kind "own_role"), which has a second button: off, Turn off for that connection.
// o.readOnly (the list's read_only): the apps store cannot be changed, so no run button, no time change and no Turn off/on is offered.
// A card with any problem has no run button (Run trial, Run now, Approve): every problem the server puts on a card is one that makes the
// run end need_unmet, pause for a reconfirm, or be refused, so the problem's fix is the card's one way forward. reportRun is the run the
// card's "Latest report" opens ("" when no run kept a report). The approved card's line "Approved: ... Run now works" is not shown while
// a problem hides the run buttons (its words are the server's and stay as they are; the chip still says Approved).
function appsCardModel(card, o) {
  const c = card && typeof card === "object" ? card : {};
  const x = o || {};
  const readOnly = x.readOnly === true;
  const state = appsStr(c.state);
  const lines = [];
  const sch = c.schedule && typeof c.schedule === "object" ? c.schedule : null;
  // A card with a problem cannot run: a run of it ends need_unmet, pauses for a reconfirm, or is refused (see appsActions). It promises
  // no next run either; the problem's line and its one fix are the card's way forward.
  const hasProblem = appsHasProblem(c);
  const approval = appsApproval(c);
  const notice = appsApprovalNotice(c, x);
  // Only what it may read now: not after the end, not before an approval that starts later, and not while it waits for a confirm.
  const waits = appsStr(c.paused) === "need_reconfirm" || appsObjs(c.problems).some((p) => (APPS_FIX[appsStr(p.fix)] || {}).id === "confirm");
  const mayRead = approval && !waits && !appsOffOrGone(c) && state !== "ended" && !(notice && notice.kind === "future") ? appsMayRead(approval) : "";
  for (const text of appsSigningLines(c.signing, appsObjs(approval && approval.targets).length > 1)) lines.push({ kind: "signing", text });
  if (mayRead) lines.push({ kind: "approval", text: mayRead, button: { id: "see", label: "See", off: false, why: "" } });
  if (notice) lines.push(notice);
  // A run that was taken and could not start left no run to look at. A slot's one also has a row, which says that CuliBox was off.
  const lost = c.not_started && typeof c.not_started === "object" && !appsOffOrGone(c) && appsStr(c.not_started.text) !== "" ? c.not_started : null;
  if (lost) lines.push({ kind: "notstarted", text: (APPS_NOT_STARTED[appsStr(lost.trigger)] || "The run") + " could not start: " + lost.text });
  const actions = hasProblem || readOnly ? [] : appsActions(c);
  const last = c.last_run && typeof c.last_run === "object" ? c.last_run : null;
  const slot = c.missed && typeof c.missed === "object" ? appsStr(c.missed.slot) : "";
  const lastMissed = !!last && slot !== "" && last.slot === slot;
  // Only a run missed for an AWS connection's sign-in is told so. When the run itself names another reason (the agent account was signed
  // out), or no connection is named, its own "Last run" line says what happened.
  // Nor is one told on a connection where the app signs in as its own role by now: no sign-in can be missed there any more.
  const targets = approval ? appsObjs(approval.targets) : [];
  const signsItself = (t) => t.narrowed_by === "premade_role";
  const own = targets.length > 0 && targets.every(signsItself);
  const missedOn = c.missed ? appsStr(c.missed.connection) : "";
  const missed = missedOn !== "" && !appsOffOrGone(c) && !(lastMissed && appsOtherSignIn(last)) && !targets.some((t) => t.connection === missedOn && signsItself(t));
  if (missed) lines.push({ kind: "missed", text: APPS_MISSED_TEXT, button: actions.find((a) => a.id === "run") || null, offer: (x.unattended && x.unattended[missedOn]) || null });
  // The missed run is told once: its own "Last run" line goes, and a later run's stays. So does the row of the slot that could not start.
  const lostSlot = lost && lost.trigger === "schedule" ? appsStr(lost.slot) : "";
  const lastTold = (missed && lastMissed) || (lostSlot !== "" && !!last && last.class === "skipped_missed" && last.slot === lostSlot);
  // Said only when it is so on every connection, and only of an app that is approved and runs (its first trial is "running" too, and still waits
  // for the person). Not beside a line that says its scheduled runs do not happen.
  const slotsFail = x.vmOff === true || (!!lost && (lost.trigger === "schedule" || lost.trigger === "catch_up"));
  const runs = !!approval && approval.state === "approved" && (state === "approved" || state === "running");
  if (own && runs && appsObjs(c.unattended).length && !hasProblem && !readOnly && !slotsFail) lines.push({ kind: "own", text: APPS_OWN_ON });
  // A read-only store runs nothing: no next run is promised and no VM-off line says a schedule is skipped, and the approved card's
  // "it runs on its schedule, and Run now works" is left out (the chip still says Approved; the list's note says why nothing runs).
  if (state === "approved" && !hasProblem && !readOnly && sch && appsHostTime(sch.next)) {
    lines.push({ kind: "next", text: "Next run: " + appsHostTime(sch.next) + (appsStr(sch.zone) ? " (" + sch.zone + ")" : "") });
  }
  // F5: scheduled runs are skipped while the person has the VM off; only an approved instance runs on its schedule.
  if (state === "approved" && !readOnly && x.vmOff === true) lines.push({ kind: "vm", text: appsStr(x.vmOffText) || APPS_VM_OFF_TEXT });
  if (last && last.state !== "running" && !lastTold) lines.push({ kind: "last", text: appsRunLine(c.last_run) });
  // What waits for the person says more than how much was found, so it is said in its place. null: not known, never none.
  const needs = appsNum(c.needs_you);
  if (needs > 0) lines.push({ kind: "needs", text: needs + (needs === 1 ? " thing needs you" : " things need you") });
  else if (c.open_findings === null) lines.push({ kind: "findings", text: "The last report could not be read" });
  else if (typeof c.open_findings === "number" && c.open_findings > 0) lines.push({ kind: "findings", text: c.open_findings + (c.open_findings === 1 ? " open finding" : " open findings") });
  // A run that failed says nothing about what it did not find: its report may be the very thing that failed.
  else if (c.open_findings === 0 && appsStr(c.findings_run) !== "" && !(last && last.state === "failed" && last.id === c.findings_run)) lines.push({ kind: "findings", text: "No open findings" });
  if (c.budget && typeof c.budget === "object") lines.push({ kind: "budget", text: "Paid API this month: " + appsMoney(c.budget.spent_usd) + " of " + appsMoney(c.budget.ceiling_usd) });

  let signIn = null;
  const si = !own && c.sign_in && typeof c.sign_in === "object" ? c.sign_in : null;
  if (si && appsStr(si.text) !== "") {
    let until = "";
    const at = Date.parse(appsStr(si.until));
    if (appsHostTime(si.until) && !isNaN(at)) until = (typeof x.now === "number" && at <= x.now ? "Your sign-in ended " : "Your sign-in ends ") + appsHostTime(si.until);
    const profile = appsStr(si.source_profile);
    const here = si.fix === "sso_login" && profile !== "";
    signIn = { text: si.text, until, profile, button: x.phone !== true && here, here };
  }
  const problems = (Array.isArray(c.problems) ? c.problems : []).filter((p) => p && typeof p === "object").map((p) => appsProblem(p, c, x.phone, readOnly, x.profile || null)).concat(appsOwnProblems(c, readOnly));
  // R16: the run time and its one control, when the app's schedule has a single time of day (schedule.time_editable); the server moves the
  // schedule (Scheduler.Retime). Not for an instance that is off or whose project is gone.
  let time = null;
  if (!readOnly && sch && sch.time_editable === true && /^\d{2}:\d{2}$/.test(appsStr(sch.hhmm)) && state !== "off" && state !== "project_missing") {
    time = { text: "Runs at " + sch.hhmm + " host time" + (appsStr(sch.zone) ? " (" + sch.zone + ")" : ""), hhmm: sch.hhmm, editable: true };
  }
  let stateText = appsUp(appsStr(c.state_text));
  if (state === "approved" && (problems.length || readOnly)) stateText = "";
  // An ended approval is said in one sentence: the notice's, or the problem's when there is one.
  if (state === "ended" && (notice || problems.some((p) => p.text))) stateText = "";
  if (notice && notice.kind === "future") stateText = "";
  return {
    app: appsStr(c.app), project: appsStr(c.project), version: appsStr(c.version), summary: appsStr(c.summary),
    state, chip: APPS_CHIP[state] || appsUp(state), tone: APPS_TONE[state] || "", stateText,
    lines, own, see: mayRead ? appsSeeList(approval) : null, time, signIn, problems, actions, reportRun: appsStr(c.report_run),
    power: readOnly ? null : appsPower(c),
    // Delete the server would refuse (a run going: busy; the store read-only) is drawn off, with the reason.
    del: readOnly ? { off: true, why: APPS_READ_ONLY_TEXT } : appsRunning(c) ? { off: true, why: APPS_RUNNING_WHY } : { off: false, why: "" },
  };
}

// appsBlockModel: the block from the list reply (or {error} when it failed) and the catalog (GET /api/apps, null until read).
//   -> {show, unavailable, cards, notOn: [{app, summary}], vmOff, vmOffText, readOnly}
// The block shows when the project has an app, the catalog has one to turn on, or apps cannot be read; with none of the three
// (an empty catalog, as in a test or a build that ships none) a project page does not grow an empty Apps block.
function appsBlockModel(list, catalog) {
  const l = list && typeof list === "object" ? list : null;
  const cards = l && Array.isArray(l.apps) ? l.apps.filter((c) => c && typeof c === "object") : [];
  const unavailable = l && appsStr(l.error) !== "" ? appsUp(l.error) : "";
  const have = new Set(cards.map((c) => c.app));
  const notOn = (Array.isArray(catalog) ? catalog : []).filter((a) => a && typeof a === "object" && appsStr(a.app) !== "" && !have.has(a.app))
    .map((a) => ({ app: a.app, summary: appsStr(a.summary) }));
  return {
    show: unavailable !== "" || cards.length > 0 || notOn.length > 0, unavailable, cards, notOn,
    vmOff: !!(l && l.vm_off_by_hand === true), vmOffText: l ? appsStr(l.vm_off_text) : "", readOnly: !!(l && l.read_only === true),
  };
}

// appsTrialLines: what the trial run really did (GET …/runs/{run}), short: the outcome, the websites reached, the AWS credentials minted,
// the GitHub tokens for each owner (when it asked for any), the money charged, the agent's spend against its budget, and any step whose
// AWS access was not limited. F4's run detail has the rest.
function appsTrialLines(detail) {
  const d = detail && typeof detail === "object" ? detail : {};
  const m = d.measured && typeof d.measured === "object" ? d.measured : {};
  const out = [];
  if (d.run) out.push("Outcome: " + appsRunWords(d.run));
  const hosts = m.hosts_reached && typeof m.hosts_reached === "object" ? Object.keys(m.hosts_reached).sort() : [];
  out.push("Websites reached: " + (hosts.length ? hosts.map((h) => h + " (" + appsNum(m.hosts_reached[h]) + ")").join(", ") : "none"));
  const onGitHub = (x) => x.provider === "github";
  const mints = appsObjs(m.mints);
  const aws = mints.filter((x) => !onGitHub(x));
  if (!Array.isArray(m.mints)) out.push("AWS credentials minted: could not be read");
  else if (!aws.length) out.push("AWS credentials minted: none");
  else out.push("AWS credentials minted: " + aws.map((x) => appsStr(x.connection) + " (" + appsNum(x.count) + (x.full_access === true ? ", full access" : "") + ")").join(", "));
  if (mints.some(onGitHub)) {
    const owners = new Map();
    for (const x of mints) if (onGitHub(x) && x.outcome === "minted") owners.set(appsStr(x.owner), (owners.get(appsStr(x.owner)) || 0) + appsNum(x.count));
    out.push("GitHub tokens minted: " + (owners.size ? Array.from(owners, ([owner, n]) => owner + " (" + n + ")").join(", ") : "none"));
  }
  out.push("Paid API: " + appsMoney(m.charged_usd) + " charged");
  out.push("Agent: " + appsMoney(m.agent_cost_usd) + (appsNum(m.agent_budget_usd) > 0 ? " of its " + appsMoney(m.agent_budget_usd) + " budget" : ""));
  const loose = Array.isArray(m.not_narrowed) ? m.not_narrowed.filter((s) => typeof s === "string" && s !== "") : [];
  if (loose.length) out.push("AWS credentials not limited to the declared actions: " + loose.join(", "));
  return out;
}

// appsTrialFallback: the card's own short summary of its last trial, when the run detail could not be read.
function appsTrialFallback(card) {
  const t = card && card.last_trial && typeof card.last_trial === "object" ? card.last_trial : null;
  if (!t) return [];
  return ["Outcome: " + appsRunWords(t), "Agent: " + appsMoney(t.cost_usd)];
}

// appsTrialAsk: the Run trial confirm (askConfirm's options). The founder's SSO line is a note when the card names an SSO connection.
function appsTrialAsk(card) {
  const c = card && typeof card === "object" ? card : {};
  const sso = Array.isArray(c.sso_connections) && c.sso_connections.length > 0;
  return {
    title: "Run a trial of " + appsStr(c.app) + "?",
    body: "It runs once now, with every limit in place, and counts as one of today's runs. Nothing runs on its schedule until you approve what it did.",
    notes: sso ? [APPS_SSO_NOTE] : [],
    confirmLabel: "Run trial",
  };
}

// appsAddHostLocked: the words for an "Add to Websites" the editor refused because the project cannot be edited ("" when it can, or
// when there is no record). A project from config.json: the Access tab's line for it (accessmodel.js) with the editor's way out, Duplicate
// (PFV_CONFIG_NOTE says the same on its page). Any other read-only project (a built-in template): the editor's own lock sentence
// (PF_LOCK_TEXT).
function appsAddHostLocked(profile, host) {
  if (!profile || typeof profile !== "object" || profile.editable !== false) return "";
  if (profile.source === "config") return appsStr(profile.name) + " is set in config.json: add " + appsStr(host) + " to its egress_allow there, or Duplicate it to change it.";
  return APPS_BUILTIN_TEXT;
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    appsAddHostLocked, appsCardModel, appsBlockModel, appsRunWords, appsTrialLines, appsTrialFallback, appsTrialAsk, appsOffAsk, appsMoney, appsHostTime,
    appsGitHubWords, appsGitHubList, appsGitHubAlso, appsGitHubSigning, appsGitHubLocked, appsHostDay, appsSeeList, appsSignsLine, appsSigningLines, appsOwnTroubles, appsTermField, appsIsTerm, appsApprovalNotice, appsRenewNew, appsRenewAgain, appsRenewTerm, appsRenewView, appsRenewBody, appsApproveSentence, appsApproveBody, appsApproveSee,
    appsWaitNew, appsWaitView, appsWaitDone, appsWaitCancel, appsWaitMissed, appsWidenAsk,
    APPS_SSO_NOTE, APPS_VM_OFF_TEXT, APPS_MIGRATION_NOTE, APPS_READ_ONLY_TEXT,
  };
}
