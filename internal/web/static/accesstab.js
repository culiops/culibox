"use strict";

// The Access view (desktop pane view, spec 5.7): what the pane's agent session
// may touch. Containment, cloud credentials with Elevate / Extend and the SSO
// sign-in card, and the last credential events. The model is accessmodel.js;
// this file draws it. Every server- and operator-supplied string (a connection
// name, a label, a reason, a path, an error) goes in through textContent, and
// the SSO card is app.js renderSSOBody's.
//
// It is drawn from the M6 frames (M6.3 read, M6.4 elevated) on the kit's own
// classes (.card, .card-head, .chip, .btn, .link, .tbl, .seg, .input); desktop.css
// has only the layout. The view carries no Drop: the pane's one Drop now is the
// banner's (elevbanner.js), which reads accData, accLoad, accDrop, accBusy and
// accViews from here. While a window is open the connection row says
// "write (elevated)" and offers Extend near the end; once it is over the row keeps
// "Write access ended HH:MM" and, while write credentials already issued are
// still valid, says until when.
//
// The host is volatile (a tab close or dock change re-attaches it) and the poll
// repaints every 3 s, so nothing the operator types lives in the DOM alone: the
// grant panel's draft is in accDrafts, per session, and survives both a repaint
// and a remount. A section repaints only when its signature changes, and the
// credentials section does not repaint at all while one of its fields has focus.
// A button the keyboard may be on is never [disabled] (a focused button that turns
// disabled drops focus to <body>): while a request is out it is aria-disabled and
// its click handler refuses, and a rebuilt section hands the keyboard back to the
// control it held, found by its identity (accKey: the connection and the action).

// ACCESS_REFRESH_MS: how often the broker status is re-read while the view is up
// (not every poll). A grant, a drop and a sign-in re-read it at once.
const ACCESS_REFRESH_MS = 15000;

// Per session id, kept across remounts of the view:
const accData = new Map();   // sid -> {aws, egress, at, inflight, loaded, failed}
const accDrafts = new Map(); // sid -> the open grant panel's draft {conn, minutes, reason, typed}
const accErrs = new Map();   // sid -> the panel's inline error text
const accBusy = new Set();   // sids with a grant or drop in flight
const accReturning = new Set(); // sids with a "Bring work home now" in flight: a second press starts no second return
const accDenyAsk = new Map(); // sid -> the refused host whose Allow… confirm is open (#388)
const accDenyMCP = new Map(); // sid -> the left-out MCP server whose Allow for this project… confirm is open (#409)
const accDenyFocus = new Map(); // sid -> the control the next repaint gives the keyboard to {conn, act}
const accViews = new Map();  // sid -> repaint(force) of the view mounted for it
const accSignIns = new Map(); // sid -> the Sign in pressed in an SSO cell: {conn, starting, command, login, doneAt}
const accSignInTimers = new Map(); // sid -> the interval that re-reads the status while that sign-in waits
const ACC_SIGNIN_POLL_MS = 3000;
const ACC_SIGNIN_DONE_MS = 120000; // how long "Signed in as ..." stays (the daemon keeps a finished flow for 2 minutes)

function accEl(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

// accFill: put `content` (a string, or a list of nodes and strings) into `el`.
function accFill(el, content) {
  if (typeof content === "string") { el.textContent = content; return el; }
  for (const n of content) el.appendChild(typeof n === "string" ? document.createTextNode(n) : n);
  return el;
}

// accKey: mark a button with what it IS, a connection (or none) and an action, so a rebuilt section can hand the keyboard
// back to the same control however the buttons around it moved (fill below). Not a field: typing() reads data-ac only.
function accKey(btn, conn, act) {
  btn.dataset.acConn = conn || "";
  btn.dataset.acAct = act;
  return btn;
}

// accCell: a small label over a value, one column of a card row (§A3: span.t-sm.muted over span.t-md). The value is
// text or a list of nodes (a chip, a tone span); `title` rides on the value.
function accCell(label, content, title) {
  const c = accEl("div", "ac-cell");
  c.appendChild(accEl("span", "t-sm muted", label));
  const v = accFill(accEl("span", "t-md"), content);
  if (title) v.title = title;
  c.appendChild(v);
  return c;
}

// accCardHead: h2, the spacer, then whatever sits at the right end (§A3).
function accCardHead(title, ...rest) {
  const h = accEl("div", "card-head");
  h.appendChild(accEl("h2", "t-md w-600", title));
  h.appendChild(accEl("span", "ph-spacer"));
  for (const n of rest) if (n) h.appendChild(n);
  return h;
}

// --- data ----------------------------------------------------------------------

function accBound(s) {
  return !!s && (!!s.aws || (Array.isArray(s.aws_connections) && s.aws_connections.length > 0) || !!s.github ||
    (Array.isArray(s.tokens) && s.tokens.length > 0));
}

// accLoad: read the broker status (and the egress line of an unbound box) for
// sid. At most once per ACCESS_REFRESH_MS unless forced. A failed read keeps what
// was there: only a 200 or a 204 replaces it. It returns the read's promise, which
// settles once the answer is stored and the Access view repainted (elevbanner.js
// re-syncs the panes then), and undefined when no read was started.
function accLoad(sid, force) {
  let d = accData.get(sid);
  if (!d) { d = { aws: null, egress: null, at: 0, inflight: false, loaded: false, failed: false }; accData.set(sid, d); }
  if (d.inflight || (!force && d.at && Date.now() - d.at < ACCESS_REFRESH_MS)) return;
  const s = lastSessions.find((x) => x.id === sid);
  if (!s) return;
  d.inflight = true;
  const get = (tail) => fetch("/api/sessions/" + encodeURIComponent(sid) + tail).then(accReadReply, () => undefined);
  return (async () => {
    let r = { ok: false };
    try {
      let aws = null;
      let ok = true;
      if (accBound(s)) {
        aws = await get("/aws");
        if (aws === undefined) ok = false;
      }
      let egress = null;
      if (ok && !aws && s.egress) {
        egress = await get("/egress");
        if (egress === undefined) ok = false;
      }
      r = { ok, aws, egress };
    } catch (_) { r = { ok: false }; }
    // Whatever happened, the read is over: inflight is reset by accLoadDone.
    Object.assign(d, accLoadDone(d, r, Date.now()));
    const v = accViews.get(sid);
    if (v) v(false);
  })();
}

function accPrune() {
  if (!lastSessions.length) return;
  const live = new Set(lastSessions.map((s) => s.id));
  for (const m of [accData, accDrafts, accErrs, accSignIns, accDenyAsk, accDenyMCP, accDenyFocus]) for (const id of [...m.keys()]) if (!live.has(id)) m.delete(id);
  for (const id of [...accSignInTimers.keys()]) if (!live.has(id)) accSignInStop(id);
}

// --- actions -------------------------------------------------------------------

async function accGrant(sid, row, repaint) {
  const d = accDrafts.get(sid);
  if (accBusy.has(sid) || !d || !row || !row.grant) return;
  const g = row.grant;
  const fs = grantFormState({ minutes: d.minutes, reason: d.reason, typed: d.typed, prod: g.needLabel, label: g.label, busy: false });
  if (!fs.valid || g.blocked || g.blockedText) return;
  accBusy.add(sid);
  accErrs.delete(sid);
  repaint(true);
  try {
    await elevGrant(sid, { name: row.conn, minutes: d.minutes, reason: d.reason, confirm_label: g.needLabel ? d.typed : undefined });
    accDrafts.delete(sid);
    accLoad(sid, true);
    if (typeof refreshSessions === "function") refreshSessions();
  } catch (e) {
    accErrs.set(sid, e.message);
  } finally {
    accBusy.delete(sid);
  }
  repaint(true);
}

// --- Sign in, in the SSO cell (U3, ruling F3) ------------------------------------------------------------------------
// The session's own route: POST /api/sessions/{id}/aws/sso-login names the connection, and the daemon resolves the source
// profile it recorded for this session (the browser never sends one). The flow is then read back through the status the
// view already loads (GET .../aws carries `sso.sources[].login`), so there is no second poll route; while a flow waits
// one interval re-reads that status, and it stops when the flow ends, the view closes or the session changes.

// accSignInWaiting: a press whose request is out, or whose sign-in has not ended. A second press is ignored then.
function accSignInWaiting(e) {
  return !!e && (e.starting || (!!e.login && e.login.state === "waiting"));
}

// accSignInShown: whether the flow under the row is still worth drawing. While the request is out, while the sign-in
// waits, and for the daemon's keep time after an ok, yes. A failed flow or a host command is only a way back to Sign in:
// it stays while the row still needs one (`needs`), and goes once the connection is signed in some other way.
function accSignInShown(e, nowMs, needs) {
  if (!e) return false;
  if (e.starting || (e.login && e.login.state === "waiting")) return true;
  if (e.login && e.login.state === "ok") return nowMs - (e.doneAt || 0) < ACC_SIGNIN_DONE_MS;
  return !!needs && !!(e.command || e.login);
}

// accSignInSso: the {st} / {state: "cmd"} shape ssoFlowNodes draws, or null while nothing has come back.
function accSignInSso(e) {
  if (!e) return null;
  if (e.command) return { state: "cmd", command: e.command };
  return e.login ? { st: e.login } : null;
}

function accSignInStop(sid) {
  const id = accSignInTimers.get(sid);
  if (id !== undefined) clearInterval(id);
  accSignInTimers.delete(sid);
}

function accSignInWatch(sid) {
  const e0 = accSignIns.get(sid);
  if (accSignInTimers.has(sid) || !e0 || !e0.login || e0.login.state !== "waiting") return;
  let reading = false;
  accSignInTimers.set(sid, setInterval(async () => {
    const e = accSignIns.get(sid);
    if (!accViews.has(sid) || !e || !e.login || e.login.state !== "waiting") { accSignInStop(sid); return; }
    if (reading) return;
    reading = true;
    try {
      const read = accLoad(sid, true); // undefined while another read is out: try again next tick
      if (!read) return;
      await read;
      if (accSignIns.get(sid) !== e || !accViews.has(sid)) return;
      const d = accData.get(sid);
      if (!d || d.failed || !d.aws) return;
      const l = ssoLoginOf(d.aws.sso, e.conn);
      if (!l) { accSignIns.delete(sid); accSignInStop(sid); } else {
        e.login = l;
        if (l.state === "ok") e.doneAt = Date.now();
        if (l.state !== "waiting") accSignInStop(sid);
      }
      if (l && l.state === "ok" && typeof refreshSessions === "function") refreshSessions();
      const v = accViews.get(sid);
      if (v) v(false);
    } finally { reading = false; }
  }, ACC_SIGNIN_POLL_MS));
}

// accSignIn: start the sign-in for connection `conn` of session `sid`. Ignored while a start is out or a flow waits.
async function accSignIn(sid, conn) {
  if (accSignInWaiting(accSignIns.get(sid))) return;
  const e = { conn, starting: true, command: "", login: null, doneAt: 0 };
  accSignIns.set(sid, e);
  const repaint = () => { const v = accViews.get(sid); if (v) v(true); };
  repaint();
  let status = 0;
  let body = null;
  try {
    const res = await fetch("/api/sessions/" + encodeURIComponent(sid) + "/aws/sso-login",
      { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ name: conn }) });
    status = res.status;
    try { body = await res.json(); } catch (_) { body = null; }
  } catch (_) { status = 0; }
  if (accSignIns.get(sid) !== e) return; // the session left the list while the request was out
  e.starting = false;
  if (status === 200 && body && body.login) {
    e.login = body.login;
    if (e.login.state === "ok") e.doneAt = Date.now();
    accSignInWatch(sid);
    if (e.login.state === "ok") accLoad(sid, true);
  } else if (status === 502) {
    e.command = String((body && body.command) || "");
    if (!e.command) accSignIns.delete(sid);
  } else {
    accSignIns.delete(sid);
    showToast(status === 0 ? "Sign-in failed: no connection."
      : status === 403 ? "Only a signed-in browser session can start an AWS sign-in."
        : status === 404 || status === 410 ? "That session is gone."
          : "Sign-in failed (" + status + ").", { error: true });
  }
  repaint();
}

// accDrop: true when the daemon dropped the window, false when the press was refused (a request already
// in flight) or failed (an error toast says why). The pane's banner (elevbanner.js) reads it to tell a Drop
// that went through, whose button stays inert until the list catches up, from one that did not.
async function accDrop(sid, repaint) {
  if (accBusy.has(sid)) return false;
  accBusy.add(sid);
  repaint(true);
  let ok = false;
  try {
    showToast(dropToast(await elevDrop(sid)));
    ok = true;
    accLoad(sid, true);
    if (typeof refreshSessions === "function") refreshSessions();
  } catch (e) {
    showToast(e.message, { error: true });
  } finally {
    accBusy.delete(sid);
  }
  repaint(true);
  return ok;
}

// --- sections --------------------------------------------------------------------

function accContainment(c, s) {
  const card = accEl("section", "card ac-cont");
  card.appendChild(accCardHead("Containment", accEl("span", "mono t-sm muted", c.tier + (c.runtime ? " · " + c.runtime : ""))));
  const cells = accEl("div", "ac-cells");
  const host = c.tier === "host";
  const badge = typeof tierBadge === "function" ? tierBadge(s, typeof boxRuntime === "string" ? boxRuntime : "") : null;
  const chip = accEl("span", "chip chip-fg " + (host ? "chip-host" : "chip-box"), c.tier);
  if (badge) chip.title = badge.title;
  const tier = accCell("Tier", [chip]);
  if (host) tier.appendChild(accEl("span", "t-sm muted", "not contained"));
  cells.appendChild(tier);
  cells.appendChild(accCell("Workspace", c.workspace ? [accEl("span", "mono t-sm", shortPath(c.workspace))] : "—", c.workspace));
  const n = c.network;
  // "Websites" (spec §6, F12): the box reaches only the listed ones, or any public website.
  const net = !n.mode ? "no egress control"
    : n.mode === "open" ? "any public website · " + n.denied + " denied"
      : "listed only · " + n.allowed + " allowed · " + n.denied + " denied";
  cells.appendChild(accCell("Websites", net, n.mode ? "Counted since the daemon started." : ""));
  cells.appendChild(accCell("Agent account", c.account));
  card.appendChild(cells);
  if (c.refused) card.appendChild(accRefusedBlock(c.refused, s));

  // Label / value pairs under the cells (§A3: Started, Model). The product adds a row only when the session has
  // something to say: effort without a model, the readable host paths, a clone's source and its warnings, what the
  // bundle left out. A multi-line value is a block; the rest are spans.
  const kvs = accEl("div", "ac-kvs");
  const kv = (label, content, cls, block) => {
    kvs.appendChild(accEl("span", "t-sm muted", label));
    kvs.appendChild(accFill(accEl(block ? "div" : "span", "t-md" + (cls ? " " + cls : "")), content));
  };
  if (c.started) kv("Started", c.started, "tnum");
  if (c.model) kv("Model", [accEl("span", "mono t-sm", c.model)].concat(c.effort ? [" · " + c.effort] : []));
  else if (c.effort) kv("Effort", c.effort);
  if (c.readable.length) kv("Readable host paths", c.readable.map((p) => accEl("div", "mono t-sm", p)), "", true);
  if (c.clone) {
    const lines = [];
    if (c.clone.of) lines.push(accEl("div", "mono t-sm", c.clone.of));
    // Work not home: the line opens the Came home page (a phone: the project's Branches), where "Bring work home now" lives (#424). Never amber here (F2).
    if (c.clone.notHome) lines.push(safetyHomeLink(c.clone.notHome, "nothome", { profile: s.agent }, { cls: "t-sm w-600 ac-nh", title: shHomeTitle() }));
    for (const w of c.clone.warn) lines.push(accEl("div", "t-sm w-600", w));
    for (const i of c.clone.info) lines.push(accEl("div", "t-sm muted", i));
    // "Bring work home now" through the profile's fast-forward-only route (the one the profile page uses), only for commits the
    // host does not have (head_in_host false) with no not-home line: a not-home set is acted on at its home (#424), one click
    // from the line above. The session menu's own item is the forced one; this view never forces. No merge.
    if (c.clone.bringHome && c.clone.notSent && !c.clone.notHome) lines.push(accBringHome(s));
    kv("Cloned from", lines, "", true);
  }
  // #409: the remote MCP servers the box left out are lines of their own, the other drops keep their text after them.
  if (c.mcp) {
    const sid = s.id;
    const ask = {
      asked: accDenyMCP.get(sid) || null,
      set: (name, focus) => {
        if (name) accDenyMCP.set(sid, name); else accDenyMCP.delete(sid);
        if (focus) accDenyFocus.set(sid, focus);
        const v = accViews.get(sid);
        if (v) v(true);
      },
    };
    const nodes = [accMCPLines(c.mcp, s.agent, ask)];
    if (c.dropped) nodes.push(accEl("div", "t-md mcp-rest", c.dropped.v));
    kv("Left out of the box", nodes, "", true);
  } else if (c.dropped) kv("Left out of the box", c.dropped.v);
  // #485: a Host session's Library skills by their call names, then what it did not get and why.
  if (c.library) {
    if (c.library.skills.length) kv("Library skills", [accEl("span", "mono t-sm", c.library.skills.join(", "))]);
    if (c.library.lines.length) kv("Not loaded from the library", [accMCPLines({ lines: c.library.lines, note: "" }, "", {})], "", true);
  }
  if (c.shadowed) kv("Tools", c.shadowed.v); // tool_shadow: in the box, so not under "Left out"
  if (c.hostDropped) kv(c.hostDropped.k, c.hostDropped.v);
  if (c.hostOwnLogin) kv(c.hostOwnLogin.k, c.hostOwnLogin.v);
  if (c.locked) kv("Locked files", c.locked.v);
  // #400: the box lost a guarded file's read-only mount; bold, as the egress widening below is.
  if (c.guard) kv("Guard", c.guard.v, "w-600");
  // #95: a profile edit changed this session's egress while it runs; a widening reads bold, as a clone warning does.
  if (c.policy) kv("Egress policy", c.policy.v, c.policy.chip ? "w-600" : "");
  if (kvs.children.length) card.appendChild(kvs);
  return card;
}

// accRefusedBlock: "Recently refused:" and the hosts the proxy named (#388), each with Allow… where the model offers it. The
// confirm is inline, under its host: decision time, focus on Cancel, Esc cancels. Allowing itself is the profile page's:
// the second button opens it with the host in a new unsaved row; this view saves nothing. Hosts and the profile name go in
// as text only.
function accRefusedBlock(r, s) {
  const sid = s.id;
  const block = accEl("div", "ac-refused");
  block.appendChild(accEl("span", "t-sm muted", "Recently refused:"));
  const asked = accDenyAsk.get(sid);
  const done = (focus) => {
    accDenyAsk.delete(sid);
    if (focus) accDenyFocus.set(sid, focus);
    const v = accViews.get(sid);
    if (v) v(true);
  };
  for (const it of r.items) {
    const row = accEl("div", "ac-ref-row");
    row.appendChild(accEl("span", "mono t-sm", it.host));
    if (it.count > 1) row.appendChild(accEl("span", "t-sm muted", "\u00d7" + it.count));
    if (it.listed) row.appendChild(accEl("span", "t-sm muted", "allowed now"));
    if (it.allow) {
      const b = accKey(accEl("button", "btn btn-sm", "Allow…"), it.host, "deny-allow");
      b.type = "button";
      b.onclick = () => {
        accDenyAsk.set(sid, it.host);
        accDenyFocus.set(sid, { conn: it.host, act: "deny-cancel" });
        const v = accViews.get(sid);
        if (v) v(true);
      };
      row.appendChild(b);
    }
    block.appendChild(row);
    if (it.allow && asked === it.host) block.appendChild(accDenyConfirm(it.host, r.profile, done));
  }
  if (r.noAllowNote) block.appendChild(accEl("div", "t-sm muted ac-ref-note", r.noAllowNote));
  return block;
}

// The two words a left-out row's open-the-project action says when it cannot (accAllowOpen, accOpenLibrary): one place each.
const ACC_OPEN_REFUSED = "Settings holds unsaved changes. Save or discard them, then open it again.";
const ACC_OPEN_UNAVAILABLE = (project) => "Could not open the project " + project + " here.";

// accAllowOpen: "Open <project> with <host> filled in": hand the host to the project's editor as a new unsaved row and say why
// when that cannot be done. The confirm is already closed; this saves nothing.
async function accAllowOpen(project, host) {
  // The phone has no project page: its editor (app.js pfPhoneAllowHost) takes the host into the websites box (#409).
  const phone = typeof mobileActive === "function" && typeof window !== "undefined" && mobileActive(window.innerWidth);
  const ask = phone && typeof pfPhoneAllowHost === "function" ? pfPhoneAllowHost : typeof pfvAllowHost === "function" ? pfvAllowHost : null;
  if (!ask) { showToast("The project page is not available here.", { error: true }); return; }
  try {
    // "added" needs no word: the new row is on screen. The others would otherwise be silent.
    const said = await ask(project, host);
    if (said === "present") showToast(host + " is already in " + project + "'s websites. Save it there if it is not saved yet.");
    else if (said === "refused") showToast(ACC_OPEN_REFUSED);
    else if (said === "unavailable") showToast(ACC_OPEN_UNAVAILABLE(project));
  } catch (e) { showToast(e && e.message ? e.message : "Could not open the project.", { error: true }); }
}

// accOpenLibrary: "Choose tokens" on a left-out row (#448): the project's page at its Library block, where the ticks are (the phone: its editor, scrolled
// to the block). Nothing is saved. The refusals are accAllowOpen's words; "opened" needs none.
async function accOpenLibrary(project) {
  const phone = typeof mobileActive === "function" && typeof window !== "undefined" && mobileActive(window.innerWidth);
  const open = phone && typeof pfPhoneOpenLibrary === "function" ? pfPhoneOpenLibrary : typeof pfvOpenLibrary === "function" ? pfvOpenLibrary : null;
  if (!open) { showToast("The project page is not available here.", { error: true }); return; }
  try {
    const said = await open(project);
    if (said === "refused") showToast(ACC_OPEN_REFUSED);
    else if (said === "unavailable") showToast(ACC_OPEN_UNAVAILABLE(project));
  } catch (e) { showToast(e && e.message ? e.message : "Could not open the project.", { error: true }); }
}

// accDenyConfirm: the question for allowing `host` in `profile`. Cancel is the one the keyboard starts on. extra (#409) is for a
// left-out MCP server: { server, beforeOpen } adds "<server> comes back in the next session." to the question, keys the buttons
// by the server (two servers can share a host), and runs beforeOpen (the New session dialog closing) before the editor opens.
function accDenyConfirm(host, profile, done, extra) {
  const server = extra && extra.server ? extra.server : "";
  const key = server ? "mcp:" + server : host;
  const allowAct = server ? "mcp-allow" : "deny-allow";
  const t = accAllowText(host, profile, server);
  const ask = accEl("div", "ac-deny-ask");
  ask.setAttribute("role", "group");
  ask.setAttribute("aria-label", "Allow " + host + "?");
  const q = accEl("p", "t-sm");
  q.appendChild(document.createTextNode("Allow "));
  q.appendChild(accEl("span", "mono", host));
  q.appendChild(document.createTextNode(" for every session of "));
  q.appendChild(accEl("span", "w-600", profile));
  q.appendChild(document.createTextNode("? From its next connection the agent can send and receive anything there. CuliBox does not see what it sends." + (t.back ? " " + t.back : "")));
  ask.appendChild(q);
  if (t.shared) ask.appendChild(accEl("p", "t-sm w-600", t.shared));
  const acts = accEl("div", "ac-deny-acts");
  const cancel = accKey(accEl("button", "btn btn-sm", "Cancel"), key, "deny-cancel");
  cancel.type = "button";
  cancel.onclick = () => done({ conn: key, act: allowAct });
  const open = accKey(accEl("button", "btn btn-sm ac-deny-open", t.open), key, "deny-open");
  open.type = "button";
  open.onclick = async () => {
    done(null);
    if (extra && typeof extra.beforeOpen === "function") extra.beforeOpen();
    await accAllowOpen(profile, host);
  };
  acts.append(cancel, open);
  ask.appendChild(acts);
  ask.onkeydown = (ev) => {
    if (ev.key !== "Escape") return;
    ev.preventDefault();
    ev.stopPropagation();
    cancel.onclick();
  };
  return ask;
}

// accMCPLines: the remote MCP servers a box left out (#409), one line each, drawn the same in New session's MCP row, the Access
// tab's "Left out of the box" and the phone sheet. m is mcpLeftOutLines'; project the project's name. Each line is its text with
// the host in a mono span, then Allow for this project… where the model offers it; the confirm opens under its own line. ask =
// { asked: the server whose confirm is open or null, set(server|null, focus?) opens or closes it (focus = the control the next
// repaint gives the keyboard to), beforeOpen?: runs before the editor opens }. Every name and host goes in as text.
function accMCPLines(m, project, ask) {
  const box = accEl("div", "mcp-lines");
  for (const l of m.lines) {
    const line = accEl("div", "mcp-line");
    // The host follows "<server> — " in these codes' lines (not http, bad_url or one this page does not know); a line flagged `loaded` (accessmodel.js accLoadedLine) is a Library server CuliBox reaches.
    const at = l.host && (l.loaded === true || ["not_allowed", "port", "local"].includes(l.code)) && l.text.startsWith(l.host, l.name.length + 3) ? l.name.length + 3 : -1;
    if (at < 0) line.appendChild(document.createTextNode(l.text));
    else {
      line.appendChild(document.createTextNode(l.text.slice(0, at)));
      line.appendChild(accEl("span", "mcp-host mono", l.host));
      line.appendChild(document.createTextNode(l.text.slice(at + l.host.length)));
    }
    if (l.allow) {
      const key = "mcp:" + l.name;
      const b = accKey(accEl("button", "btn btn-sm", "Allow for this project\u2026"), key, "mcp-allow");
      b.type = "button";
      b.onclick = () => ask.set(l.name, { conn: key, act: "deny-cancel" });
      line.appendChild(b);
      if (ask.asked === l.name) {
        line.appendChild(accDenyConfirm(l.host, project, (focus) => ask.set(null, focus), { server: l.name, beforeOpen: ask.beforeOpen }));
      }
    }
    // #448: a saved token that is no longer in the project, or a choice to make: its fix is the project's Library block. Not offered
    // without a project to open.
    if (l.chooseTokens && project) {
      const b = accKey(accEl("button", "btn btn-sm", l.chooseTokens), "mcp:" + l.name, "mcp-choose");
      b.type = "button";
      b.onclick = async () => {
        if (typeof ask.beforeOpen === "function") ask.beforeOpen();
        await accOpenLibrary(project);
      };
      line.appendChild(b);
    }
    box.appendChild(line);
  }
  if (m.note) box.appendChild(accEl("div", "t-sm muted ac-ref-note", m.note));
  return box;
}

// accBringHomeRequest: start the return for the session's profile (one clone per profile) on the fast-forward-only
// profile route, not the session's forced one: a box/<b> the host moved on its own is never overwritten from here. The
// server answers 202 once it runs, or why it will not (409: not a clone, or a return already running). The refusal
// text goes in a toast as text.
async function accBringHomeRequest(s) {
  try {
    await api("/api/profiles/" + encodeURIComponent(s.agent) + "/bring-home", { method: "POST" });
  } catch (e) {
    showToast("Bring work home failed: " + (e && e.message ? e.message : "unknown error"), { error: true });
    return;
  }
  showToast("Bringing work home\u2026");
  // When it ends, the sidebar's count and the not-home lines are read again. A phone shows neither.
  if (typeof cameHomeStarted === "function" && !mobileActive(window.innerWidth)) cameHomeStarted(s.agent);
}

// accBringHome: "Bring work home now" for a clone session. aria-disabled (never [disabled], as accBtn) while its own
// request is out; the press is refused then, so a double press starts one return.
function accBringHome(s) {
  const b = accEl("button", "btn btn-sm ac-home", "Bring work home now");
  b.type = "button";
  if (accReturning.has(s.id)) b.setAttribute("aria-disabled", "true");
  b.onclick = async () => {
    if (accReturning.has(s.id)) return;
    accReturning.add(s.id);
    b.setAttribute("aria-disabled", "true");
    try { await accBringHomeRequest(s); } finally {
      accReturning.delete(s.id);
      b.removeAttribute("aria-disabled");
      // A repaint while the request was out drew a new, aria-disabled button; this one is detached. Paint again.
      const v = accViews.get(s.id);
      if (v) v(true);
    }
  };
  return b;
}

// accBtn: a row button. While the session has a request out it is aria-disabled and refuses the press; it is never
// [disabled], which would drop the keyboard to <body>. `why` is the reason it cannot act, in its title.
function accBtn(text, off, why, fn, sid, conn, act) {
  const b = accKey(accEl("button", "btn btn-sm", text), conn, act);
  b.type = "button";
  if (off) {
    b.setAttribute("aria-disabled", "true");
    if (why) b.title = why;
  }
  b.onclick = () => { if (!off && !accBusy.has(sid)) fn(); };
  return b;
}

// accSSOCell: the SSO cell. The broker's expired flag is red (an error). Otherwise what the connection's recorded
// sign-in says (accessmodel's ssoWhen): "ok" green, a warning bold, a plain note plain. Never amber: that is for an
// agent blocked on the user. Then today's valid / dash. Sign in sits in the cell when the sign-in needs it, unless the
// sign-in card below the row (an agent waiting on it) is already the way in. `owned` says it is.
function accSSOCell(r, ctx, owned) {
  const w = r.ssoWhen;
  let content;
  if (r.sso === "expired") content = [accEl("span", "c-red", r.sso)];
  else if (w) {
    const cls = w.tone === "ok" ? "c-ok" : w.tone === "warn" ? "w-600" : "";
    content = cls ? [accEl("span", cls, w.text)] : w.text;
  } else content = r.sso === "valid" ? [accEl("span", "c-ok", r.sso)] : r.sso || "\u2014";
  const cell = accCell("SSO", content);
  if (w && w.needsSignIn && !owned) {
    const { sid } = ctx;
    const e = accSignIns.get(sid);
    const off = accSignInWaiting(e);
    const b = accBtn("Sign in", off, "A sign-in is in progress.", () => accSignIn(sid, r.name), sid, r.name, "signin");
    b.setAttribute("aria-label", "Sign in to " + r.name);
    cell.appendChild(b);
  }
  return cell;
}

function accRowBlock(r, ctx, owned) {
  const { sid, repaint, rowByName } = ctx;
  const blk = accEl("div", "ac-blk");
  const row = accEl("div", "ac-conn");

  // The first cell: the name (and PROD), the sub-line, then the window lines. The lines say what the account's
  // write access did last: it ended (muted), and credentials issued before still work (red: they are write).
  const id = accEl("div", "ac-cell");
  const nm = accEl("span", "ac-name");
  const name = accEl("span", "mono t-md w-500 ellipsis", r.name);
  name.title = r.name;
  nm.appendChild(name);
  if (r.prod) nm.appendChild(accEl("span", "chip chip-prod", "PROD"));
  id.appendChild(nm);
  if (r.sub) {
    const sub = accEl("span", "t-sm muted ellipsis", r.sub);
    sub.title = r.sub;
    id.appendChild(sub);
  }
  if (r.window && r.window.ended) id.appendChild(accEl("span", "ac-note t-sm muted", r.window.ended));
  if (r.window && r.window.leftover) id.appendChild(accEl("span", "ac-note t-sm c-red", r.window.leftover));
  row.appendChild(id);

  const tone = (cls, text) => [accEl("span", cls, text)];
  const time = (t) => (t ? tone("tnum", t) : "—");
  if (r.kind === "aws") {
    row.appendChild(accCell("Scope", r.scope === "read" ? r.scope : tone("c-red w-500", r.scope)));
    row.appendChild(accSSOCell(r, ctx, owned));
    row.appendChild(accCell("Last credential", time(r.last)));
  } else {
    row.appendChild(accCell("Scope", r.scope || "—"));
    row.appendChild(accCell("Status", r.status === "ok" ? tone("c-ok", r.status) : r.status || "—"));
    row.appendChild(accCell(r.kind === "github" ? "Last token" : "Last fetch", time(r.last)));
  }

  // No Drop here: the pane's one Drop now is the banner's. A closed connection offers Elevate…, an open one near
  // its end offers Extend.
  const acts = accEl("div", "ac-acts");
  const busy = accBusy.has(sid);
  const openPanel = () => {
    const cur = rowByName(r.name);
    const w = cur && cur.grant ? cur.grant.windows : [];
    accDrafts.set(sid, { conn: r.name, minutes: w[0] || 0, reason: "", typed: "" });
    accErrs.delete(sid);
    ctx.focusReason = true;
    accLoad(sid, true); // the host-session list and any blocker are read when the panel opens
    repaint(true);
  };
  const g = r.grant;
  if (r.actions.includes("elevate")) acts.appendChild(accBtn("Elevate…", busy || !!(g && g.blockedText), g && g.blockedText, openPanel, sid, r.name, "elevate"));
  if (r.actions.includes("extend")) acts.appendChild(accBtn("Extend", busy, "", openPanel, sid, r.name, "extend"));
  row.appendChild(acts);
  blk.appendChild(row);

  // Under the row, as the frame draws the base-role note: one line each, pulled up into the row's padding.
  const line = (cls, text, title) => {
    const n = accEl("div", "ac-connnote");
    const t = accEl("span", cls, text);
    if (title) t.title = title;
    n.appendChild(t);
    blk.appendChild(n);
  };
  if (r.kind === "aws") {
    if (r.base) line("t-sm muted", "Base role: " + r.base, r.baseTitle);
    if (r.stat) line("t-sm c-red", r.stat);
  }
  return blk;
}

// accPanel: the inline grant panel under a connection's row. The draft is the
// module's, so a repaint (or a remount) rebuilds it with what was typed.
function accPanel(r, d, ctx) {
  const { sid, repaint, rowByName } = ctx;
  const g = r.grant;
  const box = accEl("div", "ac-panel");
  box.setAttribute("role", "group");
  box.setAttribute("aria-label", (g.extend ? "Extend write access" : "Grant write access") + " · " + r.name);

  const lead = accEl("p", "t-md");
  lead.append(document.createTextNode((g.extend ? "Extend write on " : "Grant write on ")));
  lead.appendChild(accEl("span", "mono w-500", r.name));
  lead.append(document.createTextNode(" to this session. Credentials already issued stay valid until they expire."));
  box.appendChild(lead);

  if (!g.windows.includes(d.minutes)) d.minutes = g.windows[0] || 0;
  const fields = accEl("div", "ac-pfields");

  const wcol = accEl("div", "ac-pcol");
  wcol.appendChild(accEl("span", "t-sm muted", "Window"));
  const seg = accEl("div", "seg");
  seg.setAttribute("role", "group");
  seg.setAttribute("aria-label", "Window");
  const segBtns = g.windows.map((w) => {
    const b = accKey(accEl("button", "seg-item", w + " min"), r.name, "window-" + w);
    b.type = "button";
    b.onclick = () => { d.minutes = w; sync(); };
    seg.appendChild(b);
    return [w, b];
  });
  wcol.appendChild(seg);
  fields.appendChild(wcol);

  const rcol = accEl("div", "ac-pcol ac-pgrow");
  const rlab = accEl("label", "t-sm muted", "Reason (recorded)");
  const reason = accEl("input", "input");
  reason.type = "text";
  reason.maxLength = 200;
  reason.autocomplete = "off";
  reason.dataset.ac = "reason";
  reason.id = "ac-reason-" + sid;
  rlab.htmlFor = reason.id;
  reason.value = d.reason;
  reason.oninput = () => { d.reason = reason.value; sync(); };
  rcol.append(rlab, reason);
  fields.appendChild(rcol);

  let typed = null;
  if (g.needLabel) {
    const lcol = accEl("div", "ac-pcol ac-pgrow");
    const llab = accEl("label", "t-sm muted");
    llab.append(document.createTextNode("Type "));
    llab.appendChild(accEl("span", "mono", g.label));
    llab.append(document.createTextNode(" to confirm"));
    typed = accEl("input", "input mono");
    typed.type = "text";
    typed.autocomplete = "off";
    typed.spellcheck = false;
    typed.dataset.ac = "typed";
    typed.id = "ac-typed-" + sid;
    llab.htmlFor = typed.id;
    typed.value = d.typed;
    typed.oninput = () => { d.typed = typed.value; sync(); };
    lcol.append(llab, typed);
    fields.appendChild(lcol);
  }
  box.appendChild(fields);

  if (r.hostWarning.length) {
    const warn = accEl("div", "ac-warn");
    warn.appendChild(accEl("div", "", "These sessions run on the host and can bypass elevation controls:"));
    const ul = accEl("ul");
    for (const h of r.hostWarning) ul.appendChild(accEl("li", "", h));
    warn.appendChild(ul);
    box.appendChild(warn);
  }
  for (const why of [g.blocked, g.blockedText]) if (why) box.appendChild(accEl("div", "ac-warn", why));
  if (!g.windows.length) box.appendChild(accEl("div", "ac-warn", "This binding allows no window of 30 minutes or more."));
  // #392: the apply step, the production refusal or the red line (design 5.5). Grant stays as it was: the server decides.
  const gl = accDep("guardrailPanelLines", "./elevation.js")(g);
  if (gl.refusal || gl.danger) {
    const warn = accEl("div", gl.danger ? "ac-warn ac-danger" : "ac-warn", gl.refusal ? gl.refusal.text : gl.danger);
    if (gl.refusal && gl.refusal.command) {
      warn.append(document.createTextNode(" "));
      warn.appendChild(accEl("code", "mono", gl.refusal.command));
      warn.append(document.createTextNode(gl.refusal.tail + " "));
      const copy = accEl("button", "btn btn-sm btn-ghost", "Copy");
      copy.type = "button";
      copy.setAttribute("aria-label", "Copy " + gl.refusal.command);
      copy.onclick = () => accDep("guardrailCopy", "./elevation.js")(gl.refusal.command);
      warn.appendChild(copy);
    }
    box.appendChild(warn);
  }
  box.appendChild(accEl("p", "t-sm muted", "Role: " + g.role));
  // What this window can reach beyond the base role: the user must see the opt-ins and the PassRole limit.
  const reach = (lead, name, tail) => {
    const p = accEl("p", "t-sm muted");
    p.append(document.createTextNode(lead));
    p.appendChild(accEl("span", "mono", name));
    if (tail) p.append(document.createTextNode(tail));
    box.appendChild(p);
  };
  if (g.boxPrefix) reach("Can read objects in buckets named ", g.boxPrefix + "*");
  if (g.passRolePrefix) reach("Can pass roles named ", g.passRolePrefix + "*", ". Code running as one of these roles is not bound by this window's blocks");
  else box.appendChild(accEl("p", "t-sm muted", "Cannot pass IAM roles (set pass_role_prefix to allow Lambda/ECS applies)"));
  // #307: bucket policies, ACLs and public access blocks are denied in the window except on box buckets.
  if (g.boxPrefix) reach("Can change bucket policies, ACLs and public access blocks only on buckets named ", g.boxPrefix + "*", ", so those can be made public");
  else box.appendChild(accEl("p", "t-sm muted", "Cannot change bucket policies, ACLs or public access blocks"));
  // #324: the other denied data's resource policies are denied in every window, with no exception; KMS is not.
  box.appendChild(accEl("p", "t-sm muted", "Cannot change the resource policies of DynamoDB tables, SSM parameters or secrets. KMS key policies and grants can still change"));
  // #392: with the guardrail attached the window cannot delete data or schedule a key's deletion.
  if (gl.cannot) box.appendChild(accEl("p", "t-sm muted", gl.cannot));
  // #331: with the guardrail attached, a role or user the agent creates must carry the workload boundary.
  if (g.allowIAM) {
    box.appendChild(accEl("div", "ac-warn", "With IAM changes allowed, the agent can create and use its own roles and change existing ones, so this window's blocks are advisory." +
      (g.guardrailAttached || g.guardrailDeletesAllowed ? " Roles and users it creates must carry the permissions boundary agentbox-workload-boundary; existing ones are not bound by it." : "")));
  }

  const hint = accEl("p", "ac-hint t-sm muted");
  box.appendChild(hint);
  const err = accEl("p", "ac-err t-sm", accErrs.get(sid) || "");
  err.setAttribute("role", "alert");
  err.hidden = !err.textContent;
  box.appendChild(err);

  // Both buttons are aria-disabled, never [disabled], while a request is out or the form is incomplete: the keyboard
  // may be on either, and a disabled button would drop it to <body>. Cancel refuses a press while busy; Grant's
  // refusal is accGrant's own (it re-checks the form and the busy set).
  const btns = accEl("div", "ac-pbtns");
  const cancel = accKey(accEl("button", "btn", "Cancel"), r.name, "cancel");
  cancel.type = "button";
  if (accBusy.has(sid)) cancel.setAttribute("aria-disabled", "true");
  cancel.onclick = () => { if (accBusy.has(sid)) return; accDrafts.delete(sid); accErrs.delete(sid); repaint(true); };
  const grant = accKey(accEl("button", "btn btn-primary"), r.name, "grant");
  grant.type = "button";
  const doGrant = () => accGrant(sid, rowByName(r.name), repaint);
  grant.onclick = doGrant;
  btns.append(cancel, grant);
  box.appendChild(btns);

  const HINTS = {
    reason: "A reason is required. It is recorded in the audit log.",
    "reason-long": "The reason is at most 200 characters.",
    label: "Type the label exactly, including its case.",
    busy: "Sending…",
    minutes: "Pick a window.",
  };
  // One place decides what is pressed and whether Grant is live, so the look and
  // the real state cannot disagree. A double click sends one request: accGrant
  // refuses while accBusy holds the session.
  function sync() {
    for (const [w, b] of segBtns) b.setAttribute("aria-pressed", w === d.minutes ? "true" : "false");
    const busy = accBusy.has(sid);
    const fs = grantFormState({ minutes: d.minutes, reason: d.reason, typed: d.typed, prod: g.needLabel, label: g.label, busy });
    const ok = fs.valid && !g.blocked && !g.blockedText;
    grant.textContent = (g.extend ? "Extend" : "Grant write") + (d.minutes ? " · " + d.minutes + " min" : "");
    if (ok) grant.removeAttribute("aria-disabled"); else grant.setAttribute("aria-disabled", "true");
    // At work, not closed: the kit dims aria-disabled but not aria-busy.
    if (busy) grant.setAttribute("aria-busy", "true"); else grant.removeAttribute("aria-busy");
    hint.textContent = ok ? "" : HINTS[fs.why] || "";
  }
  const onEnter = (e) => { if (e.key === "Enter" && grant.getAttribute("aria-disabled") !== "true") { e.preventDefault(); doGrant(); } };
  reason.onkeydown = onEnter;
  if (typed) typed.onkeydown = onEnter;
  sync();
  return box;
}

function accCreds(m, s, ctx) {
  const { sid } = ctx;
  const card = accEl("section", "card ac-creds");
  card.appendChild(accCardHead("Cloud credentials", m.creds.head ? accEl("span", "t-sm muted tnum", m.creds.head) : null));
  const d = accDrafts.get(sid);
  for (const r of m.creds.rows) {
    // The agent's own sign-in card (renderSSOBody) owns the row it hangs under while the agent waits on a sign-in.
    const forRow = m.creds.ssoFor === r.name && r.kind === "aws";
    const owned = forRow && s.need === "sso";
    const blk = accRowBlock(r, ctx, owned);
    const e = accSignIns.get(sid);
    const flow = !owned && r.kind === "aws" && e && e.conn === r.name && accSignInShown(e, Date.now(), !!(r.ssoWhen && r.ssoWhen.needsSignIn))
      ? ssoFlowNodes(accSignInSso(e), r.name, () => accSignIn(sid, r.name)) : [];
    if (owned) {
      const wrap = accEl("div", "ac-sso");
      wrap.appendChild(renderSSOBody(s, { bare: true }));
      blk.appendChild(wrap);
    } else if (flow.length) {
      const wrap = accEl("div", "ac-sso");
      wrap.append(...flow);
      blk.appendChild(wrap);
    } else if (forRow) {
      const wrap = accEl("div", "ac-sso");
      wrap.appendChild(accEl("p", "t-sm muted", "AWS sign-in expired. The sign-in card appears here once the agent is no longer waiting on a prompt."));
      blk.appendChild(wrap);
    }
    if (d && d.conn === r.name && r.grant) blk.appendChild(accPanel(r, d, ctx));
    card.appendChild(blk);
  }
  return card;
}

// accEventRow: one credential event (§A3, §E4). The tone of an Outcome sits on a span in an unclassed cell: a mint is
// green, a broker error red, any other word (a refusal is containment working) muted; a person's decision is plain
// text. "yes" in Elevated is red 500, "no" plain, an approval's blank. Only the model's tint rows are tinted.
function accEventRow(e, nowMs) {
  const tr = accEl("tr", e.tint ? "is-elevated" : "");
  tr.appendChild(accEl("td", "sub tnum", accEventTime(e.ts, nowMs)));
  tr.appendChild(accEl("td", "sub", e.provider));
  const subj = accEl("td", "ac-subj");
  if (e.provider === "approval") {
    // "granted 30 min on culipulse-prod": the name is the part after the first " on ", mono as everywhere else.
    const at = e.subject.indexOf(" on ");
    if (at >= 0) accFill(subj, [e.subject.slice(0, at + 4), accEl("span", "mono t-sm", e.subject.slice(at + 4))]);
    else subj.textContent = e.subject;
  } else {
    subj.appendChild(accEl("span", "mono t-sm", e.subject));
  }
  if (e.detail) {
    subj.appendChild(accEl("span", "muted", " · “" + e.detail + "”"));
    subj.title = e.detail;
  }
  // A mint made under a full-access acknowledgement: a tag, and the gate's verdict in the cell's title.
  if (e.fullAccess) {
    subj.appendChild(accEl("span", "c-red t-sm w-500", " \u00b7 full access"));
    subj.title = e.fullAccess;
  }
  tr.appendChild(subj);
  const out = accEl("td");
  if (e.provider === "approval") out.textContent = e.outcome;
  else if (e.outcome) out.appendChild(accEl("span", e.tone === "ok" ? "c-ok" : e.tone === "bad" ? "c-red" : "muted", e.outcome));
  tr.appendChild(out);
  const el = accEl("td");
  if (e.elevatedText === "yes") el.appendChild(accEl("span", "c-red w-500", "yes"));
  else el.textContent = e.elevatedText;
  tr.appendChild(el);
  return tr;
}

function accEventsCard(m, d, nowMs, sid) {
  const card = accEl("section", "card ac-events");
  const full = accKey(accEl("button", "link t-sm", "Full history in Audit"), "", "audit");
  full.type = "button";
  full.onclick = () => openAudit({ session: sid });
  card.appendChild(accCardHead("Recent credential events", accEl("span", "t-sm muted", "Last " + ACCESS_EVENTS + " ·"), full));
  if (!m.events.length) {
    const loading = !(d && (d.loaded || d.failed));
    const empty = accEl("div", "ac-empty", loading ? undefined : d.failed && !d.loaded ? "Could not read the credential log." : "No credential events yet.");
    if (loading) empty.appendChild(pendingLine("Loading…"));
    card.appendChild(empty);
    return card;
  }
  const table = accEl("table", "tbl ac-tbl");
  const thead = accEl("thead");
  const hr = accEl("tr");
  for (const h of ["Time", "Provider", "Subject", "Outcome", "Elevated"]) {
    const th = accEl("th", "", h);
    th.setAttribute("scope", "col");
    hr.appendChild(th);
  }
  thead.appendChild(hr);
  const body = accEl("tbody");
  for (const e of m.events) body.appendChild(accEventRow(e, nowMs));
  table.append(thead, body);
  card.appendChild(table);
  if (d && d.loaded && !m.approvalsKnown && m.creds.rows.length) {
    card.appendChild(accEl("div", "ac-empty", "Write-window decisions are unavailable right now."));
  }
  return card;
}

// --- the view --------------------------------------------------------------------

function mountAccess(host, sid0) {
  let sid = sid0;
  let disposed = false;
  let model = null;
  let lastSsoFor = "";
  const ctx = { sid, focusReason: false, repaint: null, rowByName: (name) => (model ? model.creds.rows.find((r) => r.name === name) : null) };
  const wrap = accEl("div", "ac-wrap");
  const slots = { cont: accEl("div"), creds: accEl("div"), events: accEl("div") };
  const keys = { cont: "", creds: "", events: "" };
  wrap.append(slots.cont, slots.creds, slots.events);
  host.replaceChildren(wrap);

  // A field of the grant panel has focus: leave the credentials section alone.
  const typing = () => {
    const a = document.activeElement;
    return !!a && host.contains(a) && !!a.dataset && !!a.dataset.ac;
  };
  // fill: rebuild a section, and give the control the keyboard was in back to the same one in the new content, by what
  // it is and not by where it sat: a grant field by its data-ac, a button by its connection and action (accKey). A
  // button of the SSO card (app.js's, so it has no key) is found by its place among the section's unkeyed buttons. A
  // control that is gone goes to its connection's own Elevate… or Extend (a closed panel's Cancel lands on its row's
  // action), and failing that to the view, never to <body> and never to another connection's button.
  const keyed = (b) => !!b.dataset && b.dataset.acAct !== undefined;
  const fill = (slot, node) => {
    const a = document.activeElement;
    const held = !!a && slot.contains(a);
    const field = held && a.dataset ? a.dataset.ac || "" : "";
    const id = held && !field && keyed(a) ? { conn: a.dataset.acConn || "", act: a.dataset.acAct } : null;
    const at = held && !field && !id ? [...slot.querySelectorAll("button")].filter((b) => !keyed(b)).indexOf(a) : -1;
    slot.replaceChildren(...(node ? [node] : []));
    if (!held) return;
    const buttons = [...slot.querySelectorAll("button")];
    const find = (conn, act) => buttons.find((b) => keyed(b) && (b.dataset.acConn || "") === conn && b.dataset.acAct === act);
    let next = null;
    if (field) next = slot.querySelector('[data-ac="' + field + '"]');
    else if (id) next = find(id.conn, id.act) || (id.conn ? find(id.conn, "elevate") || find(id.conn, "extend") : null);
    else if (at >= 0) next = buttons.filter((b) => !keyed(b))[at];
    (next || host).focus({ preventScroll: true });
  };

  function paint(force) {
    if (disposed) return;
    const s = lastSessions.find((x) => x.id === sid);
    if (!s) {
      keys.cont = keys.creds = keys.events = "";
      fill(slots.cont, accEl("div", "ac-empty", "This session is no longer listed."));
      fill(slots.creds, null);
      fill(slots.events, null);
      return;
    }
    const d = accData.get(sid) || null;
    const tab = typeof terminalTabFor === "function" ? terminalTabFor(sid) : null;
    const usage = tab && typeof tab.usage === "function" ? tab.usage() : null;
    const now = Date.now();
    model = accessModel({ session: s, aws: d && d.aws, egress: d && d.egress,
      meta: { box_runtime: typeof boxRuntime === "string" ? boxRuntime : "", profile: typeof profiles !== "undefined" && Array.isArray(profiles) ? profiles.find((p) => p.name === s.agent) || null : null }, usage, nowMs: now, desktop: true, // pane views are desktop-only
      notHome: s.clone_of && typeof sessionNotHomeLine === "function" ? sessionNotHomeLine(s) : "" });
    ctx.sid = sid;
    ctx.repaint = paint;

    // A confirm for a host that is no longer on the list, or no longer offered, has nothing to ask about.
    const ask = accDenyAsk.get(sid);
    if (ask && !(model.containment.refused && model.containment.refused.items.some((i) => i.host === ask && i.allow))) accDenyAsk.delete(sid);
    // The same for an MCP server's confirm (#409).
    const askMCP = accDenyMCP.get(sid);
    if (askMCP && !(model.containment.mcp && model.containment.mcp.lines.some((l) => l.name === askMCP && l.allow))) accDenyMCP.delete(sid);
    const k1 = JSON.stringify([model.containment, s.exited ? 1 : 0, s.runtime, accDenyAsk.get(sid) || "", accDenyMCP.get(sid) || ""]);
    if (force || k1 !== keys.cont) {
      keys.cont = k1;
      fill(slots.cont, accContainment(model.containment, s));
      const want = accDenyFocus.get(sid);
      accDenyFocus.delete(sid);
      const b = want && [...slots.cont.querySelectorAll("button")].find((x) => x.dataset.acAct === want.act && (x.dataset.acConn || "") === want.conn);
      if (b) b.focus({ preventScroll: true });
    }

    // A draft whose connection can no longer be elevated is dropped.
    const dr = accDrafts.get(sid);
    if (dr) {
      const r = model.creds.rows.find((x) => x.name === dr.conn);
      if (!r || !r.grant) accDrafts.delete(sid);
    }
    const sso = s.need === "sso" && model.creds.ssoFor ? JSON.stringify([ssoModel(s), ssoStarting.has(sid)]) : "";
    const hasCreds = model.creds.rows.length > 0;
    const si = accSignIns.get(sid);
    const sir = si && model.creds.rows.find((x) => x.name === si.conn);
    // A line the flow no longer needs: an ok the daemon no longer keeps, or a failure or host command once the row is signed in.
    if (si && !accSignInShown(si, now, !!(sir && sir.ssoWhen && sir.ssoWhen.needsSignIn))) accSignIns.delete(sid);
    const flow = accSignIns.get(sid);
    const k2 = JSON.stringify([model.creds, sso, s.need === "sso", accDrafts.get(sid) ? accDrafts.get(sid).conn : "",
      accBusy.has(sid), accErrs.get(sid) || "", flow ? [flow.conn, flow.starting, flow.command, flow.login] : 0]);
    if (!hasCreds) {
      if (keys.creds !== "-") { keys.creds = "-"; fill(slots.creds, null); }
    } else if ((force || k2 !== keys.creds) && (force || !typing())) {
      keys.creds = k2;
      fill(slots.creds, accCreds(model, s, ctx));
      if (ctx.focusReason) {
        ctx.focusReason = false;
        const f = host.querySelector('[data-ac="reason"]');
        if (f) f.focus();
      }
    }

    const k3 = JSON.stringify([model.events, model.approvalsKnown, hasCreds, d ? [d.loaded, d.failed] : 0, new Date(now).getDate()]);
    if (!hasCreds && !model.events.length) {
      if (keys.events !== "-") { keys.events = "-"; fill(slots.events, null); }
    } else if (force || k3 !== keys.events) { keys.events = k3; fill(slots.events, accEventsCard(model, d, now, sid)); }

    if (lastSsoFor && !model.creds.ssoFor) accLoad(sid, true); // signed in: re-read the status
    lastSsoFor = model.creds.ssoFor;
  }

  accViews.set(sid, paint);
  accLoad(sid, true);
  accSignInWatch(sid); // a sign-in pressed before this view was remounted is still being read
  paint(true);

  return {
    update(next) {
      if (next && next !== sid) {
        if (accViews.get(sid) === paint) { accViews.delete(sid); accSignInStop(sid); }
        sid = next;
        accViews.set(sid, paint);
        accSignInWatch(sid);
        keys.cont = keys.creds = keys.events = "";
        // Focus in the old session's grant panel would make typing() hold the
        // credentials section back, leaving that panel (and its Enter) under
        // the new session's containment card. Drop the focus and repaint it
        // all; drafts are keyed by sid, so each session keeps its own.
        const a = document.activeElement;
        if (a && host.contains(a) && typeof a.blur === "function") a.blur();
        ctx.focusReason = false;
        accLoad(sid, false);
        paint(true);
        return;
      }
      accPrune();
      accLoad(sid, false);
      paint(false);
    },
    dispose() {
      disposed = true;
      if (accViews.get(sid) === paint) { accViews.delete(sid); accSignInStop(sid); }
    },
  };
}

paneViewRenderers.access = mountAccess;
