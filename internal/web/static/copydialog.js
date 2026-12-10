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
const CD_HOME = "A folder inside the git repo at your home directory cannot be copied. Pick a project folder with its own git repo.";
const CD_HOME_UNKNOWN = "CuliBox could not tell whether this repo is your home directory. Pick Host, or update CuliBox.";
const CD_BODY = "The agent works on its own copy of the repo. Your files and checked-out branch are not touched. About 10 seconds after each agent turn, CuliBox adds or updates box/<branch> branches in your repo's .git for you to review. It does not merge them unless you turn that on in the project.";
const CD_WORKTREE = "A linked git worktree cannot be boxed or copied.";
// What to do when the server did not find the worktree's main checkout (New session only; Restart has no folder to change).
const CD_WORKTREE_PICK = "Pick the folder that holds the repo's .git directory.";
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

// cdVMWords: vmfolders.js's vmNotSharedText (the one source, #424). It loads after this file, so it is read at call time; a page where
// it did not load (or a test without it, which has no require either) still gets the plain sentence instead of a throw.
function cdVMWords(path, state) {
  if (typeof vmNotSharedText === "function") return vmNotSharedText(path, state);
  if (typeof exports === "object" && exports !== null) return require("./vmfolders.js").vmNotSharedText(path, state);
  return String(path == null ? "" : path) + " is not shared with the box VM";
}

// cdVMLine: the box VM's answer for the copy location (the estimate's `vm`, on a Mac only, #383) when a box could not write a
// copy there: the folder the server named and the one step that fixes it. The save would be refused for the same reason, so the
// dialog says it before Start, not after.
function cdVMLine(vm) {
  const f = String((vm && vm.folder) || "");
  switch (vm && vm.state) {
    case "pending":
      return cdVMWords(f, "pending") + ". Apply it in Settings › VM folders (this restarts the box VM).";
    case "read_only":
      return cdVMWords(f, "read_only") + ", and a copy needs read & write. Pick a location outside it.";
    default:
      return cdVMWords(f, "not_shared") + ", so a box can’t use a copy there. Add it read & write in Settings › VM folders and apply (this restarts the box VM).";
  }
}

// cdChangesLine: what Start does to the project itself, said before it is done (the save is permanent until the user edits it).
function cdChangesLine(name, repo) {
  return "This changes the project " + String(name || "") + ": it will work on private copies of " + String(repo || "") + " from now on.";
}

// cdKeepsProfile: true when converting this profile in place would change something the source profile must keep, so the dialog
// makes a new profile instead and leaves the source as it is: a built-in or config-file profile (it cannot be edited), the one
// + Shell starts (every later shell would open in the copy), one that copies another repo (the save would replace that), one whose
// folder is elsewhere (the save would replace it). A Host project on this repo is converted in place (#414 spec 7: it opens on Box
// from now on, and Host stays one click away). A Template is never converted (R3): cdStartPlan decides that before this is asked.
// ctx = {home, profileName, shellProfile}.
function cdKeepsProfile(refusal, profile, ctx) {
  const r = refusal || {};
  const p = profile || {};
  const c = ctx || {};
  const name = c.profileName || p.name || "";
  if (p.editable === false) return true;
  if (c.shellProfile && name === c.shellProfile) return true;
  if (typeof p.clone_of === "string" && p.clone_of.trim() !== "" && cdNorm(p.clone_of, c.home) !== cdNorm(r.repo, c.home)) return true;
  return typeof p.default_cwd === "string" && p.default_cwd.trim() !== "" && !cdUnder(p.default_cwd, r.repo, c.home);
}

// cdNewProfileLine: what Start does when it makes a new project: said before it is done, with the credentials it copies named (creds,
// tierUsesParts' words; the clause is left out when there are none) and the source named as unchanged.
function cdNewProfileLine(source, name, repo, creds) {
  const list = Array.isArray(creds) ? creds.filter((x) => typeof x === "string" && x !== "") : [];
  return "This makes a new project, " + String(name || "") + ", with the settings of " + String(source || "") +
    (list.length ? ", including its credentials (" + list.join(", ") + ")" : "") + ", that works on private copies of " +
    String(repo || "") + ". " + String(source || "") + " is not changed.";
}

// cdAlreadyLead: the line above the Use buttons (the desktop's form of cdAlreadyLine).
const cdAlreadyLead = "Already working on private copies of this repo:";

// cdAlreadyLine: the profiles that already work on private copies of this repo, so the user can pick one of them instead.
// The plain line is Restart's: New session (the desktop and the phone, R28) shows Use buttons instead (copyDialogAsk).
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

// cdTilde: a folder as the page shows it: under the home folder it starts with "~". Anything else, or no home, as it is.
function cdTilde(p, home) {
  const s = String(p == null ? "" : p);
  const h = String(home || "").replace(/\/+$/, "");
  if (h === "" || (s !== h && !s.startsWith(h + "/"))) return s;
  return "~" + s.slice(h.length);
}

// cdStartPlan: what Start does with a git folder on the Box · clone card (#414 spec 7), said under the cards before Start (`line`, and
// `segs` with the project's name in bold, mock-D1) and done by copyDialogRun:
//   make     a Template, and no project for this repo: a new project named after the repo folder (pfNewName), its copy in `dir`;
//   use      a Template, and one project that has a private copy of this repo: the session starts in that copy (`dir`);
//   choose   a Template, and several projects for this repo: the dialog's Use buttons (`already`); its Start makes `name`;
//   convert  an editable project (a Host one included) whose folder is this repo: changed in place to a private copy in `dir`. Also
//            a Template's one project for this repo when it has no copy yet (its default_cwd is the repo): `name` is that project,
//            used as a Template start would, after its copy is set up (a clone start without one is refused, session.go);
//   dialog   the rest of cdKeepsProfile's cases (built in, config.json, the + Shell profile, a copy of another repo, a folder elsewhere):
//            the dialog makes `name` with this project's settings, credentials included, after one explicit confirm;
//   ""       no git folder (the card is the caller's: it asks only for the clone card).
// A project "for this repo" has it as its clone_of or its default_cwd, and is a Project (pfKind): a Template is never the repo's
// project, so it is never used or converted for it (R3; a Template on ~ when the repo is the home folder). R3 also: the Template a
// Start begins on (pfKind, an empty default_cwd included) is never converted in place. "Host stays one click away" is said only while Host is (no host_block): nothing false on either tier (spec 3).
// o = {profile, profileName, kind, refusal, list, home, shellProfile}; kind is pfKind's when absent.
// -> {mode, name, dir, line, segs, already}.
function cdStartPlan(o) {
  const out = { mode: "", name: "", dir: "", line: "", segs: [], already: [] };
  const r = (o && o.refusal) || {};
  if (typeof r.repo !== "string" || r.repo === "") return out;
  const p = o.profile || {};
  const home = o.home || "";
  const name = o.profileName || p.name || "";
  const kindOf = typeof pfKind === "function" ? pfKind : require("./spawnpreview.js").pfKind;
  const kind = o.kind || kindOf(p, home);
  const list = (Array.isArray(o.list) ? o.list : []).filter((x) => x && typeof x.name === "string");
  const same = (a, b) => { const x = cdNorm(a, home); return x !== "" && x === cdNorm(b, home); };
  const dirsBut = (except) => list.filter((x) => x.name !== except).map((x) => cdNorm(x.default_cwd, home)).filter((x) => x !== "");
  const keeps = (x) => cdKeepsProfile(r, x, { home, profileName: x.name, shellProfile: o.shellProfile || "" });
  // The other projects for this repo that a Start can use: one with its copy, or one Start can convert (its folder is the repo).
  const usable = list.filter((x) => x.name !== name && kindOf(x, home) !== "template" && (same(x.clone_of, r.repo) || (same(x.default_cwd, r.repo) && !keeps(x))));
  const say = (mode, who, dir, segs) => Object.assign(out, { mode, name: who, dir, segs, line: segs.map((x) => (x.b !== undefined ? x.b : x.t)).join("") });
  const convert = (x) => {
    const dir = cdNewProfileDir(r.suggested, x.name, dirsBut(x.name));
    const host = typeof x.host_block === "string" && x.host_block !== "" ? "" : " Host stays one click away.";
    return say("convert", x.name, dir, [{ t: "Starting on Box makes " }, { b: x.name }, { t: " open on Box from now on (private copy kept in " + cdTilde(dir, home) + ")." + host }]);
  };
  const fresh = pfNewName(r.repo, list.map((x) => x.name));
  const freshDir = cdNewProfileDir(r.suggested, fresh, dirsBut(""));
  out.already = usable.map((x) => x.name);
  if (kind === "template") {
    if (usable.length === 1 && same(usable[0].clone_of, r.repo)) {
      const x = usable[0];
      return say("use", x.name, String(x.default_cwd || ""), [{ t: "Starting uses the project " }, { b: x.name }, { t: " (its private copy)." }]);
    }
    if (usable.length === 1) {
      out.already = [];
      return convert(usable[0]);
    }
    if (usable.length > 1) return Object.assign(out, { mode: "choose", name: fresh, dir: freshDir });
    // No folder to keep the copy in (no suggestion from the server): the dialog asks for the location.
    if (freshDir === "") return Object.assign(out, { mode: "dialog", name: fresh });
    return say("make", fresh, freshDir, [{ t: "Starting makes the project " }, { b: fresh }, { t: ": a git repo runs in a box as a private copy (kept in " + cdTilde(freshDir, home) + ")." }]);
  }
  if (!keeps(Object.assign({}, p, { name }))) {
    out.already = [];
    return convert(Object.assign({}, p, { name }));
  }
  return Object.assign(out, { mode: "dialog", name: fresh, dir: freshDir });
}

// cdQuietStart: R26. Start makes, uses or converts the project with no copy dialog only when the line under the cards said so before
// Start: `shown` is the start line on screen (tierStartLineShown; "" when none: no check yet, Host, or no plan), and it must be this
// plan's line, made at submit from the live list. A stale line (the list changed since it was painted) or none asks, and the dialog
// says the change in project words. choose and dialog always ask.
function cdQuietStart(plan, shown) {
  return !!plan && (plan.mode === "make" || plan.mode === "use" || plan.mode === "convert") && plan.line !== "" && typeof shown === "string" && shown === plan.line;
}

// cdNeedsDialog: one of the copy dialog's checks needs the user, so a Start that makes or converts the project asks first (#414 spec 7):
// a linked worktree or a folder inside the repo at home (or no home verdict: an older server), no estimate (refused, timed out), not
// enough free disk, or a copy location the box VM does not share (macOS, #383). LFS is a line under the cards, not a question.
function cdNeedsDialog(refusal, estimate) {
  const r = refusal || {};
  if (r.worktree === true || r.git_home !== false) return true;
  if (!estimate) return true;
  if (estimate.enough === false) return true;
  return !!estimate.vm && estimate.vm.ok === false;
}

// cdRollbackOK: a failed start may delete the project that Start made only when CuliBox itself refused it, with its JSON reason ({error}):
// nothing started. A failure with no such answer (the network dropped, a deadline, an abort, a proxy's page, a 502 that is not JSON) may
// have started the session, and deleting its project under it would break Restart (Review Focus 2).
function cdRollbackOK(err) {
  if (!err || err.name === "AbortError" || err.timedOut === true) return false;
  return typeof err.status === "number" && err.status >= 400 && !!err.body && typeof err.body === "object" && typeof err.body.error === "string";
}

// copyDialogModel: what the conversion dialog shows and whether Start may go on.
//   refusal  the needs_copy body ({error, repo, suggested, worktree, inside, lfs}) or cdRefusalFromCheck's likeness
//   estimate POST /api/clone/estimate's answer, null while it is out or when it was refused (ctx.estimateError says why)
//   profile  the profile that would be converted (a ProfileView)
//   ctx      {home, folderOk (New session: a refusal that cannot be copied gets folderStep/mainRepo), ackAsked, estimateError, profileName, shellProfile, newName, repoProfiles, mode, conns}; home only expands a ~ in
//            the profile's own folder; profileName is the profile the save changes (the profile's own name when absent); shellProfile
//            is the one + Shell starts (window.shellProfile), which is never changed; newName is the name of the new profile made
//            when this one must stay as it is, repoProfiles the profiles that already copy this repo; mode is cdStartPlan's ("convert"
//            changes the profile, any other mode makes newName; cdKeepsProfile decides when it is absent); conns is /api/meta's
//            aws_connections, for the credentials the new project's line names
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
    needsAck: !!c.ackAsked, worktreeOnly: !!r.worktree, hostOnly: false, loading: false, newProfile: "", already: [], vmLine: "", vmShare: null,
    mainRepo: "", folderStep: "",
  };
  // folderStep (New session only, c.folderOk): the one way forward that is not Host. "main": the server found the worktree's main checkout
  // (r.main_repo, a path on this machine, never the worktree itself), the button fills the folder with it. "choose": the folder field is
  // opened for the user. "" for Restart, which has no folder to change, and for a verdict the page cannot read (an older server).
  if (r.worktree) {
    m.hostOnly = true;
    m.body = "";
    m.lines = [r.error || CD_WORKTREE];
    if (c.folderOk === true) {
      if (typeof r.main_repo === "string" && r.main_repo.charAt(0) === "/" && r.main_repo !== r.repo) {
        m.folderStep = "main";
        m.mainRepo = r.main_repo;
      } else {
        m.folderStep = "choose";
        m.lines.push(CD_WORKTREE_PICK);
      }
    }
    return m;
  }
  // A repo at ~ (a dotfiles repo) would copy the whole home directory. Only the server knows (git_home); no flag, no conversion.
  if (r.git_home !== false) {
    m.hostOnly = true;
    m.body = "";
    m.lines = [r.git_home === true ? CD_HOME : CD_HOME_UNKNOWN];
    if (r.git_home === true && c.folderOk === true) m.folderStep = "choose";
    return m;
  }
  const est = estimate || null;
  // The box VM cannot give a box this location (a Mac only: no vm in the answer elsewhere).
  const vmRefused = !!est && !!est.vm && est.vm.ok === false;
  if (est) {
    m.lines.push(cdSizeLine(est));
    if (vmRefused) {
      m.vmLine = cdVMLine(est.vm);
      m.vmShare = est.vm; // the dialog draws "Share this folder…" under that line (a Mac only)
      m.lines.push(m.vmLine);
    }
    if (est.enough === false) m.lines.push(CD_NO_DISK);
  } else if (c.estimateError) {
    m.lines.push(String(c.estimateError));
  } else {
    m.loading = true;
  }
  m.lines.push(CD_NOT_SEE);
  if (r.lfs || (est && est.lfs)) m.lines.push(CD_LFS);
  const keep = c.mode ? c.mode !== "convert" : cdKeepsProfile(r, p, c);
  m.newProfile = keep ? String(c.newName || "") : "";
  if (keep && Array.isArray(c.repoProfiles) && c.repoProfiles.length > 0) {
    m.already = c.repoProfiles.slice();
    m.lines.push(cdAlreadyLine(c.repoProfiles));
  }
  // What Start does, said before it is done: change this project, or make a new one (naming the credentials it copies) and leave this
  // one alone. The credentials are the Host card's Uses words for the source, read on no machine login (tierpick.js, loaded first).
  const uses = typeof tierUsesParts === "function" ? tierUsesParts : require("./tierpick.js").tierUsesParts;
  const creds = keep && m.newProfile !== "" ? uses(p, { own: [], conns: c.conns }).map((x) => x.t) : [];
  m.body = CD_BODY + (keep ? (m.newProfile !== "" ? " " + cdNewProfileLine(name, m.newProfile, r.repo, creds) : "") : " " + cdChangesLine(name, r.repo));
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
// New session card path (nothing was refused yet). The suggested folder, the home verdict and LFS (the line under the cards) are the
// server's. null for a folder that is not git.
function cdRefusalFromCheck(check) {
  if (!check || typeof check.git_repo !== "string" || check.git_repo === "") return null;
  return {
    error: "", code: "needs_copy", repo: check.git_repo,
    suggested: typeof check.suggested === "string" ? check.suggested : "",
    worktree: check.git_worktree === true, inside: check.git_inside === true, lfs: check.git_lfs === true,
    git_home: typeof check.git_home === "boolean" ? check.git_home : undefined,
    ...(typeof check.main_repo === "string" && check.main_repo !== "" ? { main_repo: check.main_repo } : {}),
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

// cdConvertProfile: make the project a private copy in place: read it, set clone_of, default_cwd and runtime "box" (a Host project then
// opens on Box from now on, and a copy is refused on an explicit Host runtime), save it. cdSaveWithAck's `send`.
async function cdConvertProfile(name, repo, dir, ack) {
  const path = "/api/profiles/" + encodeURIComponent(name);
  const doc = await api(path);
  const body = withSchema(withRev(Object.assign(cdSavedDoc(doc, repo, dir, ack), { runtime: "box" }), doc), pfSchema.get());
  return api(path, { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
}

// cdCreateProfile: make a NEW profile that is a private copy of `repo`, from the settings of `source`: read the source, POST the copy
// (the create path pfv-new.js takes: the page's schema, no rev). The source is never written. -> {name, rev}: the rev it was created at,
// which a rollback deletes it with (cdRollback).
async function cdCreateProfile(source, name, repo, dir, ack) {
  const doc = await api("/api/profiles/" + encodeURIComponent(source));
  const body = withSchema(cdNewProfileDoc(doc, name, repo, dir, ack), pfSchema.get());
  const got = await api("/api/profiles", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  return { name, rev: got && typeof got.rev === "string" ? got.rev : "" };
}

// cdRollback: delete the project a Start made, when its start was refused (cdRollbackOK): DELETE with the rev it was created at, so a
// project edited since (another tab) is not deleted. Only the project goes: a private copy the start already wrote stays on disk, as
// Delete leaves one, and the next Start gets the same name and reuses it. Errors are swallowed. -> true when it was deleted.
async function cdRollback(made) {
  if (!made || typeof made.name !== "string" || made.name === "" || typeof made.rev !== "string" || made.rev === "") return false;
  try {
    await api("/api/profiles/" + encodeURIComponent(made.name) + "?rev=" + encodeURIComponent(made.rev), { method: "DELETE" });
    return true;
  } catch (_) {
    return false;
  }
}

// CD_ESTIMATE_TIMEOUT_MS: how long one estimate may take before the dialog says so (the server stops the walk at 5 s and the listing
// of a very large repo gets the rest of its 30 s; a location edit asks only for the free space).
const CD_ESTIMATE_TIMEOUT_MS = 15000;

// cdMeasure: the copy's estimate for `dir`, once, before a quiet Start (copyDialogRun's o.quiet) decides whether the dialog is needed.
// The answer is kept in `sizes` (the dialog then asks only for the free space). null when it failed or took too long: the dialog says why.
async function cdMeasure(repo, dir, sizes) {
  const ac = new AbortController();
  const deadline = setTimeout(() => ac.abort(), CD_ESTIMATE_TIMEOUT_MS);
  try {
    const got = await api("/api/clone/estimate", {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(cdEstimateBody(repo, dir, null)), signal: ac.signal,
    });
    if (got && sizes instanceof Map) sizes.set(repo, got);
    return got || null;
  } catch (_) {
    return null;
  } finally {
    clearTimeout(deadline);
  }
}

// copyDialogAsk: the conversion dialog once. o = {profile, profileName, home, dir, ackAsked, note, hostOk, sizes}. Resolves
// {outcome: "confirm"|"host"|"cancel"|"use", dir, ack}. "host" only for a folder nothing here can convert, when Host is on offer.
// o.folderOk (New session's; Restart passes none): a folder that cannot be copied (a linked worktree, the home repo) gets a button
// that changes the New session folder: "Use the main repo <path>" (answers {outcome: "main", dir}) or "Choose another folder" (answers
// {outcome: "choose"}). The button closes the dialog as a cancel, and the caller acts on the answer once the dialog is gone.
// o.useOk (New session's, on the desktop and the phone; Restart passes none): the profiles already copying this repo are Use buttons,
// not a plain line; a press closes the dialog and answers {outcome: "use", profile}.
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
  const ctx = { home: o.home || "", ackAsked: !!o.ackAsked, folderOk: o.folderOk === true, estimateError: "", profileName: o.profileName || "", shellProfile,
    newName: o.newName || "", repoProfiles: Array.isArray(o.repoProfiles) ? o.repoProfiles : [], mode: o.mode || "", conns: o.conns };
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
  // A step that changes the New session folder (folderOk only), drawn once: the refusal does not change while the dialog is open. The path
  // is the button's text (textContent), whatever it holds.
  let step = null;
  if (first.folderStep !== "") {
    const stepBox = cdEl("div", "cd-step");
    const b = cdEl("button", "btn btn-sm", first.folderStep === "main" ? "Use the main repo " + first.mainRepo : "Choose another folder");
    b.type = "button";
    if (first.folderStep === "main") b.title = first.mainRepo;
    b.addEventListener("click", () => {
      step = first.folderStep === "main" ? { outcome: "main", dir: first.mainRepo, value: "" } : { outcome: "choose", dir: "", value: "" };
      const cancel = document.getElementById("ask-cancel");
      if (cancel) cancel.click();
    });
    stepBox.append(b);
    nodes.push(stepBox);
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
    const kids = [];
    for (const t of m.lines) {
      if (useNames.length > 0 && t === plain) continue;
      kids.push(cdEl("p", "lk-meta", t));
      // "Share this folder…" right under the box VM's line. In New session the form is kept first (beforeShare, as the start refusal's
      // button does); the link then closes this dialog as a cancel and opens Settings > VM folders. Not drawn off a Mac.
      if (m.vmShare && t === m.vmLine && typeof vmShareLink === "function") {
        const link = vmShareLink(m.vmShare, typeof o.beforeShare === "function" ? "spawn" : "", { inAsk: true });
        if (link) {
          if (typeof o.beforeShare === "function") {
            const go = link.onclick;
            link.onclick = (e) => { o.beforeShare(); go(e); };
          }
          kids.push(link);
        }
      }
    }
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
  if (step) return { outcome: step.outcome, dir: step.dir, ack: false };
  if (hostOffer && r.outcome === "confirm") return { outcome: "host", dir: "", ack: false };
  if (first.hostOnly || r.outcome !== "confirm") return { outcome: "cancel", dir: "", ack: false };
  return { outcome: "confirm", dir: String(r.value || "").trim(), ack: !!(ack && ack.input.checked) };
}

// copyDialogRun: what Start does with the project for a git folder (cdStartPlan, #414 spec 7), then the dialog when it must ask. It makes
// the project a private copy in place (convert: ack_inplace_history when the server asked about the .git and the user ticked the box),
// or makes a NEW project that is one and leaves the source unchanged (make, choose, dialog), or picks a project that already has its
// copy (use). Says what happened: {dir} when the project in the form now holds the copy; {dir, profile} when another project does (a
// used one, or a Template's one project converted); {dir, profile, rev, created: true} when this Start made it (rev: the one it was
// created at, for cdRollback); {host: true} when the user chose Host; {use: name} when they pressed Use <name> in the dialog (o.useOk;
// nothing is saved); null when they backed out. A save that fails comes back into the dialog with the server's words (a name taken
// meanwhile asks again with the next free one), and the repo is not measured again (o.sizes).
// o.shown (New session's Start): the start line on screen. When it is this plan's line (cdQuietStart, R26), make, use and convert go
// with no dialog once the copy is measured and none of the dialog's checks needs the user (cdNeedsDialog); after one quiet try, every
// later turn asks. Otherwise (no line on screen; a stale line; Restart, which sends none) every plan asks, and use reads as
// choose.
// {folder: path} when they pressed Use the main repo and {choose: true} for Choose another folder (o.folderOk; nothing is saved; the
// caller changes the New session folder). o = {profileName, profile, home, hostOk, useOk, folderOk, shown, beforeShare}; o.profile is the ProfileView (editable, source, runtime, default_cwd).
// o.beforeShare (New session's): run before the box VM line's Share link closes the dialog (keep the form, close New session).
async function copyDialogRun(refusal, o) {
  let ackAsked = false;
  let note = "";
  let dir = "";
  let mayQuiet = true;
  const sizes = new Map();
  for (;;) {
    // Read each turn: a name taken meanwhile is in the refreshed list, and the plan follows it.
    const list = typeof profiles !== "undefined" && Array.isArray(profiles) ? profiles : [];
    const shellProfile = typeof window !== "undefined" && window && typeof window.shellProfile === "string" ? window.shellProfile : "";
    const conns = typeof awscEntries !== "undefined" && Array.isArray(awscEntries) ? awscEntries : [];
    const plan = cdStartPlan({ profile: o.profile, profileName: o.profileName, refusal, list, home: o.home, shellProfile });
    const quiet = mayQuiet && cdQuietStart(plan, o.shown);
    if (quiet && plan.mode === "use") return { dir: plan.dir, profile: plan.name };
    const convert = plan.mode === "convert";
    // The project a conversion changes: the one in the form, or (a Template's one project for this repo) that project.
    const target = convert ? plan.name : o.profileName;
    const targetProfile = convert && plan.name !== o.profileName ? list.find((x) => x.name === plan.name) || { name: plan.name } : o.profile;
    // The new project a make, choose or dialog Start makes: the folder's name and copy location, whatever the plan's mode.
    const newName = convert ? "" : pfNewName(refusal.repo, list.map((x) => x.name));
    const newDir = convert ? "" : cdNewProfileDir(refusal.suggested, newName, list.map((x) => cdNorm(x.default_cwd, o.home)).filter((x) => x !== ""));
    let r = null;
    if (quiet) {
      mayQuiet = false; // one quiet try: a check that needs the user, or a save that fails, asks
      const at = dir || plan.dir;
      const est = refusal.worktree === true || refusal.git_home !== false ? null : await cdMeasure(refusal.repo, at, sizes);
      if (!cdNeedsDialog(refusal, est)) r = { outcome: "confirm", dir: at, ack: false };
    }
    if (!r) {
      mayQuiet = false; // a Start the user was asked about never goes on without asking again
      r = await copyDialogAsk(refusal, {
        profile: targetProfile, profileName: target, home: o.home, hostOk: o.hostOk, useOk: o.useOk === true, folderOk: o.folderOk === true, dir: dir || (convert ? plan.dir : ""), ackAsked, note, sizes,
        newName, newDir, repoProfiles: convert ? [] : plan.already, mode: convert ? "convert" : "make", conns, beforeShare: o.beforeShare,
      });
    }
    if (r.outcome === "host") return { host: true };
    if (r.outcome === "main" && typeof r.dir === "string" && r.dir !== "") return { folder: r.dir };
    if (r.outcome === "choose") return { choose: true };
    if (r.outcome === "use" && typeof r.profile === "string" && r.profile !== "") return { use: r.profile };
    if (r.outcome !== "confirm") return null;
    dir = r.dir;
    try {
      if (convert) {
        await cdConvertProfile(target, refusal.repo, dir, r.ack);
        if (typeof refreshProfilesQuiet === "function") await refreshProfilesQuiet();
        return target === o.profileName ? { dir } : { dir, profile: target };
      }
      const made = await cdCreateProfile(o.profileName, newName, refusal.repo, dir, r.ack);
      if (typeof refreshProfilesQuiet === "function") await refreshProfilesQuiet();
      return { dir, profile: newName, rev: made.rev, created: true };
    } catch (e) {
      if (!convert && e && e.status === 409 && (e.code === "profile_exists" || (e.body && e.body.code === "profile_exists"))) {
        // Taken meanwhile (another tab, a session): the list was behind. The next turn offers the next free name; the folder the dialog
        // offered goes with the old name, one the user typed stays.
        if (typeof refreshProfilesQuiet === "function") await refreshProfilesQuiet();
        note = e.message;
        if (dir === newDir) dir = "";
      } else if (cdIsInplaceHistory(e) && !ackAsked) {
        ackAsked = true;
        note = e.message;
      } else {
        note = (convert ? "Could not make this project a private copy: " : "Could not make the new project: ") + (e && e.message ? e.message : "no answer");
      }
    }
  }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    copyDialogModel, cdEstimateBody, cdMergeFree, cdVMLine, cdChangesLine, cdRefusalFromCheck, cdSavedDoc, cdIsInplaceHistory, cdSaveWithAck, cdSaveWithAcks, cdIsMergeHomeAck, cdMergeHomeDialog, cdSizeLine,
    cdKeepsProfile, pfNewName, cdNewProfileDir, cdNewProfileDoc, cdNewProfileLine, cdAlreadyLine, cdAlreadyLead,
    cdStartPlan, cdNeedsDialog, cdRollbackOK, cdRollback, cdTilde, cdMeasure, cdQuietStart,
    CD_NOT_SEE, CD_LFS, CD_NO_DISK, CD_HOME, CD_HOME_UNKNOWN, CD_WORKTREE_PICK, CD_ACK_LABEL, CD_BODY, CD_NAME_MAX,
  };
}
