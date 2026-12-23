"use strict";

// The box-image notice (#389), on every page: a row of the sidebar's list (sidenotices.js) on the desktop, a banner in
// #image-banner-slot on the phone. A box whose image is older than
// the one this CuliBox wants used to run on silently. GET /api/box-image (it calls docker, so only at load and every 30 min,
// never while the tab is hidden) answers a verdict; "update" and "stale-unknown" show a banner with Set up box… (after a
// confirm it runs plain `culibox box setup` through POST /api/box-image/setup) and Dismiss (remembered per wanted image in
// localStorage: a newer image brings the banner back). With a pinned box_image in the config the page cannot change the pin: it
// shows the line to set, with Copy. While setup runs the banner shows the elapsed time and the last output line (GET
// /api/box-image/setup every second, only while a job runs); it ends in "set up" or "failed", each with Close. Founder rule: the
// only action is Set up box…; no restart, kill, force or recreate button. A pinned box_image that is merely old (stale-unknown)
// shows nothing. After three failed polls in a row (not a 404) the poll stops and the banner says contact was lost. A refused
// start (409 binary_replaced, 403) is a toast with the server's words. Every string from the server reaches the page as text. A fetch that never succeeded (404 with no box layer) shows no banner; one that fails after a banner was shown keeps it.
//
// On the phone it is the same banner in the same slot as one row (the title a disclosure button, Dismiss or Close beside it);
// the rest sits in .banner-more. No poll of its own: crossing the phone edge repaints from the last answer.

const IMAGE_BANNER_POLL_MS = 30 * 60 * 1000;
const IMAGE_BANNER_JOB_MS = 1000;
const IMAGE_BANNER_DISMISS_KEY = "agent-box:imageBannerDismissed";
const IMAGE_BANNER_MAC_NOTE = "On this Mac, a changed VM folder list is applied too (a VM restart); setup refuses while any box runs.";
const IMAGE_BANNER_PIN = "Your config pins box_image. To use the new one, set:";
const IMAGE_BANNER_LOST = "Lost contact with CuliBox; reload the page to see the setup's progress.";
const IMAGE_BANNER_JOB_DEADLINE_MS = 10000; // one job poll that has not answered by then is aborted and counts as a failure
const IMAGE_BANNER_LOST_AFTER = 3; // failed job polls in a row before the poll stops
const IMAGE_BANNER_HINT = "Run it in a terminal to see every step: ";
const IMAGE_BANNER_CMD = "culibox box setup";

let imageBannerTimer = null;
let imageBannerJobTimer = null;
let imageBannerReport = null;
let imageBannerJob = null;
let imageBannerJobBusy = false; // a job poll request is pending
let imageBannerJobFails = 0; // job polls that failed in a row (not 404)
let imageBannerLost = false; // the poll gave up after those failures
let imageBannerDismissed = null; // the want the user dismissed, or null
let imageBannerClosed = null; // the id of the done or failed job whose Close was pressed
let imageBannerKey = null;
let imageBannerOpen = false; // the phone's one-row build is open: kept across repaints, closed when the kind changes
let imageBannerOpenKind = null;
let imageBannerLive = null; // the running banner's text nodes, updated in place each second
let imageBannerAsking = false;

// imageBannerElapsed(ms): "<s> s" under a minute, else "<m> min" (whole minutes).
function imageBannerElapsed(ms) {
  const n = typeof ms === "number" && ms > 0 ? ms : 0;
  return n < 60000 ? Math.floor(n / 1000) + " s" : Math.floor(n / 60000) + " min";
}

// imageBannerDismissKey(report): what Dismiss remembers: the wanted image, else the id of the image that is there, else the
// configured name. A stale-unknown report has no want, so an empty key would hide every future one.
function imageBannerDismissKey(report) {
  if (!report || typeof report !== "object") return "";
  if (typeof report.want === "string" && report.want) return report.want;
  const id = report.info && typeof report.info === "object" ? report.info.id : "";
  if (typeof id === "string" && id) return id;
  return typeof report.configured === "string" ? report.configured : "";
}

// imageBannerModel(report, job, dismissedKey, closedJobId, lost): null (nothing to say) or {kind: "update" | "running" | "done" |
// "failed", title, ...}. A job wins over the report: running always, done and failed until their Close. lost: the job poll gave
// up, so a running banner says so where the last output line would be.
function imageBannerModel(report, job, dismissedWant, closedJobId, lost) {
  if (job && typeof job === "object") {
    if (job.state === "running") {
      const lines = Array.isArray(job.lines) ? job.lines : [];
      const last = lost ? IMAGE_BANNER_LOST : lines.length ? String(lines[lines.length - 1]) : "";
      return { kind: "running", title: "Setting up the box image… " + imageBannerElapsed(job.elapsed_ms), last, lost: lost === true, jobId: job.id };
    }
    if (job.id !== closedJobId && job.state === "done") {
      return { kind: "done", title: "The box image is set up.", jobId: job.id };
    }
    if (job.id !== closedJobId && job.state === "failed") {
      return {
        kind: "failed", title: "Box setup failed", error: typeof job.error === "string" ? job.error : "",
        hint: IMAGE_BANNER_HINT, command: typeof job.command === "string" && job.command ? job.command : IMAGE_BANNER_CMD, jobId: job.id,
      };
    }
  }
  if (!report || typeof report !== "object") return null;
  if (report.verdict !== "update" && report.verdict !== "stale-unknown") return null;
  // A pinned box_image that is merely old: the page has nothing to offer for a deliberate pin.
  if (report.verdict === "stale-unknown" && report.explicit === true) return null;
  const want = imageBannerDismissKey(report);
  if (dismissedWant !== null && dismissedWant !== undefined && dismissedWant === want) return null;
  const mb = Number(report.download_mb);
  const title = report.verdict === "update"
    ? "A newer box image is available" + (mb > 0 ? " (about " + mb + " MB)" : "")
    : "The box image may be out of date";
  const explicit = report.explicit === true;
  return { kind: "update", title, explicit, line: explicit && typeof report.config_line === "string" ? report.config_line : "", want };
}

// imageBannerConfirm(report): the Set up confirm's copy; the Mac note only where VM folders exist (meta.vm_folders).
function imageBannerConfirm(report) {
  const mb = report ? Number(report.download_mb) : 0;
  const what = mb > 0 ? "about " + mb + " MB" : "the image";
  return {
    title: "Set up the box image?",
    body: "This runs culibox box setup: it downloads " + what + " (when needed) and removes old box images no box uses. Running boxes keep their image until they restart.",
    notes: globalThis.vmFoldersOn === true ? [[IMAGE_BANNER_MAC_NOTE]] : [],
    confirmLabel: "Set up box",
  };
}

function imageBannerButton(label, onclick) {
  const b = document.createElement("button");
  b.type = "button";
  b.className = "btn btn-sm";
  b.textContent = label;
  b.onclick = onclick;
  return b;
}

function imageBannerCopyText(text, what) {
  copyText(text, (ok) => showToast(ok ? what + " copied" : "Could not copy. Select the text and copy it.", { error: !ok }));
}

function imageBannerCopyButton(text, what) {
  return imageBannerButton("Copy", () => imageBannerCopyText(text, what));
}

function imageBannerCode(text) {
  const c = document.createElement("code");
  c.className = "cfg-cmd";
  c.textContent = text;
  return c;
}

// imageBannerParts(model): {body: [paragraphs], rest: [buttons], main: [buttons]}. `main` is the button that sits beside the title
// on the phone's row (Dismiss, Close); `rest` goes in .banner-more there. The desktop shows rest then main in one line.
function imageBannerParts(model) {
  const body = [];
  const rest = [];
  const main = [];
  if (model.kind === "update") {
    if (model.explicit) {
      if (model.line) {
        const p = document.createElement("p");
        p.className = "t-sm";
        p.append(document.createTextNode(IMAGE_BANNER_PIN + " "), imageBannerCode(model.line));
        body.push(p);
        rest.push(imageBannerCopyButton(model.line, "Setting"));
      }
    } else {
      rest.push(imageBannerButton("Set up box…", imageBannerSetup));
    }
    main.push(imageBannerButton("Dismiss", imageBannerDismiss));
  } else if (model.kind === "running") {
    imageBannerLive = { title: null, last: null };
    if (model.last) {
      const p = document.createElement("p");
      p.className = "img-last t-sm muted"; // the last output line, or the lost-contact line
      p.textContent = model.last;
      imageBannerLive.last = p;
      body.push(p);
    }
  } else if (model.kind === "done") {
    main.push(imageBannerButton("Close", imageBannerClose));
  } else if (model.kind === "failed") {
    if (model.error) {
      const e = document.createElement("p");
      e.className = "img-err t-sm";
      e.textContent = model.error;
      body.push(e);
    }
    const h = document.createElement("p");
    h.className = "img-hint t-sm";
    h.append(document.createTextNode(model.hint), imageBannerCode(model.command));
    body.push(h);
    rest.push(imageBannerCopyButton(model.command, "Command"));
    main.push(imageBannerButton("Close", imageBannerClose));
  }
  return { body, rest, main };
}

// imageBannerNotice(model, report): the desktop row. A pinned box_image gets the line to set and no setup button; a
// running setup's last line and a failure's error, hint and command are the second line.
function imageBannerNotice(model, report) {
  const dismiss = [{ label: "Dismiss", run: imageBannerDismiss }];
  const close = { label: "Close", run: imageBannerClose };
  if (model.kind === "update") {
    const mb = report ? Number(report.download_mb) : 0;
    const row = {
      key: ["update", model.explicit ? "pin" : "", model.line, model.want].join("|"), tone: "plain", icon: "download", live: "status",
      text: report && report.verdict === "update" ? "New box image" + (mb > 0 ? " (about " + mb + " MB)" : "") : model.title,
      tip: model.title, menu: dismiss,
    };
    if (!model.explicit) return Object.assign(row, { action: { label: "Set up box…", run: imageBannerSetup } });
    if (!model.line) return row;
    return Object.assign(row, {
      second: () => {
        const p = document.createElement("p");
        p.append(document.createTextNode(IMAGE_BANNER_PIN + " "), imageBannerCode(model.line));
        return [p];
      },
      action: { label: "Copy", aria: "Copy the box_image setting", run: () => imageBannerCopyText(model.line, "Setting") },
    });
  }
  if (model.kind === "running") {
    return { key: "running|" + model.jobId, tone: "plain", icon: "refresh-cw", live: "off", running: true, text: model.title, second: model.last };
  }
  if (model.kind === "done") {
    return { key: "done|" + model.jobId, tone: "plain", icon: "check", live: "status", text: model.title, action: close };
  }
  return {
    key: ["failed", model.jobId, model.error, model.command].join("|"), tone: "red", icon: "circle-alert", live: "alert", failed: true, wrap: true,
    text: model.title, action: close,
    second: () => {
      const out = [];
      if (model.error) {
        const e = document.createElement("p");
        e.className = "img-err";
        e.textContent = model.error;
        out.push(e);
      }
      const h = document.createElement("p");
      h.className = "img-hint";
      const copy = imageBannerCopyButton(model.command, "Command");
      copy.dataset.ctl = "copy";
      h.append(document.createTextNode(model.hint), imageBannerCode(model.command), copy);
      out.push(h);
      return out;
    },
  };
}

function imageBannerRoot(model) {
  const root = document.createElement("div");
  const failed = model.kind === "failed";
  root.className = "banner is-needs" + (failed ? " hl-crit" : "");
  root.setAttribute("role", failed ? "alert" : "status");
  if (model.kind === "running") root.setAttribute("aria-live", "off"); // the seconds tick in place; say it once, at the end
  return root;
}

// imageBannerTitleParts(model): the icon and the title text, in a span the running banner updates in place.
function imageBannerTitleParts(model) {
  const icon = model.kind === "failed" ? "circle-alert" : model.kind === "done" ? "check" : model.kind === "running" ? "refresh-cw" : "download";
  const text = document.createElement("span");
  text.textContent = model.title;
  if (imageBannerLive) imageBannerLive.title = text;
  return [uiIcon(icon, { size: 14 }), text];
}

// paintImageBanner(slot, model, phone): the phone's banner for an imageBannerModel result; an empty hidden slot for null
// and on the desktop, which has the row.
function paintImageBanner(slot, model, phone) {
  if (!slot) return;
  imageBannerLive = null;
  if (!model) { imageBannerOpen = false; imageBannerOpenKind = null; }
  if (!model || !phone) { slot.replaceChildren(); slot.hidden = true; return; }
  const parts = imageBannerParts(model);
  const root = imageBannerRoot(model);
  if (imageBannerOpenKind !== model.kind) imageBannerOpen = false;
  imageBannerOpenKind = model.kind;
  const row = document.createElement("div");
  row.className = "banner-row";
  const tog = document.createElement("button");
  tog.type = "button";
  tog.className = "banner-title banner-tog";
  tog.setAttribute("aria-controls", "image-banner-more");
  tog.append(...imageBannerTitleParts(model));
  const sync = () => {
    root.classList.toggle("open", imageBannerOpen);
    tog.setAttribute("aria-expanded", imageBannerOpen ? "true" : "false");
  };
  tog.onclick = () => { imageBannerOpen = !imageBannerOpen; sync(); };
  sync();
  row.appendChild(tog);
  for (const b of parts.main) row.appendChild(b);
  const more = document.createElement("div");
  more.className = "banner-more";
  more.setAttribute("id", "image-banner-more");
  for (const p of parts.body) more.appendChild(p);
  if (parts.rest.length) {
    const acts = document.createElement("div");
    acts.className = "banner-acts";
    for (const b of parts.rest) acts.appendChild(b);
    more.appendChild(acts);
  }
  root.append(row, more);
  slot.replaceChildren(root);
  slot.hidden = false;
}

// imageBannerSync: repaint from the last answers. The banner is rebuilt only when what it says changes, so a screen reader hears
// it once; a running banner changes its seconds and last line in place.
function imageBannerSync() {
  const slot = document.getElementById("image-banner-slot");
  const phone = typeof mobileActive === "function" && mobileActive(window.innerWidth);
  const model = imageBannerModel(imageBannerReport, imageBannerJob, imageBannerDismissed, imageBannerClosed, imageBannerLost);
  if (typeof noticeSet === "function") noticeSet("image", model && !phone ? imageBannerNotice(model, imageBannerReport) : null);
  const side = phone ? "p|" : "d|";
  let key = null;
  if (model) {
    if (model.kind === "running") key = side + "running|" + (model.lost ? "lost" : model.last ? "1" : "0");
    else key = side + [model.kind, model.title, model.explicit ? "e" : "", model.line || "", model.error || "", model.command || "", model.jobId].join("|");
  }
  if (key === imageBannerKey) {
    if (model && model.kind === "running" && imageBannerLive) {
      if (imageBannerLive.title) imageBannerLive.title.textContent = model.title;
      if (imageBannerLive.last) imageBannerLive.last.textContent = model.last;
    }
    return;
  }
  imageBannerKey = key;
  paintImageBanner(slot, model, phone);
}

function imageBannerDismiss() {
  const r = imageBannerReport;
  if (!r) return;
  imageBannerDismissed = imageBannerDismissKey(r);
  try { localStorage.setItem(IMAGE_BANNER_DISMISS_KEY, imageBannerDismissed); } catch (_) { /* dismissed for this page load */ }
  imageBannerSync();
}

// imageBannerUndismiss: forget a Dismiss, in the page and in localStorage, so the next imageBannerSync paints the banner again. The
// "Set up box…" link in About (safetyhome.js "image" home) calls it: a dismissed banner is otherwise the one place that answer lives.
function imageBannerUndismiss() {
  imageBannerDismissed = null;
  try { localStorage.removeItem(IMAGE_BANNER_DISMISS_KEY); } catch (_) { /* a page that cannot store has nothing stored */ }
}

function imageBannerClose() {
  if (imageBannerJob) imageBannerClosed = imageBannerJob.id;
  imageBannerReport = null; // the cached report predates the setup: never repaint "a newer image" from it
  imageBannerSync();
  imageBannerFetch(); // the image may be current now (or still not): the fresh report decides what comes next
}

function imageBannerFetch() {
  return api("/api/box-image").then((r) => {
    imageBannerReport = r;
    imageBannerSync();
  }).catch(() => { /* keep what the banner said; never loaded (404, no box layer) stays no banner */ });
}

function imageBannerTick() {
  if (document.hidden) return;
  imageBannerFetch();
}

function imageBannerJobStop() {
  if (imageBannerJobTimer !== null) { clearInterval(imageBannerJobTimer); imageBannerJobTimer = null; }
}

// imageBannerJobStale(j): a reply that must not change the banner: one for an older job than the one shown, or one that
// still says "running" about a job already seen finished (a late answer after the end).
function imageBannerJobStale(j) {
  const cur = imageBannerJob;
  if (!cur || !j || typeof j !== "object") return false;
  if (typeof cur.id === "number" && typeof j.id === "number" && j.id < cur.id) return true;
  return cur.state !== "running" && j.id === cur.id && j.state === "running";
}

// One request at a time, each with a deadline (a half-open connection must not hold the guard for minutes). A 404 means the job
// is gone; three other failures in a row (a timeout is one) stop the poll (an expired session would
// otherwise send one request a second for as long as the tab lives) and the banner says contact was lost.
function imageBannerJobTick() {
  if (imageBannerJobBusy) return Promise.resolve();
  imageBannerJobBusy = true;
  return api("/api/box-image/setup", { timeoutMs: IMAGE_BANNER_JOB_DEADLINE_MS }).then((j) => {
    imageBannerJobBusy = false;
    imageBannerJobFails = 0;
    if (imageBannerJobStale(j)) return;
    imageBannerJob = j;
    if (!j || j.state !== "running") imageBannerJobStop();
    imageBannerSync();
  }, (e) => {
    imageBannerJobBusy = false;
    if (e && e.status === 404) { // the job is gone (the server restarted): back to what the report says
      imageBannerJobFails = 0;
      imageBannerJob = null;
      imageBannerJobStop();
      imageBannerSync();
      imageBannerFetch();
      return;
    }
    if (++imageBannerJobFails >= IMAGE_BANNER_LOST_AFTER) { // otherwise the next second asks again, the banner keeps its last words
      imageBannerJobStop();
      imageBannerLost = true;
      imageBannerSync();
    }
  });
}

function imageBannerJobStart() {
  if (imageBannerJobTimer !== null) return;
  imageBannerJobTimer = setInterval(imageBannerJobTick, IMAGE_BANNER_JOB_MS);
}

// imageBannerFollow(job): show a running job and poll it until it ends.
function imageBannerFollow(job) {
  imageBannerJob = job;
  imageBannerJobFails = 0;
  imageBannerLost = false;
  if (job && job.state === "running") imageBannerJobStart();
  imageBannerSync();
}

// imageBannerSetup: Set up box… -> confirm -> POST. A job already running (another tab, a double click) is followed, not an error.
async function imageBannerSetup() {
  if (imageBannerAsking) return;
  imageBannerAsking = true;
  try {
    const c = imageBannerConfirm(imageBannerReport);
    const ok = await askConfirm({ title: c.title, body: c.body, notes: c.notes, confirmLabel: c.confirmLabel, focusCancel: true });
    if (!ok) return;
    try {
      imageBannerFollow(await api("/api/box-image/setup", { method: "POST" }));
    } catch (e) {
      if (e && e.code === "setup_running") { imageBannerJobFails = 0; imageBannerLost = false; imageBannerJobStart(); imageBannerJobTick(); return; }
      showToast(e && e.message ? e.message : "Could not start the box setup.", { error: true });
    }
  } finally { imageBannerAsking = false; }
}

// imageBannerStart: once, from app start-up. A second call is a no-op.
function imageBannerStart() {
  if (imageBannerTimer !== null) return;
  try { imageBannerDismissed = localStorage.getItem(IMAGE_BANNER_DISMISS_KEY); } catch (_) { imageBannerDismissed = null; }
  imageBannerFetch();
  // A job running now (started in another tab or before this page loaded) is followed; one that already ended is not shown again.
  api("/api/box-image/setup").then((j) => {
    if (!j || imageBannerJob) return;
    if (j.state === "running") imageBannerFollow(j);
    else imageBannerClosed = j.id;
  }).catch(() => { /* 404: no setup has run */ });
  imageBannerTimer = setInterval(imageBannerTick, IMAGE_BANNER_POLL_MS);
  if (typeof mobileMediaQuery === "function" && window.matchMedia) {
    window.matchMedia(mobileMediaQuery()).addEventListener("change", imageBannerSync);
  }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { imageBannerModel, imageBannerConfirm, paintImageBanner, imageBannerStart };
}
