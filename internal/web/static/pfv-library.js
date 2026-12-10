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

// The library's entries, for a project page that loads before the Library tab was ever opened: asked for once (GET /api/library), kept
// here, and not used at all while the Library tab has its own (libState, librarypage.js). A failed ask is forgotten, so the next draw
// asks again; it does not redraw, so a library that cannot be read is not asked for in a loop.
let pflAsk = null;
let pflCache = [];

function pflEntries() {
  if (typeof libState !== "undefined" && libState && Array.isArray(libState.entries) && libState.entries.length) return libState.entries;
  return pflCache;
}

function pflLoad() {
  if (pflAsk || typeof api !== "function" || (typeof libState !== "undefined" && libState && Array.isArray(libState.entries) && libState.entries.length)) return;
  pflAsk = api("/api/library").then((v) => {
    pflCache = v && Array.isArray(v.entries) ? v.entries.filter((e) => e && typeof e === "object") : [];
    pflLanded();
  }, () => { pflAsk = null; });
}

// pflLanded: the entries arrived. An open Library form is drawn again (it kept focus where it was); else the page is, if it changed.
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
  pflLoad();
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

// pflAction: what a problem's link does. credential: Access with its picker open. not_allowed: Access with the host in a new row.
function pflAction(p, off) {
  if (p.code === "credential") return pflLink(p.action, off, () => { pfvOpenAdd("access"); });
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
    line.append(p.text);
    const link = pflAction(p, off);
    if (link) line.append(" ", link);
    ent.append(line);
  }
  const cands = pflCands(e, c);
  if (cands.length > 1) ent.append(pflTokenSelect(rec, e, pick, cands));
  return ent;
}

// pflGroup: a group label and its list of entries.
function pflGroup(rec, c, kind, title, entries, off) {
  const list = entries.filter((e) => e.kind === kind);
  if (!list.length) return [];
  const rows = new Map(libRowsFor(list, kind).map((r) => [r.name, r]));
  const out = pfvMk("div", "lib-list");
  out.append(...list.filter((e) => rows.has(e.name)).map((e) => pflEntry(rec, c, e, rows.get(e.name), off)));
  return [pfvMk("p", "lib-grp", title), out];
}

function pflDraw(rec, c) {
  const all = pflEntries();
  if (!all.length) return [pfvMk("p", "pfv-hint", PFL_LOADING)];
  const entries = all.filter((e) => e && typeof e === "object" && e.every_box !== true && typeof e.name === "string");
  // Links wait while this block holds a change (decided here, at each draw: a tick redraws the form).
  const off = pfvEditDirty(rec);
  return [...pflGroup(rec, c, "mcp", PFL_MCP_GROUP, entries, off), ...pflGroup(rec, c, "skill", PFL_SKILL_GROUP, entries, off)];
}

// pflMerge: the values pfvMergeBlock is given. A pick the library no longer has is left out (the save would be refused for it, and there
// is no tick to remove it with); while the entries are not known nothing is dropped. Each pick keeps its token.
function pflMerge(rec) {
  const known = pflEntries();
  return { library: rec.values.picks.filter((p) => known.length === 0 || known.some((e) => e && e.kind === p.kind && e.name === p.name)).map((p) => Object.assign({}, p)) };
}

pfvRegisterEditor("library", {
  values: pflValues, draw: pflDraw, merge: pflMerge,
  // The order of the picks is not a change.
  settled: (v) => ({ picks: v.picks.slice().sort((a, b) => (a.kind + "/" + a.name < b.kind + "/" + b.name ? -1 : 1)) }),
  note: () => PFL_NOTE,
});
