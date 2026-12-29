"use strict";

// An app's runs (apps phase 1, task F4): index.html's #app-runs-page, a page of pagehost.js on the desktop and a modal on the phone (over
// the project editor). Two views of one app instance:
//   - the history: its runs newest first, a page at a time (GET …/runs with the API's limit and its before cursor; Show more asks for
//     the next page, never for everything); skipped slots are rows in plain words with nothing to open;
//   - one run: its head, the step map (an ordered list, across on the desktop and down on the phone; a tap on a step shows its
//     attempts, their reasons and its output.json), what the run really did next to what the app declares (apprunmodel.js
//     appRunMeasures: websites, AWS credentials issued, money, agent budget), its report.md, and Approve when it is the trial the card
//     waits on (posts exactly the card's run and hash, then goes back to the card).
// The Apps card opens it through pfv-apps.js's hooks: runDetail(card, run) ("See the whole run" in the Approve panel) and runs(card)
// (the card's "Run history").
//
// Every server string goes on the page as text (textContent). report.md is written by a step box, so it is untrusted: it becomes DOM only
// through mdRenderFragment (mdsafe.js: marked, DOMPurify with MD_PURIFY, then the walk that loads nothing remote and gates every link). A
// relative image has no file to come from (apprunNoFile), so the walk draws its placeholder. After the walk, still in the fragment,
// apprunTame keeps only an allowlist of attributes and classes, gates every link once, and leaves no control or media (its words stay,
// as text), so the report cannot pass for the page, act on it, or reach a file. A report over APP_RUN_REPORT_MAX is not
// read past that size, nor drawn: a download link takes its place (the server sends it with CSP sandbox). A step's output.json is shown
// as text in a <pre>. The recreate command of a failed step lives only in the log (Outcome.Err): a step shows its reason, nothing to copy.
//
// Classic script: every top-level name starts with apprun/APPRUN_ (apprunmodel.js's are appRun/APP_RUN_). Read bare at call time:
// apprunmodel.js, apprunedit.js's apprunEditBlock, apprunuse.js, appsmodel.js, mdsafe.js's mdRenderFragment, the vendored marked and DOMPurify,
// app.js's api and sysNoteSignedOut, shell.js's openDialog, pagehost.js's currentPage and pfv-apps.js's pfappRegisterHook,
// pfappOpenFromLibrary and pfappReload.

const APPRUN_ID = "app-runs-page";
const APPRUN_TOO_LARGE = "This report is too large to show here.";
const APPRUN_FINDINGS_BAD = "The findings in this report could not be read.";
const APPRUN_CURSOR_GONE = "Older runs were removed; Read again";

// apprunSt: the open page's state, null while it is closed. Every answer checks it is still the state it was asked for.
//   project, app, card (the latest card read: Approve), view ("history" | "detail"),
//   hist {rows, next, loaded, loading, err}, run (the run id on screen), detail, detailErr, node (the step tapped),
//   outputs (step -> {state, text, msg}), report (null | {state: "loading" | "ok" | "big" | "err", node, msg}), approving, approveErr,
//   pollTimer (the one planned read of a running run, null when none), polling (that read is under way),
//   opening (the step whose Open session is under way, "" when none) and openingRun (its run): one open at a time, kept across a trip to
//   another run and back (F6 review m4); openErr ({step, msg} of the last refusal, null when none);
//   wantReport (Latest report: scroll to the report and focus it once it is drawn),
//   findings (null | {state: "none" | "loading" | "err" | "ok", msg, error, open, setAside, asideOpen, busy (finding ids being saved), errs (id -> refusal line)}:
//   the findings of the run's report.json and the buttons that mark them),
//   use (null | apprunuse.js apprunUseNew: what CuliBox wrote into skills for this app; the writes under way are apprunUseUnder's, outside
//   the view), findingsAsk (the latest findings read asked for), looked (null | {run, end}: how Look again ended while run was being read),
//   histWarn (the warning of a run Look again started that no row on screen says, said on All runs).
let apprunSt = null;

// A running run is read again this often while its page is on screen in a shown tab (the Apps card's pace, pfv-apps.js PFAPP_POLL_MS).
const APPRUN_POLL_MS = 4000;

// apprunNoFile: where a relative image of the report is read from: nowhere (an app's report has no files beside it here).
const apprunNoFile = () => "";

function apprunMk(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text != null) e.textContent = text;
  return e;
}

// apprunKeyed: the buttons of the paint under way by their key, so a repaint (every answer and tap draws the view again) gives the
// keyboard back to the button that had it: the same step of the map, Show more, a run row.
let apprunKeyed = new Map();
// apprunLastRow: the last row of the history the paint under way drew (where the keyboard goes when Show more is gone).
let apprunLastRow = null;

function apprunBtn(label, cls, go, key) {
  const b = apprunMk("button", cls, label);
  b.type = "button";
  b.onclick = () => go();
  if (key) {
    b.dataset.apprunKey = key;
    apprunKeyed.set(key, b);
  }
  return b;
}

// apprunErr: a refusal in the server's words; a failure with no answer says what could not be done.
function apprunErr(e, what) {
  const msg = e && e.message ? String(e.message) : "";
  if (e && e.status && e.status < 500) return msg;
  return what + (msg ? ": " + msg : "");
}

const apprunAsk = (path) => api(path, { credentials: "same-origin" });

// apprunWire: once per page: closing the page (Esc, ✕, another page, the phone's Back) ends its state; Back goes to the card.
function apprunWire(d) {
  if (d.__apprunWired) return;
  d.__apprunWired = true;
  d.addEventListener("close", () => { apprunStopPoll(apprunSt); apprunSt = null; });
  const back = document.getElementById("apprun-back");
  if (back) back.onclick = () => apprunBack();
}

// apprunOpen: the page for card's app, on run (its detail) or, with none, on its history. true when shown. opts.focus "report" (the card's
// Latest report): once the run's report is drawn (or told not to be), the page scrolls to it and the keyboard goes to it, once.
function apprunOpen(card, run, opts) {
  if (typeof document === "undefined" || typeof api !== "function") return false;
  const c = card && typeof card === "object" ? card : {};
  const d = document.getElementById(APPRUN_ID);
  if (!d || typeof c.project !== "string" || c.project === "" || typeof c.app !== "string" || c.app === "") return false;
  apprunWire(d);
  apprunStopPoll(apprunSt);
  apprunSt = {
    project: c.project, app: c.app, card: c, view: "history", hist: { rows: [], next: "", loaded: false, loading: false, err: "" },
    run: "", detail: null, detailErr: "", node: "", outputs: new Map(), report: null, approving: false, approveErr: "", see: false,
    pollTimer: null, polling: false, opening: "", openingRun: "", openErr: null, wantReport: !!(opts && opts.focus === "report"),
    findings: null, use: null, looked: null, histWarn: "",
  };
  if (typeof openDialog === "function") openDialog(APPRUN_ID);
  else if (!d.open && typeof d.showModal === "function") d.showModal();
  apprunCardRead(apprunSt);
  if (typeof run === "string" && run !== "") apprunShowRun(run);
  else apprunShowHistory();
  return true;
}

// apprunCardRead: the card as it is now (Approve is offered only for the trial it waits on). A failure keeps the card it was opened with.
async function apprunCardRead(st) {
  try {
    const r = await apprunAsk(appRunPath(st.project, st.app, ""));
    if (st !== apprunSt || !r || !r.app || typeof r.app !== "object") return;
    st.card = r.app;
    apprunPaint();
  } catch (_) { /* the card it was opened with stands */ }
}

// apprunBack: back to the app's card: on the desktop the project's page at its Apps block (this page gives way to it); on the phone the
// run page closes over the project editor, whose cards are read again.
function apprunBack() {
  const st = apprunSt;
  if (!st) return;
  const desk = typeof currentPage === "function" && currentPage() === APPRUN_ID;
  if (desk && typeof pfappOpenFromLibrary === "function") {
    pfappOpenFromLibrary({ on_in: [st.project] });
    return;
  }
  const d = document.getElementById(APPRUN_ID);
  if (d && d.open) d.close();
  if (typeof pfappReload === "function") pfappReload(st.project);
}

// --- reading -----------------------------------------------------------------------------------------------------------------------------

function apprunShowHistory() {
  const st = apprunSt;
  if (!st) return;
  apprunStopPoll(st);
  st.view = "history";
  apprunPaint();
  if (!st.hist.loaded) apprunMore();
}

// apprunMore: the next page of the history (the first one when none was read). One read at a time.
async function apprunMore() {
  const st = apprunSt;
  if (!st || st.hist.loading) return;
  const h = st.hist;
  h.loading = true;
  h.err = "";
  apprunPaint();
  try {
    const r = await apprunAsk(appRunListPath(st.project, st.app, h.loaded ? h.next : ""));
    if (st !== apprunSt) return;
    const got = appRunHistory(h, r);
    h.rows = got.rows;
    h.next = got.next;
    h.loaded = true;
  } catch (e) {
    if (st !== apprunSt) return;
    // The run the cursor names is gone (retention): asking with it again would only be refused again.
    if (h.loaded && e && e.code === "no_run") {
      h.next = "";
      h.err = APPRUN_CURSOR_GONE;
    } else h.err = apprunErr(e, "The runs could not be read");
  }
  h.loading = false;
  apprunPaint();
}

// apprunAgain: Read again: the view on screen from the start.
function apprunAgain() {
  const st = apprunSt;
  if (!st) return;
  apprunCardRead(st);
  if (st.view === "detail") { apprunShowRun(st.run); return; }
  if (st.hist.loading) return;
  st.hist = { rows: [], next: "", loaded: false, loading: false, err: "" };
  apprunMore();
}

async function apprunShowRun(run) {
  const st = apprunSt;
  if (!st) return;
  apprunStopPoll(st);
  Object.assign(st, { view: "detail", run, detail: null, detailErr: "", node: "", outputs: new Map(), report: null, approveErr: "", see: false, openErr: null, findings: null, use: null, histWarn: "" });
  apprunPaint();
  let d;
  try {
    d = await apprunAsk(appRunDetailPath(st.project, st.app, run));
  } catch (e) {
    if (st !== apprunSt || st.run !== run) return;
    st.detailErr = apprunErr(e, "The run could not be read");
    apprunPaint();
    return;
  }
  if (st !== apprunSt || st.run !== run || !d || typeof d !== "object") return;
  st.detail = d;
  if (d.has_report === true) apprunReport(st, run);
  apprunFindings(st, run);
  apprunPaint();
  apprunPlan(st);
}

// --- a running run is read again ---------------------------------------------------------------------------------------------------------

function apprunRunning(st) {
  return !!(st && st.view === "detail" && st.detail && st.detail.run && st.detail.run.state === "running");
}

// apprunOnScreen: the run page is open, in a tab that is shown, and no other page has taken its place.
function apprunOnScreen() {
  if (typeof document === "undefined" || document.hidden) return false;
  const d = document.getElementById(APPRUN_ID);
  if (!d || !d.open) return false;
  const cur = typeof currentPage === "function" ? currentPage() : "";
  return cur === "" || cur === APPRUN_ID;
}

function apprunStopPoll(st) {
  if (!st || st.pollTimer === null || st.pollTimer === undefined) return;
  if (typeof clearTimeout === "function") clearTimeout(st.pollTimer);
  st.pollTimer = null;
}

// apprunPlan: one read in APPRUN_POLL_MS while the run on screen is running. Never two planned, never one while a read is under way.
function apprunPlan(st) {
  if (st !== apprunSt || st.pollTimer !== null || st.polling || !apprunRunning(st) || !apprunOnScreen() || typeof setTimeout !== "function") return;
  const run = st.run;
  st.pollTimer = setTimeout(() => {
    st.pollTimer = null;
    if (st !== apprunSt || st.run !== run || !apprunRunning(st) || !apprunOnScreen()) return;
    apprunRefresh(st, run);
  }, APPRUN_POLL_MS);
}

// apprunRefresh: the running run read again in place (the open step and the outputs read stay). Once it has ended the card is read again,
// as Approve may now be offered, and its report is read.
async function apprunRefresh(st, run) {
  if (st.polling) return;
  apprunStopPoll(st);
  st.polling = true;
  let d = null;
  try {
    d = await apprunAsk(appRunDetailPath(st.project, st.app, run));
  } catch (_) { /* the run on screen stands; the next read tries again */ }
  st.polling = false;
  if (st !== apprunSt || st.run !== run || st.view !== "detail") return;
  if (d && typeof d === "object") {
    st.detail = d;
    if (!apprunRunning(st)) {
      apprunCardRead(st);
      if (d.has_report === true && !st.report) apprunReport(st, run);
      if (!st.findings) apprunFindings(st, run);
    }
    const n = st.node ? appRunNodes(d).find((x) => x.id === st.node) : null;
    if (n && n.ran && !st.outputs.has(n.id)) apprunOutput(st, run, n.id);
  }
  apprunPaint();
  apprunPlan(st);
}

// A hidden tab is not polled; shown again, the running run on screen is read at once, which plans the poll again.
if (typeof document !== "undefined" && typeof document.addEventListener === "function") {
  document.addEventListener("visibilitychange", () => {
    const st = apprunSt;
    if (!st) return;
    if (document.hidden) { apprunStopPoll(st); return; }
    if (apprunRunning(st) && apprunOnScreen()) apprunRefresh(st, st.run);
  });
}

// apprunFetchText: GET a text the server sends as text a page cannot run (report.md, a step's output.json), reading at most max bytes:
// {text}, or {tooLarge: true} once more than max came (the rest is cancelled, never read). A refusal throws as api() does.
async function apprunFetchText(path, max) {
  const res = await fetch(path, { credentials: "same-origin" });
  if (res.status === 401 && typeof sysNoteSignedOut === "function") sysNoteSignedOut();
  if (!res.ok) {
    let msg = res.statusText || "";
    let code = "";
    try { const b = await res.json(); msg = (b && b.error) || msg; code = (b && b.code) || ""; } catch (_) { /* no JSON body */ }
    throw Object.assign(new Error(msg), { status: res.status, code });
  }
  const drop = () => { if (res.body && typeof res.body.cancel === "function") res.body.cancel().catch(() => {}); };
  const told = Number(res.headers && typeof res.headers.get === "function" ? res.headers.get("Content-Length") : NaN);
  if (told > max) { drop(); return { tooLarge: true }; }
  if (res.body && typeof res.body.getReader === "function" && typeof TextDecoder === "function") {
    const rd = res.body.getReader();
    const dec = new TextDecoder();
    let n = 0;
    let text = "";
    for (;;) {
      const { done, value } = await rd.read();
      if (done) break;
      n += value.byteLength;
      if (n > max) {
        try { rd.cancel().catch(() => {}); } catch (_) { /* gone already */ }
        return { tooLarge: true };
      }
      text += dec.decode(value, { stream: true });
    }
    return { text: text + dec.decode() };
  }
  const text = await res.text();
  return text.length > max ? { tooLarge: true } : { text };
}

// apprunReport: read the run's report.md and make its DOM once (apprunReportNode); a repaint moves the same node.
async function apprunReport(st, run) {
  st.report = { state: "loading" };
  let r;
  try {
    r = await apprunFetchText(appRunReportPath(st.project, st.app, run), APP_RUN_REPORT_MAX);
  } catch (e) {
    if (st !== apprunSt || st.run !== run) return;
    st.report = { state: "err", msg: apprunErr(e, "The report could not be read") };
    apprunPaint();
    return;
  }
  if (st !== apprunSt || st.run !== run) return;
  st.report = r.tooLarge ? { state: "big" } : { state: "ok", node: apprunReportNode(r.text) };
  apprunPaint();
}

// apprunFindings: read the findings of an ended run (its report.json, through the server's contract). A run with none (404) draws no section;
// a list the server could not read is said in one line, with no buttons.
async function apprunFindings(st, run) {
  if (!appRunWantsFindings(st.detail)) return;
  st.findings = { state: "loading" };
  const looked = st.looked && st.looked.run === run ? st.looked.end : null;
  const use = apprunUseNew();
  st.use = use;
  st.looked = null;
  apprunUseRead(st, run, false).then(() => apprunPaint()); // not one with the findings: neither waits for the other
  let r;
  try {
    st.findingsAsk = apprunAsk(appRunFindingsPath(st.project, st.app, run)); // a write that ends meanwhile waits on it (apprunUseSend)
    r = await st.findingsAsk;
  } catch (e) {
    // st.use !== use: the run was read anew, or another one opened, since this read was asked: its answer is old.
    if (st !== apprunSt || st.use !== use) return;
    st.findings = e && e.status === 404 ? { state: "none" } : { state: "err", msg: apprunErr(e, "The findings could not be read") };
    apprunPaint();
    return;
  }
  if (st !== apprunSt || st.use !== use) return;
  const rows = appRunFindingsRows(r);
  st.findings = { state: "ok", error: rows.error, open: rows.open, setAside: rows.setAside, asideOpen: false, busy: new Set(), errs: new Map() };
  if (looked) apprunUseEnd(st, looked);
  apprunPaint();
}

// apprunMark: one tap on a finding's button. The row's buttons are off while it is saved; a refusal is said in the row in the server's words.
async function apprunMark(row, answer, key) {
  const st = apprunSt;
  const f = st && st.findings;
  if (!f || f.state !== "ok" || f.busy.has(row.id)) return;
  const run = st.run;
  f.busy.add(row.id);
  f.errs.delete(row.id);
  st.use.rowErrs.delete(row.id);
  apprunPaint();
  let r = null;
  let fail = "";
  try {
    r = await api(appRunFeedbackPath(st.project, st.app, run), {
      method: "POST", credentials: "same-origin", headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ finding_id: row.id, answer }),
    });
  } catch (e) {
    fail = apprunErr(e, "The answer could not be saved");
  }
  if (st !== apprunSt || st.run !== run || st.findings !== f) return;
  f.busy.delete(row.id);
  if (fail) f.errs.set(row.id, fail);
  else {
    const opt = row.options.find((x) => x.id === answer);
    row.answer = { id: answer, label: opt ? opt.label : answer, at: appRunStr(appRunObj(r).at) };
    st.use.acted.delete(row.id); // this answer is newer than any a read after a write could still owe the row
  }
  apprunPaint();
  const again = apprunKeyed.get(key);
  if (again && typeof again.focus === "function" && (!document.activeElement || document.activeElement === document.body)) again.focus();
}

// apprunReportNode: report.md as the page shows it. The text becomes DOM in one place only, mdRenderFragment (mdsafe.js): marked, then
// DOMPurify with MD_PURIFY, then the walk. Without the libraries, or when the markup cannot be made (a document nested deeper than marked
// can follow), the text is shown as text.
function apprunReportNode(text) {
  const wrap = apprunMk("div", "md-body apprun-report");
  let frag = null;
  if (typeof mdRenderFragment === "function" && typeof marked !== "undefined" && marked && typeof marked.parse === "function" &&
    typeof DOMPurify !== "undefined" && DOMPurify) {
    try {
      frag = mdRenderFragment(text, { marked, purify: DOMPurify, hljs: null, rewrite: apprunNoFile, where: "report.md" });
    } catch (_) {
      frag = null;
    }
  }
  if (frag) {
    apprunTame(frag);
    wrap.appendChild(frag);
  } else wrap.append(apprunMk("p", "apprun-note t-sm muted", "Shown as plain text: the report could not be drawn."), apprunMk("pre", "apprun-pre", text));
  return wrap;
}

// What a report may carry, after DOMPurify (3.1.6 keeps class, id, role, aria-*, data-*, popover, label and its for, button, ... by
// default, and MD_PURIFY takes few of them off) and the walk. A report is written by a step box and drawn on the page where Approve is,
// which on the desktop is a non-modal page with the rest of the app live behind it. So what is kept is an allowlist, not a denylist:
//  - attributes: only APPRUN_REPORT_KEEP (a table's spans, a list's start, a language, a tooltip, an image's alt). Everything else goes,
//    an <a>'s #fragment href too (the only href the walk leaves): the report's own ids are taken off, so a fragment can only name an id of
//    the page, and a click would scroll to it and move the keyboard to it. This holds on every element, SVG too: an id or a class of the
//    page's would pass for the page (.vt-menu is fixed and above it), aria-* and for point at the page's controls, data-apprun-key would steer
//    apprunPaint's keyboard to a page button, role, tabindex and hidden change what the page's order and its reader say;
//  - links: an <a> with a data-href (the walk's gated link, or one the report wrote to look like it: the two cannot be told apart) is
//    made again, a new <a> with the same content gated by mdsafe.js's own mdGate, once: so every link left is a real gated link (it asks
//    before anything opens, like any link of the report) and is the only element with md-link, data-href, role and tabindex. One whose
//    address would run script is left a plain <a>;
//  - classes: language-* (a code block's fence), md-link only as mdGate gives it, md-blocked only on a placeholder: a <span> that says
//    what was blocked and holds at most its link;
//  - a control (a button, a label, a form, a field, a dialog) or a details that is open by itself would act or float as the page's (a
//    label forwards a click to the page control its for names): its words are kept, as text;
//  - an image, a picture, a video or an audio: a report has no files beside it, and what is left after the walk is CuliBox's own read
//    route (a file of this machine) or an inline picture (a picture of a button): a placeholder.
const APPRUN_REPORT_KEEP = new Set(["title", "alt", "colspan", "rowspan", "align", "start", "lang", "dir"]);
const APPRUN_REPORT_CONTROLS = new Set(["button", "label", "form", "input", "dialog", "select", "textarea"]);
const APPRUN_REPORT_MEDIA = new Map([["img", "image"], ["picture", "image"], ["video", "video"], ["audio", "audio"], ["source", "media"]]);
const APPRUN_BLOCKED_TEXT = /^(?:remote )?(?:image|video|audio|media) blocked$/;

const apprunTag = (el) => String(el.localName || el.tagName).toLowerCase();

// apprunPlaceholder: whether a <span class="md-blocked"> is one as mdsafe.js's mdPlaceholder makes it: its words say what was blocked,
// followed at most by one link whose words are its own address (cut at 59 characters and an ellipsis, as mdPlaceholder cuts it).
function apprunPlaceholder(el) {
  const kids = Array.from(el.querySelectorAll("*"));
  const text = String(el.textContent);
  if (!kids.length) return APPRUN_BLOCKED_TEXT.test(text);
  if (kids.length !== 1 || apprunTag(kids[0]) !== "a") return false;
  const link = String(kids[0].textContent);
  const url = String(kids[0].getAttribute("data-href") || "");
  if (url === "" || (link !== url && !(url.length > 60 && link === url.slice(0, 59) + "\u2026"))) return false;
  return text.endsWith(" " + link) && APPRUN_BLOCKED_TEXT.test(text.slice(0, text.length - link.length - 1));
}

// apprunRelink: a new <a> in place of el, with el's content, gated once by mdGate (or left plain when its address would run script).
function apprunRelink(doc, el) {
  const url = el.getAttribute("data-href");
  const a = doc.createElement("a");
  a.append(...Array.from(el.childNodes));
  el.replaceWith(a);
  if (typeof mdGate === "function" && typeof mdUnsafeLink === "function" && !mdUnsafeLink(url)) mdGate(a, url, "report.md");
}

// apprunTame: the rules above, on the fragment, after the walk and before it is put on the page (an image adopted into the page would load).
function apprunTame(root) {
  const doc = root.ownerDocument || document;
  for (const el of Array.from(root.querySelectorAll("*"))) {
    if (!root.contains(el)) continue; // inside something already replaced
    const tag = apprunTag(el);
    if (APPRUN_REPORT_MEDIA.has(tag)) {
      const span = doc.createElement("span");
      span.className = "md-blocked";
      span.textContent = APPRUN_REPORT_MEDIA.get(tag) + " blocked";
      el.replaceWith(span);
      continue;
    }
    if (APPRUN_REPORT_CONTROLS.has(tag) || (tag === "details" && el.hasAttribute("open"))) {
      el.replaceWith(doc.createTextNode(el.textContent));
      continue;
    }
    if (tag === "a" && el.hasAttribute("data-href")) { apprunRelink(doc, el); continue; } // its content is walked below, in its new place
    const cls = String(el.getAttribute("class") || "").split(/\s+/).filter(Boolean)
      .filter((c) => /^language-[\w+#.-]+$/.test(c) || (c === "md-blocked" && tag === "span" && apprunPlaceholder(el)));
    for (const a of Array.from(el.attributes)) {
      if (APPRUN_REPORT_KEEP.has(a.name)) continue;
      el.removeAttribute(a.name);
    }
    if (cls.length) el.setAttribute("class", cls.join(" "));
  }
}

// apprunSelect: a tap on a step of the map: its panel opens (or closes when it was open), and its output is read once.
function apprunSelect(step) {
  const st = apprunSt;
  if (!st || !st.detail) return;
  st.node = st.node === step ? "" : step;
  apprunPaint();
  if (st.node === "" || st.outputs.has(step)) return;
  const n = appRunNodes(st.detail).find((x) => x.id === step);
  if (!n || !n.ran) return;
  apprunOutput(st, st.run, step);
}

async function apprunOutput(st, run, step) {
  st.outputs.set(step, { state: "loading" });
  let v;
  try {
    const r = await apprunFetchText(appRunOutputPath(st.project, st.app, run, step), APP_RUN_OUTPUT_MAX);
    v = r.tooLarge ? { state: "err", msg: "This step's output is too large to show here." } : { state: "ok", text: appRunOutputText(r.text) };
  } catch (e) {
    v = e && e.code === "no_output" ? { state: "none" } : { state: "err", msg: apprunErr(e, "The output could not be read") };
  }
  if (st !== apprunSt || st.run !== run) return;
  st.outputs.set(step, v);
  apprunPaint();
}

// apprunOpenSession: Open session on a step (task F6): the server starts an interactive session over a copy of the step's
// conversation, from this page's signed-in session. Done: the session list is read (the strip knows the new session) and its pane opens
// (openTerminal closes this page, as every other start does). A refusal stays beside the step in the server's words. The session exists
// once the server has answered, so it opens even when this page was closed meanwhile; an error is drawn only while the page is on screen.
async function apprunOpenSession(step) {
  const st = apprunSt;
  if (!st || !st.detail || st.opening) return;
  const run = st.run;
  st.opening = step;
  st.openingRun = run;
  st.openErr = null;
  apprunPaint();
  let s;
  try {
    s = await api(appRunOpenPath(st.project, st.app, run, step), {
      method: "POST", credentials: "same-origin", headers: { "Content-Type": "application/json" }, body: "{}",
    });
    if (!s || typeof s !== "object" || typeof s.id !== "string" || s.id === "") {
      throw new Error("The session started, but this page was not told which one; look for it in the session list");
    }
  } catch (e) {
    if (st !== apprunSt) return;
    // The open is over: another may be asked. Its refusal is drawn only for the run it was asked on.
    st.opening = "";
    st.openingRun = "";
    if (st.run === run) st.openErr = { step, msg: apprunErr(e, "The session could not be opened") };
    apprunPaint();
    return;
  }
  if (st === apprunSt) {
    st.opening = "";
    st.openingRun = "";
    apprunPaint();
  }
  try {
    if (typeof refreshSessions === "function") await refreshSessions();
  } catch (_) { /* the pane opens from the answer; the strip catches up on its next read */ }
  // On the phone this page is a dialog over the project editor (Settings, a modal too), not a page: openTerminal closes a page
  // (closePageHolds) but not a dialog, so the pane would open behind them. Both shut first there (the editor keeps its form, as
  // openReviewFile leaves it); on the desktop this is the page, which openTerminal closes.
  const d = document.getElementById(APPRUN_ID);
  if (d && d.open && !(typeof currentPage === "function" && currentPage() === APPRUN_ID)) {
    d.close();
    if (typeof closeDialog === "function") closeDialog("settings-modal");
  }
  if (typeof openTerminal === "function") openTerminal(s.id, typeof s.name === "string" && s.name !== "" ? s.name : s.id);
}

// apprunApprove: Approve from the run page: exactly the card's run and hash, from this page's signed-in session. Done: back to the card,
// which the server now says is approved. A refusal's words stay here.
// act is the card's Approve action as the box was drawn with it (appsmodel.js).
async function apprunApprove(act) {
  const st = apprunSt;
  const body = appsApproveBody(act);
  if (!st || st.approving || !body || body.run !== st.run) return;
  st.approving = true;
  st.approveErr = "";
  apprunPaint();
  try {
    await api(appRunPath(st.project, st.app, "/approve"), {
      method: "POST", credentials: "same-origin", headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
  } catch (e) {
    if (st !== apprunSt) return;
    st.approving = false;
    if (st.run === body.run) st.approveErr = apprunErr(e, "The trial could not be approved");
    apprunPaint();
    apprunCardRead(st);
    return;
  }
  if (st !== apprunSt) return;
  st.approving = false;
  apprunBack();
}

// --- drawing -----------------------------------------------------------------------------------------------------------------------------

function apprunPaint() {
  const st = apprunSt;
  const body = document.getElementById("apprun-body");
  if (!st || !body) return;
  const title = document.getElementById("apprun-title");
  const desc = document.getElementById("apprun-desc");
  if (title) title.textContent = st.view === "detail" && st.detail ? appRunHead(st.detail, st.app).title : (st.view === "detail" ? "Run of " : "Runs of ") + st.app;
  if (desc) desc.textContent = "Project " + st.project + ". Times are host time.";
  const had = document.activeElement;
  const key = had && had !== body && body.contains(had) && had.dataset ? had.dataset.apprunKey || "" : "";
  apprunKeyed = new Map();
  apprunLastRow = null;
  body.replaceChildren(...(st.view === "detail" ? apprunDetailNodes(st) : apprunHistoryNodes(st)));
  let again = key ? apprunKeyed.get(key) : null;
  // Show more is gone (the last page, or the cursor's run removed): the keyboard goes to the last run of the list, not to the page.
  if (!again && key === "more" && apprunLastRow) {
    again = apprunLastRow;
    if (String(again.localName || again.tagName).toLowerCase() !== "button") again.setAttribute("tabindex", "-1");
  }
  if (again && typeof again.focus === "function") again.focus();
  apprunFocusReport(st);
}

// apprunFocusReport: Latest report's way in: once, when the run's report is settled (drawn, too large, unreadable) or the run has none, the page
// scrolls to the report and the keyboard goes there. Not while it is still being read, and never again after it has been done.
function apprunFocusReport(st) {
  if (!st.wantReport || st.view !== "detail" || !st.detail) return;
  if (st.detail.has_report === true && (!st.report || st.report.state === "loading")) return;
  st.wantReport = false;
  if (st.detail.has_report !== true) return;
  const sec = st.reportSec;
  if (!sec) return;
  if (typeof sec.scrollIntoView === "function") sec.scrollIntoView({ block: "start" });
  if (typeof sec.focus === "function") sec.focus({ preventScroll: true });
}

function apprunTools(...btns) {
  const bar = apprunMk("div", "apprun-tools banner-acts");
  bar.append(...btns);
  return bar;
}

function apprunAlert(text) {
  const p = apprunMk("p", "apprun-err pfv-ferr", text);
  p.setAttribute("role", "alert");
  return p;
}

function apprunHistoryNodes(st) {
  const h = st.hist;
  const out = [apprunTools(apprunBtn("Read again", "btn btn-sm", () => apprunAgain(), "again"))];
  if (st.histWarn) {
    const warn = apprunMk("p", "apprun-warn t-sm", st.histWarn);
    warn.setAttribute("role", "alert");
    out.push(warn);
  }
  if (h.err) out.push(apprunAlert(h.err));
  if (!h.loaded && h.loading) out.push(apprunMk("p", "apprun-wait t-sm muted", "Reading the runs…"));
  else if (h.loaded && !h.rows.length) out.push(apprunMk("p", "apprun-empty t-sm muted", "No runs yet"));
  const list = apprunMk("ul", "apprun-runs");
  for (const run of h.rows) {
    const r = appRunRow(run);
    const li = apprunMk("li", "apprun-runs-item");
    const row = r.open ? apprunBtn("", "apprun-run apprun-t-" + r.tone, () => apprunShowRun(r.id), "run:" + r.id) : apprunMk("div", "apprun-run apprun-t-" + r.tone);
    row.append(apprunMk("span", "apprun-run-when", r.when + " · " + r.trigger), apprunMk("span", "apprun-run-out", r.outcome));
    if (r.reason) row.append(apprunMk("span", "apprun-run-reason t-sm muted", r.reason));
    const meta = [r.duration, r.cost].filter(Boolean).join(" · ");
    if (meta) row.append(apprunMk("span", "apprun-run-meta t-sm muted", meta));
    li.append(row);
    list.append(li);
    apprunLastRow = row;
  }
  if (h.rows.length) out.push(list);
  if (h.next) {
    // aria-disabled, not disabled, while the page is read: it keeps the keyboard (apprunMore reads one page at a time anyway).
    const more = apprunBtn("Show more", "btn btn-sm apprun-more", () => apprunMore(), "more");
    if (h.loading) more.setAttribute("aria-disabled", "true");
    out.push(more);
  }
  return out;
}

function apprunDetailNodes(st) {
  const out = [apprunTools(apprunBtn("All runs", "btn btn-sm", () => apprunShowHistory(), "all"), apprunBtn("Read again", "btn btn-sm", () => apprunAgain(), "again"))];
  if (st.detailErr) { out.push(apprunAlert(st.detailErr)); return out; }
  if (!st.detail) { out.push(apprunMk("p", "apprun-wait t-sm muted", "Reading the run…")); return out; }
  const d = st.detail;
  const head = apprunMk("div", "apprun-head");
  for (const l of appRunHead(d, st.app).lines) head.append(apprunMk("p", "apprun-line t-sm", l));
  out.push(head);
  // The evidence first (what ran, what it reached and spent), then Approve (plan section 8 A2), then the report a step wrote.
  out.push(apprunMapSection(st, d));
  out.push(apprunMeasures(d));
  const act = appRunCanApprove(st.card, st.run) ? apprunApproveAction(st) : null;
  if (act) out.push(apprunApproveBox(st, act));
  // Under the box, not in it: what was refused may have changed the card, and there is no box to approve in any more.
  if (st.approveErr) out.push(apprunAlert(st.approveErr));
  out.push(...apprunOwn(st), ...apprunNotice(st));
  out.push(apprunReportSection(st, d));
  const fsec = apprunFindingsSection(st);
  if (fsec) out.push(fsec);
  out.push(...apprunUseChanges(st));
  return out;
}

// apprunReadOnly: the apps store can only be read (the project's list says it, not the card): nothing here can be approved or renewed.
const apprunReadOnly = (st) => typeof pfappReadOnly === "function" && pfappReadOnly(st.project);

// apprunApproveAction: the card's Approve, none when the card has a problem to fix first.
function apprunApproveAction(st) {
  return appsCardModel(st.card, { readOnly: apprunReadOnly(st) }).actions.find((a) => a.id === "approve") || null;
}

// apprunOwn: the app's own role, as its card says it (appsCardModel): a quiet line where it works, and where it does not the reason with the
// card's own buttons. The quiet line names the app and says "now": the page is about one past run, which may have used a sign-in.
function apprunOwn(st) {
  const v = appsCardModel(st.card, { readOnly: apprunReadOnly(st), vmOff: typeof pfappVMOff === "function" && pfappVMOff(st.project) });
  const out = v.lines.filter((l) => l.kind === "own").map(() => apprunMk("p", "apprun-own t-sm muted", st.app + " now runs without you."));
  for (const p of v.problems.filter((x) => x.kind === "own_role")) {
    const line = apprunMk("p", "apprun-notice t-sm", p.text || v.stateText);
    const pair = apprunMk("span", "pfapp-pair");
    for (const b of typeof pfappOwnButtons === "function" ? pfappOwnButtons(v.app, p) : []) {
      b.dataset.apprunKey = b.dataset.k;
      apprunKeyed.set(b.dataset.k, b);
      pair.append(pair.children.length ? " " : "", b);
    }
    if (pair.children.length) line.append(" ", pair);
    out.push(line);
  }
  return out;
}

// apprunOwnChanged: how a connection's apps sign in was changed (unattended.js): the open page reads its card again.
function apprunOwnChanged() {
  if (apprunSt) apprunCardRead(apprunSt);
}

// apprunNotice: the approval ends soon or has ended, with Renew: the card's own sentence (appsApprovalNotice), above the report. Why Renew
// waits (a run is going) is a line of its own under it.
function apprunNotice(st) {
  const n = appsApprovalNotice(st.card, { readOnly: apprunReadOnly(st) });
  if (!n) return [];
  const p = apprunMk("p", "apprun-notice t-sm", n.text);
  if (!n.button || typeof pfappRenewButton !== "function") return [p];
  const renew = pfappRenewButton(st.card, n.button, () => { if (st === apprunSt) apprunCardRead(st); });
  renew.dataset.apprunKey = "renew";
  apprunKeyed.set("renew", renew);
  p.append(" ", renew);
  return n.button.off && n.button.why ? [p, apprunMk("p", "t-sm muted", n.button.why)] : [p];
}

function apprunApproveBox(st, act) {
  const box = apprunMk("div", "apprun-approve");
  const lead = apprunMk("p", "t-sm", "This is the trial the app waits on. " + appsApproveSentence(st.card, Date.now()));
  box.append(lead);
  // The press approves exactly this list; the same See as on the card (pfv-apps.js draws the list).
  const see = typeof pfappSeeBox === "function" ? appsApproveSee(st.card) : null;
  if (see) {
    const b = apprunBtn(st.see ? "Hide" : "See", "btn btn-ghost btn-sm", () => { st.see = !st.see; apprunPaint(); }, "see");
    b.setAttribute("aria-label", b.textContent + " what this approval lets " + st.app + " do");
    b.setAttribute("aria-expanded", st.see ? "true" : "false");
    lead.append(" ", b);
    if (st.see) box.append(pfappSeeBox(see));
  }
  const acts = apprunMk("div", "banner-acts");
  const yes = apprunBtn(st.approving ? "Approving…" : "Approve this trial", "btn btn-sm btn-primary", () => apprunApprove(act));
  yes.disabled = st.approving;
  acts.append(yes);
  box.append(acts);
  return box;
}

function apprunSection(cls, title) {
  const sec = apprunMk("section", "apprun-sec " + cls);
  sec.append(apprunMk("h2", "apprun-h2", title));
  return sec;
}

function apprunMapSection(st, d) {
  const sec = apprunSection("apprun-steps", "Steps");
  const nodes = appRunNodes(d);
  if (!nodes.length) { sec.append(apprunMk("p", "t-sm muted", "This run has no steps.")); return sec; }
  const ol = apprunMk("ol", "apprun-map");
  ol.setAttribute("aria-label", "The steps of this run, in order");
  for (const n of nodes) {
    const li = apprunMk("li", "apprun-step");
    const b = apprunBtn("", "apprun-node apprun-t-" + n.tone, () => apprunSelect(n.id), "step:" + n.id);
    b.dataset.step = n.id;
    b.setAttribute("aria-pressed", st.node === n.id ? "true" : "false");
    b.append(apprunMk("span", "apprun-node-name mono", n.id), apprunMk("span", "apprun-node-kind t-sm muted", n.kindWord), apprunMk("span", "apprun-node-state t-sm", n.words));
    const meta = [n.cost, n.duration].filter(Boolean).join(" · ");
    if (meta) b.append(apprunMk("span", "apprun-node-meta t-sm muted", meta));
    li.append(b);
    ol.append(li);
  }
  sec.append(ol);
  const open = nodes.find((n) => n.id === st.node);
  if (open) sec.append(apprunPanel(st, open));
  return sec;
}

// apprunPanel: a tapped step: how it ended, each attempt and its reason, what the manifest says of it, its cost, and its output.
function apprunPanel(st, n) {
  const p = apprunMk("section", "apprun-panel");
  p.setAttribute("aria-label", "Step " + n.id);
  p.append(apprunMk("h3", "apprun-h3", n.id + " (" + (n.kindWord || "step").toLowerCase() + " step)"));
  const line = (text, cls) => p.append(apprunMk("p", cls || "apprun-line t-sm", text));
  line(n.words);
  for (const a of n.attempts) {
    if (n.attempts.length > 1) line("Attempt " + a.n + ": " + a.words + " (" + a.cost + ")");
    if (a.reason) line("Reason: " + a.reason);
  }
  if (n.when) line("Runs when " + n.when, "apprun-line t-sm muted");
  if (n.inputs.length) line("Takes the output of " + n.inputs.join(", "), "apprun-line t-sm muted");
  if (n.files.length) line("Writes " + n.files.join(", "), "apprun-line t-sm muted");
  if (n.paid > 0) line("Paid requests: " + n.paid, "apprun-line t-sm muted");
  if (n.notNarrowed) line("Its AWS credentials were not limited to the declared actions", "apprun-line apprun-warn t-sm");
  if (n.ran) line([n.cost && "Cost " + n.cost, n.duration && "took " + n.duration].filter(Boolean).join(", "), "apprun-line t-sm muted");
  if (n.canOpen) p.append(apprunOpenBox(st, n));
  p.append(apprunMk("h4", "apprun-h4", "Output"));
  if (!n.ran) { line("No output: this step did not run", "apprun-line t-sm muted"); return p; }
  const o = st.outputs.get(n.id);
  if (!o || o.state === "loading") line("Reading its output…", "apprun-wait t-sm muted");
  else if (o.state === "none") line("This step kept no output", "apprun-line t-sm muted");
  else if (o.state === "err") p.append(apprunAlert(o.msg));
  else p.append(apprunMk("pre", "apprun-out apprun-pre", o.text));
  return p;
}

// apprunOpenBox: Open session on a step's panel, with what it is and what it can reach, and its refusal when the last try had one.
function apprunOpenBox(st, n) {
  const box = apprunMk("div", "apprun-open");
  box.append(apprunMk("p", "apprun-line t-sm muted", "Opens what the agent saw in this step as a session you can read and carry on. The session has no access to AWS and reaches only the agent's own service."));
  const acts = apprunMk("div", "banner-acts");
  const go = apprunBtn("Open session", "btn btn-sm", () => apprunOpenSession(n.id), "open:" + n.id);
  go.disabled = st.opening !== ""; // one open at a time, on any run of this page
  acts.append(go);
  box.append(acts);
  if (st.opening === n.id && st.openingRun === st.run) box.append(apprunMk("p", "apprun-wait t-sm muted", "Starting the session…"));
  if (st.openErr && st.openErr.step === n.id) box.append(apprunAlert(st.openErr.msg));
  return box;
}

// apprunMeasures: what the run really did next to what the app declares (apprunmodel.js appRunMeasures).
function apprunMeasures(d) {
  const v = appRunMeasures(d);
  const sec = apprunSection("apprun-measures", v.title);
  const warn = (text) => sec.append(apprunMk("p", "apprun-note-warn apprun-warn t-sm", text));
  for (const n of v.notes) warn(n);
  const group = (title, lines, lead) => {
    sec.append(apprunMk("h3", "apprun-h3", title));
    if (lead) sec.append(apprunMk("p", "apprun-line t-sm muted", lead));
    const ul = apprunMk("ul", "apprun-list");
    for (const l of lines) ul.append(apprunMk("li", "t-sm", l));
    sec.append(ul);
  };
  group("Websites", v.hosts.rows, v.hosts.line);
  if (v.hosts.extra) warn("A website it reached is not one the app declares");
  group(v.mints.title, v.mints.rows, v.mints.note);
  if (v.github) group(v.github.title, v.github.rows, v.github.line);
  if (v.mints.cut) warn(v.mints.cut);
  group("Declared AWS actions", v.actions);
  for (const l of v.loose) warn(l);
  group("Money charged", v.money);
  sec.append(apprunMk("h3", "apprun-h3", "Agent budget"));
  sec.append(apprunMk("p", "apprun-line t-sm", v.agent));
  return sec;
}

function apprunReportSection(st, d) {
  const sec = apprunSection("apprun-report-sec", "Report");
  sec.setAttribute("tabindex", "-1"); // Latest report puts the keyboard here (apprunFocusReport)
  st.reportSec = sec;
  const r = st.report;
  if (d.has_report !== true) { sec.append(apprunMk("p", "t-sm muted", "This run kept no report")); return sec; }
  if (!r || r.state === "loading") sec.append(apprunMk("p", "apprun-wait t-sm muted", "Reading the report…"));
  else if (r.state === "err") sec.append(apprunAlert(r.msg));
  else if (r.state === "big") {
    const p = apprunMk("p", "apprun-big t-sm", APPRUN_TOO_LARGE + " ");
    const a = apprunMk("a", "btn btn-sm", "Download report.md");
    a.setAttribute("href", appRunReportPath(st.project, st.app, st.run));
    a.setAttribute("download", "report.md");
    p.append(a);
    sec.append(p);
  } else sec.append(r.node);
  return sec;
}

// apprunFindingsSection: the Findings under the report: a row for each finding (its title, its group, the current answer, a button for each
// answer), the set-aside ones in a closed "Set aside (N)". Titles and labels are text, never markup. null: nothing to draw.
function apprunFindingsSection(st) {
  const f = st.findings;
  if (!f || f.state === "loading" || f.state === "none") return null;
  const sec = apprunSection("apprun-findings-sec", "Findings");
  if (f.state === "err") { sec.append(apprunAlert(f.msg)); return sec; }
  if (f.error) { sec.append(apprunMk("p", "apprun-findings-bad apprun-note-warn apprun-warn t-sm", APPRUN_FINDINGS_BAD)); return sec; }
  if (f.open.length === 0 && f.setAside.length === 0) {
    // A failed run's list may be empty because the list is what failed: it is no "all clear".
    const failed = !!(st.detail && st.detail.run && st.detail.run.state === "failed");
    sec.append(apprunMk("p", "t-sm muted", failed ? "This run failed, so an empty list does not mean that there is nothing." : "This report has no findings."));
    return sec;
  }
  if (f.open.length === 0) sec.append(apprunMk("p", "t-sm muted", "Nothing is open: every finding is set aside."));
  for (const row of f.open) sec.append(apprunFindingRow(f, row));
  if (f.setAside.length > 0) {
    const det = apprunMk("details", "apprun-aside");
    det.open = !!f.asideOpen;
    det.addEventListener("toggle", () => { f.asideOpen = !!det.open; });
    det.append(apprunMk("summary", "apprun-aside-sum", "Set aside (" + f.setAside.length + ")"));
    for (const row of f.setAside) det.append(apprunFindingRow(f, row));
    sec.append(det);
  }
  return sec;
}

function apprunFindingRow(f, row) {
  const box = apprunMk("div", "apprun-finding");
  const head = apprunMk("div", "apprun-finding-head");
  head.append(apprunMk("p", "apprun-finding-title", row.title));
  if (row.needs) head.append(apprunMk("span", "chip chip-needs", "Needs you"));
  box.append(head);
  const meta = apprunMk("p", "apprun-finding-meta t-sm muted");
  if (row.group) meta.append(apprunMk("span", "apprun-finding-group", row.group));
  if (row.answer) meta.append(apprunMk("span", "apprun-finding-mark", "Marked: " + row.answer.label));
  if (meta.children.length > 0) box.append(meta);
  // Before the answers: the person judges the words, then answers.
  if (row.edit) box.append(apprunEditBlock(row.edit, "edit:" + row.id, apprunUseParts(row)));
  const btns = apprunMk("div", "apprun-finding-btns");
  const busy = f.busy.has(row.id) || apprunUseWriting(row.id);
  for (const o of apprunUseOptions(row)) {
    const key = "finding:" + row.id + ":" + o.id;
    const on = !!(row.answer && row.answer.id === o.id); // the current answer: pressed (an accent ring, app.css), apart from focus
    const b = apprunBtn(o.label, "btn btn-sm", () => apprunMark(row, o.id, key), key);
    b.disabled = busy;
    b.setAttribute("aria-pressed", on ? "true" : "false");
    btns.append(b);
  }
  if (btns.children.length > 0) box.append(btns);
  const err = f.errs.get(row.id);
  if (err) box.append(apprunAlert(err));
  return box;
}

// The Apps card's ways in (pfv-apps.js draws their buttons once these are registered).
if (typeof pfappRegisterHook === "function") {
  pfappRegisterHook("runDetail", (card, run) => apprunOpen(card, run));
  pfappRegisterHook("runs", (card) => apprunOpen(card, ""));
  pfappRegisterHook("report", (card, run) => apprunOpen(card, run, { focus: "report" }));
}
