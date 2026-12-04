"use strict";

// The read-only viewer's review mode (#405): one file of a box/<branch>, as the branch changed it, opened from the review panel
// or "What came home". The words, the answer-to-view decision and the small DOM pieces live here (pure or tiny, node-tested);
// viewer-tab.js owns the tab. Every string that came from the box (the path, a link target, the diff, a note) goes in with
// textContent only: file names are untrusted.
//
// Loaded as a classic script (shared globals, prefix rv). It needs viewerdiff.js's parseUnifiedDiff.

const RV_UNEXPECTED = "Could not read the file's changes: the answer was not one this page knows";
const RV_NO_TEXT = "This file's change has no text to show";

// rvHeaderText: the strip over the diff or card. `base` is the branch the changes are measured against; a header opened before the
// panel knew it (a flag row clicked while the host-run list was still loading) says so rather than guessing a name.
function rvHeaderText(q) {
  return "Changes on box/" + q.branch + " vs " + (q.base ? q.base : "its base branch");
}

// rvKey: the tab's identity: one tab per (branch, path). The profile and the record are not part of it: a flag row clicked before
// the host-run list had loaded has no profile yet, and the same file opened later must reuse that tab. JSON, so no choice of path
// can make two different files share a key.
function rvKey(q) {
  return "view:review:" + JSON.stringify([q.branch, q.path]);
}

// rvUrl: the read-only endpoint for this file (Task 2): by record, or by profile and branch.
function rvUrl(q) {
  const sel = q.record ? "record=" + encodeURIComponent(q.record) : "profile=" + encodeURIComponent(q.profile || "") + "&branch=" + encodeURIComponent(q.branch);
  return "/api/clone-review/file?" + sel + "&path=" + encodeURIComponent(q.path);
}

// rvBytes: "3 bytes", or "1.5 KB (1536 bytes)" from 1 KiB, the same units as upload.js's humanBytes, with the exact count kept.
function rvBytes(n) {
  if (typeof n !== "number" || !(n >= 0)) return "";
  if (n < 1024) return n + (n === 1 ? " byte" : " bytes");
  const unit = n >= (1 << 30) ? [1 << 30, " GB"] : n >= (1 << 20) ? [1 << 20, " MB"] : [1024, " KB"];
  return (n / unit[0]).toFixed(1) + unit[1] + " (" + n + " bytes)";
}

const RV_TYPE = { binary: "Binary file", symlink: "Symbolic link", gitlink: "Submodule pointer", deleted: "Deleted" };

// rvCard: what the card shows for a non-text answer: {title, rows: [[label, value, code?]], note}. Only the fields that are
// present are listed. A deleted file has no fields: it is gone from the branch.
function rvCard(d) {
  const kind = d && d.kind;
  const rows = [];
  if (kind === "deleted") return { kind, title: "Deleted in this branch", rows, note: "" };
  rows.push(["Type", RV_TYPE[kind] || String(kind)]);
  const size = rvBytes(d.size);
  if (size) rows.push(["Size", size]);
  if (typeof d.sha256 === "string" && d.sha256) rows.push(["SHA-256", d.sha256, true]);
  if (typeof d.exec === "boolean") rows.push(["Exec bit", d.exec ? "Set" : "Not set"]);
  if (typeof d.target === "string" && d.target) rows.push([kind === "gitlink" ? "Submodule commit" : "Link target", d.target, true]);
  return {
    kind,
    title: kind === "binary" ? "Binary file, no text diff to show" : kind === "symlink" ? "A symbolic link, no text diff to show" : "A submodule pointer, no text diff to show",
    rows,
    note: typeof d.note === "string" ? d.note : "",
  };
}

// rvOutcome(res): what the viewer shows for the answer of GET /api/clone-review/file. res = {ok, status, data} (fsRead's envelope).
// {view:"rows", rows, diff, truncated} | {view:"card", card} | {view:"msg", text, cls}. A failed request is a sentence naming it;
// the server's own text is never shown (a 404 only says "not found").
function rvOutcome(res) {
  const msg = (text, cls) => ({ view: "msg", text, cls: cls || "" });
  if (!res || !res.ok) {
    const s = res && res.status;
    if (!s) return msg("Could not reach the server", "err");
    if (s === 404) return msg("This file is not among the branch's changes, or the branch is gone", "err");
    if (s === 409) return msg("This profile is not a private copy, so there is no branch to read", "err");
    if (s === 503) return msg("Reading a box branch is unavailable here: git is missing", "err");
    return msg("Could not read the file's changes (HTTP " + s + ")", "err");
  }
  const d = res.data;
  if (!d || typeof d !== "object") return msg(RV_UNEXPECTED, "err");
  if (d.kind === "text") {
    const parse = typeof parseUnifiedDiff === "function" ? parseUnifiedDiff : require("./viewerdiff.js").parseUnifiedDiff;
    const diff = typeof d.diff === "string" ? d.diff : "";
    const rows = parse(diff);
    if (!rows.length) return msg(RV_NO_TEXT);
    return { view: "rows", rows, diff, truncated: d.truncated === true };
  }
  if (d.kind === "binary" || d.kind === "symlink" || d.kind === "gitlink" || d.kind === "deleted") return { view: "card", card: rvCard(d) };
  return msg(RV_UNEXPECTED, "err");
}

function rvEl(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

// rvCardNode: the metadata card. Labels are fixed words, values are the box's: text only.
function rvCardNode(card) {
  const wrap = rvEl("div", "rv-card");
  wrap.append(rvEl("div", "rv-card-title", card.title));
  if (card.rows.length) {
    const dl = rvEl("dl", "rv-facts");
    for (const [label, value, code] of card.rows) {
      const row = rvEl("div", "rv-fact");
      row.append(rvEl("dt", "rv-fact-k", label), rvEl("dd", "rv-fact-v" + (code ? " rv-code" : ""), value));
      dl.append(row);
    }
    wrap.append(dl);
  }
  if (card.note) wrap.append(rvEl("p", "rv-card-note", card.note));
  return wrap;
}

// rvMsgNode: one sentence under the header.
function rvMsgNode(text, cls) {
  return rvEl("div", "viewer-msg" + (cls ? " " + cls : ""), text);
}

// rvHeaderNode: the strip that says what the pane shows (and the banner when the server cut the diff short).
function rvHeaderNode(q, truncated) {
  const bar = rvEl("div", "vd-bar rv-bar");
  bar.append(rvEl("span", "vd-title", rvHeaderText(q)));
  if (truncated) bar.append(rvEl("span", "vd-trunc", "Diff cut at 2 MiB: only the start is shown"));
  return bar;
}

// buildReviewToolbar(viewer) -> {el, paint(), closeMenus()}: the review viewer's whole toolbar. A box branch's file has nothing to edit,
// copy from the host, download or follow, so the only control is the way back to the panel the click came from. The same
// shape as buildViewerToolbar's answer, so the tab's repaints and dispose need no special case.
function buildReviewToolbar(viewer) {
  const el = rvEl("div", "viewer-tools rv-tools");
  el.setAttribute("role", "toolbar");
  el.setAttribute("aria-label", "Review file actions");
  const q = viewer.review;
  if (q && q.back !== undefined && q.back !== null) {
    const b = rvEl("button", "vt-btn rv-back", "Back to review");
    b.type = "button";
    b.onclick = () => viewer.backToReview();
    el.append(b);
  }
  const path = rvEl("span", "viewer-path vt-path", viewer.path);
  const stat = rvEl("span", "vt-status");
  stat.setAttribute("role", "status");
  el.append(path, stat);
  const paint = () => {
    const st = viewer.statusText ? "· " + viewer.statusText : "";
    if (stat.textContent !== st) stat.textContent = st;
  };
  return { el, paint, closeMenus() {} };
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { rvHeaderText, rvKey, rvUrl, rvCard, rvOutcome, rvCardNode, rvMsgNode, rvHeaderNode, buildReviewToolbar };
}
