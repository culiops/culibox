"use strict";

// New session, filled in for a past conversation and partly locked (desktop only). It opens when a resume needs a look first: the
// server's form says how the conversation was started, and here the person sees it, may change the name and the options, and starts.
//
// globalThis.spawnResume is the state of that form, null for a plain New session. Everything that must not change is read from it and
// never from a control: the folder (getCwd, spawnCwdFor), the tier (spawnWhere, spawnCurrentTier), the account (paintSpawnAccount) and
// a locked project (spawnResumeHold). So a late answer that repaints the form, a shared draft or a key press finds nothing to move, and
// the request does not carry the folder, the tier or the account at all: the server has its own record of them.
//
// The title and the form's words come from the server, some of them from files a box can write: text nodes only.
// Classic script: names are spawnResume-prefixed page globals. app.js, spawnform.js, spawnpanel.js, tierpick.js, wspicker.js and
// shell.js are page globals, read when a function runs.

const SPAWN_RESUME_TIED = "The conversation is tied to this.";
const SPAWN_RESUME_PICK = "Pick the project it ran in";

// --- pure ------------------------------------------------------------------------------------------------------

// spawnResumeState: the state from openSpawnDialog's {place, id, title, reason, form}. form is what GET /api/past-sessions/item gives:
// {agent, agent_locked, cwd, runtime, clone, account, options, replyable?, name, reason}. A project that is not locked is the person's to
// pick, so it starts empty. edits: the options the person changed here, over the form's. replies: as recorded, then as the person ticks
// it; null: not known, so the project's default.
function spawnResumeState(r) {
  const text = (v) => (typeof v === "string" ? v : "");
  const f = (r && r.form) || {};
  const host = f.runtime === "host";
  const locked = f.agent_locked === true;
  return {
    place: r.place, id: r.id, title: text(r.title), reason: text(r.reason) || text(f.reason),
    locked, agent: locked ? text(f.agent) : "",
    cwd: text(f.cwd), account: text(f.account), where: { runtime: host ? "host" : "box", clone: !host && !!f.clone },
    name: text(f.name), options: Object.assign({}, f.options), edits: {}, replies: typeof f.replyable === "boolean" ? f.replyable : null,
  };
}

// spawnResumePayload: the body of POST /api/past-sessions/resume. f: spawnPayload's fields, and this form's state in f.resume.
// The folder, the tier, the account and a locked project are never in it. replyable only for a project that shows the box; the two Host
// fields only when they say something.
function spawnResumePayload(f) {
  const form = { name: String(f.name || "").trim(), options: f.options || {} };
  if (!f.resume.locked) form.agent = f.agent;
  if (repliesFieldVisible(f.profile)) form.replyable = !!f.replyable;
  if (f.hostDropsBindings === true) form.host_drops_bindings = true;
  if (Array.isArray(f.hostOwnLogin)) form.host_own_login = [...f.hostOwnLogin];
  return { place: f.resume.place, id: f.resume.id, form };
}

// spawnResumeProfile: the project as renderOptions draws it for this conversation: its options start on the form's values. A value the
// project no longer offers is added to its choices, so it is shown (and sent) as it was. left: what no control can show, as text.
function spawnResumeProfile(p, values) {
  const has = (k) => Object.prototype.hasOwnProperty.call(values, k);
  const opts = Array.isArray(p.options) ? p.options : [];
  const legacy = p.legacy_bypass_key || "";
  const old = opts.find((o) => legacy && o.key === legacy);
  const v = Object.assign({}, values);
  const left = [];
  // The older bypass switch has no control of its own: Permission mode shows it.
  if (old && has(legacy)) {
    if (!v[PERM_MODE_KEY] && v[legacy] !== old.value) {
      if (v[legacy] === true) v[PERM_MODE_KEY] = BYPASS_MODE;
      else if (old.value === true) left.push((old.label || legacy) + " off");
    }
    delete v[legacy];
  }
  const options = opts.map((o) => {
    if (o === old || !Object.prototype.hasOwnProperty.call(v, o.key)) return o;
    const got = v[o.key];
    if (o.type === "bool") return Object.assign({}, o, { value: got === true });
    const value = got === null || got === undefined ? "" : String(got);
    const choices = o.choices || [];
    const add = value !== "" && !choices.includes(value) && !optAllowsCustom(o);
    return Object.assign({}, o, { value }, add ? { choices: [...choices, value] } : {});
  });
  for (const k of Object.keys(v)) {
    if (opts.some((o) => o.key === k) || v[k] === "" || v[k] === false || v[k] === null) continue;
    left.push(k + (v[k] === true ? "" : " " + String(v[k])));
  }
  return { profile: Object.assign({}, p, { options }), left };
}

// spawnResumeMayPick: the projects a conversation without a known project may be continued in: only Host ones have none.
function spawnResumeMayPick(list) {
  return (Array.isArray(list) ? list : []).filter((p) => profResumes(p) && tierHostState(p).ok);
}

// --- the form --------------------------------------------------------------------------------------------------

let spawnResumeHooked = false;

// spawnResumeBegin: the form belongs to this conversation from now on. openSpawnDialog calls it before it fills anything in.
function spawnResumeBegin(r) {
  const rs = spawnResumeState(r);
  rs.was = { agent: $("agent").value, name: $("sess-name").value }; // a plain New session gets them back
  globalThis.spawnResume = rs;
  spawnValuesOf = ""; // the controls hold a plain form's values: none of them is this conversation's
  const dlg = $("spawn-modal");
  // The event is queued: one that runs when the dialog is open again is the old dialog's.
  if (!spawnResumeHooked) dlg.addEventListener("close", () => { if (!dlg.open) spawnResumeEnd(); });
  spawnResumeHooked = true;
  spawnResumeWords("Resume session");
  spawnResumeHead(rs);
  spawnResumeLock(true);
  $("sess-name").value = rs.name;
  $("spawn-prompt").value = ""; // hidden and never sent; the kept first message stays kept (spawnPromptDraft)
  spawnResumeHold();
  spawnWsPicker.close();
  spawnWsPicker.set(rs.cwd);
}

// spawnResumeEnd: the dialog is a plain New session again. Nothing to do when it already is.
function spawnResumeEnd() {
  const rs = globalThis.spawnResume;
  if (!rs) return;
  globalThis.spawnResume = null;
  spawnResumeWords("New session");
  spawnResumeHead(null);
  spawnResumeLock(false);
  $("sess-name").value = rs.was.name;
  const sel = $("agent");
  for (const o of Array.from(sel.options)) if (!profiles.some((p) => p.name === o.value)) o.remove();
  sel.value = rs.was.agent;
  spawnValuesOf = "";
  $("spawn-account").replaceChildren();
  $("spawn-account-row").hidden = true;
  setSpawnCwd("", "");
  spawnWsPicker.showIdleNote();
  renderSpawnPlist();
  paintSpawnChrome();
}

function spawnResumeWords(title) {
  document.querySelector("#spawn-modal .dlg-title").textContent = title;
}

// spawnResumeHead: what it continues, and why it asks.
function spawnResumeHead(rs) {
  const el = $("spawn-resume");
  el.hidden = !rs;
  if (!rs) { el.replaceChildren(); return; }
  const line = document.createElement("div");
  const b = document.createElement("b");
  b.textContent = rs.title;
  line.append(document.createTextNode("Continues: "), b);
  const why = document.createElement("div");
  why.className = "resume-why";
  why.textContent = rs.reason;
  el.replaceChildren(line, ...(rs.reason ? [why] : []));
}

// spawnResumeLock: the folder field takes no text and the account select no pick. The tier cards and the project list draw themselves
// without anything to press (tierResumePick, renderSpawnPlist).
function spawnResumeLock(on) {
  const ws = $("spawn-ws-input"), acct = $("spawn-account");
  ws.readOnly = on;
  acct.disabled = on;
  for (const el of [ws, acct]) {
    if (on) el.setAttribute("aria-describedby", "spawn-ws-note"); // where the one sentence about the lock is
    else el.removeAttribute("aria-describedby");
  }
}

// spawnResumeHold: the select says the project of this conversation, whatever a refetch or a stray change left in it. A locked project
// that is gone stays named (Start then says so); one the person picked and that is gone is empty again.
function spawnResumeHold() {
  const rs = globalThis.spawnResume, sel = $("agent");
  if (rs.agent && !Array.from(sel.options).some((o) => o.value === rs.agent)) {
    if (rs.locked) {
      const o = document.createElement("option");
      o.value = rs.agent;
      o.textContent = rs.agent;
      sel.append(o);
    } else rs.agent = "";
  }
  sel.value = rs.agent;
}

// spawnResumePicked: #agent changed. true: the person picked a project that may be picked. Anything else is put back.
function spawnResumePicked() {
  const rs = globalThis.spawnResume, name = $("agent").value;
  if (!rs.locked && spawnResumeMayPick(profiles).some((p) => p.name === name)) {
    rs.agent = name;
    rs.edits = {}; // they were made for the project before
    rs.replies = null; // nothing is recorded of a conversation without a project
    return true;
  }
  spawnResumeHold();
  renderSpawnPlist();
  return false;
}

// spawnResumeReplies: whether "Allow replies from the sidebar" starts ticked for project p.
function spawnResumeReplies(p) {
  const rs = globalThis.spawnResume;
  return rs && rs.replies !== null ? rs.replies : !!(p && p.replyable);
}

// spawnResumeOptions: the project renderOptions draws. What the person changed in the controls about to be replaced is kept.
function spawnResumeOptions(p) {
  const rs = globalThis.spawnResume;
  if (!p) return p;
  if (p.name === spawnValuesOf) {
    for (const ctrl of $("spawn").querySelectorAll("[data-key]")) {
      if (ctrl.dataset.touched === "1" && !(ctrl.dataset.custom === "1" && optCustomReason(ctrl))) rs.edits[ctrl.dataset.key] = optCtrlValue(ctrl);
    }
  }
  return spawnResumeProfile(p, Object.assign({}, rs.options, rs.edits)).profile;
}

// spawnResumeNote: the line under the options about recorded ones the project does not have any more.
function spawnResumeNote(p) {
  const left = p ? spawnResumeProfile(p, globalThis.spawnResume.options).left : [];
  return left.length ? "Left out, because " + p.name + " no longer has it: " + left.join(", ") + "." : "";
}

// spawnResumeAccount: the account, as the only entry of its select.
function spawnResumeAccount() {
  const rs = globalThis.spawnResume, sel = $("spawn-account");
  const o = document.createElement("option");
  o.value = rs.account;
  o.textContent = acctOptionLabel(rs.account, acctLimitsMap(lastRateLimits)[rs.account], Math.floor(Date.now() / 1000));
  sel.replaceChildren(o);
  sel.value = rs.account;
  $("spawn-account-row").hidden = rs.account === "";
}

// spawnResumeBlock: why Resume waits for something only this form has, "" when it does not.
function spawnResumeBlock() {
  const rs = globalThis.spawnResume;
  if (!rs) return "";
  const p = currentProfile();
  if (!p) return rs.agent ? "The project " + rs.agent + " is gone" : SPAWN_RESUME_PICK;
  if (rs.where.runtime === "box") return metaLoaded && !boxRuntime ? "Boxes are unavailable, and this ran in a box" : "";
  const host = tierHostState(p);
  return host.ok ? "" : host.why.replace(/\.$/, "");
}

// spawnResumeFocus: on what it continues and why, so a key still held from the page does not start it unread; on the projects when one
// must be picked first.
function spawnResumeFocus() {
  const list = $("spawn-plist");
  const pick = globalThis.spawnResume.locked ? null : list.querySelector("#sp-search") || list.querySelector("button.sp-item");
  (pick || $("spawn-resume")).focus();
}

// spawnResumeStarted: the session is there. A dialog that was closed meanwhile, and maybe opened for something else, is not this start's.
function spawnResumeStarted(rs) {
  if (globalThis.spawnResume !== rs) return;
  closeDialog("spawn-modal");
  spawnResumeEnd();
}

// spawnResumeSays: a refusal New session has no step of its own for (the unlock form, Share this folder…, the box's reason).
function spawnResumeSays(e) {
  const own = [spawnRefusedLocked, spawnRefusedNotShared, spawnRefusedRestarting, spawnRefusedUnavailable, spawnRefusedBoxUnavailable];
  return !own.some((is) => is(e.status, e.code));
}

// spawnResumeRefused: a refused or failed start of this conversation (spawnResumeSays). The sentence
// stays in the form; a conversation that is open now is gone to, and one whose agent may still run has a link to its session. The page behind reads its list again: a row is not what it said.
function spawnResumeRefused(rs, e) {
  const no = psRefusal(e);
  if (psUp()) psRead();
  if (no.act === "open") {
    if (globalThis.spawnResume === rs) closeDialog("spawn-modal");
    psGoTo(no.session, rs);
    return;
  }
  // Closed meanwhile, or another New session is in the dialog: it is not that one's error.
  if (globalThis.spawnResume !== rs) { psRefusedToast(no.text, no.session, rs); return; }
  spawnUnavailMsg = no.text;
  spawnShowRefusal(no.text, e.body);
  if (!no.session) return;
  const row = document.createElement("div");
  row.className = "spawn-next";
  row.appendChild(spawnNextButton({ label: PS_LEFT_LINK }, () => { closeDialog("spawn-modal"); psGoTo(no.session, rs); }));
  $("spawn-err").appendChild(row);
}
