"use strict";

// Running a connection's apps without a sign-in, as data: what the line on Credentials, the dialog and the app's card say, from the answers of
// /api/unattended (internal/web/unattended_api.go). The server's sentences (next, broken, note, ends_soon, check_late, apps_error, apps_gone, a
// step's text, a report's notes) are shown as they are; nothing here works out a state again. unattended.js draws it and sends the presses.
// A view is one connection's answer. In its place: null (not read yet), {missing: true} (the server has none) or {error: "why"}.
// Classic script: no require in the page; every top-level name starts with unatt/UNATT_.

const UNATT_ALWAYS = "Removing someone's SSO access does not stop this. Turning it off here deletes the key on this computer. If the key may have been copied, disable the trust anchor in AWS too: only that ends it everywhere.";
const UNATT_ANCHOR = "If the key may have been copied, disable the trust anchor in AWS too: only that ends it everywhere.";
const UNATT_KIND = "This needs a connection that uses an agent role.";
// True for every file: one for a connection that cannot write has no such policy.
const UNATT_ADDS = "It adds roles that only read. If this connection can write, it also adds a policy that stops write windows from changing them.";
const UNATT_CHANGED = "This differs from what you turned on. Press Turn on to accept it as it is now. If something changed in AWS, the weekly check stops the apps until you do.";
const UNATT_FINISH = "The check passed. Press Turn on to finish.";
const UNATT_FINISH_ACCEPT = "The check passed. Accept each role below, then press Turn on to finish.";
const UNATT_FILE = "You get a Terraform file to apply once, with your own rights in that account.";
const UNATT_GO_ON = "This check did not pass. The apps go on for now";
const UNATT_PHASE = { off: "off", waiting: "not on yet", turning_on: "turning on", on: "on", broken: "broken" };
const UNATT_TONE = { on: "ok", broken: "bad" };
// The buttons of the dialog: what each says, and what it says while its press is out (a check asks AWS many things).
const UNATT_BTN = {
  read: ["Try again", "Reading…"], start: ["Set up", "Setting up…"], check: ["Check", "Checking…"], on: ["Turn on", "Turning on…"], off: ["Turn off", "Turning off…"],
};

const unattStr = (x) => (typeof x === "string" ? x : "");
const unattObjs = (x) => (Array.isArray(x) ? x.filter((o) => o && typeof o === "object") : []);
const unattStrs = (x) => (Array.isArray(x) ? x.filter((s) => typeof s === "string" && s !== "") : []);
const unattIsView = (v) => !!v && typeof v === "object" && typeof v.phase === "string";

// unattSay: a reason of the server as a sentence of the page: some of them start small and end without a stop.
function unattSay(text) {
  const t = unattStr(text).trim();
  return t === "" ? "" : t.charAt(0).toUpperCase() + t.slice(1) + (/[.!?]$/.test(t) ? "" : ".");
}

// unattMayCheck: the server says where a check can help; some broken setups only a Turn off can.
const unattMayCheck = (v) => v.may_check === true;

// unattUnfinished: a Turn on that did not get to its end and does not run any more; one that still runs has nothing to check.
const unattUnfinished = (v) => v.phase === "turning_on" && unattMayCheck(v);

// unattRow: the connection's line on Credentials: {text, tone, details, buttons: [{id, label}]}, or null for none. With the setting off, or on
// another kind of connection, there is one only for a setup that still has its key here, and for one that is off with something left to say.
function unattRow(v) {
  if (v && typeof v === "object" && unattStr(v.error) !== "") return { text: "Whether apps run without you could not be read: " + v.error, tone: "bad", details: [], buttons: [] };
  if (!unattIsView(v)) return null;
  const live = v.phase === "on" || v.phase === "broken" || v.phase === "turning_on";
  const usable = v.enabled === true && v.right_kind === true;
  if (v.phase === "off" && !usable && unattStr(v.note) === "") return null;
  // Waiting: what to do next is the dialog's, but not why nothing can be done.
  const next = live || (v.phase !== "off" && !usable);
  const details = [unattSay(v.broken), unattStr(v.ends_soon), unattStr(v.check_late), live ? unattStr(v.apps_error) : "", live ? unattStr(v.apps_gone) : "", unattStr(v.note), next ? unattStr(v.next) : ""].filter(Boolean);
  const buttons = [{ id: "manage", label: v.phase === "broken" && unattMayCheck(v) ? "Fix" : "Manage" }];
  if (v.phase !== "off") buttons.push({ id: "off", label: "Turn off" });
  return { text: "Runs without you: " + (unattUnfinished(v) ? "not finished" : UNATT_PHASE[v.phase] || v.phase), tone: UNATT_TONE[v.phase] || "", details, buttons };
}

// unattOffer: what the app's card adds to a run that was missed: {button, text}, or null (the setting is off, or the state is not known).
function unattOffer(v) {
  if (!unattIsView(v) || v.enabled !== true) return null;
  if (v.right_kind !== true) return { button: null, text: UNATT_KIND };
  return { button: { id: "unattended", label: "Let it run without me", connection: unattStr(v.connection) }, text: "" };
}

// unattNew: the dialog of a connection. busy: the press that is out ("" for none); report: the last check, whole; ticks: the roles without a
// pin that were accepted in it; before: the apps that were drawn before a refusal brought another list, else null; output: what is in the
// paste box.
function unattNew(connection, view) {
  return { connection, view: unattIsView(view) ? view : null, busy: "", err: "", report: null, ticks: {}, before: null, output: "" };
}

function unattTakeReport(st, report) {
  st.report = report && typeof report === "object" ? report : null;
  st.ticks = {};
  st.before = null;
  if (st.report && st.report.ok === true && !unattWhole(st.report)) st.err = st.err || "This answer does not name the apps and the file it is for, so it cannot be turned on. Press Check again";
}

// unattTakeView: a newly read state. One that is off, by a Turn off elsewhere, leaves nothing of a check to accept.
function unattTakeView(st, view) {
  st.view = view;
  if (view && view.phase === "off") unattTakeReport(st, null);
}

function unattTick(st, arn, on) { st.ticks[arn] = on === true; }

// unattWhole: the report names every app and the file that its digest is of, so that they can be on screen when Turn on is pressed.
function unattWhole(r) {
  const named = (a) => !!a && typeof a === "object" && unattStr(a.app) !== "" && unattStr(a.project) !== "" && Array.isArray(a.actions) && unattStrs(a.actions).length === a.actions.length;
  return Array.isArray(r.apps) && r.apps.length > 0 && r.apps.every(named) && unattStr(r.file) !== "";
}

const unattUnpinned = (st) => unattObjs(st.report && st.report.unpinned).filter((u) => unattStr(u.arn) !== "");
const unattPassed = (st) => !!st.report && st.report.ok === true && unattStr(st.report.digest) !== "" && unattWhole(st.report);

// unattChanged: it is on, and the check that passed found something else than what was accepted at Turn on: other apps, a file that
// was changed, another trust anchor.
const unattChanged = (st, v) => v.phase === "on" && unattPassed(st) && st.report.changed === true;

function unattCheckBody(st) { return { output: st.output.trim() }; }

// unattOnBody: what Turn on sends: the list that was on screen by its digest, and the roles that were accepted in it. null: it may not be pressed.
function unattOnBody(st) {
  if (st.busy !== "" || !unattPassed(st)) return null;
  const arns = unattUnpinned(st).map((u) => u.arn);
  return arns.every((a) => st.ticks[a] === true) ? { digest: st.report.digest, accept_unpinned: arns } : null;
}

// unattRefused: a press did not do what it says. Its words stay. A new list replaces the old one, with nothing accepted in it, and waits for a
// press. "read": the state may be another than the one on screen, and the answer did not carry it.
function unattRefused(st, e) {
  const body = e && e.body && typeof e.body === "object" ? e.body : {};
  st.busy = "";
  st.err = (e && e.message ? String(e.message) : "") || "That did not work";
  const drawn = st.view ? unattDrawn(st).map(unattKey) : [];
  st.before = null;
  if (body.report && typeof body.report === "object") {
    unattTakeReport(st, body.report);
    st.before = drawn;
  }
  if (unattIsView(body.view)) unattTakeView(st, body.view);
  return unattIsView(body.view) || body.code === "not_ready" ? "" : "read";
}

// unattDrawn: the apps on screen: the held report's, which are what a Turn on approves; without one the view's.
const unattDrawn = (st) => unattObjs(st.report && Array.isArray(st.report.apps) ? st.report.apps : st.view.apps);
const unattKey = (a) => JSON.stringify([a.project, a.app, a.actions]);

// unattApp: passed: the check found its role in AWS, so the file is applied and only the Turn on is missing.
function unattApp(a, live, passed) {
  const waits = passed ? "Not turned on yet, so it is refused" : "Not in the applied file yet, so it is refused";
  return { name: unattStr(a.app) + " in " + unattStr(a.project), actions: unattStrs(a.actions).join(", "), note: live && a.covered !== true ? waits : "" };
}

// unattRoles: the roles without a pin: the ones a check found, each with a tick; or, while it is on as it was turned on, those that were
// accepted then, without one.
function unattRoles(st, v) {
  const accepted = v.phase === "on" && !unattChanged(st, v) ? unattStrs(v.accepted_unpinned) : [];
  const list = unattPassed(st) ? unattUnpinned(st) : accepted.map((arn) => ({ arn }));
  return list.map((u) => {
    const was = accepted.includes(u.arn), role = "the role " + u.arn.split("/").pop();
    return { arn: u.arn, label: (was ? "Accepted: " : "Accept ") + role, why: unattSay(u.why),
      profiles: unattStrs(u.profiles).length ? "Opened by: " + unattStrs(u.profiles).join(", ") : "", accepted: was, ticked: st.ticks[u.arn] === true };
  });
}

// unattSaid: what a check came to, in one line, for a screen reader. A refusal has its own words.
function unattSaid(st) {
  if (!st.report || st.busy !== "" || st.err !== "") return "";
  if (st.report.ok === true) return "The check passed.";
  const last = unattObjs(st.report.steps).slice(-1)[0];
  return ("The check failed. " + unattStr(last && last.text)).trim();
}

// unattDoubt: a check that failed while the apps run without a sign-in. They stop only for what the weekly check finds in AWS: not when that
// check cannot read AWS either, nor while a new file waits to be applied (the server's next step says so).
function unattDoubt(st, v) {
  if (v.phase !== "on" || !st.report || st.report.ok === true) return "";
  const last = unattObjs(st.report.steps).slice(-1)[0];
  const stops = unattStr(v.next) === "" && !(last && last.name === "sign_in");
  return UNATT_GO_ON + (stops ? "; if it is still so at the weekly check, they stop." : ".");
}

// unattPaste: the box for the file's output, only when a check could not find by name what the file made.
function unattPaste(st) {
  const last = st.report && st.report.ok !== true ? unattObjs(st.report.steps).slice(-1)[0] : null;
  if (st.output === "" && !(last && (last.name === "anchor" || last.name === "profile"))) return null;
  return { label: "Applied it already? Paste what this command prints:", command: "terraform output culibox_unattended", value: st.output };
}

function unattButtons(st, v) {
  const ids = [];
  if (v.phase === "off") {
    if (v.enabled === true && v.right_kind === true && unattObjs(v.apps).length && unattStr(v.apps_error) === "") ids.push("start");
  } else {
    if (unattMayCheck(v)) {
      if (unattPassed(st) && (v.phase !== "on" || unattChanged(st, v))) ids.push("on");
      ids.push("check");
    }
    ids.push("off");
  }
  return ids;
}

// unattDialog: the dialog as {title, wait, state, tone, doubt, next, broken, warnings, apps, anchor, file, paste, steps, unpinned, notes, changed, said, err,
// errFirst, always, buttons}. While a report is held, its apps and its file are drawn, not the view's: they are what a Turn on approves.
// errFirst: the refusal brought another list: it stands over the apps, and those that were not drawn before are marked (isNew).
// buttons: [{id, label, primary, off, why}]; Turn off is there in every state but off, also with a check or a fix under way.
function unattDialog(st) {
  const v = st.view;
  const make = (id, i) => {
    const say = UNATT_BTN[id];
    const why = id === "on" && st.busy === "" && !unattOnBody(st) ? "Accept each role above first" : "";
    return { id, label: say[st.busy === id ? 1 : 0], primary: i === 0 && id !== "off", off: st.busy !== "" || why !== "", why };
  };
  const out = { title: 'Run apps on "' + st.connection + '" without a sign-in', wait: "", state: "", tone: "", doubt: "", next: "", broken: "", warnings: [], apps: [], anchor: "", file: null, paste: null,
    steps: [], unpinned: [], notes: [], changed: "", said: unattSaid(st), err: st.err, errFirst: st.err !== "" && st.before !== null, always: UNATT_ALWAYS, buttons: [] };
  if (!v) {
    if (st.err !== "") out.buttons = ["read"].map(make);
    else out.wait = "Reading how this connection stands…";
    return out;
  }
  if (v.phase === "on") { out.state = unattRow(v).text; out.tone = "ok"; }
  if (v.phase === "turning_on") out.state = unattUnfinished(v) ? "Not finished" : "Turning on…";
  const ids = unattButtons(st, v);
  out.doubt = unattDoubt(st, v);
  out.next = unattStr(v.next);
  // The server's step is the one before the check: with that passed, only the press is left.
  if (ids.includes("on") && (v.phase !== "on" || out.next !== "")) out.next = unattUnpinned(st).some((u) => st.ticks[u.arn] !== true) ? UNATT_FINISH_ACCEPT : UNATT_FINISH;
  if (ids.includes("start")) out.next = (out.next + " " + UNATT_FILE).trim();
  out.broken = unattSay(v.broken);
  out.warnings = [v.ends_soon, v.check_late, v.apps_error, v.apps_gone, v.note].map(unattStr).filter(Boolean);
  out.apps = unattDrawn(st).map((a) => ({ ...unattApp(a, v.phase === "on", unattPassed(st)), isNew: st.before !== null && !st.before.includes(unattKey(a)) }));
  out.anchor = unattStr(v.anchor_arn);
  const file = unattStr(st.report && st.report.file) || unattStr(v.file);
  if (file !== "" && unattMayCheck(v)) {
    out.file = { text: file, name: "culibox-" + (st.view.connection || st.connection).replace(/[^A-Za-z0-9_-]+/g, "-") + ".tf", note: UNATT_ADDS };
  }
  if (unattMayCheck(v)) {
    out.steps = unattObjs(st.report && st.report.steps).map((s) => ({ ok: s.ok === true, text: unattStr(s.text) }));
    out.paste = unattPaste(st);
  }
  out.notes = unattStrs(st.report && st.report.notes);
  out.unpinned = unattRoles(st, v);
  if (unattChanged(st, v)) out.changed = UNATT_CHANGED;
  out.buttons = ids.map(make);
  return out;
}

// unattOffAsk: the one question before Turn off (askConfirm's options).
function unattOffAsk(connection) {
  return {
    title: 'Turn off running without a sign-in on "' + connection + '"?',
    body: "CuliBox deletes its key on this computer, and the apps on this connection need your AWS sign-in again. Access an app already has ends within 15 minutes. What the file made stays in AWS.",
    notes: [UNATT_ANCHOR], confirmLabel: "Turn off", danger: true,
  };
}

// unattSetupAsk: the same for a setup of the list (unattSetups); v is the view of its connection. A damaged one that no connection is known
// for, or whose connection has another setup, is not what the apps use: only its key goes.
function unattSetupAsk(item, v) {
  const beside = unattIsView(v) && v.phase !== "off" && !(v.phase === "broken" && unattStr(v.not_after) === "");
  if (item.connection !== "" && !(item.damaged && beside)) return unattOffAsk(item.connection);
  return {
    title: item.connection ? 'Turn off the damaged setup of "' + item.connection + '"?' : "Turn off this setup?",
    body: "CuliBox deletes the key of this setup on this computer. How your apps sign in does not change. What its file made stays in AWS.",
    notes: [UNATT_ANCHOR], confirmLabel: "Turn off", danger: true,
  };
}

// unattSetups: the setups that no connection shows (GET /api/unattended): damaged, or their connection is gone. null when there is nothing to say.
function unattSetups(reply) {
  const r = reply && typeof reply === "object" ? reply : {};
  const items = unattObjs(r.setups).filter((s) => unattStr(s.id) !== "").map((s) => {
    const connection = unattStr(s.connection);
    return {
      id: s.id, connection, damaged: s.damaged === true, title: connection || "A damaged setup", text: unattStr(s.text),
      where: unattStr(s.account) ? "Account " + s.account + (unattStr(s.region) ? ", " + s.region : "") : "", anchor: unattStr(s.anchor_arn),
    };
  });
  const error = unattStr(r.error);
  return items.length || error ? { items, error } : null;
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { unattRow, unattOffer, unattNew, unattTakeReport, unattTakeView, unattTick, unattCheckBody, unattOnBody, unattRefused, unattDialog, unattOffAsk, unattSetupAsk, unattSetups, unattIsView };
}
