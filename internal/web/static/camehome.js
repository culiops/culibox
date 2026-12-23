"use strict";

// "Came home" (desktop only): the box/* branches in a private copy's repo that have work the base lacks, what is on the base already,
// the branches a person deleted, and what did not come home. This file has the model, the drawing of one row or card, and the calls
// (read, bring home, delete, bring back); camehomepage.js has the page around them. It is a thin list: no diff viewer and no merge
// control (merging stays the user's, or the clone_merge_home opt-in's). Every string that came from a repo, a box or the server goes
// on the page as a text node, never as markup: this file has no innerHTML. The only commands offered to copy are the server's
// shell-quoted `review`. Top-level names are cameHome-prefixed: the page scripts share one scope.
// Classic script: api, showToast, withPending, askChoice, askConfirm, copyText, openHandback, refreshProfilesQuiet and the
// profiles list are page globals. The phone's editor (app.js) calls cameHomeBringHome and cameHomeOverride too.

const CAME_HOME_RETURNING = "Bringing work home…";
const CAME_HOME_STALE = "The list changed; it is up to date now.";
const CAME_HOME_CUT = "Showing the 500 newest.";
const CAME_HOME_MERGED_CUT = "Showing the first 500; the rest show after these are deleted.";
const CAME_HOME_MOVED = "The branch changed. Nothing was deleted.";
const CAME_HOME_MOVED_OR_GONE = "The branch changed, or the delete before this one worked.";
const CAME_HOME_LOST = "No answer from CuliBox. Checking whether it was deleted\u2026";
const CAME_HOME_STILL_HERE = "No answer to the last delete, and the branch is still here.";
const CAME_HOME_FLAGGED = "It has files flagged for your review. Review them first.";
const CAME_HOME_CHECKED_OUT = "checked out in your repo";
const CAME_HOME_UNCHECKED = "files not checked, open Review";
const CAME_HOME_NO_WORKTREES = "your repo's worktrees could not be read";
const CAME_HOME_POLL_MS = 3000;
const CAME_HOME_POLL_MAX_MS = 5 * 60 * 1000;
const CAME_HOME_FILL_MAX = 5; // how often a list that is not finished is asked for again
const CAME_HOME_WAIT_MS = 30000; // for a list or a delete: the server gives either up after 10 seconds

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
  // A "Bring it back" that did not work comes with its whole sentence.
  if (typeof last.back === "string" && last.back !== "" && typeof last.error === "string" && last.error !== "") return last.error;
  let why = "";
  if (typeof last.skipped === "string" && last.skipped !== "") {
    why = Object.prototype.hasOwnProperty.call(CAME_HOME_WHY, last.skipped) ? CAME_HOME_WHY[last.skipped] : last.skipped + ".";
  } else if (typeof last.error === "string" && last.error !== "") {
    why = "it failed: " + last.error + ".";
  }
  return why ? "Last Bring work home did not run: " + why : "";
}

const cameHomePlural = (n, one, many) => n + (n === 1 ? one : many);

// cameHomeWhen: a time (unix seconds) as "today", "yesterday", "5 days ago" or "3 weeks ago", by the viewer's own calendar days.
// "" for a time that is not known: the row then says nothing. A time ahead of the clock is today.
function cameHomeWhen(sec, now) {
  if (typeof sec !== "number" || !isFinite(sec) || sec <= 0) return "";
  const at = new Date(sec * 1000), to = now === undefined ? new Date() : new Date(now);
  if (isNaN(at.getTime())) return "";
  const day = (d) => Date.UTC(d.getFullYear(), d.getMonth(), d.getDate());
  const n = Math.round((day(to) - day(at)) / 86400000);
  if (n <= 0) return "today";
  if (n === 1) return "yesterday";
  return n < 21 ? n + " days ago" : Math.floor(n / 7) + " weeks ago";
}

// cameHomeDay: a time (unix seconds) as "Dec 9", with the year when it is not this one; "" when it is not known. A time ahead of the
// clock is today, as in cameHomeWhen.
function cameHomeDay(sec) {
  return cameHomeWhen(sec) ? ltDate(Math.min(sec * 1000, Date.now())) : "";
}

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

// cameHomeUnchecked: the files of this branch that run on the host by themselves were never looked for. The server looks for the
// newest branches only (details), and the box writes the dates that say which those are: a row that says nothing would let a box hide
// such a file by dating its commit back. No list at all is not checked either.
function cameHomeUnchecked(b) {
  return b.details === false || !b.host_files || typeof b.host_files !== "object";
}

// CAME_HOME_WORKTREES_UNKNOWN: said instead of the kept sentence when the server could not read the worktrees.
const CAME_HOME_WORKTREES_UNKNOWN = "CuliBox could not read your repo's worktrees, so nothing is offered for delete. Open the page again.";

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
  const seen = new Set();
  for (const e of Array.isArray(d.on_base) ? d.on_base : []) {
    if (!e || typeof e !== "object" || typeof e.branch !== "string" || e.branch === "") continue;
    if (seen.has(e.branch)) continue;
    seen.add(e.branch);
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
  return {
    title: "Already on " + base,
    merged: mergedModel,
    same: same.map((e) => ({
      branch: e.branch, base, same: true, ahead: 0, record: "", review: "",
      tip: cameHomeText(e.tip), name: "box/" + e.branch,
      blocked: cameHomeBlocked(d, e),
      flagged: cameHomeCount0(e.flagged),
      flaggedText: cameHomeHb("handbackCountText")(cameHomeCount0(e.flagged)),
      text: "Same changes are on " + base + " under other commits.",
    })),
  };
}

const cameHomeText = (v) => (typeof v === "string" ? v : "");

// cameHomeBlocked: why the server would refuse to delete this branch whatever a person answers, "" when nothing stands in the way.
// With the worktree list unread every entry says checked_out, but that is not a fact the page may state.
function cameHomeBlocked(d, e) {
  if (d.worktrees_unknown === true) return CAME_HOME_NO_WORKTREES;
  return e.checked_out === true ? CAME_HOME_CHECKED_OUT : "";
}

// cameHomeDeleted: the branches a person deleted, which no return brings back until they say so: one row per branch and tip.
function cameHomeDeleted(d, now) {
  const rows = [];
  const seen = new Set();
  for (const e of Array.isArray(d.deleted) ? d.deleted : []) {
    if (!e || typeof e !== "object" || cameHomeText(e.branch) === "" || cameHomeText(e.tip) === "") continue;
    const id = e.tip + " " + e.branch;
    if (seen.has(id)) continue;
    seen.add(id);
    const when = cameHomeWhen(Date.parse(cameHomeText(e.at)) / 1000, now);
    rows.push({ id, branch: e.branch, tip: e.tip, name: "box/" + e.branch, text: when ? "Deleted " + when : "Deleted" });
  }
  return {
    rows,
    title: rows.length ? cameHomePlural(rows.length, " deleted branch is not brought back", " deleted branches are not brought back") : "",
    error: cameHomeText(d.deleted_error),
  };
}

// cameHomeNotHome: what of a project's work is still in its private copy, from the profile's not_home view, or null when all of it
// came home. Words from workhome.js, the one source for every page that says it.
// {name, label, title, bring (a plain return can bring some of it), rows: [{why, fix, over, detail, nh}]}
function cameHomeNotHome(view) {
  const nh = view && view.not_home;
  const label = notHomeLine(nh);
  if (!label) return null;
  const branches = Array.isArray(nh.branches) ? nh.branches : [];
  const rows = branches.map((b) => ({
    // A branch the one Bring work home now brings needs no fix text of its own.
    why: notHomeReasonText(b), fix: notHomeAction(b) === "bringhome" ? "" : notHomeFix(view.name, nh.base, b),
    over: notHomeOverrideLabel(b), detail: notHomeDetail(b), nh: b,
  }));
  if (!branches.length && nh.error) rows.push({ why: notHomeLabel(nh) + ": " + nh.error, fix: "", over: "", detail: "", nh: null });
  return { name: view.name, label, title: notHomeTitle(nh), bring: notHomeBring(branches), rows };
}

// cameHomeModel: what the page shows, from GET /api/profiles/{name}/branches, or null when there is nothing to show (not loaded).
// rows: one per box/* branch, in the server's order (newest first): {branch, base, tip, name, meta: "12 commits · today",
// blocked, ahead (0 = not counted), review, flagged, flaggedText, record, host, unchecked, edited}
// (host: the files host tools run by themselves, {text, error}, or null; unchecked: nobody looked for them, as words or ""; edited: the scripts the box only edited,
// {text: "3 scripts edited", n: 3, error}, or null).
// onBase: the branches whose work is already on the base. merged: {text, count, deletable, kept, cut} or null
// (text counts every merged branch; deletable is [{branch, tip}] of those the server may delete: not checked
// out, nothing flagged, a tip to send; count is its length; kept names why the others stay; cut: the list
// stopped at its bound). same: one row per branch whose changes are on the base under other commits. deleted: cameHomeDeleted.
// status: lines under the list: cut (the list stopped at its bound), skipped (branches left out for a name CuliBox does not use, so
// the list is not total and never says "nothing waiting"), branches the server could not check, which are listed as waiting, and
// worktrees it could not read. empty: the line for a repo with nothing waiting. error: a state the server named (no base, git
// failed). returning: a return is running. last: why the last Bring work home did not run, as a line, "" when it did.
function cameHomeModel(d, now) {
  if (!d || typeof d !== "object") return null;
  const base = typeof d.base === "string" ? d.base : "";
  const error = typeof d.error === "string" ? d.error : "";
  const rows = [];
  const seen = new Set();
  for (const b of Array.isArray(d.branches) ? d.branches : []) {
    if (!b || typeof b.branch !== "string" || b.branch === "" || seen.has(b.branch)) continue;
    seen.add(b.branch);
    const ahead = typeof b.ahead === "number" && b.ahead > 0 ? b.ahead : 0;
    const flagged = typeof b.flagged === "number" && b.flagged > 0 ? b.flagged : 0;
    rows.push({
      branch: b.branch, base, tip: cameHomeText(b.tip), ahead, flagged, blocked: cameHomeBlocked(d, b),
      when: typeof b.when === "number" ? b.when : 0,
      review: typeof b.review === "string" ? b.review : "",
      record: typeof b.record === "string" ? b.record : "",
      name: "box/" + b.branch,
      meta: [ahead ? cameHomePlural(ahead, " commit", " commits") : "", cameHomeWhen(b.when, now)].filter(Boolean).join(" \u00b7 "),
      flaggedText: cameHomeHb("handbackCountText")(flagged),
      host: cameHomeHostModel(b.host_files),
      unchecked: cameHomeUnchecked(b) ? CAME_HOME_UNCHECKED : "",
      edited: cameHomeEditedModel(b.edited),
    });
  }
  const skipped = typeof d.skipped === "number" && d.skipped > 0 ? d.skipped : 0;
  const onBase = cameHomeOnBase(d, base);
  const n = (x) => cameHomeCount0(x);
  return {
    base, rows, onBase, error,
    deleted: cameHomeDeleted(d, now),
    empty: !error && !skipped && !rows.length ? "Nothing waiting: no box/* branch has work that is not on " + base + "." : "",
    status: [
      d.cut === true ? CAME_HOME_CUT : "",
      skipped ? skipped + (skipped === 1 ? " box/* branch with a name CuliBox does not use is" : " box/* branches with names CuliBox does not use are") + " not listed." : "",
      n(d.unchecked) ? cameHomePlural(n(d.unchecked), " branch is", " branches are") + " still being checked against " + base + "; " + (n(d.unchecked) === 1 ? "it is" : "they are") + " listed as waiting for now. Open the page again in a moment." : "",
      n(d.too_large) ? cameHomePlural(n(d.too_large), " branch is", " branches are") + " too large to check against " + base + "; " + (n(d.too_large) === 1 ? "it is" : "they are") + " listed as waiting." : "",
      // The merged line says it when there is one.
      d.worktrees_unknown === true && !onBase.merged ? CAME_HOME_WORKTREES_UNKNOWN : "",
    ].filter(Boolean),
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

// cameHomeParts: texts and links on one line, " · " between them.
function cameHomeParts(line, parts) {
  parts.forEach((p, i) => { if (i) line.append(document.createTextNode(" \u00b7 ")); line.append(p); });
  return line;
}

// cameHomeRow: one waiting branch: its name, what is in it, Review, and the ⋯ for the rest. h: {sel ({profile, branch, of} as
// openHandback takes it, read at the press), busy, lost (cameHomeLostState), onReview(row), onBranch(row), onDelete(row),
// onMore(row, button)}.
function cameHomeRow(r, h) {
  const row = cameHomeMk("div", "ch-row");
  const text = cameHomeMk("div", "ch-text");
  text.append(cameHomeMk("div", "ch-name", r.name));
  const parts = [];
  const off = h.busy || h.lost === "asking";
  if (off) parts.push(cameHomeMk("span", "", h.busy ? "Deleting\u2026" : CAME_HOME_LOST));
  else if (r.meta) parts.push(cameHomeMk("span", "", r.meta));
  // Also in the menu's item, but the arrow keys step over that one. Worktrees that could not be read are said once, under the list.
  if (!off && r.blocked === CAME_HOME_CHECKED_OUT) parts.push(cameHomeMk("span", "", r.blocked));
  if (r.flaggedText) parts.push(cameHomeMk("span", "ch-flag", r.flaggedText));
  if (r.edited && r.edited.text) parts.push(cameHomeLink(r.edited.text, "edited", "Review the " + cameHomePlural(r.edited.n, " script", " scripts") + " " + r.name + " edited", () => h.onBranch(r)));
  if (r.host && r.host.text) {
    // Grey, not amber: nearly every branch has such files (a CLAUDE.md, a script), so in amber the line taught people to skip
    // amber, and amber is for the files flagged for a review.
    const link = safetyHomeLink(r.host.text, "hostrun", h.sel,
      { cls: "ch-hostrun", title: "Open the files of " + r.name + " that run on the host by themselves" });
    link.dataset.ctl = "host";
    parts.push(link);
  }
  if (r.unchecked) parts.push(cameHomeMk("span", "", r.unchecked));
  if (parts.length) text.append(cameHomeParts(cameHomeMk("div", "ch-meta"), parts));
  // A list that could not be made is said as an error, never as a count of 0.
  for (const x of [r.host, r.edited]) if (x && x.error) text.append(cameHomeMk("div", "ch-err", x.error));
  if (h.lost === "here") text.append(cameHomeMk("div", "ch-meta", CAME_HOME_STILL_HERE));
  const acts = cameHomeMk("div", "ch-acts");
  const review = cameHomeBtn("Review", "btn btn-sm", "Review the changes of " + r.name, () => { if (!off) h.onReview(r); });
  review.dataset.ctl = "review";
  acts.append(review);
  if (h.lost === "here" && r.tip && !r.blocked && !r.flagged) {
    const again = cameHomeBtn("Try again", "btn btn-sm", "Try to delete " + r.name + " again", () => h.onDelete(r));
    again.dataset.ctl = "again";
    acts.append(again);
  }
  if (cameHomeMenuItems(r, {}).length) {
    const more = cameHomeBtn("", "btn btn-ghost btn-icon btn-sm", "More actions for " + r.name, () => { if (!off) h.onMore(r, more); });
    more.dataset.ctl = "more";
    more.title = "More actions";
    more.setAttribute("aria-haspopup", "menu");
    more.setAttribute("aria-expanded", "false");
    more.append(uiIcon("ellipsis", { size: 14 }));
    acts.append(more);
  }
  // aria-disabled, not disabled: the row keeps the focus while its branch is deleted.
  if (off) for (const b of acts.children) b.setAttribute("aria-disabled", "true");
  row.append(text, acts);
  return row;
}

function cameHomeLink(label, ctl, aria, run) {
  const b = cameHomeBtn(label, "ch-link", aria, run);
  b.dataset.ctl = ctl;
  return b;
}

// cameHomeMenuItems: the ⋯ of a waiting branch, as {label, icon, danger, disabled, run}. A branch that cannot be deleted says why in
// the item itself. One with flagged files is not deleted before a person has looked: its item is the way to the review.
// h: {onFlags(row), onCopy(text), onDelete(row)}.
function cameHomeMenuItems(r, h) {
  const items = [];
  if (r.record) items.push({ label: "Review flags", icon: "review", run: () => h.onFlags(r) });
  if (r.review) items.push({ label: "Copy review command", icon: "copy", run: () => h.onCopy(r.review) });
  if (r.blocked) items.push({ label: "Delete branch\u2026 (" + r.blocked + ")", icon: "delete", danger: true, disabled: true });
  else if (r.flagged) items.push({ label: "Review flags first", icon: "review", run: () => h.onFlags(r) });
  else if (r.tip) items.push({ label: "Delete branch\u2026", icon: "delete", danger: true, run: () => h.onDelete(r) });
  return items;
}

// cameHomeMerged: "N box/* branches are merged into main." with the one Delete for those that may go, and why others stay.
function cameHomeMerged(om, h) {
  const row = cameHomeMk("div", "ch-row");
  const text = cameHomeMk("div", "ch-text");
  text.append(cameHomeMk("div", "ch-line", om.text));
  for (const t of [om.kept, om.cut]) if (t) text.append(cameHomeMk("div", "ch-meta", t));
  row.append(text);
  if (om.count > 0) {
    const label = om.count === 1 ? "Delete it\u2026" : "Delete them\u2026";
    const del = cameHomeBtn(label, "btn btn-sm", label + " " + cameHomePlural(om.count, " merged box/* branch", " merged box/* branches"), null);
    del.dataset.ctl = "delete";
    del.onclick = () => h.onDeleteMerged(om.deletable, del);
    const acts = cameHomeMk("div", "ch-acts");
    acts.append(del);
    row.append(acts);
  }
  return row;
}

// cameHomeSameRow: a branch whose changes are on the base under other commits. h: {busy, lost, onDelete(row), onFlags(row)}.
function cameHomeSameRow(r, h) {
  const row = cameHomeMk("div", "ch-row");
  const text = cameHomeMk("div", "ch-text");
  const parts = [cameHomeMk("span", "", h.busy ? "Deleting\u2026" : h.lost === "asking" ? CAME_HOME_LOST : r.text)];
  if (r.flaggedText) parts.push(cameHomeMk("span", "ch-flag", r.flaggedText));
  text.append(cameHomeMk("div", "ch-name", r.name), cameHomeParts(cameHomeMk("div", "ch-meta"), parts));
  if (h.lost === "here") text.append(cameHomeMk("div", "ch-meta", CAME_HOME_STILL_HERE));
  row.append(text);
  if (r.blocked) {
    text.append(cameHomeMk("div", "ch-meta", "It stays: " + r.blocked + "."));
    return row;
  }
  if (!r.tip && !r.flagged) return row;
  const off = h.busy || h.lost === "asking";
  const label = h.lost === "here" ? "Try again" : "Delete\u2026";
  const b = r.flagged
    ? cameHomeBtn("Review flags first", "btn btn-sm", "Review flags first: " + r.name, () => h.onFlags(r))
    : cameHomeBtn(label, "btn btn-sm", h.lost === "here" ? "Try to delete " + r.name + " again" : label + " " + r.name, () => { if (!off) h.onDelete(r); });
  b.dataset.ctl = "delete";
  if (off) b.setAttribute("aria-disabled", "true");
  const acts = cameHomeMk("div", "ch-acts");
  acts.append(b);
  row.append(acts);
  return row;
}

// cameHomeDeletedRow: a branch a person deleted, with the one way back.
function cameHomeDeletedRow(r, h) {
  const row = cameHomeMk("div", "ch-row");
  const text = cameHomeMk("div", "ch-text");
  text.append(cameHomeMk("div", "ch-name", r.name), cameHomeMk("div", "ch-meta", r.text));
  const b = cameHomeBtn("Bring it back", "btn btn-sm", "Bring it back: " + r.name, null);
  b.dataset.ctl = "back";
  b.onclick = () => h.onBack(r, b);
  const acts = cameHomeMk("div", "ch-acts");
  acts.append(b);
  row.append(text, acts);
  return row;
}

// cameHomeNotHomeCard: the work still in a private copy (cameHomeNotHome): one line per branch with the reason and what to do.
// who: the project's name when the repo has several copies; the card then has its own Bring work home now (with one copy the
// page's head has it). The button only fast-forwards: a branch the host moved on stays not home and has its own button.
function cameHomeNotHomeCard(m, who, h) {
  const card = cameHomeMk("section", "ch-card ch-nh");
  const head = cameHomeMk("div", "ch-row");
  const text = cameHomeMk("div", "ch-text");
  const title = cameHomeMk("h2", "ch-h", who ? "Not home: " + who : "Not home");
  title.setAttribute("tabindex", "-1");
  title.dataset.ctl = "title";
  const label = cameHomeMk("div", "ch-meta", m.label);
  if (m.title) label.setAttribute("title", m.title);
  text.append(title, label);
  head.append(text);
  if (who && m.bring) {
    const go = cameHomeBtn("Bring work home now", "btn btn-sm", "Bring work home now: " + who, null);
    go.dataset.ctl = "bring";
    go.onclick = () => h.onBring(m.name, go);
    const acts = cameHomeMk("div", "ch-acts");
    acts.append(go);
    head.append(acts);
  }
  card.append(head);
  m.rows.forEach((r) => {
    const row = cameHomeMk("div", "ch-row ch-nh-row");
    const t = cameHomeMk("div", "ch-text");
    t.append(cameHomeMk("div", "ch-nh-why", r.why));
    if (r.fix) t.append(cameHomeMk("div", "ch-meta", r.fix));
    if (r.detail) t.append(cameHomeMk("div", "ch-meta", r.detail));
    // not-ff and an overridable refusal: the row's own button asks first, then starts the return with this one override. The label
    // names a box-written branch: text only.
    if (r.over) {
      const go = cameHomeMk("button", "btn btn-sm ch-own", r.over);
      go.type = "button";
      go.dataset.ctl = "own " + r.nh.branch; // by name: the rows change places when another branch comes home
      go.onclick = () => h.onOverride(m.name, r.nh, go);
      t.append(go);
    }
    row.append(t);
    card.append(row);
  });
  return card;
}

// --- the calls: read, poll, bring home, delete ---------------------------------------------------

// What was read, per project: two private copies of one repo are read apart (each has its own return), and one branch list is drawn.
// {seq, timer, since, order, data, error, refused, busy, recheck}: order says which of two reads started last (cameHomeNewest); error: the last
// read failed; refused: the server's sentence for a project with no private copy (409); busy: no answer yet;
// recheck: a delete got no answer or a return was started, so the list is asked for until it comes.
const cameHomeReads = new Map();
let cameHomeOrder = 0;

function cameHomeRead(name) {
  let r = cameHomeReads.get(name);
  if (!r) cameHomeReads.set(name, r = { seq: 0, timer: null, since: 0, fills: 0, order: 0, data: null, error: "", refused: "", busy: false, recheck: false });
  return r;
}

// cameHomeNewest: the project among `names` whose list was read last, "" when none has one. By the start of the read: one that
// started before a delete and landed after it still shows the deleted branch.
function cameHomeNewest(names) {
  let out = "";
  for (const n of names) {
    const r = cameHomeReads.get(n);
    if (r && r.data && (!out || r.order > cameHomeReads.get(out).order)) out = n;
  }
  return out;
}

// The deletes whose answer was lost, as project + " " + branch -> {branch, tip, order}: order is the newest read when it was lost, so
// only a read that started later can say whether the branch went.
const cameHomeLost = new Map();

// cameHomeLostState: what a branch's row (r, from the list of project `src`) says about a delete with no answer: "asking" until a
// newer list is there, "here" when that list still has the branch at the same commit, "" otherwise. names: the repo's projects.
function cameHomeLostState(names, src, r) {
  for (const n of names) {
    const l = cameHomeLost.get(n + " " + r.branch);
    if (l && l.tip === r.tip) return cameHomeRead(src).order > l.order ? "here" : "asking";
  }
  return "";
}

// cameHomeLostSettle: a project's list was read: a lost delete of a branch that is gone, or has other commits now, is over.
function cameHomeLostSettle(name, d) {
  const here = new Set([...(Array.isArray(d.branches) ? d.branches : []), ...(Array.isArray(d.on_base) ? d.on_base : [])].filter(Boolean).map((b) => b.tip + " " + b.branch));
  for (const [id, l] of cameHomeLost) if (id === name + " " + l.branch && !here.has(l.tip + " " + l.branch)) cameHomeLost.delete(id);
}

// cameHomeNoAnswer: nobody knows what the server did: the connection broke, the time ran out, or a proxy answered in its place.
const cameHomeNoAnswer = (e) => !e || !e.status || (e.status >= 500 && !(e.body && typeof e.body.error === "string"));

// cameHomeAskUntilRead: read the list again, and again every 3 seconds while that fails (for 5 minutes at most).
function cameHomeAskUntilRead(name) {
  const r = cameHomeRead(name);
  r.recheck = true;
  r.since = Date.now(); // also when the last list says "returning": that may be from before the asking gave up
}

// cameHomeIsClone: the profile list says this profile is a private copy. Other profiles make no
// request: the route would answer 409.
function cameHomeIsClone(name) {
  const list = typeof profiles !== "undefined" && Array.isArray(profiles) ? profiles : [];
  return list.some((p) => p && p.name === name && typeof p.clone_of === "string" && p.clone_of !== "");
}

// cameHomeRepo: the repo a project's list was read from ("" before it has been).
function cameHomeRepo(name) {
  const r = cameHomeReads.get(name);
  return r && r.data ? cameHomeText(r.data.repo) : "";
}

// The page, when it is there and shows this project (camehomepage.js). A phone has none.
const cameHomeShown = (name) => typeof chShows === "function" && chShows(name);
function cameHomeRepaint(name) {
  if (cameHomeShown(name)) chPaint();
}
// The branches of a repo may have changed: the sidebar's count is read again.
const cameHomeRecount = () => (typeof chCountRead === "function" ? chCountRead() : Promise.resolve());

// cameHomeReload: read the project's branches and repaint. A 409 means there is no private copy (yet). Any other failure keeps what
// was there and says so on the page. While a return runs it asks again every 3 seconds, for at most 5 minutes, and when the return
// ends it refreshes the profile list (its not-home state) and the count.
async function cameHomeReload(name) {
  if (!name) return;
  const r = cameHomeRead(name);
  const seq = ++r.seq;
  clearTimeout(r.timer);
  if (!cameHomeIsClone(name)) return;
  const order = ++cameHomeOrder;
  const before = !!(r.data && r.data.returning);
  r.busy = true;
  let d;
  try {
    d = await api("/api/profiles/" + encodeURIComponent(name) + "/branches", { timeoutMs: CAME_HOME_WAIT_MS });
  } catch (e) {
    if (seq !== r.seq) return;
    r.busy = false;
    const said = (e && e.message) || "unknown error";
    if (e && e.status === 409) Object.assign(r, { data: null, error: "", refused: said });
    else {
      r.error = said;
      if (before || r.recheck) cameHomeSchedule(name);
    }
    cameHomeRepaint(name);
    return;
  }
  if (seq !== r.seq) return; // a newer reload is the answer
  const late = r.recheck && r.error !== "";
  Object.assign(r, { busy: false, recheck: false, order, error: "", refused: "", data: d && typeof d === "object" ? d : null });
  if (r.data) cameHomeLostSettle(name, r.data);
  cameHomeRepaint(name);
  if (r.data && r.data.returning) {
    if (!before) r.since = Date.now();
    cameHomeSchedule(name);
  } else if (before || late) { // late: the first look after a start failed, so the return may have ended since
    if (typeof refreshProfilesQuiet === "function") refreshProfilesQuiet();
    cameHomeRecount();
  }
  if (r.data && !r.data.returning && cameHomeUnfinished(r.data) && cameHomeShown(name) && r.fills < CAME_HOME_FILL_MAX) {
    r.fills++;
    r.timer = setTimeout(() => { if (cameHomeShown(name)) cameHomeReload(name); }, CAME_HOME_POLL_MS);
  }
}

// cameHomeUnfinished: the server ran out of time on this list, and goes on from there at the next read. The newest row is always
// looked at, so one without details says the same; older rows may stay without.
function cameHomeUnfinished(d) {
  const first = Array.isArray(d.branches) ? d.branches[0] : null;
  return cameHomeCount0(d.unchecked) > 0 || !!(first && first.details === false);
}

// cameHomeSchedule: ask again in 3 seconds, unless 5 minutes have gone by. Also with the page closed or on another repo: when the
// return ends the sidebar's count and the not-home lines are read again, and nothing else would tell. A phone shows neither.
function cameHomeSchedule(name) {
  const r = cameHomeRead(name);
  if (Date.now() - r.since > CAME_HOME_POLL_MAX_MS) return;
  r.timer = setTimeout(() => { if (typeof chPhone === "function" && !chPhone()) cameHomeReload(name); }, CAME_HOME_POLL_MS);
}

// cameHomeStarted: a return of this project was started: follow it to its end, then read what it changed.
async function cameHomeStarted(name) {
  cameHomeAskUntilRead(name);
  await cameHomeReload(name);
  // A return that finished before the first look never shows "returning": the profile list still says what it said.
  const now = cameHomeRead(name).data;
  if (now && now.returning) return;
  if (typeof refreshProfilesQuiet === "function") refreshProfilesQuiet();
  cameHomeRecount();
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
    await cameHomeStarted(name);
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
  const d = cameHomeRead(name).data;
  const base = d ? cameHomeText(d.base) : "";
  const ok = await askConfirm({
    title: "Delete " + what + "?",
    body: "They are merged into " + base + ", so no work is lost. CuliBox deletes them from " + cameHomeRepo(name) + " and records each branch's last commit in its audit log.",
    confirmLabel: "Delete",
    danger: true,
  });
  if (!ok) return;
  const run = async () => {
    try {
      const r = await api("/api/profiles/" + encodeURIComponent(name) + "/delete-branches", {
        method: "POST",
        timeoutMs: CAME_HOME_WAIT_MS,
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ branches: list.map((e) => ({ branch: e.branch, tip: e.tip })) }),
      });
      const done = r && Array.isArray(r.deleted) ? r.deleted.length : 0;
      showToast((done > 0 ? "Deleted " + cameHomePlural(done, " box/* branch", " box/* branches") : "Nothing deleted") + cameHomeKeptText(r && r.kept));
    } catch (e) {
      if (cameHomeNoAnswer(e)) cameHomeAskUntilRead(name);
      showToast(cameHomeDeleteError(e, n === 1 ? "The branch" : "The branches"), { error: true });
    }
    await Promise.all([cameHomeReload(name), cameHomeRecount()]);
  };
  return btn ? withPending(btn, "Deleting…", run) : run();
}

// cameHomeDeleteError: what a delete that did not say "deleted" is reported as. "failed" only when the server said so: with no answer
// the branch may be gone, and a 503 is the server's own sentence, which may say the same.
function cameHomeDeleteError(e, what) {
  if (cameHomeNoAnswer(e)) return "No answer from CuliBox. " + what + " may have been deleted; the list is read again.";
  const said = e.message || "unknown error";
  return e.status === 503 ? said : "Delete failed: " + said;
}

// cameHomeDiscardAsk: the one question before a branch that is not merged is deleted. It says what is lost and does not promise a
// way back: git drops the commits in its own time.
function cameHomeDiscardAsk(r) {
  const what = r.same
    ? "Its changes are already on " + r.base + " under other commits."
    : "It has " + (r.ahead > 0 ? cameHomePlural(r.ahead, " commit that is", " commits that are") : "commits that are") + " not on " + r.base + ". Deleting discards that work.";
  return {
    title: "Delete " + r.name + "?",
    body: what + " Its last commit is recorded in Audit; git may keep it for a while, but do not count on it.",
    confirmLabel: "Delete",
    danger: true,
    focusCancel: true,
  };
}

// cameHomeDiscard: delete one box/* branch that is not merged into the base. The POST carries the tip the page showed when the
// question was asked (r is that row), so commits that come home while it is open are never deleted unseen: the server answers
// "moved". onBusy(on) marks the row while the server works. After any answer, and after none, the list and the count are read again; the
// row waits for the list only, as the count looks at every repo. copies: the repo's projects, as the delete before this one may have
// been sent for another of them.
async function cameHomeDiscard(name, r, onBusy, copies) {
  if (!r.tip || (await askChoice(cameHomeDiscardAsk(r))) !== "confirm") return;
  const id = name + " " + r.branch;
  const again = copies.filter((n) => cameHomeLost.delete(n + " " + r.branch)).length > 0;
  onBusy(true);
  try {
    await api("/api/profiles/" + encodeURIComponent(name) + "/discard-branch", {
      method: "POST",
      timeoutMs: CAME_HOME_WAIT_MS,
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ branch: r.branch, tip: r.tip }),
    });
    showToast("Deleted " + r.name);
  } catch (e) {
    const code = e && e.code;
    if (cameHomeNoAnswer(e)) {
      cameHomeLost.set(id, { branch: r.branch, tip: r.tip, order: cameHomeOrder });
      cameHomeAskUntilRead(name);
    }
    if (code === "moved") showToast(again ? CAME_HOME_MOVED_OR_GONE : CAME_HOME_MOVED, { error: true });
    else if (code === "flagged") showToast(CAME_HOME_FLAGGED, { error: true, link: { label: "Review", run: () => cameHomeOpenFlags(name, r) } });
    else showToast(cameHomeDeleteError(e, r.name), { error: true });
  }
  cameHomeRecount();
  await cameHomeReload(name);
  onBusy(false);
}

// cameHomeOpenFlags: the review of a branch's flagged files: its hand-back record, or every record of the repo when the row names none.
function cameHomeOpenFlags(name, r) {
  return openHandback(r.record ? r.record : { cloneOf: cameHomeRepo(name) });
}

// cameHomeBringBack: take a branch off the deleted list; the server then starts a return, which brings it home again.
// copies: the repo's projects. The return may run in another copy (the one that still has the branch), so each is read.
function cameHomeBringBack(name, r, btn, copies) {
  return withPending(btn, "Starting\u2026", async () => {
    let started = false;
    try {
      await api("/api/profiles/" + encodeURIComponent(name) + "/bring-back", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ branch: r.branch, tip: r.tip }),
      });
      started = true;
      showToast(CAME_HOME_RETURNING);
    } catch (e) {
      if (e && e.status === 409 && e.code === "stale") showToast(CAME_HOME_STALE);
      else showToast("Could not bring it back: " + ((e && e.message) || "unknown error"), { error: true });
    }
    for (const n of copies) await cameHomeReload(n);
    // A return that was over before the first look never shows "returning": the not-home state still says what it said.
    if (started && !copies.some((n) => (cameHomeRead(n).data || {}).returning) && typeof refreshProfilesQuiet === "function") refreshProfilesQuiet();
    await cameHomeRecount();
  });
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { cameHomeModel, cameHomeWhen, cameHomeMenuItems, cameHomeDiscardAsk, cameHomeNotHome };
}
