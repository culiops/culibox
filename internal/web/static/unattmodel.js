"use strict";

// Running a connection's apps without a sign-in, as data: what the line on Credentials, the dialog and the app's card say, from the answers of
// /api/unattended (internal/web/unattended_api.go). The server's sentences (next, broken, note, ends_soon, check_late, apps_error, a step's
// text, a report's notes) are shown as they are; nothing here works out a state again. unattended.js draws it and sends the presses.
// A view is one connection's answer. In its place: null (not read yet), {missing: true} (the server has none) or {error: "why"}.
// Classic script: no require in the page; every top-level name starts with unatt/UNATT_.

const UNATT_ALWAYS = "Removing someone's SSO access does not stop this. Turning it off here deletes the key on this computer. If the key may have been copied, disable the trust anchor in AWS too: only that ends it everywhere.";
const UNATT_ANCHOR = "If the key may have been copied, disable the trust anchor in AWS too: only that ends it everywhere.";
const UNATT_KIND = "This needs a connection that uses an agent role.";
const UNATT_ADDS = "It adds roles that only read, and one policy that stops write windows from changing them.";
const UNATT_CHANGED = "This is not what you turned on. Press Turn on to accept it as it is now; the weekly check stops the apps otherwise.";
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

const unattMayCheck = (v) => v.enabled === true && v.right_kind === true && (v.phase === "waiting" || v.phase === "on"
  // Broken: a setup that only a Turn off can help has no file, and the server's next step does not speak of a check.
  || (v.phase === "broken" && (unattStr(v.file) !== "" || /\bCheck\b/.test(unattStr(v.next)))));

// unattRow: the connection's line on Credentials: {text, tone, details, buttons: [{id, label}]}, or null for none. With the setting off, or on
// another kind of connection, there is one only for a setup that is left on.
function unattRow(v) {
  if (v && typeof v === "object" && unattStr(v.error) !== "") return { text: "Whether apps run without you could not be read: " + v.error, tone: "bad", details: [], buttons: [] };
  if (!unattIsView(v)) return null;
  const live = v.phase === "on" || v.phase === "broken" || v.phase === "turning_on";
  if (!live && (v.enabled !== true || v.right_kind !== true)) return null;
  const details = [unattSay(v.broken), unattStr(v.ends_soon), unattStr(v.check_late), live ? unattStr(v.apps_error) : "", unattStr(v.note), live ? unattStr(v.next) : ""].filter(Boolean);
  const buttons = [{ id: "manage", label: v.phase === "broken" && unattMayCheck(v) ? "Fix" : "Manage" }];
  if (v.phase !== "off") buttons.push({ id: "off", label: "Turn off" });
  return { text: "Runs without you: " + (UNATT_PHASE[v.phase] || v.phase), tone: UNATT_TONE[v.phase] || "", details, buttons };
}

// unattOffer: what the app's card adds to a run that was missed: {button, text}, or null (the setting is off, or the state is not known).
function unattOffer(v) {
  if (!unattIsView(v) || v.enabled !== true) return null;
  if (v.right_kind !== true) return { button: null, text: UNATT_KIND };
  return { button: { id: "unattended", label: "Let it run without me", connection: unattStr(v.connection) }, text: "" };
}

// unattNew: the dialog of a connection. busy: the press that is out ("" for none); report: the last check, whole; ticks: the roles without a
// pin that were accepted in it; output: what is in the paste box.
function unattNew(connection, view) {
  return { connection, view: unattIsView(view) ? view : null, busy: "", err: "", report: null, ticks: {}, output: "" };
}

function unattTakeReport(st, report) {
  st.report = report && typeof report === "object" ? report : null;
  st.ticks = {};
}

function unattTick(st, arn, on) { st.ticks[arn] = on === true; }

const unattUnpinned = (st) => unattObjs(st.report && st.report.unpinned).filter((u) => unattStr(u.arn) !== "");
const unattPassed = (st) => !!st.report && st.report.ok === true && unattStr(st.report.digest) !== "";

// unattChanged: it is on, and the check that passed found something else than what was accepted at Turn on (only_from, another trust anchor).
const unattChanged = (st, v) => v.phase === "on" && unattPassed(st) && st.report.changed === true;

// unattNeedsOn: a Turn on would change something: not on yet, broken, on with a file that does not fit the apps, or with other things in AWS
// than were accepted.
function unattNeedsOn(st, v) {
  return v.phase !== "on" || unattChanged(st, v) || v.smaller_file === true || unattObjs(v.apps).some((a) => a.covered !== true);
}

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
  if (body.report && typeof body.report === "object") unattTakeReport(st, body.report);
  if (unattIsView(body.view)) st.view = body.view;
  return unattIsView(body.view) || body.code === "not_ready" ? "" : "read";
}

function unattApp(a, live) {
  return { name: unattStr(a.app) + " in " + unattStr(a.project), actions: unattStrs(a.actions).join(", "),
    note: live && a.covered !== true ? "Not in the applied file yet, so it is refused" : "" };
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
      if (unattPassed(st) && unattNeedsOn(st, v)) ids.push("on");
      ids.push("check");
    }
    ids.push("off");
  }
  return ids;
}

// unattDialog: the dialog as {title, wait, state, next, broken, warnings, apps, file, paste, steps, unpinned, notes, changed, err, always, buttons}.
// buttons: [{id, label, primary, off, why}]; Turn off is there in every state but off, also with a check or a fix under way.
function unattDialog(st) {
  const v = st.view;
  const make = (id, i) => {
    const say = UNATT_BTN[id];
    const why = id === "on" && st.busy === "" && !unattOnBody(st) ? "Accept each role above first" : "";
    return { id, label: say[st.busy === id ? 1 : 0], primary: i === 0 && id !== "off", off: st.busy !== "" || why !== "", why };
  };
  const out = { title: 'Run apps on "' + st.connection + '" without a sign-in', wait: "", state: "", next: "", broken: "", warnings: [], apps: [], file: null, paste: null,
    steps: [], unpinned: [], notes: [], changed: "", err: st.err, always: UNATT_ALWAYS, buttons: [] };
  if (!v) {
    if (st.err !== "") out.buttons = ["read"].map(make);
    else out.wait = "Reading how this connection stands…";
    return out;
  }
  if (v.phase === "on") out.state = unattRow(v).text;
  out.next = unattStr(v.next);
  out.broken = unattSay(v.broken);
  out.warnings = [v.ends_soon, v.check_late, v.apps_error, v.note].map(unattStr).filter(Boolean);
  out.apps = unattObjs(v.apps).map((a) => unattApp(a, v.phase === "on"));
  if (unattStr(v.file) !== "" && unattMayCheck(v)) {
    out.file = { text: v.file, name: "culibox-" + (st.view.connection || st.connection).replace(/[^A-Za-z0-9_-]+/g, "-") + ".tf", note: UNATT_ADDS };
  }
  if (unattMayCheck(v)) {
    out.steps = unattObjs(st.report && st.report.steps).map((s) => ({ ok: s.ok === true, text: unattStr(s.text) }));
    out.paste = unattPaste(st);
  }
  out.notes = unattStrs(st.report && st.report.notes);
  out.unpinned = unattUnpinned(st).map((u) => ({
    arn: u.arn, label: "Accept the role " + u.arn.split("/").pop(), why: unattSay(u.why),
    profiles: unattStrs(u.profiles).length ? "Opened by: " + unattStrs(u.profiles).join(", ") : "", ticked: st.ticks[u.arn] === true,
  }));
  if (unattChanged(st, v)) out.changed = UNATT_CHANGED;
  out.buttons = unattButtons(st, v).map(make);
  return out;
}

// unattOffAsk: the one question before Turn off (askConfirm's options). "" for a setup whose connection is not known.
function unattOffAsk(connection) {
  return {
    title: connection ? 'Turn off running without a sign-in on "' + connection + '"?' : "Turn off this setup?",
    body: "CuliBox deletes its key on this computer, and the apps on this connection need your AWS sign-in again. What the file made stays in AWS.",
    notes: [UNATT_ANCHOR], confirmLabel: "Turn off", danger: true,
  };
}

// unattSetups: the setups that no connection shows (GET /api/unattended): damaged, or their connection is gone. null when there is nothing to say.
function unattSetups(reply) {
  const r = reply && typeof reply === "object" ? reply : {};
  const items = unattObjs(r.setups).filter((s) => unattStr(s.id) !== "").map((s) => {
    const connection = unattStr(s.connection);
    return {
      id: s.id, connection, title: connection || "A damaged setup", text: unattStr(s.text),
      where: unattStr(s.account) ? "Account " + s.account + (unattStr(s.region) ? ", " + s.region : "") : "", anchor: unattStr(s.anchor_arn),
    };
  });
  const error = unattStr(r.error);
  return items.length || error ? { items, error } : null;
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { unattRow, unattOffer, unattNew, unattTakeReport, unattTick, unattCheckBody, unattOnBody, unattRefused, unattDialog, unattOffAsk, unattSetups, unattIsView };
}
