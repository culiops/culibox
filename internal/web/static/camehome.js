"use strict";

// "Came home" on the profile page (desktop only: the page itself is): the box/* branches in a private
// copy's repo that have commits the base lacks, each with the exact command to review it, and the
// Bring work home action. It is a thin list: no diff viewer and no merge control (merging stays the
// user's, or the clone_merge_home opt-in's). The model and the copy are pure; the drawing and the
// fetches follow (keptview.js has the same shape). Every string that came from a repo, a box or the
// server goes on the page as a text node, never as markup: this file has no innerHTML. The only
// commands the page offers to copy are the server's shell-quoted `review` and `prune`, and the
// client's notHomeCommand. Top-level names are cameHome-prefixed: the page scripts share one scope.
// Classic script: api, showToast, withPending, copyText, openHandback, refreshProfilesQuiet and the
// profiles list are page globals.

const CAME_HOME_TITLE = "Came home";
const CAME_HOME_RETURNING = "Bringing work home…";
const CAME_HOME_CUT = "Showing the first 50.";
const CAME_HOME_PRUNE_HINT = "git refuses any branch that is not merged into the branch you have checked out.";
const CAME_HOME_POLL_MS = 3000;
const CAME_HOME_POLL_MAX_MS = 5 * 60 * 1000;

// Why a return did not run, by the fixed word the return gave, with the next step where there is one. An unknown word
// (a newer server) is shown as it is.
const CAME_HOME_WHY = {
  "in-use": "a session was using the private copy. Try again when it stops.",
  unavailable: "the box layer was not available. Start Docker or the box VM, then try again.",
  "other-instance": "another CuliBox is using this copy.",
  "no-base": "the repo has no main or master branch.",
  deferred: "it ran out of time. Try again.",
};

// cameHomeLastText: the line for GET's `last`, "" when it names no reason.
function cameHomeLastText(last) {
  if (!last || typeof last !== "object") return "";
  let why = "";
  if (typeof last.skipped === "string" && last.skipped !== "") {
    why = Object.prototype.hasOwnProperty.call(CAME_HOME_WHY, last.skipped) ? CAME_HOME_WHY[last.skipped] : last.skipped + ".";
  } else if (typeof last.error === "string" && last.error !== "") {
    why = "it failed: " + last.error + ".";
  }
  return why ? "Last Bring work home did not run: " + why : "";
}

const cameHomePlural = (n, one, many) => n + (n === 1 ? one : many);

// A row names this many of the files host tools run by themselves; "Review" opens the rest (#405).
const CAME_HOME_HOST_PATHS = 3;

// cameHomeHostModel: a branch's host_files ({rows, count, error?}) as the row's second line, or null when
// there is nothing to say (no files and no error). An error is the server's sentence: a list that could not
// be made is not an empty list. The paths are plain strings.
function cameHomeHostModel(hf) {
  if (!hf || typeof hf !== "object") return null;
  const error = typeof hf.error === "string" ? hf.error : "";
  if (error) return { text: "", paths: [], error };
  const paths = (Array.isArray(hf.rows) ? hf.rows : [])
    .filter((r) => r && typeof r === "object" && typeof r.path === "string" && r.path !== "")
    .map((r) => r.path);
  const count = Math.max(typeof hf.count === "number" && hf.count > 0 ? Math.floor(hf.count) : 0, paths.length);
  if (count === 0) return null;
  return { text: "Runs on the host by itself: " + count, paths: paths.slice(0, CAME_HOME_HOST_PATHS), error: "" };
}

// cameHomeModel: what the section shows, from GET /api/profiles/{name}/branches, or null when there is
// no section (not loaded, or not a private copy).
// rows: one per box/* branch {branch, base, ahead, review, flagged, record, name, aheadText, flaggedText, host}
// (host: the files host tools run by themselves, {text, paths, error}, or null).
// merged: {text, prune} for the branches already on the base, or null. empty: the line for a repo with
// nothing waiting. error: a state the server named (no base, git failed). cut: the list stopped at its
// bound, so the count is not complete. skipped: branches left out for a name CuliBox does not use, so the
// list is not total (and never says "nothing waiting"). returning: a return is running. last: why the last Bring work
// home did not run, as a line, "" when it did.
function cameHomeModel(d) {
  if (!d || typeof d !== "object") return null;
  const base = typeof d.base === "string" ? d.base : "";
  const error = typeof d.error === "string" ? d.error : "";
  const rows = [];
  for (const b of Array.isArray(d.branches) ? d.branches : []) {
    if (!b || typeof b.branch !== "string" || b.branch === "") continue;
    const ahead = typeof b.ahead === "number" && b.ahead > 0 ? b.ahead : 0;
    const flagged = typeof b.flagged === "number" && b.flagged > 0 ? b.flagged : 0;
    rows.push({
      branch: b.branch, base, ahead, flagged,
      review: typeof b.review === "string" ? b.review : "",
      record: typeof b.record === "string" ? b.record : "",
      name: "box/" + b.branch,
      aheadText: cameHomePlural(ahead, " commit", " commits") + " not on " + base,
      flaggedText: flagged > 0 ? cameHomePlural(flagged, " file", " files") + " flagged" : "",
      host: cameHomeHostModel(b.host_files),
    });
  }
  const merged = Array.isArray(d.merged) ? d.merged.filter((m) => typeof m === "string" && m !== "") : [];
  const skipped = typeof d.skipped === "number" && d.skipped > 0 ? d.skipped : 0;
  return {
    title: CAME_HOME_TITLE,
    note: error ? "" : "box/* branches in " + d.repo + " with commits that are not on " + base + ". Review them in your repo. CuliBox does not merge them unless this profile merges work home.",
    rows,
    merged: merged.length
      ? { text: cameHomePlural(merged.length, " box/* branch is", " box/* branches are") + " already on " + base + ".", prune: typeof d.prune === "string" ? d.prune : "" }
      : null,
    empty: !error && !skipped && !rows.length ? "Nothing waiting: no box/* branch has commits that are not on " + base + "." : "",
    error,
    cut: d.cut === true ? CAME_HOME_CUT : "",
    skipped: skipped
      ? skipped + (skipped === 1 ? " box/* branch with a name CuliBox does not use is" : " box/* branches with names CuliBox does not use are") + " not listed."
      : "",
    returning: d.returning === true ? CAME_HOME_RETURNING : "",
    last: cameHomeLastText(d.last),
  };
}

// --- drawing -------------------------------------------------------------------------------------

function cameHomeMk(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

function cameHomeBtn(label, cls, aria, onclick) {
  const b = cameHomeMk("button", cls, label);
  b.type = "button";
  b.setAttribute("aria-label", aria);
  b.onclick = onclick;
  return b;
}

// cameHomeCopy: copy a command and say whether it worked. The same words as every other copy button
// of a command (app.js), so a failed copy always says what to do next.
function cameHomeCopy(text) {
  copyText(text, (ok) => showToast(ok ? "Command copied" : "Could not copy. Select the command and copy it.", { error: !ok }));
}

// cameHomeHostLine: "Runs on the host by itself: N", up to 3 path buttons (data-hf-path; the path is the
// button's plain text; one click opens it in the viewer) and Review, which opens the panel at this branch, or the
// server's error sentence. A branch with a hand-back record has no Review here: the row's own Review opens that record,
// whose panel has this list too.
function cameHomeHostLine(r, h) {
  const line = cameHomeMk("div", "pfv-came-host");
  if (r.host.error) {
    line.append(cameHomeMk("span", "pfv-came-host-err", r.host.error));
    return line;
  }
  line.append(cameHomeMk("span", "pfv-came-host-t", r.host.text));
  for (const p of r.host.paths) {
    const b = icSet(cameHomeMk("button", "pfv-came-hf"), p);
    b.type = "button";
    b.dataset.hfPath = p;
    b.title = icText(p);
    b.onclick = () => h.onOpenFile && h.onOpenFile(r, p);
    line.append(b);
  }
  if (!r.record) line.append(cameHomeBtn("Review", "pfv-link", "Review the files of " + r.name + " that run on the host by themselves", () => h.onReviewBranch && h.onReviewBranch(r)));
  return line;
}

// cameHomeDraw: the section for a model. hooks: onCopy(text) for the copy buttons, onReview(record)
// for a row's Review link, onReviewBranch(row) for the host-files line's Review and onOpenFile(row, path) for a path
// button. Pure drawing: no fetch here.
function cameHomeDraw(model, hooks) {
  const h = hooks || {};
  const sec = cameHomeMk("div", "pfv-came-sec");
  sec.append(cameHomeMk("h2", "pfv-sheet-h", model.title));
  if (model.note) sec.append(cameHomeMk("p", "pfv-came-note", model.note));
  const card = cameHomeMk("div", "pfv-sheet");
  for (const r of model.rows) {
    const row = cameHomeMk("div", "pfv-came-row");
    const line = cameHomeMk("div", "pfv-came-main");
    const text = cameHomeMk("span", "pfv-came-line");
    text.append(cameHomeMk("span", "pfv-came-name", r.name), cameHomeMk("span", "pfv-came-meta", r.aheadText));
    if (r.flaggedText) text.append(cameHomeMk("span", "pfv-came-flag", r.flaggedText));
    const acts = cameHomeMk("span", "pfv-came-acts");
    if (r.record) acts.append(cameHomeBtn("Review", "pfv-link", "Review " + r.name, () => h.onReview && h.onReview(r.record)));
    if (r.review) acts.append(cameHomeBtn("Copy review command", "btn btn-ghost btn-sm", "Copy the review command for " + r.name, () => h.onCopy && h.onCopy(r.review)));
    line.append(text, acts);
    row.append(line);
    if (r.host) row.append(cameHomeHostLine(r, h));
    card.append(row);
  }
  if (model.empty) card.append(cameHomeMk("p", "pfv-came-msg", model.empty));
  if (model.error) card.append(cameHomeMk("p", "pfv-came-msg pfv-came-err", model.error));
  if (model.merged) {
    const m = cameHomeMk("div", "pfv-came-merged");
    const line = cameHomeMk("div", "pfv-came-main");
    line.append(cameHomeMk("span", "pfv-came-line", model.merged.text));
    if (model.merged.prune) {
      const acts = cameHomeMk("span", "pfv-came-acts");
      acts.append(cameHomeBtn("Copy prune command", "btn btn-ghost btn-sm", "Copy the command that removes the merged box/* branches", () => h.onCopy && h.onCopy(model.merged.prune)));
      line.append(acts);
    }
    m.append(line);
    if (model.merged.prune) m.append(cameHomeMk("p", "pfv-came-hint", CAME_HOME_PRUNE_HINT));
    card.append(m);
  }
  sec.append(card);
  for (const s of [model.cut, model.skipped, model.returning, model.last]) if (s) sec.append(cameHomeMk("p", "pfv-came-status", s));
  return sec;
}

// --- the page: fetch, poll, bring home -----------------------------------------------------------

const cameHomeState = { name: "", data: null };
let cameHomeSeq = 0;
let cameHomeTimer = null;
let cameHomePollSince = 0;

// cameHomeIsClone: the profile list says this profile is a private copy. Other profiles make no
// request: the route would answer 409.
function cameHomeIsClone(name) {
  const list = typeof profiles !== "undefined" && Array.isArray(profiles) ? profiles : [];
  return list.some((p) => p && p.name === name && typeof p.clone_of === "string" && p.clone_of !== "");
}

// cameHomeHost: the section's container for the page being drawn. Filled from what was last fetched
// for that profile, empty (hidden) until then, and always empty for a profile that is not a copy.
function cameHomeHost(name) {
  const host = cameHomeMk("div", "pfv-came");
  host.id = "pfv-came";
  host.dataset.profile = name;
  cameHomePaint(host);
  return host;
}

function cameHomePaint(host) {
  host.replaceChildren();
  const name = host.dataset.profile;
  if (cameHomeState.name !== name || !cameHomeIsClone(name)) return;
  const model = cameHomeModel(cameHomeState.data);
  if (!model) return;
  host.append(cameHomeDraw(model, {
    onCopy: cameHomeCopy,
    onReview: (record) => openHandback(record),
    // A branch with a hand-back record opens that record (its panel reads the files by record); one without
    // opens the panel at the profile and branch.
    onReviewBranch: (r) => openHandback(r.record ? r.record : { profile: name, branch: r.branch, of: cameHomeRepo() }),
    // A path opens in the read-only viewer, asked for by profile and branch (it needs no record). "Back to review"
    // returns to the record's panel when the branch has one, else to the branch's.
    // `of` is the repo the branch is in: two copies of different repos both have box/main, and the viewer tab is keyed by repo too.
    onOpenFile: (r, path) => openReviewFile({ profile: name, of: cameHomeRepo(), branch: r.branch, base: r.base, path, back: r.record ? r.record : { profile: name, branch: r.branch, of: cameHomeRepo() } }),
  }));
}

// cameHomeRepo: the repo the shown profile's list was read from ("" before it has been).
function cameHomeRepo() {
  const d = cameHomeState.data;
  return d && typeof d.repo === "string" ? d.repo : "";
}

function cameHomeRepaint() {
  const host = document.getElementById("pfv-came");
  if (host) cameHomePaint(host);
  // The project page's "Came home (N)" tab counts what was just read (profilepage.js).
  if (typeof pfvCameTabPaint === "function") pfvCameTabPaint();
}

// cameHomeCount: how many box/* branches the last read of `name` listed, for the project page's "Came home (N)" tab; null when
// nothing has been read for that project (not yet, not a private copy, or the read was refused).
function cameHomeCount(name) {
  if (!name || cameHomeState.name !== name || !cameHomeState.data) return null;
  const model = cameHomeModel(cameHomeState.data);
  return model ? model.rows.length : null;
}

// cameHomeReload: fetch the profile's branches and redraw the section. A 409 (not a private copy, or
// no copy yet) means no section. Any other failure leaves what was there: the section is secondary,
// the page must not say "load failed" for it. While a return runs it asks again every 3 seconds, for
// at most 5 minutes, and when the return ends it refreshes the profile list (its not-home line).
async function cameHomeReload(name) {
  if (!name) return;
  const seq = ++cameHomeSeq;
  clearTimeout(cameHomeTimer);
  if (!cameHomeIsClone(name)) return;
  const before = cameHomeState.name === name && !!(cameHomeState.data && cameHomeState.data.returning);
  let d;
  try {
    d = await api("/api/profiles/" + encodeURIComponent(name) + "/branches");
  } catch (e) {
    if (seq !== cameHomeSeq) return;
    if (e && e.status === 409) {
      cameHomeState.name = name;
      cameHomeState.data = null;
      cameHomeRepaint();
      return;
    }
    if (before) cameHomeSchedule(name);
    return;
  }
  if (seq !== cameHomeSeq) return; // a newer reload is the answer
  cameHomeState.name = name;
  cameHomeState.data = d && typeof d === "object" ? d : null;
  cameHomeRepaint();
  if (cameHomeState.data && cameHomeState.data.returning) {
    if (!before) cameHomePollSince = Date.now();
    cameHomeSchedule(name);
  } else if (before && typeof refreshProfilesQuiet === "function") {
    refreshProfilesQuiet();
  }
}

// cameHomeSchedule: ask again in 3 seconds, unless 5 minutes have gone by or the page moved on.
function cameHomeSchedule(name) {
  if (Date.now() - cameHomePollSince > CAME_HOME_POLL_MAX_MS) return;
  cameHomeTimer = setTimeout(() => {
    const host = document.getElementById("pfv-came");
    if (host && host.dataset.profile === name) cameHomeReload(name);
  }, CAME_HOME_POLL_MS);
}

// cameHomeBringHome: start the return for a private copy ("Bring work home now"). The server answers
// 202 once it is running, or says why it will not (not a copy, already running, clone mode off).
function cameHomeBringHome(name, btn) {
  const run = async () => {
    try {
      await api("/api/profiles/" + encodeURIComponent(name) + "/bring-home", { method: "POST" });
    } catch (e) {
      showToast("Bring work home failed: " + (e && e.message ? e.message : "unknown error"), { error: true });
      return;
    }
    showToast(CAME_HOME_RETURNING);
    await cameHomeReload(name);
    // A return that finished before the first look never shows "returning": the profile list still says what it said.
    if (!(cameHomeState.data && cameHomeState.data.returning) && typeof refreshProfilesQuiet === "function") refreshProfilesQuiet();
  };
  return btn ? withPending(btn, "Starting…", run) : run();
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { cameHomeModel, cameHomeDraw, cameHomeCount, cameHomeState };
}
