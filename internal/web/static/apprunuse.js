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
// apprunAsk, apprunAlert, apprunSection, apprunPaint, apprunKeyed, apprunCardRead, apprunMore, APPRUN_FINDINGS_BAD, the view's
// findingsAsk, looked and histWarn), apprunmodel.js (appRunStr, appRunObj, appRunPath,
// appRunFindingsPath, appRunFindingsRows), appsmodel.js (appsHostOffset, APPS_MONTHS) and app.js's api.

const apprunUseChanged = "The skill changed since this report.";
// An Undo is not about a report: the change may be of last week's.
const apprunUseChangedSince = "The skill changed since.";

// The words for the codes a use or an undo is refused with. Any other refusal is said in the server's own words (apprunUseSaid).
const apprunUseWords = {
  changed: apprunUseChanged,
  twice: "This skill is in two places with the same text.",
  copy_only: "CuliBox does not write this file. Copy the words instead.",
  newer_change: "Undo the newer change of this skill first.",
  running: "This run is still going.",
  failed: "The file could not be written. Nothing was changed.",
  not_noted: "The skill was changed, but CuliBox could not note it.",
};

// apprunUseUnder: what was asked of the server and is not answered yet: a write on a finding of a run, an undo of a change (of the whole
// app, as "Changed by you" is), and the run [Look again] asks for. It is not the view's: Read again, or the page opened again, must not
// offer one a second time while it is under way. A write can wait long behind another one; the page sets no time limit on it.
const apprunUseUnder = new Set();
// apprunUseKey: of a write (run, finding), of an undo (null, change id), of a Look again (nothing more: it starts a run of the app).
const apprunUseKey = (st, ...what) => JSON.stringify([st.project, st.app, ...what]);
const apprunUseAsked = (...what) => apprunUseUnder.has(apprunUseKey(apprunSt, ...what));
const apprunUseWriting = (finding) => apprunUseAsked(apprunSt.run, finding);
const apprunUseUndoing = (changeId) => apprunUseAsked(null, changeId);

// apprunUseNew: what one view of a run holds: the changes CuliBox made for this app that are not undone, the line when they could not be
// read, the refusals in that list (change id -> line) and one that has no row to stand in (said), the refusals of a row's own button
// (finding id -> line; an answer's are st.findings.errs), the findings written whose answer no read has brought yet (acted), whether Look
// again started a run ("" | "started") with its warning ({finding, text}), and the latest read asked for (an older one that answers later
// is dropped).
function apprunUseNew() {
  return {
    changes: [], readErr: "", errs: new Map(), said: "", rowErrs: new Map(), acted: new Set(), look: "", warn: null, seq: 0, reading: null,
  };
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
  // A refusal of this row's button stands under that button and its lines, not under the answers, where it would read as theirs.
  const err = st.use.rowErrs.get(row.id);
  const said = err ? [apprunAlert(err)] : [];
  if (!v.state) return { after: said };
  const writing = apprunUseWriting(row.id);
  const busy = st.findings.busy.has(row.id);
  if (v.state === "can") {
    const place = appRunStr(v.place);
    return {
      button: apprunUseButton("Use this", writing, busy, () => apprunUseWrite(row.id), "use:" + row.id),
      after: [...(place ? [apprunUseNote("Writes to " + place, "muted")] : []), ...said],
    };
  }
  if (v.state === "used") {
    const id = appRunStr(v.change_id);
    const before = [apprunUseNote(apprunUseSince(row, id))];
    // Not now (a newer change of the skill, say): the server's reason stands where the button would.
    if (v.can_undo === false) {
      const why = appRunStr(v.why);
      return { before, button: null, after: [...(why ? [apprunUseNote(why, "muted")] : []), ...said] };
    }
    const undoing = writing || apprunUseUndoing(id);
    const undo = () => apprunUseUndo(id, row.id, false);
    return { before, button: id ? apprunUseButton("Undo", undoing, busy, undo, "use-undo:" + row.id) : null, after: said };
  }
  if (v.state === "changed") {
    const look = apprunUseAsked() ? "starting" : st.use.look;
    // aria-disabled, not disabled: it keeps the keyboard while the run is asked for and after (apprunUseLook starts one only).
    const label = look === "starting" ? "Starting…" : look === "started" ? "Started" : "Look again";
    const button = apprunBtn(label, "btn btn-sm apprun-use-btn", () => apprunUseLook(row.id), "use-look:" + row.id);
    if (look) button.setAttribute("aria-disabled", "true");
    const after = [apprunUseNote("Starts one run.", "muted")];
    if (st.use.warn && st.use.warn.finding === row.id) {
      const warn = apprunUseNote(st.use.warn.text, "apprun-warn");
      warn.setAttribute("role", "alert");
      after.push(warn);
    }
    after.push(...said);
    return { before: [apprunUseNote(apprunUseChanged)], button, after };
  }
  const why = appRunStr(v.why);
  return { after: [...(why ? [apprunUseNote(why, "muted")] : []), ...said] };
}

// apprunUseReason: an element that says why a press was refused, so that the keyboard can stand on it where no button is left.
function apprunUseReason(el, key) {
  el.setAttribute("tabindex", "-1");
  el.dataset.apprunKey = key;
  apprunKeyed.set(key, el);
  return el;
}

// apprunUseChanges: "Changed by you" below the findings, nothing when there is none (or a line when they could not be read).
function apprunUseChanges(st) {
  const u = st.use;
  if (!u || (u.changes.length === 0 && !u.readErr && !u.said)) return [];
  const sec = apprunSection("apprun-use-changes", "Changed by you");
  if (u.readErr) sec.append(apprunAlert(u.readErr));
  if (u.said) sec.append(apprunUseReason(apprunAlert(u.said), "use-said"));
  const f = st.findings && st.findings.state === "ok" ? [...st.findings.open, ...st.findings.setAside] : [];
  for (const c of u.changes) {
    const row = apprunMk("div", "apprun-use-change");
    row.append(apprunMk("span", "apprun-use-skill", c.skill), apprunMk("span", "apprun-use-day t-sm muted", apprunUseDay(c.at)));
    // Two changes of a skill on one day look alike: the suggestion says which is which, while this report still has it.
    const of = f.find((r) => r.id === c.finding);
    if (of && of.title) row.append(apprunMk("span", "apprun-use-title t-sm", of.title));
    if (c.canUndo) {
      const writing = apprunUseUndoing(c.id) || apprunUseWriting(c.finding);
      const busy = !!(st.findings && st.findings.busy && st.findings.busy.has(c.finding));
      row.append(apprunUseButton("Undo", writing, busy, () => apprunUseUndo(c.id, c.finding, true), "use-change:" + c.id));
    }
    const why = !c.canUndo && c.why ? apprunMk("span", "apprun-use-why t-sm muted", c.why) : null;
    if (why) row.append(why);
    const err = u.errs.get(c.id);
    // Not twice: a list read after a refusal may give the same sentence as the row's why.
    const alone = err && !(why && err === c.why) ? apprunAlert(err) : null;
    if (alone) row.append(alone);
    if (err) apprunUseReason(alone || why, "use-said:" + c.id);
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
// write moves is taken, into the rows on the page: each finding's use, and of those acted on (id, and any before it that no read has
// brought yet) the answer. The rows stay the same objects, so an answer being saved meanwhile is not lost. Resolves to the line for a
// findings read that failed, else "". An older read that answers after a newer one was asked for gives way to it.
function apprunUseRead(st, run, findings, id) {
  const u = st.use;
  if (id) u.acted.add(id);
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
    const got = appRunFindingsRows(list.reply);
    if (got.error) return APPRUN_FINDINGS_BAD;
    apprunUseTake(st.findings, got, u.acted);
    return "";
  })();
  return u.reading;
}

function apprunUseTake(f, fresh, acted) {
  const now = new Map([...fresh.open, ...fresh.setAside].map((row) => [row.id, row]));
  for (const row of [...f.open, ...f.setAside]) {
    const got = now.get(row.id);
    if (!got) continue;
    row.use = got.use;
    if (acted.delete(row.id)) Object.assign(row, { answer: got.answer, needs: got.needs });
  }
}

// --- the buttons -------------------------------------------------------------------------------------------------------------------------

const apprunUsePost = (path, body) => api(path, {
  method: "POST", credentials: "same-origin", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body),
});

// apprunUseSaid: a use or an undo refused, in the words for its code. An Undo has its own for two: there is no report to speak of, and
// nothing to copy where the server says what can be done by hand.
function apprunUseSaid(e, what, undo) {
  const code = e && e.code;
  if (undo && code === "changed") return apprunUseChangedSince;
  if (undo && code === "copy_only") return apprunErr(e, what);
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
    change: changeId, listed, from: listed ? "use-change:" + changeId : "use-undo:" + findingId, to: ["use:" + findingId],
  });
}

// apprunUseView: the page as it is now, when it is still on this app (with run: still on this run), else null. Read again, or the page
// opened again, may have made it anew since something was asked.
function apprunUseView(st, run) {
  const s = apprunSt;
  return s && s.project === st.project && s.app === st.app && (run === undefined || s.run === run) ? s : null;
}

// apprunUseLanded: a view's first findings read may still be out, with what was there before: this waits until it is in (apprunFindings
// waits on it first, so its rows are on the page by then).
async function apprunUseLanded(view) {
  if (view && view.findings && view.findings.state === "loading") await view.findingsAsk.catch(() => {});
}

// apprunUseSend: one write at a time on a finding. Its buttons stay off until the page was read again, so what is offered next is what the
// file now holds. The end is drawn in the view open then: of a use when it is still this run, of an undo (o.change) on any run of the app.
// A refusal is said where the press was (o.listed: the list's row of that change), else in the finding's row, else under "Changed by you".
// One that comes when the person has gone to All runs, or while the run is being read anew, may be dropped: the next read shows what the
// file holds. from and to are where the keyboard goes: back to the pressed button after a refusal, on to the opposite button after a write.
// A refusal said in the list keeps it there: a button further up would scroll the reason out of view.
async function apprunUseSend(o) {
  const st = apprunSt;
  if (!st || !st.use) return;
  const u = st.use;
  const run = st.run;
  const keys = [apprunUseKey(st, run, o.finding)];
  if (o.change) keys.push(apprunUseKey(st, null, o.change));
  const f = st.findings && st.findings.state === "ok" ? st.findings : null;
  if (keys.some((k) => apprunUseUnder.has(k)) || (f && f.busy.has(o.finding))) return;
  for (const k of keys) apprunUseUnder.add(k);
  if (f) f.errs.delete(o.finding);
  u.rowErrs.delete(o.finding);
  if (o.change) u.errs.delete(o.change);
  u.said = "";
  apprunPaint();
  let reply = null;
  let fail = null;
  try {
    reply = await apprunUsePost(appRunPath(st.project, st.app, o.path), o.body);
  } catch (e) {
    fail = e;
  }
  const view = () => {
    const s = apprunUseView(st, o.change ? undefined : run);
    return s && s.use ? s : null;
  };
  let now = view();
  let unread = "";
  // After these refusals too the file, or the button it has, is not what the page shows. A view made meanwhile (now.use !== u) was read
  // before the end.
  const moved = !!fail && (fail.code === "changed" || fail.code === "not_noted" || (fail.code === "copy_only" && !o.change));
  if (now && (!fail || moved || now.use !== u)) {
    await apprunUseLanded(now);
    now = view();
    if (now) unread = await apprunUseRead(now, now.run, true, o.finding);
  }
  for (const k of keys) apprunUseUnder.delete(k);
  now = view();
  if (!now) return;
  const rows = now.findings.state === "ok" ? [...now.findings.open, ...now.findings.setAside] : [];
  const row = rows.find((x) => x.id === o.finding);
  let said = unread;
  if (fail) said = apprunUseSaid(fail, o.what, !!o.change);
  else if (row && row.use && now.use.acted.has(o.finding)) {
    // Written, and no read brought the finding's new state: the pressed button must not be offered again.
    row.use = Object.assign({}, row.use, { state: appRunStr(appRunObj(reply).state) });
  }
  if (said) {
    const inList = o.change && (o.listed || now.run !== run) && now.use.changes.some((c) => c.id === o.change);
    if (inList) now.use.errs.set(o.change, said);
    else if (!row) now.use.said = said;
    // Not twice: a row that turned to "changed" says it itself.
    else if (!((said === apprunUseChanged || said === apprunUseChangedSince) && apprunUseOf(row).state === "changed")) {
      now.use.rowErrs.set(o.finding, said);
    }
  }
  apprunPaint();
  // After a refusal the pressed button may be gone: [Look again], or the opposite button, stands in its place.
  if (fail) apprunUseKeyboard(o.from, "use-said:" + o.change, "use-said", "use-look:" + o.finding, ...o.to, "edit:" + o.finding, "again");
  else apprunUseKeyboard(...o.to, ...(o.listed ? now.use.changes.map((c) => "use-change:" + c.id) : []), "again");
}

// apprunUseEnd: how a Look again ended, {run (where it was pressed), finding, fail, warn}, said on view, a run whose rows are there. On the
// run it was pressed on: in the pressed row. Another run of the app showed Starting… on every row that offers Look again: the pressed
// finding's there, else the first. With none there is no row to say it in: All runs says a warning, and a refusal is dropped.
function apprunUseEnd(view, end) {
  let id = end.finding;
  if (view.run !== end.run) {
    const offers = [...view.findings.open, ...view.findings.setAside].filter((r) => apprunUseOf(r).state === "changed");
    const row = offers.find((r) => r.id === id) || offers[0];
    id = row ? row.id : "";
  }
  if (!id) {
    if (end.warn) view.histWarn = end.warn;
  } else if (end.fail) view.use.rowErrs.set(id, end.fail);
  else Object.assign(view.use, { look: "started", warn: end.warn ? { finding: id, text: end.warn } : null });
}

// apprunUseLook: [Look again] asks for exactly what the card's Run now asks for, one run at a time for the app. Its end is said on the run
// on screen then (apprunUseEnd), a refusal in the server's words.
async function apprunUseLook(findingId) {
  const st = apprunSt;
  if (!st || !st.use || st.use.look) return;
  const run = st.run;
  const key = apprunUseKey(st);
  if (apprunUseUnder.has(key)) return;
  apprunUseUnder.add(key);
  st.findings.errs.delete(findingId);
  st.use.rowErrs.delete(findingId);
  apprunPaint();
  const end = { run, finding: findingId, fail: "", warn: "" };
  try {
    // What the card says when its Run now started but something beside it did not work (pfv-apps.js pfappPost).
    end.warn = appRunStr(appRunObj(await apprunUsePost(appRunPath(st.project, st.app, "/run"), {})).warning);
  } catch (e) {
    end.fail = apprunErr(e, "The run could not be started");
  }
  await apprunUseLanded(apprunUseView(st));
  apprunUseUnder.delete(key);
  const now = apprunUseView(st);
  if (!now) return;
  const detail = now.view === "detail";
  if (detail && now.findings && now.findings.state === "ok") apprunUseEnd(now, end);
  else {
    // A run still being read takes it once its rows are there (apprunFindings). A warning with no row on screen is said on All runs, and
    // a run started without one leaves what another's answer put there.
    if (detail && !now.findings) now.looked = { run: now.run, end };
    if (end.warn && (!detail || now.run !== run)) now.histWarn = end.warn;
  }
  if (!end.fail) {
    // All runs and the card are read anew: the run just started is in them.
    now.hist = { rows: [], next: "", loaded: false, loading: false, err: "" };
    apprunCardRead(now);
    // Already on All runs: nothing else would read it, and the list would stay blank (apprunMore draws).
    if (now.view === "history") {
      apprunMore();
      return;
    }
  }
  apprunPaint();
}
