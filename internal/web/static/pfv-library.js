"use strict";

// The project page's Library block (design 2026-12-10 section 5, mocks D3a and D3b). Read view: the MCP row (what is turned on, with an
// amber count of what cannot load as things stand) and the Skills row; profileview.js builds the rows (pfvLibraryBlock), pflDrawRead
// draws them. Edit: a tick per library entry, MCP servers then Skills, every box's own entries (playwright) left out because they are
// always on. Under a ticked MCP entry its problem line (librarymodel.js libProblems) with the link that fixes it, and, when the project
// binds more than one token of the entry's provider, a select to choose which one the entry uses (design 6.4). The editor registers with
// profilepage.js (pfvRegisterEditor), so this file loads after it; what a save writes is profileedit.js's (PFE_MERGE.library).
//
// Values of the editor (rec.values): { picks: [{kind, name, token?}] }, the project's library list as it would be saved. A tick adds a
// pick with no token (a choice is made, never guessed: libProblems says "Choose one." until it is), an untick takes the pick and its
// token away.
//
// The links: "Add access" opens the Access block's picker, "Add to Websites" opens Access with the host in a new row. Only one block
// can hold changes, so while this one has unsaved ticks both are shown disabled with the reason (PFL_SAVE_FIRST), the page's pattern for
// a control that cannot act yet (credentials.js setDisabledReason: aria-disabled and a title, never [disabled]). After Save they work.
//
// Every top-level name here starts with pfl/PFL_ (the page scripts share one scope). Classic script: profilepage.js's helpers (pfvMk,
// pfvReg, pfvSelect, pfvDrawLink, pfvChanged, pfvEditDirty, ...), profileview.js's (pfvLibPicks, pfvLibDraft), librarymodel.js's
// (libRowsFor, libProblems, LIB_TOKEN_LABEL) and librarypage.js's libState are read at call time, by bare name.

// Every [Qn] word lives in one const (rule R12). Q10: the reason a link waits while the block has unsaved ticks.
const PFL_SAVE_FIRST = "Save or discard the library change first";
const PFL_MCP_GROUP = "MCP servers";
const PFL_SKILL_GROUP = "Skills";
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
// not fail just now.
// It returns the ask in flight (resolved once the answer was taken in and pflLanded ran), or null when nothing was asked: the phone
// editor (app.js renderLibPicker) draws its own rows when it settles.
function pflLoad(force) {
  if (pflAsk) return pflAsk;
  if (typeof api !== "function") return null;
  if (!force && (pflLoaded || pflEntries().length || (pflFailedAt && Date.now() - pflFailedAt < PFL_RETRY_MS))) return null;
  pflAsk = api("/api/library").then((v) => {
    pflAsk = null;
    pflCache = v && Array.isArray(v.entries) ? v.entries.filter((e) => e && typeof e === "object") : [];
    pflLoaded = true;
    pflErr = "";
    pflFailedAt = 0;
    pflLanded();
  }, (e) => {
    pflAsk = null;
    pflErr = e && e.message ? String(e.message) : "";
    pflFailedAt = Date.now();
    pflLanded();
  });
  return pflAsk;
}

// pflLanded: an answer arrived (or failed). An open Library form is drawn again (it keeps focus where it was); else the page is, if it changed.
function pflLanded() {
  if (typeof pfvState === "undefined") return;
  const rec = pfvState.edits.library;
  if (rec && rec.nodes) {
    pfvRedrawForm(rec);
    pfvPaint();
    return;
  }
  pfvRefresh();
}

// pflInput: what pfvReadView reads for the block (profilepage.js pfvInputs): the entries and the tokens' meta. JSON-able: pfvKey stringifies it.
function pflInput() {
  pflLoad(false);
  const tokens = typeof stEntries !== "undefined" && Array.isArray(stEntries) ? stEntries : [];
  return { entries: pflEntries(), tokens: tokens.filter((t) => t && typeof t === "object").map((t) => ({ name: t.name, provider: t.provider, label: t.label, hosts: t.hosts })) };
}

// pflDrawRead: the read view's body: a row per kind (MCP, Skills), the amber count under the MCP names; with nothing on, the one line.
function pflDrawRead(b, known) {
  if (!b.rows.length) return pfvDrawBody(b, known);
  const body = pfvMk("div", "pfv-body");
  const rows = pfvMk("div", "pfv-arows");
  for (const r of b.rows) {
    const row = pfvMk("div", "pfv-arow");
    const vals = pfvMk("div", "pfv-av");
    vals.append(pfvMk("p", "pfv-aval", r.line));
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
  return { picks: pfvLibPicks(c.doc.library) };
}

const pflPickOf = (rec, e) => rec.values.picks.find((p) => p.kind === e.kind && p.name === e.name) || null;

// pflTick: tick or untick an entry. A new pick has no token.
function pflTick(rec, e, on) {
  const rest = rec.values.picks.filter((p) => !(p.kind === e.kind && p.name === e.name));
  rec.values.picks = on ? rest.concat([{ kind: e.kind, name: e.name }]) : rest;
}

// pflCands: the names of the project's tokens of the entry's provider (the stored project's: Access cannot be open with changes while
// this block is).
function pflCands(e, c) {
  const provider = typeof e.provider === "string" ? e.provider : "";
  if (provider === "") return [];
  const bound = Array.isArray(c.doc.tokens) ? c.doc.tokens : [];
  const meta = typeof stEntries !== "undefined" && Array.isArray(stEntries) ? stEntries : [];
  return meta.filter((t) => t && t.provider === provider && bound.includes(t.name)).map((t) => t.name);
}

// pflLink: a button.pfv-link that fixes a problem, or, while the block has unsaved ticks, waits with its reason.
function pflLink(label, off, go) {
  const b = pfvDrawLink(label);
  setDisabledReason(b, off, PFL_SAVE_FIRST, true);
  b.onclick = () => { if (b.getAttribute("aria-disabled") !== "true") go(); };
  return b;
}

// pflAction: what a problem's link does. credential: Access with its picker open, or (an entry that needs a token: it names the host)
// the Credentials tab at the tokens, where the page itself asks before it leaves unsaved changes (openSettings), so this link never waits.
// not_allowed: Access with the host in a new row.
// An entry with a token recipe (e.token_form) makes the picker's "New service token" item open that entry's form, so the token it
// makes always matches the entry: the entry rides on the Access block's edit (rec.ui.tokenEntry), which the drawer reads and the
// block's close drops. The made token is bound to the project like any other and is not ticked in the entry's choice.
function pflAction(p, off, e) {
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

// pflTokenSelect: the choice of token under a tick: the label "Token" (LIB_TOKEN_LABEL) and a select of the candidates' names. The first
// option is empty: no choice made. A saved choice that is no longer bound shows as empty, and libProblems says what to do about it.
function pflTokenSelect(rec, e, pick, cands) {
  const key = "library:token:" + e.name;
  const wrap = pfvMk("div", "lib-tok");
  const choices = [{ value: "", label: "" }].concat(cands.map((n) => ({ value: n, label: n })));
  const sel = pfvSelect(rec, key, choices, cands.includes(pick.token) ? pick.token : "", false, (v) => {
    if (v === "") delete pick.token;
    else pick.token = v;
    pfvChanged(rec, key);
  });
  sel.classList.add("fld");
  const lab = pfvMk("label", "lib-tok-l", LIB_TOKEN_LABEL);
  lab.setAttribute("for", sel.id);
  wrap.append(lab, sel);
  return wrap;
}

// pflEntry: one entry: its tick, its words, and, when ticked, what stops it from loading and the choice of token.
function pflEntry(rec, c, e, row, off) {
  const key = "library:" + e.kind + ":" + e.name;
  const pick = pflPickOf(rec, e);
  const ent = pfvMk("div", "lib-ent");
  const lab = pfvMk("label", "pfv-check");
  const cb = pfvMk("input");
  cb.type = "checkbox";
  cb.checked = pick !== null;
  cb.onchange = () => { pflTick(rec, e, cb.checked); pfvChanged(rec, key); };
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
  if (pick === null || e.kind !== "mcp") return ent;
  const meta = typeof stEntries !== "undefined" && Array.isArray(stEntries) ? stEntries : [];
  for (const p of libProblems(e, pfvLibDraft(c.view, c.doc, pick.token), meta)) {
    const line = pfvMk("span", "lib-need");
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
  const cands = pflCands(e, c);
  // The select: two or more tokens of the provider are bound, or the saved choice is no longer bound while one is (to choose again).
  if (cands.length > 1 || (cands.length === 1 && typeof pick.token === "string" && pick.token !== "" && !cands.includes(pick.token))) ent.append(pflTokenSelect(rec, e, pick, cands));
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
  const rows = new Map(libRowsFor(list, kind).map((r) => [r.name, r]));
  const out = pfvMk("div", "lib-list");
  out.append(...list.filter((e) => rows.has(e.name)).map((e) => pflEntry(rec, c, e, rows.get(e.name), off)), ...gone.map((p) => pflGone(rec, p)));
  return [pfvMk("p", "lib-grp", title), out];
}

function pflDraw(rec, c) {
  const all = pflEntries();
  if (!all.length) return [pflErr ? pfvMk("p", "pfv-ferr", PFL_LOAD_FAIL(pflErr)) : pfvMk("p", "pfv-hint", PFL_LOADING)];
  const entries = all.filter((e) => e && typeof e === "object" && e.every_box !== true && typeof e.name === "string");
  // Links wait while this block holds a change (decided here, at each draw: a tick redraws the form).
  const off = pfvEditDirty(rec);
  return [...pflGroup(rec, c, "mcp", PFL_MCP_GROUP, entries, off), ...pflGroup(rec, c, "skill", PFL_SKILL_GROUP, entries, off)];
}

// pflMerge: the values pfvMergeBlock is given: every pick the user did not untick, each with its token. A pick the library lacks is not
// dropped here (the list may be stale); it is drawn ticked (pflGone) and the user unticks it.
function pflMerge(rec) {
  return { library: rec.values.picks.map((p) => Object.assign({}, p)) };
}

pfvRegisterEditor("library", {
  values: pflValues, draw: pflDraw, merge: pflMerge,
  // A kept edit comes back without pflValues: the library list is asked for again, as when the editor opens.
  restored: () => { pflLoad(true); },
  // The order of the picks is not a change.
  settled: (v) => ({ picks: v.picks.slice().sort((a, b) => (a.kind + "/" + a.name < b.kind + "/" + b.name ? -1 : 1)) }),
  note: () => PFL_NOTE,
});
