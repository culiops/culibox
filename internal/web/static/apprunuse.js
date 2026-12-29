"use strict";

// What the person can do with a suggestion on an app's run page (1skill slice 2): [Use this] has CuliBox write the shown words into the
// skill, [Undo] takes them back, [Look again] starts a run when the skill changed since the report, and "Changed by you" below the
// findings keeps Undo at hand once the suggestion is gone from the report.
//
// The server says which button a finding with an edit has: its "use" {state, place, change_id, why}, state "can" | "used" | "changed" |
// "copy". Without it, or with a state this page does not know, the row is apprunedit.js's Copy. Every server string is a text node, and the
// buttons stand where Copy stands (apprunEditBlock), so the edit's warning is right above whichever one is drawn.
//
// Classic script: every top-level name starts with apprunUse. Read bare at call time: apprun.js (apprunSt, apprunMk, apprunBtn, apprunErr,
// apprunAsk, apprunAlert, apprunSection, apprunPaint, apprunKeyed, apprunCardRead), apprunmodel.js (appRunStr, appRunObj, appRunPath,
// appRunFindingsPath, appRunFindingsRows), appsmodel.js (appsHostOffset, APPS_MONTHS) and app.js's api.

const apprunUseChanged = "The skill changed since this report.";

// The words for the codes a use or an undo is refused with. Any other refusal is said in the server's own words (apprunUseSaid).
const apprunUseWords = {
  changed: apprunUseChanged,
  twice: "This skill is in two places with the same text.",
  copy_only: "CuliBox does not write this file. Copy the words instead.",
  newer_change: "Undo the newer change of this skill first.",
  running: "This run is still going.",
  failed: "The file could not be written. Nothing was changed.",
};

// apprunUseNew: what one view of a run holds: the changes CuliBox made for this app that are not undone, the line when they could not be
// read, the finding ids being written or undone, the refusals in that list (change id -> line), Look again ("" | "starting" | "started"),
// and the latest read asked for (an older one that answers later is dropped).
function apprunUseNew() {
  return { changes: [], readErr: "", writing: new Set(), errs: new Map(), look: "", seq: 0, reading: null };
}

// apprunUseOf: the finding's use, {} when there is nothing this page knows how to draw.
function apprunUseOf(row) {
  const v = appRunObj(row.use);
  return row.edit && ["can", "used", "changed", "copy"].includes(v.state) ? v : {};
}

// apprunUseOptions: the answers a finding still has: none once its words are in the skill, and not "Used it" where [Use this] does it.
function apprunUseOptions(row) {
  const state = apprunUseOf(row).state;
  if (state === "used") return [];
  return state === "can" ? row.options.filter((o) => o.id !== "used") : row.options;
}

// apprunUseDay: "29 Dec", the host's day of a time the server wrote, "" for anything else. An answer's time is in UTC, so it is moved by the
// offset the run's own times are written with.
function apprunUseDay(at) {
  const ms = /^\d{4}-\d{2}-\d{2}T/.test(at) ? Date.parse(at) : NaN;
  if (isNaN(ms)) return "";
  const run = appRunObj(appRunObj(apprunSt.detail).run);
  const day = new Date(ms + appsHostOffset([run.created, run.started, run.ended], Date.now()));
  return day.getUTCDate() + " " + APPS_MONTHS[day.getUTCMonth()];
}

// apprunUseSince: the line of a used suggestion, dated by its change, else by the "Used it" answer the finding carries.
function apprunUseSince(row, changeId) {
  const change = apprunSt.use.changes.find((c) => c.id === changeId);
  const at = change ? change.at : row.answer && row.answer.id === "used" ? row.answer.at : "";
  const day = apprunUseDay(appRunStr(at));
  return day ? "In the skill since " + day + "." : "In the skill.";
}

const apprunUseNote = (text, cls) => apprunMk("p", "apprun-use-note t-sm" + (cls ? " " + cls : ""), text);

// apprunUseButton: [Use this] or [Undo]: off, and saying so, while it is written.
function apprunUseButton(label, writing, off, go, key) {
  const b = apprunBtn(writing ? "Writing…" : label, "btn btn-sm apprun-use-btn", go, key);
  b.disabled = writing || off;
  return b;
}

// apprunUseParts: what stands around the edit's warning for this finding (apprunEditBlock): before it, the button under it (undefined:
// Copy; null: none) and after the button.
function apprunUseParts(row) {
  const st = apprunSt;
  const v = apprunUseOf(row);
  if (!v.state) return {};
  const writing = st.use.writing.has(row.id);
  const busy = st.findings.busy.has(row.id);
  if (v.state === "can") {
    const place = appRunStr(v.place);
    return {
      button: apprunUseButton("Use this", writing, busy, () => apprunUseWrite(row.id), "use:" + row.id),
      after: place ? [apprunUseNote("Writes to " + place, "muted")] : [],
    };
  }
  if (v.state === "used") {
    const id = appRunStr(v.change_id);
    return {
      before: [apprunUseNote(apprunUseSince(row, id))],
      button: id ? apprunUseButton("Undo", writing, busy, () => apprunUseUndo(id, row.id, false), "use-undo:" + row.id) : null,
    };
  }
  if (v.state === "changed") {
    const look = st.use.look;
    // aria-disabled, not disabled: it keeps the keyboard while the run is asked for and after (apprunUseLook starts one only).
    const label = look === "starting" ? "Starting…" : look === "started" ? "Started" : "Look again";
    const button = apprunBtn(label, "btn btn-sm apprun-use-btn", () => apprunUseLook(row.id), "use-look:" + row.id);
    if (look) button.setAttribute("aria-disabled", "true");
    return { before: [apprunUseNote(apprunUseChanged)], button, after: [apprunUseNote("Starts one run.", "muted")] };
  }
  const why = appRunStr(v.why);
  return { after: why ? [apprunUseNote(why, "muted")] : [] };
}

// apprunUseChanges: "Changed by you" below the findings, nothing when there is none (or a line when they could not be read).
function apprunUseChanges(st) {
  const u = st.use;
  if (!u || (u.changes.length === 0 && !u.readErr)) return [];
  const sec = apprunSection("apprun-use-changes", "Changed by you");
  if (u.readErr) sec.append(apprunAlert(u.readErr));
  for (const c of u.changes) {
    const row = apprunMk("div", "apprun-use-change");
    row.append(apprunMk("span", "apprun-use-skill", c.skill), apprunMk("span", "apprun-use-day t-sm muted", apprunUseDay(c.at)));
    if (c.canUndo) {
      const writing = u.writing.has(c.finding);
      const busy = !!(st.findings && st.findings.busy && st.findings.busy.has(c.finding));
      row.append(apprunUseButton("Undo", writing, busy, () => apprunUseUndo(c.id, c.finding, true), "use-change:" + c.id));
    } else if (c.why) row.append(apprunMk("span", "apprun-use-why t-sm muted", c.why));
    const err = u.errs.get(c.id);
    // Not twice: a list read after a refusal may give the same sentence as the row's why.
    if (err && err !== c.why) row.append(apprunAlert(err));
    sec.append(row);
  }
  return [sec];
}

// --- reading -----------------------------------------------------------------------------------------------------------------------------

// apprunUseRows: the skill-changes reply as the list's rows, every value a string or the one boolean.
function apprunUseRows(reply) {
  const list = appRunObj(reply).changes;
  return (Array.isArray(list) ? list : []).map(appRunObj).filter((c) => appRunStr(c.id) !== "").map((c) => ({
    id: c.id, finding: appRunStr(c.finding_id), skill: appRunStr(c.skill), at: appRunStr(c.at), canUndo: c.can_undo === true,
    why: appRunStr(c.why),
  }));
}

const apprunUseGet = (path) => apprunAsk(path).then((reply) => ({ reply }), (error) => ({ error }));

// apprunUseRead: the app's changes, and with findings the run's findings too (after a write or a "changed"). Of the findings only what a
// write moves is taken, into the rows on the page: each finding's use, and of the one acted on (id) its answer. The rows stay the same
// objects, so an answer being saved meanwhile is not lost. Resolves to the line for a findings read that failed, else "". An older read that
// answers after a newer one was asked for gives way to it.
function apprunUseRead(st, run, findings, id) {
  const u = st.use;
  const seq = ++u.seq;
  u.reading = (async () => {
    const [list, changes] = await Promise.all([
      findings ? apprunUseGet(appRunFindingsPath(st.project, st.app, run)) : null,
      apprunUseGet(appRunPath(st.project, st.app, "/skill-changes")),
    ]);
    if (st !== apprunSt || st.use !== u) return "";
    if (seq !== u.seq) return u.reading;
    if (changes.error) {
      // A server without the route has made no change to list.
      u.readErr = changes.error.status === 404 ? "" : apprunErr(changes.error, "The changes could not be read");
    } else {
      u.changes = apprunUseRows(changes.reply);
      u.readErr = "";
    }
    if (!list || !st.findings || st.findings.state !== "ok") return "";
    if (list.error) return apprunErr(list.error, "The findings could not be read");
    apprunUseTake(st.findings, appRunFindingsRows(list.reply), id);
    return "";
  })();
  return u.reading;
}

function apprunUseTake(f, fresh, id) {
  const now = new Map([...fresh.open, ...fresh.setAside].map((row) => [row.id, row]));
  for (const row of [...f.open, ...f.setAside]) {
    const got = now.get(row.id);
    if (!got) continue;
    row.use = got.use;
    if (row.id === id) Object.assign(row, { answer: got.answer, needs: got.needs });
  }
}

// --- the buttons -------------------------------------------------------------------------------------------------------------------------

const apprunUsePost = (path, body) => api(path, {
  method: "POST", credentials: "same-origin", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body),
});

// apprunUseSaid: a use or an undo refused, in the words for its code.
function apprunUseSaid(e, what) {
  const code = e && e.code;
  return Object.prototype.hasOwnProperty.call(apprunUseWords, code) ? apprunUseWords[code] : apprunErr(e, what);
}

// apprunUseKeyboard: focus the first of these buttons that is on the page, only when the keyboard was lost to the repaint.
function apprunUseKeyboard(...keys) {
  if (document.activeElement && document.activeElement !== document.body) return;
  const key = keys.find((k) => apprunKeyed.has(k));
  if (key) apprunKeyed.get(key).focus();
}

function apprunUseWrite(findingId) {
  apprunUseSend({
    finding: findingId, path: "/runs/" + encodeURIComponent(apprunSt.run) + "/use", body: { finding_id: findingId },
    what: "The words could not be used", from: "use:" + findingId, to: ["use-undo:" + findingId],
  });
}

// apprunUseUndo: from a finding's row, or (listed) from "Changed by you", where the finding may no longer be in this report.
function apprunUseUndo(changeId, findingId, listed) {
  apprunUseSend({
    finding: findingId, path: "/undo", body: { change_id: changeId }, what: "The change could not be undone",
    change: listed ? changeId : "", from: listed ? "use-change:" + changeId : "use-undo:" + findingId, to: ["use:" + findingId],
  });
}

// apprunUseSend: one write at a time on a finding. Its buttons stay off until the page was read again, so what is offered next is what the
// file now holds. A refusal is said where the press was (o.change: the list's row of that change, else the finding's row). from and to
// are where the keyboard goes: back to the pressed button after a refusal, on to the opposite button after a write.
async function apprunUseSend(o) {
  const st = apprunSt;
  if (!st || !st.use) return;
  const u = st.use;
  const f = st.findings && st.findings.state === "ok" ? st.findings : null;
  if (u.writing.has(o.finding) || (f && f.busy.has(o.finding))) return;
  const run = st.run;
  u.writing.add(o.finding);
  if (f) {
    f.busy.add(o.finding);
    f.errs.delete(o.finding);
  }
  if (o.change) u.errs.delete(o.change);
  apprunPaint();
  let reply = null;
  let fail = null;
  try {
    reply = await apprunUsePost(appRunPath(st.project, st.app, o.path), o.body);
  } catch (e) {
    fail = e;
  }
  const here = () => st === apprunSt && st.run === run && st.use === u;
  if (!here()) return;
  let unread = "";
  if (!fail || fail.code === "changed") unread = await apprunUseRead(st, run, true, o.finding);
  if (!here()) return;
  u.writing.delete(o.finding);
  if (f) f.busy.delete(o.finding);
  const row = f ? [...f.open, ...f.setAside].find((x) => x.id === o.finding) : null;
  let said = "";
  if (fail) said = apprunUseSaid(fail, o.what);
  else if (unread) {
    said = unread;
    // The write was made: the old button must not be offered again.
    if (row && row.use) row.use = Object.assign({}, row.use, { state: appRunStr(appRunObj(reply).state) });
  }
  if (said) {
    if (o.change) u.errs.set(o.change, said);
    else if (f && !(row && said === apprunUseChanged && apprunUseOf(row).state === "changed")) f.errs.set(o.finding, said);
  }
  apprunPaint();
  // After a "changed" the pressed button may be gone: [Look again] stands in its place.
  if (fail) apprunUseKeyboard(o.from, "use-look:" + o.finding, "again");
  else apprunUseKeyboard(...o.to, ...(o.change ? u.changes.map((c) => "use-change:" + c.id) : []), "again");
}

// apprunUseLook: [Look again] asks for exactly what the card's Run now asks for, one run for the page. A refusal stands in the row that was
// pressed, in the server's words.
async function apprunUseLook(findingId) {
  const st = apprunSt;
  if (!st || !st.use || st.use.look) return;
  const u = st.use;
  const f = st.findings;
  const run = st.run;
  u.look = "starting";
  f.errs.delete(findingId);
  apprunPaint();
  let fail = "";
  try {
    await apprunUsePost(appRunPath(st.project, st.app, "/run"), {});
  } catch (e) {
    fail = apprunErr(e, "The run could not be started");
  }
  if (st !== apprunSt || st.run !== run || st.use !== u) return;
  u.look = fail ? "" : "started";
  if (fail) f.errs.set(findingId, fail);
  else {
    // All runs and the card are read anew: the run just started is in them.
    st.hist = { rows: [], next: "", loaded: false, loading: false, err: "" };
    apprunCardRead(st);
  }
  apprunPaint();
}
