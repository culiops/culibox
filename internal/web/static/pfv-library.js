"use strict";

// The project page's Library block (design 2026-12-10 section 5). Read view: the MCP row (what is turned on, with an
// amber count of what cannot load as things stand) and the Skills row; profileview.js builds the rows (pfvLibraryBlock), pflDrawRead
// draws them. Edit: a tick per library entry, MCP servers, Skills, Plugins, Program folders, then Tools, every box's own entries
// (playwright) left out because they are always on. Under a ticked tool the one line of its state, with Install or Show what happened:
// neither waits for Save, as neither leaves the block, and the list is asked for again while a tool installs. Under a ticked folder the
// one line that says why a box would not get it (pflFolderNeed). Under a ticked MCP entry its problem line (librarymodel.js libProblems) with the link that fixes it, and, when the
// entry has two or more candidate tokens (or a saved token that is no longer one), a tick per token to choose which ones the entry uses (#448).
// The editor registers with profilepage.js (pfvRegisterEditor), so this file loads after it; what a save writes is profileedit.js's
// (PFE_MERGE.library).
//
// On a Host project (#485) only skills load. The block always shows profileview.js' PFV_LIB_HOST_RISK; every other group is headed
// "box sessions only", its ticks can't be newly taken, and one that is on stays on until the user unticks it, with no problem line,
// token tick or Install under it.
//
// Values of the editor (rec.values): { picks: [{kind, name, tokens?}] }, the project's library list as it would be saved. A tick adds a
// pick with no tokens (a choice is made, never guessed: libProblems says "Choose which ones it uses." until it is, and the page never
// ticks a token by itself), an untick takes the pick and its tokens away.
//
// The links: "Add access" opens the Access block's picker, "Add to Websites" opens Access with the host in a new row. Only one block
// can hold changes, so while this one has unsaved ticks both are shown disabled with the reason (PFL_SAVE_FIRST), the page's pattern for
// a control that cannot act yet (credentials.js setDisabledReason: aria-disabled and a title, never [disabled]). After Save they work.
//
// Every top-level name here starts with pfl/PFL_ (the page scripts share one scope). Classic script: profilepage.js's helpers (pfvMk,
// pfvReg, pfvSelect, pfvDrawLink, pfvChanged, pfvEditDirty, ...), profileview.js's (pfvLibPicks, pfvLibDraft), librarymodel.js's
// (libRowsFor, libProblems, libTokenGroup, libTokenNext, libTokenOff, LIB_TOKEN_LABEL), libraryfolders.js's (LIBF_KIND, the folder words),
// librarytools.js's (LIBT_KIND, the install, the log and the pace of asking) and librarypage.js's libState are read at call time, by
// bare name.

// Every [Qn] word lives in one const (rule R12). Q10: the reason a link waits while the block has unsaved ticks.
const PFL_SAVE_FIRST = "Save or discard the library change first";
const PFL_MCP_GROUP = "MCP servers";
const PFL_SKILL_GROUP = "Skills";
// #485: a group's label on Host, and why one of its ticks can't be taken there.
const PFL_GROUP_BOX_ONLY = (title) => title + " (" + PFV_LIB_BOX_SESSIONS + ")";
const PFL_BOX_ONLY_REASON = "Box sessions only";
// P1: the third group, after Skills.
const PFL_PLUGIN_GROUP = "Plugins";
// The most folders one project may turn on: config.MaxLibraryFolders (a test holds the two together).
const PFL_MAX_FOLDERS = 8;
// The server's words for a folder pick that overlaps a folder the project can read (folderReadableText): the page knows that refusal
// by them.
const PFL_OVERLAP = /^The [^]+ overlaps [^]+, which this project can read\. Remove one of them\.$/;
// Q11: the footer line. A library change reaches new sessions only.
const PFL_NOTE = "A library change reaches new sessions only.";
const PFL_LOADING = "Loading the library…";
// The Library tab's words for a failed load (librarypage.js loadLibrary), here when the editor has no entries to draw.
const PFL_LOAD_FAIL = (msg) => "Could not load the library: " + msg;
// A pick whose entry the library does not list: drawn ticked with this line so the user can untick it. It is never dropped for the user.
const PFL_NOT_IN_LIBRARY = "Not in the library.";
// A failed ask is tried again by a draw only after this long (opening the editor always asks): a redraw that shows the failure must not ask again.
const PFL_RETRY_MS = 10000;

// The library's entries, for a project page that loads before the Library tab was ever opened: asked for (GET /api/library) on the first
// draw and again every time the Library editor opens (another browser may have added an entry since), kept here, and used in place of
// the Library tab's own list (libState, librarypage.js) once there is one. A failed ask keeps the list it has and remembers its words
// (pflErr) for the editor; automatic asks wait PFL_RETRY_MS after a failure.
let pflAsk = null;
let pflCache = [];
// pflLoaded: an answer came, however short. The cache guard keys on this, not on the list's length: a library that loaded empty
// would otherwise be asked for again by every draw, and each answer redraws.
let pflLoaded = false;
let pflErr = "";
let pflFailedAt = 0;

function pflEntries() {
  if (pflCache.length) return pflCache;
  return typeof libState !== "undefined" && libState && Array.isArray(libState.entries) ? libState.entries : [];
}

// pflLoad: ask for the entries. force: the editor opened, ask even if there is a list. Else only when there is none and the last ask did
// not fail just now. quiet: the poll's ask (pflWatch): an open form is drawn again only when the list changed, so a click is not lost.
// It returns the ask in flight (resolved once the answer was taken in and pflLanded ran), or null when nothing was asked: the phone
// editor (app.js renderLibPicker) draws its own rows when it settles.
function pflLoad(force, quiet) {
  if (pflAsk) return pflAsk;
  if (typeof api !== "function") return null;
  if (!force && (pflLoaded || pflEntries().length || (pflFailedAt && Date.now() - pflFailedAt < PFL_RETRY_MS))) return null;
  const before = quiet ? JSON.stringify(pflEntries()) : "";
  const same = () => quiet === true && JSON.stringify(pflEntries()) === before;
  pflAsk = api("/api/library", typeof LIBT_ASK_MS === "number" ? { timeoutMs: LIBT_ASK_MS } : undefined).then((v) => {
    pflAsk = null;
    pflCache = v && Array.isArray(v.entries) ? v.entries.filter((e) => e && typeof e === "object") : [];
    pflLoaded = true;
    pflErr = "";
    pflFailedAt = 0;
    pflAnswered();
    pflLanded(same());
  }, (e) => {
    pflAsk = null;
    if (quiet && e && e.status === 401) return; // signed out: the poll ends, as the Library tab's does (libtRefresh)
    pflErr = e && e.message ? String(e.message) : "";
    pflFailedAt = Date.now();
    if (typeof libtSlower === "function") pflPollMs = libtSlower(pflPollMs || LIBT_POLL_MS);
    pflLanded(same());
  });
  return pflAsk;
}

// pflAdopt: the Library tab read the list (librarytools.js). A list kept here is older, and would still miss a tool installed there.
function pflAdopt(entries) {
  const waiting = pflPollTimer !== null;
  pflAnswered();
  if (pflLoaded && Array.isArray(entries)) {
    const before = JSON.stringify(pflCache);
    pflCache = entries.filter((e) => e && typeof e === "object");
    if (JSON.stringify(pflCache) !== before) pflLanded(false);
  }
  // A project page that was never opened asks for nothing: the tab's own look at the list is enough.
  if (waiting || pflLoaded) pflWatch();
}

// pflShown: the page shows a project again. A tool the box VM lacked may have it now (Apply, in Settings > VM folders), and only a new
// list says so.
function pflShown() {
  if (pflEntries().some((e) => e && e.kind === "tool" && e.tool && e.tool.not_shared === true)) pflReask(true);
}

// pflReask: the list as it is from now on: an answer already on its way was asked too early to count.
function pflReask(quiet) {
  return pflAsk ? pflAsk.then(() => pflReask(quiet)) : pflLoad(true, quiet);
}

// The list while a tool installs, at the Library tab's pace (librarytools.js libtWatch): further apart while CuliBox does not answer.
let pflPollTimer = null;
let pflPollMs = 0; // 0: the usual wait

// pflAnswered: the list was read, so a long wait that was set while it could not be is over (librarytools.js libtAnswered).
function pflAnswered() {
  if (!pflPollMs) return;
  pflPollMs = 0;
  if (pflPollTimer !== null) clearTimeout(pflPollTimer);
  pflPollTimer = null;
}

function pflWatch() {
  if (pflPollTimer !== null || typeof libtState !== "function") return;
  if (!pflEntries().some((e) => e && e.kind === "tool" && libtState(libtTool(e)) === "installing")) return;
  pflPollTimer = setTimeout(() => {
    pflPollTimer = null;
    // The Library tab is already asking, and hands each answer to a page that has a list of its own (libtShare, pflAdopt): one of the two
    // asks. A page that never asked takes no answer from the tab, so it asks itself.
    if (!pflLoaded || typeof libtTimer === "undefined" || libtTimer === null) pflReask(true);
  }, pflPollMs || LIBT_POLL_MS);
}

// pflLanded: an answer arrived (or failed). An open Library form is drawn again (it keeps focus where it was); else the page is, if it
// changed. same: the poll brought nothing new. The phone's editor (app.js libPhoneRefresh) keeps its rows and words them again.
function pflLanded(same) {
  pflWatch();
  if (typeof libPhoneRefresh === "function") libPhoneRefresh();
  if (same || typeof pfvState === "undefined") return;
  const rec = pfvState.edits.library;
  if (rec && rec.nodes) {
    pfvRedrawForm(rec, true);
    pfvPaint();
    return;
  }
  pfvRefresh();
}

// pflInput: what pfvReadView reads for the block (profilepage.js pfvInputs): the entries and the tokens' meta. JSON-able: pfvKey stringifies it.
function pflInput() {
  pflLoad(false);
  pflWatch();
  const tokens = typeof stEntries !== "undefined" && Array.isArray(stEntries) ? stEntries : [];
  return { entries: pflEntries(), tokens: tokens.filter((t) => t && typeof t === "object").map((t) => ({ name: t.name, provider: t.provider, label: t.label, prod: t.prod === true, hosts: t.hosts })) };
}

// pflRisk: the line a Host project's block always shows (#485).
const pflRisk = () => pfvMk("p", "pfv-hint lib-risk", PFV_LIB_HOST_RISK);

// pflDrawRead: the read view's body: a row per kind (MCP, Skills, Plugins), the amber count under the MCP names (a plugin's under its own);
// with nothing on, the one line. On Host the risk line is first, and a row of another kind than Skills says it is for box sessions.
function pflDrawRead(b, known) {
  if (!b.rows.length) {
    const body = pfvDrawBody(b, known);
    if (b.risk) body.replaceChildren(pflRisk(), ...body.children);
    return body;
  }
  const body = pfvMk("div", "pfv-body");
  if (b.risk) body.append(pflRisk());
  const rows = pfvMk("div", "pfv-arows");
  for (const r of b.rows) {
    const row = pfvMk("div", "pfv-arow");
    const vals = pfvMk("div", "pfv-av");
    vals.append(pfvMk("p", "pfv-aval", r.line));
    if (r.note) vals.append(pfvMk("p", "pfv-hint lib-only", r.note));
    if (r.attn) vals.append(pfvMk("p", "lib-attn", r.attn));
    row.append(pfvMk("span", "pfv-ak", r.kind), vals);
    rows.append(row);
  }
  body.append(rows);
  return body;
}

// --- the editor --------------------------------------------------------------------------------------------------------

function pflValues(c) {
  // The editor opens: the library may have changed since it was read. The form draws what it has and again when the answer lands.
  pflLoad(true);
  pflToolErrs.clear();
  return { picks: pfvLibPicks(c.doc.library) };
}

const pflPickOf = (rec, e) => rec.values.picks.find((p) => p.kind === e.kind && p.name === e.name) || null;

// pflBoxOnly: nothing of this entry loads in the sessions the project opens on (#485: on Host only skills do).
const pflBoxOnly = (c, e) => c.tier === "host" && e.kind !== "skill";
const pflStored = (c, e) => pfvLibPicks(c.doc.library).find((q) => q.kind === e.kind && q.name === e.name) || null;

// pflTick: tick or untick an entry. A new pick has no tokens; `was` is a stored pick that goes back on as it was (Host, where its
// tokens can't be chosen again).
function pflTick(rec, e, on, was) {
  const rest = rec.values.picks.filter((p) => !(p.kind === e.kind && p.name === e.name));
  rec.values.picks = on ? rest.concat([was || { kind: e.kind, name: e.name }]) : rest;
  // A folder tick is what fixes "too many" and an overlap (pflRefusal), so those refusals are stale now, the overlap's index too.
  if (e.kind === "folder") rec.ferrs = rec.ferrs.filter((x) => x.field !== "library" && !PFL_OVERLAP.test(x.text));
}

// pflWait: a link that leaves the form waits, with the reason, while the block holds a change that is not saved.
function pflWait(b, off) {
  const go = b.onclick;
  setDisabledReason(b, off, PFL_SAVE_FIRST, true);
  b.onclick = (e) => { if (b.getAttribute("aria-disabled") !== "true") go(e); };
}

// pflLink: a button.pfv-link that fixes a problem, or, while the block has unsaved ticks, waits with its reason.
function pflLink(label, off, go) {
  const b = pfvDrawLink(label);
  b.onclick = () => go();
  pflWait(b, off);
  return b;
}

// pflAction: what a problem's link does. A tool's (Install, Show what happened) stays in the block, so it never waits.
// credential: Access with its picker open, or (an entry that needs a token: it names the host)
// the Credentials tab at the tokens, where the page itself asks before it leaves unsaved changes (openSettings), so this link never waits.
// not_allowed: Access with the host in a new row.
// An entry with a token recipe (e.token_form) makes the picker's "New service token" item open that entry's form, so the token it
// makes always matches the entry: the entry rides on the Access block's edit (rec.ui.tokenEntry), which the drawer reads and the
// block's close drops. The made token is bound to the project like any other and is not ticked in the entry's choice.
function pflAction(p, off, e, rec) {
  // A tool's own line has an action; a server's line about its tool has none.
  if ((p.code === "tool_missing" || p.code === "tool_failed") && p.action) {
    const install = p.code === "tool_missing";
    const b = pfvDrawLink(p.action, "", install ? "Install " + e.name : "Show what happened to " + e.name);
    // A redraw while the log is open makes a new link, or none: then the tool's tick keeps the focus.
    const again = () => rec.fields["library:toolact:" + e.name] || rec.fields["library:" + e.kind + ":" + e.name];
    b.onclick = () => (install ? pflInstall(rec, e, b) : libtShowLog(e, b, again));
    return pfvReg(rec, "library:toolact:" + e.name, b);
  }
  if (p.code === "vm_not_shared") return vmShareLinkFor("", "", "settings", { label: LIBF_OPEN_VM, cls: "vm-share-link vm-inline" });
  if (p.code === "credential" && p.host) {
    const b = pfvDrawLink(p.action);
    b.onclick = () => { openSettings("creds", "tokens"); };
    return b;
  }
  if (p.code === "credential") {
    return pflLink(p.action, off, () => {
      if (pfvOpenAdd("access") === false) return;
      const rec = pfvState.edits.access;
      if (rec && rec.ui && e && e.token_form) rec.ui.tokenEntry = { name: e.name, form: e.token_form };
    });
  }
  if (p.code === "not_allowed") return pflLink(p.action, off, () => { pfvAllowHost(pfvState.name, p.host); });
  return null;
}

// pflTokenTicks: the choice of tokens under a tick: the label "Tokens" (LIB_TOKEN_LABEL) and a tick per row of the group (librarymodel.js
// libTokenGroup, which the phone editor draws too): the candidates in their order and then the saved names that are no longer candidates
// (ticked, each with its amber line, so unticking ends the problem). The choice is whatever is ticked after a change (libTokenNext); a
// stdio entry with nothing ticked saves no choice. A bearer entry always has a token, so its last tick is disabled with the reason (an
// empty choice would save nothing, which means the default); once LIB_MAX_TOKENS are ticked every unticked box is disabled with its own
// (libTokenOff).
// hadChoice: the stored project had tokens saved for this pick.
function pflTokenTicks(rec, e, pick, g, prod, hadChoice) {
  const wrap = pfvMk("div", "lib-tok");
  wrap.append(pfvMk("span", "lib-tok-l", LIB_TOKEN_LABEL));
  const list = pfvMk("div", "lib-tok-list");
  list.setAttribute("role", "group");
  list.setAttribute("aria-label", LIB_TOKEN_LABEL + " for " + e.name);
  for (const n of g.rows) {
    const key = "library:token:" + e.name + ":" + n;
    const item = pfvMk("div", "lib-tokrow");
    const lab = pfvMk("label", "pfv-check");
    const cb = pfvMk("input");
    cb.type = "checkbox";
    cb.checked = g.on.includes(n);
    const why = libTokenOff(g, n);
    setDisabledReason(cb, why !== "", why, true);
    cb.onchange = () => {
      // aria-disabled does not stop a browser from toggling the box: the last bearer tick, or a box past the cap, goes back.
      if (cb.getAttribute("aria-disabled") === "true") { cb.checked = g.on.includes(n); return; }
      const next = libTokenNext(e, g, n, cb.checked, hadChoice);
      if (next) pick.tokens = next;
      else delete pick.tokens;
      pfvChanged(rec, key);
    };
    pfvReg(rec, key, cb);
    const t = pfvMk("span", "pfv-check-t");
    t.append(pfvMk("span", "pfv-mono", n));
    if (prod.has(n)) t.append(pfvMk("span", "chip chip-prod lib-chip", "PROD"));
    lab.append(cb, t);
    item.append(lab);
    const line = g.stale.find((p) => p.token === n);
    if (line) item.append(pfvMk("span", "lib-need", line.text));
    list.append(item);
  }
  wrap.append(list);
  return wrap;
}

// pflFolderLine: why a box would not get this folder, "" for no reason: it is gone from this machine, or (a Mac) the box VM cannot read it.
// vm: the box VM's state for its path (vmfolders.js vmrpCheck), undefined where there is none or it is not known yet. This is the phone
// editor's line (app.js syncLibBlock): the desktop's sentences (pflFolderNeed), which name no folder, without the link.
function pflFolderLine(e, vm) {
  if (e.programs < 0) return LIBF_NOT_ON_MACHINE;
  return vm === "pending" ? LIBF_PENDING : vm === "not_shared" ? LIBF_NOT_SHARED : "";
}

// pflFolderNeed: the desktop's line under a ticked folder. On a Mac the box VM is asked, and the line is the Library row's (libraryfolders.js
// libfShareLines): not shared, with the way to share it, or listed and not applied yet, with the way to the list. It names no folder:
// the tick above does.
function pflFolderNeed(ent, e, off) {
  const say = (text, link) => {
    const line = pfvMk("span", "lib-need", text);
    if (link) {
      pflWait(link, off);
      line.append(" ", link);
    }
    ent.append(line);
  };
  if (e.programs < 0) return say(pflFolderLine(e));
  if (typeof vmrpCheck !== "function") return;
  vmrpCheck(e.path).then((vm) => {
    if (!vm || (vm.state !== "not_shared" && vm.state !== "pending")) return;
    if (vm.state === "pending") say(LIBF_PENDING, vmShareLinkFor("", "", "settings", { label: LIBF_OPEN_VM }));
    else say(LIBF_NOT_SHARED, vmShareLinkFor(e.path, "ro", "settings"));
  });
}

// pflFolderRow: a folder's words beside its tick: its whole path, in mono, with what hides or turns text drawn as markers.
function pflFolderRow(r) {
  const path = typeof libpShowHidden === "function" ? libpShowHidden(r.path) : r.path;
  return { sub: path, subMono: true, chip: "" };
}

// The words of an Install the server refused, by the tool's name, until it is tried again or the editor is opened again.
const pflToolErrs = new Map();

// pflInstall: one step where the user is. The ticks are the editor's and stay; nothing is saved.
async function pflInstall(rec, e, btn) {
  pflToolErrs.delete(e.name);
  try {
    await withPending(btn, LIBT_INSTALLING, () => api(libtPath(e.name, "install"), { method: "POST" }));
  } catch (err) {
    pflToolErrs.set(e.name, err && err.message ? String(err.message) : "");
  }
  // The link goes once the install runs: focus stays by the tool, on its tick. After a refusal it is on the link, to try again. Not when
  // the user moved on.
  const to = (pflToolErrs.has(e.name) && rec.fields["library:toolact:" + e.name]) || rec.fields["library:tool:" + e.name];
  const at = document.activeElement;
  if (to && (!at || at === btn || at === document.body)) to.focus();
  await pflReask();
}

// pflToolNeed: the line under a ticked tool: why a box would not get it, with the one action that helps.
function pflToolNeed(rec, ent, e) {
  const say = (text, cls) => {
    const line = pfvMk("span", cls ? "lib-need " + cls : "lib-need", libpShowHidden(text));
    ent.append(line);
    return line;
  };
  const need = libProblems(e, {}, [])[0];
  if (!need) return;
  const line = say(need.text, need.muted ? "lib-busy" : "");
  const link = pflAction(need, false, e, rec);
  if (link) line.append(" ", link);
  const err = need.code === "tool_missing" ? pflToolErrs.get(e.name) : "";
  if (err) say(err);
}

// pflEntry: one entry: its tick, its words, and, when ticked, what stops it from loading and the choice of token. A plugin has the problem
// lines (the Websites line of each remote server's host, with its link) and no token ticks.
function pflEntry(rec, c, e, row, off) {
  const key = "library:" + e.kind + ":" + e.name;
  const pick = pflPickOf(rec, e);
  const ent = pfvMk("div", "lib-ent");
  const lab = pfvMk("label", "pfv-check");
  const cb = pfvMk("input");
  cb.type = "checkbox";
  cb.checked = pick !== null;
  const boxOnly = pflBoxOnly(c, e);
  const was = boxOnly ? pflStored(c, e) : null;
  // Newly ticking is what Host refuses: one that is on, or stored, can be unticked and ticked again.
  const closed = boxOnly && pick === null && was === null;
  if (closed) {
    setDisabledReason(cb, true, PFL_BOX_ONLY_REASON, true);
    lab.classList.add("pfv-off");
  }
  cb.onchange = () => {
    // aria-disabled does not stop a browser from toggling the box: it goes back.
    if (closed) { cb.checked = false; return; }
    pflTick(rec, e, cb.checked, was);
    pfvChanged(rec, key);
  };
  pfvReg(rec, key, cb);
  const t = pfvMk("span", "pfv-check-t");
  t.append(pfvMk("span", "pfv-nm", e.name));
  if (row.sub !== "" || row.chip !== "") {
    const d = pfvMk("span", "pfv-check-d");
    if (row.sub !== "") d.append(row.subMono ? pfvMk("span", "pfv-mono", row.sub) : row.sub);
    if (row.chip !== "") d.append(pfvMk("span", "chip chip-needs lib-chip", row.chip));
    t.append(d);
  }
  lab.append(cb, t);
  ent.append(lab);
  if (boxOnly) return ent;
  if (pick !== null && e.kind === "folder") pflFolderNeed(ent, e, off);
  if (pick !== null && e.kind === "tool") pflToolNeed(rec, ent, e);
  if (pick === null || (e.kind !== "mcp" && e.kind !== "plugin")) return ent;
  const meta = typeof stEntries !== "undefined" && Array.isArray(stEntries) ? stEntries : [];
  const saved = Array.isArray(pick.tokens) ? pick.tokens : [];
  const draft = pfvLibDraft(c.view, c.doc, saved);
  const problems = libProblems(e, draft, meta, pflEntries());
  // A stale token's line (and a left-out token's, #460) sits by its own tick (pflTokenTicks); the rest are drawn here.
  for (const p of problems.filter((q) => q.code !== "token_stale" && !(q.code === "token_kind" && q.token))) {
    const line = pfvMk("span", p.muted ? "lib-need lib-busy" : "lib-need");
    // The text of a problem with a host ends with the link's own word ("Add a token for <host> in Credentials", or with the token's name
    // when its entry is gone): drawn once, as the link.
    const ends = p.code === "credential" && !!p.host;
    line.append(ends ? (p.token ? LIB_ADD_NAMED_TOKEN_LEAD(p.token, p.host) : LIB_ADD_TOKEN_LEAD(p.host)) : p.text);
    const link = pflAction(p, off, e);
    if (link) {
      if (!ends) line.append(" ");
      line.append(link);
    }
    ent.append(line);
  }
  // The ticks: two or more candidates, or a saved token that is no longer one (to choose again). One candidate and nothing stale: nothing to choose.
  const g = libTokenGroup(e, draft, meta);
  if (!g) return ent;
  const prod = new Set(meta.filter((t) => t && t.prod === true).map((t) => t.name));
  const stored = pfvLibPicks(c.doc.library).find((q) => q.kind === e.kind && q.name === e.name);
  ent.append(pflTokenTicks(rec, e, pick, g, prod, !!(stored && stored.tokens)));
  return ent;
}

// pflGone: a pick of this kind whose entry the library does not list, as a row: ticked, its name, the amber line, no link.
function pflGone(rec, p) {
  const key = "library:" + p.kind + ":" + p.name;
  const ent = pfvMk("div", "lib-ent");
  const lab = pfvMk("label", "pfv-check");
  const cb = pfvMk("input");
  cb.type = "checkbox";
  cb.checked = true;
  cb.onchange = () => { pflTick(rec, p, false); pfvChanged(rec, key); };
  pfvReg(rec, key, cb);
  const t = pfvMk("span", "pfv-check-t");
  t.append(pfvMk("span", "pfv-nm", p.name));
  lab.append(cb, t);
  ent.append(lab, pfvMk("span", "lib-need", PFL_NOT_IN_LIBRARY));
  return ent;
}

// pflGroup: a group label and its list of entries, then the picks of the kind the library lacks.
function pflGroup(rec, c, kind, title, entries, off) {
  const list = entries.filter((e) => e.kind === kind);
  const gone = rec.values.picks.filter((p) => p.kind === kind && !pflEntries().some((e) => e && e.kind === kind && e.name === p.name));
  if (!list.length && !gone.length) return [];
  // A tool's row is the Library table's: only its line under the name is a tick's (its state is the line under a ticked one).
  const words = { folder: pflFolderRow, tool: (r) => ({ sub: libpShowHidden(r.sub), subMono: false, chip: "" }) };
  const rows = new Map(libRowsFor(list, kind).map((r) => [r.name, words[kind] ? words[kind](r) : r]));
  const out = pfvMk("div", "lib-list");
  out.append(...list.filter((e) => rows.has(e.name)).map((e) => pflEntry(rec, c, e, rows.get(e.name), off)), ...gone.map((p) => pflGone(rec, p)));
  return [pfvMk("p", "lib-grp", c.tier === "host" && kind !== "skill" ? PFL_GROUP_BOX_ONLY(title) : title), out];
}

// pflRefusal: a refusal that a folder tick fixes is said under the folders, with the focus on a ticked one: more folders than a
// project may turn on, or one that overlaps a folder the project can read. The words are in sight there; at the top of a long block
// they are not. The Tools group follows the line, with the gap between groups (desktop.css). Another refusal of the library stays
// where the page puts it.
function pflRefusal(rec, c) {
  const ticked = Object.keys(rec.fields).filter((k) => k.startsWith("library:folder:") && rec.fields[k].checked);
  const err = rec.ferrs.find((x) => PFL_OVERLAP.test(x.text) || (x.field === "library" && ticked.length > PFL_MAX_FOLDERS));
  if (!err || !ticked.length) return [];
  // The server names a pick by its place in the list it counted: the one that was sent (sorted), or else the stored one.
  const at = /^library\[(\d+)\]$/.exec(err.field);
  const pick = at ? pfcCounted(rec, c, "library", pfvSortPicks(rec.values.picks))[at[1]] : null;
  const named = pick ? "library:" + pick.kind + ":" + pick.name : "";
  rec.consumed.add(err.field);
  const words = pfvMk("p", "pfv-ferr", libpShowHidden(err.text));
  pfvBad(rec, rec.fields[ticked.includes(named) ? named : ticked[ticked.length - 1]], words);
  return [words];
}

function pflDraw(rec, c) {
  const all = pflEntries();
  const risk = c.tier === "host" ? [pflRisk()] : [];
  if (!all.length) return [...risk, pflErr ? pfvMk("p", "pfv-ferr", PFL_LOAD_FAIL(pflErr)) : pfvMk("p", "pfv-hint", PFL_LOADING)];
  const entries = all.filter((e) => e && typeof e === "object" && e.every_box !== true && typeof e.name === "string");
  pflWatch();
  // Links wait while this block holds a change (decided here, at each draw: a tick redraws the form).
  const off = pfvEditDirty(rec);
  return [...risk, ...pflGroup(rec, c, "mcp", PFL_MCP_GROUP, entries, off), ...pflGroup(rec, c, "skill", PFL_SKILL_GROUP, entries, off), ...pflGroup(rec, c, "plugin", PFL_PLUGIN_GROUP, entries, off),
    ...pflGroup(rec, c, "folder", LIBF_KIND, entries, off), ...pflRefusal(rec, c), ...pflGroup(rec, c, "tool", LIBT_KIND, entries, off)];
}

// pflMountsChanged: the folders, tools, or servers that run from a tool, turned on differ from the stored project's. Each is a mount (such
// a server mounts its tool), so the next session needs a new box.
function pflMountsChanged(rec, c) {
  const fromTool = new Set(pflEntries().filter((e) => e && e.kind === "mcp" && e.source && e.source.type === "tool").map((e) => e.name));
  const mounts = (p) => p.kind === "folder" || p.kind === "tool" || (p.kind === "mcp" && fromTool.has(p.name));
  const names = (picks) => picks.filter(mounts).map((p) => p.kind + " " + p.name).sort().join("\n");
  return names(rec.values.picks) !== names(pfvLibPicks(c.doc.library));
}

// pflMerge: the values pfvMergeBlock is given: every pick the user did not untick, each with its tokens (copied: the editor keeps its own). A pick the library lacks is not
// dropped here (the list may be stale); it is drawn ticked (pflGone) and the user unticks it.
function pflMerge(rec) {
  return { library: rec.values.picks.map((p) => (p.tokens ? Object.assign({}, p, { tokens: p.tokens.slice() }) : Object.assign({}, p))) };
}

pfvRegisterEditor("library", {
  values: pflValues, draw: pflDraw, merge: pflMerge,
  // A kept edit comes back without pflValues: the library list is asked for again, as when the editor opens.
  restored: () => { pflLoad(true); },
  // The order of the picks is not a change.
  settled: (v) => ({ picks: pfvSortPicks(v.picks) }),
  // true: the page's own new-box line. A Host session mounts nothing.
  note: (rec, c) => (c.tier !== "host" && pflMountsChanged(rec, c) ? true : PFL_NOTE),
});
