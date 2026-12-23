// The "Flagged for your review" panel, the sidebar entry and the pending list behind them (#346).
// handbackmodel.js owns the words and the grouping; this file only fetches and paints. Everything a box
// wrote (paths, symlink targets, details, branch names, the cut-short sentence) goes in through
// textContent. The phone uses the same panel and the same row line (#405); only the sidebar entry is the desktop's.

// How often the sidebar entry may ask the server: at most once per this many ms, on the sessions poll's
// beat (refreshSessionsRun calls handbackOnSessions), plus once per event that can change it.
const HANDBACK_POLL_MS = 30000;

let handbackPendingIds = null; // Set of pending record ids once the list has loaded, else null
let handbackPendingText = ""; // the sidebar entry's text, "" when nothing is pending
let handbackFetchedAt = 0;
let handbackListSeq = 0; // a slow earlier fetch must not overwrite a later one
let handbackSeen = null; // in-place note sigs already announced; null until the first sessions poll seeds it
let handbackPanelSeq = 0;
let handbackShownIds = []; // the record ids the panel lists, so a refused Mark reviewed can list them again

function hbEl(tag, cls, text) {
  const el = document.createElement(tag);
  if (cls) el.className = cls;
  if (text != null) el.textContent = text;
  return el;
}

function hbDesktop() {
  return !(typeof mobileActive === "function" && mobileActive(window.innerWidth));
}

// handbackFetch: the pending records (an empty list when there are none); a failed read throws.
async function handbackFetch() {
  const got = await api("/api/handback", { signal: typeof deadlineSignal === "function" ? deadlineSignal(8000) : undefined });
  return got && Array.isArray(got.records) ? got.records : [];
}

// handbackPaintSide: the sidebar's row (R18, sidenotices.js): shown only while something is pending, and only on the
// desktop, which is where the toast that would otherwise be the only way in is shown.
function handbackPaintSide(records) {
  const text = handbackSidebarText(records);
  handbackPendingText = text;
  handbackRepaint();
}

// handbackRepaint: the row from the last text, also asked when the window crosses the phone edge.
function handbackRepaint() {
  if (typeof noticeSet !== "function") return;
  const text = handbackPendingText;
  noticeSet("flagged", !text || !hbDesktop() ? null : {
    key: "flagged", tone: "amber", icon: "file-search", live: "status",
    text: text === HANDBACK_CUT_SHORT ? "Not everything was checked" : text,
    action: { label: "Review", run: () => openHandback() },
  });
}

// handbackSetPending: a fresh pending list. Repaints the sidebar entry and, when the set of pending
// records changed, the session rows (their line hides a note that was reviewed).
function handbackSetPending(records) {
  const ids = new Set(handbackPending(records).map((r) => r.id));
  const before = handbackPendingIds;
  const changed = !before || before.size !== ids.size || [...ids].some((id) => !before.has(id));
  handbackPendingIds = ids;
  handbackPaintSide(records);
  if (changed && typeof refreshSessions === "function") refreshSessions();
}

// handbackRefresh: reads the pending list and paints what depends on it. A failed read keeps what was shown.
async function handbackRefresh() {
  const seq = ++handbackListSeq;
  handbackFetchedAt = Date.now();
  let records;
  try { records = await handbackFetch(); } catch (_) { return; }
  if (seq !== handbackListSeq) return;
  handbackSetPending(records);
}

// handbackOnSessions: what one sessions poll means for hand-back. An in-place scan that flagged
// something (or could not finish) toasts once, with a link into the panel; the pending list is read
// again then, and otherwise at most once per HANDBACK_POLL_MS. Returns whether a new note appeared, so the
// caller can refresh what counts flags (the profile badges).
function handbackOnSessions(sessions) {
  const n = handbackNews(handbackSeen, sessions);
  handbackSeen = n.seen;
  for (const t of n.toasts) handbackToast(t.text, t.ids);
  if (n.toasts.length || handbackDue(handbackFetchedAt, Date.now(), HANDBACK_POLL_MS)) handbackRefresh();
  return n.toasts.length > 0;
}

// handbackToast: a warning toast that opens the review.
function handbackToast(text, ids) {
  showToast(text, { warn: true, link: { label: "Review", run: () => openHandback(ids) } });
}

// handbackLine: the session row's line for what this session handed back, or null. A button: it opens
// the review of exactly this session's records.
function handbackLine(s) {
  const text = handbackSessionText(s, handbackPendingIds || undefined);
  if (!text) return null;
  const b = hbEl("button", "sub hb-line", text);
  b.type = "button";
  b.title = HANDBACK_TITLE;
  b.onclick = (e) => { e.stopPropagation(); openHandback(handbackNoteIds(handbackSessionNotes(s))); };
  return b;
}

// handbackHostRunLine: the phone's session-row line for a branch that came home with files host tools run by themselves and
// no flagged note (#405), or null. A button: it opens the panel for those branches. Text is the model's (fixed words and a number);
// the branch names it opens travel as data in the selection and reach the page only through textContent and encodeURIComponent.
function handbackHostRunLine(s) {
  const m = handbackHostRunModel(s);
  if (!m) return null;
  const b = hbEl("button", "sub hb-line hb-host", m.text);
  b.type = "button";
  b.title = "Open the files that run on the host by themselves";
  b.onclick = (e) => { e.stopPropagation(); openHandback(m.sel); };
  return b;
}

// hbOpenBtn: a path as a button. The path is the button's text and its accessible name: no box string goes into an
// attribute. `run` opens the file in the read-only viewer (#405).
function hbOpenBtn(path, run) {
  const b = icSet(hbEl("button", "hb-open"), path);
  b.type = "button";
  b.onclick = run;
  return b;
}

// hbPathCell: the path line of a row: plain text, or the button that opens the file when the row has a way to.
function hbPathCell(path, nav) {
  const d = hbEl("div", "hb-path");
  if (nav) d.appendChild(hbOpenBtn(path, () => hbOpenFile(nav, path)));
  else icSet(d, path);
  return d;
}

// hbOpenFile: open one file of this panel's branch in the viewer. nav = {q: {record?, profile, branch, base}, back}: what the panel
// knows about its branch (the host-run answer fills profile and base in once it has loaded) and the selection "Back to review"
// reopens. A click before the answer has arrived still opens: the base is then said to be unknown.
function hbOpenFile(nav, path) {
  if (typeof openReviewFile !== "function") return;
  openReviewFile(Object.assign({}, nav.q, { path, back: nav.back }));
}

// hbNavRecord: the way into the viewer for a clone record. The record names its branch as box/<name> or <name>.
function hbNavRecord(r) {
  return { q: { record: r.id, profile: "", of: typeof r.clone_of === "string" ? r.clone_of : "", branch: String(r.branch || "").replace(/^box\//, ""), base: "" }, back: r.id };
}

function hbFileRow(f, nav) {
  const li = hbEl("li", "hb-file");
  li.appendChild(hbPathCell(f.path, nav));
  const why = f.classes.map(handbackClassText).join(" · ");
  const reason = handbackReasonText(f.classes);
  if (reason) li.appendChild(hbEl("div", "hb-reason", reason));
  if (why) li.appendChild(hbEl("div", "hb-why", why));
  if (f.detail) li.appendChild(hbEl("div", "hb-detail", f.detail));
  if (f.target) li.appendChild(hbEl("div", "hb-detail", "Points to: " + f.target));
  if (f.sha256) {
    const row = hbEl("div", "hb-sha");
    row.appendChild(hbEl("span", "hb-shak", "SHA-256"));
    row.appendChild(hbEl("code", "hb-shav", f.sha256));
    const cp = hbEl("button", "btn gh hb-copy", "Copy");
    cp.type = "button";
    cp.setAttribute("aria-label", "Copy SHA-256 of " + f.path);
    cp.onclick = () => copyText(f.sha256, (ok) => {
      cp.textContent = ok ? "Copied" : "Copy failed";
      clearTimeout(cp._hbReset);
      cp._hbReset = setTimeout(() => { cp.textContent = "Copy"; }, 1500);
    });
    row.appendChild(cp);
    li.appendChild(row);
  } else if (f.hashNote) {
    li.appendChild(hbEl("div", "hb-detail", f.hashNote));
  }
  return li;
}

function hbGroupRow(g, nav) {
  const li = hbEl("li", "hb-group");
  const d = hbEl("details", "hb-gd");
  const parts = [];
  for (const c of ["executable", "exec-script", "archive"]) if (g.counts[c] > 0) parts.push(g.counts[c] + " " + handbackClassText(c).toLowerCase());
  d.appendChild(icSet(hbEl("summary", "hb-gsum"), g.dir + " — " + g.files.length + " files (" + parts.join(", ") + ")"));
  const ul = hbEl("ul", "hb-list");
  for (const f of g.files) ul.appendChild(hbFileRow(f, nav));
  d.appendChild(ul);
  li.appendChild(d);
  return li;
}

// hbHostRow: one file the merge guard says host tools run by themselves. data-hf-path marks the row; the path
// is a button that opens the file in the viewer (#405); the path and the reason are text.
function hbHostRow(r, nav) {
  const li = hbEl("li", "hb-hf");
  li.dataset.hfPath = r.path;
  li.appendChild(hbPathCell(r.path, nav));
  li.appendChild(hbEl("div", "hb-why", r.reason));
  return li;
}

// hbHostPaint: the section's body for what the server answered (or for a failed request): the first 20
// rows, the rest behind a <details>, or the empty sentence, or the error sentence. An error is never
// painted as an empty list.
function hbHostPaint(box, hf, nav) {
  const m = hostFileRows(hf);
  if (m.error) { box.replaceChildren(hbEl("p", "hb-host-err", m.error)); return; }
  if (m.empty) { box.replaceChildren(hbEl("p", "hb-host-empty", m.empty)); return; }
  const kids = [];
  const ul = hbEl("ul", "hb-list");
  for (const r of m.shown) ul.appendChild(hbHostRow(r, nav));
  if (m.shown.length) kids.push(ul);
  if (m.moreText) {
    if (m.rest.length) {
      const d = hbEl("details", "hb-host-more");
      d.appendChild(hbEl("summary", "hb-gsum", m.moreText));
      const more = hbEl("ul", "hb-list");
      for (const r of m.rest) more.appendChild(hbHostRow(r, nav));
      d.appendChild(more);
      if (m.unlisted) d.appendChild(hbEl("p", "hb-host-cut", m.unlisted));
      kids.push(d);
    } else {
      // No row is listed to fold: the count in "and N more" is the cut rows, so one sentence says it.
      kids.push(hbEl("p", "hb-host-cut", m.unlisted));
    }
  }
  box.replaceChildren(...kids);
}

// hbEditedPaint: the "Scripts edited: N" section for what the review says a box only edited, placed right after the host-run
// body in the same section. Each path is the button that opens that file's diff. Nothing is painted when there is nothing
// to say; an error is its sentence, never a 0.
function hbEditedPaint(box, ed, nav) {
  const m = editedRows(ed);
  if (!m || !box.parentNode) return;
  const sec = hbEl("section", "hb-edited");
  sec.appendChild(hbEl("h4", "hb-host-h", EDITED_TITLE + (m.error ? "" : ": " + m.count)));
  sec.appendChild(hbEl("p", "hb-host-sub", EDITED_SUBLINE));
  if (m.error) {
    sec.appendChild(hbEl("p", "hb-host-err", m.error));
  } else {
    const row = (p) => {
      const li = hbEl("li", "hb-ed");
      li.dataset.edPath = p;
      li.appendChild(hbPathCell(p, nav));
      return li;
    };
    const ul = hbEl("ul", "hb-list");
    for (const p of m.shown) ul.appendChild(row(p));
    if (m.shown.length) sec.appendChild(ul);
    if (m.moreText) {
      if (m.rest.length) {
        const d = hbEl("details", "hb-host-more");
        d.appendChild(hbEl("summary", "hb-gsum", m.moreText));
        const more = hbEl("ul", "hb-list");
        for (const p of m.rest) more.appendChild(row(p));
        d.appendChild(more);
        if (m.unlisted) d.appendChild(hbEl("p", "hb-host-cut", m.unlisted));
        sec.appendChild(d);
      } else {
        sec.appendChild(hbEl("p", "hb-host-cut", m.unlisted));
      }
    }
  }
  const old = box.parentNode.querySelector ? box.parentNode.querySelector(".hb-edited") : null;
  if (old) old.remove();
  box.after(sec);
}

// HB_REVIEW_MS: how long the panel waits for one review. The server gives up after 20 s and says why in a sentence; waiting
// longer than that shows its sentence instead of a timeout of our own.
const HB_REVIEW_MS = 25000;

// hbHostLoad: fetch one review (GET /api/clone-review?...) and paint it into box. A request that fails is
// a sentence naming the failure. A section that left the page meanwhile is painted into the void. The answer's
// profile, branch, repo and base are kept in nav, for the rows (and the #346 flag rows) that open a file.
async function hbHostLoad(url, box, nav) {
  let hf;
  try {
    hf = await api(url, { signal: typeof deadlineSignal === "function" ? deadlineSignal(HB_REVIEW_MS) : undefined });
  } catch (e) {
    hf = { error: "Could not check the files that run on the host by themselves: " + ((e && e.message) || "unknown error") };
  }
  if (!hf || typeof hf !== "object") hf = { error: "Could not check the files that run on the host by themselves: no answer." };
  if (nav && hf.base) nav.q.base = String(hf.base);
  if (nav && typeof hf.repo === "string" && hf.repo) nav.q.of = hf.repo;
  if (nav && typeof hf.profile === "string" && hf.profile) nav.q.profile = hf.profile;
  if (nav && typeof hf.branch === "string" && hf.branch) nav.q.branch = hf.branch;
  hbHostPaint(box, hf, nav);
  hbEditedPaint(box, hf.edited, nav);
}

// hbHostSection: "Runs on the host by itself" for one branch, read from url. Shows "Checking…" until the
// list arrives.
function hbHostSection(url, nav, shared) {
  const sec = hbEl("section", "hb-host");
  // shared: the panel lists several branches and says the title and subline once for all of them.
  if (!shared) {
    sec.appendChild(hbEl("h4", "hb-host-h", HOSTFILE_TITLE));
    sec.appendChild(hbEl("p", "hb-host-sub", HOSTFILE_SUBLINE));
  }
  const box = hbEl("div", "hb-host-body");
  box.appendChild(hbEl("p", "hb-host-wait", "Checking…"));
  sec.appendChild(box);
  hbHostLoad(url, box, nav);
  return sec;
}

// HB_CHANGES_MS: how long the panel waits for one branch's changes: the server's 30 s plus a margin to read its sentence.
const HB_CHANGES_MS = 35000;

// hbChangeRows: a list of rows in the panel's usual shape: the first 20, the rest behind a <details> ("and N more").
function hbChangeRows(part, row) {
  const kids = [];
  const ul = hbEl("ul", "hb-list");
  for (const r of part.shown) ul.appendChild(row(r));
  if (part.shown.length) kids.push(ul);
  if (part.rest.length) {
    const d = hbEl("details", "hb-host-more");
    d.appendChild(hbEl("summary", "hb-gsum", part.moreText));
    const more = hbEl("ul", "hb-list");
    for (const r of part.rest) more.appendChild(row(r));
    d.appendChild(more);
    kids.push(d);
  }
  return kids;
}

// hbChangesPaint: the Changes section's body for what the server answered (or for a failed request). A subject and a path are
// text, with the viewer's marking of invisible and direction characters; a path is the button that opens that file's diff.
function hbChangesPaint(box, ch, nav) {
  const m = changesModel(ch);
  if (m.error) { box.replaceChildren(hbEl("p", "hb-host-err", m.error)); return; }
  const kids = [];
  const sub = (part, rowFn) => {
    kids.push(hbEl("h5", "hb-chg-h", part.head));
    if (part.empty) { kids.push(hbEl("p", "hb-chg-empty", part.empty)); return; }
    kids.push(...hbChangeRows(part, rowFn));
    if (part.cut) kids.push(hbEl("p", "hb-chg-cut", part.cut));
  };
  sub(m.commits, (c) => {
    const li = hbEl("li", "hb-commit");
    li.appendChild(hbEl("span", "hb-cid", c.id));
    li.appendChild(icSet(hbEl("span", "hb-csub"), c.subject));
    return li;
  });
  sub(m.files, (f) => {
    const li = hbEl("li", "hb-chg");
    li.appendChild(hbEl("span", "hb-chg-st", f.statusText));
    li.appendChild(hbPathCell(f.path, nav));
    return li;
  });
  box.replaceChildren(...kids);
}

// hbChangesLoad: fetch one branch's changes and paint them into box. A failed request is a sentence naming the failure. The answer's
// base is kept in nav for a file that opens before the host-run answer has come (that answer, when it has one, wins).
async function hbChangesLoad(url, box, nav) {
  let ch;
  try {
    ch = await api(url, { signal: typeof deadlineSignal === "function" ? deadlineSignal(HB_CHANGES_MS) : undefined });
  } catch (e) {
    ch = { error: "Could not list the changes: " + ((e && e.message) || "unknown error") };
  }
  if (!ch || typeof ch !== "object") ch = { error: "Could not list the changes: no answer." };
  if (nav && !nav.q.base && typeof ch.base === "string" && ch.base) nav.q.base = ch.base;
  hbChangesPaint(box, ch, nav);
}

// hbChangesSection: "Changes" for one branch: its commits and every changed file, first in the panel at a branch. Shows a loading
// line until the answer arrives.
function hbChangesSection(url, nav) {
  const sec = hbEl("section", "hb-changes");
  sec.appendChild(hbEl("h4", "hb-host-h", CHANGES_TITLE));
  const box = hbEl("div", "hb-chg-body");
  box.appendChild(hbEl("p", "hb-host-wait", "Loading the changes…"));
  sec.appendChild(box);
  hbChangesLoad(url, box, nav);
  return sec;
}

// hbIsBranchSel: a {profile, branch} selection (a came-home row with no hand-back record).
function hbIsBranchSel(sel) {
  return !!sel && typeof sel === "object" && !Array.isArray(sel) && typeof sel.profile === "string" && typeof sel.branch === "string" && sel.profile !== "" && sel.branch !== "";
}

// hbIsBranchesSel: a {profile, branches: [...]} selection: several branches of one profile (the phone row's line when more than
// one branch came home with host-run files and no flag).
function hbIsBranchesSel(sel) {
  return !!sel && typeof sel === "object" && !Array.isArray(sel) && typeof sel.profile === "string" && sel.profile !== "" &&
    Array.isArray(sel.branches) && sel.branches.length > 0 && sel.branches.every((b) => typeof b === "string" && b !== "");
}

// hbLead: the sentence that says what the panel lists, first in the body when it lists records or branches.
function hbLead() {
  return hbEl("p", "hb-lead", HANDBACK_LEAD);
}

// hbBranchSection: the panel's body for a branch that has no record: its host-run files only (there is
// no #346 list to show and nothing to mark reviewed). back: what "Back to review" reopens from one of its files
// (this branch alone unless the panel lists several). shared: the panel lists several branches and says the title, the
// subline and the footer once, so this section leaves them out.
function hbBranchSection(sel, back, shared) {
  const sec = hbEl("section", "hb-rec hb-branch");
  sec.appendChild(hbEl("h3", "hb-head", "box/" + sel.branch));
  const nav = { q: { profile: sel.profile, of: typeof sel.of === "string" ? sel.of : "", branch: sel.branch, base: "" }, back: back || { profile: sel.profile, branch: sel.branch } };
  const br = "&branch=" + encodeURIComponent(sel.branch);
  // The commits and files come first (#426), for the one-branch panel; the several-branch panel lists host-run files only.
  if (!shared) sec.appendChild(hbChangesSection("/api/clone-review/changes?profile=" + encodeURIComponent(sel.profile) + br, nav));
  sec.appendChild(hbHostSection("/api/clone-review?profile=" + encodeURIComponent(sel.profile) + br, nav, shared));
  if (!shared) sec.appendChild(hbEl("p", "hint hb-foot", HANDBACK_NOT_A_SCAN));
  return sec;
}

// hbRecord: one record as a section: what it is, its files, the footer, and Mark reviewed.
function hbRecord(r, onReviewed) {
  const sec = hbEl("section", "hb-rec");
  sec.dataset.id = r.id;
  const inPlace = r.kind === "in-place";
  sec.appendChild(hbEl("h3", "hb-head", inPlace ? (r.workspace || "A folder") : (r.branch || "A branch") + (r.clone_of ? " · copy of " + r.clone_of : "")));
  sec.appendChild(hbEl("p", "hb-window", handbackWindowText(r)));
  // A private copy's record also gets the guard's list, above the flags; a folder has no branch to ask about.
  // Its rows, and its #346 flag rows, open the file in the viewer; a folder's flags have no branch to diff.
  const nav = inPlace ? null : hbNavRecord(r);
  if (nav) sec.appendChild(hbHostSection("/api/clone-review?record=" + encodeURIComponent(r.id), nav));
  const rows = handbackRows(r);
  if (rows.length) {
    const ul = hbEl("ul", "hb-list");
    for (const row of rows) ul.appendChild(row.kind === "group" ? hbGroupRow(row, nav) : hbFileRow(row, nav));
    sec.appendChild(ul);
  } else if (r.truncated) {
    // Nothing was listed, but the scan did not finish: that is not "nothing flagged".
    sec.appendChild(hbEl("p", "hb-empty", "Not everything was checked."));
  } else {
    sec.appendChild(hbEl("p", "hb-empty", handbackEmptyText()));
  }
  for (const line of handbackFooter(r)) sec.appendChild(hbEl("p", "hint hb-foot", line));
  const act = hbEl("div", "hb-act");
  const btn = hbEl("button", "btn hb-reviewed", "Mark reviewed");
  btn.type = "button";
  btn.onclick = () => onReviewed(r, btn);
  act.appendChild(btn);
  sec.appendChild(act);
  return sec;
}

// handbackRender: the panel's body for these records. An empty list says so: with emptyText when the
// caller has a better sentence than the default one.
function handbackRender(records, emptyText) {
  const body = document.getElementById("hb-body");
  if (!body) return;
  handbackShownIds = records.map((r) => r.id);
  const seen = [];
  const onReviewed = (r, btn) => handbackMarkReviewed(r, btn, seen);
  const secs = records.map((r) => { const s = hbRecord(r, onReviewed); seen.push(s); return s; });
  if (!secs.length) body.replaceChildren(hbEl("p", "hb-empty", emptyText || handbackEmptyText()));
  else body.replaceChildren(hbLead(), ...secs);
}

// HB_NOT_RECORDED: the server's own sentence when it could not write the review row. It says everything, so it stands alone.
const HB_NOT_RECORDED = "Could not record the review, so the flags stay.";

// hbMarkErrorText: what a refused Mark reviewed says. The server's sentence (a 500) alone; any other failure behind a prefix.
function hbMarkErrorText(e) {
  const msg = (e && e.message) || "unknown error";
  if (e && e.status === 500 && msg === HB_NOT_RECORDED) return msg;
  return "Could not mark this reviewed: " + msg;
}

// handbackMarkReviewed: POST the revision of the record as the user saw it, then drop the section, repaint
// the entry and the profile badges. A 404 means the record is already gone (another tab reviewed it): the
// same outcome. A 409 means the record was scanned again since it was listed: it may hold files the user
// has not seen, so nothing was cleared; the list is read again and the user is told.
async function handbackMarkReviewed(r, btn, secs) {
  btn.disabled = true;
  setDialogError("handback-modal", "");
  try {
    await api("/api/handback/" + encodeURIComponent(r.id) + "/reviewed", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ revision: r.revision }),
    });
  } catch (e) {
    if (e && e.status === 409) { handbackReload(btn); return; }
    if (!e || e.status !== 404) {
      btn.disabled = false;
      setDialogError("handback-modal", hbMarkErrorText(e));
      return;
    }
  }
  const sec = secs.find((x) => x.dataset.id === r.id);
  if (sec) sec.remove();
  const body = document.getElementById("hb-body");
  if (body && !body.querySelector(".hb-rec")) body.replaceChildren(hbEl("p", "hb-empty", handbackEmptyText()));
  handbackRefresh();
  if (typeof refreshProfilesQuiet === "function") refreshProfilesQuiet();
}

// handbackReload: after a refused Mark reviewed, list the same records again (their files and revision are
// current now) and say why nothing was cleared. If the list cannot be read the old one stays on screen, so
// the button that was disabled for the request is given back with the error.
async function handbackReload(btn) {
  const seq = ++handbackPanelSeq;
  let records;
  try { records = await handbackFetch(); } catch (e) {
    if (btn) btn.disabled = false;
    if (seq !== handbackPanelSeq) return;
    setDialogError("handback-modal", "Could not load the list: " + ((e && e.message) || "unknown error"));
    return;
  }
  if (seq !== handbackPanelSeq) return;
  handbackRender(handbackSelect(records, handbackShownIds), handbackShownIds.length ? handbackAlreadyText() : undefined);
  handbackSetPending(records);
  setDialogError("handback-modal", handbackChangedText());
}

// openHandback(sel): the review panel. sel is a record id, an array of ids, a profile's {cloneOf} or
// {workspace}, a branch's {profile, branch} (its host-run files, no record needed), {profile, branches} (the same for several), or nothing for every
// pending record (handbackSelect).
async function openHandback(sel) {
  const body = document.getElementById("hb-body");
  if (!body) return;
  const seq = ++handbackPanelSeq;
  setDialogError("handback-modal", "");
  if (hbIsBranchSel(sel)) {
    // A branch with no record: its files that run on the host by themselves, read for that branch.
    handbackShownIds = [];
    body.replaceChildren(hbLead(), hbBranchSection(sel));
    openDialog("handback-modal");
    return;
  }
  if (hbIsBranchesSel(sel)) {
    // Several branches, none with a record (the phone row's host-run line): one section each, in this one panel.
    handbackShownIds = [];
    const back = { profile: sel.profile, branches: sel.branches.slice(), of: typeof sel.of === "string" ? sel.of : "" };
    const head = hbEl("section", "hb-host-intro");
    head.appendChild(hbEl("h4", "hb-host-h", HOSTFILE_TITLE));
    head.appendChild(hbEl("p", "hb-host-sub", HOSTFILE_SUBLINE));
    body.replaceChildren(hbLead(), head, ...sel.branches.map((b) => hbBranchSection({ profile: sel.profile, branch: b, of: back.of }, back, true)),
      hbEl("p", "hint hb-foot", HANDBACK_NOT_A_SCAN));
    openDialog("handback-modal");
    return;
  }
  body.replaceChildren(hbEl("p", "hb-empty", "Loading…"));
  openDialog("handback-modal");
  let records;
  try { records = await handbackFetch(); } catch (e) {
    if (seq !== handbackPanelSeq) return;
    body.replaceChildren();
    setDialogError("handback-modal", "Could not load the list: " + ((e && e.message) || "unknown error"));
    return;
  }
  if (seq !== handbackPanelSeq) return;
  // A link to records (a toast, a session row) that are no longer pending was acted on already; that is not
  // "nothing flagged". Selecting by profile, or everything, keeps the usual empty text.
  const byId = typeof sel === "string" || Array.isArray(sel);
  handbackRender(handbackSelect(records, sel), byId ? handbackAlreadyText() : undefined);
  handbackSetPending(records);
}

