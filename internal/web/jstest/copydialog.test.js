"use strict";
// The private-copy conversion dialog's pure half (#371): what it says, when Start is allowed, how the profile is changed and how
// the inplace_history question is asked. The DOM half (copydialog.js, below the pure part) is exercised by hand.
const test = require("node:test");
const assert = require("node:assert");
const {
  copyDialogModel, cdEstimateBody, cdMergeFree, cdChangesLine, cdRefusalFromCheck, cdSavedDoc, cdIsInplaceHistory, cdSaveWithAck, cdSaveWithAcks, cdIsMergeHomeAck, cdMergeHomeDialog, cdSizeLine,
  cdVMLine, cdKeepsProfile, pfNewName, cdNewProfileDir, cdNewProfileDoc, cdNewProfileLine, cdAlreadyLine, cdAlreadyLead,
  cdStartPlan, cdNeedsDialog, cdRollbackOK, cdTilde, cdQuietStart,
  CD_NOT_SEE, CD_LFS, CD_NO_DISK, CD_HOME, CD_HOME_UNKNOWN, CD_WORKTREE_PICK, CD_ACK_LABEL, CD_BODY, CD_NAME_MAX,
} = require("../static/copydialog.js");

const MB = 1 << 20;
const GB = 1 << 30;
const refusal = { error: "a git repo boxes as a private copy", code: "needs_copy", repo: "/home/u/repo", suggested: "/home/u/box-clones/claude", worktree: false, inside: false, lfs: false, git_home: false };
const est = { git_bytes: 100 * MB, tree_bytes: 50 * MB, free_bytes: 10 * GB, enough: true, partial: false, lfs: false };
const plain = { name: "claude" };
const home = "/home/u";

test("a plain repo: the copy can be made, with its size, free space and what the box will not see", () => {
  const m = copyDialogModel(refusal, est, plain, { home });
  assert.strictEqual(m.repo, "/home/u/repo");
  assert.strictEqual(m.suggested, "/home/u/box-clones/claude");
  assert.strictEqual(m.canConvert, true);
  assert.strictEqual(m.needsAck, false);
  assert.strictEqual(m.worktreeOnly, false);
  assert.deepStrictEqual(m.lines, ["Copy ≈ 150.0 MB · free 10.0 GB", "The box will not see uncommitted, untracked or gitignored files."]);
  assert.strictEqual(CD_NOT_SEE, m.lines[1]);
});

test("cdSizeLine: git + tree, human readable; a partial walk says at least; no free figure leaves it out", () => {
  assert.strictEqual(cdSizeLine(est), "Copy ≈ 150.0 MB · free 10.0 GB");
  assert.strictEqual(cdSizeLine({ ...est, partial: true }), "Copy ≥ 150.0 MB · free 10.0 GB");
  assert.strictEqual(cdSizeLine({ git_bytes: 1, tree_bytes: 2 }), "Copy ≈ 3 bytes");
});

test("a linked worktree: the refusal text, no conversion, Host only", () => {
  const m = copyDialogModel({ ...refusal, worktree: true, error: "this folder is a linked git worktree" }, est, plain, { home });
  assert.strictEqual(m.worktreeOnly, true);
  assert.strictEqual(m.canConvert, false);
  assert.deepStrictEqual(m.lines, ["this folder is a linked git worktree"]);
});

test("a linked worktree with the main repo found: the reason, and the main repo as the folder to use (New session only)", () => {
  const wt = { ...refusal, repo: "/home/u/repo-wt", worktree: true, error: "this folder is a linked git worktree", main_repo: "/home/u/repo" };
  const m = copyDialogModel(wt, est, plain, { home, folderOk: true });
  assert.strictEqual(m.folderStep, "main");
  assert.strictEqual(m.mainRepo, "/home/u/repo");
  assert.deepStrictEqual(m.lines, ["this folder is a linked git worktree"], "no second sentence: the button says it");
  assert.strictEqual(m.canConvert, false);
  // Restart has no folder to change: the text as before, no step.
  const r = copyDialogModel(wt, est, plain, { home });
  assert.strictEqual(r.folderStep, "");
  assert.strictEqual(r.mainRepo, "");
  assert.deepStrictEqual(r.lines, ["this folder is a linked git worktree"]);
});

test("a linked worktree whose main repo the server did not find: say which folder to pick, and offer to choose one", () => {
  const wt = { ...refusal, worktree: true, error: "this folder is a linked git worktree" };
  const m = copyDialogModel(wt, est, plain, { home, folderOk: true });
  assert.strictEqual(m.folderStep, "choose");
  assert.strictEqual(m.mainRepo, "");
  assert.deepStrictEqual(m.lines, ["this folder is a linked git worktree", CD_WORKTREE_PICK]);
  assert.strictEqual(CD_WORKTREE_PICK, "Pick the folder that holds the repo's .git directory.");
  assert.deepStrictEqual(copyDialogModel(wt, est, plain, { home }).lines, ["this folder is a linked git worktree"], "Restart: no step");
  // A main_repo that is not a path (or is the worktree itself) is not offered.
  for (const bad of ["", null, 5, "relative/x", wt.repo]) {
    assert.strictEqual(copyDialogModel({ ...wt, main_repo: bad }, est, plain, { home, folderOk: true }).folderStep, "choose", String(bad));
  }
});

test("a folder in the home repo: the new sentence, and a way to choose another folder (New session only); an unknown verdict adds none", () => {
  const h = { ...refusal, git_home: true, inside: true };
  assert.strictEqual(copyDialogModel(h, est, plain, { home, folderOk: true }).folderStep, "choose");
  assert.strictEqual(copyDialogModel(h, est, plain, { home }).folderStep, "");
  assert.deepStrictEqual(copyDialogModel(h, est, plain, { home, folderOk: true }).lines, [CD_HOME]);
  const old = { ...refusal };
  delete old.git_home;
  assert.strictEqual(copyDialogModel(old, est, plain, { home, folderOk: true }).folderStep, "");
  assert.strictEqual(copyDialogModel(refusal, est, plain, { home, folderOk: true }).folderStep, "", "a copyable repo has no step");
});

test("LFS from the refusal or from the estimate adds the pointer-file line", () => {
  assert.ok(copyDialogModel({ ...refusal, lfs: true }, est, plain, { home }).lines.includes(CD_LFS));
  assert.ok(copyDialogModel(refusal, { ...est, lfs: true }, plain, { home }).lines.includes(CD_LFS));
  assert.strictEqual(CD_LFS, "Git LFS files arrive as pointer files.");
  assert.ok(!copyDialogModel(refusal, est, plain, { home }).lines.includes(CD_LFS));
});

test("not enough free disk: said, and no conversion", () => {
  const m = copyDialogModel(refusal, { ...est, enough: false, free_bytes: 100 * MB }, plain, { home });
  assert.strictEqual(m.canConvert, false);
  assert.ok(m.lines.includes(CD_NO_DISK));
  assert.strictEqual(CD_NO_DISK, "Not enough free disk");
});

test("the server's git_home verdict decides: a home repo is never converted, whatever the page's own home says", () => {
  const m = copyDialogModel({ ...refusal, git_home: true, inside: true }, est, plain, { home });
  assert.strictEqual(m.canConvert, false);
  assert.strictEqual(m.hostOnly, true);
  assert.deepStrictEqual(m.lines, [CD_HOME]);
  assert.strictEqual(CD_HOME, "A folder inside the git repo at your home directory cannot be copied. Pick a project folder with its own git repo.");
  // The same with a home the page has not loaded (or a symlinked one): the page's own comparison is not consulted.
  assert.strictEqual(copyDialogModel({ ...refusal, git_home: true }, est, plain, { home: "" }).canConvert, false);
  assert.strictEqual(copyDialogModel({ ...refusal, git_home: true, repo: "/elsewhere/real-home" }, est, plain, { home }).canConvert, false);
  // A repo whose path equals the page's home string but that the server says is not home converts: the server decides.
  assert.strictEqual(copyDialogModel({ ...refusal, repo: "/home/u", git_home: false }, est, plain, { home }).canConvert, true);
});

test("a refusal without git_home (an older server) is not converted", () => {
  const old = { ...refusal };
  delete old.git_home;
  const m = copyDialogModel(old, est, plain, { home });
  assert.strictEqual(m.canConvert, false);
  assert.strictEqual(m.hostOnly, true);
  assert.deepStrictEqual(m.lines, [CD_HOME_UNKNOWN]);
});

const KEEP = [
  [{ ...plain, editable: false, source: "builtin" }, {}],
  [{ ...plain, editable: false, source: "config" }, {}],
  [{ name: "zsh" }, { profileName: "zsh", shellProfile: "zsh" }],
  [{ ...plain, clone_of: "/home/u/other" }, {}],
  [{ ...plain, default_cwd: "/home/u/elsewhere" }, {}],
];

test("cdKeepsProfile: the profiles a conversion must not change", () => {
  for (const [p, ctx] of KEEP) assert.strictEqual(cdKeepsProfile(refusal, p, { home, ...ctx }), true, JSON.stringify(p));
  for (const p of [plain, { ...plain, default_cwd: "/home/u/repo/sub" }, { ...plain, clone_of: "/home/u/repo" }, { ...plain, editable: true, source: "runtime" }, { ...plain, runtime: "host", default_cwd: "/home/u/repo" }])
    assert.strictEqual(cdKeepsProfile(refusal, p, { home }), false, JSON.stringify(p));
});

test("cdKeepsProfile boundaries: a sibling that shares a name prefix is elsewhere, ~ forms are inside, empty fields are not a reason", () => {
  const keeps = (p, ctx) => cdKeepsProfile(refusal, { ...plain, ...p }, { home, ...ctx });
  // /home/u/repo2 is NOT inside /home/u/repo: a profile with that folder or that clone_of keeps its settings
  assert.strictEqual(keeps({ default_cwd: "/home/u/repo2" }), true);
  assert.strictEqual(keeps({ default_cwd: "/home/u/repo2/pkg" }), true);
  assert.strictEqual(keeps({ clone_of: "/home/u/repo2" }), true);
  // the repo itself, a folder in it, trailing slashes and the ~ form are inside
  assert.strictEqual(keeps({ default_cwd: "/home/u/repo" }), false);
  assert.strictEqual(keeps({ default_cwd: "/home/u/repo/" }), false);
  assert.strictEqual(keeps({ default_cwd: "~/repo/pkg/" }), false);
  assert.strictEqual(keeps({ default_cwd: "~/repo" }), false);
  assert.strictEqual(keeps({ clone_of: "~/repo" }), false);
  assert.strictEqual(keeps({ clone_of: "/home/u/repo/" }), false);
  // without a home the ~ form cannot be told apart from the repo: it is elsewhere, so the profile is kept (the safe side)
  assert.strictEqual(cdKeepsProfile(refusal, { ...plain, default_cwd: "~/repo/pkg/" }, {}), true);
  // empty or blank fields say nothing
  for (const v of ["", "   ", undefined, null]) {
    assert.strictEqual(keeps({ default_cwd: v }), false, "default_cwd " + JSON.stringify(v));
    assert.strictEqual(keeps({ clone_of: v }), false, "clone_of " + JSON.stringify(v));
  }
  assert.strictEqual(keeps({ default_cwd: "", clone_of: "" }), false);
});

test("a kept profile gets a new profile: Start goes on, the body names it and says the source stays", () => {
  for (const [p, ctx] of KEEP) {
    const m = copyDialogModel(refusal, est, p, { home, newName: "claude-repo", ...ctx });
    const src = ctx.profileName || p.name;
    assert.strictEqual(m.canConvert, true, JSON.stringify(p));
    assert.strictEqual(m.newProfile, "claude-repo");
    assert.strictEqual(m.body, CD_BODY + " " + cdNewProfileLine(src, "claude-repo", "/home/u/repo"));
    assert.ok(!m.lines.some((l) => /Duplicate it|switch the profile to Box|separate profile|folder to the repo first|use another profile/.test(l)), m.lines.join("|"));
  }
  assert.strictEqual(cdNewProfileLine("claude", "claude-repo", "/home/u/repo"),
    "This makes a new project, claude-repo, with the settings of claude, that works on private copies of /home/u/repo. claude is not changed.");
});

test("a kept profile with no new name (an older caller) is not converted; not enough disk still stops it", () => {
  const cfg = { ...plain, editable: false, source: "config" };
  assert.strictEqual(copyDialogModel(refusal, est, cfg, { home }).canConvert, false);
  assert.strictEqual(copyDialogModel(refusal, est, cfg, { home }).newProfile, "");
  assert.strictEqual(copyDialogModel(refusal, { ...est, enough: false }, cfg, { home, newName: "claude-repo" }).canConvert, false);
});

test("a convertible profile is changed as before: no new profile", () => {
  const m = copyDialogModel(refusal, est, plain, { home, profileName: "claude", newName: "ignored" });
  assert.strictEqual(m.newProfile, "");
  assert.strictEqual(m.body, CD_BODY + " " + cdChangesLine("claude", "/home/u/repo"));
  // Not enough disk is no block on the profile: the change is still what Start would do once there is room.
  assert.strictEqual(copyDialogModel(refusal, { ...est, enough: false }, plain, { home }).body, CD_BODY + " " + cdChangesLine("claude", "/home/u/repo"));
});

test("the profiles that already copy this repo are named in a kept profile's dialog", () => {
  const m = copyDialogModel(refusal, est, { ...plain, editable: false, source: "config" }, { home, newName: "claude-repo-2", repoProfiles: ["claude-repo"] });
  assert.ok(m.lines.includes(cdAlreadyLine(["claude-repo"])));
  assert.strictEqual(cdAlreadyLine(["a", "b"]), "Already working on private copies of this repo: a, b. Pick one of them in New session to use its copy.");
  assert.ok(!copyDialogModel(refusal, est, plain, { home, repoProfiles: ["x"] }).lines.includes(cdAlreadyLine(["x"])), "only when a new profile would be made");
});

test("copyDialogModel: the names already copying this repo are data (for Use buttons), and the plain line stays for the phone", () => {
  const m = copyDialogModel(refusal, est, { ...plain, editable: false, source: "config" }, { home, newName: "claude-repo-2", repoProfiles: ["claude-repo"] });
  assert.deepStrictEqual(m.already, ["claude-repo"]);
  assert.ok(m.lines.includes(cdAlreadyLine(["claude-repo"])));
  assert.deepStrictEqual(copyDialogModel(refusal, est, plain, { home, repoProfiles: ["x"] }).already, [], "only when a new profile would be made");
  assert.deepStrictEqual(copyDialogModel(refusal, est, plain, { home }).already, []);
  assert.strictEqual(cdAlreadyLead, "Already working on private copies of this repo:");
});

test("pfNewName: base name slugged, cut to 24, -2 while taken (Review Focus 5)", () => {
  assert.strictEqual(CD_NAME_MAX, 24);
  assert.strictEqual(pfNewName("/home/u/code/culilab-assets", []), "culilab-assets");
  assert.strictEqual(pfNewName("/home/u/claude/", ["claude"]), "claude-2", "a trailing slash is no part; a Template's name is taken");
  assert.strictEqual(pfNewName("/home/u/a", ["a", "a-2"]), "a-3");
  assert.strictEqual(pfNewName("/home/u/日本", []), "project", "nothing of the name is left");
  assert.strictEqual(pfNewName("/home/u/日本", ["project"]), "project-2");
  assert.strictEqual(pfNewName("", []), "project");
  assert.strictEqual(pfNewName("/", []), "project");
  assert.strictEqual(pfNewName(undefined, ["project"]), "project-2");
  assert.strictEqual(pfNewName("/home/u/My Repo.git", []), "My-Repo.git");
  assert.strictEqual(pfNewName("/home/u/.dotfiles", []), "dotfiles", "a name may not start with a dot");
  assert.strictEqual(pfNewName("/home/u/a b c", ["a-b-c"]), "a-b-c-2");
  const cut = pfNewName("/home/u/" + "x".repeat(23) + "-y", []);
  assert.strictEqual(cut, "x".repeat(23), "the cut at 24 would end on '-': that goes too");
  assert.strictEqual(pfNewName("/home/u/" + "x".repeat(23) + ".y", []), "x".repeat(23), "and a '.'");
  const long = "z".repeat(30);
  assert.strictEqual(pfNewName("/home/u/" + long, []), "z".repeat(24));
  assert.strictEqual(pfNewName("/home/u/" + long, ["z".repeat(24)]), "z".repeat(22) + "-2", "the suffix fits inside the 24");
  assert.strictEqual(pfNewName("/home/u/" + long, ["z".repeat(24), "z".repeat(22) + "-2"]), "z".repeat(22) + "-3");
  assert.strictEqual(pfNewName("/w/an-extremely-long-repository-name", []), "an-extremely-long-reposi");
  // Every answer is a name the server takes: it starts alphanumeric and holds at most 24 of [A-Za-z0-9._-].
  for (const f of ["/h/payments-api", "/h/My Repo!", "/h/_x", "/h/" + "a-".repeat(20), "/h/日本", "/h/a.b.c.d.e.f.g.h.i.j.k.l.m.n"]) {
    for (const taken of [[], [pfNewName(f, [])]]) assert.match(pfNewName(f, taken), /^[A-Za-z0-9_][A-Za-z0-9._-]{0,22}[A-Za-z0-9_]$|^[A-Za-z0-9_]$/, f);
  }
});

test("cdNewProfileDir: the server's suggested folder with the new name, unique among the profiles' folders", () => {
  assert.strictEqual(cdNewProfileDir("/home/u/box-clones/claude", "claude-repo", []), "/home/u/box-clones/claude-repo");
  assert.strictEqual(cdNewProfileDir("/home/u/box-clones/claude/", "claude-repo", ["/home/u/box-clones/claude-repo"]), "/home/u/box-clones/claude-repo-2");
  assert.strictEqual(cdNewProfileDir("", "claude-repo", []), "");
  assert.strictEqual(cdNewProfileDir("/home/u/box-clones/claude", "", []), "");
});

test("cdNewProfileDoc: the source as Duplicate copies it, on Box, a private copy of this repo; its clone settings for another repo stay behind", () => {
  const src = { name: "claude", bin: "claude", rev: "r1", schema: "s1", account: "claude-box", options: { model: "opus" }, runtime: "box",
    aws_connections: ["dev"], clone_of: "/home/u/other", default_cwd: "/home/u/box-clones/claude", clone_share: ["CLAUDE.md"], clone_no_auto_return: true, clone_merge_home: true };
  const out = cdNewProfileDoc(src, "claude-repo", "/home/u/repo", "/home/u/box-clones/claude-repo", false);
  assert.deepStrictEqual(out, { name: "claude-repo", bin: "claude", account: "claude-box", options: { model: "opus" }, runtime: "box",
    aws_connections: ["dev"], clone_of: "/home/u/repo", default_cwd: "/home/u/box-clones/claude-repo" });
  assert.strictEqual(src.clone_merge_home, true, "the source doc is not mutated");
  assert.strictEqual(cdNewProfileDoc({ name: "h", bin: "bash", runtime: "host" }, "h-repo", "/r", "/c", false).runtime, "box", "a Host source becomes a Box profile");
  const acked = cdNewProfileDoc(src, "n", "/r", "/c", true);
  assert.strictEqual(acked.ack_inplace_history, true);
  assert.ok(!("ack_merge_home" in acked));
});

test("no estimate yet or a refused one: nothing to convert with, and the error is said", () => {
  const wait = copyDialogModel(refusal, null, plain, { home });
  assert.strictEqual(wait.canConvert, false);
  assert.strictEqual(wait.loading, true);
  assert.deepStrictEqual(wait.lines, ["The box will not see uncommitted, untracked or gitignored files."]);
  const bad = copyDialogModel(refusal, null, plain, { home, estimateError: "that folder is refused" });
  assert.strictEqual(bad.canConvert, false);
  assert.strictEqual(bad.loading, false);
  assert.ok(bad.lines.includes("that folder is refused"));
});

test("needsAck follows the server asking for the history confirmation", () => {
  assert.strictEqual(copyDialogModel(refusal, est, plain, { home, ackAsked: true }).needsAck, true);
  assert.strictEqual(copyDialogModel(refusal, est, plain, { home }).needsAck, false);
  assert.strictEqual(CD_ACK_LABEL, "The .git folder here existed before any box ran in this folder.");
});

test("cdEstimateBody: a full estimate first; once the repo is measured, the free space alone against its sizes", () => {
  assert.deepStrictEqual(cdEstimateBody("/h/a b", "/h/c&d", null), { of: "/h/a b", dir: "/h/c&d" });
  assert.deepStrictEqual(cdEstimateBody("/h/r", "/h/c", est),
    { of: "/h/r", dir: "/h/c", free_only: true, git_bytes: 100 * MB, tree_bytes: 50 * MB });
});

test("cdMergeFree: the cached sizes, partial and lfs stay; the free space and the verdict are the new answer's", () => {
  const known = { ...est, partial: true, lfs: true };
  const got = { git_bytes: 100 * MB, tree_bytes: 50 * MB, free_bytes: 1 * MB, enough: false, partial: false, lfs: false };
  assert.deepStrictEqual(cdMergeFree(known, got), { ...known, free_bytes: 1 * MB, enough: false });
});

// The save rewrites the profile for good (#371 C3): the dialog says which profile and what it will do from now on.
test("the dialog body names the profile it changes and what it does from now on", () => {
  const m = copyDialogModel(refusal, est, plain, { home, profileName: "claude" });
  assert.strictEqual(cdChangesLine("claude", "/home/u/repo"), "This changes the project claude: it will work on private copies of /home/u/repo from now on.");
  assert.strictEqual(m.body, CD_BODY + " " + cdChangesLine("claude", "/home/u/repo"));
  assert.strictEqual(copyDialogModel(refusal, est, plain, { home }).body, m.body, "the profile's own name when none is given");
  assert.strictEqual(copyDialogModel({ ...refusal, worktree: true }, est, plain, { home }).body, "", "nothing is changed for a worktree");
});

test("cdRefusalFromCheck: a workspace check of a git folder as the refusal the dialog reads, with the server's suggestion and home verdict", () => {
  const chk = { git_repo: "/home/u/repo", git_worktree: true, git_inside: true, git_home: false, suggested: "/home/u/box-clones/claude" };
  assert.deepStrictEqual(cdRefusalFromCheck(chk), { error: "", code: "needs_copy", repo: "/home/u/repo", suggested: "/home/u/box-clones/claude", worktree: true, inside: true, lfs: false, git_home: false });
  assert.strictEqual(cdRefusalFromCheck({ ...chk, git_home: true }).git_home, true);
  assert.strictEqual(cdRefusalFromCheck({ ...chk, main_repo: "/home/u/main" }).main_repo, "/home/u/main", "the check's main_repo (#425)");
  assert.ok(!("main_repo" in cdRefusalFromCheck({ ...chk, main_repo: 7 })), "a main_repo that is not a string is dropped");
  // An older server's check has neither: no suggestion, and no home verdict, so the model will not convert.
  const old = cdRefusalFromCheck({ git_repo: "/home/u/repo" });
  assert.strictEqual(old.suggested, "");
  assert.strictEqual(old.git_home, undefined);
  assert.strictEqual(copyDialogModel(old, est, plain, { home }).canConvert, false);
  assert.strictEqual(cdRefusalFromCheck({ git_repo: "" }), null);
  assert.strictEqual(cdRefusalFromCheck(null), null);
});

test("cdSavedDoc: the stored profile with clone_of and default_cwd set, and nothing else touched; rev and schema stay out", () => {
  const doc = { name: "claude", bin: "claude", rev: "r1", schema: "s1", options: { a: "b" }, default_cwd: "/home/u/repo" };
  const out = cdSavedDoc(doc, "/home/u/repo", "/home/u/box-clones/claude", false);
  assert.deepStrictEqual(out, { name: "claude", bin: "claude", options: { a: "b" }, clone_of: "/home/u/repo", default_cwd: "/home/u/box-clones/claude" });
  assert.strictEqual(doc.clone_of, undefined, "the stored doc is not mutated");
  assert.strictEqual(cdSavedDoc(doc, "/r", "/c", true).ack_inplace_history, true);
  assert.ok(!("ack_inplace_history" in cdSavedDoc(doc, "/r", "/c", false)));
});

test("cdIsInplaceHistory reads the code off the error or its body", () => {
  assert.strictEqual(cdIsInplaceHistory({ status: 400, code: "inplace_history" }), true);
  assert.strictEqual(cdIsInplaceHistory({ status: 400, body: { code: "inplace_history" } }), true);
  assert.strictEqual(cdIsInplaceHistory({ status: 400, code: "other" }), false);
  assert.strictEqual(cdIsInplaceHistory({ status: 500, code: "inplace_history" }), false);
  assert.strictEqual(cdIsInplaceHistory(null), false);
});

test("cdSaveWithAck: a save the server accepts is sent once, with no ack", async () => {
  const sent = [];
  const out = await cdSaveWithAck(async (ack) => { sent.push(ack); return "saved"; }, async () => { throw new Error("not asked"); });
  assert.strictEqual(out, "saved");
  assert.deepStrictEqual(sent, [false]);
});

test("cdSaveWithAck: inplace_history asks with the server's words and resends once with the ack when confirmed", async () => {
  const sent = [];
  const asked = [];
  const refuse = Object.assign(new Error("the .git here may be box-written"), { status: 400, code: "inplace_history" });
  const out = await cdSaveWithAck(async (ack) => { sent.push(ack); if (!ack) throw refuse; return "saved"; }, async (msg) => { asked.push(msg); return true; });
  assert.strictEqual(out, "saved");
  assert.deepStrictEqual(sent, [false, true]);
  assert.deepStrictEqual(asked, ["the .git here may be box-written"]);
});

test("cdSaveWithAck: declining throws the server's refusal and sends nothing more; another error passes through untouched", async () => {
  const refuse = Object.assign(new Error("the .git here may be box-written"), { status: 400, code: "inplace_history" });
  const sent = [];
  await assert.rejects(cdSaveWithAck(async (ack) => { sent.push(ack); throw refuse; }, async () => false), (e) => e === refuse);
  assert.deepStrictEqual(sent, [false]);
  const other = Object.assign(new Error("boom"), { status: 500 });
  await assert.rejects(cdSaveWithAck(async () => { throw other; }, async () => { throw new Error("not asked"); }), (e) => e === other);
});

// --- #370: the merge warning and the 400 that asks for it ---------------------------------------------------

test("cdMergeHomeDialog: the founder-approved words (re-approved 2026-11-26), the profile's repo in the body", () => {
  const d = cdMergeHomeDialog("/home/u/repo");
  assert.strictEqual(d.title, "Merge box work into your branch?");
  assert.strictEqual(d.confirmLabel, "Turn on");
  assert.strictEqual(d.cancelLabel, "Cancel");
  assert.strictEqual(d.body,
    "The box's commits will land in the branch you have checked out in /home/u/repo, with no review step. " +
    "Anything the box wrote then runs with your permissions when you or a tool runs it: a build, a test, a script. " +
    "CuliBox does not merge changes to files host tools load by themselves (.claude/, CLAUDE.md, .mcp.json, .envrc, mise, git config, attributes and hooks, editor tasks), " +
    "to the scripts and folders those files name, or flagged files (executables, links out of the repo, archives); those stay as box/<branch> for you to review. " +
    "It cannot follow what those scripts import from elsewhere in the repo, and your CI runs the box's workflow changes on your next push. " +
    "A dirty work tree is never touched.");
  // A repo name is text: it is never read as a replacement pattern.
  assert.match(cdMergeHomeDialog("/x/$&/y").body, /checked out in \/x\/\$&\/y, with/);
});

test("cdIsMergeHomeAck: the 400 code, from the error or its body", () => {
  assert.strictEqual(cdIsMergeHomeAck(Object.assign(new Error("x"), { status: 400, code: "merge_home_ack" })), true);
  assert.strictEqual(cdIsMergeHomeAck(Object.assign(new Error("x"), { status: 400, body: { code: "merge_home_ack", field: "clone_merge_home" } })), true);
  assert.strictEqual(cdIsMergeHomeAck(Object.assign(new Error("x"), { status: 500, code: "merge_home_ack" })), false);
  assert.strictEqual(cdIsMergeHomeAck(Object.assign(new Error("x"), { status: 400, code: "inplace_history" })), false);
  assert.strictEqual(cdIsMergeHomeAck(null), false);
});

test("cdSaveWithAcks: a merge_home_ack opens the warning and the same save goes again with ack_merge_home; Cancel resends nothing", async () => {
  const refuse = Object.assign(new Error("clone_merge_home lets this box change your branch"), { status: 400, code: "merge_home_ack" });
  const sent = [];
  const asks = [];
  const send = async (acks) => { sent.push(Object.assign({}, acks)); if (!acks.merge) throw refuse; return "saved"; };
  const out = await cdSaveWithAcks(send, { merge: async () => { asks.push("merge"); return true; } });
  assert.strictEqual(out, "saved");
  assert.deepStrictEqual(sent, [{ inplace: false, merge: false }, { inplace: false, merge: true }]);
  assert.deepStrictEqual(asks, ["merge"]);
  const sent2 = [];
  await assert.rejects(cdSaveWithAcks(async (a) => { sent2.push(a); throw refuse; }, { merge: async () => false }), (e) => e === refuse);
  assert.strictEqual(sent2.length, 1, "no resend after Cancel");
});

test("cdSaveWithAcks: both questions can come, each asked once, and an ack already given is not asked again", async () => {
  const inplace = Object.assign(new Error("git"), { status: 400, code: "inplace_history" });
  const merge = Object.assign(new Error("merge"), { status: 400, code: "merge_home_ack" });
  const asked = [];
  const send = async (a) => { if (!a.inplace) throw inplace; if (!a.merge) throw merge; return "ok"; };
  const out = await cdSaveWithAcks(send, { inplace: async (m) => { asked.push(m); return true; }, merge: async (m) => { asked.push(m); return true; } });
  assert.strictEqual(out, "ok");
  assert.deepStrictEqual(asked, ["git", "merge"]);
  let n = 0;
  await assert.rejects(cdSaveWithAcks(async () => { throw merge; }, { merge: async () => { n++; return true; } }), (e) => e === merge);
  assert.strictEqual(n, 1);
  // No asker for it: the refusal passes through untouched.
  await assert.rejects(cdSaveWithAcks(async () => { throw merge; }, {}), (e) => e === merge);
});

test("cdSaveWithAck: a second inplace_history after the ack is not asked again", async () => {
  const refuse = Object.assign(new Error("again"), { status: 400, code: "inplace_history" });
  let asks = 0;
  await assert.rejects(cdSaveWithAck(async () => { throw refuse; }, async () => { asks++; return true; }), (e) => e === refuse);
  assert.strictEqual(asks, 1);
});

// --- Start makes, uses or converts the project (#414 spec 7, Task 13) -----------------------------------------------------------
// The New session list as /api/profiles gives it: a built-in Template, a legacy Host project, a project with its private copy, a
// project with credentials on a folder of its own, and two projects that copy one repo.
const CLAUDE = { name: "claude", source: "builtin", editable: false, bin: "claude" };
const OPS = { name: "claude-ops", runtime: "host", editable: true, default_cwd: "/home/u/code/ops" };
const ASSETS = { name: "culilab-assets", editable: true, runtime: "box", clone_of: "/home/u/code/culilab-assets", default_cwd: "/home/u/box-clones/culilab-assets" };
const WORK = { name: "work", editable: true, runtime: "box", default_cwd: "/home/u/code/work", aws_connections: ["staging-read"], tokens: ["grafana-prod"] };
const TWO_A = { name: "a", editable: true, clone_of: "/home/u/code/twice", default_cwd: "/home/u/box-clones/a" };
const TWO_B = { name: "b", editable: true, clone_of: "/home/u/code/twice", default_cwd: "/home/u/box-clones/b" };
const LIST = [CLAUDE, OPS, ASSETS, WORK, TWO_A, TWO_B];
const startOf = (repo, suggested) => ({ repo, suggested: suggested || "/home/u/box-clones/claude", worktree: false, inside: false, lfs: false, git_home: false });
const USE_ONE = { profile: CLAUDE, profileName: "claude", kind: "template", refusal: startOf("/home/u/code/culilab-assets"), list: LIST, home };
const USE_TWO = { profile: CLAUDE, profileName: "claude", kind: "template", refusal: startOf("/home/u/code/twice"), list: LIST, home };
const REF_OTHER = startOf("/home/u/code/other", "/home/u/box-clones/work");
const EST_OK = { git_bytes: 1, tree_bytes: 1, free_bytes: 10 * GB, enough: true };
const CTX = { home, profileName: "work", newName: "other", conns: [{ name: "staging-read" }] };

test("cdStartPlan: Template + new git repo makes <repo>; line says so", () => {
  const p = cdStartPlan({ profile: CLAUDE, profileName: "claude", kind: "template", refusal: { repo: "/home/u/code/newproj1", suggested: "/home/u/box-clones/claude" }, list: LIST, home });
  assert.deepStrictEqual([p.mode, p.name, p.dir], ["make", "newproj1", "/home/u/box-clones/newproj1"]);
  assert.strictEqual(p.line, "Starting makes the project newproj1: a git repo runs in a box as a private copy (kept in ~/box-clones/newproj1).");
  // The name is the bold part of the line (mock-D1); the segs read as the line.
  assert.deepStrictEqual(p.segs.map((x) => x.b).filter((x) => x !== undefined), ["newproj1"]);
  assert.strictEqual(p.segs.map((x) => (x.b !== undefined ? x.b : x.t)).join(""), p.line);
  assert.deepStrictEqual(p.already, []);
});

test("cdStartPlan: a name or a copy folder another project holds moves to -2; kind comes from pfKind when absent", () => {
  const list = LIST.concat([{ name: "newproj1", default_cwd: "/home/u/code/elsewhere" }, { name: "x", default_cwd: "~/box-clones/newproj1-2" }]);
  const p = cdStartPlan({ profile: CLAUDE, profileName: "claude", refusal: startOf("/home/u/code/newproj1"), list, home });
  assert.deepStrictEqual([p.mode, p.name, p.dir], ["make", "newproj1-2", "/home/u/box-clones/newproj1-2-2"]);
});

test("cdStartPlan: a legacy Host project converts in place", () => {
  const p = cdStartPlan({ profile: { name: "claude-ops", runtime: "host", editable: true, default_cwd: "/home/u/code/ops" }, profileName: "claude-ops", kind: "project", refusal: { repo: "/home/u/code/ops", suggested: "/home/u/box-clones/claude-ops" }, list: LIST, home });
  assert.strictEqual(p.mode, "convert");
  assert.strictEqual(p.name, "claude-ops");
  assert.strictEqual(p.dir, "/home/u/box-clones/claude-ops");
  assert.strictEqual(p.line, "Starting on Box makes claude-ops open on Box from now on (private copy kept in ~/box-clones/claude-ops). Host stays one click away.");
  assert.deepStrictEqual(p.segs.filter((x) => x.b !== undefined).map((x) => x.b), ["claude-ops"]);
});

test("cdStartPlan: a project Host is blocked for converts without promising Host (spec 3: nothing false on either tier)", () => {
  const boxOnly = { ...OPS, runtime: "box", box_only: true, host_block: "box only is on" };
  const p = cdStartPlan({ profile: boxOnly, profileName: "claude-ops", kind: "project", refusal: startOf("/home/u/code/ops", "/home/u/box-clones/claude-ops"), list: LIST, home });
  assert.strictEqual(p.mode, "convert");
  assert.strictEqual(p.line, "Starting on Box makes claude-ops open on Box from now on (private copy kept in ~/box-clones/claude-ops).");
});

test("cdStartPlan: Template + a repo that has one project uses it; several choose", () => {
  assert.strictEqual(cdStartPlan(USE_ONE).line, "Starting uses the project culilab-assets (its private copy).");
  assert.deepStrictEqual([cdStartPlan(USE_ONE).mode, cdStartPlan(USE_ONE).name, cdStartPlan(USE_ONE).dir], ["use", "culilab-assets", "/home/u/box-clones/culilab-assets"]);
  assert.deepStrictEqual(cdStartPlan(USE_ONE).already, ["culilab-assets"], "a run that asks (Restart) still names it");
  assert.deepStrictEqual([cdStartPlan(USE_TWO).mode, cdStartPlan(USE_TWO).already], ["choose", ["a", "b"]]);
  assert.strictEqual(cdStartPlan(USE_TWO).line, "", "the dialog says it: no line under the cards");
  // The project's folder (default_cwd) counts as the repo too: a trailing slash and the ~ form are the same folder.
  const tilde = cdStartPlan({ ...USE_ONE, list: [CLAUDE, { ...ASSETS, clone_of: "~/code/culilab-assets/" }] });
  assert.strictEqual(tilde.mode, "use");
});

test("cdStartPlan: a Template's one project for the repo with no copy yet (its folder is the repo) is converted, never duplicated", () => {
  // A legacy Host project on the repo: Start uses it, and it needs its copy first (a clone start without one is refused, session.go).
  const p = cdStartPlan({ profile: CLAUDE, profileName: "claude", kind: "template", refusal: startOf("/home/u/code/ops"), list: LIST, home });
  assert.deepStrictEqual([p.mode, p.name, p.dir], ["convert", "claude-ops", "/home/u/box-clones/claude-ops"]);
  assert.strictEqual(p.line, "Starting on Box makes claude-ops open on Box from now on (private copy kept in ~/box-clones/claude-ops). Host stays one click away.");
  // One that cannot be changed (config.json) and has no copy is no project to use: a new one is made.
  const cfg = cdStartPlan({ profile: CLAUDE, profileName: "claude", kind: "template", refusal: startOf("/home/u/code/ops"), list: [CLAUDE, { ...OPS, editable: false, source: "config" }], home });
  assert.deepStrictEqual([cfg.mode, cfg.name], ["make", "ops"]);
});

test("cdStartPlan R3: a Template is never converted in place, an editable one with an empty folder or the home folder included", () => {
  for (const tpl of [{ name: "mine", source: "runtime", editable: true }, { name: "mine", editable: true, default_cwd: "" }, { name: "mine", editable: true, default_cwd: "~" }, { name: "mine", editable: true, default_cwd: "/home/u/" }]) {
    const p = cdStartPlan({ profile: tpl, profileName: "mine", refusal: startOf("/home/u/code/newproj1", "/home/u/box-clones/mine"), list: LIST.concat([tpl]), home });
    assert.deepStrictEqual([p.mode, p.name, p.dir], ["make", "newproj1", "/home/u/box-clones/newproj1"], JSON.stringify(tpl));
  }
  // Desk is a Template whatever its folder.
  const desk = { name: "desk", desk: true, editable: true, default_cwd: "/home/u/desk" };
  assert.strictEqual(cdStartPlan({ profile: desk, profileName: "desk", refusal: startOf("/home/u/code/newproj1"), list: LIST, home }).mode, "make");
});

test("cdStartPlan: a project on a folder not its own keeps the dialog; a non-git folder has no plan", () => {
  const p = cdStartPlan({ profile: WORK, profileName: "work", kind: "project", refusal: REF_OTHER, list: LIST, home });
  assert.deepStrictEqual([p.mode, p.line], ["dialog", ""]);
  for (const [prof, ctx] of [[{ ...ASSETS, name: "c2", clone_of: "/home/u/code/zzz" }, {}], [{ ...WORK, editable: false, source: "config", default_cwd: "/home/u/code/other" }, {}], [{ name: "zsh", default_cwd: "/home/u/code/other" }, { shellProfile: "zsh" }]]) {
    assert.strictEqual(cdStartPlan({ profile: prof, profileName: prof.name, kind: "project", refusal: REF_OTHER, list: LIST, home, ...ctx }).mode, "dialog", JSON.stringify(prof));
  }
  assert.strictEqual(cdStartPlan({ profile: CLAUDE, profileName: "claude", kind: "template", refusal: null, list: LIST, home }).mode, "");
  assert.strictEqual(cdStartPlan({ profile: CLAUDE, profileName: "claude", kind: "template", refusal: { repo: "" }, list: LIST, home }).mode, "");
});

test("cdStartPlan: a project on a folder not its own keeps the dialog, in project words naming the copied credentials", () => {
  const m = copyDialogModel(REF_OTHER, EST_OK, WORK, CTX);
  assert.match(m.body, /This makes a new project, other, with the settings of work, including its credentials \(AWS staging-read, token grafana-prod\)/);
  assert.ok(m.body.endsWith(" that works on private copies of /home/u/code/other. work is not changed."), m.body);
  // A full-access connection is named as the Host card names it.
  const full = copyDialogModel(REF_OTHER, EST_OK, WORK, { ...CTX, conns: [{ name: "staging-read", full_access: true }] });
  assert.match(full.body, /including its credentials \(AWS staging-read \(full access\), token grafana-prod\)/);
  // No credentials: the clause is left out.
  const bare = copyDialogModel(REF_OTHER, EST_OK, { name: "work", default_cwd: "/home/u/code/work" }, CTX);
  assert.ok(bare.body.endsWith("This makes a new project, other, with the settings of work, that works on private copies of /home/u/code/other. work is not changed."), bare.body);
  assert.strictEqual(cdNewProfileLine("s", "n", "/r", ["AWS x"]), "This makes a new project, n, with the settings of s, including its credentials (AWS x), that works on private copies of /r. s is not changed.");
  assert.strictEqual(cdNewProfileLine("s", "n", "/r", []), "This makes a new project, n, with the settings of s, that works on private copies of /r. s is not changed.");
});

test("copyDialogModel takes the plan's mode (R3): a Template makes a new project, a converted project says it changes", () => {
  const tpl = { name: "mine", editable: true, source: "runtime" };
  const made = copyDialogModel(refusal, est, tpl, { home, profileName: "mine", newName: "repo", mode: "make" });
  assert.strictEqual(made.newProfile, "repo");
  assert.strictEqual(made.body, CD_BODY + " " + cdNewProfileLine("mine", "repo", "/home/u/repo", []));
  const conv = copyDialogModel(refusal, est, OPS, { home, profileName: "claude-ops", newName: "x", mode: "convert" });
  assert.strictEqual(conv.newProfile, "");
  assert.strictEqual(conv.body, CD_BODY + " " + cdChangesLine("claude-ops", "/home/u/repo"));
});

// Fix round 1 (I1b): a Template is never the repo's project, so a repo at the home folder never converts or uses a Template on ~ (R3).
test("cdStartPlan never takes a Template as the repo's project (R3): a repo at the home folder with Templates on ~", () => {
  const codex = { name: "codex", editable: true, default_cwd: "~" };
  const homeTpl = { name: "mine", editable: true, default_cwd: "/home/u/" };
  const atHome = { ...startOf("/home/u"), git_home: true };
  const p = cdStartPlan({ profile: CLAUDE, profileName: "claude", refusal: atHome, list: [CLAUDE, codex, homeTpl], home });
  assert.strictEqual(p.mode, "make", JSON.stringify(p));
  assert.ok(!["codex", "mine"].includes(p.name), p.name);
  assert.deepStrictEqual(p.already, []);
  // Several Templates on ~: still no chooser offering them.
  const two = cdStartPlan({ profile: CLAUDE, profileName: "claude", refusal: atHome, list: [CLAUDE, codex, homeTpl, { ...codex, name: "codex2" }], home });
  assert.deepStrictEqual([two.mode, two.already], ["make", []]);
  // A Template never becomes the used project either, even with a clone_of-less folder equal to the repo (Desk).
  const desk = { name: "desk", desk: true, editable: true, default_cwd: "/home/u/desk" };
  assert.strictEqual(cdStartPlan({ profile: CLAUDE, profileName: "claude", refusal: startOf("/home/u/desk"), list: [CLAUDE, desk], home }).mode, "make");
});

// Fix round 1 (I1a, R26): no copy can be made of a linked worktree or a repo at home (the dialog offers Host only), so New session paints
// no line for them (tierpick.test.js), and with no line on screen Start is never quiet.
test("cdStartPlan on a linked worktree or a repo at home: the dialog is Host only, and with no line on screen Start never goes quiet", () => {
  for (const r of [{ ...startOf("/home/u/code/wt"), worktree: true }, { ...startOf("/home/u/code/x"), git_home: true }, { ...startOf("/home/u/code/x"), git_home: undefined }, { ...startOf("/home/u"), git_home: true }]) {
    const p = cdStartPlan({ profile: CLAUDE, profileName: "claude", refusal: r, list: LIST, home });
    assert.strictEqual(copyDialogModel(r, null, null, null).hostOnly, true, JSON.stringify(r));
    assert.strictEqual(cdQuietStart(p, ""), false, JSON.stringify(r));
  }
});

// R26: Start goes on with no dialog only when the line for the same plan was on screen.
test("cdQuietStart (R26): quiet only for make, use or convert whose line is the one on screen", () => {
  const make = cdStartPlan({ profile: CLAUDE, profileName: "claude", refusal: startOf("/home/u/code/newproj1"), list: LIST, home });
  const use = cdStartPlan(USE_ONE);
  const conv = cdStartPlan({ profile: OPS, profileName: "claude-ops", refusal: startOf("/home/u/code/ops", "/home/u/box-clones/claude-ops"), list: LIST, home });
  for (const p of [make, use, conv]) {
    assert.strictEqual(cdQuietStart(p, p.line), true, p.mode);
    assert.strictEqual(cdQuietStart(p, ""), false, p.mode + ": no line on screen (the phone)");
    assert.strictEqual(cdQuietStart(p, undefined), false, p.mode + ": a caller that says nothing (Restart)");
  }
  assert.strictEqual(cdQuietStart(use, make.line), false, "a stale line: painted makes, the plan now uses");
  assert.strictEqual(cdQuietStart(make, make.line + " "), false, "the exact text");
  const choose = cdStartPlan(USE_TWO);
  assert.strictEqual(cdQuietStart(choose, choose.line), false, "choose always asks");
  const kept = cdStartPlan({ profile: WORK, profileName: "work", kind: "project", refusal: REF_OTHER, list: LIST, home });
  assert.strictEqual(cdQuietStart(kept, ""), false, "dialog always asks");
  assert.strictEqual(cdQuietStart(null, ""), false);
});

test("cdNeedsDialog: disk, VM share, home repo, worktree; LFS is a line, not a dialog", () => {
  assert.strictEqual(cdNeedsDialog({ git_home: false }, { enough: true }), false);
  assert.strictEqual(cdNeedsDialog({ git_home: false, lfs: true }, { enough: true }), false);
  assert.strictEqual(cdNeedsDialog({ git_home: false }, { enough: true, lfs: true, vm: { ok: true } }), false);
  for (const [r, e] of [[{ git_home: false }, { enough: false }], [{ git_home: false }, { enough: true, vm: { ok: false } }], [{ git_home: true }, { enough: true }], [{ worktree: true, git_home: false }, { enough: true }], [{ git_home: false }, null], [{}, { enough: true }]])
    assert.strictEqual(cdNeedsDialog(r, e), true, JSON.stringify([r, e]));
});

test("cdRollbackOK only for a JSON refusal (Review Focus 2)", () => {
  assert.strictEqual(cdRollbackOK({ status: 503, code: "box_unavailable", body: { error: "x" } }), true);
  assert.strictEqual(cdRollbackOK({ status: 400, body: { error: "x" } }), true);
  assert.strictEqual(cdRollbackOK(new TypeError("Failed to fetch")), false);
  assert.strictEqual(cdRollbackOK({ status: 502, body: null }), false);
  assert.strictEqual(cdRollbackOK({ name: "AbortError" }), false);
  assert.strictEqual(cdRollbackOK({ name: "AbortError", status: 400, body: { error: "x" } }), false, "an aborted call is no refusal");
  assert.strictEqual(cdRollbackOK({ timedOut: true, message: "no answer" }), false, "a deadline (actionTimeoutError)");
  assert.strictEqual(cdRollbackOK({ status: 502, body: { message: "bad gateway" } }), false, "JSON without CuliBox's error field");
  assert.strictEqual(cdRollbackOK(null), false);
  assert.strictEqual(cdRollbackOK(undefined), false);
});

test("cdTilde: a folder under home reads with ~; anything else as it is", () => {
  assert.strictEqual(cdTilde("/home/u/box-clones/x", "/home/u"), "~/box-clones/x");
  assert.strictEqual(cdTilde("/home/u", "/home/u/"), "~");
  assert.strictEqual(cdTilde("/home/user2/x", "/home/u"), "/home/user2/x", "a sibling sharing a prefix");
  assert.strictEqual(cdTilde("/srv/x", ""), "/srv/x");
});

test("cdRefusalFromCheck reads the check's git_lfs (the LFS line under the cards)", () => {
  assert.strictEqual(cdRefusalFromCheck({ git_repo: "/r", git_home: false, git_lfs: true }).lfs, true);
  assert.strictEqual(cdRefusalFromCheck({ git_repo: "/r", git_home: false }).lfs, false);
});

// --- the DOM half, over a fake page ---------------------------------------------------------------------------
// copyDialogAsk with askDialog, api and the timers as stand-ins: what it asks the server, and when (#371 C4, D1, C3).

const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { EvNode, Text } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");

function cdPage(over) {
  const doc = { activeElement: null };
  doc.createElement = (t) => new EvNode(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const els = { "ask-modal": new EvNode("dialog", doc), "ask-input": new EvNode("input", doc), "ask-ok": new EvNode("button", doc), "ask-cancel": new EvNode("button", doc) };
  els["ask-modal"].open = false;
  els["ask-input"].value = "";
  doc.getElementById = (id) => els[id] || null;
  const calls = []; // every api request: {path, body, signal, resolve, reject}
  const asks = []; // every askDialog: {opts, resolve}
  const timers = []; // every setTimeout: {fn, ms, cleared}
  const opened = []; // every openSafetyHome call
  const closed = []; // every outcome the ask dialog was closed with
  // close() answers like a <dialog>: not open any more, and the "close" event fires as a LATER task (what a link in the ask waits for).
  els["ask-modal"].close = (v) => { closed.push(v); els["ask-modal"].open = false; setImmediate(() => els["ask-modal"].dispatchEvent({ type: "close" })); };
  const box = {
    console, document: doc, window: { shellProfile: "" }, AbortController,
    humanBytes: (n) => n + " B",
    setTimeout: (fn, ms) => { timers.push({ fn, ms, cleared: false }); return timers.length; },
    clearTimeout: (id) => { if (timers[id - 1]) timers[id - 1].cleared = true; },
    api: (p, o) => new Promise((resolve, reject) => {
      const c = { path: p, method: o && o.method, body: o && o.body ? JSON.parse(o.body) : null, signal: o && o.signal, resolve, reject };
      if (c.signal) c.signal.addEventListener("abort", () => reject(new Error("aborted")));
      calls.push(c);
    }),
    askDialog: (opts) => {
      els["ask-input"].value = opts.value || "";
      return new Promise((resolve) => asks.push({ opts, resolve }));
    },
  };
  Object.assign(box, over || {});
  const ctx = vm.createContext(box);
  vm.runInContext(fs.readFileSync(path.join(STATIC, "docslinks.js"), "utf8"), ctx);
  vm.runInContext(fs.readFileSync(path.join(STATIC, "tierpick.js"), "utf8"), ctx); // loads before copydialog.js: tierLeaves (#387)
  vm.runInContext(fs.readFileSync(path.join(STATIC, "copydialog.js"), "utf8"), ctx);
  vm.runInContext(fs.readFileSync(path.join(STATIC, "vmfolders.js"), "utf8"), ctx); // the box VM sentence and the Share link (#424)
  vm.runInContext(fs.readFileSync(path.join(STATIC, "safetyhome.js"), "utf8"), ctx);
  ctx.openSafetyHome = async (...a) => { opened.push(a); return true; }; // after the load: the script declares the real one
  // fire: the pending, uncleared timers of `ms` (the 400 ms edit debounce), as if that time had passed.
  const fire = (ms) => timers.filter((t) => !t.cleared && t.ms === ms).forEach((t) => { t.cleared = true; t.fn(); });
  const settle = () => new Promise((r) => setImmediate(r));
  const edit = (v) => { els["ask-input"].value = v; els["ask-input"].dispatchEvent({ type: "input" }); };
  return { box, ctx, els, calls, asks, fire, settle, edit, opened, closed };
}

test("the dialog measures the repo once, then asks only for the free space on a location edit, aborting the request still out", async () => {
  const pg = cdPage();
  const done = pg.box.copyDialogAsk(refusal, { profile: plain, profileName: "claude", home });
  assert.strictEqual(pg.calls.length, 1);
  assert.deepStrictEqual([pg.calls[0].path, pg.calls[0].method], ["/api/clone/estimate", "POST"]);
  assert.deepStrictEqual(pg.calls[0].body, { of: "/home/u/repo", dir: "/home/u/box-clones/claude" });
  pg.calls[0].resolve(est);
  await pg.settle();
  assert.strictEqual(pg.els["ask-ok"].disabled, false, "the copy fits: Start is on");

  pg.edit("/home/u/elsewhere");
  assert.strictEqual(pg.els["ask-ok"].disabled, true, "no answer for the new location yet");
  assert.strictEqual(pg.calls.length, 1, "nothing is asked before the debounce");
  pg.fire(400);
  assert.deepStrictEqual(pg.calls[1].body,
    { of: "/home/u/repo", dir: "/home/u/elsewhere", free_only: true, git_bytes: est.git_bytes, tree_bytes: est.tree_bytes });
  pg.edit("/home/u/third");
  pg.fire(400);
  assert.strictEqual(pg.calls[1].signal.aborted, true, "the older request is aborted");
  assert.strictEqual(pg.calls.length, 3);
  pg.calls[2].resolve({ git_bytes: est.git_bytes, tree_bytes: est.tree_bytes, free_bytes: 1, enough: false, partial: false, lfs: false });
  await pg.settle();
  assert.strictEqual(pg.els["ask-ok"].disabled, true, "the new location does not fit");

  // Closing ends it: the listener leaves #ask-input (which outlives the dialog), and the last request is aborted.
  pg.edit("/home/u/fourth");
  pg.asks[0].resolve({ outcome: "cancel", value: "" });
  const r = await done;
  assert.strictEqual(r.outcome, "cancel");
  assert.strictEqual((pg.els["ask-input"].ev.input || []).length, 0);
  pg.fire(400);
  pg.edit("/home/u/fifth");
  pg.fire(400);
  assert.strictEqual(pg.calls.length, 3, "a closed dialog asks nothing more");
});

test("a dialog opened again for the same repo (a refused save) asks only for the free space", async () => {
  const pg = cdPage();
  const sizes = vm.runInContext("new Map()", pg.ctx);
  const first = pg.box.copyDialogAsk(refusal, { profile: plain, home, sizes });
  pg.calls[0].resolve(est);
  await pg.settle();
  pg.asks[0].resolve({ outcome: "cancel", value: "" });
  await first;
  const again = pg.box.copyDialogAsk(refusal, { profile: plain, home, sizes, note: "Could not make this project a private copy: x" });
  assert.strictEqual(pg.calls.length, 2);
  assert.strictEqual(pg.calls[1].body.free_only, true);
  pg.asks[1].resolve({ outcome: "cancel", value: "" });
  await again;
});

test("the dialog names the profile it changes, and has a warning strip only for a note (D1)", async () => {
  const pg = cdPage();
  const done = pg.box.copyDialogAsk(refusal, { profile: plain, profileName: "claude", home });
  const o = pg.asks[0].opts;
  assert.ok(o.body.endsWith("This changes the project claude: it will work on private copies of /home/u/repo from now on."), o.body);
  assert.strictEqual(o.extra.filter((n) => n.className === "lk-warn").length, 0);
  pg.asks[0].resolve({ outcome: "cancel", value: "" });
  await done;
  const noted = pg.box.copyDialogAsk(refusal, { profile: plain, home, note: "the server said no" });
  const warn = pg.asks[1].opts.extra.filter((n) => n.className === "lk-warn");
  assert.strictEqual(warn.length, 1);
  assert.strictEqual(warn[0].textContent, "the server said no");
  pg.asks[1].resolve({ outcome: "cancel", value: "" });
  await noted;
});

test("a kept profile's dialog (the quick-shell one): the location is the new profile's folder, Start comes on once the copy fits", async () => {
  const pg = cdPage();
  pg.box.window.shellProfile = "zsh";
  const done = pg.box.copyDialogAsk(refusal, { profile: { name: "zsh" }, profileName: "zsh", home, newName: "zsh-repo", newDir: "/home/u/box-clones/zsh-repo" });
  assert.strictEqual(pg.asks[0].opts.value, "/home/u/box-clones/zsh-repo");
  assert.deepStrictEqual(pg.calls[0].body, { of: "/home/u/repo", dir: "/home/u/box-clones/zsh-repo" });
  assert.ok(pg.asks[0].opts.body.endsWith(cdNewProfileLine("zsh", "zsh-repo", "/home/u/repo")));
  pg.calls[0].resolve(est);
  await pg.settle();
  assert.strictEqual(pg.els["ask-ok"].disabled, false);
  pg.asks[0].resolve({ outcome: "cancel", value: "" });
  await done;
});

// every node under `n`, depth first (the fake DOM keeps children in .children).
function cdAll(n, out) { out = out || []; for (const k of n.children || []) { out.push(k); cdAll(k, out); } return out; }
const cdKept = { name: "claude", editable: false, source: "config" };

test("with useOk, the profiles already copying this repo are Use buttons in place of the plain line; pressing one cancels the dialog and answers use", async () => {
  const pg = cdPage();
  pg.els["ask-cancel"].onclick = () => pg.asks[0].resolve({ outcome: "cancel", value: "" });
  const done = pg.box.copyDialogAsk(refusal, { profile: cdKept, profileName: "claude", home, newName: "claude-repo-2", repoProfiles: ["claude-repo", "claude-other"], useOk: true });
  pg.calls[0].resolve(est);
  await pg.settle();
  const all = pg.asks[0].opts.extra.flatMap((n) => [n, ...cdAll(n)]);
  const buttons = all.filter((n) => n.tagName === "button" || n.tag === "button");
  assert.deepStrictEqual(Array.from(buttons, (b) => b.textContent), ["Use claude-repo", "Use claude-other"]);
  assert.ok(all.some((n) => n.textContent === cdAlreadyLead), "the lead line");
  assert.ok(!all.some((n) => /Pick one of them/.test(n.textContent || "")), "no plain line next to the buttons");
  buttons[0].dispatchEvent({ type: "click" });
  const got = await done; // a vm object has its own prototype
  assert.deepStrictEqual([got.outcome, got.profile], ["use", "claude-repo"]);
});

test("without useOk (Restart, the phone) there is no button: the plain line is drawn and the answer is never use", async () => {
  const pg = cdPage();
  const done = pg.box.copyDialogAsk(refusal, { profile: cdKept, profileName: "claude", home, newName: "claude-repo-2", repoProfiles: ["claude-repo"] });
  pg.calls[0].resolve(est);
  await pg.settle();
  const all = pg.asks[0].opts.extra.flatMap((n) => [n, ...cdAll(n)]);
  assert.strictEqual(all.filter((n) => (n.tagName || n.tag) === "button").length, 0);
  assert.ok(all.some((n) => n.textContent === cdAlreadyLine(["claude-repo"])));
  pg.asks[0].resolve({ outcome: "cancel", value: "" });
  assert.strictEqual((await done).outcome, "cancel");
});

test("a hidden lk-warn is not drawn: display flex must not beat the hidden attribute (D1)", () => {
  for (const f of ["app.css", "desktop.css"]) {
    assert.match(fs.readFileSync(path.join(STATIC, f), "utf8"), /#ask-modal \.lk-warn\[hidden\][^{]*\{ display: none; \}/, f);
  }
});

test("CD_BODY says the files and branch stay, when branches are written into .git, and that merging is opt-in", () => {
  assert.strictEqual(CD_BODY, "The agent works on its own copy of the repo. Your files and checked-out branch are not touched. About 10 seconds after each agent turn, CuliBox adds or updates box/<branch> branches in your repo's .git for you to review. It does not merge them unless you turn that on in the project.");
});

test("the dialog's repo line is plain English", () => {
  const src = fs.readFileSync(path.join(__dirname, "..", "static", "copydialog.js"), "utf8");
  assert.ok(src.includes('"The box gets a private copy of this repo:"') && !src.includes("boxes as a private copy of it"));
});

// The docs link (batch C task 14): "How containment works", desktop only, after the lines.
test("the dialog links How containment works to CLONE-MODE.md on the desktop, and the phone gets no link", async () => {
  const desk = cdPage({ drawerDesktop: () => true });
  const d1 = desk.box.copyDialogAsk(refusal, { profile: plain, profileName: "claude", home });
  const links = desk.asks[0].opts.extra.filter((n) => n.tag === "a");
  assert.strictEqual(links.length, 1);
  assert.strictEqual(links[0].textContent, "How containment works");
  assert.strictEqual(links[0].href, "https://github.com/culiops/culibox/blob/main/docs/CLONE-MODE.md");
  assert.strictEqual(links[0].target, "_blank");
  assert.strictEqual(links[0].rel, "noopener noreferrer");
  const extra = desk.asks[0].opts.extra;
  assert.ok(extra.indexOf(links[0]) > extra.findIndex((n) => n.className === "cd-lines"), "after the lines");
  desk.asks[0].resolve({ outcome: "cancel", value: "" });
  await d1;
  const phone = cdPage({ drawerDesktop: () => false });
  const d2 = phone.box.copyDialogAsk(refusal, { profile: plain, profileName: "claude", home });
  assert.strictEqual(phone.asks[0].opts.extra.filter((n) => n.tag === "a").length, 0);
  phone.asks[0].resolve({ outcome: "cancel", value: "" });
  await d2;
  const bare = cdPage();
  const d3 = bare.box.copyDialogAsk(refusal, { profile: plain, profileName: "claude", home });
  assert.strictEqual(bare.asks[0].opts.extra.filter((n) => n.tag === "a").length, 0, "no drawerDesktop: no link, no throw");
  bare.asks[0].resolve({ outcome: "cancel", value: "" });
  await d3;
});

// #383: on a Mac the estimate says whether the box VM lets a box write a copy at the location in the field (est.vm). A location
// it does not is said before Start, with the one step that fixes it, and Start stays off: the save would be refused the same way.
const VM_NOT_SHARED = "~/box-clones is not shared with the box VM, so a box can’t use a copy there. Add it read & write in Settings › VM folders and apply (this restarts the box VM).";

test("the box VM line: each state's sentence names the folder and the one step; Start stays off", () => {
  const cases = [
    [{ ok: false, state: "not_shared", folder: "~/box-clones" }, VM_NOT_SHARED],
    [{ ok: false, state: "pending", folder: "~/box-clones" },
      "~/box-clones was added to the box VM folders but not applied yet. Apply it in Settings › VM folders (this restarts the box VM)."],
    [{ ok: false, state: "read_only", folder: "~/code" },
      "~/code is a read-only box VM folder, and a copy needs read & write. Pick a location outside it."],
  ];
  for (const [vmState, line] of cases) {
    assert.strictEqual(cdVMLine(vmState), line);
    const m = copyDialogModel(refusal, { ...est, vm: vmState }, plain, { home });
    assert.strictEqual(m.canConvert, false, vmState.state);
    assert.deepStrictEqual(m.lines, ["Copy ≈ 150.0 MB · free 10.0 GB", line, CD_NOT_SEE], vmState.state);
  }
});

test("the box VM line: a location the VM can write, and an answer with no vm (Linux, an older server), say nothing and allow Start", () => {
  for (const e of [{ ...est, vm: { ok: true } }, est]) {
    const m = copyDialogModel(refusal, e, plain, { home });
    assert.strictEqual(m.canConvert, true);
    assert.deepStrictEqual(m.lines, ["Copy ≈ 150.0 MB · free 10.0 GB", CD_NOT_SEE]);
  }
});

test("cdMergeFree: the box VM verdict is the new answer's (an edited location), never the first location's", () => {
  const known = { ...est, vm: { ok: false, state: "not_shared", folder: "~/box-clones" } };
  const ok = { ...est, free_bytes: 1 * GB, vm: { ok: true } };
  assert.deepStrictEqual(cdMergeFree(known, ok).vm, { ok: true });
  assert.strictEqual("vm" in cdMergeFree(known, { ...est }), false, "an answer with no vm drops the old one");
  assert.strictEqual(copyDialogModel(refusal, cdMergeFree(known, ok), plain, { home }).canConvert, true);
});

test("the dialog shows the box VM line under the size as soon as the estimate says so, with Start off; a shared location turns it on", async () => {
  const pg = cdPage();
  const done = pg.box.copyDialogAsk(refusal, { profile: plain, profileName: "claude", home });
  const lines = pg.asks[0].opts.extra.find((n) => n.className === "cd-lines");
  pg.calls[0].resolve({ ...est, vm: { ok: false, state: "not_shared", folder: "~/box-clones" } });
  await pg.settle();
  const texts = Array.from(lines.children).map((n) => n.textContent);
  assert.ok(texts.includes(VM_NOT_SHARED), JSON.stringify(texts));
  assert.strictEqual(texts.indexOf(VM_NOT_SHARED), 1, "right after the size line");
  assert.strictEqual(pg.els["ask-ok"].disabled, true, "Start is off before any click");
  pg.edit("/Volumes/x/copies/claude");
  pg.fire(400);
  pg.calls[1].resolve({ git_bytes: est.git_bytes, tree_bytes: est.tree_bytes, free_bytes: est.free_bytes, enough: true, vm: { ok: true } });
  await pg.settle();
  assert.ok(!Array.from(lines.children).map((n) => n.textContent).includes(VM_NOT_SHARED));
  assert.strictEqual(pg.els["ask-ok"].disabled, false);
  pg.asks[0].resolve({ outcome: "cancel", value: "" });
  await done;
});

// #424: the VM line carries "Share this folder…" (a Mac only) right under it. In New session the spawn draft is kept first (beforeShare);
// in Restart the dialog just closes (outcome "cancel": it ends and deletes nothing) and the home opens.
async function vmLineDialog(o, vmAnswer, on) {
  const pg = cdPage(on === false ? {} : { vmFoldersOn: true });
  const done = pg.box.copyDialogAsk(refusal, Object.assign({ profile: plain, profileName: "claude", home }, o));
  pg.els["ask-modal"].open = true; // the ask is showing: its link closes it and waits for the close event
  const lines = pg.asks[0].opts.extra.find((n) => n.className === "cd-lines");
  pg.calls[0].resolve({ ...est, vm: vmAnswer });
  await pg.settle();
  return { pg, lines, done };
}
const shareBtns = (lines) => Array.from(lines.children).filter((n) => n.tag === "button");

test("the box VM line gets a Share this folder… link under it: add card for a refused folder, no card for a pending one", async () => {
  for (const [state, want] of [["not_shared", { path: "~/box-clones", mode: "rw" }], ["pending", { path: "" }]]) {
    const { pg, lines, done } = await vmLineDialog({}, { ok: false, state, folder: "~/box-clones" });
    const kids = Array.from(lines.children);
    const btns = shareBtns(lines);
    assert.strictEqual(btns.length, 1, state);
    assert.strictEqual(btns[0].textContent, "Share this folder…");
    assert.strictEqual(kids.indexOf(btns[0]), kids.findIndex((n) => /box VM/.test(n.textContent) && n.tag === "p") + 1, state + ": right under the sentence");
    btns[0].onclick({});
    await pg.settle();
    assert.deepStrictEqual(pg.closed, ["cancel"], state + ": the ask closes as cancel");
    assert.deepStrictEqual(JSON.parse(JSON.stringify(pg.opened)), [["vmfolder", Object.assign({}, want, { from: "" })]], state);
    pg.asks[0].resolve({ outcome: "cancel", value: "" });
    await done;
  }
});

// #424 host review: a read-only VM folder's line says to pick a location outside it; a button there would open an add card that
// switches the user's read-only share to read & write. The sentence stays, with no button, in New session and in Restart.
test("the box VM line for a read-only folder has no Share this folder… button, only its sentence", async () => {
  for (const o of [{}, { beforeShare: () => {} }]) {
    const { pg, lines, done } = await vmLineDialog(o, { ok: false, state: "read_only", folder: "~/code" });
    assert.strictEqual(shareBtns(lines).length, 0, "no button");
    assert.ok(Array.from(lines.children).some((n) => n.tag === "p" && n.textContent === cdVMLine({ ok: false, state: "read_only", folder: "~/code" })), "the sentence stays");
    assert.deepStrictEqual(pg.opened, []);
    pg.asks[0].resolve({ outcome: "cancel", value: "" });
    await done;
  }
});

test("New session's copy dialog keeps the spawn draft before the link opens the home; Restart's has no such step", async () => {
  const order = [];
  const { pg, lines, done } = await vmLineDialog({ beforeShare: () => order.push("draft") }, { ok: false, state: "not_shared", folder: "~/a" });
  pg.ctx.openSafetyHome = async (...a) => { order.push("home:" + a[1].from); return true; };
  const real = pg.els["ask-modal"].close;
  pg.els["ask-modal"].close = (v) => { order.push("close:" + v); real(v); };
  shareBtns(lines)[0].onclick({});
  assert.deepStrictEqual(order, ["draft", "close:cancel"], "the home waits for the dialog's close event");
  await pg.settle();
  await pg.settle();
  assert.deepStrictEqual(order, ["draft", "close:cancel", "home:spawn"], "draft first, then the dialog closes, then the home; from names New session");
  pg.asks[0].resolve({ outcome: "cancel", value: "" });
  await done;
});

test("the box VM link: no button off a Mac, none when the VM can use the folder; a path with markup is text", async () => {
  const off = await vmLineDialog({}, { ok: false, state: "not_shared", folder: "~/a" }, false);
  assert.strictEqual(shareBtns(off.lines).length, 0);
  assert.ok(Array.from(off.lines.children).some((n) => /is not shared with the box VM/.test(n.textContent)), "the sentence stays");
  off.pg.asks[0].resolve({ outcome: "cancel", value: "" });
  await off.done;
  const ok = await vmLineDialog({}, { ok: true });
  assert.strictEqual(shareBtns(ok.lines).length, 0);
  ok.pg.asks[0].resolve({ outcome: "cancel", value: "" });
  await ok.done;
  const hostile = await vmLineDialog({}, { ok: false, state: "not_shared", folder: "/a/<img src=x onerror=1>" });
  const p = Array.from(hostile.lines.children).find((n) => /is not shared/.test(n.textContent));
  assert.ok(p.textContent.startsWith("/a/<img src=x onerror=1> is not shared with the box VM"));
  assert.ok(Array.from(hostile.lines.children).every((n) => n.tag === "p" || n.tag === "button"), "no element made from the path");
  hostile.pg.asks[0].resolve({ outcome: "cancel", value: "" });
  await hostile.done;
});

test("the VM sentences all start with vmNotSharedText (the one source)", () => {
  const { vmNotSharedText } = require("../static/vmfolders.js");
  for (const state of ["not_shared", "pending", "read_only"]) {
    assert.ok(cdVMLine({ ok: false, state, folder: "/a/<b>" }).startsWith(vmNotSharedText("/a/<b>", state)), state);
  }
});

// --- the private-copy dialog's way forward (#425) -------------------------------------------------------------------------------
function stepButtons(pg) {
  return pg.asks[0].opts.extra.flatMap((n) => [n, ...cdAll(n)]).filter((n) => (n.tagName || n.tag) === "button");
}
const wtRefusal = { ...refusal, repo: "/home/u/repo-wt", worktree: true, error: "this folder is a linked git worktree", main_repo: "/home/u/repo" };

test("a worktree with its main repo: a Use the main repo <path> button; pressing it closes the dialog and answers main with that path", async () => {
  const pg = cdPage();
  pg.els["ask-cancel"].onclick = () => pg.asks[0].resolve({ outcome: "cancel", value: "" });
  const done = pg.box.copyDialogAsk(wtRefusal, { profile: plain, profileName: "claude", home, folderOk: true, hostOk: true });
  assert.strictEqual(pg.calls.length, 0, "nothing to measure for a worktree");
  const b = stepButtons(pg);
  assert.deepStrictEqual(Array.from(b, (x) => x.textContent), ["Use the main repo /home/u/repo"]);
  assert.strictEqual(pg.asks[0].opts.confirmLabel, "Use Host", "Host stays as the alternative");
  b[0].dispatchEvent({ type: "click" });
  const got = await done;
  assert.deepStrictEqual([got.outcome, got.dir], ["main", "/home/u/repo"]);
});

test("a worktree without main_repo, or a home repo: the sentence and a Choose another folder button; pressing it answers choose", async () => {
  for (const r of [{ ...wtRefusal, main_repo: undefined }, { ...refusal, git_home: true, inside: true }]) {
    const pg = cdPage();
    pg.els["ask-cancel"].onclick = () => pg.asks[0].resolve({ outcome: "cancel", value: "" });
    const done = pg.box.copyDialogAsk(r, { profile: plain, profileName: "claude", home, folderOk: true });
    const b = stepButtons(pg);
    assert.deepStrictEqual(Array.from(b, (x) => x.textContent), ["Choose another folder"]);
    b[0].dispatchEvent({ type: "click" });
    assert.strictEqual((await done).outcome, "choose");
  }
});

test("Restart (no folderOk): no step button, whatever the refusal carries, and a close is only a cancel", async () => {
  for (const r of [wtRefusal, { ...refusal, git_home: true }]) {
    const pg = cdPage();
    const done = pg.box.copyDialogAsk(r, { profile: plain, profileName: "claude", home });
    assert.strictEqual(stepButtons(pg).length, 0);
    pg.asks[0].resolve({ outcome: "cancel", value: "" });
    assert.strictEqual((await done).outcome, "cancel");
  }
});

test("the main repo's path is text, never markup", async () => {
  const pg = cdPage();
  const done = pg.box.copyDialogAsk({ ...wtRefusal, main_repo: "/a/<img src=x onerror=1>" }, { profile: plain, profileName: "claude", home, folderOk: true });
  const b = stepButtons(pg);
  assert.strictEqual(b[0].textContent, "Use the main repo /a/<img src=x onerror=1>");
  assert.ok(pg.asks[0].opts.extra.flatMap((n) => [n, ...cdAll(n)]).every((n) => !n.tag || ["div", "p", "button", "span", "a", "label"].includes(n.tag)), "no element made from the path");
  pg.asks[0].resolve({ outcome: "cancel", value: "" });
  await done;
});
