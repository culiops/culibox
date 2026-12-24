"use strict";

// Running a connection's apps without a sign-in, on the page: the dialog (index.html's #unatt-modal), the connection's line on Credentials, and
// the setups that no connection shows. What each says is unattmodel.js's; the answers are the server's (/api/unattended,
// internal/web/unattended_api.go), read and changed from this page's signed-in session only.
//
// A press other than Check gives or takes the apps' access, so the dialog is held open until the server has answered. Nothing is posted by
// itself: a Turn on that is refused with a new list shows the list and waits.
//
// Classic script: every top-level name starts with unatt/UNATT_. unattmodel.js is read bare; so are, at call time, app.js's api and copyText,
// shell.js's askConfirm, credentials.js's renderCredentials, credView and credWidthHold, and pfv-apps.js's pfappRepaint.

const UNATT_ID = "unatt-modal";

// unattViews: connection -> the last answer about it, a view, {missing} or {error}. The lines on Credentials and the offer on an app's card are
// drawn from it, so what one place read or changed shows in the others.
const unattViews = new Map();
// unattTurns: connection -> how many presses were sent and answered. An answer to a read that a press overtook is old: it is dropped.
const unattTurns = new Map();
// unattList: the setups that no connection shows: the last answer (null until read), the one whose Turn off is out, and
// the last refusal's {title, text} by id.
const unattList = { reply: null, busy: "", errs: {} };
// unattSt: the open dialog's state (unattNew), null while it is closed.
let unattSt = null;
// unattSeq: only the newest read of the whole tab is drawn.
let unattSeq = 0;

const unattPath = (connection, op) => "/api/unattended/" + encodeURIComponent(connection) + (op ? "/" + op : "");
const unattGet = (path) => api(path, { credentials: "same-origin" });
const unattPost = (path, body) => api(path, { method: "POST", credentials: "same-origin", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body || {}) });

function unattMk(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text != null) e.textContent = text;
  return e;
}

function unattMkBtn(label, cls, go, key) {
  const b = unattMk("button", cls, label);
  b.type = "button";
  b.onclick = () => go(b);
  if (key) b.dataset.k = key;
  return b;
}

// --- the answers -------------------------------------------------------------------------------------------------------------------------

// unattRead: one connection's answer, kept. A server without it, and a connection it does not know, are "missing": nothing is shown for them.
async function unattRead(connection) {
  const turn = unattTurns.get(connection) || 0;
  let v;
  try {
    v = await unattGet(unattPath(connection));
  } catch (e) {
    v = e && e.status === 404 ? { missing: true } : { error: e && e.message ? String(e.message) : "no answer" };
  }
  if ((unattTurns.get(connection) || 0) !== turn) return unattViews.get(connection) || v;
  unattViews.set(connection, v);
  return v;
}

const unattTurn = (connection) => unattTurns.set(connection, (unattTurns.get(connection) || 0) + 1);

// unattKeep: a change made here: the places that show it are drawn again.
function unattKeep(connection, view) {
  if (unattIsView(view)) unattViews.set(connection, view);
  unattRepaintCreds();
  if (typeof pfappRepaint === "function") pfappRepaint();
}

// unattAppsAgain: a press gave or took the apps' access, or came some of the way: the app's card and the run page say how that stands, so they
// are read again.
function unattAppsAgain() {
  if (typeof pfappOwnChanged === "function") pfappOwnChanged();
  if (typeof apprunOwnChanged === "function") apprunOwnChanged();
}

// unattRepaintCreds: Credentials drawn again from what it holds. Not over a question that is being answered there, or a typed passphrase.
function unattRepaintCreds() {
  if (typeof credView === "undefined" || !credView || typeof renderCredentials !== "function") return;
  const host = document.getElementById("creds-body");
  if (host && !credWidthHold(host)) renderCredentials(credView);
}

// unattLoadCreds: Credentials was read: the state of each AWS connection, and the setups that none of them shows.
async function unattLoadCreds(entries) {
  const listed = unattObjs(unattList.reply && unattList.reply.setups).map((s) => s.id);
  for (const id of Object.keys(unattList.errs)) if (!listed.includes(id)) delete unattList.errs[id];
  await unattReadAll((Array.isArray(entries) ? entries : []).map((e) => e && e.name).filter((n) => typeof n === "string" && n !== ""));
}

// unattAgain: after a Turn off, on a connection's line or in the list: each can change what the other shows.
const unattAgain = () => unattReadAll([...unattViews].filter(([, v]) => !(v && v.missing)).map(([name]) => name));

// unattReadAll: these connections and the list are read. Drawn once, when all have answered, and only when something is new. A list that could
// not be read keeps its setups, each with its Turn off.
async function unattReadAll(names) {
  const seq = ++unattSeq;
  const was = JSON.stringify([[...unattViews], unattList.reply]);
  const [reply] = await Promise.all([
    unattGet("/api/unattended").catch((e) => (e && e.status === 404 ? null : { setups: unattList.reply && unattList.reply.setups, error: "The setups for running without a sign-in could not be read: " + (e && e.message ? e.message : "no answer") })),
    ...names.map(unattRead),
  ]);
  if (seq !== unattSeq) return;
  unattList.reply = reply;
  if (JSON.stringify([[...unattViews], unattList.reply]) !== was) unattRepaintCreds();
}

// --- on Credentials ---------------------------------------------------------------------------------------------------------------------

// unattRowNode: a connection's line under its row or in its card, with Manage and Turn off; null when there is nothing to say.
function unattRowNode(connection) {
  const r = unattRow(unattViews.get(connection) || null);
  if (!r) return null;
  const el = unattMk("div", "unatt-row");
  const line = unattMk("p", "unatt-line t-sm");
  line.append(unattMk("span", "unatt-state" + (r.tone ? " is-" + r.tone : ""), r.text));
  for (const b of r.buttons) {
    const go = b.id === "off" ? () => unattTurnOffAsk(connection) : () => unattOpen(connection);
    const btn = unattMkBtn(b.label, "btn btn-ghost btn-sm", go);
    btn.setAttribute("aria-label", b.label + ": running without a sign-in on " + connection);
    line.append(" ", btn);
  }
  el.append(line, ...r.details.map((t) => unattMk("p", "unatt-detail t-sm" + (r.tone === "bad" ? "" : " muted"), t)));
  return el;
}

// unattSetupsNode: the setups that no connection shows, each with its own Turn off; null when there are none.
function unattSetupsNode() {
  const s = unattSetups(unattList.reply) || { items: [], error: "" };
  // One that is gone from the list after its Turn off, but not all went well: only these words say so.
  const gone = Object.entries(unattList.errs).filter(([id]) => !s.items.some((i) => i.id === id)).map(([, e]) => e.title + ": " + e.text);
  if (!s.items.length && !s.error && !gone.length) return null;
  const sec = unattMk("section", "sec unatt-setups");
  sec.dataset.group = "unattended";
  sec.setAttribute("aria-label", "Running without a sign-in");
  sec.append(unattMk("h2", "t-md w-600", "Running without a sign-in"));
  const err = (el, text) => {
    const p = unattMk("p", "unatt-err t-sm", text);
    p.setAttribute("role", "alert");
    el.append(p);
  };
  for (const text of [s.error, ...gone].filter(Boolean)) err(sec, text);
  for (const i of s.items) {
    const el = unattMk("div", "unatt-setup");
    el.dataset.setup = i.id;
    el.append(unattMk("p", "unatt-setup-title t-sm", i.title), unattMk("p", "unatt-setup-text t-sm", i.text));
    if (i.where) el.append(unattMk("p", "t-sm muted", i.where));
    if (i.anchor) el.append(unattMk("p", "unatt-arn mono t-sm muted", i.anchor));
    const out = unattList.busy === i.id;
    const b = unattMkBtn(out ? "Turning off…" : "Turn off", "btn btn-sm", () => unattSetupOff(i));
    b.setAttribute("aria-label", "Turn off: " + i.title + (i.where ? ", " + i.where : ""));
    if (out) b.setAttribute("aria-busy", "true");
    b.disabled = unattList.busy !== "";
    el.append(b);
    if (unattList.errs[i.id]) err(el, unattList.errs[i.id].text);
    sec.append(el);
  }
  return sec;
}

// unattSetupOff: Turn off of one of them, after the one question. The answer is the list that is left.
async function unattSetupOff(item) {
  if (unattList.busy !== "" || !(await askConfirm(unattSetupAsk(item, unattViews.get(item.connection))))) return;
  unattList.busy = item.id;
  delete unattList.errs[item.id];
  unattRepaintCreds();
  unattTurn(item.connection);
  try {
    unattList.reply = await unattPost("/api/unattended/setups/" + encodeURIComponent(item.id) + "/off");
  } catch (e) {
    unattList.errs[item.id] = { title: item.title, text: e && e.message ? String(e.message) : "It could not be turned off" };
  }
  unattTurn(item.connection);
  unattList.busy = "";
  unattRepaintCreds();
  unattAppsAgain();
  await unattAgain();
}

// --- the dialog -------------------------------------------------------------------------------------------------------------------------

// unattHeld: a press that changes something is out: its answer is shown here, so the dialog stays.
const unattHeld = () => !!unattSt && ["start", "on", "off"].includes(unattSt.busy);

function unattWire(d) {
  if (d.__unattWired) return;
  d.__unattWired = true;
  d.addEventListener("close", () => { unattSt = null; });
  d.addEventListener("cancel", (e) => { if (unattHeld()) e.preventDefault(); });
  // Before shell.js's own listener, which closes a dialog on a click beside it.
  d.addEventListener("click", (e) => { if (e.target === d && unattHeld()) e.stopImmediatePropagation(); }, true);
}

// unattOpen: the dialog of a connection, with what is known of it while it is read again (not when a press follows at once). true when shown.
function unattOpen(connection, pressed) {
  const d = document.getElementById(UNATT_ID);
  if (!d || typeof connection !== "string" || connection === "") return false;
  unattWire(d);
  unattSt = unattNew(connection, unattViews.get(connection));
  unattPaint();
  if (!d.open) d.showModal();
  if (pressed !== true) unattReadInto(unattSt);
  return true;
}

// unattReadInto: the state is read again; the words of a refusal stay over it.
async function unattReadInto(st) {
  const v = await unattRead(st.connection);
  unattKeep(st.connection, v);
  if (st !== unattSt || st.busy !== "") return;
  if (unattIsView(v)) unattTakeView(st, v);
  else {
    st.view = null;
    st.err = st.err || (v.error ? "This could not be read: " + v.error : "This connection is not there any more, or this CuliBox cannot run apps without a sign-in");
  }
  unattPaint();
}

// unattTurnOffAsk: Turn off, from the line or from the dialog: the one question, then the dialog with what became of it.
async function unattTurnOffAsk(connection) {
  if (!(await askConfirm(unattOffAsk(connection)))) return;
  if (!unattSt || unattSt.connection !== connection) {
    if (!unattOpen(connection, true)) return;
  }
  unattSend(unattSt, "off");
}

// unattPress: a button of the dialog.
function unattPress(st, id) {
  if (st !== unattSt || st.busy !== "") return undefined;
  if (id === "read") { st.err = ""; unattPaint(); return unattReadInto(st); }
  if (id === "off") return unattTurnOffAsk(st.connection);
  return unattSend(st, id);
}

// unattSend: one press. Check answers with what it found; the others with the state as it is now.
async function unattSend(st, id) {
  if (st.busy !== "") return;
  const body = id === "check" ? unattCheckBody(st) : id === "on" ? unattOnBody(st) : {};
  if (!body) return;
  const apps = () => JSON.stringify(unattDialog(st).apps.map((a) => [a.name, a.actions]));
  const were = apps();
  st.busy = id;
  st.err = "";
  if (id === "check") unattTakeReport(st, null);
  unattPaint();
  let read = false;
  unattTurn(st.connection);
  try {
    const r = await unattPost(unattPath(st.connection, id), body);
    unattTurn(st.connection);
    st.busy = "";
    if (id === "check") {
      unattTakeReport(st, r);
      // One that found all as it was approved counts as the weekly look.
      read = !!st.view && unattStr(st.view.check_late) !== "" && !!st.report && st.report.ok === true;
    } else {
      unattTakeReport(st, null);
      if (id === "off") st.output = "";
      if (unattIsView(r)) unattTakeView(st, r);
      unattKeep(st.connection, r);
    }
  } catch (e) {
    unattTurn(st.connection);
    read = unattRefused(st, e) === "read";
    if (!read && id !== "check") unattKeep(st.connection, st.view);
  }
  if (st === unattSt) {
    unattPaint();
    // On a phone the answer is below the part that shows: a refusal's words, or what a check found:
    // from the apps on, when they are others than before.
    const body = document.getElementById("unatt-body");
    const answer = body.querySelector(st.err !== "" ? ".dlg-err" : id === "check" && apps() !== were ? ".unatt-apps" : ".unatt-steps");
    const list = st.err !== "" && st.before !== null; // the refusal stands over another list
    if (answer) answer.scrollIntoView({ block: st.err !== "" && !list ? "nearest" : "start" });
    // Not on Turn on: a second Enter would take the new list unread.
    if (answer && list) {
      st.kept = "";
      answer.focus({ preventScroll: true });
    }
  }
  if (id !== "check") unattAppsAgain();
  if (id === "off") await unattAgain();
  if (read) await unattReadInto(st);
}

function unattCopied(b, label, ok) {
  b.textContent = ok ? "Copied" : "Could not copy";
  setTimeout(() => { b.textContent = label; }, 1500);
}

// unattSave: the file as a download. The text goes through a Blob: it is never in an address.
function unattSave(file) {
  const url = URL.createObjectURL(new Blob([file.text], { type: "text/plain" }));
  const a = unattMk("a");
  a.href = url;
  a.download = file.name;
  a.hidden = true;
  document.getElementById(UNATT_ID).append(a); // Firefox follows only an anchor that is on the page
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 10000);
}

function unattFileNode(f) {
  const el = unattMk("div", "unatt-file");
  const acts = unattMk("div", "banner-acts");
  acts.append(
    unattMkBtn("Copy", "btn btn-sm", (b) => copyText(f.text, (ok) => unattCopied(b, "Copy", ok)), "copy"),
    unattMkBtn("Download", "btn btn-sm", () => unattSave(f), "download"),
  );
  const more = unattMk("details", "unatt-show");
  more.append(unattMk("summary", "t-sm", "Show the file"), unattMk("pre", "unatt-pre mono t-sm", f.text));
  el.append(unattMk("p", "t-sm muted", f.note), acts, more);
  return el;
}

function unattPasteNode(st, p) {
  const el = unattMk("div", "field unatt-paste");
  const lab = unattMk("label", "field-label", p.label);
  lab.setAttribute("for", "unatt-output");
  const ta = unattMk("textarea", "input");
  ta.id = "unatt-output";
  ta.rows = 4;
  ta.setAttribute("spellcheck", "false");
  ta.dataset.k = "output";
  ta.value = p.value;
  ta.oninput = () => { st.output = ta.value; };
  ta.disabled = st.busy !== "";
  el.append(lab, unattMk("code", "cmd unatt-cmd", p.command), ta);
  return el;
}

function unattStepsNode(steps) {
  const ul = unattMk("ul", "unatt-steps t-sm");
  ul.setAttribute("aria-label", "What the check found");
  for (const s of steps) {
    const li = unattMk("li", s.ok ? "is-ok" : "is-bad");
    const mark = unattMk("span", "unatt-mark", s.ok ? "✓" : "✗");
    mark.setAttribute("aria-hidden", "true");
    li.append(mark, unattMk("span", "sr-only", s.ok ? "Passed: " : "Failed: "), unattMk("span", "", s.text));
    ul.append(li);
  }
  return ul;
}

function unattUnpinnedNode(st, u) {
  const el = unattMk("div", u.accepted ? "unatt-unpinned" : "banner is-needs unatt-unpinned");
  if (u.accepted) el.append(unattMk("p", "unatt-accepted t-sm", u.label));
  const row = unattMk("label", "check unatt-tick");
  const cb = unattMk("input", "check-box");
  cb.type = "checkbox";
  cb.dataset.k = "tick:" + u.arn;
  cb.checked = u.ticked;
  cb.disabled = st.busy !== "";
  cb.onchange = () => { unattTick(st, u.arn, cb.checked === true); unattPaint(); };
  row.append(cb, unattMk("span", "t-sm", u.label));
  el.append(unattMk("p", "unatt-arn mono t-sm", u.arn));
  if (u.why) el.append(unattMk("p", "t-sm", u.why));
  if (u.profiles) el.append(unattMk("p", "unatt-arn t-sm muted", u.profiles));
  if (!u.accepted) el.append(row);
  return el;
}

function unattKids(st, v) {
  const kids = [];
  const p = (cls, text) => { const e = unattMk("p", cls + " t-sm", text); kids.push(e); return e; };
  if (v.wait) p("unatt-wait muted", v.wait).setAttribute("role", "status");
  if (v.state) p("unatt-state" + (v.tone ? " is-" + v.tone : ""), v.state);
  if (v.doubt) p("unatt-warn", v.doubt);
  if (v.broken) p("unatt-broken", v.broken);
  for (const w of v.warnings) p("unatt-warn", w);
  if (v.next) p("unatt-next", v.next);
  if (v.file) kids.push(unattFileNode(v.file));
  const err = () => {
    const e = p("dlg-err", v.err);
    e.setAttribute("role", "alert");
    e.setAttribute("tabindex", "-1");
    e.dataset.k = "err";
  };
  if (v.err && v.errFirst) err();
  if (v.apps.length) {
    const box = unattMk("div", "unatt-apps");
    box.append(unattMk("p", "unatt-h t-sm", "The apps on this connection and what they read"));
    const ul = unattMk("ul", "t-sm");
    for (const a of v.apps) {
      const li = unattMk("li");
      const name = unattMk("span");
      name.append(unattMk("span", "unatt-app", a.name));
      if (a.isNew) name.append(" ", unattMk("span", "unatt-new", "New"));
      li.append(name, unattMk("span", "unatt-reads mono muted", a.actions));
      if (a.note) li.append(unattMk("span", "unatt-uncovered", a.note));
      ul.append(li);
    }
    box.append(ul);
    kids.push(box);
  }
  if (v.anchor) p("unatt-anchor", "The trust anchor in AWS: ").append(unattMk("span", "unatt-arn mono", v.anchor));
  if (v.steps.length) kids.push(unattStepsNode(v.steps));
  if (v.paste) kids.push(unattPasteNode(st, v.paste));
  for (const n of v.notes) p("unatt-note", n);
  for (const u of v.unpinned) kids.push(unattUnpinnedNode(st, u));
  if (v.changed) p("unatt-warn", v.changed);
  if (v.err && !v.errFirst) err();
  return kids;
}

// unattFoot: Turn off by itself on the left; the state's own presses on the right. A press that waits for something says what in the body's
// last line.
function unattFoot(st, v) {
  const foot = [];
  const mk = (b) => {
    const e = unattMkBtn(b.label, "btn" + (b.id === "off" ? " dgr" : b.primary ? " pri" : ""), () => unattPress(st, b.id), "press:" + b.id);
    e.disabled = b.off;
    if (st.busy === b.id) e.setAttribute("aria-busy", "true");
    if (b.why) e.setAttribute("title", b.why);
    return e;
  };
  foot.push(...v.buttons.filter((b) => b.id === "off").map(mk), unattMk("span", "grow"));
  // The state's main press is the last one, at the edge, as in every dialog.
  foot.push(...v.buttons.filter((b) => b.id !== "off").reverse().map(mk));
  return foot;
}

// unattPaint: draw the dialog from its state. The control that had the keyboard has it again after the draw (the same data-k); one that is off
// while its press is out has it when it is back.
function unattPaint() {
  const st = unattSt;
  const d = document.getElementById(UNATT_ID);
  if (!st || !d) return;
  const v = unattDialog(st);
  document.getElementById("unatt-title").textContent = v.title;
  document.getElementById("unatt-x").disabled = unattHeld();
  const at = document.activeElement;
  const key = at && d.contains(at) && at.dataset && at.dataset.k ? at.dataset.k : st.kept || "";
  st.kept = "";
  const shown = d.querySelector("details");
  document.getElementById("unatt-body").replaceChildren(...unattKids(st, v));
  if (shown && shown.open === true && d.querySelector("details")) d.querySelector("details").open = true;
  const why = v.buttons.map((b) => b.why).filter(Boolean)[0];
  if (why) document.getElementById("unatt-body").append(unattMk("p", "unatt-why muted t-sm", why + "."));
  document.getElementById("unatt-always").textContent = v.always;
  // Outside the body, which is drawn anew: a screen reader speaks only a change in a line that stays.
  const said = document.getElementById("unatt-said");
  if (said.textContent !== v.said) said.textContent = v.said;
  const foot = document.getElementById("unatt-foot");
  foot.hidden = v.buttons.length === 0;
  foot.replaceChildren(...unattFoot(st, v));
  const again = key ? d.querySelector('[data-k="' + key + '"]') : null;
  if (again && again.disabled) st.kept = key;
  else if (again) again.focus({ preventScroll: true });
}
