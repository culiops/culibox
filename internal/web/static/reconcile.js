"use strict";

// Keyed reconcile for the desktop session list. The list used to be rebuilt
// with replaceChildren every 3s poll, which detached every row — and removing a
// node drops keyboard focus inside it (a focused ⋯ lost focus every 3s).
// Instead: keep a row whose signature is unchanged, replace only a row whose
// signature moved, fix order with insertBefore only where it differs.
//
// Rows are keyed by data-sid. An open answer block (`li.peek`) is the row's next
// sibling, not a child, so it must move with its row. Anything else in the list
// — the "No sessions yet" placeholder, mobile group headers, a mobile card that
// has no signature — is purged or replaced.

function isPeekNode(n) {
  return !!(n && n.classList && n.classList.contains("peek"));
}

function peekAfterRow(n) {
  const x = n && n.nextElementSibling;
  return isPeekNode(x) ? x : null;
}

// reconcileRows makes `ul` show exactly `sessions`, in order. render(s) builds a
// fresh row; sigOf(s) is the string of everything that row renders. Returns a
// Map of session id -> its live row node.
function reconcileRows(ul, sessions, render, sigOf) {
  const list = Array.isArray(sessions) ? sessions : [];
  const want = new Set(list.map((s) => s.id));
  const have = new Map();

  // 1. Purge every node that is not a wanted, first-seen row. A peek survives
  //    only directly behind a kept row; one whose row was just removed (or that
  //    has no row before it) goes too.
  let prevKept = null;
  for (const n of Array.from(ul.children)) {
    if (isPeekNode(n)) {
      if (!prevKept) n.remove();
      prevKept = null;
      continue;
    }
    const sid = n.dataset && n.dataset.sid;
    if (sid && want.has(sid) && !have.has(sid)) {
      have.set(sid, n);
      prevKept = n;
      continue;
    }
    n.remove();
    prevKept = null;
  }

  // 2. Replace a row whose signature moved; create missing rows at the end
  //    (step 3 puts them in place). A replaced row's peek is dropped: its
  //    closures belong to the old node; app.js reopens it on the fresh one.
  for (const s of list) {
    const sig = String(sigOf(s));
    const old = have.get(s.id);
    if (old && old.dataset.sig === sig) continue;
    const fresh = render(s);
    fresh.dataset.sig = sig;
    if (old) {
      const pk = peekAfterRow(old);
      if (pk) pk.remove();
      ul.replaceChild(fresh, old);
    } else {
      ul.appendChild(fresh);
    }
    have.set(s.id, fresh);
  }

  // 3. Order. `cursor` is the first node not yet known to be in place; a row
  //    already at the cursor is never touched (never detached).
  let cursor = ul.firstElementChild;
  for (const s of list) {
    const row = have.get(s.id);
    const pk = peekAfterRow(row);
    if (row !== cursor) {
      ul.insertBefore(row, cursor);
      if (pk) ul.insertBefore(pk, cursor);
    }
    cursor = (pk || row).nextElementSibling;
  }
  return have;
}

// rowSig is the signature of everything a desktop row or needs-you card
// renders: the session's own fields plus page-local state (`local`) the row
// reads — a teardown in flight, whether this page holds the terminal, the
// context %, the tier label, a reply in flight, a terminal parked because
// another tab took the session (the row then reads "open in another tab"), and
// a nested shell's "shell N" label (which moves when a sibling appears or goes), and
// the row's kind icon (which appears when the profile list lands), and whether it is the phone's row.
// A field the row does not render must NOT be here, or the row re-renders (and
// drops focus) for nothing.
// The row's attention (blocked / finished turn / finished turn with a background
// task, attentionClass) is derived from exited, activity, need, background and
// aws_connections, which the sig already lists.
function rowSig(s, local) {
  const v = s || {};
  const l = local || {};
  return JSON.stringify([
    v.id, v.parent_id || "", l.shellLabel || "", v.name || "", v.agent || "", v.cwd || "", v.runtime || "",
    v.activity || "", v.reattach === "failed", v.need || "", v.saved_token || "", v.login_refused || "", JSON.stringify(v.login_other || null), v.ask || "", v.ask_full || "", v.summary || "",
    !!v.replyable, !!v.attached, !!v.claude, !!v.exited, !!v.background,
    // A session stopped by a restart: the word (stopped / reopening), the hover help or the failed-reopen text, and the
    // menu (restart_blocked drops Restart, agent_update adds one; the menu opens with the record captured at paint time).
    !!v.stopped, !!v.reopening, v.reopen_error || "", v.reopen_at ? (typeof opensAtWords === "function" ? opensAtWords : require("./activity.js").opensAtWords)(v.reopen_at, Date.now()) : "", v.reopen_session_id || "", v.restart_blocked || "", v.agent_update || "",
    !!l.killing, !!l.heldHere, !!l.takenOver, typeof l.pct === "number" ? l.pct : null,
    // The kind icon (deskRowKind): null until the profile list lands, then the terminal or the Claude mark.
    l.kind ? l.kind.kind + ":" + l.kind.title : "",
    l.boxRuntime || "", !!l.replies, !!l.sending, !!l.expanded, !!l.answering, !!l.elev,
    // The AWS chip (label, prod, the amber write state) and the SSO card's text
    // read the binding; elevated_until appears and goes with a grant and a drop.
    l.sso || "", v.aws ? JSON.stringify(v.aws) : "",
    // Named connections: the chip (count, prod, write) and the SSO text read them.
    JSON.stringify(v.aws_connections),
    // The CPU and memory line and its warnings (resRowSig, resline.js).
    l.res || "",
    // The phone's row (the account chip, the action sheet, the guard warning alone) is not the desktop's: crossing the
    // breakpoint rebuilds every row. The account chip reads the session's account.
    // Read through acctCanonical: the badge of a combined account's old name goes once the account list says so.
    !!l.phone, typeof acctCanonical === "function" ? acctCanonical(v.account || "") : v.account || "",
    // The last return: its flagged and host-run notes make the row's hand-back lines (#346, #405) and it is replaced whole at
    // each return, so its time says when they may have changed.
    v.return && v.return.at ? String(v.return.at) : "",
    // The unread mark and the state's age (rowseen.js). The phone's row draws neither.
    !!l.unread, l.phone ? "" : v.state_since || "",
  ]);
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { reconcileRows, rowSig };
}
