"use strict";

// Library slice 3a: program folders, desktop (mocks F1c, F2b, F3, F5 of 2026-12-22). A folder of the user's own programs is read live
// by boxes, so its Library row is a path with a count, not a version. This file holds the words, the folder table's row and the add's
// step 2; the tables, the dialogs' parts and the add flow itself are librarypage.js'.
//
// Classic script: loads BEFORE librarypage.js, whose LIB_GROUPS reads LIBF_KIND as the file loads. Everything of another file (libpEl,
// libpKv, askDialog, api, shellMidTrunc, vmrpCheck, vmShareLinkFor, ...) is read at call time only. Every top-level name here begins
// LIBF_ or libf.

// ---------------------------------------------------------------------------------------------------------------------------
// The words. Each is one constant; W, N and the like are its row in jstest/library-words.test.js.
const LIBF_KIND = "Program folders"; // W1: the table and the group
const LIBF_KIND_ONE = "program folder"; // one of them; step 2's Kind cell opens it with a capital
const LIBF_COLUMNS = ["Name", "Folder", "Programs", "On in", ""]; // W2
const LIBF_PROGRAMS = (n) => n + (n === 1 ? " program" : " programs"); // W3
const LIBF_GONE = "Folder not found"; // W3b
const LIBF_ADD_HELP = "Or the full path of a folder on this machine that holds your own programs."; // W4
const LIBF_STEP2_TITLE = "Add this folder to the library?"; // W9
const LIBF_ROW_KIND = "Kind"; // W10, with the three below (Name is LIB_NAME_LABEL)
const LIBF_ROW_FOLDER = "Folder";
const LIBF_ROW_PROGRAMS = "Programs";
const LIBF_ROW_SECRETS = "Files that look like secrets"; // W17
const LIBF_NOTE = "Boxes read this folder as it is on this machine. A change you make here reaches running sessions at once. A box cannot change it."; // W11
const LIBF_WONT_RUN = (program) => program + ": will not run in a box"; // W14
const LIBF_LINK = (name, target) => name + " links to " + target; // W16
const LIBF_LINK_OUTSIDE = (target) => "; in a box it leads to the box's own " + target; // W16b
const LIBF_SECRETS_READ = "The agent will be able to read these."; // W18
const LIBF_PROBE_FAILED = "CuliBox could not check which programs the box has."; // W19
const LIBF_NOT_SHARED = "Not shared with the box VM, so a box can't read it."; // W20
const LIBF_PENDING = "Added to the box VM folders but not applied yet, so a box can't read it."; // W20p
const LIBF_OPEN_VM = "Open VM folders";
const LIBF_PARTIAL = "CuliBox did not list everything in this folder.";
const LIBF_SECRETS_PARTIAL = "CuliBox did not search every file for secrets.";
const LIBF_COUNT = (n) => n + (n === 1 ? " folder" : " folders"); // W29
const LIBF_REACH = "Folders"; // N4
const LIBF_ADD_BY_PATH = "Add a folder by its path…"; // N6
const LIBF_LEFT_OUT = (n) => LIBF_COUNT(n) + " left out"; // N5
const LIBF_NOT_ON_MACHINE = "The folder is not on this machine."; // N7

// The longest path the table's cell spells out; a longer one loses its middle, and the cell's title holds it whole.
const LIBF_PATH_MAX = 30;

// Two facts the tool store shows too: one sentence each, and this is its one home.
function libfBoxOwnLine(program) { return program + ": the box's own " + program + " is used"; } // W15, muted
function libfNeedsLine(program, what) { return program + " needs " + what + ", which the box does not have"; } // W13, amber

// For librarymodel.js: the Programs cell (-1: the folder is gone), the New session summary part and the Library row's part.
function libfProgramsCell(n) {
  if (!Number.isFinite(n)) return { text: "", gone: false };
  return n < 0 ? { text: LIBF_GONE, gone: true } : { text: LIBF_PROGRAMS(n), gone: false };
}
function libfCountPart(n) { return LIBF_COUNT(n); }
function libfReachPart(names) { return LIBF_REACH + " " + names.join(", "); }
// For spawnpreview.js: the amber part of the New session summary.
function libfLeftOutWord(n) { return LIBF_LEFT_OUT(n); }

// ---------------------------------------------------------------------------------------------------------------------------
// The table and step 2 (browser only).

// libfShown: a name or a path as the screen may draw it. Go sends what does not print already written out; this marks what View marks.
const libfShown = (v) => libpShowHidden(libpStr(v));
const libfObjs = (v) => (Array.isArray(v) ? v.filter((x) => x && typeof x === "object") : []);

// libfShareLines: the box VM cannot read the folder, and the one way on. No path: the line above holds it. A pending folder is listed
// already, so its link only opens the list (its fix is Apply). opts.inAsk: the link is in a dialog, which it closes first.
function libfShareLines(state, path, opts) {
  const box = libpEl("div", "vmrp-lines");
  const line = libpEl("p", "vmrp-line");
  const pending = state === "pending";
  line.appendChild(libpEl("span", "vmrp-t", pending ? LIBF_PENDING : LIBF_NOT_SHARED));
  const link = pending
    ? vmShareLinkFor("", "", "library", Object.assign({ label: LIBF_OPEN_VM }, opts))
    : vmShareLinkFor(path, "ro", "library", opts);
  if (link) line.appendChild(link);
  box.appendChild(line);
  return box;
}

// libfRow: one folder's <tbody>, from its libRowsFor row. On a Mac the folder's cell then says when the box VM cannot read it.
function libfRow(r, entry) {
  const tb = libpEl("tbody", "crow");
  const tr = libpEl("tr");
  tr.appendChild(libpCell({ text: r.name, mono: true }));
  const where = libpShowHidden(r.path);
  const folder = libpCell({ text: shellMidTrunc(where, LIBF_PATH_MAX), mono: true });
  folder.title = where;
  tr.appendChild(folder);
  tr.appendChild(libpCell({ text: r.programs, cls: r.programsGone ? "libf-gone" : "" }));
  tr.appendChild(libpCell({ text: r.on, muted: r.onMuted }));
  const act = libpEl("td", "ctab-act");
  const wrap = libpEl("div", "ent-act");
  for (const a of r.actions) wrap.appendChild(libpActionButton(a, entry));
  act.appendChild(wrap);
  tr.appendChild(act);
  tb.appendChild(tr);
  // A folder that is gone is not asked about: there is nothing to share.
  if (globalThis.vmFoldersOn === true && !r.programsGone) {
    vmrpCheck(r.path).then((vm) => {
      if (vm && (vm.state === "not_shared" || vm.state === "pending")) folder.appendChild(libfShareLines(vm.state, r.path));
    });
  }
  return tb;
}

// libfLines: a step 2 value of several lines. -> the node; add(text, class) puts one line on it.
function libfLines() {
  const box = libpEl("div", "libf-lines");
  return { box, add: (text, cls) => box.appendChild(libpEl("span", cls || "", text)) };
}

// libfProgramsValue: the count, then what a person should know before adding: the amber lines first, then the muted ones and the links.
function libfProgramsValue(f) {
  const { box, add } = libfLines();
  const programs = libfObjs(f.programs);
  add(programs.length ? LIBF_PROGRAMS(programs.length) : LIB_SCRIPTS_NONE);
  const muted = [];
  for (const p of programs) {
    const name = libfShown(p.name);
    if (p.interp_in_box === false) add(libfNeedsLine(name, libfShown(p.interp)), "lib-warn");
    if (p.other_system === true) add(LIBF_WONT_RUN(name), "lib-warn");
    if (p.box_has === true) muted.push(libfBoxOwnLine(name));
  }
  for (const l of libfObjs(f.links)) {
    const target = libfShown(l.target);
    muted.push(LIBF_LINK(libfShown(l.name), target) + (l.outside === true ? LIBF_LINK_OUTSIDE(target) : ""));
  }
  if (f.probe_failed === true) muted.push(LIBF_PROBE_FAILED);
  if (f.partial === true) muted.push(LIBF_PARTIAL);
  for (const t of muted) add(t, "libf-muted");
  return box;
}

// libfSecretsValue: the files that look like secrets, each with View; null when there is nothing to say. A search that did not cover
// every file says so, with or without a file found.
function libfSecretsValue(f, view) {
  const files = libfObjs(f.secrets).filter((s) => libpStr(s.path) !== "");
  if (!files.length && f.secrets_partial !== true) return null;
  const { box, add } = libfLines();
  for (const s of files) {
    const shown = libfShown(s.path);
    const row = libpEl("span");
    row.appendChild(libpEl("span", "libf-mono", shown));
    const b = libpEl("button", "link", "View");
    b.type = "button";
    b.setAttribute("aria-label", "View " + shown);
    b.onclick = () => view(s.path, b);
    row.appendChild(b);
    box.appendChild(row);
  }
  if (files.length) add(LIBF_SECRETS_READ, "lib-warn");
  if (f.secrets_partial === true) add(LIBF_SECRETS_PARTIAL, "libf-muted");
  return box;
}

// libfKvs: step 2's grid.
function libfKvs(f, view) {
  const kvs = libpEl("div", "ac-kvs lib-kvs");
  libpKv(kvs, LIBF_ROW_KIND, LIBF_KIND_ONE.charAt(0).toUpperCase() + LIBF_KIND_ONE.slice(1));
  const folder = libfLines();
  folder.add(libfShown(f.path), "libf-mono");
  const state = f.not_shared && f.not_shared.state;
  if (state) folder.box.appendChild(libfShareLines(state, libpStr(f.path), { inAsk: true }));
  libpKv(kvs, LIBF_ROW_FOLDER, folder.box);
  libpKv(kvs, LIBF_ROW_PROGRAMS, libfProgramsValue(f));
  const secrets = libfSecretsValue(f, view);
  if (secrets) libpKv(kvs, LIBF_ROW_SECRETS, secrets);
  return kvs;
}

// libfKeeps: an add the server refused for what step 2 shows (a 409 or a 422) keeps it open with the server's words.
const libfKeeps = (e) => e.status === 409 || e.status === 422;

// libfStep: step 2 for a folder. A View closes the dialog, shows the file, and asks again with the typed name.
// -> "cancel" | "added" | {again: words} (back to step 1 with these words)
async function libfStep(res) {
  const f = res && res.folder && typeof res.folder === "object" ? res.folder : null;
  if (!f) return { again: LIB_BAD_ANSWER };
  const fileUrl = "/api/library/check/" + encodeURIComponent(res.check) + "/file?path=";
  let name = libpStr(res.name) || libpStr(f.name);
  const title = libpShowHidden(name) || LIBF_KIND;
  let note = "";
  for (;;) {
    let viewing = null;
    let settled = false;
    const view = async (rel, btn) => {
      const file = await withPending(btn, LIB_LOADING, () => libpFetchText(fileUrl + encodeURIComponent(rel)));
      if (settled) return; // the dialog was closed while the file loaded
      viewing = Object.assign({ path: libpShowHidden(rel) }, file);
      libpCloseAsk();
    };
    const nodes = [libfKvs(f, view)];
    const refusal = note ? libpHelp(note, true) : null;
    if (refusal) nodes.push(refusal);
    if (libpBusy()) return "cancel"; // opens nothing: the gate below must not touch another dialog's input
    const asked = askDialog({
      title: LIBF_STEP2_TITLE, body: "", extra: nodes, notes: [[LIBF_NOTE]], input: true, label: LIB_NAME_LABEL, value: name,
      confirmLabel: LIB_ADD_CONFIRM, cancelLabel: "Cancel", wide: true, cls: "lib-check",
    });
    const input = document.getElementById("ask-input");
    const ok = document.getElementById("ask-ok");
    if (input && ok) libpGate(ok, input);
    libpScrollTop();
    // A long list of programs would leave the refusal below the fold.
    if (refusal && refusal.scrollIntoView) refusal.scrollIntoView({ block: "nearest" });
    const r = await asked;
    settled = true;
    name = String(r.value).trim();
    if (viewing) {
      await libpFileDialog(title, [viewing]);
      continue;
    }
    if (r.outcome !== "confirm") return "cancel";
    note = "";
    try {
      // The server checks the folder again before it adds it: the page's Add button carries the pending line, as it does for the check.
      const btn = document.getElementById("set-act-library") || document.createElement("span");
      await withPending(btn, LIB_CHECKING, () => api("/api/library/add", libpPost({ check: res.check, name })));
    } catch (e) {
      if (!libpPartial(e) && libfKeeps(e)) { note = e.message; continue; }
      return libpAddFailed(e);
    }
    return "added";
  }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { LIBF_KIND, LIBF_KIND_ONE, LIBF_COLUMNS, LIBF_ADD_HELP, libfBoxOwnLine, libfNeedsLine, libfProgramsCell, libfCountPart, libfReachPart, libfLeftOutWord };
}
