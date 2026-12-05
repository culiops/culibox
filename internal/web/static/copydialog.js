"use strict";

// The private-copy conversion (#371): a git repo boxes only as a private copy (clone mode), so a boxed in-place start of a git folder
// is refused with `needs_copy`, and the New session dialog offers the conversion instead of a dead end. This file holds
//   - the pure half: what the dialog says (copyDialogModel), the profile change and the inplace_history question (cdSaveWithAck),
//     node-tested;
//   - the DOM half after it: the dialog (askDialog with the lk-* cards' classes, so desktop and phone both have a style), the
//     estimate fetches and the profile save. Every server string reaches the page as text, never as markup.
//
// Loaded as a classic script, so top-level names are shared globals: they are cd-/copyDialog-prefixed on purpose.

// The list of what a copy leaves out comes from tierpick.js (loaded before this file; one source, #387).
const CD_NOT_SEE = "The box will not see " + (typeof tierLeaves === "function" ? tierLeaves : require("./tierpick.js").tierLeaves)("or") + ".";
const CD_LFS = "Git LFS files arrive as pointer files.";
const CD_NO_DISK = "Not enough free disk";
const CD_HOME = "This folder is inside the git repo at your home directory. Pick Host, or move the folder out of that repo.";
const CD_HOME_UNKNOWN = "CuliBox could not tell whether this repo is your home directory. Pick Host, or update CuliBox.";
const CD_BODY = "The agent works on its own copy of the repo. Your files and checked-out branch are not touched. About 10 seconds after each agent turn, CuliBox adds or updates box/<branch> branches in your repo's .git for you to review. It does not merge them unless you turn that on in the profile.";
const CD_WORKTREE = "A linked git worktree cannot be boxed or copied.";
const CD_ACK_LABEL = "The .git folder here existed before any box ran in this folder.";
// CD_NAME_MAX: the longest name a profile made here gets. Inferred (not measured here) from abduco/socketpath.go: on darwin the
// session socket is /tmp/agent-box-<uid>-<8 hex>/abduco/<user>/<name>-<n>@<host>, 103 bytes in all, and a 25-character host
// and an 8-character user leave about 28 for the name.
const CD_NAME_MAX = 24;

// cdFmt: a byte count as people read it (upload.js's humanBytes, a global in the page and its export under node).
function cdFmt(n) {
  return (typeof humanBytes === "function" ? humanBytes : require("./upload.js").humanBytes)(n);
}

function cdNorm(p, home) {
  let s = String(p == null ? "" : p).trim();
  if (s === "") return "";
  if (home && (s === "~" || s.startsWith("~/"))) s = String(home) + s.slice(1);
  s = s.replace(/\/+$/, "");
  return s === "" ? "/" : s;
}

// cdUnder: p is root or a folder inside it (a sibling that shares a name prefix is not).
function cdUnder(p, root, home) {
  const a = cdNorm(p, home);
  const b = cdNorm(root, home);
  return a !== "" && b !== "" && (a === b || a.startsWith(b === "/" ? "/" : b + "/"));
}

// cdSizeLine: "Copy ≈ <git+tree> · free <free>". A partial walk (a very large repo) only knows a lower bound: "≥".
function cdSizeLine(est) {
  const total = (Number(est.git_bytes) || 0) + (Number(est.tree_bytes) || 0);
  const free = typeof est.free_bytes === "number" ? " · free " + cdFmt(est.free_bytes) : "";
  return "Copy " + (est.partial ? "≥" : "≈") + " " + cdFmt(total) + free;
}

// cdVMLine: the box VM's answer for the copy location (the estimate's `vm`, on a Mac only, #383) when a box could not write a
// copy there: the folder the server named and the one step that fixes it. The save would be refused for the same reason, so the
// dialog says it before Start, not after.
function cdVMLine(vm) {
  const f = String((vm && vm.folder) || "");
  switch (vm && vm.state) {
    case "pending":
      return f + " was added to the box VM folders but not applied yet. Apply it in Settings › VM folders (this restarts the box VM).";
    case "read_only":
      return f + " is a read-only box VM folder, and a copy needs read & write. Pick a location outside it.";
    default:
      return f + " is not shared with the box VM, so a box can’t use a copy there. Add it read & write in Settings › VM folders and apply (this restarts the box VM).";
  }
}

// cdChangesLine: what Start does to the profile itself, said before it is done (the save is permanent until the user edits it).
function cdChangesLine(name, repo) {
  return "This changes the profile " + String(name || "") + ": it will work on private copies of " + String(repo || "") + " from now on.";
}

// cdKeepsProfile: true when converting this profile in place would change something the source profile must keep, so the dialog
// makes a new profile instead and leaves the source as it is: a built-in or config-file profile (it cannot be edited), the one
// + Shell starts (every later shell would open in the copy), a Host profile (the save would switch it to Box), one that copies
// another repo (the save would replace that), one whose folder is elsewhere (the save would replace it).
// ctx = {home, profileName, shellProfile}.
function cdKeepsProfile(refusal, profile, ctx) {
  const r = refusal || {};
  const p = profile || {};
  const c = ctx || {};
  const name = c.profileName || p.name || "";
  if (p.editable === false) return true;
  if (c.shellProfile && name === c.shellProfile) return true;
  if (p.runtime === "host") return true;
  if (typeof p.clone_of === "string" && p.clone_of.trim() !== "" && cdNorm(p.clone_of, c.home) !== cdNorm(r.repo, c.home)) return true;
  return typeof p.default_cwd === "string" && p.default_cwd.trim() !== "" && !cdUnder(p.default_cwd, r.repo, c.home);
}

// cdNewProfileLine: what Start does when it makes a new profile: said before it is done, with the source named as unchanged.
function cdNewProfileLine(source, name, repo) {
  return "This makes a new profile, " + String(name || "") + ", with the settings of " + String(source || "") + ", that works on private copies of " +
    String(repo || "") + ". " + String(source || "") + " is not changed.";
}

// cdAlreadyLead: the line above the Use buttons (the desktop's form of cdAlreadyLine).
const cdAlreadyLead = "Already working on private copies of this repo:";

// cdAlreadyLine: the profiles that already work on private copies of this repo, so the user can pick one of them instead.
// The plain line is the phone's and Restart's: the desktop's New session shows Use buttons instead (copyDialogAsk).
function cdAlreadyLine(names) {
  return cdAlreadyLead + " " + (names || []).join(", ") + ". Pick one of them in New session to use its copy.";
}

// cdSlug: a name part as a copy-folder name is made of: runs of anything outside [A-Za-z0-9._-] become one "-", and the ends lose
// the "." and "-" a profile name may not start with or end on.
function cdSlug(s) {
  return String(s == null ? "" : s).replace(/[^A-Za-z0-9._-]+/g, "-").replace(/^[.-]+/, "").replace(/[-.]+$/, "");
}

// pfNewName: the name a new project gets from its folder (#414 spec 6): the folder's base name, slugged (cdSlug), "project" when
// nothing of it is left, cut to CD_NAME_MAX bytes without ending on "-" or ".", then "-2", "-3", ... until it is not in `taken`
// (the cut is made again for a suffix, so the whole name stays within CD_NAME_MAX). Existing names never change.
function pfNewName(folder, taken) {
  const last = String(folder || "").split("/").filter((x) => x !== "").pop();
  const base = (cdSlug(last) || "project").slice(0, CD_NAME_MAX).replace(/[-.]+$/, "");
  const used = new Set(taken || []);
  if (!used.has(base)) return base;
  for (let n = 2; ; n++) {
    const suffix = "-" + n;
    const cand = base.slice(0, CD_NAME_MAX - suffix.length).replace(/[-.]+$/, "") + suffix;
    if (!used.has(cand)) return cand;
  }
}

// cdNewProfileDir: the folder the new profile's copies go in: the server's suggested folder (<home>/box-clones/<profile>) with
// the new name in place of the profile's, "-2", "-3", ... while another profile has it. "" when there is no suggestion or no name.
function cdNewProfileDir(suggested, name, taken) {
  const s = String(suggested || "").replace(/\/+$/, "");
  const cut = s.lastIndexOf("/");
  if (s === "" || cut < 0 || !name) return "";
  const parent = s.slice(0, cut);
  const used = new Set((taken || []).map((x) => String(x).replace(/\/+$/, "")));
  let dir = parent + "/" + name;
  for (let n = 2; used.has(dir); n++) dir = parent + "/" + name + "-" + n;
  return dir;
}

// cdNewProfileDoc: the profile the dialog creates: the source as Duplicate copies it, on Box, a private copy of `repo` in `dir`.
// Its clone settings (clone_share, clone_no_auto_return, clone_merge_home) are for the source's own repo and stay behind; no
// ack_merge_home is ever sent. ack is the user's say-so the server asked for (ack_inplace_history). A fresh object.
function cdNewProfileDoc(src, name, repo, dir, ack) {
  const dup = typeof pfvDuplicateDoc === "function" ? pfvDuplicateDoc : require("./profileedit.js").pfvDuplicateDoc;
  const out = cdSavedDoc(dup(src, name, { tier: "box", boxAvailable: true }), repo, dir, ack);
  for (const k of ["clone_share", "clone_no_auto_return", "clone_merge_home"]) delete out[k];
  return out;
}

// copyDialogModel: what the conversion dialog shows and whether Start may go on.
//   refusal  the needs_copy body ({error, repo, suggested, worktree, inside, lfs}) or cdRefusalFromCheck's likeness
//   estimate POST /api/clone/estimate's answer, null while it is out or when it was refused (ctx.estimateError says why)
//   profile  the profile that would be converted (a ProfileView)
//   ctx      {home, ackAsked, estimateError, profileName, shellProfile, newName, repoProfiles}; home only expands a ~ in the
//            profile's own folder; profileName is the profile the save changes (the profile's own name when absent); shellProfile
//            is the one + Shell starts (window.shellProfile), which is never changed; newName is the name of the new profile made
//            when this one must stay as it is (cdKeepsProfile), repoProfiles the profiles that already copy this repo
// The refusal's git_home is the SERVER's verdict that the repo is the home directory (resolved paths): the page never compares
// paths for it, and a refusal without the flag (an older server) is not converted.
// -> {repo, suggested, body, lines, canConvert, needsAck, worktreeOnly, hostOnly, loading, newProfile, already}. `already` is
// the repoProfiles when a new profile would be made, else []: the desktop draws them as Use buttons (lines keeps the plain line).
// `hostOnly`: nothing here
// can be converted, so the only way on is Host (a linked worktree, or a folder inside the repo at the home directory). `body` is
// the dialog's text: what a copy is, and which profile it changes or makes. `newProfile` is the new profile's name, "" when the
// profile is converted in place; a profile that must stay as it is with no newName (an older caller) is not converted.
function copyDialogModel(refusal, estimate, profile, ctx) {
  const r = refusal || {};
  const p = profile || {};
  const c = ctx || {};
  const name = c.profileName || p.name || "";
  const m = {
    repo: r.repo || "", suggested: r.suggested || "", body: CD_BODY, lines: [], canConvert: false,
    needsAck: !!c.ackAsked, worktreeOnly: !!r.worktree, hostOnly: false, loading: false, newProfile: "", already: [],
  };
  if (r.worktree) {
    m.hostOnly = true;
    m.body = "";
    m.lines = [r.error || CD_WORKTREE];
    return m;
  }
  // A repo at ~ (a dotfiles repo) would copy the whole home directory. Only the server knows (git_home); no flag, no conversion.
  if (r.git_home !== false) {
    m.hostOnly = true;
    m.body = "";
    m.lines = [r.git_home === true ? CD_HOME : CD_HOME_UNKNOWN];
    return m;
  }
  const est = estimate || null;
  // The box VM cannot give a box this location (a Mac only: no vm in the answer elsewhere).
  const vmRefused = !!est && !!est.vm && est.vm.ok === false;
  if (est) {
    m.lines.push(cdSizeLine(est));
    if (vmRefused) m.lines.push(cdVMLine(est.vm));
    if (est.enough === false) m.lines.push(CD_NO_DISK);
  } else if (c.estimateError) {
    m.lines.push(String(c.estimateError));
  } else {
    m.loading = true;
  }
  m.lines.push(CD_NOT_SEE);
  if (r.lfs || (est && est.lfs)) m.lines.push(CD_LFS);
  const keep = cdKeepsProfile(r, p, c);
  m.newProfile = keep ? String(c.newName || "") : "";
  if (keep && Array.isArray(c.repoProfiles) && c.repoProfiles.length > 0) {
    m.already = c.repoProfiles.slice();
    m.lines.push(cdAlreadyLine(c.repoProfiles));
  }
  // What Start does, said before it is done: change this profile, or make a new one and leave this one alone.
  m.body = CD_BODY + (keep ? (m.newProfile !== "" ? " " + cdNewProfileLine(name, m.newProfile, r.repo) : "") : " " + cdChangesLine(name, r.repo));
  m.canConvert = !!est && est.enough !== false && !vmRefused && (!keep || m.newProfile !== "");
  return m;
}

// cdEstimateBody: the POST /api/clone/estimate body. `known` is an earlier full estimate of the same repo ({git_bytes, tree_bytes}):
// then only the free space at dir is asked (free_only), judged by the server against those sizes; the repo is not walked again.
function cdEstimateBody(repo, dir, known) {
  if (!known) return { of: repo, dir };
  return { of: repo, dir, free_only: true, git_bytes: Number(known.git_bytes) || 0, tree_bytes: Number(known.tree_bytes) || 0 };
}

// cdMergeFree: a free-space-only answer over the cached sizes: the sizes, partial and lfs are the full estimate's, the free space,
// the verdict and the box VM's answer (vm) the new answer's: all three are about the location, which may have changed.
function cdMergeFree(known, got) {
  const out = Object.assign({}, known, { free_bytes: got.free_bytes, enough: got.enough });
  delete out.vm;
  if (got.vm) out.vm = got.vm;
  return out;
}

// cdRefusalFromCheck: the refusal a spawn would get, built from /api/workspace/check's answer (asked with the profile's name), for the
// New session card path (nothing was refused yet). The suggested folder and the home verdict are the server's. null for a folder
// that is not git.
function cdRefusalFromCheck(check) {
  if (!check || typeof check.git_repo !== "string" || check.git_repo === "") return null;
  return {
    error: "", code: "needs_copy", repo: check.git_repo,
    suggested: typeof check.suggested === "string" ? check.suggested : "",
    worktree: check.git_worktree === true, inside: check.git_inside === true, lfs: false,
    git_home: typeof check.git_home === "boolean" ? check.git_home : undefined,
  };
}

// cdSavedDoc: the stored profile as a save that makes it a private copy: clone_of the repo, default_cwd the copy. rev and schema
// are the page's to add (withRev, withSchema); ack is the user's say-so the server asked for (ack_inplace_history).
function cdSavedDoc(doc, repo, dir, ack) {
  const out = Object.assign({}, doc, { clone_of: repo, default_cwd: dir });
  delete out.rev;
  delete out.schema;
  if (ack) out.ack_inplace_history = true;
  return out;
}

// cdIsInplaceHistory: the save was refused because the .git of clone_of may have been written by a box (400 inplace_history).
function cdIsInplaceHistory(err) {
  return !!err && err.status === 400 && (err.code === "inplace_history" || (!!err.body && err.body.code === "inplace_history"));
}

// cdIsMergeHomeAck: the save was refused because it turns clone_merge_home on and the user has not confirmed (400 merge_home_ack, #370).
function cdIsMergeHomeAck(err) {
  return !!err && err.status === 400 && (err.code === "merge_home_ack" || (!!err.body && err.body.code === "merge_home_ack"));
}

// cdMergeHomeDialog: the words of the dialog that opens when "Merge into the checked-out branch" is turned on, from the
// founder-approved copy (spec 5.5), re-approved 2026-11-26 with the guard's gaps named. repo is the profile's clone_of: text, never a replacement pattern.
function cdMergeHomeDialog(repo) {
  return {
    title: "Merge box work into your branch?",
    body: "The box's commits will land in the branch you have checked out in " + repo + ", with no review step. " +
      "Anything the box wrote then runs with your permissions when you or a tool runs it: a build, a test, a script. " +
      "CuliBox does not merge changes to files host tools load by themselves (.claude/, CLAUDE.md, .mcp.json, .envrc, mise, git config, attributes and hooks, editor tasks), " +
      "to the scripts and folders those files name, or flagged files (executables, links out of the repo, archives); those stay as box/<branch> for you to review. " +
      "It cannot follow what those scripts import from elsewhere in the repo, and your CI runs the box's workflow changes on your next push. " +
      "A dirty work tree is never touched.",
    confirmLabel: "Turn on",
    cancelLabel: "Cancel",
  };
}

// cdSaveWithAcks: run a profile save (send(acks) -> promise, acks = {inplace, merge}) and answer what the server asks:
// the .git history question (asks.inplace(message) -> promise of a yes) and the merge warning (asks.merge(message)). Each
// question is asked once; a yes sends the same save again with that ack. A no, a question with no asker, or a second
// refusal after the ack throws the refusal as it came, so the caller's own error line shows it.
async function cdSaveWithAcks(send, asks) {
  const acks = { inplace: false, merge: false };
  for (;;) {
    try {
      return await send(Object.assign({}, acks));
    } catch (e) {
      const which = !acks.inplace && cdIsInplaceHistory(e) ? "inplace" : !acks.merge && cdIsMergeHomeAck(e) ? "merge" : "";
      const ask = which && asks ? asks[which] : null;
      if (!ask || !(await ask(e.message))) throw e;
      acks[which] = true;
    }
  }
}

// cdSaveWithAck: the .git question alone (cdSaveWithAcks with one asker); send(ack) takes the one boolean.
function cdSaveWithAck(send, ask) {
  return cdSaveWithAcks((acks) => send(acks.inplace), { inplace: ask });
}

// --- the DOM part -------------------------------------------------------------------------------------------------
// Reads the page's globals (askDialog and askConfirm from shell.js, api and $ from app.js, withRev/withSchema/pfSchema from
// profileform.js, refreshProfilesQuiet) and draws into #ask-modal.

function cdEl(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

// cdAckBox: the "the .git existed before any box ran here" checkbox row. {node, input}.
function cdAckBox() {
  const input = cdEl("input");
  input.type = "checkbox";
  const label = cdEl("label", "lk-check");
  label.append(input, cdEl("span", "", CD_ACK_LABEL));
  const wrap = cdEl("div", "lk-trust");
  wrap.append(label);
  return { node: wrap, input };
}

// cdAskAck: the server refused a save with inplace_history. Its words, a box to tick (OK stays off until it is) and the same
// save again on yes. A question already open reads as no, which askDialog does too.
function cdAskAck(message) {
  const d = document.getElementById("ask-modal");
  if (!d || d.open) return Promise.resolve(false);
  const ack = cdAckBox();
  const p = askConfirm({
    title: "Use this folder's existing .git?", body: String(message || ""), extra: [ack.node], confirmLabel: "Confirm and save",
    focusCancel: true, cls: "lk-ask", wide: false,
  });
  const ok = document.getElementById("ask-ok");
  ok.disabled = true;
  ack.input.addEventListener("change", () => { ok.disabled = !ack.input.checked; });
  return p;
}

// cdAskMergeHome: the merge warning (spec 5.5) for the repo `repo`: Turn on resolves true, Cancel, Esc and a dialog already
// open resolve false. Cancel is where focus starts: the yes is never one keypress away. The one dialog both the profile form's
// checkbox and a save the server refused with merge_home_ack open.
function cdAskMergeHome(repo) {
  const d = document.getElementById("ask-modal");
  if (!d || d.open) return Promise.resolve(false);
  const m = cdMergeHomeDialog(repo);
  return askConfirm({ title: m.title, body: m.body, confirmLabel: m.confirmLabel, cancelLabel: m.cancelLabel, focusCancel: true, cls: "lk-ask", wide: false });
}

// cdSendProfile: a profile editor's save (POST or PUT of `body` to `path`) that answers the server's inplace_history question: the
// server's words and a box to tick, then the same save again with ack_inplace_history. Every editor sends its save through this, so
// a profile whose clone_of is a folder boxed in place before the record kept a flag can still be saved from any of them. A save
// the server refuses with merge_home_ack (clone_merge_home turned on, or its clone_of changed while on, with no ack: an old page, a
// path that skipped the form's dialog) opens the merge warning for the repo being saved and goes again with ack_merge_home.
function cdSendProfile(path, method, body) {
  return cdSaveWithAcks((acks) => {
    const extra = {};
    if (acks.inplace) extra.ack_inplace_history = true;
    if (acks.merge) extra.ack_merge_home = true;
    return api(path, {
      method, headers: { "Content-Type": "application/json" },
      body: JSON.stringify(Object.keys(extra).length ? Object.assign({}, body, extra) : body),
    });
  }, { inplace: cdAskAck, merge: () => cdAskMergeHome(body && body.clone_of) });
}

// cdConvertProfile: make the profile a private copy: read it, set clone_of and default_cwd, save it. cdSaveWithAck's `send`.
async function cdConvertProfile(name, repo, dir, ack) {
  const path = "/api/profiles/" + encodeURIComponent(name);
  const doc = await api(path);
  const body = withSchema(withRev(cdSavedDoc(doc, repo, dir, ack), doc), pfSchema.get());
  return api(path, { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
}

// cdCreateProfile: make a NEW profile that is a private copy of `repo`, from the settings of `source`: read the source, POST the copy
// (the create path pfv-new.js takes: the page's schema, no rev). The source is never written.
async function cdCreateProfile(source, name, repo, dir, ack) {
  const doc = await api("/api/profiles/" + encodeURIComponent(source));
  const body = withSchema(cdNewProfileDoc(doc, name, repo, dir, ack), pfSchema.get());
  return api("/api/profiles", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
}

// CD_ESTIMATE_TIMEOUT_MS: how long one estimate may take before the dialog says so (the server stops the walk at 5 s and the listing
// of a very large repo gets the rest of its 30 s; a location edit asks only for the free space).
const CD_ESTIMATE_TIMEOUT_MS = 15000;

// copyDialogAsk: the conversion dialog once. o = {profile, profileName, home, dir, ackAsked, note, hostOk, sizes}. Resolves
// {outcome: "confirm"|"host"|"cancel"|"use", dir, ack}. "host" only for a folder nothing here can convert, when Host is on offer.
// o.useOk (the desktop's New session only): the profiles already copying this repo are Use buttons, not a plain line; a press closes
// the dialog and answers {outcome: "use", profile}.
// The estimate is read for the location in the field, again 400 ms after it is edited; Start stays off until it says the copy fits.
// o.sizes (a Map, repo -> full estimate) keeps the repo's measured sizes across the dialog's openings: once the repo is measured, an
// edit of the location asks only for the free space there. A newer request aborts the one still out, and closing the dialog
// aborts the last.
async function copyDialogAsk(refusal, o) {
  // Another question is open: askDialog would answer cancel, and the controls below would be that question's.
  const card = document.getElementById("ask-modal");
  if (card && card.open) return { outcome: "cancel", dir: "", ack: false };
  const profile = o.profile || {};
  const sizes = o.sizes instanceof Map ? o.sizes : new Map();
  const shellProfile = typeof window !== "undefined" && window && typeof window.shellProfile === "string" ? window.shellProfile : "";
  const ctx = { home: o.home || "", ackAsked: !!o.ackAsked, estimateError: "", profileName: o.profileName || "", shellProfile,
    newName: o.newName || "", repoProfiles: Array.isArray(o.repoProfiles) ? o.repoProfiles : [] };
  let est = null;
  const first = copyDialogModel(refusal, null, profile, ctx);
  const nodes = [];
  const repoBox = cdEl("div", "lk-url", refusal.repo);
  nodes.push(cdEl("p", "lk-meta", first.hostOnly ? "This folder is in a git repo:" : "The box gets a private copy of this repo:"), repoBox);
  const lines = cdEl("div", "cd-lines");
  nodes.push(lines);
  // Desktop only: the phone gets no docs links. docslinks.js and drawerDesktop are page globals (a test page that lacks them draws none).
  if (typeof drawerDesktop === "function" && drawerDesktop() && typeof docsLinkEl === "function") nodes.push(docsLinkEl("How containment works", "docs/CLONE-MODE.md"));
  // The Use buttons take the plain line's place. Drawn once: the names do not change while the dialog is open.
  const useNames = o.useOk === true ? first.already : [];
  let picked = "";
  if (useNames.length > 0) {
    const useBox = cdEl("div", "cd-use");
    useBox.append(cdEl("p", "lk-meta", cdAlreadyLead));
    for (const n of useNames) {
      const b = cdEl("button", "btn btn-sm", "Use " + n);
      b.type = "button";
      b.addEventListener("click", () => {
        picked = n;
        const cancel = document.getElementById("ask-cancel");
        if (cancel) cancel.click();
      });
      useBox.append(b);
    }
    nodes.push(useBox);
  }
  // The note (a refused save, the server's question) only when there is one: an empty warning strip reads as a broken warning.
  if (o.note) {
    const note = cdEl("div", "lk-warn");
    note.append(cdEl("span", "lk-wt", String(o.note)));
    nodes.push(note);
  }
  const ack = first.needsAck ? cdAckBox() : null;
  if (ack) nodes.push(ack.node);

  const input = () => document.getElementById("ask-input");
  const ok = () => document.getElementById("ask-ok");
  const draw = () => {
    const m = copyDialogModel(refusal, est, profile, ctx);
    const plain = cdAlreadyLine(m.already);
    const kids = m.lines.filter((t) => !(useNames.length > 0 && t === plain)).map((t) => cdEl("p", "lk-meta", t));
    if (m.loading) kids.push(cdEl("p", "lk-meta", "Measuring the copy…"));
    lines.replaceChildren(...kids);
    if (!first.hostOnly && ok()) ok().disabled = !(m.canConvert && (!ack || ack.input.checked));
  };
  let seq = 0;
  let timer = null;
  let closed = false;
  let inflight = null; // the AbortController of the request still out
  const measure = async () => {
    if (closed) return;
    const mine = ++seq;
    if (inflight) inflight.abort();
    const ac = new AbortController();
    inflight = ac;
    let late = false;
    const deadline = setTimeout(() => { late = true; ac.abort(); }, CD_ESTIMATE_TIMEOUT_MS);
    const dir = input() ? input().value.trim() : "";
    const known = sizes.get(refusal.repo) || null;
    est = null;
    ctx.estimateError = "";
    let got = null;
    let err = "";
    try {
      got = await api("/api/clone/estimate", {
        method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify(cdEstimateBody(refusal.repo, dir, known)), signal: ac.signal,
      });
    } catch (e) {
      err = late ? "Measuring the copy took too long. Edit the location to try again." : e && e.message ? e.message : "Could not measure the copy.";
    } finally {
      clearTimeout(deadline);
      if (inflight === ac) inflight = null;
    }
    if (closed || mine !== seq) return; // the dialog is gone, or the location changed again
    if (got && !known) sizes.set(refusal.repo, got);
    est = got && known ? cdMergeFree(known, got) : got;
    ctx.estimateError = err;
    draw();
  };
  const onInput = () => {
    est = null;
    ctx.estimateError = "";
    draw(); // no estimate for this location yet: Start is off
    clearTimeout(timer);
    timer = setTimeout(measure, 400);
  };

  const hostOffer = first.hostOnly && !!o.hostOk;
  const opts = {
    cls: "lk-ask", wide: false, extra: nodes, hint: "",
    title: first.hostOnly ? "This folder cannot be copied" : "Work on a private copy?",
    body: first.body,
    confirmLabel: hostOffer ? "Use Host" : first.hostOnly ? "Close" : "Make the copy and start",
    cancelLabel: first.hostOnly ? "Close" : "Cancel", info: first.hostOnly && !hostOffer,
    input: !first.hostOnly, label: "Copy location", value: o.dir || (first.newProfile ? o.newDir : refusal.suggested) || "",
  };
  const asked = askDialog(opts);
  // askDialog has run up to showing the card: the controls exist now. Start waits for the estimate. The listener is this
  // opening's only: #ask-input outlives the dialog, and a listener left on it would measure again for a dialog that is gone.
  const field = input();
  if (field && !first.hostOnly) field.addEventListener("input", onInput);
  if (ack) ack.input.addEventListener("change", draw);
  draw();
  if (!first.hostOnly) measure();
  const r = await asked;
  closed = true;
  clearTimeout(timer);
  if (inflight) inflight.abort();
  if (field) field.removeEventListener("input", onInput);
  if (picked !== "") return { outcome: "use", dir: "", ack: false, profile: picked };
  if (hostOffer && r.outcome === "confirm") return { outcome: "host", dir: "", ack: false };
  if (first.hostOnly || r.outcome !== "confirm") return { outcome: "cancel", dir: "", ack: false };
  return { outcome: "confirm", dir: String(r.value || "").trim(), ack: !!(ack && ack.input.checked) };
}

// copyDialogRun: the whole conversion. Asks, then makes the profile a private copy (ack_inplace_history when the server asked about
// the .git and the user ticked the box) or, for a profile that must stay as it is (cdKeepsProfile), makes a NEW profile that is one
// and leaves this one unchanged. Says what happened: {dir} when the profile now holds the copy, {dir, profile} when a new profile
// does, {host: true} when the user chose Host, {use: name} when they pressed Use <name> for a copy that already exists (o.useOk; nothing
// is saved), null when they backed out. A save that fails comes back into the dialog with the
// server's words (a name taken meanwhile asks again with the next free one), and the repo is not measured again (o.sizes).
// o = {profileName, profile, home, hostOk, useOk}; o.profile is the ProfileView (editable, source, runtime, default_cwd).
async function copyDialogRun(refusal, o) {
  let ackAsked = false;
  let note = "";
  let dir = "";
  const sizes = new Map();
  for (;;) {
    // Read each turn: a name taken meanwhile is in the refreshed list.
    const list = typeof profiles !== "undefined" && Array.isArray(profiles) ? profiles : [];
    const shellProfile = typeof window !== "undefined" && window && typeof window.shellProfile === "string" ? window.shellProfile : "";
    const keep = cdKeepsProfile(refusal, o.profile, { home: o.home, profileName: o.profileName, shellProfile });
    let newName = "";
    let newDir = "";
    let repoProfiles = [];
    if (keep) {
      newName = pfNewName(refusal.repo, list.map((x) => x.name));
      newDir = cdNewProfileDir(refusal.suggested, newName, list.map((x) => cdNorm(x.default_cwd, o.home)).filter((x) => x !== ""));
      repoProfiles = list.filter((x) => typeof x.clone_of === "string" && cdNorm(x.clone_of, o.home) === cdNorm(refusal.repo, o.home)).map((x) => x.name);
    }
    const r = await copyDialogAsk(refusal, { profile: o.profile, profileName: o.profileName, home: o.home, hostOk: o.hostOk, useOk: o.useOk === true, dir, ackAsked, note, sizes, newName, newDir, repoProfiles });
    if (r.outcome === "host") return { host: true };
    if (r.outcome === "use" && typeof r.profile === "string" && r.profile !== "") return { use: r.profile };
    if (r.outcome !== "confirm") return null;
    dir = r.dir;
    try {
      if (keep) await cdCreateProfile(o.profileName, newName, refusal.repo, dir, r.ack);
      else await cdConvertProfile(o.profileName, refusal.repo, dir, r.ack);
      if (typeof refreshProfilesQuiet === "function") await refreshProfilesQuiet();
      return keep ? { dir, profile: newName } : { dir };
    } catch (e) {
      if (keep && e && e.status === 409 && (e.code === "profile_exists" || (e.body && e.body.code === "profile_exists"))) {
        // Taken meanwhile (another tab, a session): the list was behind. The next turn offers the next free name; the folder the dialog
        // offered goes with the old name, one the user typed stays.
        if (typeof refreshProfilesQuiet === "function") await refreshProfilesQuiet();
        note = e.message;
        if (dir === newDir) dir = "";
      } else if (cdIsInplaceHistory(e) && !ackAsked) {
        ackAsked = true;
        note = e.message;
      } else {
        note = (keep ? "Could not make the new profile: " : "Could not make this profile a private copy: ") + (e && e.message ? e.message : "no answer");
      }
    }
  }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    copyDialogModel, cdEstimateBody, cdMergeFree, cdVMLine, cdChangesLine, cdRefusalFromCheck, cdSavedDoc, cdIsInplaceHistory, cdSaveWithAck, cdSaveWithAcks, cdIsMergeHomeAck, cdMergeHomeDialog, cdSizeLine,
    cdKeepsProfile, pfNewName, cdNewProfileDir, cdNewProfileDoc, cdNewProfileLine, cdAlreadyLine, cdAlreadyLead,
    CD_NOT_SEE, CD_LFS, CD_NO_DISK, CD_HOME, CD_HOME_UNKNOWN, CD_ACK_LABEL, CD_BODY, CD_NAME_MAX,
  };
}
