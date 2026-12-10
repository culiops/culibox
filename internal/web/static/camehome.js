"use strict";

// "Came home" on the profile page (desktop only: the page itself is): the box/* branches in a private
// copy's repo that have work the base lacks, each with the exact command to review it, the Bring work
// home action, and one Delete for the box/* branches already merged into the base (#421). It is a thin
// list: no diff viewer and no merge control (merging stays the user's, or the clone_merge_home opt-in's). The model and the copy are pure; the drawing and the
// fetches follow (keptview.js has the same shape). Every string that came from a repo, a box or the
// server goes on the page as a text node, never as markup: this file has no innerHTML. The only
// commands the page offers to copy are the server's shell-quoted `review`. Top-level names are cameHome-prefixed: the page scripts share one scope.
// Classic script: api, showToast, withPending, askConfirm, copyText, openHandback, refreshProfilesQuiet and the
// profiles list are page globals.

const CAME_HOME_TITLE = "Came home";
const CAME_HOME_RETURNING = "Bringing work home…";
const CAME_HOME_STALE = "The list changed; it is up to date now.";
const CAME_HOME_CUT = "Showing the first 50.";
const CAME_HOME_MERGED_CUT = "Showing the first 500; the rest show after these are deleted.";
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

// cameHomeHb: a function of handbackmodel.js, the one source of the words about flagged and host-run files (#424). The page
// loads that file first; a node test of this file alone requires it.
function cameHomeHb(name) {
  return typeof globalThis[name] === "function" ? globalThis[name] : require("./handbackmodel.js")[name];
}

// cameHomeHostModel: a branch's host_files ({rows, count, error?}) as the row's second line, or null when
// there is nothing to say (no files and no error). An error is the server's sentence: a list that could not
// be made is not an empty list. The line is one link to the panel, which lists the files (#424): the words are the shared ones.
function cameHomeHostModel(hf) {
  if (!hf || typeof hf !== "object") return null;
  const error = typeof hf.error === "string" ? hf.error : "";
  if (error) return { text: "", error };
  const listed = (Array.isArray(hf.rows) ? hf.rows : [])
    .filter((r) => r && typeof r === "object" && typeof r.path === "string" && r.path !== "").length;
  const count = Math.max(typeof hf.count === "number" && hf.count > 0 ? Math.floor(hf.count) : 0, listed);
  if (count === 0) return null;
  return { text: cameHomeHb("hostRunCountText")(count, false), error: "" };
}

// CAME_HOME_WORKTREES_UNKNOWN: said instead of the kept sentence when the server could not read the worktrees.
const CAME_HOME_WORKTREES_UNKNOWN = "CuliBox could not read your repo's worktrees, so nothing is offered for delete. Open the tab again.";

// cameHomeCount0: a server count as a whole number, 0 when it is not a positive number.
const cameHomeCount0 = (n) => (typeof n === "number" && n > 0 ? Math.floor(n) : 0);

// cameHomeEditedModel: a branch's `edited` ({count, error?}: the scripts main already has that the box only changed, #420)
// as {text, n, error}, or null when there is nothing to say (absent, or none and no error). An error is the server's
// sentence and no count: a list that could not be made is not 0.
function cameHomeEditedModel(ed) {
  if (!ed || typeof ed !== "object") return null;
  const error = typeof ed.error === "string" ? ed.error : "";
  if (error) return { text: "", n: 0, error };
  const n = cameHomeCount0(ed.count);
  return n > 0 ? { text: cameHomePlural(n, " script edited", " scripts edited"), n, error: "" } : null;
}

// cameHomeOnBase: the model of GET's on_base (see cameHomeModel). An entry with no branch name, or a `how` this page
// does not know, is left out.
function cameHomeOnBase(d, base) {
  const merged = [], same = [];
  for (const e of Array.isArray(d.on_base) ? d.on_base : []) {
    if (!e || typeof e !== "object" || typeof e.branch !== "string" || e.branch === "") continue;
    if (e.how === "merged") merged.push(e);
    else if (e.how === "same-changes") same.push(e);
  }
  let mergedModel = null;
  if (merged.length) {
    let checkedOut = 0, flagged = 0;
    const deletable = [];
    // With the worktree list unread every entry says checked_out, but that is not a fact the page may state.
    const unknown = d.worktrees_unknown === true;
    for (const e of merged) {
      if (unknown) continue;
      if (e.checked_out === true) checkedOut++;
      else if (cameHomeCount0(e.flagged) > 0) flagged++;
      else if (typeof e.tip === "string" && e.tip !== "") deletable.push({ branch: e.branch, tip: e.tip });
    }
    const parts = [];
    if (checkedOut) parts.push(cameHomePlural(checkedOut, " is", " are") + " checked out");
    if (flagged) parts.push(cameHomeHb("handbackKeptText")(flagged));
    mergedModel = {
      text: cameHomePlural(merged.length, " box/* branch is", " box/* branches are") + " merged into " + base + ".",
      count: deletable.length,
      deletable,
      kept: unknown ? CAME_HOME_WORKTREES_UNKNOWN
        : parts.length ? parts.join(" and ") + ", so " + (checkedOut + flagged === 1 ? "it is" : "they are") + " kept." : "",
      cut: d.on_base_cut === true ? CAME_HOME_MERGED_CUT : "",
    };
  }
  const tail = " the same changes on " + base + " under other commits. They stay: the box still has them and would bring them back.";
  let sameText = "";
  if (same.length) {
    const n = same.length;
    sameText = mergedModel
      ? n + (n === 1 ? " more has" : " more have") + tail
      : cameHomePlural(n, " box/* branch has", " box/* branches have") + tail;
  }
  return { merged: mergedModel, same: sameText };
}

// cameHomeModel: what the section shows, from GET /api/profiles/{name}/branches, or null when there is
// no section (not loaded, or not a private copy).
// rows: one per box/* branch {branch, base, ahead, review, flagged, record, name, aheadText, flaggedText, host, edited}
// (host: the files host tools run by themselves, {text, paths, error}, or null; edited: the scripts the box only edited,
// {text: "3 scripts edited", n: 3, error}, or null).
// onBase: the branches whose work is already on the base. merged: {text, count, deletable, kept, cut} or null
// (text counts every merged branch; deletable is [{branch, tip}] of those the server may delete: not checked
// out, nothing flagged, a tip to send; count is its length; kept names why the others stay; cut: the list
// stopped at its bound). same: one sentence for the branches whose changes are on the base under other commits,
// "" when none. unchecked / tooLarge: lines for branches the server could not check, which are listed as
// waiting. empty: the line for a repo with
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
      flaggedText: cameHomeHb("handbackCountText")(flagged),
      host: cameHomeHostModel(b.host_files),
      edited: cameHomeEditedModel(b.edited),
    });
  }
  const skipped = typeof d.skipped === "number" && d.skipped > 0 ? d.skipped : 0;
  return {
    title: CAME_HOME_TITLE,
    note: error ? "" : "Work your boxes brought home that is not on " + base + " yet. Review a branch, then merge it in your repo or delete it.",
    rows,
    onBase: cameHomeOnBase(d, base),
    empty: !error && !skipped && !rows.length ? "Nothing waiting: no box/* branch has work that is not on " + base + "." : "",
    error,
    cut: d.cut === true ? CAME_HOME_CUT : "",
    skipped: skipped
      ? skipped + (skipped === 1 ? " box/* branch with a name CuliBox does not use is" : " box/* branches with names CuliBox does not use are") + " not listed."
      : "",
    unchecked: cameHomeCount0(d.unchecked) > 0
      ? cameHomePlural(d.unchecked, " branch is", " branches are") + " still being checked against " + base + "; " + (d.unchecked === 1 ? "it is" : "they are") + " listed as waiting for now. Open the tab again in a moment."
      : "",
    tooLarge: cameHomeCount0(d.too_large) > 0
      ? cameHomePlural(d.too_large, " branch is", " branches are") + " too large to check against " + base + "; " + (d.too_large === 1 ? "it is" : "they are") + " listed as waiting."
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

// cameHomeHostLine: the row's host-run line: "Runs on the host by itself: N" as one link that opens the panel at this branch
// (the files and the way to open each are there, #424), or the server's error sentence. h.profile and h.of name the project and
// the repo the branch is in.
function cameHomeHostLine(r, h) {
  const line = cameHomeMk("div", "pfv-came-host");
  if (r.host.error) {
    line.append(cameHomeMk("span", "pfv-came-host-err", r.host.error));
    return line;
  }
  line.append(safetyHomeLink(r.host.text, "hostrun", { profile: h.profile || "", branch: r.branch, of: h.of || "" },
    { cls: "pfv-came-host-t", title: "Open the files of " + r.name + " that run on the host by themselves" }));
  return line;
}

// cameHomeDraw: the section for a model. hooks: onCopy(text) for the copy buttons, onDelete(entries, button) for Delete, onReview(record)
// for a row's flag-review link, onReviewChanges(row) for Review changes and onReviewBranch(row) for the edited-scripts link; hooks.profile and hooks.of name the project and its
// repo for the host-run link. Pure drawing: no fetch here.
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
    if (r.edited && r.edited.text) text.append(cameHomeBtn(r.edited.text, "pfv-link pfv-came-edited", "Review the " + cameHomePlural(r.edited.n, " script", " scripts") + " " + r.name + " edited", () => h.onReviewBranch && h.onReviewBranch(r)));
    const acts = cameHomeMk("span", "pfv-came-acts");
    // Review changes is first on every waiting row (#426): the branch's commits and changed files in the panel, one click. The
    // flag button is a different panel (the record's flags and Mark reviewed), so it keeps its place and says what it opens.
    acts.append(cameHomeBtn("Review changes", "btn btn-sm", "Review the changes of " + r.name, () => h.onReviewChanges && h.onReviewChanges(r)));
    if (r.record) acts.append(cameHomeBtn("Review flags", "pfv-link", "Review the flagged files of " + r.name, () => h.onReview && h.onReview(r.record)));
    if (r.review) acts.append(cameHomeBtn("Copy review command", "btn btn-ghost btn-sm", "Copy the review command for " + r.name, () => h.onCopy && h.onCopy(r.review)));
    line.append(text, acts);
    row.append(line);
    if (r.host) row.append(cameHomeHostLine(r, h));
    if (r.edited && r.edited.error) {
      const eline = cameHomeMk("div", "pfv-came-host");
      eline.append(cameHomeMk("span", "pfv-came-host-err", r.edited.error));
      // The words alone: every row has Review changes (#426), which opens the panel where the error is said again.
      row.append(eline);
    }
    card.append(row);
  }
  if (model.empty) card.append(cameHomeMk("p", "pfv-came-msg", model.empty));
  if (model.error) card.append(cameHomeMk("p", "pfv-came-msg pfv-came-err", model.error));
  const om = model.onBase.merged;
  if (om) {
    const m = cameHomeMk("div", "pfv-came-merged");
    const line = cameHomeMk("div", "pfv-came-main");
    line.append(cameHomeMk("span", "pfv-came-line", om.text));
    if (om.count > 0) {
      const acts = cameHomeMk("span", "pfv-came-acts");
      const del = cameHomeBtn("Delete " + om.count + "…", "btn btn-ghost btn-sm", "Delete the " + cameHomePlural(om.count, " merged box/* branch", " merged box/* branches"), null);
      del.onclick = () => h.onDelete && h.onDelete(om.deletable, del);
      acts.append(del);
      line.append(acts);
    }
    m.append(line);
    for (const t of [om.kept, om.cut]) if (t) m.append(cameHomeMk("p", "pfv-came-hint", t));
    card.append(m);
  }
  if (model.onBase.same) card.append(cameHomeMk("div", "pfv-came-same", model.onBase.same));
  sec.append(card);
  for (const s of [model.cut, model.skipped, model.unchecked, model.tooLarge, model.returning, model.last]) if (s) sec.append(cameHomeMk("p", "pfv-came-status", s));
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
    onDelete: (entries, btn) => cameHomeDelete(name, entries, btn),
    onReview: (record) => openHandback(record),
    // Review changes: the panel at the branch (its commits and files first), a row with a record included.
    onReviewChanges: (r) => openHandback({ profile: name, branch: r.branch, of: cameHomeRepo() }),
    // A branch with a hand-back record opens that record (its panel reads the files by record); one without
    // opens the panel at the profile and branch.
    onReviewBranch: (r) => openHandback(r.record ? r.record : { profile: name, branch: r.branch, of: cameHomeRepo() }),
    // The host-run link opens the panel for this project and branch; `of` is the repo the branch is in (two copies of different
    // repos both have box/main).
    profile: name,
    of: cameHomeRepo(),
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
// 202 once it is running, or says why it will not (not a copy, already running, clone mode off). over is
// optional, {branch, override} with override "overwrite" or "old-history" (a not-home row's own button, #426): the
// body then names that one branch and word, and the server decides again from its own state. A 409 "stale" is the
// row's reason having changed since the page drew it: nothing ran, the profile and the list are read again.
function cameHomeBringHome(name, btn, over) {
  const run = async () => {
    try {
      const opts = { method: "POST" };
      if (over && over.branch && over.override) {
        opts.headers = { "Content-Type": "application/json" };
        opts.body = JSON.stringify({ branch: over.branch, override: over.override });
      }
      await api("/api/profiles/" + encodeURIComponent(name) + "/bring-home", opts);
    } catch (e) {
      if (e && e.status === 409 && e.code === "stale") {
        showToast(CAME_HOME_STALE);
        if (typeof refreshProfilesQuiet === "function") await refreshProfilesQuiet();
        await cameHomeReload(name);
        return;
      }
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

// cameHomeOverride: a not-home row's own button (Overwrite box/<b>…, Bring home anyway…). One confirm (Cancel has the
// focus), then the return runs with this branch's one override. nh is the not-home entry the page drew; a row with no
// override (nothing to ask) does nothing. Words come from workhome.js, the one source for both pages.
async function cameHomeOverride(name, nh, btn) {
  const ask = notHomeOverrideAsk(nh);
  const word = notHomeOverride(nh);
  if (!ask || !word) return;
  // The button is off while the confirm is open, so a second press cannot stack a second one; it is back before the return starts
  // (cameHomeBringHome's own pending state takes over then) and after Cancel.
  if (btn && btn.disabled) return;
  if (btn) btn.disabled = true;
  let outcome;
  try { outcome = await askChoice(ask); } finally { if (btn) btn.disabled = false; }
  if (outcome !== "confirm") return;
  return cameHomeBringHome(name, btn, { branch: nh.branch, override: word });
}

// cameHomeKeptText: " · 2 kept: box/x moved, box/y is checked out" for the answer's kept list, "" when none. The
// branch is the name after box/; the reason is the server's sentence, shown as text.
function cameHomeKeptText(kept) {
  const list = (Array.isArray(kept) ? kept : []).filter((k) => k && typeof k.branch === "string");
  if (!list.length) return "";
  return " \u00b7 " + list.length + " kept: " + list.map((k) => "box/" + k.branch + (typeof k.why === "string" && k.why !== "" ? " " + k.why : "")).join(", ");
}

// cameHomeDelete: delete the merged box/* branches of a private copy ("Delete 73…"). One confirm names how many
// and the repo; the POST carries each branch with the tip the page showed, so a branch that moved since is kept by
// the server. After any answer, a refusal included, the list is read again.
async function cameHomeDelete(name, entries, btn) {
  const list = Array.isArray(entries) ? entries : [];
  if (!list.length) return;
  const n = list.length;
  const what = cameHomePlural(n, " box/* branch", " box/* branches");
  const d = cameHomeState.data;
  const base = d && typeof d.base === "string" ? d.base : "";
  const ok = await askConfirm({
    title: "Delete " + what + "?",
    body: "They are merged into " + base + ", so no work is lost. CuliBox deletes them from " + cameHomeRepo() + " and records each branch's last commit in its audit log.",
    confirmLabel: "Delete",
    danger: true,
  });
  if (!ok) return;
  const run = async () => {
    try {
      const r = await api("/api/profiles/" + encodeURIComponent(name) + "/delete-branches", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ branches: list.map((e) => ({ branch: e.branch, tip: e.tip })) }),
      });
      const done = r && Array.isArray(r.deleted) ? r.deleted.length : 0;
      showToast((done > 0 ? "Deleted " + cameHomePlural(done, " box/* branch", " box/* branches") : "Nothing deleted") + cameHomeKeptText(r && r.kept));
    } catch (e) {
      showToast("Delete failed: " + (e && e.message ? e.message : "unknown error"), { error: true });
    }
    await cameHomeReload(name);
  };
  return btn ? withPending(btn, "Deleting…", run) : run();
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { cameHomeModel, cameHomeDraw, cameHomeCount, cameHomeState };
}
