"use strict";

// The project page's Apps block (apps phase 1, task F2): one card per app of the project, drawn from the server's cards
// (GET /api/projects/{p}/apps) through appsmodel.js. Read-only in the page's block draw (ruling R18): profileview.js lists the block when
// pfappInput says there is something to show, profilepage.js's pfvDrawBlock draws its body with pfappDrawRead, and the cards are painted into
// that body's host (#pfv-apps-host) here, so an answer or a click repaints the cards without drawing the page again. The phone's project
// editor has its own host (#pf-apps-list in #pf-apps-block), painted the same way; there the sign-in is text only (as spawnpanel.js, #143).
//
// Every change is a POST from this page's signed-in session (credentials same-origin, JSON): Run trial (after a confirm that carries the
// founder's SSO line), Run now, Approve (after the trial's measurements are shown; it posts the run and hash the server gave) and Raise
// (after a confirm; the amount is the server's). The fixes reuse what the page has: Add to Websites is the Access block with the host in a
// new row (pfvAllowHost; Save writes the project with its rev), Accounts and Credentials are Settings tabs, Sign in is credentials.js's SSO
// flow. Opening F3's confirm (reconfirm, another connection), F3's Turn on and F4's run detail go through hooks those tasks register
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
const PFAPP_HOOK_NAMES = ["confirm", "enable", "runDetail", "runs", "report", "delete"];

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
// Approve panel: {app, run, hash, lines}, lines null while the trial is read), sso (profile -> the sign-in flow's state for ssoFlowNodes).
const pfappUI = { busy: {}, errs: {}, approve: null, sso: new Map(), ssoStarting: new Set(), ssoTimers: new Set() };
// The hooks later tasks fill: confirm(card, problem) opens F3's reconfirm / choose-a-connection dialog, enable(project, app) F3's Turn on,
// runDetail(card, run) F4's run detail, runs(card) F4's run history (apprun.js), delete(card) F5's export-and-delete dialog (pfv-appsdelete.js).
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
  pfappUI.busy = {};
  pfappUI.errs = {};
  pfappUI.approve = null;
  pfappUI.sso.clear();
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
  // The block may have come or gone (pfvRefresh draws the page again only then); the cards are painted in place.
  if (pfappDesk() && typeof pfvRefresh === "function") pfvRefresh();
  pfappRepaint();
  pfappPlan(name);
}

// pfappOnScreen: the project's apps are on screen: its desktop page, or the editor of it (the phone's, and the desktop's legacy one), in a tab
// that is shown. selectedProfile is never reset when the editor goes, so the editor counts only while the Settings dialog is open and
// drilled into a project (app.js editProfile adds "editing", the Back button removes it): a closed editor is not polled.
function pfappOnScreen(name) {
  if (typeof document !== "undefined" && document.hidden) return false;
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

function pfappPaint(host, phone) {
  if (!phone && (typeof pfvState === "undefined" || pfappState.name !== pfvState.name)) { host.replaceChildren(); return; }
  const m = pfappModel();
  const kids = [];
  if (m.unavailable) kids.push(pfvMk("p", "pfapp-unavail pfapp-warn t-sm", m.unavailable));
  // A store a newer CuliBox made: said once, and no card draws a button the server would refuse.
  if (m.readOnly && m.cards.length) kids.push(pfvMk("p", "pfapp-readonly pfapp-warn t-sm", APPS_READ_ONLY_TEXT));
  for (const c of m.cards) kids.push(pfappCard(c, m, phone));
  for (const a of m.notOn) kids.push(pfappNotOn(a));
  host.replaceChildren(...kids);
}

function pfappBtn(label, cls, go) {
  const b = pfvMk("button", cls, label);
  b.type = "button";
  b.onclick = () => { if (b.getAttribute("aria-disabled") !== "true") go(); };
  return b;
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
    acts.append(pfappBtn("Turn on", "btn btn-sm", () => pfappHooks.enable(pfappState.name, a.app)));
    el.append(acts);
  } else el.append(pfappNoHook("enable"));
  return el;
}

// pfappCard: one app's card: name, state chip and version; its words; the lines; the sign-in line; a line per problem with its one fix;
// the one run button of its state; the Approve panel when open; the last refusal.
function pfappCard(c, m, phone) {
  const v = appsCardModel(c, { vmOff: m.vmOff, vmOffText: m.vmOffText, phone, now: Date.now(), readOnly: m.readOnly });
  const busy = !!pfappUI.busy[v.app];
  const el = pfvMk("div", "pfapp-app card-row");
  el.dataset.app = v.app;
  const head = pfvMk("div", "pfapp-head");
  head.append(pfvMk("span", "pfapp-name pfv-nm", v.app), pfvMk("span", "chip" + (v.tone ? " chip-" + v.tone : ""), v.chip));
  if (v.version) head.append(pfvMk("span", "pfapp-ver mono t-sm muted", v.version));
  el.append(head);
  if (v.summary) el.append(pfvMk("p", "pfapp-sum t-sm muted", v.summary));
  if (v.stateText) el.append(pfvMk("p", "pfapp-state t-sm", v.stateText));
  for (const l of v.lines) el.append(pfvMk("p", l.kind === "vm" ? "pfapp-warn t-sm" : "pfapp-line t-sm muted", l.text));
  // F4: the runs of an app that has run at least once (its trial counts).
  const hasRuns = !!(pfappHooks.runs && ((c.last_run && typeof c.last_run === "object") || (c.last_trial && typeof c.last_trial === "object")));
  // Spec 10.7: "Latest report" opens the run page of the newest run that kept one, at its report. Not drawn here: the page is the one
  // renderer of a report (apprun.js). A read, so it is offered on a card with a problem too.
  const hasReport = !!(pfappHooks.report && v.reportRun);
  if (hasRuns || hasReport) {
    const runs = pfvMk("p", "pfapp-runs t-sm");
    if (hasRuns) {
      const b = pfappBtn("Run history", "btn btn-ghost btn-sm", () => pfappHooks.runs(c));
      b.setAttribute("aria-label", "Run history of " + v.app);
      runs.append(b);
    }
    if (hasReport) {
      const r = pfappBtn("Latest report", "btn btn-ghost btn-sm", () => pfappHooks.report(c, v.reportRun));
      r.setAttribute("aria-label", "Latest report of " + v.app);
      runs.append(r);
    }
    el.append(runs);
  }
  if (v.time) {
    const line = pfvMk("p", "pfapp-time t-sm muted", v.time.text);
    const b = pfappBtn("Change time", "btn btn-ghost btn-sm", () => pfappRetime(c, v.time.hhmm));
    b.setAttribute("aria-label", "Change the run time of " + v.app);
    b.disabled = busy;
    line.append(" ", b);
    el.append(line);
  }
  if (v.signIn) el.append(...pfappSignInNodes(c, v.signIn, phone));
  for (const p of v.problems) {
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
  const shown = v.actions.filter((a) => !(open && a.id === "approve"));
  // Turn off / Turn on (final review B I1): on an off card, Turn on is its one button (F3's dialog; the hook's own refusal-free path).
  const power = v.power && (v.power.id === "off" || pfappHooks.enable) ? v.power : null;
  if (shown.length || power) {
    const acts = pfvMk("div", "pfapp-acts banner-acts");
    for (const a of shown) {
      const b = pfappBtn(a.label, "btn btn-sm" + (a.id === "run" ? "" : " btn-primary"), () => pfappAct(c, a));
      if (a.off) setDisabledReason(b, true, a.why, true);
      b.disabled = busy;
      acts.append(b);
    }
    if (power) {
      const b = pfappBtn(power.label, power.id === "on" ? "btn btn-sm" : "btn btn-ghost btn-sm", () => pfappPower(c, power));
      b.setAttribute("aria-label", power.label + " " + v.app);
      b.disabled = busy;
      acts.append(b);
    }
    el.append(acts);
  }
  if (v.power && v.power.id === "on" && !pfappHooks.enable) el.append(pfappNoHook("enable"));
  if (open) el.append(pfappApprovePanel(c, open, busy));
  const err = pfappUI.errs[v.app];
  if (err) {
    const p = pfvMk("p", "pfv-ferr", err);
    p.setAttribute("role", "alert");
    el.append(p);
  }
  // F5: Delete is the card's last, quiet line: apart from the run buttons, never in their row. The dialog it opens has the export first.
  if (pfappHooks.delete) {
    const del = pfvMk("p", "pfapp-del t-sm");
    const b = pfappBtn("Delete…", "btn btn-ghost btn-sm", () => pfappHooks.delete(c));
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
  return el;
}

function pfappSignInNodes(c, s, phone) {
  const line = pfvMk("p", "pfapp-signin pfapp-warn t-sm", s.text);
  const out = [line];
  if (s.button) {
    const b = pfappBtn("Sign in", "btn btn-sm", () => pfappSignIn(s.profile));
    b.setAttribute("aria-label", "Sign in to " + s.profile);
    b.disabled = pfappUI.ssoStarting.has(s.profile) || pfappSSOWaiting(s.profile);
    line.append(" ", b);
  }
  if (s.until) out.push(pfvMk("p", "pfapp-until t-sm muted", s.until));
  const f = pfappUI.sso.get(s.profile);
  if (f && !phone && typeof ssoFlowNodes === "function") {
    const flow = pfvMk("div", "pfapp-ssoflow");
    flow.append(...ssoFlowNodes(f, s.profile, () => pfappSignIn(s.profile)));
    if (f.state === "gone" && f.msg) flow.append(pfvMk("p", "hint", f.msg));
    out.push(flow);
  }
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
    case "confirm":
      if (pfappHooks.confirm) go = () => pfappHooks.confirm(c, p);
      break;
    case "raise":
      go = () => pfappRaise(c, f);
      break;
  }
  if (!go) return null;
  const b = pfappBtn(f.label, "btn btn-sm", go);
  b.disabled = busy;
  return b;
}

// pfappAddHost: the editor takes the host as a new unsaved row (ask = pfvAllowHost on the page, pfPhoneAllowHost on the phone). A project that
// cannot be edited (from config.json, or a built-in template) is refused by the editor without a word on screen, so the card says why and
// points to Duplicate, on its refusal line. The other answers need none here: "added" and "present" show the row, a refusal over unsaved changes shows the page's own.
async function pfappAddHost(c, host, ask) {
  const said = await ask(c.project, host);
  if (said === "added" || said === "present") return said;
  const list = typeof profiles !== "undefined" && Array.isArray(profiles) ? profiles : [];
  const why = appsAddHostLocked(list.find((p) => p && p.name === c.project) || null, host);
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
async function pfappPost(c, op, body) {
  const key = c.app;
  if (pfappUI.busy[key]) return false;
  const name = pfappState.name;
  pfappUI.busy[key] = op;
  delete pfappUI.errs[key];
  pfappRepaint();
  let ok = true;
  try {
    const r = await api(pfappPath(c.project, c.app) + "/" + op, {
      method: "POST", credentials: "same-origin", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body || {}),
    });
    if (pfappState.name !== name) return true;
    if (r && r.app && typeof r.app === "object") pfappPut(r.app);
    if (op === "approve") pfappUI.approve = null;
    if (op === "run" || op === "trial") pfappWatchUntil = Date.now() + PFAPP_WATCH_MS;
  } catch (e) {
    ok = false;
    if (pfappState.name !== name) return false;
    pfappUI.errs[key] = e && e.message ? String(e.message) : "The app could not be changed";
  }
  delete pfappUI.busy[key];
  pfappRepaint();
  if (ok) pfappPlan(name);
  else pfappReload(name);
  return ok;
}

// pfappApproveOpen: Approve shows what the trial really did (the run detail; the card's own summary if that cannot be read) and approves
// nothing until "Approve this trial" is pressed.
async function pfappApproveOpen(c, a) {
  const gen = pfappGen;
  pfappUI.approve = { app: c.app, run: a.run, hash: a.hash, lines: null };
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
  panel.append(pfvMk("p", "t-sm muted", "Approving lets it run on its schedule and with Run now, inside the same limits."));
  const acts = pfvMk("div", "pfapp-acts banner-acts");
  const yes = pfappBtn("Approve this trial", "btn btn-sm btn-primary", () => pfappPost(c, "approve", { run: open.run, needs_hash: open.hash }));
  yes.disabled = busy;
  const no = pfappBtn("Cancel", "btn btn-ghost btn-sm", () => { pfappUI.approve = null; pfappRepaint(); });
  acts.append(yes, no);
  if (pfappHooks.runDetail) acts.append(pfappBtn("See the whole run", "btn btn-ghost btn-sm", () => pfappHooks.runDetail(c, open.run)));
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

// --- sign-in (credentials.js's SSO flow, as spawnpanel.js uses it) ----------------------------------------------------------------------

function pfappSSOWaiting(profile) {
  const f = pfappUI.sso.get(profile);
  return !!(f && f.st && f.st.state !== "ok" && f.st.state !== "failed");
}

async function pfappSignIn(profile) {
  if (typeof ssoSourceStart !== "function" || pfappUI.ssoStarting.has(profile) || pfappSSOWaiting(profile)) return;
  const gen = pfappGen;
  const name = pfappState.name;
  pfappUI.ssoStarting.add(profile);
  pfappRepaint();
  const r = await ssoSourceStart(profile);
  if (gen !== pfappGen) return;
  pfappUI.ssoStarting.delete(profile);
  if (r.error) {
    pfappUI.sso.set(profile, { state: "gone", msg: typeof awsErrText === "function" ? awsErrText(r.error) : String(r.error.message || "") });
  } else {
    pfappUI.sso.set(profile, r);
    if (r.st) {
      const id = ssoSourceWatch(profile, {
        alive: () => gen === pfappGen,
        onState: (v) => { pfappUI.sso.set(profile, v); pfappRepaint(); },
        // Signed in: the card is read again, and its sign-in problem clears by itself (derived on read, R12).
        onEnd: (s) => { if (s === "ok") { pfappUI.sso.delete(profile); pfappReload(name); } },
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
