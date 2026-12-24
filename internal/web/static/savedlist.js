"use strict";

// The saved prompts and commands (desktop only): the read of the list, the one dialog where items are added, changed and deleted
// (#saved-modal), the project page's Saved row, and how many items a project delete takes with it. savedmodel.js says which items belong
// where; typing one into a session is savedtype.js, and starting one is savedspawn.js.
//
// The dialog shows the list, or the form of one item. What was typed in the form is never dropped without asking: every way out goes
// through svlLeave. The list is painted with camehomepage.js's chSync, which keeps every node whose content stays, so an answer that
// lands does not move the focus. Names and texts are text nodes only, and leave the page when the dialog closes.
//
// Top-level names are sv- (what other scripts call) or svl-prefixed. Classic script: camehome.js (cameHomeMk, cameHomeBtn),
// camehomepage.js (chSync, chWhere, chRefocus, chPhone), savedspawn.js (svStart, svStartWhy), shell.js (askConfirm, showToast) and app.js (api, profiles) are page globals.

const SVL_MODAL = "saved-modal";
const SVL_TITLE = "Saved prompts and commands";
const SVL_TIMEOUT_MS = 20000;
const SVL_LATE_MS = 1000; // a wait says what it does after this
const SVL_COUNT_MS = 3000; // the longest a project's delete question waits for the count

let svItems = null; // the last good answer; null: never read
let svlWhy = null; // the last read failed: the server's reason, or "" when it gave none; null: it did not fail
let svlReading = null; // the read that is out
let svlWrites = 0; // changes made from this page: a read asked before one is older than it
let svlUI = null; // the open dialog: {project, direct, onSaved, opener, form, notes: id -> words, busy: id -> {late}, starting: {id, late}, asking}
let svlRow = null; // the project page's row: {project, line, sub, btn}
let svlWired = false;

const svlEl = (id) => document.getElementById(id);
const svlText = (v) => (typeof v === "string" ? v : "");
const svlItem = (id) => (svItems || []).find((it) => it.id === id);
// A project whose own items can be shown and added to. The server checks it again.
const svlKnown = (name) => !!name && (profilesLoaded !== true || profiles.some((p) => p.name === name));

// --- reading -----------------------------------------------------------------------------------------------------

// svLoad: read the list. One read at a time: a second caller gets the first one's promise. Resolves the items, or null when it failed;
// svItems then keeps what was read before.
function svLoad() {
  if (!svlReading) svlReading = svlRead().finally(() => { svlReading = null; });
  return svlReading;
}

async function svlRead() {
  for (;;) {
    const at = svlWrites;
    let got = null;
    try {
      const d = await api("/api/saved", { credentials: "same-origin", timeoutMs: SVL_TIMEOUT_MS });
      if (!d || !Array.isArray(d.items)) throw new Error("not a list");
      got = d.items.filter((it) => it && typeof it.id === "string");
      svlWhy = null;
    } catch (e) {
      svlWhy = e && e.code ? svlText(e.message) : "";
    }
    if (at !== svlWrites) continue;
    if (got) svItems = got;
    svlPaint();
    return got;
  }
}

function svlSend(method, path, body) {
  const o = { method, credentials: "same-origin", timeoutMs: SVL_TIMEOUT_MS };
  if (body) Object.assign(o, { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  return api("/api/saved" + path, o);
}

// --- the project page's row -----------------------------------------------------------------------------------------

const svlMany = (n, one) => n + " " + one + (n === 1 ? "" : "s");

// svProjectRow: what the row says of a project: {line, sub, action}. No action: no button yet.
function svProjectRow(project) {
  if (svItems === null) {
    return svlWhy === null ? { line: "Reading…", sub: "", action: "" } : { line: "The saved list could not be loaded.", sub: svlWhy, action: "Try again" };
  }
  const { prompts, commands } = svFor(svItems, project);
  const mine = (list) => list.filter((it) => it.project === project);
  const p = mine(prompts), c = mine(commands);
  if (p.length + c.length) {
    const line = [p.length ? svlMany(p.length, "prompt") : "", c.length ? svlMany(c.length, "command") : ""].filter(Boolean).join(", ");
    return { line, sub: p.concat(c).map((it) => it.name).join(", "), action: "Edit" };
  }
  if (prompts.length + commands.length) return { line: "Only your all-projects items", sub: "", action: "Edit" };
  // What a deleted project left is reached from any project's list: Add would not say so.
  const gone = svItems.filter((it) => it.gone).length;
  return { line: "Nothing saved yet", sub: gone ? svlMany(gone, "item") + " from a deleted project" : "", action: gone ? "Edit" : "Add" };
}

// svRowBlock: the row, in the project page's own block (profilepage.js pfvDrawBlock). It is painted in place from then on.
function svRowBlock(b) {
  const sec = cameHomeMk("section", "pfv-block");
  sec.dataset.block = b.id;
  const body = cameHomeMk("div", "pfv-body"), act = cameHomeMk("div", "pfv-act");
  svlRow = { project: b.name, line: cameHomeMk("p", "pfv-main"), sub: cameHomeMk("p", "pfv-sub"), btn: cameHomeBtn("", "btn btn-ghost btn-sm", "", svlRowPress) };
  body.append(svlRow.line, svlRow.sub);
  act.append(svlRow.btn);
  sec.append(pfvDrawLabel(b), body, act);
  svlRowPaint();
  if (svItems === null && svlWhy === null) svLoad();
  return sec;
}

function svlRowPaint() {
  if (!svlRow) return;
  const r = svProjectRow(svlRow.project);
  const set = (el, t) => { if (el.textContent !== t) el.textContent = t; };
  set(svlRow.line, r.line);
  set(svlRow.sub, r.sub);
  svlRow.sub.hidden = r.sub === "";
  const names = r.action === "Edit";
  svlRow.sub.classList.toggle("svl-one", names); // one line; the rest of the names is its title
  svlRow.sub.title = names ? r.sub : "";
  set(svlRow.btn, r.action);
  svlRow.btn.hidden = r.action === "";
  svlRow.btn.setAttribute("aria-label", r.action === "Try again" ? "Read the saved list again" : r.action + " saved prompts and commands");
}

function svlRowPress() {
  if (svItems === null) svLoad();
  else svOpenList(svlRow.project);
}

// svGoesWith: how many saved items go when this project (its row of the profile list) is deleted; null when that is not known. A project
// that goes back to config.json's stays, with its items.
async function svGoesWith(view) {
  if (!view || view.reverts === true) return 0;
  const items = await Promise.race([svLoad(), new Promise((r) => setTimeout(() => r(null), SVL_COUNT_MS))]);
  return items === null ? null : svCount(items, view.name);
}

// --- the dialog ----------------------------------------------------------------------------------------------------

// svOpenList: the list of a project ("" or one that is gone: the all-projects items only). o.add: "prompt" or "command" starts with that
// form. False: a phone, or the dialog is open already (it may hold typed text).
function svOpenList(project, o) {
  if (!svlOpen({ project: svlKnown(project) ? project : "", direct: false })) return false;
  const add = o && o.add;
  if (add) svlForm({ kind: add });
  else svlList();
  svLoad();
  return true;
}

// svSaveForm: the form alone, over whatever is open (New session's "Save as prompt"). o: {kind, name, project, text}, or {item} to change
// one. Saved: the dialog closes, a toast says so, and onSaved gets the item.
function svSaveForm(o, onSaved) {
  if (!svlOpen({ project: svlKnown(o.project) ? o.project : "", direct: true, onSaved })) return false;
  svlForm(o);
  return true;
}

function svlOpen(ui) {
  const d = svlEl(SVL_MODAL);
  if (d.open || chPhone()) return false;
  svlWire(d);
  svlUI = Object.assign({ onSaved: null, opener: document.activeElement, form: null, notes: new Map(), busy: new Map(), starting: null, asking: false }, ui);
  svlPaint();
  d.showModal();
  return true;
}

// svlWire: the dialog's own controls, once.
function svlWire(d) {
  if (svlWired) return;
  svlWired = true;
  svlEl("saved-x").onclick = () => svlLeave(true);
  svlEl("saved-cancel").onclick = () => svlLeave(false);
  svlEl("saved-go").onclick = (e) => { if (e.detail < 2) svlSave(); }; // the second half of a double click never means "Save anyway"
  // On the document: with nothing focused a key does not pass through the dialog, and a browser may close on a repeated Esc without asking.
  document.addEventListener("keydown", (e) => {
    if (!d.open || svlEl("ask-modal").open) return;
    // An Enter still held from the press before must not press what has the focus now.
    if (e.key === "Enter" && e.repeat && e.target !== svlTextarea()) { e.preventDefault(); return; }
    if (e.key !== "Escape" || e.isComposing || e.defaultPrevented) return;
    e.preventDefault();
    if (!e.repeat) svlLeave(false);
  });
  d.addEventListener("cancel", (e) => { e.preventDefault(); svlLeave(false); });
  // The backdrop: before shell.js's own listener, which closes without asking.
  let pressed = false;
  d.addEventListener("mousedown", (e) => { pressed = e.target === d; });
  d.addEventListener("click", (e) => {
    if (e.target !== d) return;
    e.stopImmediatePropagation();
    if (pressed) svlLeave(true);
  }, true);
  d.addEventListener("close", () => { if (!d.open) svlClose(); }); // closed by someone else
}

const svlTextarea = () => (svlUI && svlUI.form && svlUI.form.kind === "prompt" ? svlUI.form.el.text : null);

// svlLeave: out of the form (all: out of the dialog). Changed text is asked about; while a save is out the answer is waited for.
async function svlLeave(all) {
  const ui = svlUI, f = ui && ui.form;
  if (!ui || ui.asking || (f && f.busy)) return;
  if (f && svlChanged(f)) {
    ui.asking = true;
    const drop = await askConfirm({
      title: "Discard unsaved changes?", body: "This " + f.kind + " has not been saved. Leaving drops what you typed.",
      confirmLabel: "Discard", cancelLabel: "Keep editing", danger: true, focusCancel: true,
    });
    ui.asking = false;
    if (!drop || svlUI !== ui) return;
  }
  if (f && !all && !ui.direct) svlList(f.item ? f.item.id : "", f.kind);
  else svlClose();
}

function svlClose() {
  const ui = svlUI, d = svlEl(SVL_MODAL);
  if (!ui) return;
  svlUI = null;
  if (d.open) d.close();
  chSync(svlEl("saved-list"), []);
  svlEl("saved-form").replaceChildren();
  // The focus goes back to what opened it. With no page or dialog under it the terminal takes it right after (shell.js focusTerminal).
  const to = document.body.contains(ui.opener) ? ui.opener : svlRow && svlRow.btn;
  if (to) to.focus();
}

// svlView: the list, or the form.
function svlView(form) {
  svlEl("saved-list").hidden = !!form;
  svlEl("saved-form").hidden = svlEl("saved-foot").hidden = !form;
  svlEl("saved-title").textContent = form ? form.title : SVL_TITLE;
}

// --- the list ------------------------------------------------------------------------------------------------------

// svlList: show the list, with the focus on the item `id`, else on the Add button of `kind`, else on the title.
function svlList(id, kind) {
  svlUI.form = null;
  svlEl("saved-form").replaceChildren();
  svlView(null);
  svlPaint();
  const root = svlEl("saved-list");
  const ctl = (row, name) => { const el = Array.from(root.children).find((n) => n.dataset.chId === row); return el && el.querySelector('[data-ctl="' + name + '"]'); };
  const first = svItems !== null && svProjectRow(svlUI.project).action === "Add" ? "prompt" : "";
  (ctl("item " + id, "edit") || ctl("head " + (kind || first), "add") || svlEl("saved-title")).focus();
}

function svlPaint() {
  svlRowPaint();
  if (!svlUI) return;
  const root = svlEl("saved-list");
  const was = chWhere(root, document.activeElement);
  chSync(root, svlListItems());
  chRefocus(root, was, "saved-title");
  // The control that asked a question was drawn again under it: nothing has the focus now.
  if (!svlUI.form && document.activeElement === document.body && svlEl(SVL_MODAL).open && !svlEl("ask-modal").open) svlEl("saved-title").focus();
}

function svlListItems() {
  const failed = svlWhy === null ? [] : [{ id: "failed", key: svlWhy, make: svlFailed }];
  if (svItems === null) return failed.length ? failed : [{ id: "reading", key: "", make: () => cameHomeMk("p", "svl-msg", "Reading…") }];
  const { prompts, commands } = svFor(svItems.filter((it) => !it.gone), svlUI.project);
  const gone = svItems.filter((it) => it.gone);
  const place = (it) => (it.project ? "" : "all projects");
  return [
    ...failed,
    svlHead("prompt", "Prompts", prompts.length), ...prompts.map((it) => svlRowItem(it, place(it))),
    svlHead("command", "Commands", commands.length), ...commands.map((it) => svlRowItem(it, place(it))),
    ...(gone.length ? [{ id: "gone", key: "", make: () => { const p = cameHomeMk("div", "svl-head"); p.append(cameHomeMk("h3", "svl-h", "From deleted projects")); return p; } }] : []),
    ...gone.map((it) => svlRowItem(it, it.kind + ", " + it.project)),
  ];
}

function svlFailed() {
  const p = cameHomeMk("p", "svl-msg svl-fail");
  p.append(cameHomeMk("span", "", "The saved list could not be loaded."), cameHomeBtn("Try again", "btn btn-sm svl-again", "Try again", svLoad));
  if (svlWhy) p.append(cameHomeMk("span", "svl-why", svlWhy));
  return p;
}

// svlHead: a kind's heading with its Add button; with nothing under it, it says so on the same line.
function svlHead(kind, label, n) {
  return {
    id: "head " + kind, key: "",
    make: () => {
      const h = cameHomeMk("div", "svl-head");
      const add = cameHomeBtn("Add " + kind, "btn btn-ghost btn-sm", "Add " + kind, () => svlForm({ kind }));
      add.dataset.ctl = "add";
      h.append(cameHomeMk("h3", "svl-h", label), cameHomeMk("span", "svl-none"), add);
      return h;
    },
    update: (el) => { const t = n ? "" : "Nothing saved yet"; if (el.children[1].textContent !== t) el.children[1].textContent = t; },
  };
}

function svlRowItem(it, tag) {
  const note = svlUI.notes.get(it.id) || "";
  const starts = it.kind === "prompt" && !it.gone, off = starts ? svStartWhy(it, svlUI.project) : "";
  return {
    id: "item " + it.id, key: JSON.stringify([it.kind, it.name, it.text, tag, note, starts, off]),
    make: () => {
      const row = cameHomeMk("div", "svl-row"), text = cameHomeMk("div", "svl-text"), top = cameHomeMk("div", "svl-top");
      row.title = it.text;
      top.append(cameHomeMk("span", "svl-name", it.name));
      if (tag) top.append(cameHomeMk("span", "svl-tag", tag));
      text.append(top, cameHomeMk("div", "svl-line", svFirstLine(it.text)));
      if (note) { const n = cameHomeMk("div", "svl-note", note); n.setAttribute("role", "alert"); text.append(n); }
      const btn = (label, ctl, run) => { const b = cameHomeBtn(label, "btn btn-ghost btn-sm", label + " " + it.name, run); b.dataset.ctl = ctl; return b; };
      row.append(text);
      if (starts) {
        const b = btn("Start", "start", () => svlStart(it, off));
        if (off) b.title = off;
        row.append(b);
      }
      row.append(btn("Edit", "edit", () => svlForm({ item: svlItem(it.id) })), btn("Delete", "delete", () => svlDelete(it.id)));
      return row;
    },
    update: (el) => {
      svlWaitPaint(el.querySelector('[data-ctl="delete"]'), svlUI.busy.get(it.id), "Delete", "Deleting…");
      const b = el.querySelector('[data-ctl="start"]'), w = svlUI.starting;
      if (b) svlWaitPaint(b, w && w.id === it.id ? w : off ? { late: false } : null, "Start", "Starting…"); // off looks like a wait: it says why when it is pressed
    },
  };
}

// svlWaitPaint: a button while its request w is out. aria-disabled, never disabled: a disabled button drops the keyboard's focus.
function svlWaitPaint(btn, w, label, late) {
  const text = w && w.late ? late : label;
  if (btn.textContent !== text) btn.textContent = text;
  if (w) btn.setAttribute("aria-disabled", "true");
  else btn.removeAttribute("aria-disabled");
}

// svlStart: Start on a prompt, as the row shows it. The list stays while the start is planned, and closes when New session opens or the
// start goes out. When the person went on meanwhile (closed it, is in the form or at a question), nothing starts.
async function svlStart(it, off) {
  const ui = svlUI;
  if (ui.starting) return;
  let went = false;
  const say = (why) => {
    if (svlUI === ui) { ui.notes.set(it.id, why); svlPaint(); } else if (went) showToast('"' + it.name + '": ' + why, { error: true });
  };
  if (off) { say(off); return; }
  const w = ui.starting = { id: it.id, late: false };
  const timer = setTimeout(() => { w.late = true; if (svlUI === ui) svlPaint(); }, SVL_LATE_MS);
  ui.notes.delete(it.id);
  svlPaint();
  const go = () => {
    if (svlUI !== ui || ui.form || svlEl("ask-modal").open) return false;
    went = true;
    svlClose();
    return true;
  };
  await svStart(it, ui.project, { go, say });
  clearTimeout(timer);
  ui.starting = null;
  if (svlUI === ui) svlPaint();
}

// svlDelete: one item, after the question. What is sent is the rev the person saw: one changed elsewhere stays, and its row says so.
async function svlDelete(id) {
  const ui = svlUI, it = svlItem(id);
  if (ui.busy.has(id)) return;
  const yes = await askConfirm({ title: "Delete " + it.kind, body: 'Delete "' + it.name + '"? This cannot be undone.', confirmLabel: "Delete", danger: true });
  if (!yes || svlUI !== ui || ui.busy.has(id)) return;
  const w = { late: false };
  const timer = setTimeout(() => { w.late = true; svlPaint(); }, SVL_LATE_MS);
  ui.busy.set(id, w);
  ui.notes.delete(id);
  svlPaint();
  let e = null;
  try { await svlSend("DELETE", "/" + encodeURIComponent(id) + "?rev=" + it.rev); } catch (x) { e = x; }
  clearTimeout(timer);
  ui.busy.delete(id);
  svlWrites++;
  if (!e) {
    svItems = (svItems || []).filter((x) => x.id !== id);
    svlPaint();
    return;
  }
  // What happened is in the list as it is now: read it before saying anything of it.
  const fresh = await svLoad();
  const says = e.code === "saved_changed" ? "Not deleted: it was changed in another window." + (fresh ? " This is the newer one." : "")
    : e.code === "failed" ? "Not deleted. The full error is in the CuliBox log."
      : e.status ? svlText(e.message) : "CuliBox did not answer, so this may not be deleted.";
  if (svlUI !== ui) { if (svlItem(id)) showToast('"' + it.name + '": ' + says, { error: true }); return; }
  ui.notes.set(id, says);
  svlPaint();
}

// --- the form ------------------------------------------------------------------------------------------------------

const svlOneWord = (text) => /^[A-Za-z][A-Za-z0-9_-]*$/.test(text.trim()); // launcher.ValidatePrompt's rule: a new session refuses it
const svlChanged = (f) => f.name !== f.was.name || f.text !== f.was.text || f.place !== f.was.place;
const svlReady = (f) => f.name.trim() !== "" && f.text.trim() !== "" && f.place !== null;

// svlForm: the form of a new item ({kind, name, text}) or of an old one ({item}). Its fields are made once and never drawn again.
function svlForm(o) {
  const ui = svlUI, item = o.item || null, kind = item ? item.kind : o.kind;
  // Where it can go. An item of a deleted project has no place until the person picks one.
  const places = (ui.project ? [ui.project] : []).concat(item && item.project && !item.gone && item.project !== ui.project ? [item.project] : [], [""]);
  const place = item ? (item.gone ? null : item.project) : places[0];
  const name = item ? item.name : svlText(o.name), text = item ? item.text : svlText(o.text);
  const f = {
    kind, item, name, text, place, was: { name, text, place }, secret: false, busy: null, err: { at: "", text: "" }, el: {},
    title: item ? "Edit " + kind : ui.direct ? "Save as " + kind : "Add " + kind,
  };
  if (item && item.gone) f.err = { at: "for", text: "Its project " + item.project + " no longer exists. Choose where it goes." };
  ui.form = f;
  svlFormDraw(f, places);
  svlView(f);
  svlFormPaint();
  f.el.name.focus();
}

function svlFormDraw(f, places) {
  const field = (id, label, input) => {
    const box = cameHomeMk("div", "field"), l = cameHomeMk("label", "field-label", label);
    l.setAttribute("for", id);
    input.id = id;
    box.append(l, input);
    return box;
  };
  const line = (at) => { const p = cameHomeMk("p", "field-error"); p.id = at ? "saved-err-" + at : "saved-err"; p.setAttribute("role", "alert"); return p; };
  const input = (tag, cls) => { const i = cameHomeMk(tag, cls); if (tag === "input") i.type = "text"; i.autocomplete = "off"; i.spellcheck = tag === "textarea"; return i; };

  const name = input("input", "input");
  name.value = f.name;
  const nameBox = field("saved-name", "Name", name);
  nameBox.append(line("name"));

  const command = f.kind === "command";
  const text = command ? input("input", "input mono") : input("textarea", "input");
  if (!command) text.rows = 8;
  text.value = f.text;
  const hint = cameHomeMk("p", "field-help", "One word works in a running session only.");
  hint.id = "saved-hint";
  const textBox = field("saved-text", "Text", text);
  textBox.append(hint, line("text"));

  const forBox = cameHomeMk("div", "field"), forLabel = cameHomeMk("span", "field-label", "For");
  forLabel.id = "saved-for-label";
  forBox.setAttribute("role", "radiogroup");
  forBox.setAttribute("aria-labelledby", forLabel.id);
  forBox.append(forLabel);
  const radios = places.map((p) => {
    const l = cameHomeMk("label", "svl-for"), r = cameHomeMk("input", "");
    r.type = "radio";
    r.name = "saved-for";
    l.append(r, cameHomeMk("span", "", p === "" ? "All projects" : p === svlUI.project ? "This project" : p));
    if (p !== "" && p === svlUI.project) l.append(cameHomeMk("span", "svl-tag", p));
    r.addEventListener("change", () => { if (!f.busy) { f.place = p; svlFixed(f, "for"); } svlFormPaint(); });
    forBox.append(l);
    return { r, p };
  });
  forBox.append(line("for"));

  for (const [at, el] of [["name", name], ["text", text]]) el.setAttribute("aria-describedby", (at === "text" ? "saved-hint " : "") + "saved-err-" + at);
  name.addEventListener("input", () => { f.name = name.value; svlFixed(f, "name"); svlFormPaint(); });
  text.addEventListener("input", () => { f.text = text.value; f.secret = false; svlFixed(f, "text"); svlFormPaint(); });
  const enter = (e) => { if (e.key === "Enter" && !e.repeat && !e.isComposing) { e.preventDefault(); svlSave(); } };
  name.addEventListener("keydown", enter);
  if (command) {
    text.addEventListener("keydown", enter);
    // A one-line field joins the lines of what is pasted: that would be another command.
    const lines = (data) => (e) => {
      const t = e[data] ? svlText(e[data].getData("text/plain")) : "";
      if (!/[\r\n\u2028\u2029]/.test(t.trim())) return;
      e.preventDefault();
      f.err = { at: "text", text: "A command is one line" };
      svlFormPaint();
    };
    text.addEventListener("paste", lines("clipboardData"));
    text.addEventListener("drop", lines("dataTransfer"));
  }
  f.el = { name, text, hint, radios };
  svlEl("saved-form").replaceChildren(nameBox, textBox, forBox, line(""));
}

// svlFixed: the person changed this field: what was wrong with it does not count any more.
function svlFixed(f, at) {
  if (f.err.at === at) f.err = { at: "", text: "" };
}

function svlFormPaint() {
  const f = svlUI && svlUI.form;
  if (!f) return;
  const { name, text, hint, radios } = f.el;
  name.readOnly = text.readOnly = !!f.busy; // what is typed now would not be in what was sent
  for (const { r, p } of radios) r.checked = p === f.place;
  hint.hidden = f.kind !== "prompt" || !svlOneWord(f.text);
  for (const at of ["name", "text", "for", ""]) {
    const el = svlEl(at ? "saved-err-" + at : "saved-err"), t = f.err.at === at ? f.err.text : "";
    if (el.textContent !== t) {
      el.textContent = t;
      if (t && typeof el.scrollIntoView === "function") el.scrollIntoView({ block: "nearest" });
    }
  }
  svlEl("saved-err-text").classList.toggle("svl-warn", f.secret);
  const go = svlEl("saved-go");
  svlWaitPaint(go, f.busy, f.secret ? "Save anyway" : "Save", "Saving…");
  go.disabled = !svlReady(f);
}

// svlSave: send the form. A refusal is shown beside what caused it, and everything typed stays.
async function svlSave() {
  const ui = svlUI, f = ui && ui.form;
  if (!f || f.busy || ui.asking || !svlReady(f)) return;
  if (f.item && !svlChanged(f)) {
    if (ui.direct) svlClose(); else svlList(f.item.id);
    return;
  }
  const w = f.busy = { late: false };
  const timer = setTimeout(() => { w.late = true; svlFormPaint(); }, SVL_LATE_MS);
  f.err = { at: "", text: "" };
  svlFormPaint();
  const body = Object.assign(f.item ? { rev: f.item.rev } : { kind: f.kind }, { name: f.name, project: f.place, text: f.text }, f.secret ? { secret_ok: true } : {});
  let got = null, e = null;
  try { got = await svlSend(f.item ? "PUT" : "POST", f.item ? "/" + encodeURIComponent(f.item.id) : "", body); } catch (x) { e = x; }
  clearTimeout(timer);
  svlWrites++;
  f.busy = null;
  if (e) {
    f.secret = e.code === "looks_like_secret";
    f.err = svlRefusal(e);
    if (svlUI === ui && ui.form === f) svlFormPaint();
    else showToast(f.err.text, { error: true });
    // The list may not be what this form was opened from.
    if (["saved_changed", "not_found", "no_such_project"].includes(e.code) || !e.status) svLoad();
    return;
  }
  if (svItems !== null) svItems = svItems.filter((it) => it.id !== got.id).concat([got]);
  ui.notes.delete(got.id);
  if (svlUI !== ui) { svlPaint(); return; }
  if (ui.direct) {
    svlClose();
    showToast('Saved "' + got.name + '"');
    svlRowPaint();
  } else svlList(got.id, f.kind);
  if (ui.onSaved) ui.onSaved(got);
}

// svlRefusal: {at, text}: the server's sentence, and the field it is about ("": none).
function svlRefusal(e) {
  if (!e.status) return { at: "", text: "CuliBox did not answer, so this may not be saved. Try again." };
  const text = svlText(e.message);
  const at = { looks_like_secret: "text", saved_full: "for", no_such_project: "for", bad_saved: /name/.test(text.split(".")[0]) ? "name" : "text" }[e.code] || "";
  return { at, text };
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { svLoad, svProjectRow, svRowBlock, svGoesWith, svOpenList, svSaveForm };
}
