"use strict";

// activityClass maps a session's server-computed activity to a dot class and a
// hover title. Unknown/missing (an older payload, or a state we don't model yet)
// is muted, never a thrown error — the dot must degrade, not break the row.
//
// why is the optional reason a session reads "waiting" without the agent
// waiting for input (tabNeedWhy in attention.js): "sso" labels the dot "AWS
// sign-in needed" ("store": "Store locked", "login": "Claude login needed") so a working agent is not described as waiting for input.
// "gave-up" (detachedWhy below) is a detached session the server no longer reattaches by itself: not "reconnecting".
function activityClass(activity, why) {
  if (activity === "waiting" && why === "sso") return { cls: "dot waiting", title: "AWS sign-in needed" };
  if (activity === "waiting" && why === "store") return { cls: "dot waiting", title: "Store locked" };
  if (activity === "waiting" && why === "login") return { cls: "dot waiting", title: "Claude login needed" };
  switch (activity) {
    case "working":  return { cls: "dot working",  title: "working" };
    case "waiting":  return { cls: "dot waiting",  title: "waiting for input" };
    case "idle":     return { cls: "dot idle",     title: "idle" };
    case "crashed":  return { cls: "dot crashed",  title: "crashed" };
    case "done":     return { cls: "dot done",     title: "exited" };
    case "detached": return { cls: "dot detached", title: why === "gave-up" ? "detached" : "reconnecting" };
    default:         return { cls: "dot unknown",  title: "" };
  }
}

// reattachGaveUp: the server lost this session's terminal, tried to attach again by itself and stopped trying; the agent
// still runs (#484). A detached session without a `reattach` field (an older payload) is still being tried.
function reattachGaveUp(s) {
  return !!s && (s.status === "detached" || s.activity === "detached") && s.reattach === "failed";
}

// detachedWhy: the reason activityClass takes for such a session, "" for any other.
function detachedWhy(s) { return reattachGaveUp(s) ? "gave-up" : ""; }

// sessionConn: what an open terminal needs from its session's record (no record: the session is gone, status null).
// Its two readers are sessionRecord (app.js, one fresh list) and the session poll, so the two cannot read it differently.
// attached: some page is viewing it.
function sessionConn(s) {
  if (!s) return { status: null, restartBlocked: false, gaveUp: false, attached: false };
  return { status: s.status, restartBlocked: !!s.restart_blocked, gaveUp: reattachGaveUp(s), attached: s.attached === true };
}

// connStateLabel: the one wording for a session's connection state, on the
// desktop sidebar row and its dot tooltip (F55). "detached" is a session the
// daemon has lost hold of ("reconnecting" alone, the phone's dot title above, left
// out that it is the daemon side); "taken-over" is a session whose terminal in
// this browser another tab or window took over; "offline" is the page having
// lost the server (Plan 7 draws it; it sits in the map so the three share one
// vocabulary). Anything else has no connection word: "". The phone's dot titles
// in activityClass are NOT these and stay as they are. Plan 7 reuses this map on
// its pane bars. "ended" and "crashed" are the row's words for an exited / crashed session (M8.6c).
// "gave-up" is the row of a session the server stopped reattaching (reattachGaveUp); "gave-up-pane" and
// "reattach-failed" (the person's own attempt did not work) are the pane's line for it, on both widths.
function connStateLabel(state) {
  switch (state) {
    case "detached":   return "detached \u00b7 reconnecting";
    case "gave-up":         return "detached \u00b7 open it to reattach";
    case "gave-up-pane":    return "detached \u00b7 the agent is still running";
    case "reattach-failed": return "could not reattach \u00b7 the agent is still running";
    case "taken-over": return "open in another tab";
    case "offline":    return "offline";
    case "ended":      return "ended";
    case "crashed":    return "crashed";
    case "stopped":    return "stopped";
    case "reopening":  return "reopening\u2026";
    default:           return "";
  }
}

// opensAtWords: when a stopped session opens by itself (reopen_at: its folder is closed until write credentials expire, #495), "" when
// it does not. The reader's own time, rounded up to the minute: never too early. Past when the machine slept meanwhile.
function opensAtWords(iso, nowMs) {
  const t = Date.parse(iso || "");
  if (!(t > 0)) return "";
  if (t <= nowMs) return "opens in a moment";
  const d = new Date(Math.ceil(t / 60000) * 60000);
  return "opens at " + String(d.getHours()).padStart(2, "0") + ":" + String(d.getMinutes()).padStart(2, "0");
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { activityClass, connStateLabel, opensAtWords, reattachGaveUp, detachedWhy, sessionConn };
}
