"use strict";

// The upgrade notice, on every page: a row of the sidebar's list (sidenotices.js) on the desktop, a banner in
// #upgrade-banner-slot on the phone. GET /api/upgrade (at
// load and every 30 min, never while the tab is hidden) says whether a newer release exists and whether this install can
// install it itself. The banner then offers Upgrade… (after a confirm, POST /api/upgrade with the tag the user saw), What's new
// and Dismiss (remembered per offered tag: a newer release brings it back); an install that cannot upgrade itself shows the
// server's reason and the setup line, with Copy. While the job runs the banner follows it (GET /api/upgrade every second, only
// while a job runs). The server installs, then execs the new binary in place: from the job's "restarting" state the banner polls
// /api/meta every 2 s and clears when the version is the target (the "updated" banner takes over). The old server answers for a while
// first (it lets open connections finish), so "not back" counts from its last answer: 90 s after it stops answering, the banner says
// CuliBox has not come back and shows the rollback line. An old server that still answers 5 min after "restarting" was first seen is
// not restarting: the wait ends and the job decides what shows. Contact lost (three requests with no answer, or a proxy's 502/503/504) during a
// running job, before any "restarting" was seen, is only "waiting for CuliBox to answer": nothing says the install happened, so after
// 90 s it says CuliBox has not come back, with no previous version and no rollback line. A job-less answer ends the wait: the target
// version is the upgrade that finished (the doctor watch starts), any other is the old CuliBox again (the report decides). After the restart the new server runs `culibox doctor` once; its failures
// come back in the same GET and show as a banner with Close. A failed job shows its reason, its log path and Close.
// A route that is absent (404, a non-release build) shows nothing. Every string from the server reaches the page as text.
//
// On the phone it is the same banner in the same slot as one row (the title a disclosure button, Dismiss or Close beside it);
// the rest sits in .banner-more. A banner with nothing more to show (running, waiting, restarting, not back without the rollback line)
// has a plain title and no disclosure. A failed upgrade's row says only that it failed; its reason goes in .banner-more. No poll of
// its own: crossing the phone edge repaints from the last answer. A signed-out page (401 or 403 on the job poll) stops the job poll;
// the next report fetch that shows the job running starts it again.

const UPGRADE_BANNER_POLL_MS = 30 * 60 * 1000;
const UPGRADE_BANNER_JOB_MS = 1000;
const UPGRADE_BANNER_BACK_MS = 90 * 1000; // "not back": this long after the old server's last answer (or the wait's start)
const UPGRADE_BANNER_OLD_CAP_MS = 5 * 60 * 1000; // an old server still answering this long after "restarting" was first seen is not restarting
const UPGRADE_BANNER_DISMISS_KEY = "agent-box:upgradeBannerDismissed";
const UPGRADE_BANNER_CLOSED_JOB_KEY = "agent-box:upgradeBannerClosedJob";
const UPGRADE_BANNER_DOCTOR_CLOSED_KEY = "agent-box:upgradeDoctorClosed";
const UPGRADE_BANNER_META_MS = 2000; // the restart wait asks /api/meta this often
const UPGRADE_BANNER_DEADLINE_MS = 10000; // one job poll that has not answered by then is aborted and counts as a failure
const UPGRADE_BANNER_META_DEADLINE_MS = 5000;
const UPGRADE_BANNER_LOST_AFTER = 3; // failed job polls in a row before the server is taken to be restarting
const UPGRADE_BANNER_DOCTOR_MS = 10000; // after the restart: look for the doctor's failures this often...
const UPGRADE_BANNER_DOCTOR_TRIES = 15; // ...this many times (the server's doctor run is bounded by 2 min)
const UPGRADE_BANNER_STEPS = { checking: "Checking", downloading: "Downloading", verifying: "Verifying", installing: "Installing" };
const UPGRADE_BANNER_CONFIRM_BODY = "CuliBox downloads it, checks that GitHub built it from culiops/culibox, replaces itself and restarts. This page reconnects by itself.";
const UPGRADE_BANNER_BOXED_TAIL = " keep running, but end and reopen them when it suits you: a box made by the older CuliBox does not get the new guard checks until it is recreated.";
const UPGRADE_BANNER_BOXED_TAIL_ONE = " keeps running, but end and reopen it when it suits you: a box made by the older CuliBox does not get the new guard checks until it is recreated.";

// What the banner knows, in one place: the last answer (report, job, boxed, doctor), what the user closed, and the restart wait.
const upgradeBannerS = {
  report: null, job: null, boxed: 0, doctor: [],
  closedJob: null, // "<id>:<started_ms>" of the failed job whose Close was pressed
  doctorClosed: null, // report.current when the doctor banner's Close was pressed
  restarting: false, // the wait for the server: the meta poll and the 90 s timer run (a restarting job was seen, or contact was lost)
  lost: false, // the wait began by lost contact during a running job: nothing says the install happened, so no install claim
  jobSeenAt: null, // Date.now() when the job answer held in `job` arrived: its elapsed_ms is as of then
  notback: false, // the 90 s expired
  restartSince: null, // Date.now() when the restart wait began, or of the old server's last answer since: "not back" counts from it
  restartFirst: null, // Date.now() when "restarting" was first seen in this wait: the 5 min cap counts from it (no cap while `lost`)
  capped: null, // upgradeBannerJobKey of the job whose wait the cap ended: its later answers do not begin another
  target: "", exe: "", prev: "", // kept from the last job seen: the server is gone during the restart
  postError: "", // the server's words for a refused Upgrade
  holdBack: false, // the tab just became visible: no "not back" until one /api/meta try has answered
};
let upgradeBannerDismissed = null; // the tag the user dismissed, or null
let upgradeBannerTimer = null;
let upgradeBannerJobTimer = null;
let upgradeBannerJobBusy = false;
let upgradeBannerJobFails = 0;
let upgradeBannerMetaTimer = null;
let upgradeBannerMetaBusy = false;
let upgradeBannerBackTimer = null;
let upgradeBannerDoctorTimer = null;
let upgradeBannerDoctorTries = 0;
let upgradeBannerKeyNow = null;
let upgradeBannerOpen = false; // the phone's one-row build is open: kept across repaints, closed when the kind changes
let upgradeBannerOpenKind = null;
let upgradeBannerLive = null; // the running banner's title node, updated in place each second
let upgradeBannerAsking = false;

// upgradeBannerElapsed(ms): "<s> s" under a minute, else "<m> min" (whole minutes). The same words as imageBannerElapsed, which
// loads after this script and so is not here to call.
function upgradeBannerElapsed(ms) {
  const n = typeof ms === "number" && ms > 0 ? ms : 0;
  return n < 60000 ? Math.floor(n / 1000) + " s" : Math.floor(n / 60000) + " min";
}

function upgradeBannerStr(v) { return typeof v === "string" ? v : ""; }

// upgradeBannerJobKey(job): what Close remembers for a failed job. Ids restart at 1 when the server restarts, so the start time
// goes with it.
function upgradeBannerJobKey(job) {
  return job && typeof job === "object" ? String(job.id) + ":" + String(job.started_ms) : "";
}

// upgradeBannerShellArg(p): a path as one shell word. An ordinary path stays as it is; one with a space or a quote is quoted.
function upgradeBannerShellArg(p) {
  return /^[A-Za-z0-9_.\/@%+=:,~-]+$/.test(p) ? p : "'" + p.replace(/'/g, "'\\''") + "'";
}

// upgradeBannerModel(state, dismissedTag, nowMs): {kind, ...}. kind is one of none, offer, cannot, running, failed, restarting,
// notback, doctor. Precedence, the only place it is decided:
//   restarting / waiting (lost contact during a job) / notback > running > failed (not closed) > doctor (lines, not closed) > offer / cannot (newer, not dismissed) > none.
// nowMs matters only to the restart wait: 90 s after state.restartSince it is notback even if no timer fired (a sleeping tab).
function upgradeBannerModel(state, dismissedTag, nowMs) {
  const s = state && typeof state === "object" ? state : {};
  const job = s.job && typeof s.job === "object" ? s.job : null;
  const report = s.report && typeof s.report === "object" ? s.report : null;
  const target = upgradeBannerStr(job && job.target) || upgradeBannerStr(s.target);
  if (s.restarting === true || (job && job.state === "restarting")) {
    // Contact was lost during a running job and no restarting job was ever seen: the neutral view, with no install claim and no
    // rollback line. Only a job actually seen in "restarting" may show prev and the mv command.
    const lost = s.restarting === true && s.lost === true && !(job && job.state === "restarting");
    const since = typeof s.restartSince === "number" ? s.restartSince : null;
    const late = s.holdBack !== true && (s.notback === true || (since !== null && typeof nowMs === "number" && nowMs - since >= UPGRADE_BANNER_BACK_MS));
    if (!late && lost) {
      const seen = typeof s.jobSeenAt === "number" && typeof nowMs === "number" ? Math.max(0, nowMs - s.jobSeenAt) : 0;
      return { kind: "waiting", target, title: "Upgrading to " + target + ": waiting for CuliBox to answer (" + upgradeBannerElapsed((job && job.elapsed_ms > 0 ? job.elapsed_ms : 0) + seen) + ")" };
    }
    if (!late) return { kind: "restarting", title: "Restarting CuliBox " + target + "…", target };
    const exe = lost ? "" : upgradeBannerStr(job && job.exe) || upgradeBannerStr(s.exe);
    const prev = lost ? "" : upgradeBannerStr(job && job.prev) || upgradeBannerStr(s.prev);
    return {
      kind: "notback", mayRollback: !lost,
      title: "CuliBox has not come back. Check the terminal it runs in, or the service log." + (prev ? " The previous version is at " + prev + "." : ""),
      prev, exe, command: prev && exe ? "mv -f " + upgradeBannerShellArg(prev) + " " + upgradeBannerShellArg(exe) : "",
    };
  }
  if (job && job.state === "running") {
    const step = UPGRADE_BANNER_STEPS[job.step];
    return {
      kind: "running", target, step: step || "",
      title: "Upgrading to " + target + (step ? ": " + step : "") + " (" + upgradeBannerElapsed(job.elapsed_ms) + ")",
    };
  }
  if (job && job.state === "failed" && upgradeBannerJobKey(job) !== s.closedJob) {
    // The server's error has no final period of its own: one goes before "Nothing was changed." so it does not run on.
    const changed = job.nothing_changed === true ? " Nothing was changed." : "";
    let error = upgradeBannerStr(job.error);
    if (error && changed && !/[.!?]$/.test(error)) error += ".";
    return {
      kind: "failed", target, jobKey: upgradeBannerJobKey(job),
      title: "The upgrade to " + target + " failed" + (error ? ": " + error : ".") + changed,
      // The phone's row: the title's prefix, the colon a period; the reason goes in .banner-more.
      short: "The upgrade to " + target + " failed.",
      detail: (error + changed).trim(),
      logPath: upgradeBannerStr(job.log_path),
    };
  }
  const current = report ? upgradeBannerStr(report.current) : "";
  const lines = (Array.isArray(s.doctor) ? s.doctor : []).filter((l) => l && typeof l === "object").map((l) => ({ check: upgradeBannerStr(l.check), detail: upgradeBannerStr(l.detail) }));
  if (lines.length && s.doctorClosed !== current) {
    return { kind: "doctor", title: "After the upgrade, culibox doctor found problems:", lines, current };
  }
  const latest = report ? upgradeBannerStr(report.latest) : "";
  if (!report || report.newer !== true || !latest) return { kind: "none" };
  if (dismissedTag !== null && dismissedTag !== undefined && dismissedTag === latest) return { kind: "none" };
  const title = "CuliBox " + latest + " is out (you have " + current + ").";
  const error = upgradeBannerStr(s.postError);
  if (report.can_upgrade === true) {
    return { kind: "offer", title, latest, current, notesUrl: upgradeBannerStr(report.notes_url), error };
  }
  return { kind: "cannot", title, latest, current, reason: upgradeBannerStr(report.reason), setupLine: upgradeBannerStr(report.setup_line), error };
}

// upgradeBannerConfirmParts(report, boxed): {title, body} of the confirm; upgradeBannerConfirm is both as one string.
function upgradeBannerConfirmParts(report, boxed) {
  const latest = report && typeof report === "object" ? upgradeBannerStr(report.latest) : "";
  const n = Math.floor(Number(boxed));
  let body = UPGRADE_BANNER_CONFIRM_BODY;
  if (n === 1) body += " 1 session runs in a box. It" + UPGRADE_BANNER_BOXED_TAIL_ONE;
  else if (n > 1) body += " " + n + " sessions run in a box. They" + UPGRADE_BANNER_BOXED_TAIL;
  return { title: "Upgrade CuliBox to " + latest + "?", body };
}

function upgradeBannerConfirm(report, boxed) {
  const c = upgradeBannerConfirmParts(report, boxed);
  return c.title + " " + c.body;
}

function upgradeBannerButton(label, onclick) {
  const b = document.createElement("button");
  b.type = "button";
  b.className = "btn btn-sm";
  b.textContent = label;
  b.onclick = onclick;
  return b;
}

function upgradeBannerCopyText(text, what) {
  copyText(text, (ok) => showToast(ok ? what + " copied" : "Could not copy. Select the text and copy it.", { error: !ok }));
}

function upgradeBannerCopyButton(text, what) {
  return upgradeBannerButton("Copy", () => upgradeBannerCopyText(text, what));
}

function upgradeBannerCode(text) {
  const c = document.createElement("code");
  c.className = "cfg-cmd";
  c.textContent = text;
  return c;
}

function upgradeBannerPara(text, cls) {
  const p = document.createElement("p");
  p.className = cls || "t-sm";
  p.textContent = text;
  return p;
}

// upgradeBannerNotesLink(url): What's new, a link that opens the release page in a new tab. Only an https URL becomes a link.
function upgradeBannerNotesLink(url) {
  if (!/^https:\/\//i.test(url)) return null;
  const a = document.createElement("a");
  a.className = "btn btn-sm";
  a.setAttribute("href", url);
  a.setAttribute("target", "_blank");
  a.setAttribute("rel", "noopener noreferrer");
  a.textContent = "What's new";
  return a;
}

// upgradeBannerParts(model, phone): {body: [paragraphs], rest: [buttons], main: [buttons]}. `main` sits beside the title on the
// phone's row (Dismiss, Close); `rest` goes in .banner-more there. The desktop shows rest then main in one line. A failed upgrade's
// reason is in the desktop's title, and a paragraph of its own on the phone (whose row shows only the short title).
function upgradeBannerParts(model, phone) {
  const body = [];
  const rest = [];
  const main = [];
  if (model.kind === "offer" || model.kind === "cannot") {
    if (model.kind === "offer") {
      rest.push(upgradeBannerButton("Upgrade…", upgradeBannerUpgrade));
      const link = upgradeBannerNotesLink(model.notesUrl);
      if (link) rest.push(link);
    } else {
      if (model.reason) body.push(upgradeBannerPara(model.reason));
      if (model.setupLine) {
        const p = document.createElement("p");
        p.className = "t-sm";
        p.appendChild(upgradeBannerCode(model.setupLine));
        body.push(p);
        rest.push(upgradeBannerCopyButton(model.setupLine, "Setup line"));
      }
    }
    if (model.error) body.push(upgradeBannerPara(model.error, "img-err t-sm"));
    main.push(upgradeBannerButton("Dismiss", upgradeBannerDismiss));
  } else if (model.kind === "failed") {
    if (phone && model.detail) body.push(upgradeBannerPara(model.detail));
    if (model.logPath) body.push(upgradeBannerPara("Log: " + model.logPath));
    main.push(upgradeBannerButton("Close", upgradeBannerClose));
  } else if (model.kind === "notback") {
    if (model.command) {
      const p = document.createElement("p");
      p.className = "t-sm";
      p.appendChild(upgradeBannerCode(model.command));
      body.push(p);
      rest.push(upgradeBannerCopyButton(model.command, "Command"));
    }
  } else if (model.kind === "doctor") {
    for (const l of model.lines) body.push(upgradeBannerPara(l.check + ": " + l.detail));
    main.push(upgradeBannerButton("Close", upgradeBannerClose));
  }
  return { body, rest, main };
}

// upgradeBannerNotice(model): the desktop row of an upgradeBannerModel result. An offer's row says the version; the
// installed one is the tooltip. A running or failed upgrade is never folded.
function upgradeBannerNotice(model) {
  const key = [model.kind, model.title, model.logPath, model.command, model.error, model.notesUrl, model.reason, model.setupLine, JSON.stringify(model.lines || null)].join("|");
  const paras = (list) => () => list.filter(Boolean).map((t) => upgradeBannerPara(t[0], t[1]));
  const code = (text) => {
    const p = document.createElement("p");
    p.appendChild(upgradeBannerCode(text));
    return p;
  };
  const close = { label: "Close", run: upgradeBannerClose };
  if (model.kind === "offer" || model.kind === "cannot") {
    const menu = [{ label: "Dismiss", run: upgradeBannerDismiss }];
    const row = {
      key, tone: "plain", icon: "download", live: "status", text: "Update to " + model.latest,
      tip: "CuliBox " + model.latest + " is out (you have " + model.current + ").", menu,
    };
    const error = model.error ? [model.error, "img-err"] : null;
    if (model.kind === "offer") {
      if (/^https:\/\//i.test(model.notesUrl)) menu.unshift({ label: "What's new", href: model.notesUrl });
      return Object.assign(row, { second: error ? paras([error]) : "", action: { label: "Upgrade…", run: upgradeBannerUpgrade } });
    }
    return Object.assign(row, {
      second: () => {
        const out = [];
        if (model.reason) out.push(upgradeBannerPara(model.reason));
        if (model.setupLine) out.push(code(model.setupLine));
        if (model.error) out.push(upgradeBannerPara(model.error, "img-err"));
        return out;
      },
      action: model.setupLine ? { label: "Copy", aria: "Copy the setup line", run: () => upgradeBannerCopyText(model.setupLine, "Setup line") } : null,
    });
  }
  if (model.kind === "running" || model.kind === "waiting" || model.kind === "restarting") {
    return { key: model.kind, tone: "plain", icon: "refresh-cw", live: model.kind === "restarting" ? "status" : "off", running: true, wrap: true, text: model.title };
  }
  if (model.kind === "notback") {
    return {
      key, tone: "red", icon: "circle-alert", live: "alert", failed: true, wrap: true, text: model.title,
      second: model.command ? () => [code(model.command)] : "",
      action: model.command ? { label: "Copy", aria: "Copy the rollback command", run: () => upgradeBannerCopyText(model.command, "Command") } : null,
    };
  }
  if (model.kind === "failed") {
    return {
      key, tone: "red", icon: "circle-alert", live: "alert", failed: true, wrap: true, text: model.title,
      second: model.logPath ? "Log: " + model.logPath : "", action: close,
    };
  }
  return {
    key, tone: "amber", icon: "circle-alert", live: "status", wrap: true, text: model.title,
    second: paras(model.lines.map((l) => [l.check + ": " + l.detail])), action: close,
  };
}

function upgradeBannerRoot(model) {
  const root = document.createElement("div");
  const crit = model.kind === "failed" || model.kind === "notback";
  root.className = "banner is-needs" + (crit ? " hl-crit" : "");
  root.setAttribute("role", crit ? "alert" : "status");
  if (model.kind === "running" || model.kind === "waiting") root.setAttribute("aria-live", "off"); // the seconds tick in place; say it once, at the end
  return root;
}

// upgradeBannerTitleParts(model, phone): the icon and the title text (the phone's short title when there is one), in a span the
// running banner updates in place.
function upgradeBannerTitleParts(model, phone) {
  const icon = model.kind === "running" || model.kind === "waiting" || model.kind === "restarting" ? "refresh-cw"
    : model.kind === "offer" || model.kind === "cannot" ? "download" : "circle-alert";
  const text = document.createElement("span");
  text.textContent = phone && model.short ? model.short : model.title;
  if (model.kind === "running" || model.kind === "waiting") upgradeBannerLive = { title: text };
  return [uiIcon(icon, { size: 14 }), text];
}

// paintUpgradeBanner(slot, model, phone): the phone's banner for an upgradeBannerModel result; an empty hidden slot for
// none and on the desktop, which has the row.
function paintUpgradeBanner(slot, model, phone) {
  if (!slot) return;
  upgradeBannerLive = null;
  if (!model || model.kind === "none") { upgradeBannerOpen = false; upgradeBannerOpenKind = null; }
  if (!model || model.kind === "none" || !phone) { slot.replaceChildren(); slot.hidden = true; return; }
  const parts = upgradeBannerParts(model, phone);
  const root = upgradeBannerRoot(model);
  if (!parts.body.length && !parts.rest.length) {
    // Nothing to expand: a plain title in the row (no disclosure button, no ▾ over an empty .banner-more), Close beside it if any.
    upgradeBannerOpen = false;
    upgradeBannerOpenKind = model.kind;
    const row = document.createElement("div");
    row.className = "banner-row";
    const title = document.createElement("div");
    title.className = "banner-title";
    title.append(...upgradeBannerTitleParts(model, phone));
    row.appendChild(title);
    for (const b of parts.main) row.appendChild(b);
    root.appendChild(row);
  } else {
    if (upgradeBannerOpenKind !== model.kind) upgradeBannerOpen = false;
    upgradeBannerOpenKind = model.kind;
    const row = document.createElement("div");
    row.className = "banner-row";
    const tog = document.createElement("button");
    tog.type = "button";
    tog.className = "banner-title banner-tog";
    tog.setAttribute("aria-controls", "upgrade-banner-more");
    tog.append(...upgradeBannerTitleParts(model, phone));
    const sync = () => {
      root.classList.toggle("open", upgradeBannerOpen);
      tog.setAttribute("aria-expanded", upgradeBannerOpen ? "true" : "false");
    };
    tog.onclick = () => { upgradeBannerOpen = !upgradeBannerOpen; sync(); };
    sync();
    row.appendChild(tog);
    for (const b of parts.main) row.appendChild(b);
    const more = document.createElement("div");
    more.className = "banner-more";
    more.setAttribute("id", "upgrade-banner-more");
    for (const p of parts.body) more.appendChild(p);
    if (parts.rest.length) {
      const acts = document.createElement("div");
      acts.className = "banner-acts";
      for (const b of parts.rest) acts.appendChild(b);
      more.appendChild(acts);
    }
    root.append(row, more);
  }
  slot.replaceChildren(root);
  slot.hidden = false;
}

// upgradeBannerSync: repaint from the last answers. The banner is rebuilt only when what it says changes, so a screen reader hears
// it once; a running banner changes its seconds in place.
function upgradeBannerSync() {
  const slot = document.getElementById("upgrade-banner-slot");
  const phone = typeof mobileActive === "function" && mobileActive(window.innerWidth);
  const model = upgradeBannerModel(upgradeBannerS, upgradeBannerDismissed, Date.now());
  if (typeof noticeSet === "function") noticeSet("upgrade", model.kind !== "none" && !phone ? upgradeBannerNotice(model) : null);
  const side = phone ? "p|" : "d|";
  let key = null;
  if (model.kind !== "none") {
    const body = model.kind === "running" || model.kind === "waiting" ? "" : JSON.stringify([model.title, model.logPath, model.command, model.error, model.notesUrl, model.reason, model.setupLine, model.lines]);
    key = side + model.kind + "|" + body;
  }
  if (key === upgradeBannerKeyNow) {
    if ((model.kind === "running" || model.kind === "waiting") && upgradeBannerLive && upgradeBannerLive.title) upgradeBannerLive.title.textContent = model.title;
    return;
  }
  upgradeBannerKeyNow = key;
  paintUpgradeBanner(slot, model, phone);
}

function upgradeBannerStore(key, value) {
  try { localStorage.setItem(key, value); } catch (_) { /* remembered for this page load only */ }
}

function upgradeBannerLoad(key) {
  try { return localStorage.getItem(key); } catch (_) { return null; }
}

// Dismiss on an offer or a cannot: remembered for that tag.
function upgradeBannerDismiss() {
  const r = upgradeBannerS.report;
  if (!r || !upgradeBannerStr(r.latest)) return;
  upgradeBannerDismissed = r.latest;
  upgradeBannerS.postError = "";
  upgradeBannerStore(UPGRADE_BANNER_DISMISS_KEY, r.latest);
  upgradeBannerSync();
}

// Close on a failed job (remembered per job) or on the doctor banner (remembered per version).
function upgradeBannerClose() {
  const m = upgradeBannerModel(upgradeBannerS, upgradeBannerDismissed, Date.now());
  if (m.kind === "failed") {
    upgradeBannerS.closedJob = m.jobKey;
    upgradeBannerStore(UPGRADE_BANNER_CLOSED_JOB_KEY, m.jobKey);
  } else if (m.kind === "doctor") {
    upgradeBannerS.doctorClosed = m.current;
    if (m.current) upgradeBannerStore(UPGRADE_BANNER_DOCTOR_CLOSED_KEY, m.current); // no version known: closed for this page load only
  }
  upgradeBannerSync();
}

// ---- the answers ----

// upgradeBannerStale(j): a poll reply that must not change the banner: a job older than the one shown, or one that still says
// "running" about a job already seen ended. Start times, not ids, tell jobs apart: ids restart at 1 with the server.
function upgradeBannerStale(j) {
  const cur = upgradeBannerS.job;
  if (!cur || !j || typeof j !== "object") return false;
  if (typeof cur.started_ms === "number" && typeof j.started_ms === "number") {
    if (j.started_ms < cur.started_ms) return true;
    if (j.started_ms === cur.started_ms && j.id === cur.id && cur.state !== "running" && j.state === "running") return true;
  }
  return false;
}

// upgradeBannerApplyJob(job): take a job answer: keep what the restart wait needs, run or stop the polls it calls for.
function upgradeBannerApplyJob(job) {
  const s = upgradeBannerS;
  if (!job || typeof job !== "object") {
    // No job: the server is a new process (the old one holds its job until it exits). During the wait, who answered decides:
    // the target version is the upgrade that finished (clear, and watch for the doctor); any other version is the old CuliBox again
    // (a crash before the install, a manual rollback): the wait is over and the report says what is next.
    if (s.restarting) {
      const current = s.report && typeof s.report === "object" ? upgradeBannerStr(s.report.current) : "";
      if (s.target && current === s.target) { upgradeBannerBack(); return; }
      upgradeBannerRestartStop();
    }
    s.job = null;
    s.target = s.exe = s.prev = "";
    upgradeBannerJobStop();
    return;
  }
  // What the restart wait keeps (target, exe, prev) belongs to one job: a job with another start time starts from nothing, so a
  // later drop can never offer the rollback line of an earlier upgrade.
  if (!s.job || s.job.started_ms !== job.started_ms) s.target = s.exe = s.prev = "";
  s.job = job;
  s.jobSeenAt = Date.now();
  if (upgradeBannerStr(job.target)) s.target = job.target;
  if (upgradeBannerStr(job.exe)) s.exe = job.exe;
  if (upgradeBannerStr(job.prev)) s.prev = job.prev;
  if (job.state === "running") {
    if (s.restarting) upgradeBannerRestartStop(); // it answers, and the job is still running: nothing was lost after all
    upgradeBannerJobStart();
  } else {
    upgradeBannerJobStop();
    if (job.state === "restarting") {
      const wasLost = s.lost;
      s.lost = false;
      // The old server answering with its job during the wait: it is still draining, so "not back" counts from now. A wait begun
      // by lost contact sees "restarting" for the first time here, so the 5 min cap counts from now too. Once the cap ended this
      // job's wait, its answers do not begin another.
      if (s.restarting) {
        if (wasLost) s.restartFirst = Date.now();
        upgradeBannerOldAnswer();
      } else if (upgradeBannerJobKey(job) !== s.capped) upgradeBannerRestartStart();
    } else if (s.restarting) upgradeBannerRestartStop(); // the restart failed: the job says so
  }
}

function upgradeBannerApplyAnswer(a) {
  if (!a || typeof a !== "object") return;
  const s = upgradeBannerS;
  if (a.report && typeof a.report === "object") s.report = a.report;
  s.boxed = Math.max(0, Math.floor(Number(a.boxed_sessions)) || 0);
  s.doctor = Array.isArray(a.doctor_failures) ? a.doctor_failures : [];
  if (!upgradeBannerStale(a.job)) upgradeBannerApplyJob(a.job);
  upgradeBannerSync();
}

// upgradeBannerFetch: ask once; true when the server answered. A failure keeps what the banner said (a 404, no such route, was never a banner).
function upgradeBannerFetch() {
  return api("/api/upgrade").then((a) => { upgradeBannerApplyAnswer(a); return true; }, () => false);
}

// upgradeBannerRefresh: the periodic ask (the poll, the tab becoming visible). An answer also ends a refused Upgrade's error line.
function upgradeBannerRefresh() {
  return upgradeBannerFetch().then((ok) => {
    if (ok && upgradeBannerS.postError) { upgradeBannerS.postError = ""; upgradeBannerSync(); }
  });
}

function upgradeBannerTick() {
  if (document.hidden) return;
  upgradeBannerRefresh();
}

// The tab became visible: one report ask now (a hidden tab must not contradict the "updated" banner for 30 min), and during the
// restart wait one /api/meta try before any "not back" shows (the 90 s may have run out while the timers were throttled).
function upgradeBannerVisible() {
  if (document.hidden) return;
  upgradeBannerRefresh();
  if (!upgradeBannerS.restarting) return;
  upgradeBannerS.holdBack = true;
  upgradeBannerSync();
  upgradeBannerMetaTick().then(() => { upgradeBannerS.holdBack = false; upgradeBannerSync(); });
}

// ---- the job poll ----

function upgradeBannerJobStop() {
  if (upgradeBannerJobTimer !== null) { clearInterval(upgradeBannerJobTimer); upgradeBannerJobTimer = null; }
  upgradeBannerJobFails = 0;
}

// upgradeBannerLostContact(e): a request that got no answer from CuliBox: no HTTP status at all (network error, timeout), or a
// 502, 503 or 504 (a reverse proxy in front of a backend that is down or exec-ing). Any other status, a 401 or 403 included, was
// CuliBox itself answering.
function upgradeBannerLostContact(e) {
  const st = e && typeof e.status === "number" ? e.status : 0;
  return st <= 0 || st === 502 || st === 503 || st === 504;
}

// One request at a time, each with a deadline. Three lost contacts in a row while a job runs (any step) begin the wait: the server
// may be restarting into the new binary, or may be down for any other reason, and nothing says which, so the banner says only
// that it is waiting for CuliBox to answer. /api/meta every 2 s and the 90 s timer give the verdict; this poll goes on too, and
// the first answer from CuliBox decides what is shown.
function upgradeBannerJobTick() {
  if (upgradeBannerJobBusy) return Promise.resolve();
  upgradeBannerJobBusy = true;
  return api("/api/upgrade", { timeoutMs: UPGRADE_BANNER_DEADLINE_MS }).then((a) => {
    upgradeBannerJobBusy = false;
    upgradeBannerJobFails = 0;
    upgradeBannerApplyAnswer(a);
  }, (e) => {
    upgradeBannerJobBusy = false;
    if (!upgradeBannerLostContact(e)) {
      upgradeBannerJobFails = 0;
      // Signed out: asking every second only gets 401s. The report fetch (every 30 min, and when the tab is shown again) starts
      // the poll again when it sees the job running.
      if (e && (e.status === 401 || e.status === 403)) upgradeBannerJobStop();
      return;
    }
    const s = upgradeBannerS;
    if (s.restarting) { upgradeBannerSync(); return; } // already waiting: the seconds tick in place
    const j = s.job;
    if (++upgradeBannerJobFails >= UPGRADE_BANNER_LOST_AFTER && j && j.state === "running" && s.target) {
      upgradeBannerRestartStart();
      s.lost = true;
      upgradeBannerSync();
    }
  });
}

function upgradeBannerJobStart() {
  if (upgradeBannerJobTimer !== null) return;
  upgradeBannerJobTimer = setInterval(upgradeBannerJobTick, UPGRADE_BANNER_JOB_MS);
}

// ---- the restart wait ----

// upgradeBannerBackArm: (re)start the 90 s "not back" timer from now.
function upgradeBannerBackArm() {
  const s = upgradeBannerS;
  if (upgradeBannerBackTimer !== null) clearTimeout(upgradeBannerBackTimer);
  s.restartSince = Date.now();
  upgradeBannerBackTimer = setTimeout(() => { upgradeBannerBackTimer = null; s.notback = true; upgradeBannerSync(); }, UPGRADE_BANNER_BACK_MS);
}

function upgradeBannerRestartStart() {
  const s = upgradeBannerS;
  if (s.restarting) return;
  s.restarting = true;
  s.notback = false;
  upgradeBannerBackArm();
  s.restartFirst = s.restartSince;
  upgradeBannerMetaTimer = setInterval(upgradeBannerMetaTick, UPGRADE_BANNER_META_MS);
}

// upgradeBannerOldAnswer: during the wait the old server answered (/api/meta with a version that is not the target, or its job still
// restarting). It is draining open connections before it stops (up to 60 s on Linux), then the new version starts and backs up the
// data root: "not back" counts 90 s from this, its last answer. One that still answers more than 5 min after "restarting" was first
// seen is not restarting at all: the wait ends, and the job (its next answer) and the report decide what shows. A wait begun by lost
// contact has seen no "restarting" yet, so it has no cap until a restarting job answers (upgradeBannerApplyJob starts the count).
function upgradeBannerOldAnswer() {
  const s = upgradeBannerS;
  if (!s.restarting) return;
  if (!s.lost && typeof s.restartFirst === "number" && Date.now() - s.restartFirst > UPGRADE_BANNER_OLD_CAP_MS) {
    s.capped = upgradeBannerJobKey(s.job);
    upgradeBannerRestartStop();
    upgradeBannerSync();
    return;
  }
  s.notback = false;
  upgradeBannerBackArm();
  upgradeBannerSync();
}

function upgradeBannerRestartStop() {
  const s = upgradeBannerS;
  s.restarting = false;
  s.lost = false;
  s.notback = false;
  s.restartSince = null;
  s.restartFirst = null;
  if (upgradeBannerBackTimer !== null) { clearTimeout(upgradeBannerBackTimer); upgradeBannerBackTimer = null; }
  if (upgradeBannerMetaTimer !== null) { clearInterval(upgradeBannerMetaTimer); upgradeBannerMetaTimer = null; }
}

// The new version answers: the banner has nothing left to say (the "updated" banner takes over). The new server's own answer
// follows at once and then for a while: its doctor run is in the background and reports through the same GET.
function upgradeBannerBack() {
  const s = upgradeBannerS;
  upgradeBannerRestartStop();
  upgradeBannerJobStop();
  s.job = null;
  s.report = null;
  s.postError = "";
  s.target = s.exe = s.prev = "";
  upgradeBannerSync();
  upgradeBannerFetch();
  upgradeBannerDoctorTries = 0;
  if (upgradeBannerDoctorTimer === null) upgradeBannerDoctorTimer = setInterval(upgradeBannerDoctorTick, UPGRADE_BANNER_DOCTOR_MS);
}

function upgradeBannerDoctorStop() {
  if (upgradeBannerDoctorTimer !== null) { clearInterval(upgradeBannerDoctorTimer); upgradeBannerDoctorTimer = null; }
}

function upgradeBannerDoctorTick() {
  if (upgradeBannerS.doctor.length > 0 || upgradeBannerDoctorTries >= UPGRADE_BANNER_DOCTOR_TRIES) { upgradeBannerDoctorStop(); return; }
  if (document.hidden) return; // only a try that was made counts
  upgradeBannerDoctorTries++;
  upgradeBannerFetch().then(() => { if (upgradeBannerS.doctor.length > 0) upgradeBannerDoctorStop(); });
}

function upgradeBannerMetaTick() {
  if (upgradeBannerMetaBusy || document.hidden || !upgradeBannerS.restarting) return Promise.resolve();
  upgradeBannerMetaBusy = true;
  return api("/api/meta", { timeoutMs: UPGRADE_BANNER_META_DEADLINE_MS }).then((m) => {
    upgradeBannerMetaBusy = false;
    if (!upgradeBannerS.restarting) return;
    if (m && upgradeBannerS.target && m.version === upgradeBannerS.target) { upgradeBannerBack(); return; }
    // Still the old server, going down: "not back" counts from this answer (or the 5 min cap ends the wait). Its job may have ended
    // in "failed" (the restart did not start); the fetch tells.
    upgradeBannerOldAnswer();
    return upgradeBannerFetch();
  }, () => { upgradeBannerMetaBusy = false; /* not up yet */ });
}

// ---- Upgrade… ----

// upgradeBannerUpgrade: Upgrade… -> confirm -> POST the tag the user saw. A job already running (another tab, a double click) is
// followed, not an error; any other refusal is the server's words, as one line in the banner.
async function upgradeBannerUpgrade() {
  if (upgradeBannerAsking) return;
  if (!upgradeBannerS.report || !upgradeBannerStr(upgradeBannerS.report.latest)) return;
  upgradeBannerAsking = true;
  try {
    // Ask the server first: the boxed-session count in the confirm must be today's, and another tab may have started the job (or the
    // install may have changed) since this page last asked. The fetch repaints; the confirm only follows an offer that still stands.
    await upgradeBannerFetch();
    if (upgradeBannerModel(upgradeBannerS, upgradeBannerDismissed, Date.now()).kind !== "offer") return;
    const report = upgradeBannerS.report;
    const c = upgradeBannerConfirmParts(report, upgradeBannerS.boxed);
    const ok = await askConfirm({ title: c.title, body: c.body, confirmLabel: "Upgrade", focusCancel: true });
    if (!ok) return;
    upgradeBannerS.postError = "";
    try {
      upgradeBannerApplyJob(await api("/api/upgrade", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ tag: report.latest }) }));
      upgradeBannerSync();
    } catch (e) {
      if (e && e.code === "upgrade_running") { await upgradeBannerFetch(); return; }
      upgradeBannerS.postError = e && e.message ? String(e.message) : "Could not start the upgrade.";
      upgradeBannerSync();
      if (e && e.status === 409) upgradeBannerFetch(); // the page's picture of this install is out of date: ask again
    }
  } finally { upgradeBannerAsking = false; }
}

// upgradeBannerStart: once, from app start-up. A second call is a no-op.
function upgradeBannerStart() {
  if (upgradeBannerTimer !== null) return;
  upgradeBannerDismissed = upgradeBannerLoad(UPGRADE_BANNER_DISMISS_KEY);
  upgradeBannerS.closedJob = upgradeBannerLoad(UPGRADE_BANNER_CLOSED_JOB_KEY);
  upgradeBannerS.doctorClosed = upgradeBannerLoad(UPGRADE_BANNER_DOCTOR_CLOSED_KEY);
  upgradeBannerFetch();
  upgradeBannerTimer = setInterval(upgradeBannerTick, UPGRADE_BANNER_POLL_MS);
  document.addEventListener("visibilitychange", upgradeBannerVisible);
  if (typeof mobileMediaQuery === "function" && window.matchMedia) {
    window.matchMedia(mobileMediaQuery()).addEventListener("change", upgradeBannerSync);
  }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { upgradeBannerModel, upgradeBannerConfirm, paintUpgradeBanner, upgradeBannerStart };
}
