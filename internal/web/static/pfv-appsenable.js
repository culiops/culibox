"use strict";

// The Turn on dialog of an app (apps phase 1, task F3), index.html's #app-enable-modal, and its "confirm again" form. One dialog for both:
//   - Turn on (pfv-apps.js's "enable" hook, the Apps block's "Not on" rows, and the Library's "Create a project for this app" once the
//     project is made) posts POST …/enable;
//   - confirm again (pfv-apps.js's "confirm" hook: a need_reconfirm or drifted card's "Review and confirm", a gone connection's "Choose a connection")
//     posts POST …/reconfirm.
// A third use is the renew dialog (pfv-apps.js's "renew" hook, the card's and the run page's Renew): the list of the approval that ends and how
// long the new one lasts, from the card it was opened on (appsmodel.js appsRenew*); it posts POST …/renew.
//
// It draws the server's preview (POST …/preview with the picks and ticks): the summary, the AWS actions, the sources that are off, what is
// missing, the founder's SSO line, at most two fields (a connection to pick, the app's settings), the A4 box of each full-access
// connection, and one confirm. Every pick or tick asks the preview again; the confirm is off until the answer for what is picked and ticked
// now is on screen, and posts that answer's needs_hash with exactly those picks and ticks (appsenable.js). A refusal's words are drawn as text
// in the dialog. An app that reads GitHub has a part of its own in it, with presses that change the project (appsgithub.js). Done: the dialog closes and the Apps block is read again (pfappAgain), so the card shows the trial state the server gives.
//
// A modal of its own (not a panel in the card): the cards are drawn again on every poll and POST, which would take the keyboard out of a
// field or box mid-choice; and askDialog closes on its OK, so it cannot hold a summary that changes under a tick.
//
// Classic script: every top-level name starts with pfappen/PFAPPEN_. appsenable.js (appsEn*), appsskills.js, appsgithub.js and appsmodel.js are read bare; so are, at call
// time, pfv-apps.js's pfappRegisterHook, pfappAgain, pfappLate and pfappCatalog, profilepage.js's pfvOnPage and pfvLeaveGuard, pfv-new.js's pfvNew,
// shell.js's openSettings and app.js's api, profiles and awscEntries.

const PFAPPEN_ID = "app-enable-modal";
const PFAPPEN_CREATE = "Create a project for this app";

// pfappenSt: the open dialog's state (appsEnNew), null while it is closed. An answer for a state that is no longer this one draws nothing.
let pfappenSt = null;
// pfappenRe: the open renew dialog: {st: appsRenewNew's state, done}, null while it is closed. One of the two at most is set.
let pfappenRe = null;

const pfappenPath = (project, app, op) => "/api/projects/" + encodeURIComponent(project) + "/apps/" + encodeURIComponent(app) + "/" + op;
const pfappenPost = (body) => ({ method: "POST", credentials: "same-origin", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });

function pfappenMk(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text != null) e.textContent = text;
  return e;
}

// pfappenErr: a refusal in the server's words; a failure with no answer says what could not be done.
function pfappenErr(e, what) {
  const msg = e && e.message ? String(e.message) : "";
  if (e && e.status) return msg;
  return what + (msg ? ": " + msg : "");
}

// pfappenOut: a press is out: the dialog is held open until the server has answered, because the answer is shown here.
const pfappenOut = () => !!(pfappenRe ? pfappenRe.st.posting : pfappenSt && (pfappenSt.posting || pfappenSt.gh.busy));

// pfappenAgain: the cards behind the dialog are read again, when they are still the ones on screen (pfv-apps.js).
const pfappenAgain = (project) => { if (typeof pfappAgain === "function") pfappAgain(project); };

// pfappenWire: once per page: closing the dialog (Esc, ✕, Cancel, the backdrop, done) ends its state; the confirm button confirms.
function pfappenWire(d) {
  if (d.__pfappenWired) return;
  d.__pfappenWired = true;
  d.addEventListener("cancel", (e) => { if (pfappenOut()) e.preventDefault(); });
  // Before shell.js's own listener, which closes a dialog on a click beside it.
  d.addEventListener("click", (e) => { if (e.target === d && pfappenOut()) e.stopImmediatePropagation(); }, true);
  d.addEventListener("close", () => { pfappenSt = null; pfappenRe = null; });
  const go = document.getElementById("appen-go");
  if (go) go.onclick = () => (pfappenRe ? pfappenRenew() : pfappenGo());
}

// pfappenOpen: the dialog for mode ("enable" | "reconfirm") of app in project; lead is why a confirm-again is asked, gh what the card says of
// GitHub (appsGhNew). true when shown.
function pfappenOpen(mode, project, app, lead, gh) {
  if (typeof document === "undefined" || typeof api !== "function") return false;
  const d = document.getElementById(PFAPPEN_ID);
  if (!d || typeof project !== "string" || project === "" || typeof app !== "string" || app === "") return false;
  pfappenWire(d);
  pfappenRe = null;
  pfappenSt = appsEnNew({ mode, project, app, lead, gh });
  pfappenPaint();
  if (!d.open) d.showModal();
  pfappenPreview();
  return true;
}

// pfappenPreview: ask the preview for what is picked and ticked now. Only the newest ask's answer is drawn (appsEnTake / appsEnFail).
async function pfappenPreview() {
  const st = pfappenSt;
  if (!st) return;
  const a = appsEnAsk(st);
  pfappenPaint();
  let reply = null;
  let err = null;
  try {
    reply = await api(pfappenPath(st.project, st.app, "preview"), pfappenPost(a.body));
  } catch (e) {
    err = pfappenErr(e, "Could not read what this app asks for");
  }
  if (pfappenSt !== st) return;
  const took = err === null ? appsEnTake(st, a.seq, a.body, reply) : appsEnFail(st, a.seq, err);
  if (!took) return;
  // A tick the answer dropped (appsEnTake, A4): ask again with what is ticked now.
  if (appsEnStale(st)) return pfappenPreview();
  // The list of skills is read once for a dialog, when the answer first asks for it.
  const skills = err === null && !st.skills ? appsEnParamFields(st, st.shown.reply).find((f) => f.type === "skills") : null;
  if (skills) {
    st.skills = appsSkillsNew(skills.value);
    pfappenSkills(st);
  }
  pfappenPaint();
  appsGhCheck(st);
}

// pfappenSkills: read the skills that ran in the project (also Try again). The ticks are the dialog's settings, so they stay whatever comes.
async function pfappenSkills(st) {
  const list = st.skills;
  appsSkillsAgain(list);
  pfappenPaint();
  try {
    appsSkillsTake(list, await api(pfappenPath(st.project, st.app, "skills"), { credentials: "same-origin" }));
  } catch (e) {
    appsSkillsFail(list, pfappenErr(e, "Your past runs could not be read"));
  }
  if (pfappenSt === st) pfappenPaint();
}

// pfappenRetry: Try again after a failed preview: its words go, and it is read again.
function pfappenRetry() {
  const st = pfappenSt;
  if (!st) return;
  st.err = "";
  pfappenPreview();
}

// pfappenGo: the one confirm. Only on the preview that is on screen for what is picked and ticked now (appsEnReady); it posts that
// preview's picks, ticks and needs_hash, and the settings.
async function pfappenGo() {
  const st = pfappenSt;
  if (!st || !appsEnReady(st).ok) return;
  const pv = appsEnParamValues(st);
  if (pv.err) {
    st.err = pv.err;
    pfappenPaint();
    return;
  }
  const body = appsEnConfirmBody(st, pv.params);
  st.posting = true;
  st.err = "";
  pfappenPaint();
  let reply;
  try {
    reply = await api(pfappenPath(st.project, st.app, st.mode === "reconfirm" ? "reconfirm" : "enable"), pfappenPost(body));
  } catch (e) {
    st.posting = false;
    st.err = pfappenErr(e, st.mode === "reconfirm" ? "The app could not be confirmed" : "The app could not be turned on");
    if (pfappenSt !== st) {
      // Closed by a way that cannot be held back (a browser takes a second Esc): the refusal is not dropped, it shows on the card.
      if (typeof pfappLate === "function") pfappLate(st.project, st.app, st.err);
      return;
    }
    // What it asks for changed under the dialog, or a connection is still to be chosen: read it again; the words stay with the new summary.
    // The same when how it signs in could not be read: it may be readable now; and when the project does not let it read GitHub any more.
    if (e && ["needs_changed", "needs_pick", "signing_unknown", "github_needed"].includes(e.code)) pfappenPreview();
    else pfappenPaint();
    // The app is not in the state this dialog was opened on (turned on in another tab, or gone): the cards behind it are read again.
    if (e && e.status) pfappenAgain(st.project);
    return;
  }
  st.posting = false;
  if (st.mode === "enable" && typeof pfappTurnedOn === "function") pfappTurnedOn(st, reply);
  else pfappenAgain(st.project);
  if (pfappenSt === st) {
    const d = document.getElementById(PFAPPEN_ID);
    if (d && d.open) d.close();
  }
}

// --- renew -----------------------------------------------------------------------------------------------------------------------------------

// pfappenOpenRenew: the renew dialog of the card it was pressed on; done runs once the server has answered (the run page reads its card
// again), also when it refused.
function pfappenOpenRenew(card, done) {
  if (typeof document === "undefined" || typeof api !== "function") return false;
  const d = document.getElementById(PFAPPEN_ID);
  const st = appsRenewNew(card);
  if (!d || !st) return false;
  pfappenWire(d);
  pfappenSt = null;
  pfappenRe = { st, done };
  pfappenPaint();
  if (!d.open) d.showModal();
  return true;
}

// pfappenRenew: the press: the hash and the digest of the card the list came from. Refused: the words stay in the dialog with the app as it is
// now, read again.
async function pfappenRenew() {
  const re = pfappenRe;
  if (!re || !appsRenewView(re.st).ready) return;
  const { project, app } = re.st;
  re.st.posting = true;
  re.st.err = "";
  pfappenPaint();
  try {
    await api(pfappenPath(project, app, "renew"), pfappenPost(appsRenewBody(re.st)));
  } catch (e) {
    const card = await api("/api/projects/" + encodeURIComponent(project) + "/apps/" + encodeURIComponent(app), { credentials: "same-origin" }).then((r) => (r && r.app) || null, () => null);
    re.st = appsRenewAgain(re.st, card, pfappenErr(e, "The approval could not be renewed"));
    pfappenAgain(project);
    if (typeof re.done === "function") re.done();
    if (pfappenRe === re) pfappenPaint();
    else if (re.st.err && typeof pfappLate === "function") pfappLate(project, app, re.st.err);
    return;
  }
  re.st.posting = false;
  pfappenAgain(project);
  if (typeof re.done === "function") re.done();
  if (pfappenRe === re) {
    const d = document.getElementById(PFAPPEN_ID);
    if (d && d.open) d.close();
  }
}

// pfappenToCreds: the A4 box cannot be ticked before Credentials holds the connection's acknowledgement: leave the dialog for Credentials ›
// AWS (the desktop page asks first when a block holds changes, as its own links do).
async function pfappenToCreds() {
  const d = document.getElementById(PFAPPEN_ID);
  if (d && d.open) d.close();
  if (typeof pfvOnPage === "function" && pfvOnPage() && typeof pfvLeaveGuard === "function" && !(await pfvLeaveGuard("leave"))) return;
  if (typeof openSettings === "function") openSettings("creds", "aws");
}

// --- drawing -------------------------------------------------------------------------------------------------------------------------------

function pfappenPick(st, f) {
  const wrap = pfappenMk("div", "field appen-pick");
  const id = "appen-pick-" + f.source;
  const lab = pfappenMk("label", "field-label", f.label);
  lab.setAttribute("for", id);
  const sel = pfappenMk("select", "input");
  sel.id = id;
  sel.dataset.k = "pick:" + f.source;
  const none = pfappenMk("option", null, "Choose a connection");
  none.value = "";
  sel.append(none);
  for (const n of f.options) {
    const o = pfappenMk("option", null, n);
    o.value = n;
    sel.append(o);
  }
  sel.value = f.value;
  sel.onchange = () => {
    appsEnPick(st, f.source, sel.value);
    pfappenPreview();
  };
  wrap.append(lab, sel);
  return wrap;
}

function pfappenAck(st, a) {
  const box = pfappenMk("div", "banner is-needs appen-ack");
  box.dataset.connection = a.connection;
  box.append(pfappenMk("p", "appen-warn t-sm", a.warning));
  if (a.risk) box.append(pfappenMk("p", "appen-risk t-sm", a.risk));
  const row = pfappenMk("label", "check appen-tick");
  const cb = pfappenMk("input", "check-box");
  cb.type = "checkbox";
  cb.dataset.k = "ack:" + a.connection;
  cb.checked = a.checked;
  cb.disabled = a.disabled;
  cb.onchange = () => {
    appsEnTick(st, a.connection, cb.checked === true);
    pfappenPreview();
  };
  row.append(cb, pfappenMk("span", "t-sm", a.label));
  box.append(row);
  if (a.credsFirst) {
    const link = pfappenMk("button", "link", a.link);
    link.type = "button";
    link.dataset.k = "creds:" + a.connection;
    link.onclick = () => pfappenToCreds();
    const p = pfappenMk("p", "appen-creds t-sm");
    p.append(link);
    box.append(p);
  }
  if (a.refused) box.append(pfappenMk("p", "appen-refused c-red t-sm", a.refused));
  return box;
}

function pfappenParam(st, f) {
  if (f.type === "skills") {
    const picked = appsSkillsPicked(f.value);
    return appsSkillsNode(st.skills, {
      label: f.label, picked, optional: f.optional,
      onTick: (name, on) => {
        st.err = "";
        appsEnParam(st, f.name, appsSkillsTick(st.skills, picked, name, on));
        pfappenPaint();
      },
      onRetry: () => pfappenSkills(st),
    });
  }
  if (f.type === "bool") {
    const row = pfappenMk("label", "check appen-param");
    const cb = pfappenMk("input", "check-box");
    cb.type = "checkbox";
    cb.dataset.k = "param:" + f.name;
    cb.checked = f.value === true;
    cb.onchange = () => appsEnParam(st, f.name, cb.checked === true);
    row.append(cb, pfappenMk("span", "t-sm", f.label));
    return row;
  }
  const wrap = pfappenMk("div", "field appen-param");
  const id = "appen-param-" + f.name;
  const lab = pfappenMk("label", "field-label", f.label);
  lab.setAttribute("for", id);
  const input = pfappenMk("input", "input");
  input.type = "text";
  input.id = id;
  input.dataset.k = "param:" + f.name;
  if (f.type === "number") input.setAttribute("inputmode", "decimal");
  input.setAttribute("autocomplete", "off");
  input.setAttribute("spellcheck", "false");
  input.value = f.value === null || f.value === undefined ? "" : String(f.value);
  // A setting is sent with the confirm; it is not part of what the preview shows, so typing asks nothing.
  input.oninput = () => appsEnParam(st, f.name, input.value);
  wrap.append(lab, input);
  return wrap;
}

// pfappenTerm: how long the approval lasts, one of two (appsTermField); pick takes the choice.
function pfappenTerm(f, pick, off) {
  const set = pfappenMk("fieldset", "appen-term");
  set.append(pfappenMk("legend", "field-label", f.label));
  for (const o of f.options) {
    const row = pfappenMk("label", "check");
    const r = pfappenMk("input", null);
    r.type = "radio";
    r.name = "appen-term";
    r.value = o.value;
    r.dataset.k = "term:" + o.value;
    r.checked = o.value === f.value;
    r.disabled = off;
    r.onchange = () => { if (r.checked) pick(o.value); };
    row.append(r, pfappenMk("span", "t-sm", o.label));
    set.append(row);
  }
  return set;
}

function pfappenErrNode(text) {
  const err = pfappenMk("p", "dlg-err", text);
  err.setAttribute("role", "alert");
  err.dataset.k = "err";
  return err;
}

// pfappenFrame: the title, the one button, and the body's nodes. The control that had the keyboard has it again after the draw (the same
// data-k).
function pfappenFrame(o) {
  const title = document.getElementById("appen-title");
  if (title) title.textContent = o.title;
  const go = document.getElementById("appen-go");
  if (go) {
    go.textContent = o.label;
    go.disabled = !o.ok;
    if (o.busy) go.setAttribute("aria-busy", "true");
    else go.removeAttribute("aria-busy");
    if (o.why) go.setAttribute("title", o.why);
    else go.removeAttribute("title");
  }
  // Closing is held back while a press is out (pfappenOut).
  for (const id of ["appen-x", "appen-cancel"]) {
    const b = document.getElementById(id);
    if (b) b.disabled = pfappenOut();
  }
  const host = document.getElementById("appen-body");
  if (!host) return;
  const at = document.activeElement;
  const key = at && at.dataset && typeof host.contains === "function" && host.contains(at) ? at.dataset.k || "" : "";
  // The list of skills scrolls in itself, and a new one would start at the top.
  const list = host.querySelector(".appsk-list");
  const top = list ? list.scrollTop : 0;
  host.replaceChildren(...o.kids);
  const drawn = top ? host.querySelector(".appsk-list") : null;
  if (drawn) drawn.scrollTop = top;
  if (key) {
    // A button that is gone after its press: the keyboard stays in the dialog, on no button (a held Enter would press it).
    const again = pfappenFind(host, key) || host;
    if (again === host) host.setAttribute("tabindex", "-1");
    if (typeof again.focus === "function") again.focus();
  }
}

function pfappenPaintRenew(re) {
  const v = appsRenewView(re.st);
  const kids = [];
  if (typeof pfappSeeBox === "function") kids.push(pfappSeeBox(v.see));
  kids.push(pfappenTerm(v.term, (t) => appsRenewTerm(re.st, t), re.st.posting));
  if (v.said) {
    const p = pfappenMk("p", "appen-said t-sm", v.said);
    p.setAttribute("role", "status");
    kids.push(p);
  }
  if (v.err) kids.push(pfappenErrNode(v.err));
  pfappenFrame({ title: v.title, label: v.confirmLabel, ok: v.ready, busy: re.st.posting, why: "", kids });
}

// pfappenPaint: draw the dialog from its state.
function pfappenPaint() {
  if (typeof document === "undefined") return;
  if (pfappenRe) { pfappenPaintRenew(pfappenRe); return; }
  const st = pfappenSt;
  if (!st) return;
  const v = appsEnView(st);
  const github = appsGhNodes(st);
  const added = appsGhConfirmNodes(st);
  const kids = [];
  // A confirm that was asked for added repositories names those of now instead of the card's words.
  if (v.lead && !(added && st.gh.repos.length)) kids.push(pfappenMk("p", "appen-lead c-amber t-sm", v.lead));
  if (added) kids.push(...added);
  // On top: the body scrolls on a phone, and the button is always in view.
  for (const line of v.own) kids.push(pfappenMk("p", "appen-own c-amber t-sm", line));
  for (const line of v.changed) kids.push(pfappenMk("p", "appen-changed c-amber t-sm", line));
  if (v.wait) kids.push(pfappenMk("p", "appen-wait muted t-sm", v.wait));
  kids.push(...github.reads);
  if (v.summary.length) {
    const ul = pfappenMk("ul", "appen-sum t-sm");
    for (const line of v.summary) ul.append(pfappenMk("li", null, line));
    kids.push(ul);
  }
  for (const l of v.signs) {
    const p = pfappenMk("p", "appen-signs t-sm", l.text);
    if (l.full) p.append(pfappenMk("span", "appsigns-full mono muted", l.full));
    kids.push(p);
  }
  if (v.actions) kids.push(pfappenMk("p", "appen-actions muted t-sm", v.actions));
  kids.push(...github.rest);
  for (const line of v.off) kids.push(pfappenMk("p", "appen-off muted t-sm", line));
  if (v.unmet.length) {
    const box = pfappenMk("div", "appen-unmet");
    box.append(pfappenMk("p", "appen-unmet-h t-sm", "Before it can run:"));
    const ul = pfappenMk("ul", "t-sm");
    for (const line of v.unmet) ul.append(pfappenMk("li", "c-amber", line));
    box.append(ul);
    kids.push(box);
  }
  if (v.term) kids.push(pfappenTerm(v.term, (t) => appsEnTerm(st, t), st.posting));
  for (const f of v.picks) kids.push(pfappenPick(st, f));
  for (const a of v.ack) kids.push(pfappenAck(st, a));
  for (const f of v.params) kids.push(pfappenParam(st, f));
  if (v.sso) kids.push(pfappenMk("p", "appen-sso muted t-sm", v.sso));
  if (v.note && v.summary.length) kids.push(pfappenMk("p", "appen-note muted t-sm", v.note));
  // After a failed preview the error and Try again say it; the reason stays on the button's title.
  // With nothing picked the picker says so itself, under its list.
  if (!v.ready.ok && !v.wait && !v.retry && v.ready.why && v.ready.why !== APPS_SKILLS_PICK) {
    const why = pfappenMk("p", "appen-why muted t-sm", v.ready.why);
    why.setAttribute("role", "status");
    kids.push(why);
  }
  if (v.err) kids.push(pfappenErrNode(v.err));
  if (v.retry) {
    const again = pfappenMk("button", "btn btn-sm", "Try again");
    again.type = "button";
    again.dataset.k = "retry";
    again.onclick = () => pfappenRetry();
    kids.push(again);
  }
  pfappenFrame({ title: v.title, label: v.confirmLabel, ok: v.ready.ok, busy: st.posting, why: v.ready.ok ? "" : v.ready.why, kids });
}

function pfappenFind(root, key) {
  for (const c of Array.from(root.children || [])) {
    if (c.dataset && c.dataset.k === key) return c;
    const deeper = pfappenFind(c, key);
    if (deeper) return deeper;
  }
  return null;
}

// --- the Library's way in: the projects the app fits ------------------------------------------------------------------------------------

// pfappenLibraryOffer: the Library app row's way to turn the app on, or null, once the catalog is read (librarypage.js loadLibrary reads it
// first): "Turn on in <project>" for each project the app fits and is not on (appsEnFit, from the server's fits), else, when no project fits
// and it is on nowhere, "Create a project for this app".
function pfappenLibraryOffer(entry) {
  if (!entry || entry.kind !== "app" || typeof entry.name !== "string" || entry.name === "") return null;
  const cat = typeof pfappCatalog !== "undefined" && Array.isArray(pfappCatalog) ? pfappCatalog : null;
  if (!cat) return null;
  const fit = appsEnFit(cat.find((a) => a && a.app === entry.name), entry.on_in, typeof awscEntries !== "undefined" ? awscEntries : []);
  if (fit.create) {
    const b = pfappenMk("button", "link", PFAPPEN_CREATE);
    b.type = "button";
    b.onclick = () => pfappenCreateProject(entry.name, fit.conn);
    return b;
  }
  if (fit.turnOn.length === 0) return null;
  const wrap = pfappenMk("span", "appen-fits", "");
  for (const project of fit.turnOn) {
    const b = pfappenMk("button", "link", "Turn on in " + project);
    b.type = "button";
    b.onclick = () => pfappenTurnOnIn(project, entry.name);
    wrap.appendChild(b);
  }
  if (fit.more > 0) wrap.appendChild(pfappenMk("span", "muted", "and " + fit.more + " more"));
  return wrap;
}

// pfappenTurnOnIn: the project's page at its Apps block (pfv-apps.js pfappOpenFromLibrary), then this dialog on it. A page that was not
// shown (the person kept unsaved changes) opens no dialog.
async function pfappenTurnOnIn(project, app) {
  if (typeof pfappOpenFromLibrary !== "function") return false;
  if ((await pfappOpenFromLibrary({ on_in: [project] })) !== "opened") return false;
  return pfappenOpen("enable", project, app, "");
}

// pfappenCreateProject: the New project page, seeded with the app's name and the one AWS connection that fits; once it is created, this
// dialog opens on it.
async function pfappenCreateProject(app, conn) {
  if (typeof openSettings === "function") openSettings("manage");
  if (typeof pfvNew !== "function") return false;
  const seed = Object.assign(appsEnSeed(app, conn), { after: (name) => pfappenOpen("enable", name, app, "") });
  return pfvNew(seed);
}

// The hooks pfv-apps.js draws the buttons for. A problem's own words lead a confirm-again; one that repeats the card's state line was blanked
// by the card model, so the state line leads then.
if (typeof pfappRegisterHook === "function") {
  pfappRegisterHook("enable", (project, app) => pfappenOpen("enable", project, app, ""));
  pfappRegisterHook("renew", (card, done) => pfappenOpenRenew(card, done));
  pfappRegisterHook("confirm", (card, problem) => {
    const c = card && typeof card === "object" ? card : {};
    const said = problem && typeof problem.text === "string" ? problem.text : "";
    const state = typeof c.state_text === "string" ? c.state_text : "";
    return pfappenOpen("reconfirm", c.project, c.app, said || (state ? state.charAt(0).toUpperCase() + state.slice(1) : ""),
      { repos: problem && problem.repos, approved: c.approval && c.approval.targets });
  });
}
