"use strict";

// The Delete dialog of an app as data (apps phase 1, task F5). The facts and the token that binds a delete to them are the server's
// (GET /api/projects/{p}/apps/{app}/delete-facts: runs, first_run, last_run, reports, state_bytes, facts_token); this model keeps what the
// person did and decides when Delete is on:
//   - Export is a plain download of GET …/export (the browser follows the path; the zip is never read into the page);
//   - Delete is on only with the facts read, and after Export has been pressed or the person has ticked "Delete without exporting";
//   - it posts exactly the token of the facts on screen. If the server says the facts changed (a run ended meanwhile), they are read again
//     and what was done for the old ones (the export, the tick) no longer counts.
// Delete cannot be undone, so the words say so, name what goes and what stays, and say "project", never "profile".
// pfv-appsdelete.js draws it. Classic script: no require in the page; appsmodel.js's appsHostTime is read bare at call time.

const APPSDEL_EXPORT_LABEL = "Export first";
const APPSDEL_TICK_LABEL = "Delete without exporting";
const APPSDEL_READING = "Reading what it holds…";

const appsDelStr = (v) => (typeof v === "string" ? v : "");
const appsDelNum = (v) => (typeof v === "number" && isFinite(v) && v > 0 ? v : 0);
const appsDelPath = (project, app) => "/api/projects/" + encodeURIComponent(project) + "/apps/" + encodeURIComponent(app);

// appsDelNew: the state of a dialog opened on one app of one project.
//   facts null until read; token is the server's; loading while a read is out; err is the words on screen; exported / skip are the
//   person's two ways to Delete; posting while the delete is out; seq numbers the reads (only the newest is taken).
function appsDelNew(o) {
  const x = o && typeof o === "object" ? o : {};
  return { project: appsDelStr(x.project), app: appsDelStr(x.app), seq: 0, facts: null, token: "", loading: true, err: "", exported: false, skip: false, posting: false, again: "" };
}

// appsDelAsk: read the facts again: {seq, path}. An earlier read's answer is dropped when it comes back (appsDelTake / appsDelFail).
function appsDelAsk(st) {
  st.seq++;
  st.loading = true;
  st.facts = null;
  st.token = "";
  st.err = st.again; // the words of a facts_changed refusal stay while the facts are read again
  return { seq: st.seq, path: appsDelPath(st.project, st.app) + "/delete-facts" };
}

// appsDelExportPath: where Export downloads from.
const appsDelExportPath = (project, app) => appsDelPath(project, app) + "/export";

// appsDelTake: the facts answer for ask seq. false when it is not the newest ask. A reply with no token is no facts: Delete could not
// be bound to what was shown, so the person is told and can read again.
function appsDelTake(st, seq, reply) {
  if (seq !== st.seq) return false;
  st.loading = false;
  const r = reply && typeof reply === "object" ? reply : {};
  const said = st.again;
  st.again = "";
  if (appsDelStr(r.facts_token) === "") {
    st.err = "What it holds could not be read";
    return true;
  }
  st.err = said;
  st.token = r.facts_token;
  st.facts = { runs: appsDelNum(r.runs), first: appsDelStr(r.first_run), last: appsDelStr(r.last_run), reports: appsDelNum(r.reports), bytes: appsDelNum(r.state_bytes) };
  return true;
}

// appsDelFail: the facts could not be read (words as the server or the page says them). false when it is not the newest ask.
function appsDelFail(st, seq, msg) {
  if (seq !== st.seq) return false;
  st.loading = false;
  st.again = "";
  st.err = appsDelStr(msg) || "What it holds could not be read";
  return true;
}

function appsDelExported(st) { st.exported = true; }
function appsDelSkip(st, on) { st.skip = on === true; }

// appsDelReady: may Delete be pressed now, and if not, why not.
function appsDelReady(st) {
  if (st.posting) return { ok: false, why: "Deleting…" };
  if (st.facts === null || st.token === "") return { ok: false, why: st.loading ? APPSDEL_READING : "What it holds has not been read" };
  if (!st.exported && !st.skip) return { ok: false, why: "Press Export first, or tick “" + APPSDEL_TICK_LABEL + "”" };
  return { ok: true, why: "" };
}

// appsDelConfirmBody: the delete's POST body: the token of the facts on screen.
function appsDelConfirmBody(st) { return { facts_token: st.token }; }

// appsDelRefused: the delete (or the page) failed. The server's words stay on screen; with no answer from the server, say what could not be
// done. "reread" when what it holds changed (code facts_changed): the caller reads the facts again, and the export or the tick given for the
// old facts no longer counts. "shown" otherwise: Delete can be pressed again.
function appsDelRefused(st, e) {
  st.posting = false;
  const msg = e && e.message ? String(e.message) : "";
  st.err = e && e.status ? msg : "The app could not be deleted" + (msg ? ": " + msg : "");
  if (e && e.code === "facts_changed") {
    st.exported = false;
    st.skip = false;
    st.again = st.err;
    return "reread";
  }
  return "shown";
}

// appsDelBytes: "900 bytes", "1.5 MB" (1024-based, one decimal from KB up).
function appsDelBytes(n) {
  if (n < 1024) return n + (n === 1 ? " byte" : " bytes");
  const units = ["KB", "MB", "GB", "TB"];
  let v = n / 1024;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
  return v.toFixed(1) + " " + units[i];
}

// appsDelFactLines: what the server counted, in plain words.
function appsDelFactLines(f) {
  const out = [];
  const first = appsHostTime(f.first);
  const last = appsHostTime(f.last);
  if (f.runs === 0) out.push("It has not run yet");
  else if (f.runs === 1) out.push("1 run" + (first || last ? ", on " + (first || last) : ""));
  else out.push(f.runs + " runs" + (first && last ? ", the first on " + first + " and the latest on " + last : ""));
  out.push(f.reports === 0 ? "No saved reports" : f.reports + (f.reports === 1 ? " saved report" : " saved reports"));
  out.push(f.bytes === 0 ? "No saved data" : "Saved data: " + appsDelBytes(f.bytes));
  return out;
}

// appsDelView: everything the dialog draws.
//   -> {title, lead, facts, stays, exportLabel, exportNote, exported, tick: {label, checked}, deleteLabel, ready, err, wait, retry}
function appsDelView(st) {
  const ready = appsDelReady(st);
  return {
    title: "Delete " + st.app + "?",
    lead: "This deletes " + st.app + " from " + st.project + ": its run history, saved reports, saved data, set-up and approval. It cannot be undone. This month's paid-API spending stays counted, so turning it on again starts a trial.",
    facts: st.facts ? appsDelFactLines(st.facts) : [],
    stays: "The project itself stays.",
    exportLabel: st.exported ? "Export again" : APPSDEL_EXPORT_LABEL,
    exportNote: st.exported
      ? "Export started: check your downloads for culibox-app-" + st.app + ".zip before you delete."
      : "The export is a zip of its saved data and its reports, to keep before you delete.",
    exported: st.exported,
    tick: { label: APPSDEL_TICK_LABEL, checked: st.skip },
    deleteLabel: "Delete",
    ready,
    err: st.err,
    wait: st.loading ? APPSDEL_READING : "",
    retry: st.facts === null && !st.loading,
  };
}

if (typeof module !== "undefined" && module.exports) {
  if (typeof appsHostTime === "undefined") globalThis.appsHostTime = require("./appsmodel.js").appsHostTime;
  module.exports = {
    appsDelNew, appsDelAsk, appsDelTake, appsDelFail, appsDelReady, appsDelView, appsDelExported, appsDelSkip, appsDelConfirmBody,
    appsDelRefused, appsDelExportPath, appsDelBytes,
  };
}
