"use strict";

// The project page's Apps block (apps phase 1, task F2): one card per app of the project, drawn from the server's cards
// (GET /api/projects/{p}/apps) through appsmodel.js. Read-only in the page's block draw (ruling R18): profileview.js lists the block when
// pfappInput says there is something to show, profilepage.js's pfvDrawBlock draws its body with pfappDrawRead, and the cards are painted into
// that body's host (#pfv-apps-host) here, so an answer or a click repaints the cards without drawing the page again. The phone's project
// editor has its own host (#pf-apps-list in #pf-apps-block), painted the same way, sign-in included.
//
// Every change is a POST from this page's signed-in session (credentials same-origin, JSON): Run trial (after a confirm that carries the
// founder's SSO line), Run now, Approve (after the trial's measurements are shown; it posts the run and hash the server gave) and Raise
// (after a confirm; the amount is the server's). The fixes reuse what the page has: Add to Websites is the Access block with the host in a
// new row (pfvAllowHost; Save writes the project with its rev), Accounts and Credentials are Settings tabs, Sign in is credentials.js's SSO
// flow. "Allow for apps" changes the project itself (POST …/allow-github), so the project on screen is read again after it (pfappProjectMoved). Opening F3's confirm (reconfirm, another connection), F3's Turn on and F4's run detail go through hooks those tasks register
// (pfappRegisterHook); until one is registered its button is not drawn, the card says the screen is not built yet and the console
// names the hook once (pfappNoHook). F4's run history (hook runs) and Latest report (hook report) are ways in, not fixes: without them the card simply has no button.
//
// Classic script: every top-level name starts with pfapp/PFAPP_ (pfa/PFA_ is pfv-advanced.js's). profilepage.js's helpers (pfvMk, pfvOnPage, pfvState, pfvRefresh,
// pfvAllowHost, pfvOpenAdd, pfvOpenAccessFor, pfvLeaveGuard, pfvLeaving, pfvShow), credentials.js's (setDisabledReason, ssoSourceStart,
// ssoSourceWatch, ssoFlowNodes, awsErrText), app.js's (api, editProfile, pfPhoneAllowHost, selectedProfile) and shell.js's (askConfirm,
// askPrompt, openSettings) are read at call time, by bare name.

// A running app, or one just asked to run, is read again this often; "just asked" lasts PFAPP_WATCH_MS (the run may not show at once).
const PFAPP_POLL_MS = 4000;
const PFAPP_WATCH_MS = 30000;
const PFAPP_HOOK_NAMES = ["confirm", "enable", "renew", "runDetail", "runs", "report", "delete"];

// pfappState: the project whose apps are held, and the last list answer for it ({apps, vm_off_by_hand, vm_off_text} or {error}); null until read.
const pfappState = { name: "", list: null };
// The catalog (GET /api/apps): null until read once in this page load.
let pfappCatalog = null;
let pfappCatalogAsk = null;
let pfappSeq = 0;
// pfappGen moves on when another project is held: a sign-in watch or a detail read of the last one never writes into this one.
let pfappGen = 0;
let pfappPollPlanned = false;
// pfappPollTimer: the planned read's timer, cleared when another project is held (pfappReset) so that one's poll can be planned.
let pfappPollTimer = null;
let pfappWatchUntil = 0;
// What the person is doing on the cards: busy (app -> the POST in flight), errs (app -> the last refusal's words), approve (the open
// Approve panel: {app, run, act, lines, see}, act the Approve action it was opened with, lines null while the trial is read, see whether its list is open), sso (profile -> the
// sign-in flow's state for ssoFlowNodes), ssoRun (profile -> {off}, its watch; off ends it), warns (app -> what a change that worked could not
// do), see (the apps whose list is open), waits (app -> the run or trial that waits for a sign-in, appsWaitNew), unatt (the connections whose
// running without a sign-in was read).
// kept: the button that had the keyboard and is off while its POST is out (its data-k): it has it again when it is back.
const pfappUI = { kept: "", busy: {}, errs: {}, warns: {}, approve: null, see: new Set(), waits: new Map(), sso: new Map(), ssoRun: new Map(), ssoStarting: new Set(), ssoTimers: new Set(), unatt: new Set() };
// What a pressed button says while its POST is out: an AWS sign-in can be renewed first, which takes a while.
const PFAPP_BUSY = { run: "Starting…", trial: "Starting…", disable: "Stopping…", approve: "Approving…", "accept-not-narrowed": "Allowing…", "allow-github": "Allowing…" };
// The fixes that are a POST of their own: what the button says while it is out is PFAPP_BUSY's.
const PFAPP_FIX_OP = { widen: "accept-not-narrowed", allow_github: "allow-github" };
// The hooks later tasks fill: confirm(card, problem) opens F3's reconfirm / choose-a-connection dialog, enable(project, app) F3's Turn on,
// renew(card, done) the renew dialog, runDetail(card, run) F4's run detail, runs(card) F4's run history (apprun.js), delete(card) F5's export-and-delete dialog (pfv-appsdelete.js).
const pfappHooks = {};
// The hooks already said to be missing on the console (once each, pfappNoHook).
const pfappHookWarned = new Set();
const PFAPP_NOHOOK_TEXT = "This needs a screen that is not built yet";

function pfappRegisterHook(name, fn) {
  if (!PFAPP_HOOK_NAMES.includes(name)) throw new Error("unknown apps hook: " + name);
  if (pfappHooks[name]) throw new Error("apps hook registered twice: " + name);
  pfappHooks[name] = fn;
}

// pfappNoHook: a fix or a step needs a hook no task has registered yet: a short line on the card, and one console line per hook.
function pfappNoHook(name) {
  if (!pfappHookWarned.has(name)) {
    pfappHookWarned.add(name);
    if (typeof console !== "undefined" && typeof console.warn === "function") console.warn('apps: no "' + name + '" hook is registered, so this fix has no button');
  }
  return pfvMk("p", "pfapp-nohook t-sm muted", PFAPP_NOHOOK_TEXT);
}

const pfappPath = (project, app) => "/api/projects/" + encodeURIComponent(project) + "/apps" + (app ? "/" + encodeURIComponent(app) : "");
const pfappDesk = () => typeof pfvOnPage === "function" && pfvOnPage();

// pfappReset: another project is held. Its panels, refusals and sign-in watches go.
function pfappReset(name) {
  pfappState.name = name;
  pfappState.list = null;
  pfappGen++;
  pfappUI.kept = "";
  pfappUI.busy = {};
  pfappUI.errs = {};
  pfappUI.warns = {};
  pfappUI.approve = null;
  pfappUI.see.clear();
  pfappUI.unatt.clear();
  pfappUI.waits.clear();
  pfappUI.sso.clear();
  pfappUI.ssoRun.clear();
  pfappUI.ssoStarting.clear();
  if (typeof clearInterval === "function") for (const id of pfappUI.ssoTimers) clearInterval(id);
  pfappUI.ssoTimers.clear();
  pfappWatchUntil = 0;
  if (pfappPollTimer !== null) clearTimeout(pfappPollTimer);
  pfappPollTimer = null;
  pfappPollPlanned = false;
}

function pfappModel() {
  return appsBlockModel(pfappState.list, pfappCatalog);
}

// pfappInput: what pfvReadView reads (profilepage.js pfvInputs): whether the shown project's page has an Apps block. JSON-able (pfvKey).
function pfappInput() {
  if (typeof pfvState === "undefined" || pfappState.name === "" || pfappState.name !== pfvState.name) return { show: false };
  return { show: pfappModel().show };
}

// pfappLoadCatalog: read GET /api/apps once; force reads it again (the Library: which projects an app fits moves with them). A failed
// read keeps what was read.
function pfappLoadCatalog(force) {
  if (pfappCatalog !== null && force !== true) return Promise.resolve();
  if (!pfappCatalogAsk) {
    pfappCatalogAsk = api("/api/apps", { credentials: "same-origin" }).then((v) => {
      pfappCatalog = v && Array.isArray(v.apps) ? v.apps.filter((a) => a && typeof a === "object") : [];
    }, () => {}).then(() => { pfappCatalogAsk = null; });
  }
  return pfappCatalogAsk;
}

// pfappReload: read the project's cards (and the catalog once), then repaint. A failure keeps the cards it had and says why.
async function pfappReload(name) {
  if (typeof name !== "string" || name === "" || typeof api !== "function") return;
  if (name !== pfappState.name) pfappReset(name);
  const seq = ++pfappSeq;
  let list;
  try {
    list = await api(pfappPath(name), { credentials: "same-origin" });
  } catch (e) {
    const msg = e && e.message ? String(e.message) : "";
    list = Object.assign({}, pfappState.list && !pfappState.list.error ? pfappState.list : {}, { error: e && e.status ? msg : "Could not read this project's apps: " + msg });
  }
  await pfappLoadCatalog();
  if (seq !== pfappSeq || pfappState.name !== name) return;
  pfappState.list = list && typeof list === "object" ? list : { apps: [] };
  pfappAskUnattended();
  // The block may have come or gone (pfvRefresh draws the page again only then); the cards are painted in place.
  if (pfappDesk() && typeof pfvRefresh === "function") pfvRefresh();
  pfappRepaint();
  pfappPlan(name);
}

// pfappAgain: a change on an app of the project was made outside its card (a dialog, whose answer can come late): the cards are read again
// when they are the ones on screen. Another project on screen is left as it is; this one's cards are read when it is shown again.
function pfappAgain(project) {
  return pfappShowing(project) ? pfappReload(project) : Promise.resolve();
}

// pfappProject: the project's row of the list, null when it is not known.
const pfappProject = (name) => (typeof profiles !== "undefined" && Array.isArray(profiles) ? profiles : []).find((p) => p && p.name === name) || null;

// pfappProjectMoved: a press of an app changed the project itself: what the page or the phone's editor holds of it is read again, or its next Save
// would be refused, and so are the cards. An editor that holds changes is left as it is, also one opened while the read is out: its Save says
// that the project changed.
async function pfappProjectMoved(name) {
  if (pfappDesk() && pfvState.name === name && !pfvState.openBlock) await pfvReload(true);
  else {
    if (typeof refreshProfilesQuiet === "function") await refreshProfilesQuiet();
    const clean = () => !pfappDesk() && pfappShowing(name) && typeof pfFormIsDirty === "function" && !pfFormIsDirty();
    if (clean()) {
      const doc = await api("/api/profiles/" + encodeURIComponent(name)).catch(() => null);
      if (doc && clean()) fillForm(doc);
    }
  }
  await pfappAgain(name);
}

// pfappSaved: the project was saved in one of its editors; was and now are its github before and after. The lines for the apps that wait for a
// confirm because a repository was added (appsgithub.js), by the cards that are held, which are read again: the save may have changed them.
function pfappSaved(name, was, now) {
  const cards = pfappState.name === name && pfappState.list && Array.isArray(pfappState.list.apps) ? pfappState.list.apps : [];
  if (cards.length) pfappAgain(name);
  return appsGhWaits(cards, was, now);
}

// pfappLate: a dialog's change was refused after the dialog was gone: its words go on the app's card, as every refusal of a card does.
function pfappLate(project, app, msg) {
  if (pfappState.name !== project) return;
  pfappUI.errs[app] = msg;
  pfappRepaint();
}

// pfappReadOnly: the project's apps can be looked at but not changed (the list's read_only), for the run page, whose card does not say it.
function pfappReadOnly(project) {
  return pfappState.name === project && !!pfappState.list && pfappState.list.read_only === true;
}

// pfappVMOff: the box VM is off by hand (the list's vm_off_by_hand), for the run page too.
function pfappVMOff(project) {
  return pfappState.name === project && !!pfappState.list && pfappState.list.vm_off_by_hand === true;
}

// pfappAskUnattended: a card that tells of a run missed for a sign-in can offer to run without one: how its connection stands is read once
// while this project is held (unattended.js keeps the answer).
function pfappAskUnattended() {
  if (typeof unattRead !== "function") return;
  for (const c of pfappState.list && Array.isArray(pfappState.list.apps) ? pfappState.list.apps : []) {
    const conn = c && c.missed && typeof c.missed.connection === "string" ? c.missed.connection : "";
    if (conn === "" || pfappUI.unatt.has(conn)) continue;
    pfappUI.unatt.add(conn);
    unattRead(conn).then(pfappRepaint);
  }
}

// pfappOffers: what the card's missed line offers, for the connections that are known by now.
function pfappOffers(c) {
  const conn = c && c.missed && typeof c.missed === "object" ? c.missed.connection : "";
  const v = typeof unattViews !== "undefined" ? unattViews.get(conn) : null;
  return v ? { [conn]: unattOffer(v) } : null;
}

// pfappOnScreen: the project's apps are on screen: its desktop page, or the editor of it (the phone's, and the desktop's legacy one), in a tab
// that is shown. selectedProfile is never reset when the editor goes, so the editor counts only while the Settings dialog is open and
// drilled into a project (app.js editProfile adds "editing", the Back button removes it): a closed editor is not polled.
function pfappOnScreen(name) {
  if (typeof document !== "undefined" && document.hidden) return false;
  return pfappShowing(name);
}

// pfappShowing: pfappOnScreen, whether or not the tab is the one shown: a sign-in opens in a tab of its own, so this one is hidden just when it ends.
function pfappShowing(name) {
  if (pfappDesk()) return typeof pfvState !== "undefined" && pfvState.name === name;
  if (typeof selectedProfile !== "string" || selectedProfile !== name) return false;
  const dlg = typeof document !== "undefined" ? document.getElementById("settings-modal") : null;
  return !!dlg && dlg.open === true && dlg.classList.contains("editing");
}

// pfappPlan: read again in a while when an app is running, or was just asked to run. One read planned at a time.
function pfappPlan(name) {
  if (pfappPollPlanned) return;
  const list = pfappState.list && Array.isArray(pfappState.list.apps) ? pfappState.list.apps : [];
  if (!list.some((c) => c && c.state === "running") && Date.now() >= pfappWatchUntil) return;
  pfappPollPlanned = true;
  pfappPollTimer = setTimeout(() => {
    pfappPollPlanned = false;
    pfappPollTimer = null;
    if (pfappState.name !== name || !pfappOnScreen(name)) return;
    pfappReload(name);
  }, PFAPP_POLL_MS);
}

// A hidden tab is not polled (pfappOnScreen); shown again, the held project's cards are read at once, which plans the poll again.
if (typeof document !== "undefined" && typeof document.addEventListener === "function") {
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden && pfappState.name !== "" && pfappOnScreen(pfappState.name)) pfappReload(pfappState.name);
  });
}

// pfappPut: a card a POST answered with takes the place of the held one.
function pfappPut(card) {
  const l = pfappState.list;
  if (!l || !Array.isArray(l.apps) || card.project !== pfappState.name) return;
  const at = l.apps.findIndex((c) => c && c.app === card.app);
  if (at >= 0) l.apps[at] = card;
}

// --- drawing -----------------------------------------------------------------------------------------------------------------------------

// pfappDrawRead: the block's body on the desktop page (profilepage.js pfvDrawBlock), with the host the cards are painted into.
function pfappDrawRead() {
  const body = pfvMk("div", "pfv-body");
  const host = pfvMk("div", "pfapp-list");
  host.id = "pfv-apps-host";
  pfappPaint(host, false);
  body.append(host);
  return body;
}

// pfappRepaint: paint the cards into whichever hosts are there: the desktop page's, or the phone editor's (shown only with something in it).
function pfappRepaint() {
  if (typeof document === "undefined") return;
  const desk = document.getElementById("pfv-apps-host");
  if (desk) pfappPaint(desk, false);
  if (pfappDesk()) return;
  const host = document.getElementById("pf-apps-list");
  const blk = document.getElementById("pf-apps-block");
  if (!host) return;
  pfappPaint(host, true);
  if (blk) blk.hidden = !pfappModel().show;
}

// pfappPaint: every button and link of a card has a data-k of its own, and the one that had the keyboard has it again after the draw.
function pfappPaint(host, phone) {
  const at = document.activeElement;
  const key = at && host.contains(at) ? at.dataset.k || "" : !at || at === document.body ? pfappUI.kept : "";
  pfappUI.kept = "";
  if (!phone && (typeof pfvState === "undefined" || pfappState.name !== pfvState.name)) { host.replaceChildren(); return; }
  const m = pfappModel();
  const kids = [];
  if (m.unavailable) kids.push(pfvMk("p", "pfapp-unavail pfapp-warn t-sm", m.unavailable));
  // A store a newer CuliBox made: said once, and no card draws a button the server would refuse.
  if (m.readOnly && m.cards.length) kids.push(pfvMk("p", "pfapp-readonly pfapp-warn t-sm", APPS_READ_ONLY_TEXT));
  for (const c of m.cards) kids.push(pfappCard(c, m, phone));
  for (const a of m.notOn) kids.push(pfappNotOn(a));
  host.replaceChildren(...kids);
  const again = key ? pfappFind(host, key) : null;
  if (again && again.disabled) pfappUI.kept = key;
  else if (again) again.focus({ preventScroll: true });
}

function pfappFind(root, key) {
  for (const c of Array.from(root.children || [])) {
    if (c.dataset && c.dataset.k === key) return c;
    const deeper = pfappFind(c, key);
    if (deeper) return deeper;
  }
  return null;
}

// pfappKeys: the keys of a card's controls start with the app: two cards have the same buttons.
function pfappKeys(el, app) {
  for (const c of Array.from(el.children || [])) {
    if (c.dataset && c.dataset.k) c.dataset.k = app + ":" + c.dataset.k;
    pfappKeys(c, app);
  }
  return el;
}

function pfappBtn(label, cls, go, key) {
  const b = pfvMk("button", cls, label);
  b.type = "button";
  b.dataset.k = key;
  b.onclick = () => { if (b.getAttribute("aria-disabled") !== "true") go(); };
  return b;
}

// pfappErrLine: why the last press on an app was refused.
function pfappErrLine(text) {
  const p = pfvMk("p", "pfv-ferr", text);
  p.setAttribute("role", "alert");
  return p;
}

// pfappNotOn: a catalog app the project does not have: its name and words, and F3's Turn on when that task has registered it.
function pfappNotOn(a) {
  const el = pfvMk("div", "pfapp-app pfapp-noton card-row");
  el.dataset.app = a.app;
  const head = pfvMk("div", "pfapp-head");
  head.append(pfvMk("span", "pfapp-noton-name pfv-nm", a.app), pfvMk("span", "chip", "Not on"));
  el.append(head);
  if (a.summary) el.append(pfvMk("p", "pfapp-sum t-sm muted", a.summary));
  if (pfappHooks.enable) {
    const acts = pfvMk("div", "pfapp-acts banner-acts");
    acts.append(pfappBtn("Turn on", "btn btn-sm", () => { delete pfappUI.errs[a.app]; pfappHooks.enable(pfappState.name, a.app); }, "turnon"));
    el.append(acts);
  } else el.append(pfappNoHook("enable"));
  if (pfappUI.errs[a.app]) el.append(pfappErrLine(pfappUI.errs[a.app]));
  return pfappKeys(el, a.app);
}

// pfappCard: one app's card: name, state chip and version; its words; the lines; the sign-in line; a line per problem with its one fix;
// the one run button of its state; the Approve panel when open; the last refusal.
function pfappCard(c, m, phone) {
  const v = appsCardModel(c, { vmOff: m.vmOff, vmOffText: m.vmOffText, phone, now: Date.now(), readOnly: m.readOnly, unattended: pfappOffers(c), profile: pfappProject(c.project) });
  const busy = !!pfappUI.busy[v.app];
  const el = pfvMk("div", "pfapp-app card-row");
  el.dataset.app = v.app;
  const head = pfvMk("div", "pfapp-head");
  head.append(pfvMk("span", "pfapp-name pfv-nm", v.app), pfvMk("span", "chip" + (v.tone ? " chip-" + v.tone : ""), v.chip));
  if (v.version) head.append(pfvMk("span", "pfapp-ver mono t-sm muted", v.version));
  el.append(head);
  if (v.summary) el.append(pfvMk("p", "pfapp-sum t-sm muted", v.summary));
  if (v.stateText) el.append(pfvMk("p", "pfapp-state t-sm", v.stateText));
  // An app that signs in as its own role waits for nobody's sign-in.
  const waiting = v.own ? null : pfappUI.waits.get(v.app) || null;
  const flow = waiting ? pfappUI.sso.get(waiting.profile) || null : null;
  const wait = appsWaitView(waiting, flow);
  // While a run waits for its sign-in its button is not offered again, except where the page cannot follow the sign-in: there it is the way on.
  const held = wait && !(flow && flow.state === "cmd");
  for (const l of v.lines) el.append(...pfappLineNodes(c, v, l, busy, held));
  // F4: the runs of an app that has run at least once (its trial counts).
  const hasRuns = !!(pfappHooks.runs && ((c.last_run && typeof c.last_run === "object") || (c.last_trial && typeof c.last_trial === "object")));
  // Spec 10.7: "Latest report" opens the run page of the newest run that kept one, at its report. Not drawn here: the page is the one
  // renderer of a report (apprun.js). A read, so it is offered on a card with a problem too.
  const hasReport = !!(pfappHooks.report && v.reportRun);
  if (hasRuns || hasReport) {
    const runs = pfvMk("p", "pfapp-runs t-sm");
    if (hasRuns) {
      const b = pfappBtn("Run history", "btn btn-ghost btn-sm", () => pfappHooks.runs(c), "runs");
      b.setAttribute("aria-label", "Run history of " + v.app);
      runs.append(b);
    }
    if (hasReport) {
      const r = pfappBtn("Latest report", "btn btn-ghost btn-sm", () => pfappHooks.report(c, v.reportRun), "report");
      r.setAttribute("aria-label", "Latest report of " + v.app);
      runs.append(r);
    }
    el.append(runs);
  }
  if (v.time) {
    const line = pfvMk("p", "pfapp-time t-sm muted", v.time.text);
    const b = pfappBtn("Change time", "btn btn-ghost btn-sm", () => pfappRetime(c, v.time.hhmm), "time");
    b.setAttribute("aria-label", "Change the run time of " + v.app);
    b.disabled = busy;
    line.append(" ", b);
    el.append(line);
  }
  if (wait) el.append(pfappWaitBox(c, wait));
  else if (v.signIn) el.append(...pfappSignInNodes(c, v.signIn));
  for (const p of v.problems) {
    if (p.kind === "own_role") {
      const line = pfvMk("p", "pfapp-problem pfapp-warn t-sm", p.text);
      const pair = pfvMk("span", "pfapp-pair");
      for (const b of pfappOwnButtons(v.app, p)) pair.append(pair.children.length ? " " : "", b);
      if (pair.children.length) line.append(p.text ? " " : "", pair);
      if (p.text || p.fix) el.append(line);
      continue;
    }
    const fix = pfappFixButton(c, p, phone, busy);
    if (p.text || fix) {
      const line = pfvMk("p", "pfapp-problem pfapp-warn t-sm", p.text);
      if (fix) line.append(p.text ? " " : "", fix);
      el.append(line);
    }
    if (p.fix && p.fix.id === "confirm" && !pfappHooks.confirm) el.append(pfappNoHook("confirm"));
    if (p.note) el.append(pfvMk("p", "pfapp-note t-sm muted", p.note));
  }
  const open = pfappUI.approve && pfappUI.approve.app === v.app && v.actions.some((a) => a.id === "approve" && a.run === pfappUI.approve.run) ? pfappUI.approve : null;
  // An action that a line above carries (Run now, beside the run that was missed) is drawn once, there.
  const shown = v.actions.filter((a) => !(open && a.id === "approve") && !(held && (a.id === "run" || a.id === "trial")) && !v.lines.some((l) => l.button === a));
  // Turn off / Turn on (final review B I1): on an off card, Turn on is its one button (F3's dialog; the hook's own refusal-free path).
  const power = v.power && (v.power.id === "off" || pfappHooks.enable) ? v.power : null;
  if (shown.length || power) {
    const acts = pfvMk("div", "pfapp-acts banner-acts");
    for (const a of shown) acts.append(pfappActButton(c, a, busy));
    if (power) {
      const out = power.id === "off" && pfappUI.busy[v.app] === "disable";
      const label = out ? PFAPP_BUSY.disable : power.label;
      const b = pfappBtn(label, power.id === "on" ? "btn btn-sm" : "btn btn-ghost btn-sm", () => pfappPower(c, power), power.id === "on" ? "turnon" : "stop");
      b.setAttribute("aria-label", label + " " + v.app);
      if (out) b.setAttribute("aria-busy", "true");
      b.disabled = busy;
      acts.append(b);
    }
    el.append(acts);
  }
  if (v.power && v.power.id === "on" && !pfappHooks.enable) el.append(pfappNoHook("enable"));
  if (open) el.append(pfappApprovePanel(c, open, busy));
  if (pfappUI.warns[v.app]) {
    const p = pfvMk("p", "pfapp-warned pfapp-warn t-sm", pfappUI.warns[v.app]);
    p.setAttribute("role", "alert");
    el.append(p);
  }
  if (pfappUI.errs[v.app]) el.append(pfappErrLine(pfappUI.errs[v.app]));
  // F5: Delete is the card's last, quiet line: apart from the run buttons, never in their row. The dialog it opens has the export first.
  if (pfappHooks.delete) {
    const del = pfvMk("p", "pfapp-del t-sm");
    const b = pfappBtn("Delete…", "btn btn-ghost btn-sm", () => pfappHooks.delete(c), "delete");
    b.setAttribute("aria-label", "Delete " + v.app);
    // A delete the server would refuse (a run going, the store read-only) is drawn off, and the reason is on the card itself: a title is
    // not seen on a phone. (setDisabledReason first: it clears .disabled, which the busy guard sets after it.)
    if (v.del.off) setDisabledReason(b, true, v.del.why, true);
    b.disabled = busy;
    del.append(b);
    el.append(del);
    // (A read-only store has its one line at the top of the block already.)
    if (v.del.off && !m.readOnly) el.append(pfvMk("p", "pfapp-delwhy t-sm muted", v.del.why));
  }
  return pfappKeys(el, v.app);
}

// pfappActButton: one of the card's actions (Run trial, Run now, Approve) as its button. While its own POST is out the button says so.
function pfappActButton(c, a, busy) {
  const out = pfappUI.busy[c.app] === a.id;
  const b = pfappBtn(out ? PFAPP_BUSY[a.id] || a.label : a.label, "btn btn-sm" + (a.id === "run" ? "" : " btn-primary"), () => pfappAct(c, a), a.id);
  if (a.off) setDisabledReason(b, true, a.why, true);
  if (out) b.setAttribute("aria-busy", "true");
  b.disabled = busy;
  return b;
}

// pfappLineNodes: one line of the card, with the one button it carries at its end: See (opens the list under it), Renew, or Run now.
function pfappLineNodes(c, v, l, busy, held) {
  const calm = ["next", "last", "findings", "budget", "own"].includes(l.kind);
  const line = pfvMk("p", "pfapp-line pfapp-k-" + l.kind + " t-sm" + (calm ? " muted" : l.kind === "approval" ? "" : " pfapp-warn"), l.text);
  const out = [line];
  // Beside a run that was missed: a way to need no sign-in at all.
  if (l.offer && l.offer.text) out.push(pfvMk("p", "pfapp-note t-sm muted", l.offer.text));
  const a = l.button;
  if (a && a.id === "run" && !held) line.append(" ", pfappActButton(c, a, busy));
  if (l.offer && l.offer.button && typeof unattOpen === "function") {
    const b = pfappBtn(l.offer.button.label, "btn btn-ghost btn-sm", () => unattOpen(l.offer.button.connection), "unattended");
    b.setAttribute("aria-label", "Let " + v.app + " run without me");
    line.append(" ", b);
  }
  if (!a) return out;
  if (a.id === "see") {
    const open = pfappUI.see.has(v.app);
    const b = pfappBtn("", "btn btn-ghost btn-sm", () => { if (open) pfappUI.see.delete(v.app); else pfappUI.see.add(v.app); pfappRepaint(); }, "see");
    line.append(" ", pfappSeeButton(b, open, "what " + v.app + " may read"));
    if (open && v.see) out.push(pfappSeeBox(v.see));
  } else if (a.id === "renew") {
    if (!pfappHooks.renew) return out.concat(pfappNoHook("renew"));
    const b = pfappRenewButton(c, a);
    if (!a.off) b.disabled = busy;
    line.append(" ", b);
    if (a.off && a.why) out.push(pfvMk("p", "pfapp-note t-sm muted", a.why));
  }
  return out;
}

// pfappSeeButton: a button that opens a list under its line and closes it: See, or Hide while it is open. what: what it shows, for a screen reader.
function pfappSeeButton(b, open, what) {
  b.textContent = open ? "Hide" : "See";
  b.setAttribute("aria-label", b.textContent + " " + what);
  b.setAttribute("aria-expanded", open ? "true" : "false");
  return b;
}

// pfappRenewButton: Renew, for the card and for the run page (apprun.js): it opens the renew dialog on this card. done runs once the server
// has answered, also when it refused: the card may be another one by then.
function pfappRenewButton(c, a, done) {
  const b = pfappBtn(a.label, "btn btn-sm", () => pfappHooks.renew(c, done), "renew");
  b.setAttribute("aria-label", "Renew the approval of " + c.app);
  if (a.off) setDisabledReason(b, true, a.why, true);
  return b;
}

// pfappSeeBox: what an approval allows (appsSeeList), for the card and for the renew dialog.
function pfappSeeBox(see) {
  const box = pfvMk("div", "appsee");
  for (const g of see.groups) {
    const el = pfvMk("div", "appsee-group");
    const ul = pfvMk("ul", "appsee-list t-sm" + (g.kind === "paid" || g.kind === "github" || g.kind === "past" ? "" : " mono"));
    for (const item of g.items) ul.append(pfvMk("li", null, item));
    el.append(pfvMk("p", "appsee-head t-sm", g.head));
    if (g.signs) {
      const p = pfvMk("p", "appsee-signs t-sm", g.signs.text);
      if (g.signs.full) p.append(pfvMk("span", "appsigns-full mono muted", g.signs.full));
      el.append(p);
    }
    el.append(ul);
    if (g.repos) {
      const names = pfvMk("ul", "appsee-list t-sm mono");
      for (const n of g.repos.items) names.append(pfvMk("li", null, n));
      el.append(pfvMk("p", "appsee-head t-sm", g.repos.head), names);
    }
    if (g.note) el.append(pfvMk("p", "appsee-note t-sm " + (g.limited === false ? "pfapp-warn" : "muted"), g.note));
    box.append(el);
  }
  if (see.approved) box.append(pfvMk("p", "appsee-when t-sm muted", see.approved));
  return box;
}

// pfappWaitBox: a run or a trial that waits for a sign-in (appsWaitView): the sign-in's link and code in the card, and Cancel.
function pfappWaitBox(c, w) {
  const box = pfvMk("div", "pfapp-wait-in");
  box.append(pfvMk("p", "pfapp-warn t-sm", w.text), ...pfappFlowNodes(w.profile), pfvMk("p", "t-sm muted", w.note));
  const acts = pfvMk("div", "pfapp-acts banner-acts");
  if (w.signIn) {
    const b = pfappBtn("Sign in", "btn btn-sm btn-primary", () => pfappSignIn(w.profile), "signin");
    b.disabled = pfappUI.ssoStarting.has(w.profile);
    acts.append(b);
  }
  acts.append(pfappBtn(w.cancelLabel, "btn btn-ghost btn-sm", () => pfappWaitCancel(c.app), "waitcancel"));
  box.append(acts);
  return box;
}

// pfappFlowNodes: the sign-in under way for a source profile (credentials.js's ssoFlowNodes): its link, its code, or what to run on the host.
function pfappFlowNodes(profile) {
  const f = pfappUI.sso.get(profile);
  if (!f || typeof ssoFlowNodes !== "function") return [];
  const flow = pfvMk("div", "pfapp-ssoflow");
  flow.append(...ssoFlowNodes(f, profile, () => pfappSignIn(profile)));
  if (f.state === "gone" && f.msg) flow.append(pfvMk("p", "hint", f.msg));
  Array.from(flow.children).forEach((n, i) => { n.dataset.k = "flow" + i; }); // credentials.js draws them: the link, Copy address, Try again
  return flow.children.length ? [flow] : [];
}

function pfappSignInNodes(c, s) {
  const line = pfvMk("p", "pfapp-signin pfapp-warn t-sm", s.text);
  const out = [line];
  if (s.here) {
    const b = pfappBtn("Sign in", "btn btn-sm", () => pfappSignIn(s.profile), "signin");
    b.setAttribute("aria-label", "Sign in to " + s.profile);
    b.disabled = pfappUI.ssoStarting.has(s.profile) || pfappSSOWaiting(s.profile);
    line.append(" ", b);
  }
  if (s.until) out.push(pfvMk("p", "pfapp-until t-sm muted", s.until));
  out.push(...pfappFlowNodes(s.profile));
  return out;
}

// pfappFixButton: the problem's one fix as a button, or null when there is none here (words only, a hook not registered, the phone).
function pfappFixButton(c, p, phone, busy) {
  const f = p.fix;
  if (!f) return null;
  let go = null;
  switch (f.id) {
    case "add_host":
      if (phone) { if (typeof pfPhoneAllowHost === "function") go = () => pfappAddHost(c, f.host, pfPhoneAllowHost); }
      else if (typeof pfvAllowHost === "function") go = () => pfappAddHost(c, f.host, pfvAllowHost);
      break;
    case "open_accounts":
      go = () => pfappLeaveTo("accounts", phone);
      break;
    case "check_aws_config":
      go = () => pfappLeaveTo("creds", phone);
      break;
    case "add_connection":
      if (!phone) go = () => pfappAddConnection(c);
      break;
    case "choose_folder":
      if (!phone) go = () => pfappChooseFolder(c);
      break;
    case "confirm":
      if (pfappHooks.confirm) go = () => pfappHooks.confirm(c, p);
      break;
    case "raise":
      go = () => pfappRaise(c, f);
      break;
    case "widen":
      go = () => pfappWiden(c, f);
      break;
    case "allow_github":
      go = () => pfappAllowGitHub(c, f);
      break;
  }
  if (!go) return null;
  const op = PFAPP_FIX_OP[f.id];
  const out = !!op && pfappUI.busy[c.app] === op;
  const b = pfappBtn(out ? PFAPP_BUSY[op] : f.label, "btn btn-sm", go, "fix:" + p.kind);
  if (out) b.setAttribute("aria-busy", "true");
  b.disabled = busy;
  return b;
}

// pfappOwnButtons: what helps where an app's own role does not work, for the card and for the run page (apprun.js): Fix opens the connection's
// dialog (unattended.js), Turn off asks its one question. Both are about the connection, so about every app on it.
function pfappOwnButtons(app, p) {
  if (!p.fix || typeof unattOpen !== "function") return [];
  const conn = p.fix.connection;
  const of = (label, cls, go, key) => {
    const b = pfappBtn(label, cls, go, key + ":" + conn);
    b.setAttribute("aria-label", label + ' running without a sign-in on "' + conn + '"');
    return b;
  };
  return [of(p.fix.label, "btn btn-sm", () => unattOpen(conn), "ownfix"), of(p.off.label, "btn btn-ghost btn-sm", () => unattTurnOffAsk(conn), "ownoff")];
}

// pfappOwnChanged: how a connection's apps sign in was changed (unattended.js): the cards on screen are read again.
function pfappOwnChanged() {
  return pfappAgain(pfappState.name);
}

// pfappAddHost: the editor takes the host as a new unsaved row (ask = pfvAllowHost on the page, pfPhoneAllowHost on the phone). A project that
// cannot be edited (from config.json, or a built-in template) is refused by the editor without a word on screen, so the card says why and
// points to Duplicate, on its refusal line. The other answers need none here: "added" and "present" show the row, a refusal over unsaved changes shows the page's own.
async function pfappAddHost(c, host, ask) {
  const said = await ask(c.project, host);
  if (said === "added" || said === "present") return said;
  const why = appsAddHostLocked(pfappProject(c.project), host);
  // On the card, in the refusal's place (a toast sits behind the phone's editor): it stays until the next change on this card.
  if (why) { pfappUI.errs[c.app] = why; pfappRepaint(); }
  return said;
}

// pfappLeaveTo: a Settings tab. The desktop page asks first when a block holds changes (as its own Manage link does).
async function pfappLeaveTo(tab, phone) {
  if (!phone && typeof pfvLeaveGuard === "function" && !(await pfvLeaveGuard("leave"))) return;
  if (typeof openSettings === "function") openSettings(tab);
}

// pfappAddConnection: the Access block with its picker open, for the project on screen (another project: its Access block).
function pfappAddConnection(c) {
  if (typeof pfvState !== "undefined" && pfvState.name === c.project && typeof pfvOpenAdd === "function") pfvOpenAdd("access");
  else if (typeof pfvOpenAccessFor === "function") pfvOpenAccessFor(c.project);
}

// pfappChooseFolder: the Folder block open, for the project on screen (another project: its Folder block).
function pfappChooseFolder(c) {
  if (typeof pfvState !== "undefined" && pfvState.name === c.project && typeof pfvOpenBlock === "function") pfvOpenBlock("folder");
  else if (typeof pfvOpenAccessFor === "function") pfvOpenAccessFor(c.project, "folder");
}

// --- the actions -------------------------------------------------------------------------------------------------------------------------

// pfappPower: Turn off asks first (what stays, what a run in progress does), then POSTs …/disable; Turn on is F3's dialog, the same one a
// "Not on" app opens: it shows what the app asks for now, and an off app comes back with its data and, under the same needs, its approval.
async function pfappPower(c, p) {
  if (pfappUI.busy[c.app]) return;
  if (p.id === "on") {
    if (pfappHooks.enable) pfappHooks.enable(c.project, c.app);
    return;
  }
  if (!(await askConfirm(appsOffAsk(c)))) return;
  pfappUI.approve = null;
  pfappPost(c, "disable", {});
}

async function pfappAct(c, a) {
  if (pfappUI.busy[c.app]) return;
  if (a.id === "approve") { pfappApproveOpen(c, a); return; }
  if (a.id === "trial") {
    if (!(await askConfirm(appsTrialAsk(c)))) return;
    pfappPost(c, "trial", {});
    return;
  }
  if (a.id === "run") pfappPost(c, "run", {});
}

// pfappPost: one change, from this page's signed-in session. The card the server answers with is drawn; a refusal's words stay on the card
// and the cards are read again (what was refused may have changed under it).
// prev is the wait whose sign-in was just done, when this is the run it waited for.
async function pfappPost(c, op, body, prev) {
  const key = c.app;
  if (pfappUI.busy[key]) return false;
  const name = pfappState.name;
  const gen = pfappGen;
  pfappUI.busy[key] = op;
  delete pfappUI.errs[key];
  delete pfappUI.warns[key];
  if (op === "run" || op === "trial" || op === "disable") pfappUI.waits.delete(key);
  pfappRepaint();
  let ok = true;
  try {
    const r = await api(pfappPath(c.project, c.app) + "/" + op, {
      method: "POST", credentials: "same-origin", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body || {}),
    });
    if (pfappState.name !== name) return true;
    if (r && r.app && typeof r.app === "object") pfappPut(r.app);
    if (r && typeof r.warning === "string" && r.warning !== "") pfappUI.warns[key] = r.warning;
    if (op === "approve") pfappUI.approve = null;
    if (op === "run" || op === "trial") pfappWatchUntil = Date.now() + PFAPP_WATCH_MS;
  } catch (e) {
    ok = false;
    if (pfappState.name !== name) return false;
    // What was on screen in the Approve panel may not be what the app may do now: it is opened again on the card as it is.
    if (op === "approve") pfappUI.approve = null;
    // The project was left and opened again since the press: the refusal is said, and no sign-in opens by itself.
    const w = gen === pfappGen ? appsWaitNew({ op, project: c.project, app: c.app, gen, reply: e && e.body }, prev) : null;
    if (w) pfappWait(w);
    else if (e && e.code === "project_changed") pfappUI.errs[key] = APPS_GH_CHANGED;
    else pfappUI.errs[key] = e && e.message ? String(e.message) : "The app could not be changed";
  }
  if (gen === pfappGen) delete pfappUI.busy[key];
  pfappRepaint();
  if (ok) pfappPlan(name);
  else pfappReload(name);
  return ok;
}

// pfappWait: a run or a trial waits for a sign-in, which opens in the card.
function pfappWait(w) {
  pfappUI.waits.set(w.app, w);
  if (w.start) pfappSignIn(w.profile);
}

function pfappWaitCancel(app) {
  const w = pfappUI.waits.get(app);
  if (!w) return;
  appsWaitCancel(w);
  pfappUI.waits.delete(app);
  // The sign-in on screen goes with it, unless another app waits for the same one.
  if (![...pfappUI.waits.values()].some((x) => x.profile === w.profile)) {
    const run = pfappUI.ssoRun.get(w.profile);
    if (run) run.off = true;
    pfappUI.sso.delete(w.profile);
  }
  pfappRepaint();
}

// pfappSignedIn: a sign-in is done: each run and trial that waited for it starts, on the page that asked for it only.
function pfappSignedIn(profile) {
  const here = { project: pfappShowing(pfappState.name) ? pfappState.name : "", gen: pfappGen };
  const cards = pfappState.list && Array.isArray(pfappState.list.apps) ? pfappState.list.apps : [];
  for (const w of [...pfappUI.waits.values()]) {
    if (w.profile !== profile) continue;
    const op = appsWaitDone(w, profile, here);
    pfappUI.waits.delete(w.app);
    const c = cards.find((x) => x && x.app === w.app);
    if (op && c) pfappPost(c, op, {}, w);
    else if (!op && w.gen === pfappGen) pfappUI.errs[w.app] = appsWaitMissed(w);
  }
}

// pfappTurnedOn: an app was turned on from its dialog (pfv-appsenable.js): its cards are read again, and what became of its trial is told on
// its card: it runs, it waits for a sign-in, or it did not start and why. st is the dialog's state, reply the server's answer.
// Its cards are not on screen any more when the answer is late: nothing is read into the page and no sign-in opens unseen. A project still
// held says on its card, when it is shown again, that the trial did not start.
function pfappTurnedOn(st, reply) {
  if (!pfappShowing(st.project)) {
    const missed = appsEnResult(st, reply, pfappGen);
    const why = missed.wait ? appsWaitMissed(missed.wait) : missed.err;
    if (why) pfappLate(st.project, st.app, why);
    return Promise.resolve();
  }
  const read = pfappReload(st.project);
  const r = appsEnResult(st, reply, pfappGen);
  delete pfappUI.errs[st.app];
  delete pfappUI.warns[st.app];
  pfappUI.waits.delete(st.app);
  if (r.started) pfappWatchUntil = Date.now() + PFAPP_WATCH_MS;
  if (r.err) pfappUI.errs[st.app] = r.err;
  if (r.wait) pfappWait(r.wait);
  return read;
}

// pfappApproveOpen: Approve shows what the trial really did (the run detail; the card's own summary if that cannot be read) and approves
// nothing until "Approve this trial" is pressed.
async function pfappApproveOpen(c, a) {
  const gen = pfappGen;
  pfappUI.approve = { app: c.app, run: a.run, act: a, lines: null, see: false };
  pfappRepaint();
  let lines;
  try {
    lines = appsTrialLines(await api(pfappPath(c.project, c.app) + "/runs/" + encodeURIComponent(a.run), { credentials: "same-origin" }));
  } catch (_) {
    lines = appsTrialFallback(c);
  }
  if (gen !== pfappGen || !pfappUI.approve || pfappUI.approve.run !== a.run) return;
  pfappUI.approve.lines = lines;
  pfappRepaint();
}

function pfappApprovePanel(c, open, busy) {
  const panel = pfvMk("div", "pfapp-approve");
  panel.append(pfvMk("p", "pfapp-approve-title t-sm", "What the trial did"));
  if (open.lines === null) panel.append(pfvMk("p", "pfapp-wait t-sm muted", "Reading the trial…"));
  else for (const l of open.lines) panel.append(pfvMk("p", "pfapp-measure t-sm", l));
  const until = pfvMk("p", "pfapp-line t-sm muted", appsApproveSentence(c, Date.now()));
  panel.append(until);
  const see = appsApproveSee(c);
  if (see) {
    until.append(" ", pfappSeeButton(pfappBtn("", "btn btn-ghost btn-sm", () => { open.see = !open.see; pfappRepaint(); }, "approvesee"), open.see, "what this approval lets " + c.app + " do"));
    if (open.see) panel.append(pfappSeeBox(see));
  }
  const acts = pfvMk("div", "pfapp-acts banner-acts");
  const out = pfappUI.busy[c.app] === "approve";
  const yes = pfappBtn(out ? PFAPP_BUSY.approve : "Approve this trial", "btn btn-sm btn-primary", () => pfappPost(c, "approve", appsApproveBody(open.act)), "approveyes");
  if (out) yes.setAttribute("aria-busy", "true");
  yes.disabled = busy;
  const no = pfappBtn("Cancel", "btn btn-ghost btn-sm", () => { pfappUI.approve = null; pfappRepaint(); }, "approveno");
  acts.append(yes, no);
  if (pfappHooks.runDetail) acts.append(pfappBtn("See the whole run", "btn btn-ghost btn-sm", () => pfappHooks.runDetail(c, open.run), "approverun"));
  panel.append(acts);
  if (!pfappHooks.runDetail) panel.append(pfappNoHook("runDetail"));
  return panel;
}

// pfappRetime: R16, the time of day the app runs at (host time). The server checks the HH:MM and moves the schedule (Scheduler.Retime).
async function pfappRetime(c, hhmm) {
  if (pfappUI.busy[c.app] || typeof askPrompt !== "function") return;
  const v = await askPrompt({
    title: "Change the run time of " + c.app, body: "The time of day it runs at, on this computer's clock (24-hour, HH:MM).",
    label: "Run time", value: hhmm, placeholder: "07:00", confirmLabel: "Save",
  });
  if (v === null || v === "" || v === hhmm) return;
  pfappPost(c, "schedule", { hhmm: v });
}

// pfappRaise: this month's paid-API limit, raised to the amount the server named, after a confirm.
async function pfappRaise(c, f) {
  if (pfappUI.busy[c.app]) return;
  const b = c.budget && typeof c.budget === "object" ? c.budget : {};
  const ok = await askConfirm({
    title: "Raise this month's paid-API limit of " + c.app + "?",
    body: "The limit goes from " + appsMoney(b.ceiling_usd) + " to " + appsMoney(f.usd) + " until the month ends. Next month starts at " + appsMoney(b.base_usd) + " again.",
    confirmLabel: "Raise to " + appsMoney(f.usd),
  });
  if (!ok) return;
  pfappPost(c, "ceiling", { month: f.month, usd: f.usd });
}

// pfappWiden: AWS no longer limits the connection to the app's reads: the app may go on without the limit, after a second question. It posts
// the request, the hash and the power that the problem on screen names.
async function pfappWiden(c, f) {
  if (pfappUI.busy[c.app]) return;
  if (!(await askConfirm(appsWidenAsk(c, f.connection)))) return;
  pfappPost(c, "accept-not-narrowed", f.body);
}

// pfappAllowGitHub: apps of this project may read what the problem on screen names. It posts that problem's own rev: a project that was changed
// since is refused, and read again too.
async function pfappAllowGitHub(c, f) {
  if (pfappUI.busy[c.app]) return;
  await pfappPost(c, "allow-github", f.body);
  await pfappProjectMoved(c.project);
}

// --- sign-in (credentials.js's SSO flow, as spawnpanel.js uses it) ----------------------------------------------------------------------

function pfappSSOWaiting(profile) {
  const f = pfappUI.sso.get(profile);
  return !!(f && f.st && f.st.state !== "ok" && f.st.state !== "failed");
}

async function pfappSignIn(profile) {
  if (typeof ssoSourceStart !== "function" || pfappUI.ssoStarting.has(profile) || pfappSSOWaiting(profile)) return;
  const gen = pfappGen;
  const name = pfappState.name;
  const run = { off: false };
  pfappUI.ssoRun.set(profile, run);
  pfappUI.ssoStarting.add(profile);
  pfappRepaint();
  const r = await ssoSourceStart(profile);
  if (gen !== pfappGen) return;
  pfappUI.ssoStarting.delete(profile);
  if (run.off) { pfappRepaint(); return; } // cancelled while it was starting
  if (r.error) {
    pfappUI.sso.set(profile, { state: "gone", msg: typeof awsErrText === "function" ? awsErrText(r.error) : String(r.error.message || "") });
  } else {
    pfappUI.sso.set(profile, r);
    if (r.st) {
      const id = ssoSourceWatch(profile, {
        alive: () => gen === pfappGen && !run.off,
        // Asked every 2 s: drawn again only when something is new, or a selected code and a tap on the link would be lost.
        onState: (v) => {
          if (run.off || JSON.stringify(pfappUI.sso.get(profile)) === JSON.stringify(v)) return;
          pfappUI.sso.set(profile, v);
          pfappRepaint();
        },
        // Signed in: what waited for it starts, and the card is read again: its sign-in problem clears by itself (derived on read, R12).
        onEnd: (s) => { if (s === "ok" && !run.off) { pfappUI.sso.delete(profile); pfappSignedIn(profile); pfappReload(name); } },
        onStop: (t) => pfappUI.ssoTimers.delete(t),
      });
      pfappUI.ssoTimers.add(id);
    }
  }
  pfappRepaint();
}

// --- the Library's way in ----------------------------------------------------------------------------------------------------------------

// pfappOpenFromLibrary: the Library's app row: the Apps block of the first project the app is on (the desktop page, scrolled to the block, or
// the phone's editor of that project); on in none, Settings › Projects for the person to pick one.
async function pfappOpenFromLibrary(entry) {
  const on = entry && Array.isArray(entry.on_in) ? entry.on_in.filter((n) => typeof n === "string" && n !== "") : [];
  const name = on[0] || "";
  if (typeof openSettings === "function") openSettings("manage");
  if (pfappDesk()) {
    if (name && typeof pfvState !== "undefined" && name !== pfvState.name) {
      const go = pfvLeaving();
      if (go !== true && !(await go)) return "refused";
    }
    if (name) await pfvShow(name);
    const host = document.getElementById("pfv-apps-host");
    if (host && typeof host.scrollIntoView === "function") host.scrollIntoView({ block: "start" });
    return "opened";
  }
  if (!name || typeof editProfile !== "function") return "opened";
  if (!(await editProfile(name))) return "unavailable";
  pfappReload(name);
  const blk = document.getElementById("pf-apps-block");
  if (blk && typeof blk.scrollIntoView === "function") blk.scrollIntoView({ block: "start" });
  return "opened";
}
