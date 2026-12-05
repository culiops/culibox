"use strict";

// Pure models for write elevation and the SSO sign-in card. DOM wiring lives in
// app.js; everything here is testable under node --test. Loaded after
// attention.js (it shares the SSO sentence) and sessionrow.js (roleName, hhmm).

// ELEV_WINDOWS: the window lengths the grant panel offers, capped by the
// binding's own max_minutes.
const ELEV_WINDOWS = [30, 60];

function elevRoleName(arn) {
  return typeof roleName === "function" ? roleName(arn) : require("./sessionrow.js").roleName(arn);
}
function elevHHMM(iso) {
  return typeof hhmm === "function" ? hhmm(iso) : require("./sessionrow.js").hhmm(iso);
}
function elevLiveWindow(conns, st, nowMs) {
  return typeof liveWindowConn === "function" ? liveWindowConn(conns, st, nowMs) : require("./sessionrow.js").liveWindowConn(conns, st, nowMs);
}
function elevSSOText(s) {
  return typeof ssoExpiredText === "function" ? ssoExpiredText(s) : require("./attention.js").ssoExpiredText(s);
}

// grantPanel: what the Elevate panel shows, or null when the binding has no
// write role (no panel at all). `st` is the /api status, null until loaded.
//  - windows: the offered lengths, never above the binding's max_minutes
//  - needLabel: a prod binding makes the operator type its label to confirm
//  - hostSessions/blocked: the host-tier warning list and any refusal reason
//
// A session with named connections passes `conns` (the list entry's
// aws_connections) and `pick` (the operator's choice) and gets the same fields
// for the SELECTED connection, plus
//  - conns: the write-capable connections [{name,label,prod,role}], selector:
//    true when there are two or more to choose from
//  - selected: the connection every other field is about
//  - elevatedConn: the connection whose window is open ("" none)
//  - blockedText: why a grant for `selected` would be refused right now because
//    of ANOTHER connection ("Drop <name> first", or the server's leftover
//    sentence from the status), shown verbatim
// A legacy binding returns exactly the first list, so its panel is unchanged.
function grantPanel(aws, st, conns, pick, nowMs = Date.now()) {
  if (Array.isArray(conns) && conns.length) return connGrantPanel(conns, st, pick, nowMs);
  if (!aws || !aws.elevate) return null;
  return grantFields(aws.elevate, aws.prod, aws.label, st, "");
}

// grantFields: the panel fields common to both shapes, from one elevate block.
//
// guardrailMissing (#331): the last guardrail check of THIS binding's write role
// said "missing" (st.elevate.guardrail[name], key "" for a legacy binding). Any
// other value, an absent map or an absent key is no warning; it never changes
// whether Grant is offered. guardrailAttached is the same lookup for exactly
// "attached": it only adds a sentence to the allow_iam line (the boundary).
// guardrailUnverified is the same lookup for exactly "unverified" (the check
// could not answer, so the window keeps the full policy, or has not run since
// CuliBox started: reason "not_checked"): a warning too, with
// guardrailReason, the check's enum reason (st.elevate.guardrail_reason[name]),
// or "" when the server sent none.
function grantFields(e, prod, label, st, name) {
  const max = Number(e.max_minutes) || 60;
  const se = (st && st.elevate) || {};
  const key = name || "";
  const gr = se.guardrail && typeof se.guardrail === "object" ? se.guardrail : {};
  const own = Object.prototype.hasOwnProperty.call(gr, key);
  const unverified = own && gr[key] === "unverified";
  const rs = se.guardrail_reason && typeof se.guardrail_reason === "object" ? se.guardrail_reason : {};
  const reason = unverified && Object.prototype.hasOwnProperty.call(rs, key) && typeof rs[key] === "string" ? rs[key] : "";
  return {
    guardrailMissing: own && gr[key] === "missing",
    guardrailAttached: own && gr[key] === "attached",
    guardrailUnverified: unverified,
    guardrailReason: reason,
    role: elevRoleName(e.role_arn),
    windows: ELEV_WINDOWS.filter((w) => w <= max),
    needLabel: !!prod,
    label: label || "",
    hostSessions: Array.isArray(se.host_sessions) ? se.host_sessions : [],
    blocked: se.blocked || "",
    allowIAM: !!e.allow_iam,
    boxPrefix: e.box_bucket_prefix || "",
    passRolePrefix: e.pass_role_prefix || "",
  };
}

// guardrailWarning: the one line a grant panel shows when the write role has no
// CuliBox guardrail (spec 331 section 7), and the command that fixes it. Fixed
// text; nothing from the server goes into it. A function, not a const: a classic
// script's top-level const is not on globalThis, and the panels call this by name.
function guardrailWarning() {
  return {
    text: "The write role lacks agentbox-write-guardrail, so this window keeps the older limits and some credential, audit and data-sharing calls stay open. To add it, run this where you applied docs/aws/agent-role:",
    command: "terraform apply",
  };
}

// guardrailUnverifiedWarning: the line a grant panel shows when the last check
// could not answer (#331 host review): the window keeps the full policy, so it
// must not look safer than a "missing" one. One step per reason the check gives
// (awsprobe's enum); any other reason points at culibox doctor, which names it.
// not_checked (no check has run since CuliBox started) has its own sentence: it
// must not say "could not check". The reason only picks a fixed sentence:
// nothing from the server is shown.
function guardrailUnverifiedWarning(reason) {
  if (reason === "not_checked") {
    return { text: "CuliBox has not checked the write role for agentbox-write-guardrail since it started. If the guardrail is missing, this window keeps the older limits and some credential, audit and data-sharing calls stay open. To check it now, run:", command: "culibox doctor" };
  }
  const lead = "CuliBox could not check the write role for agentbox-write-guardrail, so this window keeps the older limits; if the guardrail is missing, some credential, audit and data-sharing calls stay open.";
  const steps = {
    missing_permissions: "The read role cannot read the write role's IAM policies: give it IAM read access (AWS ReadOnlyAccess has it).",
    sso_expired: "Your AWS sign-in had expired: sign in again, and the next grant checks again.",
    timeout: "The check timed out: the next grant checks again.",
  };
  if (typeof reason === "string" && Object.prototype.hasOwnProperty.call(steps, reason)) {
    return { text: lead + " " + steps[reason], command: "" };
  }
  return { text: lead + " To see why, run:", command: "culibox doctor" };
}

// guardrailCopy: copy the fix command and say whether it worked, with the words
// of every other command copy (app.js). Quiet when app.js is not loaded.
function guardrailCopy(command) {
  if (typeof copyText !== "function") return;
  copyText(command, (ok) => {
    if (typeof showToast === "function") showToast(ok ? "Command copied" : "Could not copy. Select the command and copy it.", { error: !ok });
  });
}

// connPickerKind: how Write access offers the connections. One is shown as its
// name; two fit side by side as a segmented control; three or more would not fit
// the rail (a long name widens it), so they are a select.
function connPickerKind(n) {
  return n > 2 ? "select" : n === 2 ? "seg" : "text";
}

function connGrantPanel(conns, st, pick, nowMs) {
  const writable = conns.filter((c) => c && c.write_capable && c.elevate);
  if (!writable.length) return null;
  const se = (st && st.elevate) || {};
  const elevatedConn = (elevLiveWindow(conns, st, nowMs) || {}).name || "";
  let sel = writable.find((c) => c.name === pick);
  if (!sel) sel = writable.find((c) => c.name === elevatedConn) || writable[0];
  let blockedText = "";
  if (elevatedConn && elevatedConn !== sel.name) blockedText = "Drop " + elevatedConn + " first";
  else if (!elevatedConn && typeof (se.conn_blocked || {})[sel.name] === "string" && leftoverLive(st, sel.name, nowMs)) {
    blockedText = se.conn_blocked[sel.name];
  }
  return Object.assign(grantFields(sel.elevate, sel.prod, sel.label, st, sel.name), {
    conns: writable.map((c) => ({ name: c.name, label: c.label || "", prod: !!c.prod, role: elevRoleName(c.elevate.role_arn) })),
    selector: writable.length > 1,
    picker: connPickerKind(writable.length),
    selected: sel.name,
    elevatedConn: elevatedConn,
    blockedText: blockedText,
  });
}

// leftoverLive: write credentials issued before a drop, for a connection other
// than `name`, are still valid. The server's conn_blocked sentence is as old as
// the cached status and has no clock of its own, so it is kept only while the
// status's last_valid is in the future.
function leftoverLive(st, name, nowMs) {
  const e = st && st.elevation;
  return !!e && e.active === false && !!e.name && e.name !== name && Date.parse(e.last_valid) > nowMs;
}

// grantBody: the POST body of an elevate request. A reason is sent only when
// given; the typed label only when the binding is prod, so a label typed into a
// field that was never required is not sent. `name` (the AWS connection) is
// sent only for a session with connections, so the legacy body is unchanged.
function grantBody(minutes, reason, label, needLabel, name) {
  const body = { minutes: minutes };
  const r = String(reason || "").trim();
  if (r) body.reason = r;
  if (needLabel) body.confirm_label = String(label || "");
  if (name) body.name = String(name);
  return body;
}

// grantErrorText: the toast for a refused elevate/extend. The server's own
// sentence is shown for 400/409 (it names what to change).
function grantErrorText(status, msg) {
  if (status === 0) return "Elevate failed: no connection.";
  if (status === 403) return "Only a signed-in browser session can change write access.";
  if ((status === 409 || status === 400) && msg) return msg;
  if (status === 404 || status === 410) return "That session is gone.";
  return "Elevate failed (" + status + ").";
}

// dropErrorText: the toast for a failed Drop.
function dropErrorText(status) {
  if (status === 0) return "Drop failed: no connection.";
  if (status === 404 || status === 410) return "That session is gone.";
  return "Drop failed (" + status + ").";
}

// elevCall: one request to .../aws/elevate. Resolves {status, body}; a network
// failure is status 0 and an unreadable body is null, never a throw.
async function elevCall(sid, init) {
  let status = 0;
  let body = null;
  try {
    const res = await fetch("/api/sessions/" + encodeURIComponent(sid) + "/aws/elevate", init);
    status = res.status;
    try { body = await res.json(); } catch (_) { body = null; }
  } catch (_) { status = 0; }
  return { status, body };
}

// elevError: the rejection of elevGrant / elevDrop. message is the text to show
// the operator (the server's own sentence where it names what to change);
// status is the HTTP status, 0 for no connection.
function elevError(status, message) {
  return Object.assign(new Error(message), { status });
}

// elevGrant: POST a grant (an extension is the same endpoint). Resolves the
// elevation view; rejects with an elevError. `confirm_label` is sent only when
// given (the caller passes it for a prod binding alone), `name` only for a
// session with connections, so a legacy body is unchanged. The browser adds
// Origin itself; the server accepts only a signed-in browser.
async function elevGrant(sid, o) {
  const g = o || {};
  const { status, body } = await elevCall(sid, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(grantBody(g.minutes, g.reason, g.confirm_label, g.confirm_label !== undefined, g.name)),
  });
  if (status === 200) return (body && body.elevation) || null;
  throw elevError(status, grantErrorText(status, body && body.error));
}

// elevDrop: lowering power needs no panel and no label. A drop names no
// connection (the server never reads a body), so `name` is not sent; it is
// accepted so a caller can say which row it pressed.
async function elevDrop(sid) {
  const { status, body } = await elevCall(sid, { method: "DELETE" });
  if (status === 200) return (body && body.elevation) || null;
  throw elevError(status, dropErrorText(status));
}

// Textually identical to the server's allowlist in internal/ssologin/ssologin.go
// (regionRe, portalRe, signinRe). Change them together.
const SSO_REGION_RE = /^device\.sso\.[a-z]{2}(-[a-z]+)+-\d{1,2}\.amazonaws\.com$/;
const SSO_PORTAL_RE = /^[a-z0-9-]+\.awsapps\.com$/;
const SSO_SIGNIN_RE = /^[a-z]{2}(-[a-z]+)+-\d{1,2}\.signin\.aws$/;

// trustedSSOURL: may this device-sign-in URL be rendered as a link? https, no
// userinfo, no port, and one of the three AWS hosts. Anything else is shown as
// plain text, never as an anchor.
function trustedSSOURL(uri) {
  if (typeof uri !== "string" || !uri) return false;
  let u;
  try { u = new URL(uri); } catch (_) { return false; }
  if (u.protocol !== "https:" || u.username || u.password || u.port) return false;
  return SSO_REGION_RE.test(u.hostname) || SSO_PORTAL_RE.test(u.hostname) || SSO_SIGNIN_RE.test(u.hostname);
}

// ssoLoginOf: the sign-in flow to show. The legacy status carries one at the top
// level. A session with connections carries one per source; with `name` (the
// connection the Sign in button targets) only that connection's source counts,
// so a flow of another source is never shown against it. Without a name, a
// waiting flow wins, then any.
function ssoLoginOf(sso, name) {
  if (!sso) return null;
  if (sso.login) return sso.login;
  const srcs = Array.isArray(sso.sources) ? sso.sources : [];
  if (name) {
    const src = srcs.find((x) => x && Array.isArray(x.names) && x.names.includes(name));
    return (src && src.login) || null;
  }
  const waiting = srcs.find((x) => x && x.login && x.login.state === "waiting");
  const any = waiting || srcs.find((x) => x && x.login);
  return any ? any.login : null;
}

// ssoCommandOf: the host command to offer. The top-level one for the legacy
// binding. For connections, that of the source the target connection `name`
// signs in through (the one the Sign in button will start), else the first
// source still expired.
function ssoCommandOf(sso, name) {
  if (!sso) return "";
  if (sso.command) return sso.command;
  const srcs = Array.isArray(sso.sources) ? sso.sources : [];
  if (name) {
    const src = srcs.find((x) => x && Array.isArray(x.names) && x.names.includes(name));
    if (src) return src.command || "";
  }
  const x = srcs.find((y) => y && y.expired && y.command);
  return x ? x.command : "";
}

// ssoSignInName: what POST .../aws/sso-login names. "" for the legacy binding
// (the request then carries no body, as before); for connections the first
// expired one by name, so each press moves on to the next source.
function ssoSignInName(s) {
  const cs = s && Array.isArray(s.aws_connections) ? s.aws_connections : [];
  if (!cs.length) return "";
  const names = cs.map((c) => c.name).sort();
  const bad = cs.filter((c) => c.sso_expired).map((c) => c.name).sort();
  return bad.length ? bad[0] : names[0];
}

// ssoCard: the model of the "AWS sign-in expired" needs-you card. The link is
// rendered only when the server vouched for it (uri_trusted) AND this page's
// own check agrees. `reply` keeps the session's reply box (spec 8.2): the SSO
// card outranks "your turn" for which card shows, not for what you can do.
function ssoCard(s, st) {
  const sso = (st && st.sso) || {};
  const target = ssoSignInName(s);
  const l = ssoLoginOf(sso, target);
  let login = null;
  if (l) {
    const uri = typeof l.uri === "string" ? l.uri : "";
    const ok = !!l.uri_trusted && trustedSSOURL(uri);
    login = { state: l.state || "", link: ok ? uri : "", plain: ok ? "" : uri, code: l.code || "", expires: l.expires || "" };
  }
  return {
    text: elevSSOText(s),
    command: ssoCommandOf(sso, target),
    login: login,
    reply: !!(s && s.replyable),
  };
}

// ssoSignInWhen: the line the New session reach box writes under an AWS connection about its source profile's
// sign-in (`signin` is the {state, until?} the credentials list carries), and whether to offer Sign in. Null for a
// state with nothing useful to say (not an SSO profile, could not be read, or one this page does not know): no
// line is better than a wrong one. An expiry already past reads "may have expired" (the cache is a local read, so
// the time is the cache's word, not AWS's), never a negative count.
//  -> null | { text, tone: "ok" | "warn" | "", needsSignIn }
function ssoSignInWhen(signin, nowMs) {
  const state = signin && typeof signin.state === "string" ? signin.state : "";
  const line = (text, tone, needsSignIn) => ({ text, tone, needsSignIn });
  switch (state) {
    case "signed_in": {
      const t = typeof signin.until === "string" && signin.until !== "" ? Date.parse(signin.until) : NaN;
      if (!Number.isFinite(t)) return line("signed in", "ok", false);
      const mins = Math.ceil((t - nowMs) / 60000);
      if (mins <= 0) return line("may have expired", "warn", true);
      if (mins <= 15) return line("expires in " + mins + " min", "warn", true);
      if (mins <= 60) return line("expires in " + mins + " min", "ok", false);
      const at = elevHHMM(signin.until);
      return line(at ? "signed in until " + at : "signed in", "ok", false);
    }
    case "expired": return line("expired", "warn", true);
    case "never": return line("not signed in", "warn", true);
    case "renewable": return line("renews on use", "", false);
    case "incomplete": return line("SSO profile incomplete", "warn", false);
    case "no_profile": return line("profile not in the AWS config", "warn", false);
    default: return null;
  }
}

// SSO_RETRY_TEXT: the one line "Tell it to retry" sends after an AWS sign-in. Fixed: nothing from the agent, the
// server or the user is in it, so a click can only ever send these words.
const SSO_RETRY_TEXT = "The AWS sign-in is renewed. Retry the step that failed.";

// ssoRetryOffer: whether "Tell it to retry" is offered for session `s`. The same capability sendState (peek.js)
// reads: replies switched on, the session opted in (replyable) and still running. No check on which agent it is:
// the server's SendMessage makes that call, and the send goes only through the existing reply path.
function ssoRetryOffer(s) {
  return globalThis.repliesEnabled === true && !!s && s.replyable === true && !s.exited;
}

// dropToast: after a Drop, when do the credentials already issued stop working.
function dropToast(view) {
  const t = view && view.last_valid ? elevHHMM(view.last_valid) : "";
  return t
    ? "Write access dropped. Credentials already issued stay valid until " + t + "."
    : "Write access dropped. No write credentials were issued.";
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { guardrailWarning, guardrailUnverifiedWarning, guardrailCopy, connPickerKind, grantPanel, grantBody, grantErrorText, dropErrorText, elevGrant, elevDrop, trustedSSOURL, ssoCard, dropToast, ssoLoginOf, ssoCommandOf, ssoSignInName, ssoSignInWhen, SSO_RETRY_TEXT, ssoRetryOffer };
}
