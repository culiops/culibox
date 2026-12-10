"use strict";

// The project page's Folder editor (#414 spec §8) and the private-copy part of its More settings editor (spec 5.5). The Folder block
// is the folder (the shared folder picker, wspicker.js) and where New session opens: Box (automatic: a private copy for a git repo,
// else in place) or Host, Host off whenever the one preselect rule would pick Box anyway (pfHostLock), with the reason said. A
// private copy's folder is the folder it copies (clone_of). The copy knobs (how it works on the folder, where the copy is kept,
// which files of the repo it shares read-only, whether finished work comes home by itself and merges) are More settings' (spec
// §8): pfv-advanced.js draws them with this file's pfwCopyDraw. What a save writes is profileedit.js's (pfvMergeBlock "folder", and
// "more" through wmFieldsToSend); this file draws the forms, keeps what the user has typed and says what the client refuses before
// the PUT. It registers the Folder editor with profilepage.js (pfvRegisterEditor), so it loads after it.
//
// Every top-level name here starts with pfw/PFW_ (the page scripts share one scope). Classic script:
// profilepage.js's helpers (pfvMk, pfvReg, pfvCard, pfvChanged, pfvPaint, ...), workmode.js's rules (wm*),
// profileform.js's contextPathsToText, pfHostLock and pfHostLockLine, and the factory createWsPicker are globals read at call time.
//
// The picker belongs to the form's nodes: each draw of the form builds a new one on the new input and the
// framework releases the old one (rec.disposers) when the form is drawn again, closed or dropped. So a
// change that does not alter what the form shows (a pick, typing a path, the copy's folder) never draws it
// again: that would replace the input the picker is bound to, and the dropdown with it.

const PFW_HINT_BOX = "A box cannot use your whole home or system folders.";
const PFW_HINT_HOST = "Where sessions start. A private copy needs a box.";
const PFW_HINT_SHARE = "Relative to the folder, one per line, at most 8.";

// What the copy fields hold while the block is on "Work in this folder": the profile's own, as opened, so
// "a private copy and back" is no change (see pfwPickMode).
const pfwCopyFields = (v) => ({ copyDir: v.copyDir, shareText: v.shareText, autoReturn: v.autoReturn, mergeHome: v.mergeHome, mergeAckRepo: v.mergeAckRepo });

const pfwHome = () => (typeof window !== "undefined" && window.HOME_DIR) || "";
const pfwUnavailable = () => (typeof cloneUnavailable === "string" ? cloneUnavailable : "");

// pfwValues: the private-copy part's starting values from the stored profile (the contract at the top of
// profileedit.js). A private copy's folder is clone_of and its own folder is default_cwd; for a profile
// that works in its folder, default_cwd is the folder.
function pfwValues(c) {
  const d = c.doc;
  const copy = wmModeOf(d) === "copy";
  const cwd = typeof d.default_cwd === "string" ? d.default_cwd : "";
  return {
    mode: copy ? "copy" : "folder",
    folder: copy ? d.clone_of : cwd,
    copyDir: copy ? cwd : "",
    shareText: contextPathsToText(d.clone_share),
    autoReturn: d.clone_no_auto_return !== true,
    // The merge switch (#370) and the repo whose warning the user confirmed in this form ("" for none). The save carries
    // ack_merge_home only while the folder still is that repo (pfwMergeValues).
    mergeHome: d.clone_merge_home === true,
    mergeAckRepo: "",
  };
}

// pfwFolderNow: the folder a save sends: the open Folder block's pending folder, else the one this block was opened with (r: More
// settings' values), read the way pfaBin reads More's pending command. The Folder block edits the folder and goes into the same
// save (merged last), so the merge dialog names this one and the ack is checked against it (#370: the ack names the repo the
// dialog showed).
function pfwFolderNow(r) {
  const fb = typeof pfvState !== "undefined" ? pfvState.edits.folder : null;
  const pending = fb && fb.values && typeof fb.values.folder === "string" ? fb.values.folder.trim() : "";
  return pending !== "" ? pending : String(r.folder || "");
}

// pfwMergeValues: the workspace values a save is built from, with the folder the save sends (pfwFolderNow): mergeAck is true only
// when the switch is on and the dialog the user confirmed named that folder (the Folder block can change it after the ack).
function pfwMergeValues(rec) {
  const r = rec.values;
  const folder = pfwFolderNow(r);
  const v = { mode: r.mode, folder, copyDir: r.copyDir, shareText: r.shareText, autoReturn: r.autoReturn, mergeHome: r.mergeHome };
  v.mergeAck = wmMergeAcked(r.mergeHome, r.mergeAckRepo, folder);
  return v;
}

// pfwSuggestion: where a copy of `folder` could live: ~/box-clones/<name>, never a folder another profile
// already writes (two profiles on one clone would share a .git).
function pfwSuggestion(folder) {
  const me = pfvState.doc ? pfvState.doc.name : "";
  const rows = typeof profiles !== "undefined" && Array.isArray(profiles) ? profiles : [];
  const taken = rows.filter((p) => p.name !== me).map((p) => p.default_cwd).filter(Boolean);
  return wmCopyDirSuggestion(folder, pfwHome(), taken);
}

// pfwFollow: a private copy whose own folder is still the one suggested (or empty) follows the folder: it is
// written for the user, so it is theirs to keep only once they have typed in it. A stored copy's folder is
// never replaced.
function pfwFollow(rec) {
  const v = rec.values;
  const ui = rec.ui;
  if (v.mode !== "copy" || (v.copyDir !== "" && v.copyDir !== ui.autoDir)) return;
  const dir = pfwSuggestion(v.folder);
  if (!dir) return;
  v.copyDir = dir;
  ui.autoDir = dir;
  if (ui.copyInput) ui.copyInput.value = dir;
}

// pfwPickMode: Work in this folder / Work on a private copy. The copy fields are kept for the way back,
// and the values go back to what they were opened with meanwhile, so a copy and back is no change. The
// refusals were about the other way's fields.
function pfwPickMode(rec, mode) {
  const v = rec.values;
  const ui = rec.ui;
  if (v.mode === mode) return;
  if (mode === "folder") {
    ui.copyStash = pfwCopyFields(v);
    Object.assign(v, ui.copyInit);
  } else {
    Object.assign(v, ui.copyStash || ui.copyInit);
  }
  v.mode = mode;
  pfwFollow(rec);
  rec.ferrs = [];
  pfvChanged(rec, "");
}

// pfwFolderChanged: the picker's value changed (a pick, a resolved or typed path, an emptied field).
function pfwFolderChanged(rec, path) {
  rec.values.folder = path;
  rec.ui.typed = undefined;
  pfwFollow(rec);
  rec.ui.clearFolder();
  pfvPaint();
}

// pfwText: a mono text control (a textarea when `area`), with the browser's helpers off.
function pfwText(area, id) {
  const e = pfvMk(area ? "textarea" : "input", "pfv-ctl pfv-ctl-mono" + (area ? " pfv-area" : ""));
  e.id = id;
  e.setAttribute("autocomplete", "off");
  e.setAttribute("spellcheck", "false");
  return e;
}

// pfwFolderBox: a folder control, the one every place that asks for a folder on the profile page builds (the Folder block
// here, the New profile and Duplicate page in pfv-new.js): the input and its dropdown, the shared picker (wspicker.js) on them,
// and the field around them. rec.values.folder is the folder it starts with; o: {errKey, label, hint, placeholder, onPick}:
// the key a refusal for it is drawn under, its label, the lines under it, a placeholder for an empty field, and what a pick, a
// resolved or typed path or an emptied field does. The picker belongs to the form's nodes: it is on the record while the form
// stands (rec.ui.folderPicker: the page's Esc layering asks whether its dropdown is open, pfvEscTarget) and released with the
// record's disposers, so the wiring is in this one place. rec.ui.typed is text a refused Save left in the field;
// rec.ui.clearFolder() takes the refusal away.
function pfwFolderBox(rec, o) {
  const v = rec.values;
  const ui = rec.ui;
  const input = pfwText(false, "pfv-f" + ++pfvUid);
  input.type = "text";
  if (o.placeholder) input.setAttribute("placeholder", o.placeholder);
  input.setAttribute("role", "combobox");
  input.setAttribute("aria-expanded", "false");
  input.setAttribute("aria-autocomplete", "list");
  const list = pfvMk("div", "pfv-wslist");
  list.id = input.id + "-list";
  list.setAttribute("role", "listbox");
  list.setAttribute("aria-label", "Directories");
  list.hidden = true;
  input.setAttribute("aria-controls", list.id);
  const note = pfvMk("p", "pfv-wsnote");
  note.hidden = true;
  const picker = createWsPicker({
    input, list,
    // An Esc that closes the list is not the page's to act on.
    keepEsc: true,
    // Each folder's path under its name, and the added workspace roots (#343 slice 4). This page is desktop only.
    paths: () => true,
    // The list is position: fixed and this page scrolls under it; New session's dialog never needed this.
    reanchor: true,
    // Opening the block puts focus here; the dropdown is for the user to ask for.
    openOnFocus: () => !ui.quiet,
    onPick: o.onPick,
    // The steady-state caption ("N project roots...") is for a dialog with room to spare; a problem is not.
    onNote: (text, idle) => { note.textContent = idle ? "" : text; note.hidden = idle || !text; },
  });
  ui.folderPicker = picker;
  rec.disposers.push(() => { if (ui.folderPicker === picker) ui.folderPicker = null; picker.destroy(); });
  picker.set(v.folder);
  // Text left over from a Save that refused it is still there to fix.
  if (ui.typed !== undefined) input.value = ui.typed;
  pfvReg(rec, "folder", input);
  const box = pfvFieldBox(rec, o.errKey, o.label, input, o.hint);
  input.addEventListener("input", () => { ui.typed = undefined; box.clear(); pfvPaint(); });
  box.append(note, list);
  ui.folderInput = input;
  ui.clearFolder = () => box.clear();
  return box;
}

// pfwModeField: the two ways of working on the folder, as cards.
// card is wmCardState's answer. A private copy is a box's: where it cannot be chosen the card stays, off, with its reason. A
// profile that is stored as a copy keeps its card on, even while the form is on the folder, so the way back is there.
function pfwModeField(rec, copy, card, storedCopy) {
  const off = card.copyDisabled && !copy && !storedCopy;
  const mk = (key, mode, title, text) => {
    const desc = pfvMk("span", "pfv-card-d", text);
    const lines = [desc];
    if (mode === "copy" && off) lines.push(pfvMk("span", "pfv-card-d", card.copyReason));
    return pfvCard(rec, key, {
      group: "pfv_mode", checked: copy === (mode === "copy"), disabled: mode === "copy" && off, title, chip: "", pick: () => pfwPickMode(rec, mode), lines,
    });
  };
  const fs = pfvMk("fieldset", "pfv-field pfv-choice");
  fs.append(
    pfvMk("legend", "pfv-flabel", "How it works on the folder"),
    mk("mode-folder", "folder", "Work in this folder", "It changes your files, as you would."),
    mk("mode-copy", "copy", "Work on a private copy", "It gets its own git copy. Your folder is untouched until work comes home."),
  );
  return fs;
}

// pfwVMCache: the box VM's answer for a copy location (#383, a Mac only: /api/clone/estimate's `vm`), per repo and location, for
// this page load: {state: "loading" | "done", vm} where vm is null when the answer has none (not a Mac, or it failed).
const pfwVMCache = new Map();

// pfwCopyVM: the VM answer for a copy of `of` at `dir`, from the cache; the first ask of a pair sends a free-space-only estimate (it
// reads nothing in the repo) and calls done(vm) once it has answered. null while there is nothing to say.
function pfwCopyVM(of, dir, done) {
  const repo = String(of || "").trim(), at = String(dir || "").trim();
  if (!repo.startsWith("/") || !at.startsWith("/") || typeof api !== "function") return null;
  const key = repo + "\n" + at;
  const have = pfwVMCache.get(key);
  if (have) return have.state === "done" ? have.vm : null;
  const ent = { state: "loading", vm: null };
  pfwVMCache.set(key, ent);
  Promise.resolve(api("/api/clone/estimate", {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ of: repo, dir: at, free_only: true, git_bytes: 0, tree_bytes: 0 }),
  })).then((got) => { ent.vm = got && got.vm && typeof got.vm === "object" ? got.vm : null; }, () => { ent.vm = null; })
    .then(() => { ent.state = "done"; if (typeof done === "function") done(ent.vm); });
  return null;
}

// pfwVMLine: the #383 line under the copy location when the box VM cannot give a box that folder ("" when it can, or nothing is known).
function pfwVMLine(vm) {
  return vm && vm.ok === false && typeof cdVMLine === "function" ? cdVMLine(vm) : "";
}

// pfwVMShare: "Share this folder…" for that line, from Settings (null off a Mac, when the VM can use the folder, or for a read-only
// VM folder, whose line says to pick a location outside it: vmShareLink, #424 host review).
function pfwVMShare(vm) {
  return vm && vm.ok === false && typeof vmShareLink === "function" ? vmShareLink(vm, "settings") : null;
}

// pfwCopyFieldNodes: where the copy is kept (with the box VM's #383 line when it cannot share that folder), the files it shares
// read-only, and bring-work-home.
function pfwCopyFieldNodes(rec, storedCopy) {
  const v = rec.values;
  const ui = rec.ui;
  const dir = pfwText(false, "pfv-f" + ++pfvUid);
  dir.type = "text";
  dir.value = v.copyDir;
  pfvReg(rec, "copy-dir", dir);
  const dirBox = pfvFieldBox(rec, "default_cwd", "Where the copy is kept", dir, [storedCopy ? "CuliBox created it on the first session." : "CuliBox creates it on the first session."]);
  const vmLine = pfvMk("p", "pfv-vmline");
  const vmBox = pfvMk("div"); // the sentence and, under it, "Share this folder…" (a Mac only), redrawn together
  const paintVM = () => {
    const vm = pfwCopyVM(v.folder, v.copyDir, () => { if (pfvState.edits[rec.id] === rec) paintVM(); });
    const text = pfwVMLine(vm);
    vmLine.textContent = text;
    vmLine.hidden = text === "";
    const link = text === "" ? null : pfwVMShare(vm);
    vmBox.replaceChildren(...(link ? [vmLine, link] : [vmLine]));
  };
  let vmTimer = null;
  dir.oninput = () => {
    v.copyDir = dir.value;
    dirBox.clear();
    pfvPaint();
    clearTimeout(vmTimer);
    vmTimer = setTimeout(paintVM, 400);
  };
  rec.disposers.push(() => clearTimeout(vmTimer));
  paintVM();
  dirBox.append(vmBox);
  ui.copyInput = dir;
  const share = pfwText(true, "pfv-f" + ++pfvUid);
  share.value = v.shareText;
  share.setAttribute("placeholder", "CLAUDE.md");
  pfvReg(rec, "share", share);
  const shareBox = pfvFieldBox(rec, "clone_share", "Files to share from your repo, read-only", share, [PFW_HINT_SHARE]);
  share.oninput = () => { v.shareText = share.value; shareBox.clear(); pfvPaint(); };
  const lab = pfvMk("label", "pfv-check");
  const cb = pfvMk("input");
  cb.type = "checkbox";
  cb.checked = v.autoReturn === true;
  pfvReg(rec, "auto-return", cb);
  lab.append(cb, pfvMk("span", "pfv-check-t", "Bring work home automatically"));
  // Merge into the checked-out branch (#370): only with automatic return (the server refuses the pair). Checking it asks first
  // (the warning, spec 5.5); Cancel unchecks it. Unchecking automatic return unchecks and disables it.
  const mlab = pfvMk("label", "pfv-check");
  const mcb = pfvMk("input");
  mcb.type = "checkbox";
  // Disabled: the box and its label are both dimmed (.pfv-off), so the row does not look like one that works.
  const paintMerge = (autoReturn, mergeHome) => {
    const st = wmMergeSwitch(autoReturn, mergeHome);
    mcb.checked = st.checked;
    mcb.disabled = st.disabled;
    mlab.title = st.title;
    mlab.classList.toggle("pfv-off", st.disabled);
  };
  paintMerge(v.autoReturn, v.mergeHome);
  pfvReg(rec, "merge-home", mcb);
  mlab.append(mcb, pfvMk("span", "pfv-check-t", "Merge into the checked-out branch"));
  cb.onchange = () => {
    v.autoReturn = cb.checked;
    if (!cb.checked) {
      v.mergeHome = false;
      v.mergeAckRepo = "";
    }
    paintMerge(cb.checked, v.mergeHome);
    rec.nudge = false;
    pfvPaint();
  };
  mcb.onchange = async () => {
    if (mcb.checked) {
      // Not on until the warning is confirmed: the dialog is modal, and the form stays as it was while it is open. It names the
      // repo the save sends (pfwFolderNow), so with no folder there is nothing to ask about: the box stays off (the folder field
      // says what is missing).
      const got = await wmMergeTurnOn(pfwFolderNow(v), cdAskMergeHome);
      v.mergeHome = got.mergeHome;
      v.mergeAckRepo = got.ackRepo;
      mcb.checked = got.mergeHome;
    } else {
      v.mergeHome = false;
      v.mergeAckRepo = "";
    }
    rec.nudge = false;
    pfvPaint();
  };
  const out = [dirBox, shareBox, lab, mlab];
  const err = pfvFerr(rec, "clone_no_auto_return");
  if (err) {
    const words = pfvMk("p", "pfv-ferr", err);
    pfvBad(rec, cb, words);
    out.push(words);
  }
  const merr = pfvFerr(rec, "clone_merge_home");
  if (merr) {
    const words = pfvMk("p", "pfv-ferr", merr);
    pfvBad(rec, mcb, words);
    out.push(words);
  }
  return out;
}

// pfwCopyDraw: the private-copy part of More settings: how it works on the folder and, for a private copy, its knobs. The folder
// itself is the Folder block's (pfwFolderDraw); rec.values.folder is the one the block was opened with. Desk (#397) fixes its folder,
// so its block has no copy part at all.
function pfwCopyDraw(rec, c) {
  const v = rec.values;
  const ui = rec.ui;
  if (typeof dkBlockLocked === "function" && c.view && dkBlockLocked(c.view, "workspace")) return [];
  const copy = v.mode === "copy";
  const storedCopy = wmModeOf(c.doc) === "copy";
  const card = wmCardState({ runtime: c.tier, mode: v.mode, unavailable: pfwUnavailable(), locked: false });
  if (!ui.copyInit) ui.copyInit = pfwCopyFields(v);
  const out = [];
  // A control the user cannot use is not drawn, and its absence is said in one sentence. A profile that already is a
  // copy keeps both ways and the warning: switching it away is the user's to do.
  if (!card.copyDisabled || storedCopy || c.tier === "host") {
    out.push(pfwModeField(rec, copy, card, storedCopy));
    if (card.hint) out.push(pfvMk("p", "pfv-hint", card.hint));
  } else if (c.tier !== "host") {
    out.push(pfvMk("p", "pfv-hint", "Private copies are not available on this instance: " + pfwUnavailable() + "."));
  }
  const gone = wmSwitchNote(storedCopy ? "copy" : "folder", v.mode, storedCopy ? c.doc.default_cwd : "", pfwHome());
  if (gone) out.push(pfvMk("p", "pfv-hint", gone));
  if (copy) out.push(...pfwCopyFieldNodes(rec, storedCopy));
  return out;
}

// pfwCopyCheck: what the client refuses of the private-copy part before the PUT: a private copy needs both folders, and the copy's
// folder is a full path. {field, text} or null; the text is the words of today's form (wmFormError) or the spec's for a path.
function pfwCopyCheck(rec) {
  const v = rec.values;
  const bad = wmFormError(v.mode, { folder: v.folder, copyDir: v.copyDir });
  if (bad) return { field: String(v.folder || "").trim() === "" ? "clone_of" : "default_cwd", text: bad };
  if (v.mode === "copy" && !String(v.copyDir || "").trim().startsWith("/")) return { field: "default_cwd", text: PFE_RELATIVE_PATH };
  return null;
}

// --- the Folder block ---------------------------------------------------------------------------------------------------

// The seg's line for each choice (drafts, #414: spec §8 "Box (automatic: a private copy for a git repo, else in place)").
const PFW_BOX_LINE = "Automatic: a private copy for a git repo, else in place.";
const PFW_HOST_LINE = PFV_HOST_LINE;
const PFW_TIER_LABEL = "New session opens on";

// pfwHostLock: why New session opens on Box whatever is saved (profileform.js pfHostLock over the project's list row): [] when Host can
// be the project's tier.
function pfwHostLock(c) {
  return typeof pfHostLock === "function" ? pfHostLock(c.view) : [];
}

// pfwFolderValues: the folder (a private copy's is the folder it copies) and the tier New session opens on: the stored one, or Box
// when the rule picks Box anyway (Host is off then, and a save of this block writes what it shows).
function pfwFolderValues(c) {
  const d = c.doc;
  const copy = wmModeOf(d) === "copy";
  const folder = copy ? d.clone_of : typeof d.default_cwd === "string" ? d.default_cwd : "";
  return { folder, tier: pfwHostLock(c).length ? "box" : c.tier };
}

// pfwFolderDraw: the folder field (read-only words on Desk, which fixes it) and the "New session opens on" seg.
function pfwFolderDraw(rec, c) {
  const v = rec.values;
  const ui = rec.ui;
  const copy = wmModeOf(c.doc) === "copy";
  const out = [];
  const locked = typeof dkBlockLocked === "function" && c.view && dkBlockLocked(c.view, "workspace");
  if (locked) {
    const p = pfvMk("p", "pfv-main");
    p.append(...pfvMonoNodes(v.folder ? shortPath(v.folder) : "No folder", []));
    out.push(p);
  } else {
    out.push(pfwFolderBox(rec, {
      errKey: copy ? "clone_of" : "default_cwd", label: copy ? "Folder to copy" : "Folder", hint: [c.tier === "host" ? PFW_HINT_HOST : PFW_HINT_BOX],
      onPick: (path) => pfwFolderChanged(rec, path),
    }));
  }
  out.push(pfwTierField(rec, c));
  // Focus goes to the folder when the block opens, without opening the dropdown; on Desk to the seg.
  if (!locked) rec.first = { focus() { ui.quiet = true; try { ui.folderInput.focus(); } finally { ui.quiet = false; } } };
  return out;
}

// pfwTierField: Box or Host. Host is off, with its reason under the seg and as its title, whenever the rule picks Box anyway (#359:
// the locked rule, shown honestly). Choosing Host on a Box project is a way out of the container: Save then asks first.
function pfwTierField(rec, c) {
  const v = rec.values;
  const lock = pfwHostLock(c);
  const why = lock.length ? pfHostLockLine(lock) : "";
  const seg = pfvSegCtl(rec, "runtime", ["box", "host"], v.tier, (tier) => {
    v.tier = tier;
    rec.ferrs = rec.ferrs.filter((e) => !pfvFieldIs(e.field, "box_only"));
    pfvChanged(rec, "runtime");
  }, (t) => (t === "host" ? "Host" : "Box"));
  const host = Array.from(seg.children).find((b) => b.dataset.segvalue === "host");
  if (host && why) {
    host.disabled = true;
    host.setAttribute("title", why);
  }
  const hint = [];
  if (why) hint.push(why);
  else hint.push(v.tier === "host" ? PFW_HOST_LINE : PFW_BOX_LINE);
  if (!c.boxAvailable && v.tier !== "host") hint.push(" " + pfvUnavailable(c.reason).line);
  return pfvFieldBox(rec, "runtime", PFW_TIER_LABEL, seg, hint, "fieldset");
}

// pfwFolderCheck: what the client refuses before the PUT. The folder field must show the folder it holds (a half-typed search is not
// one), a private copy needs the folder it copies, and Host is refused for a project the rule keeps on Box (the seg has it off; a
// stale page could still send it) or one locked to Box.
function pfwFolderCheck(rec, c) {
  const v = rec.values;
  const ui = rec.ui;
  const copy = wmModeOf(c.doc) === "copy";
  const field = copy ? "clone_of" : "default_cwd";
  if (ui.folderInput && ui.folderInput.value.trim() !== String(v.folder || "")) {
    ui.typed = ui.folderInput.value;
    return { field, text: PFE_RELATIVE_PATH };
  }
  if (copy && String(v.folder || "").trim() === "") return { field, text: wmFormError("copy", { folder: "", copyDir: c.doc.default_cwd }) };
  if (v.tier === "host" && c.tier !== "host") {
    if (c.doc.box_only === true) return { field: "box_only", text: PFV_BOX_ONLY_HOST };
    if (pfvHostRefusal(c.doc)) return { field: "runtime", text: pfvHostRefusal(c.doc) };
  }
  return null;
}

// Choosing Host on a project that is not saved as Host: Save is the way into it, and it asks (pfvConfirmHost).
const pfwToHost = (rec, c) => rec.values.tier === "host" && c.tier !== "host";

pfvRegisterEditor("folder", {
  values: pfwFolderValues,
  merge: (rec, c) => ({ folder: rec.values.folder, tier: rec.values.tier, boxAvailable: c.boxAvailable }),
  draw: pfwFolderDraw,
  check: pfwFolderCheck,
  saveLabel: (rec, c) => (pfwToHost(rec, c) ? "Save as host…" : ""),
  // What a forced close keeps with the edit (see PFV_EDITORS): the text a refused Save left in the folder field. Not the picker.
  keep: ["typed"],
  fields: true,
});
