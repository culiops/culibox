"use strict";

// The words and shapes of the "Flagged for your review" panel, its toasts and its
// badges (#346). Pure: no DOM, no globals read, so every surface says the same
// thing from one place. Every string that began in a box (paths, symlink targets,
// details, branch names, the truncated sentence) comes back as plain text:
// callers set textContent, never innerHTML.
//
// This is a pointer to files worth a look, not a verdict. No string here says a
// folder is clean, safe or free of threats: not finding something is not proof.
// Every top-level name carries a handback prefix (the page scripts share one scope).

const HANDBACK_TITLE = "Flagged for your review";
const HANDBACK_NOT_A_SCAN = "This is not a malware scan.";
const HANDBACK_IN_PLACE_LINE = "These files have been on the host since the agent wrote them.";
const HANDBACK_CUT_SHORT = "Not everything was checked — open the review";
// Said once on a record whose folder is on a disk that sets the exec bit on everything (NTFS, exFAT, a network share):
// the daemon then holds back the flags the bit alone would raise (#423).
const HANDBACK_EXEC_ALL_LINE = "This folder was checked on a disk that gives every file the exec bit, where the bit does not say what can run. Text files with no #! line can be missing from this list. Programs, archives and #! scripts are still flagged.";
const HANDBACK_ALREADY = "Already marked reviewed.";
const HANDBACK_CHANGED = "This list changed since you opened it. Review it, then mark reviewed again.";
// More than this many weaker flags in one directory collapse into one group row.
const HANDBACK_GROUP_OVER = 20;
// The classes that are never grouped: each is a reason to look at that one file.
const HANDBACK_STRONG = ["extension-mismatch", "setuid-setgid", "symlink-outside"];
const HANDBACK_GROUPED = ["executable", "exec-script", "archive"];

const HANDBACK_CLASS_TEXT = {
  "extension-mismatch": "Content does not match its extension",
  "executable": "Executable program",
  "exec-script": "Script with the exec bit set",
  "archive": "Archive",
  "setuid-setgid": "Set-user-ID or set-group-ID bit",
  "symlink-outside": "Symlink pointing outside the folder",
};

// What the panel says it lists, once, above the first record or branch (#420).
const HANDBACK_LEAD = "Files a box brought back that can run as a program or are not what their name says. Open one to see its change.";

// Why a file is listed: one line per class, shown above the class name on its row (#420).
const HANDBACK_REASON = {
  "extension-mismatch": "Its content is not what its name says.",
  "setuid-setgid": "It runs with its owner's rights, not yours.",
  "symlink-outside": "It points outside the repo.",
  "executable": "A compiled program.",
  "exec-script": "A script with the exec bit: it can run as a program.",
  "archive": "An archive: CuliBox does not look inside it.",
};
// The order a row's classes are judged in: the first one present gives the row its reason.
const HANDBACK_REASON_RANK = ["extension-mismatch", "setuid-setgid", "symlink-outside", "executable", "exec-script", "archive"];

// handbackReasonText: the reason of the strongest class in the list, "" when none is known (a newer daemon's class).
function handbackReasonText(classes) {
  const have = Array.isArray(classes) ? classes : [];
  for (const c of HANDBACK_REASON_RANK) if (have.includes(c)) return HANDBACK_REASON[c];
  return "";
}

// handbackClassText: what one flag class means, in words. An unknown class (a
// newer daemon) comes back as it is.
function handbackClassText(c) {
  const k = String(c == null ? "" : c);
  return Object.prototype.hasOwnProperty.call(HANDBACK_CLASS_TEXT, k) ? HANDBACK_CLASS_TEXT[k] : k;
}

// handbackCountText: "" for none, else "N file(s) flagged for your review".
function handbackCountText(n) {
  if (typeof n !== "number" || !(n > 0)) return "";
  return n === 1 ? "1 file flagged for your review" : n + " files flagged for your review";
}

function handbackEmptyText() {
  return "Nothing flagged. " + HANDBACK_NOT_A_SCAN;
}

// handbackAlreadyText: a link that points at records the user has since marked
// reviewed (a stale toast, another tab).
function handbackAlreadyText() {
  return HANDBACK_ALREADY;
}

// handbackChangedText: Mark reviewed was refused because the record changed after
// the user opened it.
function handbackChangedText() {
  return HANDBACK_CHANGED;
}

// handbackWindowText: what the listed files are.
function handbackWindowText(record) {
  const r = record || {};
  if (r.kind === "in-place") return "Files created or changed while the session ran.";
  return "Files on " + (r.branch ? "branch " + r.branch : "a branch") + " that the box handed back.";
}

// handbackFooter: the lines under the list. The scan disclaimer always; the
// in-place line for a folder; the exec-bit line when the daemon held flags back
// for it; the cut-short sentence when the scan did not finish.
function handbackFooter(record) {
  const r = record || {};
  const out = [HANDBACK_NOT_A_SCAN];
  if (r.kind === "in-place") out.push(HANDBACK_IN_PLACE_LINE);
  if (r.exec_all === true) out.push(HANDBACK_EXEC_ALL_LINE);
  if (typeof r.truncated === "string" && r.truncated !== "") out.push(r.truncated);
  return out;
}

function handbackDirOf(path) {
  const p = String(path == null ? "" : path);
  const i = p.lastIndexOf("/");
  return i < 0 ? "." : i === 0 ? "/" : p.slice(0, i);
}

function handbackFileRow(f) {
  const row = {
    kind: "file",
    path: String(f.path == null ? "" : f.path),
    classes: Array.isArray(f.classes) ? f.classes.map(String) : [],
    detail: String(f.detail == null ? "" : f.detail),
    sha256: String(f.sha256 == null ? "" : f.sha256),
    hashNote: String(f.hash_note == null ? "" : f.hash_note),
    target: String(f.target == null ? "" : f.target),
  };
  // no_shebang: a script only by its exec bit, with no "#!" line (#423). The daemon marks it.
  if (f.no_shebang === true) row.noShebang = true;
  return row;
}

// handbackRows: a record's flags as panel rows. A flag with an extension
// mismatch, a set-id bit or an outside symlink is always its own row and comes
// first. The rest keep their order, except that a directory with more than 20 of
// them becomes one group row (at the place of its first file) with a count per
// class, so a node_modules does not bury the file that matters. Files with no
// "#!" line are counted and grouped apart (#423): a disk that gives every file the
// exec bit makes many of them, and they must not fold a program or a "#!" script
// out of sight.
function handbackRows(record) {
  const flags = record && Array.isArray(record.flags) ? record.flags.filter((f) => f && typeof f === "object") : [];
  const strong = [];
  const weak = [];
  for (const f of flags) {
    const row = handbackFileRow(f);
    (row.classes.some((c) => HANDBACK_STRONG.includes(c)) ? strong : weak).push(row);
  }
  // A folder's name per kind: the kind is one character and comes first, so no path can pass for the other kind.
  const keyOf = (row) => (row.noShebang ? "n" : "r") + handbackDirOf(row.path);
  const perKey = new Map();
  for (const row of weak) perKey.set(keyOf(row), (perKey.get(keyOf(row)) || 0) + 1);
  const rows = strong.slice();
  const groups = new Map();
  for (const row of weak) {
    const k = keyOf(row);
    if (perKey.get(k) <= HANDBACK_GROUP_OVER) { rows.push(row); continue; }
    let g = groups.get(k);
    if (!g) {
      g = { kind: "group", dir: handbackDirOf(row.path), counts: { executable: 0, "exec-script": 0, archive: 0 }, files: [] };
      if (row.noShebang) g.noShebang = true;
      groups.set(k, g);
      rows.push(g);
    }
    g.files.push(row);
    for (const c of HANDBACK_GROUPED) if (row.classes.includes(c)) g.counts[c]++;
  }
  return rows;
}

// handbackGroupText: one group row's summary line.
function handbackGroupText(g) {
  const head = g.dir + " — " + g.files.length + " files";
  if (g.noShebang) return head + " with the exec bit and no #! line";
  const parts = [];
  for (const c of HANDBACK_GROUPED) if (g.counts[c] > 0) parts.push(g.counts[c] + " " + handbackClassText(c).toLowerCase());
  return head + " (" + parts.join(", ") + ")";
}

// --- the guard's list: files host tools run by themselves (#405) ---------------------------------
// The server (GET /api/clone-review) lists the files of a box branch that the merge guard treats as
// "host tools load or run these by themselves". Like everything here it is a pointer to files worth a
// look, not a verdict: an empty list says what was found, and an error is a sentence, never an empty list.

const HOSTFILE_TITLE = "Runs on the host by itself";
const HOSTFILE_SUBLINE = "Host tools load or run these without asking. Open each and check it.";
const HOSTFILE_EMPTY = "None found in this branch's changes.";
const HOSTFILE_FALLBACK = "Host tools load or run it by themselves";
// The panel shows this many rows, then the rest behind a <details>.
const HOSTFILE_SHOW = 20;

// The kind enum of internal/clone (Go) as the reason a row gives.
const HOSTFILE_KIND_TEXT = {
  "submodule": "Submodule pointer: git can fetch other code",
  "agent": "Agent instructions or settings (Claude Code and others)",
  "mcp": "MCP server config: starts programs",
  "env": "Environment file a shell tool loads in this folder",
  "mise": "mise config: can run tasks and hooks",
  "hooks": "Git hook manager config or hook",
  "package": "Package manager config: runs what it names",
  "editor": "Editor or dev container config: can run tasks",
  "git": "Git attributes, ignore rules or config",
  "import": "A file CLAUDE.md imports",
  "named": "A file a host tool's settings name",
  "link": "A file a protected name links to: host tools load it through the link",
  "ignored": "Matches your ignore rules (folders host tools load from)",
  "tools": "A file in a folder your boxes run programs from",
};

// hostFileKindText: what one kind means, in words. A kind this script does not know (a newer daemon) gets the fallback.
function hostFileKindText(k) {
  return typeof k === "string" && Object.prototype.hasOwnProperty.call(HOSTFILE_KIND_TEXT, k) ? HOSTFILE_KIND_TEXT[k] : HOSTFILE_FALLBACK;
}

// hostFileRows: the section's body from {rows:[{path,kind}], more, error?}.
// shown: the first 20 rows as {path, kind, reason}; rest: the others (folded behind "and N more");
// moreText: that fold's summary ("" when there is none), counting the rows the server cut at its own cap;
// unlisted: the sentence for those cut rows, which cannot be opened here ("" when none);
// error: the server's sentence, in which case no row is shown (an unreadable list is not an empty one);
// empty: the exact "none found" sentence when the list is empty and no error was named.
function hostFileRows(hf) {
  const v = hf && typeof hf === "object" ? hf : {};
  const error = typeof v.error === "string" ? v.error : "";
  const out = { shown: [], rest: [], moreText: "", unlisted: "", error, empty: "" };
  if (error) return out;
  const all = (Array.isArray(v.rows) ? v.rows : [])
    .filter((r) => r && typeof r === "object" && typeof r.path === "string" && r.path !== "")
    .map((r) => ({ path: r.path, kind: typeof r.kind === "string" ? r.kind : "", reason: hostFileKindText(r.kind) }));
  const cut = typeof v.more === "number" && v.more > 0 ? Math.floor(v.more) : 0;
  out.shown = all.slice(0, HOSTFILE_SHOW);
  out.rest = all.slice(HOSTFILE_SHOW);
  if (out.rest.length + cut > 0) out.moreText = "and " + (out.rest.length + cut) + " more";
  if (cut > 0) out.unlisted = cut + (cut === 1 ? " more is" : " more are") + " not listed here.";
  if (!all.length && !cut) out.empty = HOSTFILE_EMPTY;
  return out;
}

// --- what a branch changes (#426) ----------------------------------------------------------------
// The server (GET /api/clone-review/changes) lists the commits of base..box/<b> (newest first, at most 200) and every changed
// file (at most 2000), each list with a cut flag. Subjects are sanitized text and paths are raw: both reach the page as text.

const CHANGES_TITLE = "Changes";
const CHANGES_SHOW = 20;
const CHANGES_STATUS_TEXT = { A: "added", M: "modified", D: "deleted", T: "type changed" };

// changesStatusText: one status letter in words. A letter this script does not know (a newer daemon) is "changed".
function changesStatusText(s) {
  return typeof s === "string" && Object.prototype.hasOwnProperty.call(CHANGES_STATUS_TEXT, s) ? CHANGES_STATUS_TEXT[s] : "changed";
}

function changesPlural(n, one, many) {
  return n + (n === 1 ? one : many);
}

// changesModel: the section's body from the answer. error: the server's sentence or one of ours (never an empty list);
// commits / files: {head, shown, rest, moreText, cut, empty}: the heading with the count, the first 20 rows, the others (folded
// behind moreText), the sentence for a cut list and the sentence for an empty one ("" unless it is empty). A commit row is
// {id (8 characters), subject}; a file row is {path, status (the letter), statusText}.
function changesModel(ch) {
  const v = ch && typeof ch === "object" ? ch : {};
  const base = typeof v.base === "string" && v.base ? v.base : "the base branch";
  const error = typeof v.error === "string" ? v.error : "";
  const out = { base, error, commits: null, files: null };
  if (error) return out;
  const commits = (Array.isArray(v.commits) ? v.commits : [])
    .filter((c) => c && typeof c === "object" && typeof c.id === "string" && c.id !== "")
    .map((c) => ({ id: c.id.slice(0, 8), subject: typeof c.subject === "string" ? c.subject : "" }));
  const files = (Array.isArray(v.files) ? v.files : [])
    .filter((f) => f && typeof f === "object" && typeof f.path === "string" && f.path !== "")
    .map((f) => ({ path: f.path, status: typeof f.status === "string" ? f.status : "", statusText: changesStatusText(f.status) }));
  const part = (rows, head, cutText, emptyText, isCut) => ({
    head, shown: rows.slice(0, CHANGES_SHOW), rest: rows.slice(CHANGES_SHOW),
    moreText: rows.length > CHANGES_SHOW ? "and " + (rows.length - CHANGES_SHOW) + " more" : "",
    cut: isCut ? cutText : "", empty: rows.length ? "" : emptyText,
  });
  out.commits = part(commits, changesPlural(commits.length, " commit", " commits") + " not on " + base,
    "The newest " + changesPlural(commits.length, " commit", " commits") + (commits.length === 1 ? " is" : " are") + " listed; more are not.", "No commits that are not on " + base + ".", v.commits_cut === true);
  out.files = part(files, changesPlural(files.length, " file", " files") + " changed",
    "The first " + changesPlural(files.length, " file", " files") + (files.length === 1 ? " is" : " are") + " listed; more are not.", "No changed files.", v.files_cut === true);
  return out;
}

// --- scripts a box only edited (#420) ------------------------------------------------------------
// Scripts main already has that the box changed without making them new or executable are not flags; the review lists them
// here so the user can still open each one's change. The server sends {rows: [path], count, error?}: rows are raw paths (at most
// 200), count is the full number.

const EDITED_TITLE = "Scripts edited";
const EDITED_SUBLINE = "Scripts and other files with the exec bit that main already has and the box only changed. They are not flagged. Open one to see its change.";

// editedRows: the section's body from a review's `edited`. null when there is nothing to say (absent, or none and no error).
// count: the full number; shown: the first 20 paths; rest: the others, folded behind moreText ("and N more", counting the
// ones the server cut); unlisted: the sentence for those cut ones, which cannot be opened here; error: the server's sentence
// (an unreadable list is never painted as 0).
function editedRows(ed) {
  if (!ed || typeof ed !== "object") return null;
  const error = typeof ed.error === "string" ? ed.error : "";
  const all = (Array.isArray(ed.rows) ? ed.rows : []).filter((p) => typeof p === "string" && p !== "");
  const count = Math.max(typeof ed.count === "number" && ed.count > 0 ? Math.floor(ed.count) : 0, all.length);
  if (!error && count === 0) return null;
  const out = { count, shown: [], rest: [], moreText: "", unlisted: "", error };
  if (error) return out;
  out.shown = all.slice(0, HOSTFILE_SHOW);
  out.rest = all.slice(HOSTFILE_SHOW);
  if (count > out.shown.length) out.moreText = "and " + (count - out.shown.length) + " more";
  const cut = count - all.length;
  if (cut > 0) out.unlisted = cut + (cut === 1 ? " more is" : " more are") + " not listed here.";
  return out;
}

// A note is the small summary a session or a return carries: {id, count,
// truncated?}. It matters when it flagged something or when its scan was cut
// short (a count of 0 then is not "nothing flagged").
function handbackNoteMatters(n) {
  return !!n && typeof n === "object" && typeof n.id === "string" && ((n.count > 0) || n.truncated === true);
}

function handbackNoteIds(notes) {
  return (Array.isArray(notes) ? notes : []).filter(handbackNoteMatters).map((n) => n.id);
}

// handbackNoteText: the toast words for some notes: the files flagged, the fact
// that not everything was checked, or both. "" when there is nothing to say.
function handbackNoteText(notes) {
  const list = (Array.isArray(notes) ? notes : []).filter(handbackNoteMatters);
  const count = list.reduce((a, n) => a + (n.count > 0 ? n.count : 0), 0);
  const cut = list.some((n) => n.truncated === true);
  if (count > 0) return handbackCountText(count) + (cut ? " · not everything was checked" : "");
  return cut ? HANDBACK_CUT_SHORT : "";
}

// handbackPending: the records that still need a look: files flagged, or a scan
// that was cut short (the server's own rule; kept here so a stale list is safe).
function handbackPending(records) {
  return (Array.isArray(records) ? records : []).filter((r) => r && typeof r === "object" &&
    ((Array.isArray(r.flags) && r.flags.length > 0) || (typeof r.truncated === "string" && r.truncated !== "")));
}

// handbackSidebarText: the sidebar entry, shown only while something is pending, in the words every place says
// (handbackCountText, #424). N is the files flagged; when only cut-short scans are pending (no files at all) it says so
// (HANDBACK_CUT_SHORT) rather than count records as files.
function handbackSidebarText(records) {
  const pending = handbackPending(records);
  if (!pending.length) return "";
  const files = pending.reduce((a, r) => a + (Array.isArray(r.flags) ? r.flags.length : 0), 0);
  return files > 0 ? handbackCountText(files) : HANDBACK_CUT_SHORT;
}

// handbackKeptText: the flagged part of Came home's "kept" sentence ("1 has files flagged for review"): one source for that
// wording (#424). The checked-out part and the rest of the sentence stay in camehome.js.
function handbackKeptText(n) {
  return n + (n === 1 ? " has" : " have") + " files flagged for review";
}

// handbackSelect: which records a surface opens. undefined = every pending one;
// a record id; an array of ids; {cloneOf} or {workspace} for a profile (a profile
// that matches nothing, e.g. through a symlinked folder, falls back to everything
// pending rather than an empty panel).
function handbackSelect(records, sel) {
  const all = handbackPending(records);
  if (sel == null) return all;
  if (typeof sel === "string") return all.filter((r) => r.id === sel);
  if (Array.isArray(sel)) return all.filter((r) => sel.includes(r.id));
  let got = [];
  if (typeof sel.cloneOf === "string" && sel.cloneOf !== "") got = all.filter((r) => r.clone_of === sel.cloneOf);
  else if (typeof sel.workspace === "string" && sel.workspace !== "") got = all.filter((r) => r.workspace === sel.workspace);
  return got.length ? got : all;
}

// handbackProfileSel: the selection a profile's badge opens: its private copy's original, else its folder.
function handbackProfileSel(p) {
  const v = p || {};
  if (typeof v.clone_of === "string" && v.clone_of !== "") return { cloneOf: v.clone_of };
  if (typeof v.default_cwd === "string" && v.default_cwd !== "") return { workspace: v.default_cwd };
  return undefined;
}

// handbackSessionNotes: the notes a session carries: its in-place scan and the
// branches its last return flagged.
function handbackSessionNotes(s) {
  if (!s || typeof s !== "object") return [];
  const out = [];
  if (s.handback) out.push(s.handback);
  if (s.return && Array.isArray(s.return.flagged)) out.push(...s.return.flagged);
  return out.filter(handbackNoteMatters);
}

// handbackSessionText: the row's line. pendingIds (an array or Set of record ids
// still pending, once the list has loaded) hides notes already reviewed; leave
// it out before the list is known.
function handbackSessionText(s, pendingIds) {
  let notes = handbackSessionNotes(s);
  if (pendingIds) {
    const has = (id) => (pendingIds instanceof Set ? pendingIds.has(id) : Array.isArray(pendingIds) && pendingIds.includes(id));
    notes = notes.filter((n) => has(n.id));
  }
  return handbackNoteText(notes);
}

function handbackNoteSig(s, n) {
  return "hb:" + s.id + ":" + n.id + ":" + (n.count > 0 ? n.count : 0) + ":" + (n.truncated === true ? "cut" : "");
}

// handbackNews: a toast for each in-place scan that flagged something (or could
// not finish) and is not in seen yet. Like returnNews: seen is null before the
// first poll, which only seeds; seen comes back pruned to the notes still listed.
// A clone's flagged branches ride on its return and toast through returnNews.
function handbackNews(seen, sessions) {
  const list = (Array.isArray(sessions) ? sessions : []).filter((s) => s && typeof s === "object" && s.id);
  const now = [];
  const fresh = [];
  for (const s of list) {
    if (!handbackNoteMatters(s.handback)) continue;
    const sig = handbackNoteSig(s, s.handback);
    now.push(sig);
    fresh.push({ sig, s });
  }
  if (!Array.isArray(seen)) return { toasts: [], seen: now };
  const known = new Set(seen);
  const toasts = [];
  for (const f of fresh) {
    if (known.has(f.sig)) continue;
    const text = handbackNoteText([f.s.handback]);
    if (text) toasts.push({ text: (f.s.agent || f.s.name || f.s.id) + ": " + text, ids: [f.s.handback.id] });
  }
  return { toasts, seen: now };
}

// hostRunCountText: the line for the files host tools run by themselves, in the words What came home and the phone row use:
// the title and a number, ", not all checked" where some list could not be made and "not checked" where none could (#424).
function hostRunCountText(total, failed) {
  let text = HOSTFILE_TITLE + ": ";
  if (!failed) text += total;
  else text += total > 0 ? total + ", not all checked" : "not checked";
  return text;
}

// handbackHostRunModel: the phone's session-row line for a branch that came home with files host tools run by
// themselves and no flagged note (#405). null, or {text, sel}: text uses the words What came home uses ("Runs on the
// host by itself: N"), with "not checked" / ", not all checked" where a list could not be made; sel is what
// openHandback takes: {profile, branch, of} for one branch, {profile, branches, of} for several. A branch whose
// flagged note exists is left to the flagged line, which opens a panel that lists those files too. Branch names come
// from a box: they only ever travel as data in sel; the text holds fixed words and a number.
function handbackHostRunModel(s) {
  const r = s && typeof s === "object" && s.return && typeof s.return === "object" ? s.return : null;
  if (!r || !Array.isArray(r.host_run)) return null;
  const bare = (b) => String(b).replace(/^box\//, "");
  const flagged = new Set((Array.isArray(r.flagged) ? r.flagged : [])
    .filter((n) => n && typeof n === "object" && typeof n.branch === "string").map((n) => bare(n.branch)));
  const branches = [];
  let total = 0;
  let failed = false;
  for (const n of r.host_run) {
    if (!n || typeof n !== "object" || typeof n.branch !== "string") continue;
    const b = bare(n.branch);
    const count = typeof n.count === "number" && n.count > 0 ? Math.floor(n.count) : 0;
    const fail = n.failed === true;
    if (b === "" || flagged.has(b) || (count === 0 && !fail) || branches.includes(b)) continue;
    branches.push(b);
    total += count;
    if (fail) failed = true;
  }
  const profile = (typeof r.profile === "string" && r.profile) || (typeof s.agent === "string" ? s.agent : "");
  if (!branches.length || profile === "") return null;
  const of = typeof s.clone_of === "string" ? s.clone_of : "";
  const text = hostRunCountText(total, failed);
  const sel = branches.length === 1 ? { profile, branch: branches[0], of } : { profile, branches, of };
  return { text, sel };
}

// handbackDue: whether the pending list is due a refresh: never fetched, or the
// last fetch is older than minMs. Keeps the sidebar entry on the sessions poll's
// beat without a request every three seconds.
function handbackDue(lastAt, now, minMs) {
  return !(lastAt > 0) || now - lastAt >= minMs;
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { CHANGES_TITLE, CHANGES_SHOW, changesStatusText, changesModel, HANDBACK_LEAD, HANDBACK_CUT_SHORT, HANDBACK_REASON, handbackReasonText, EDITED_TITLE, EDITED_SUBLINE, editedRows, HOSTFILE_TITLE, HOSTFILE_SUBLINE, HOSTFILE_EMPTY, HOSTFILE_KIND_TEXT, hostFileKindText, hostFileRows, HANDBACK_TITLE, HANDBACK_GROUP_OVER, handbackClassText, handbackCountText, handbackEmptyText, handbackAlreadyText, handbackChangedText, handbackWindowText, handbackFooter, handbackRows, handbackGroupText, handbackNoteIds, handbackNoteText, handbackPending, handbackSidebarText, handbackKeptText, hostRunCountText, handbackSelect, handbackProfileSel, handbackSessionNotes, handbackSessionText, handbackNews, handbackDue, handbackHostRunModel };
}
