"use strict";

// The Turn on dialog of an app as data (apps phase 1, task F3), and its "confirm again" form. What the app reaches, its actions, caps and
// schedule, the needs hash, each source's full-access state and the picks still open are the server's (POST /api/projects/{p}/apps/{app}/
// preview, internal/web/apps_api.go appPreview). This file keeps what the person does in the dialog (the connection picks, the full-access
// ticks, the settings) and binds the one confirm to the preview that was shown:
//   - every pick or tick asks for a new preview (appsEnAsk); only the answer to the newest ask is taken (appsEnTake), so an older answer that
//     comes late never replaces it;
//   - the confirm is off while an ask is out, or when what is picked and ticked now is not what the shown preview was asked with (appsEnReady);
//   - the confirm posts exactly that preview's picks and ticks, its needs_hash and its power_digest (appsEnConfirmBody). The server checks
//     both again.
// Turning on also asks how long the approval lasts, and runs the trial with the same press. A preview without a power_digest is an older
// server's: it knows neither, and the dialog is then as it was.
// A4 (plan §8, founder 2026-12-18): a full-access sso_direct connection is refused for the app's steps until the person ticks its box, per
// connection and per instance; the box is never ticked for them. With no acknowledgement on Credentials yet, the box is off and points there.
// An app that reads GitHub has a part of its own there: appsgithub.js, with its state in `gh`.
// A setting of type skills is a list of names, picked from a list of its own (appsskills.js); a required one with none picked is nothing
// to confirm. pfv-appsenable.js draws it. Classic script: no require in the page; appsmodel.js's APPS_SSO_NOTE, appsTermField, appsIsTerm,
// appsWaitNew, appsSignsLine, appsSigningLines and appsOwnTroubles, appsgithub.js's appsGhNew, appsGhBlocked, appsGhTrim and appsGhOwn, and
// appsskills.js's appsSkillsPicked and APPS_SKILLS_PICK are read bare.

const APPS_EN_READING = "Reading what it asks for…";
// After a preview that failed nothing is being read: the confirm waits for Try again (F3 fix round 1, M1).
const APPS_EN_FAILED = "Nothing to confirm until it is read: try again";
const APPS_EN_TRIAL_NOTE = "It starts with a trial: nothing runs on its schedule until you run a trial and approve what it did.";
// Turning on an app that was turned off continues it (its data and history are kept). It keeps its approval only for the needs it was approved
// for (preview.keeps_approval); any other needs, or none ever approved, start with a trial again.
const APPS_EN_KEEPS_NOTE = "It continues where it stopped: its data and history are kept, and it keeps your approval, so it runs on its schedule again.";
const APPS_EN_AGAIN_NOTE = "It continues where it stopped: its data and history are kept. It starts with a trial: nothing runs on its schedule until you run a trial and approve what it did.";
const APPS_EN_RUNS_NOTE = "The trial runs once now. Nothing runs on its schedule until you approve what it did.";
const APPS_EN_AGAIN_RUNS_NOTE = "It continues where it stopped: its data and history are kept. " + APPS_EN_RUNS_NOTE;
const APPS_EN_TICK_NOTE = "It starts with a trial, and a trial needs that tick first. Nothing runs on its schedule until you run a trial and approve what it did.";
const APPS_EN_AGAIN_TICK_NOTE = "It continues where it stopped: its data and history are kept. " + APPS_EN_TICK_NOTE;
// Where the app's own role does not work yet: turned on, it waits for that, and only then for a trial.
const APPS_EN_OWN_NOTE = "Nothing runs on its schedule until you run a trial and approve what it did.";
const APPS_EN_AGAIN_OWN_NOTE = "It continues where it stopped: its data and history are kept. " + APPS_EN_OWN_NOTE;
const APPS_EN_KEEPS_OWN_NOTE = "It continues where it stopped: its data and history are kept, and it keeps your approval.";
// A confirm-again that does not go on with the approval (the server's rule too, preview.keeps_approval).
const APPS_EN_NEW_TRIAL = "It needs a new trial after this, and your approval of what it did.";
const APPS_EN_NO_TRIAL = "It is on, but its trial did not start";
const APPS_EN_RISK = "The risk is yours.";
const APPS_EN_CREDS_FIRST = "acknowledge on Credentials first";
const APPS_EN_PICK_FIRST = "Choose an AWS connection first";
const APPS_EN_POSTING = "Saving…";
// The server joins the summary's parts with this (internal/apps/needs/summary.go summarize).
const APPS_EN_SEP = " · ";
// The founder's full-access warning is the server's (internal/apps/needs FullAccessWarning), sent as the source's ack_warning. This
// template is only for a reply that lacks it; a Go test pins it to the server's string (apps_ackfp_test.go).
function appsEnWarnText(conn) {
  return "Warning: the app's steps would get the full permission set of " + conn + ", not limited to the declared actions, and run without anyone watching";
}

const appsEnStr = (v) => (typeof v === "string" ? v : "");
const appsEnArr = (v) => (Array.isArray(v) ? v : []);
const appsEnCap = (s) => (s ? s.charAt(0).toUpperCase() + s.slice(1) : "");

// appsEnNew: a dialog for o.mode ("enable" | "reconfirm") of o.app in o.project. o.lead: why a confirm-again is asked (the card's words); o.gh:
// what the card says of GitHub (appsGhNew).
function appsEnNew(o) {
  const x = o && typeof o === "object" ? o : {};
  return {
    mode: x.mode === "reconfirm" ? "reconfirm" : "enable", project: appsEnStr(x.project), app: appsEnStr(x.app), lead: appsEnStr(x.lead),
    picks: {}, pickOptions: {}, acked: {}, params: {}, term: "90d", seq: 0, inflight: false, shown: null, err: "", posting: false,
    gh: appsGhNew(x.gh),
  };
}

// appsEnBody: what a preview is asked with now: the chosen connections and the ticks, in a fixed order. A tick is connection -> the
// acknowledgement it was given for (the preview's ack_fp): the server counts it only for the connection's current one.
function appsEnBody(st) {
  const picks = {};
  for (const k of Object.keys(st.picks).sort()) if (appsEnStr(st.picks[k]) !== "") picks[k] = st.picks[k];
  const acked = {};
  for (const k of Object.keys(st.acked).sort()) acked[k] = st.acked[k];
  return { picks, acked };
}

const appsEnSame = (a, b) => JSON.stringify(a) === JSON.stringify(b);

// appsEnAsk: a new preview is asked: {seq, body}. Every earlier ask is stale from now on.
function appsEnAsk(st) {
  st.seq += 1;
  st.inflight = true;
  return { seq: st.seq, body: appsEnBody(st) };
}

// appsEnTake: the answer to ask `seq`, asked with `body`. Taken only when it is the newest ask; true when taken.
function appsEnTake(st, seq, body, reply) {
  if (seq !== st.seq) return false;
  st.inflight = false;
  const r = reply && typeof reply === "object" ? reply : {};
  // A refusal's words stay with the new summary (a confirm refused because the summary changed reads it again): the person's next pick or
  // tick clears them.
  st.shown = { body: JSON.parse(JSON.stringify(body)), reply: r };
  // A4: a tick holds only for a connection the answer still asks a tick for (its source is on and Credentials holds its full-access
  // acknowledgement) and for the acknowledgement it was given for (ack_fp). One whose acknowledgement went or was given again is dropped,
  // so a new acknowledgement is never taken on an old tick: its box comes back unticked. What is ticked is then not what was shown:
  // appsEnStale, and the dialog asks again.
  const fps = appsEnFps(r);
  for (const c of Object.keys(st.acked)) if (fps[c] !== st.acked[c]) delete st.acked[c];
  // A pick stays on screen once asked, so the person can change it after choosing (the server then has no pick open for it).
  for (const p of appsEnArr(r.picks)) {
    if (p && appsEnStr(p.source) !== "") st.pickOptions[p.source] = appsEnArr(p.options).filter((n) => typeof n === "string" && n !== "");
  }
  return true;
}

// appsEnFail: ask `seq` was refused with `msg`. Only the newest counts; nothing is left to confirm.
function appsEnFail(st, seq, msg) {
  if (seq !== st.seq) return false;
  st.inflight = false;
  st.shown = null;
  st.err = appsEnStr(msg);
  return true;
}

// appsEnStale: the answer on screen is not the one for what is picked and ticked now (a tick appsEnTake dropped): ask again.
function appsEnStale(st) {
  return !!st.shown && !st.inflight && !appsEnSame(st.shown.body, appsEnBody(st));
}

// appsEnFps: connection -> ack_fp of each source that is on and asks a tick (ack_required), in reply r ("" when none is named: such a box
// cannot be ticked, appsEnTick).
function appsEnFps(r) {
  const out = {};
  for (const s of appsEnArr(r && r.sources)) {
    if (s && s.on === true && s.ack_required === true && appsEnStr(s.connection) !== "") out[s.connection] = appsEnStr(s.ack_fp);
  }
  return out;
}

// appsEnTick: tick or untick a connection's box, for the acknowledgement the answer on screen names. With none named it cannot be ticked.
function appsEnTick(st, connection, on) {
  st.err = "";
  delete st.acked[connection];
  const fp = appsEnFps(st.shown && st.shown.reply)[connection];
  if (on && fp) st.acked[connection] = fp;
}

function appsEnPick(st, source, connection) {
  st.err = "";
  if (appsEnStr(connection) === "") delete st.picks[source];
  else st.picks[source] = connection;
}

function appsEnParam(st, name, value) {
  st.params[name] = value;
}

// appsEnTerm: how long the approval is to last. It is not part of what the preview shows, so choosing asks nothing.
function appsEnTerm(st, term) {
  if (appsIsTerm(term)) st.term = term;
}

// appsEnDated: the server ties a press to the power on screen (its preview has a power_digest), so an approval has an end to choose and the
// trial can run with the press. The digest is "" when how the app signs in cannot be read now; the press is then refused in the server's words.
const appsEnDated = (r) => !!r && typeof r.power_digest === "string";

// appsEnKeeps: an app that was turned off comes back with its approval, so there is no trial to run.
const appsEnKeeps = (r) => r.existing === true && r.enabled !== true && r.keeps_approval === true;

// appsEnUnticked: a full-access box is on screen and not ticked. The steps that use that connection are refused then, so a trial could only
// fail, and it would cost one of the day's runs.
const appsEnUnticked = (st, r) => Object.keys(appsEnFps(r)).some((c) => !Object.prototype.hasOwnProperty.call(st.acked, c));

// appsEnNoRole: a connection that the app would open with its own role does not work: a trial would be refused.
const appsEnNoRole = (r) => appsOwnTroubles(r.unattended).length > 0;

// appsEnRunsTrial: the press turns the app on and runs its trial. Not when the server could not read how the app signs in (an empty digest).
const appsEnRunsTrial = (st, r) => st.mode === "enable" && appsEnStr(r.power_digest) !== "" && !appsEnKeeps(r) && !appsEnUnticked(st, r) && !appsEnNoRole(r);

// appsEnOwn: a line for each connection the app gets no access to yet, though it can be turned on or confirmed.
function appsEnOwn(st, r) {
  const list = appsOwnTroubles(r.unattended);
  const trial = st.mode === "enable" && !appsEnKeeps(r);
  return list.map((u, i) => u.text.replace(/[.\s]+$/, "") + ". Until then this app gets no AWS access there" + (trial && i === list.length - 1 ? ", and no trial starts now." : "."));
}

// appsEnReady: {ok, why}: may the confirm be pressed now. Never on a preview that is not the one for what is picked and ticked now.
function appsEnReady(st) {
  if (st.posting || st.gh.busy) return { ok: false, why: APPS_EN_POSTING };
  if (!st.shown && !st.inflight && st.err) return { ok: false, why: APPS_EN_FAILED };
  if (!st.shown || st.inflight || !appsEnSame(st.shown.body, appsEnBody(st))) return { ok: false, why: APPS_EN_READING };
  const r = st.shown.reply;
  if (appsEnStr(r.needs_hash) === "") return { ok: false, why: APPS_EN_READING };
  if (appsEnArr(r.picks).length > 0) return { ok: false, why: APPS_EN_PICK_FIRST };
  const blocked = appsGhBlocked(r);
  if (blocked) return { ok: false, why: blocked };
  // A required list is never sent empty: there is nothing to watch.
  const unpicked = (f) => f.type === "skills" && !f.optional && appsSkillsPicked(f.value).length === 0;
  if (appsEnParamFields(st, r).some(unpicked)) return { ok: false, why: APPS_SKILLS_PICK };
  return { ok: true, why: "" };
}

// appsEnConfirmBody: the enable / reconfirm body: the shown preview's own picks and ticks, its needs_hash and power_digest, and the settings;
// turning on adds how long, and the trial. An older server refuses a field it does not know, so it is sent none of the new ones.
function appsEnConfirmBody(st, params) {
  const b = st.shown.body;
  const r = st.shown.reply;
  const out = { picks: Object.assign({}, b.picks), acked: Object.assign({}, b.acked), params: params || {}, needs_hash: appsEnStr(r.needs_hash) };
  if (!appsEnDated(r)) return out;
  out.power_digest = r.power_digest;
  if (st.mode === "enable") out.term = st.term;
  if (appsEnRunsTrial(st, r)) out.run_trial = true;
  return out;
}

// appsEnResult: what followed the press, from the enable answer: {started, wait, err}. The app is on in every case. wait: its trial waits for a
// sign-in, to be drawn in the card (appsmodel.js appsWaitNew; gen is the page's count of projects it held); err: it did not start, and why.
function appsEnResult(st, reply, gen) {
  const t = reply && typeof reply === "object" && reply.trial && typeof reply.trial === "object" ? reply.trial : null;
  if (!t || t.started === true) return { started: !!t, wait: null, err: "" };
  // The same press sent twice: the app is on from the first one, and its card says how it is.
  if (t.code === "already_on") return { started: false, wait: null, err: "" };
  const wait = appsWaitNew({ op: "trial", project: st.project, app: st.app, gen, reply: t });
  return { started: false, wait, err: wait ? "" : appsEnCap(appsEnStr(t.error)) || APPS_EN_NO_TRIAL };
}

// appsEnParamFields: the settings the dialog asks for, with what each holds now: typed, else stored, else the default.
function appsEnParamFields(st, r) {
  return appsEnArr(r.params).filter((p) => p && appsEnStr(p.name) !== "").map((p) => {
    const type = appsEnStr(p.type);
    let value;
    if (Object.prototype.hasOwnProperty.call(st.params, p.name)) value = st.params[p.name];
    else if (p.value !== undefined && p.value !== null) value = p.value;
    else if (p.default !== undefined && p.default !== null) value = p.default;
    else value = type === "bool" ? false : type === "skills" ? [] : "";
    return { name: p.name, label: appsEnStr(p.label) || p.name, type, optional: p.optional === true, value };
  });
}

// appsEnParamValues: {params, err}: the settings to send. A cleared field is not sent (the server keeps what it has, uses the default, or
// says the setting needs a value); a number field that is not a number is refused here.
function appsEnParamValues(st) {
  const r = st.shown ? st.shown.reply : {};
  const out = {};
  for (const f of appsEnParamFields(st, r)) {
    const v = f.value;
    if (f.type === "bool") { out[f.name] = v === true; continue; }
    if (f.type === "skills") {
      const names = appsSkillsPicked(v);
      // An optional one is sent empty too: left out, the server would keep the old list.
      if (names.length || f.optional) out[f.name] = names;
      continue;
    }
    if (v === "" || v === null || v === undefined) continue;
    if (f.type === "number") {
      const n = typeof v === "number" ? v : Number(String(v).trim());
      if (String(v).trim() === "" || !isFinite(n)) return { params: null, err: f.label + " must be a number" };
      out[f.name] = n;
      continue;
    }
    out[f.name] = String(v);
  }
  return { params: out, err: "" };
}

// appsEnAck: the A4 box of each full-access sso_direct connection a source that is on uses, once per connection. `shown` collects the
// warnings the boxes show, so the summary does not repeat them.
function appsEnAck(st, r, shown) {
  const out = [];
  const seen = new Set();
  for (const s of appsEnArr(r.sources)) {
    if (!s || s.on !== true || s.aws !== true || s.kind !== "sso_direct") continue;
    const conn = appsEnStr(s.connection);
    if (conn === "" || seen.has(conn)) continue;
    seen.add(conn);
    if (s.ack_required === true) {
      // The founder's warning is the server's, and the summary holds the same words; it is shown here, by its box, instead of in the list.
      const warning = appsEnStr(s.ack_warning) || appsEnWarnText(conn);
      shown.push(warning);
      out.push({
        connection: conn, warning, risk: APPS_EN_RISK, label: "Let " + st.app + " use the full access of " + conn,
        checked: Object.prototype.hasOwnProperty.call(st.acked, conn), disabled: false, credsFirst: false, link: "",
        refused: s.acked === true ? "" : "Not ticked: steps that use " + conn + " are refused",
      });
    } else {
      // No acknowledgement on Credentials: nothing is known to be wider than read-only, so the steps' credentials are checked at each run,
      // and a wider permission set is refused there. The app's own box can only follow the Credentials one.
      out.push({
        connection: conn,
        warning: conn + " signs in with your own AWS access. If that access is wider than read-only, steps that use it are refused until you acknowledge it on Credentials and tick this box.",
        risk: "", label: "Let " + st.app + " use the full access of " + conn,
        checked: false, disabled: true, credsFirst: true, link: APPS_EN_CREDS_FIRST, refused: "",
      });
    }
  }
  return out;
}

// appsEnTargets: who the app would sign in as, on each connection it uses: the server's targets, of the very power the press is bound to
// (power_digest). Without one, a single target with nobody named: which connection cannot be read is not said. An older server has no targets: none.
function appsEnTargets(r) {
  if (!Array.isArray(r.targets)) return [];
  const isObj = (x) => !!x && typeof x === "object";
  if (r.power_digest !== "") return r.targets.filter(isObj);
  return appsEnArr(r.sources).some((s) => isObj(s) && s.on === true && s.aws === true && appsEnStr(s.connection) !== "") ? [{ connection: "", identity: "" }] : [];
}

// appsEnView: everything the dialog draws.
//   -> {title, confirmLabel, lead, changed: [line], own: [line], wait, summary: [line], signs: [{text, full}], actions, ack: [box], off: [line],
//       unmet: [line], sso, picks: [field], params: [field], term, note, ready: {ok, why}, err}
// changed: what is another sign-in than in the app's record; signs: who it signs in as now; own: where its own role does not work yet.
// term is the choice of how long ({label, value, options: [{value, label}]}, below the summary); null where it is not asked: a confirm-again
// keeps the approval's own end, and an older server has no end to choose.
function appsEnView(st) {
  const r = st.shown ? st.shown.reply : null;
  const enable = st.mode === "enable";
  const v = {
    title: enable ? "Turn on " + st.app + " in " + st.project : "Confirm " + st.app + " again",
    confirmLabel: enable ? "Turn on" : "Confirm", lead: st.lead, changed: [], own: [], wait: r ? "" : st.err ? "" : APPS_EN_READING,
    summary: [], signs: [], actions: "", ack: [], off: [], unmet: [], sso: "", picks: [], params: [], term: null, note: "",
    ready: appsEnReady(st), err: st.err,
    // Try again: the last preview failed and none is out.
    retry: !r && !st.inflight && st.err !== "",
  };
  if (!r) return v;
  const again = r.existing === true && r.enabled !== true;
  if (enable) v.note = again ? (appsEnKeeps(r) ? APPS_EN_KEEPS_NOTE : APPS_EN_AGAIN_NOTE) : APPS_EN_TRIAL_NOTE;
  // Without a digest the server did not work out whether the approval goes on.
  else if (r.existing === true && r.keeps_approval === false && appsEnStr(r.power_digest) !== "") v.note = APPS_EN_NEW_TRIAL;
  if (enable && appsEnDated(r)) v.term = appsTermField(st.term);
  if (appsEnRunsTrial(st, r)) {
    v.confirmLabel = "Turn on and run a trial";
    v.note = again ? APPS_EN_AGAIN_RUNS_NOTE : APPS_EN_RUNS_NOTE;
  } else if (enable && appsEnDated(r) && !appsEnKeeps(r)) v.note = again ? APPS_EN_AGAIN_TICK_NOTE : APPS_EN_TICK_NOTE;
  v.own = appsEnOwn(st, r);
  // The tick's note stays: it says more, and is as true.
  const unread = appsEnDated(r) && r.power_digest === "";
  if (enable && (v.own.length || unread) && !appsEnUnticked(st, r)) v.note = appsEnKeeps(r) ? APPS_EN_KEEPS_OWN_NOTE : again ? APPS_EN_AGAIN_OWN_NOTE : APPS_EN_OWN_NOTE;
  // The answer can take a while (an AWS sign-in is renewed first): the button itself says that the press was taken.
  if (st.posting) v.confirmLabel = enable ? "Turning on…" : "Confirming…";
  const shown = [];
  v.ack = appsEnAck(st, r, shown);
  // Cut each shown warning out of the summary before it is split: a connection named with the separator would split its own warning.
  let text = appsEnStr(r.summary);
  for (const w of shown) text = text.replace(w, "");
  const segs = text.split(APPS_EN_SEP).map((s) => s.trim()).filter(Boolean);
  v.summary = appsGhTrim(r, segs.map(appsEnCap));
  const targets = appsEnTargets(r);
  v.signs = targets.map((t) => appsSignsLine(t, targets.length > 1));
  v.changed = appsSigningLines(r.signing, targets.length > 1);
  const actions = appsEnArr(r.actions).filter((a) => typeof a === "string" && a !== "");
  if (actions.length) v.actions = "AWS actions: " + actions.join(", ");
  const unmet = appsEnArr(r.unmet).filter((u) => u && appsEnStr(u.text) !== "");
  const labelOf = {};
  for (const s of appsEnArr(r.sources)) {
    if (!s || appsEnStr(s.name) === "") continue;
    labelOf[s.name] = appsEnStr(s.label) || s.name;
    // One that is off for GitHub is among what is missing, in the server's words.
    if (s.on !== true && !unmet.some((u) => u.source === s.name && String(u.kind).startsWith("github"))) v.off.push(labelOf[s.name] + ": off, this project has no AWS connection for it");
  }
  v.unmet = unmet.filter((u) => !appsGhOwn(r, u)).map((u) => appsEnCap(u.text));
  if (appsEnArr(r.sso_connections).length > 0) v.sso = APPS_SSO_NOTE;
  v.picks = Object.keys(st.pickOptions).sort().map((source) => ({
    source, label: "AWS connection for " + (labelOf[source] || source), options: st.pickOptions[source].slice(), value: appsEnStr(st.picks[source]),
  }));
  v.params = appsEnParamFields(st, r);
  return v;
}

// --- the Library's way in: the projects the app fits ------------------------------------------------------------------------------------

// APPS_EN_FIT_MAX: how many "Turn on in <project>" links an app row shows; the rest are a count.
const APPS_EN_FIT_MAX = 3;

// appsEnFit: what the Library offers for an app. catalogApp is a GET /api/apps entry: its fits are the projects where the app's needs can
// be met (the server's resolver, preview's, with no pick). onIn: the projects it is on. conns: the Credentials AWS connections (/api/meta
// aws_connections). turnOn: the projects it fits and is not on yet (APPS_EN_FIT_MAX at most, more: how many are left out); create: no
// project fits and it is on nowhere, so "Create a project for this app", with conn the one connection that could serve an app that reads
// AWS ("" for none or several: the person adds one on the project page).
function appsEnFit(catalogApp, onIn, conns) {
  const out = { create: false, turnOn: [], more: 0, conn: "" };
  const a = catalogApp && typeof catalogApp === "object" ? catalogApp : null;
  if (!a) return out;
  const on = appsEnArr(onIn);
  const fits = appsEnArr(a.fits).filter((n) => typeof n === "string" && n !== "");
  const free = fits.filter((n) => !on.includes(n));
  out.turnOn = free.slice(0, APPS_EN_FIT_MAX);
  out.more = free.length - out.turnOn.length;
  if (fits.length > 0 || on.length > 0) return out;
  out.create = true;
  const readsAWS = appsEnArr(a.sources).some((s) => s && appsEnArr(s.aws_actions).length > 0);
  const usable = appsEnArr(conns).filter((c) => c && appsEnStr(c.name) !== "" && (appsEnStr(c.mode) === "" || c.mode === "sso_direct"));
  if (readsAWS && usable.length === 1) out.conn = usable[0].name;
  return out;
}

// appsEnSeed: what the New project page starts with for the app (pfv-new.js pfvNew's seed).
function appsEnSeed(app, conn) {
  return {
    name: app, aws_connections: conn ? [conn] : [],
    note: "For the app " + app + (conn ? ", with the AWS connection " + conn : "") + ".",
  };
}

if (typeof module !== "undefined" && module.exports) {
  // Under node these are appsmodel.js's and appsgithub.js's (the page reads them bare).
  if (typeof APPS_SSO_NOTE === "undefined") {
    const { APPS_SSO_NOTE, appsTermField, appsIsTerm, appsWaitNew, appsSignsLine, appsSigningLines, appsOwnTroubles } = require("./appsmodel.js");
    Object.assign(globalThis, { APPS_SSO_NOTE, appsTermField, appsIsTerm, appsWaitNew, appsSignsLine, appsSigningLines, appsOwnTroubles });
  }
  if (typeof appsSkillsPicked === "undefined") {
    const { appsSkillsPicked, APPS_SKILLS_PICK } = require("./appsskills.js");
    Object.assign(globalThis, { appsSkillsPicked, APPS_SKILLS_PICK });
  }
  if (typeof appsGhNew === "undefined") {
    const { appsGhNew, appsGhBlocked, appsGhTrim, appsGhOwn } = require("./appsgithub.js");
    Object.assign(globalThis, { appsGhNew, appsGhBlocked, appsGhTrim, appsGhOwn });
  }
  module.exports = {
    appsEnNew, appsEnAsk, appsEnTake, appsEnFail, appsEnReady, appsEnConfirmBody, appsEnView, appsEnTick, appsEnPick, appsEnParam,
    appsEnParamValues, appsEnFit, appsEnSeed, appsEnStale, appsEnWarnText, appsEnTerm, appsEnResult,
    APPS_EN_READING, APPS_EN_FAILED, APPS_EN_TRIAL_NOTE, APPS_EN_KEEPS_NOTE, APPS_EN_AGAIN_NOTE, APPS_EN_NEW_TRIAL, APPS_EN_RISK, APPS_EN_CREDS_FIRST,
  };
}
