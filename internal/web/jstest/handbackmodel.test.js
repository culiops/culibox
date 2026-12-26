"use strict";
// handbackmodel.js: the words and shapes of the "Flagged for your review" panel (#346). Pure.
const test = require("node:test");
const assert = require("node:assert");
const hb = require("../static/handbackmodel.js");

const flag = (path, classes, more) => Object.assign({ path, classes, detail: "d", sha256: "", hash_note: "", target: "" }, more);
const rec = (flags, more) => Object.assign({ id: "a".repeat(32), kind: "clone", workspace: "", clone_of: "/r", branch: "feat", flags, inspected: 10, truncated: "" }, more);

test("handbackCountText: empty for 0, singular for 1, plural otherwise", () => {
  assert.strictEqual(hb.handbackCountText(0), "");
  assert.strictEqual(hb.handbackCountText(1), "1 file flagged for your review");
  assert.strictEqual(hb.handbackCountText(3), "3 files flagged for your review");
  assert.strictEqual(hb.handbackCountText(undefined), "");
  assert.strictEqual(hb.handbackCountText(-2), "");
});

test("handbackRows: 25 executables in one directory collapse to one group", () => {
  const flags = [];
  for (let i = 0; i < 25; i++) flags.push(flag("node_modules/x/bin" + i, ["executable"]));
  flags.push(flag("node_modules/x/notes.pdf", ["extension-mismatch", "executable"]));
  const rows = hb.handbackRows(rec(flags));
  assert.strictEqual(rows.length, 2);
  assert.strictEqual(rows[0].kind, "file", "the mismatch is a file row and comes first");
  assert.strictEqual(rows[0].path, "node_modules/x/notes.pdf");
  assert.strictEqual(rows[1].kind, "group");
  assert.strictEqual(rows[1].dir, "node_modules/x");
  assert.deepStrictEqual(rows[1].counts, { executable: 25, "exec-script": 0, archive: 0 });
  assert.strictEqual(rows[1].files.length, 25);
});

test("handbackRows: 20 in one directory do not collapse; 21 do", () => {
  const mk = (n) => Array.from({ length: n }, (_, i) => flag("d/f" + i, ["archive"]));
  const twenty = hb.handbackRows(rec(mk(20)));
  assert.strictEqual(twenty.length, 20);
  assert.ok(twenty.every((r) => r.kind === "file"));
  const more = hb.handbackRows(rec(mk(21)));
  assert.strictEqual(more.length, 1);
  assert.deepStrictEqual(more[0].counts, { executable: 0, "exec-script": 0, archive: 21 });
});

test("handbackRows: set-id and symlink flags are never grouped and come before the rest", () => {
  const flags = [];
  for (let i = 0; i < 30; i++) flags.push(flag("bin/t" + i, ["exec-script"]));
  flags.push(flag("bin/su", ["setuid-setgid", "executable"]));
  flags.push(flag("bin/link", ["symlink-outside"], { target: "/etc/passwd" }));
  const rows = hb.handbackRows(rec(flags));
  assert.deepStrictEqual(rows.map((r) => r.kind), ["file", "file", "group"]);
  assert.deepStrictEqual(rows.slice(0, 2).map((r) => r.path), ["bin/su", "bin/link"]);
  assert.strictEqual(rows[1].target, "/etc/passwd");
  assert.strictEqual(rows[2].counts["exec-script"], 30);
});

// A flag for a file with the exec bit and no "#!" line, as the daemon marks it.
const bare = (path) => flag(path, ["exec-script"], { no_shebang: true });

test("handbackRows: files with no #! line never fold a program or a script into their group (#423)", () => {
  const flags = [flag("t/prog", ["executable"]), flag("t/go.sh", ["exec-script"])];
  for (let i = 0; i < 25; i++) flags.push(bare("t/f" + i));
  const rows = hb.handbackRows(rec(flags));
  assert.deepStrictEqual(rows.map((r) => r.kind === "group" ? "group" : r.path), ["t/prog", "t/go.sh", "group"]);
  assert.strictEqual(rows[2].noShebang, true);
  assert.strictEqual(rows[2].dir, "t");
  assert.strictEqual(rows[2].files.length, 25);
  assert.deepStrictEqual(rows[2].counts, { executable: 0, "exec-script": 25, archive: 0 });
});

test("handbackRows: each kind is counted on its own per folder, 20 stay rows and 21 fold (#423)", () => {
  const prog = (i) => flag("d/p" + i, ["executable"]);
  const many = (n, f) => Array.from({ length: n }, (_, i) => f(i));
  const no = (i) => bare("d/t" + i);
  // 15 and 15 are 30 weak flags in one folder, but neither kind is over the limit.
  assert.ok(hb.handbackRows(rec([...many(15, prog), ...many(15, no)])).every((r) => r.kind === "file"));
  assert.strictEqual(hb.handbackRows(rec(many(20, no))).length, 20);
  assert.strictEqual(hb.handbackRows(rec(many(21, no))).length, 1);
  // Programs over the limit fold among themselves; the three files with no #! line stay rows.
  const rows = hb.handbackRows(rec([...many(21, prog), ...many(3, no)]));
  assert.deepStrictEqual(rows.map((r) => r.kind), ["group", "file", "file", "file"]);
  assert.strictEqual(rows[0].noShebang, undefined);
  assert.strictEqual(rows[0].files.length, 21);
  // Both over the limit: two groups, each with its own files.
  const two = hb.handbackRows(rec([...many(21, prog), ...many(22, no)]));
  assert.deepStrictEqual(two.map((r) => [r.kind, r.noShebang === true, r.files.length]), [["group", false, 21], ["group", true, 22]]);
});

test("handbackRows: a set-id file with no #! line stays its own row (#423)", () => {
  const flags = [flag("t/su", ["exec-script", "setuid-setgid"], { no_shebang: true })];
  for (let i = 0; i < 21; i++) flags.push(bare("t/f" + i));
  assert.deepStrictEqual(hb.handbackRows(rec(flags)).map((r) => r.kind), ["file", "group"]);
});

test("handbackRows: a file row carries what the panel shows", () => {
  const rows = hb.handbackRows(rec([flag("a/b.pdf", ["extension-mismatch"], { detail: "ELF in a .pdf", sha256: "ab12", hash_note: "not hashed: larger than 64 MiB" })]));
  assert.deepStrictEqual(rows, [{ kind: "file", path: "a/b.pdf", classes: ["extension-mismatch"], detail: "ELF in a .pdf", sha256: "ab12", hashNote: "not hashed: larger than 64 MiB", target: "" }]);
});

test("handbackRows: tolerates a missing record or flags", () => {
  assert.deepStrictEqual(hb.handbackRows(null), []);
  assert.deepStrictEqual(hb.handbackRows({ id: "x" }), []);
});

test("handbackFooter: clone, in-place and cut short", () => {
  assert.deepStrictEqual(hb.handbackFooter(rec([])), ["This is not a malware scan."]);
  assert.deepStrictEqual(hb.handbackFooter(rec([], { kind: "in-place" })),
    ["This is not a malware scan.", "These files have been on the host since the agent wrote them."]);
  assert.deepStrictEqual(hb.handbackFooter(rec([], { truncated: "stopped after 500000 entries" })),
    ["This is not a malware scan.", "stopped after 500000 entries"]);
  assert.deepStrictEqual(hb.handbackFooter(rec([], { kind: "in-place", truncated: "t" })),
    ["This is not a malware scan.", "These files have been on the host since the agent wrote them.", "t"]);
});

test("handbackFooter: the line for a disk that gives every file the exec bit (#423)", () => {
  const line = "This folder was checked on a disk that gives every file the exec bit, where the bit does not say what can run. Text files with no #! line can be missing from this list. Programs, archives and #! scripts are still flagged.";
  assert.deepStrictEqual(hb.handbackFooter(rec([], { kind: "in-place", exec_all: true, truncated: "t" })),
    ["This is not a malware scan.", "These files have been on the host since the agent wrote them.", line, "t"]);
  assert.deepStrictEqual(hb.handbackFooter(rec([], { kind: "in-place", exec_all: false })),
    ["This is not a malware scan.", "These files have been on the host since the agent wrote them."]);
});

test("handbackEmptyText and the window sentence", () => {
  assert.strictEqual(hb.handbackEmptyText(), "Nothing flagged. This is not a malware scan.");
  assert.match(hb.handbackWindowText(rec([], { kind: "in-place" })), /^Files created or changed while the session ran\.$/);
  assert.doesNotMatch(hb.handbackWindowText(rec([])), /session ran/);
  assert.strictEqual(hb.handbackAlreadyText(), "Already marked reviewed.");
  assert.strictEqual(hb.handbackChangedText(), "This list changed since you opened it. Review it, then mark reviewed again.");
});

test("handbackNoteText: a count, a cut-short scan that never reads as nothing flagged, or both", () => {
  assert.strictEqual(hb.handbackNoteText([{ id: "a", count: 2 }]), "2 files flagged for your review");
  assert.strictEqual(hb.handbackNoteText([{ id: "a", count: 1 }, { id: "b", count: 2 }]), "3 files flagged for your review");
  assert.strictEqual(hb.handbackNoteText([{ id: "a", count: 0, truncated: true }]), "Not everything was checked — open the review");
  assert.strictEqual(hb.handbackNoteText([{ id: "a", count: 2, truncated: true }]), "2 files flagged for your review · not everything was checked");
  assert.strictEqual(hb.handbackNoteText([{ id: "a", count: 0 }]), "");
  assert.strictEqual(hb.handbackNoteText(undefined), "");
  assert.deepStrictEqual(hb.handbackNoteIds([{ id: "a", count: 1 }, { id: "b", count: 0 }, { id: "c", count: 0, truncated: true }, null]), ["a", "c"]);
});

test("handbackPending, handbackSidebarText: only records with flags or a cut-short note count", () => {
  const rs = [rec([flag("a", ["archive"]), flag("b", ["archive"])]), rec([], { id: "b".repeat(32), truncated: "cut" }), rec([], { id: "c".repeat(32) })];
  assert.strictEqual(hb.handbackPending(rs).length, 2);
  assert.strictEqual(hb.handbackSidebarText(rs), "2 files flagged for your review");
  assert.strictEqual(hb.handbackSidebarText([rs[0]].slice(0, 1).map((r) => Object.assign({}, r, { flags: [flag("a", ["archive"])] }))), "1 file flagged for your review");
  assert.strictEqual(hb.handbackSidebarText([rs[1]]), hb.HANDBACK_CUT_SHORT, "a cut-short record alone is not counted as a file");
  assert.strictEqual(hb.handbackSidebarText([rs[1], rs[1]]), hb.HANDBACK_CUT_SHORT, "two cut-short records: still no file count");
  assert.strictEqual(hb.handbackSidebarText([rs[0], rs[1]]), "2 files flagged for your review", "files flagged count files, not records");
  assert.strictEqual(hb.handbackSidebarText([rs[2]]), "");
  assert.strictEqual(hb.handbackSidebarText(null), "");
});

test("handbackSelect: by id, ids, profile match, or everything pending", () => {
  const a = rec([flag("a", ["archive"])], { id: "1".repeat(32), clone_of: "/r1" });
  const b = rec([flag("b", ["archive"])], { id: "2".repeat(32), kind: "in-place", clone_of: "", workspace: "/w", branch: "" });
  const c = rec([flag("c", ["archive"])], { id: "3".repeat(32), clone_of: "/r2" });
  const all = [a, b, c];
  assert.deepStrictEqual(hb.handbackSelect(all, undefined), all);
  assert.deepStrictEqual(hb.handbackSelect(all, "2".repeat(32)), [b]);
  assert.deepStrictEqual(hb.handbackSelect(all, ["1".repeat(32), "3".repeat(32)]), [a, c]);
  assert.deepStrictEqual(hb.handbackSelect(all, { cloneOf: "/r2" }), [c]);
  assert.deepStrictEqual(hb.handbackSelect(all, { workspace: "/w" }), [b]);
  assert.deepStrictEqual(hb.handbackSelect(all, { cloneOf: "/none" }), all, "a profile that matches nothing shows all pending, not an empty panel");
});

test("handbackProfileSel: a copy by its original, a folder profile by its folder", () => {
  assert.deepStrictEqual(hb.handbackProfileSel({ clone_of: "/r", default_cwd: "/c" }), { cloneOf: "/r" });
  assert.deepStrictEqual(hb.handbackProfileSel({ default_cwd: "/w" }), { workspace: "/w" });
  assert.strictEqual(hb.handbackProfileSel({}), undefined);
  assert.strictEqual(hb.handbackProfileSel(null), undefined);
});

test("handbackSessionNotes and handbackSessionText: a session's own notes, hidden once reviewed", () => {
  const s = { id: "s", agent: "p", handback: { id: "h1", count: 2, in_place: true }, return: { flagged: [{ id: "h2", count: 1, branch: "x" }] } };
  assert.deepStrictEqual(hb.handbackSessionNotes(s).map((n) => n.id), ["h1", "h2"]);
  assert.strictEqual(hb.handbackSessionText(s), "3 files flagged for your review");
  assert.strictEqual(hb.handbackSessionText(s, new Set(["h2"])), "1 file flagged for your review");
  assert.strictEqual(hb.handbackSessionText(s, new Set()), "");
  assert.strictEqual(hb.handbackSessionText({ id: "s" }), "");
  assert.strictEqual(hb.handbackSessionText(null), "");
});

test("handbackNews: the first poll seeds; a new in-place note toasts once", () => {
  const ended = (note) => ({ id: "s1", agent: "p", handback: note });
  const first = hb.handbackNews(null, [ended({ id: "h1", count: 2, in_place: true })]);
  assert.deepStrictEqual(first.toasts, []);
  assert.strictEqual(first.seen.length, 1);
  const quiet = hb.handbackNews(first.seen, [ended({ id: "h1", count: 2, in_place: true })]);
  assert.deepStrictEqual(quiet.toasts, []);
  const fresh = hb.handbackNews(first.seen, [ended({ id: "h1", count: 2, in_place: true }), { id: "s2", agent: "q", handback: { id: "h2", count: 1, in_place: true } }]);
  assert.deepStrictEqual(fresh.toasts, [{ text: "q: 1 file flagged for your review", ids: ["h2"] }]);
  const cut = hb.handbackNews([], [{ id: "s3", agent: "q", handback: { id: "h3", count: 0, in_place: true, truncated: true } }]);
  assert.deepStrictEqual(cut.toasts, [{ text: "q: Not everything was checked — open the review", ids: ["h3"] }]);
  const none = hb.handbackNews([], [{ id: "s4", agent: "q", handback: { id: "h4", count: 0, in_place: true } }]);
  assert.deepStrictEqual(none.toasts, [], "a scan that flagged nothing and finished says nothing");
  assert.deepStrictEqual(hb.handbackNews(["x"], null).toasts, []);
});

test("handbackDue: a refresh is due when never done or the interval has passed", () => {
  assert.strictEqual(hb.handbackDue(0, 1000, 30000), true);
  assert.strictEqual(hb.handbackDue(1000, 20000, 30000), false);
  assert.strictEqual(hb.handbackDue(1000, 31000, 30000), true);
});

test("no wording from the model says clean, safe or no threats", () => {
  const out = [];
  out.push(hb.handbackAlreadyText(), hb.handbackChangedText(), hb.handbackCountText(0), hb.handbackCountText(1), hb.handbackCountText(9), hb.handbackEmptyText());
  out.push(...hb.handbackFooter(rec([], { kind: "in-place", truncated: "cut" })));
  out.push(hb.handbackWindowText(rec([], { kind: "in-place" })), hb.handbackWindowText(rec([])));
  out.push(hb.handbackNoteText([{ id: "a", count: 0, truncated: true }]), hb.handbackNoteText([{ id: "a", count: 3, truncated: true }]));
  out.push(hb.handbackSidebarText([rec([flag("a", ["archive"])])]), hb.handbackSidebarText([rec([], { truncated: "x" })]));
  out.push(hb.HANDBACK_TITLE, hb.handbackClassText("extension-mismatch"), hb.handbackClassText("executable"), hb.handbackClassText("exec-script"),
    hb.handbackClassText("archive"), hb.handbackClassText("setuid-setgid"), hb.handbackClassText("symlink-outside"));
  for (const s of out) assert.doesNotMatch(s, /\b(clean|safe|no threats)\b/i, s);
  assert.strictEqual(hb.HANDBACK_TITLE, "Flagged for your review");
});

// --- the guard's list: "Runs on the host by itself" (#405) ---------------------------------------

const KINDS = ["submodule", "agent", "mcp", "env", "mise", "hooks", "package", "editor", "git", "import", "named", "link", "ignored", "tools"];
const hfRow = (i, kind) => ({ path: "p/" + i, kind: kind || "agent" });

test("the section's words are exact", () => {
  assert.strictEqual(hb.HOSTFILE_TITLE, "Runs on the host by itself");
  assert.strictEqual(hb.HOSTFILE_SUBLINE, "Host tools load or run these without asking. Open each and check it.");
  assert.strictEqual(hb.HOSTFILE_EMPTY, "None found in this branch's changes.");
});

test("hostFileKindText: the exact reason for each of the 14 kinds, and the fallback for anything else", () => {
  const want = {
    submodule: "Submodule pointer: git can fetch other code",
    agent: "Agent instructions or settings (Claude Code and others)",
    mcp: "MCP server config: starts programs",
    env: "Environment file a shell tool loads in this folder",
    mise: "mise config: can run tasks and hooks",
    hooks: "Git hook manager config or hook",
    package: "Package manager config: runs what it names",
    editor: "Editor or dev container config: can run tasks",
    git: "Git attributes, ignore rules or config",
    import: "A file CLAUDE.md imports",
    named: "A file a host tool's settings name",
    link: "A file a protected name links to: host tools load it through the link",
    ignored: "Matches your ignore rules (folders host tools load from)",
    tools: "A file in a folder your boxes run programs from",
  };
  assert.deepStrictEqual(Object.keys(want).sort(), KINDS.slice().sort());
  for (const k of KINDS) assert.strictEqual(hb.hostFileKindText(k), want[k], k);
  const fallback = "Host tools load or run it by themselves";
  for (const k of ["", "future-kind", undefined, null, 7, "toString", "__proto__", "constructor"]) assert.strictEqual(hb.hostFileKindText(k), fallback, String(k));
  assert.deepStrictEqual(Object.keys(hb.HOSTFILE_KIND_TEXT).sort(), KINDS.slice().sort());
});

test("hostFileRows: rows carry path, kind and reason; up to 20 are shown, the rest folded", () => {
  const few = hb.hostFileRows({ rows: [hfRow(1, "mcp"), hfRow(2, "nope")], more: 0 });
  assert.deepStrictEqual(few.shown, [
    { path: "p/1", kind: "mcp", reason: "MCP server config: starts programs" },
    { path: "p/2", kind: "nope", reason: "Host tools load or run it by themselves" },
  ]);
  assert.deepStrictEqual([few.rest, few.moreText, few.error, few.empty], [[], "", "", ""]);
  const many = hb.hostFileRows({ rows: Array.from({ length: 25 }, (_, i) => hfRow(i)), more: 0 });
  assert.strictEqual(many.shown.length, 20);
  assert.strictEqual(many.rest.length, 5);
  assert.strictEqual(many.moreText, "and 5 more");
  assert.strictEqual(many.rest[0].path, "p/20");
  const exact = hb.hostFileRows({ rows: Array.from({ length: 20 }, (_, i) => hfRow(i)) });
  assert.deepStrictEqual([exact.shown.length, exact.rest.length, exact.moreText], [20, 0, ""]);
});

test("hostFileRows: the server's own 'more' (past its cap) is counted and said, never dropped", () => {
  const m = hb.hostFileRows({ rows: Array.from({ length: 25 }, (_, i) => hfRow(i)), more: 7 });
  assert.strictEqual(m.moreText, "and 12 more");
  assert.strictEqual(m.rest.length, 5);
  assert.strictEqual(m.unlisted, "7 more are not listed here.");
  const only = hb.hostFileRows({ rows: [hfRow(1)], more: 1 });
  assert.deepStrictEqual([only.shown.length, only.rest.length, only.moreText, only.unlisted], [1, 0, "and 1 more", "1 more is not listed here."]);
});

test("hostFileRows: no rows is the exact empty sentence; an error is its sentence, never the empty one", () => {
  for (const hf of [{ rows: [], more: 0 }, { rows: null }, {}, null, undefined]) {
    const r = hb.hostFileRows(hf);
    assert.strictEqual(r.empty, "None found in this branch's changes.");
    assert.strictEqual(r.error, "");
    assert.deepStrictEqual([r.shown, r.rest], [[], []]);
  }
  const e = hb.hostFileRows({ rows: [], more: 0, error: "could not read .mcp.json" });
  assert.strictEqual(e.error, "could not read .mcp.json");
  assert.strictEqual(e.empty, "", "an unreadable list is not 'None found'");
  assert.deepStrictEqual(e.shown, []);
  const both = hb.hostFileRows({ rows: [hfRow(1)], error: "cut" });
  assert.strictEqual(both.error, "cut");
  assert.deepStrictEqual(both.shown, [], "rows beside an error are meaningless");
});

test("hostFileRows: a hostile path stays a plain string; a row without a path is left out", () => {
  const evil = "--output=/tmp/x\n<img src=x onerror=alert(1)>";
  const r = hb.hostFileRows({ rows: [{ path: evil, kind: "agent" }, { kind: "agent" }, null, { path: "", kind: "env" }] });
  assert.deepStrictEqual(r.shown.map((x) => x.path), [evil]);
});

test("no host-file text calls a branch safe or clean", () => {
  const out = [hb.HOSTFILE_TITLE, hb.HOSTFILE_SUBLINE, hb.HOSTFILE_EMPTY, hb.hostFileKindText("x"), ...KINDS.map(hb.hostFileKindText)];
  for (const s of out) assert.doesNotMatch(s, /\b(clean|safe|no threats|nothing found)\b/i, s);
});

// --- the phone's host-run line (#405) -------------------------------------------------------------

const hrSess = (ret, more) => Object.assign({ id: "s", agent: "dev", clone_of: "/h/r", return: Object.assign({ profile: "p1" }, ret) }, more);

test("handbackHostRunModel: nothing to say is null", () => {
  for (const s of [undefined, null, {}, { return: {} }, hrSess({ host_run: [] }), hrSess({ host_run: "x" }), hrSess({ host_run: [{ branch: "a", count: 0 }] })]) {
    assert.strictEqual(hb.handbackHostRunModel(s), null, JSON.stringify(s));
  }
});

test("handbackHostRunModel: one branch is the words What came home uses, with the branch to open", () => {
  const m = hb.handbackHostRunModel(hrSess({ host_run: [{ branch: "feat", count: 2 }] }));
  assert.deepStrictEqual(JSON.parse(JSON.stringify(m)), { text: "Runs on the host by itself: 2", sel: { profile: "p1", branch: "feat", of: "/h/r" } });
});

test("handbackHostRunModel: several branches add up, and the selection lists them in the server's order", () => {
  const m = hb.handbackHostRunModel(hrSess({ host_run: [{ branch: "a", count: 1 }, { branch: "b", count: 3 }] }));
  assert.strictEqual(m.text, "Runs on the host by itself: 4");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(m.sel)), { profile: "p1", branches: ["a", "b"], of: "/h/r" });
});

test("handbackHostRunModel: a list that could not be made is said, never an empty or a zero", () => {
  const only = hb.handbackHostRunModel(hrSess({ host_run: [{ branch: "a", count: 0, failed: true }] }));
  assert.strictEqual(only.text, "Runs on the host by itself: not checked");
  const some = hb.handbackHostRunModel(hrSess({ host_run: [{ branch: "a", count: 2 }, { branch: "b", failed: true }] }));
  assert.strictEqual(some.text, "Runs on the host by itself: 2, not all checked");
  assert.deepStrictEqual(some.sel.branches, ["a", "b"], "the failed branch is opened too: its panel says why");
});

test("handbackHostRunModel: a branch with a flagged note is left to the flagged line (with or without box/)", () => {
  const host = [{ branch: "a", count: 1 }, { branch: "b", count: 2 }, { branch: "c", failed: true }];
  for (const flagged of [[{ id: "i", count: 1, branch: "box/a" }], [{ id: "i", count: 1, branch: "a" }]]) {
    const m = hb.handbackHostRunModel(hrSess({ host_run: host, flagged }));
    assert.strictEqual(m.text, "Runs on the host by itself: 2, not all checked");
    assert.deepStrictEqual(m.sel.branches, ["b", "c"]);
  }
  // A host_run note that itself says "box/a" matches a flagged "a".
  assert.strictEqual(hb.handbackHostRunModel(hrSess({ host_run: [{ branch: "box/a", count: 1 }], flagged: [{ id: "i", branch: "a" }] })), null);
  // Every branch flagged: nothing left to show.
  assert.strictEqual(hb.handbackHostRunModel(hrSess({ host_run: [{ branch: "a", count: 1 }], flagged: [{ id: "i", branch: "box/a" }] })), null);
});

test("handbackHostRunModel: malformed entries and non-positive counts are ignored", () => {
  const m = hb.handbackHostRunModel(hrSess({ host_run: [null, 7, "x", {}, { branch: "", count: 3 }, { branch: 5, count: 3 }, { branch: "z", count: -1 }, { branch: "y", count: "2" }, { branch: "ok", count: 2 }] }));
  assert.strictEqual(m.text, "Runs on the host by itself: 2");
  assert.deepStrictEqual(m.sel, { profile: "p1", branch: "ok", of: "/h/r" });
});

test("handbackHostRunModel: the profile falls back to the session's agent, the repo to empty; no profile at all is null", () => {
  const host = [{ branch: "a", count: 1 }];
  const m = hb.handbackHostRunModel({ id: "s", agent: "dev", return: { host_run: host } });
  assert.deepStrictEqual(JSON.parse(JSON.stringify(m.sel)), { profile: "dev", branch: "a", of: "" });
  assert.strictEqual(hb.handbackHostRunModel({ id: "s", return: { host_run: host } }), null);
});

test("handbackHostRunModel: a hostile branch name is data in the selection; the text holds only fixed words and a number", () => {
  const evil = "x<img src=x onerror=alert(1)>";
  const m = hb.handbackHostRunModel(hrSess({ host_run: [{ branch: evil, count: 1 }] }));
  assert.strictEqual(m.sel.branch, evil);
  assert.strictEqual(m.text, "Runs on the host by itself: 1");
  assert.doesNotMatch(m.text, /\b(clean|safe|no threats)\b/i);
});

// --- #420: why the panel lists files, and the scripts a box only edited ---

test("handbackReasonText picks the strongest class", () => {
  assert.strictEqual(hb.handbackReasonText(["exec-script", "setuid-setgid"]), "It runs with its owner's rights, not yours.");
  assert.strictEqual(hb.handbackReasonText(["archive", "executable"]), "A compiled program.");
  assert.strictEqual(hb.handbackReasonText(["archive", "exec-script", "extension-mismatch"]), "Its content is not what its name says.");
  assert.strictEqual(hb.handbackReasonText(["symlink-outside", "executable"]), "It points outside the repo.");
  assert.strictEqual(hb.handbackReasonText(["executable", "exec-script"]), "A compiled program.");
  assert.strictEqual(hb.handbackReasonText(["exec-script"]), "A script with the exec bit: it can run as a program.");
  assert.strictEqual(hb.handbackReasonText(["archive"]), "An archive: CuliBox does not look inside it.");
  assert.strictEqual(hb.handbackReasonText(["from-the-future"]), "");
  assert.strictEqual(hb.handbackReasonText([]), "");
  assert.strictEqual(hb.handbackReasonText(undefined), "");
  assert.strictEqual(hb.handbackReasonText(["toString", "constructor"]), "");
});

test("the lead and the edited copy are the spec's words", () => {
  assert.strictEqual(hb.HANDBACK_LEAD, "Files a box brought back that can run as a program or are not what their name says. Open one to see its change.");
  assert.strictEqual(hb.EDITED_TITLE, "Scripts edited");
  assert.strictEqual(hb.EDITED_SUBLINE, "Scripts and other files with the exec bit that main already has and the box only changed. They are not flagged. Open one to see its change.");
});

test("editedRows: null when absent or empty, rows split at 20, an error is a sentence", () => {
  assert.strictEqual(hb.editedRows(undefined), null);
  assert.strictEqual(hb.editedRows(null), null);
  assert.strictEqual(hb.editedRows({ rows: [], count: 0 }), null);
  const one = hb.editedRows({ rows: ["a.sh"], count: 1 });
  assert.deepStrictEqual({ count: one.count, shown: one.shown, rest: one.rest, error: one.error, moreText: one.moreText, unlisted: one.unlisted },
    { count: 1, shown: ["a.sh"], rest: [], error: "", moreText: "", unlisted: "" });
  const paths = Array.from({ length: 27 }, (_, i) => "s/" + i + ".sh");
  const many = hb.editedRows({ rows: paths, count: 27 });
  assert.strictEqual(many.shown.length, 20);
  assert.strictEqual(many.rest.length, 7);
  assert.strictEqual(many.moreText, "and 7 more");
  const cut = hb.editedRows({ rows: paths.slice(0, 5), count: 230 });
  assert.strictEqual(cut.count, 230);
  assert.strictEqual(cut.moreText, "and 225 more");
  assert.strictEqual(cut.unlisted, "225 more are not listed here.");
  const err = hb.editedRows({ rows: [], count: 0, error: "Could not read the scripts." });
  assert.strictEqual(err.error, "Could not read the scripts.");
  assert.strictEqual(err.count, 0);
  assert.deepStrictEqual(err.shown, []);
  assert.strictEqual(hb.editedRows({ rows: [1, "", null, "ok.sh"], count: 4 }).shown.length, 1, "only non-empty strings are paths");
});

// #424: one source for the words each place says.
test("the sidebar footer says what handbackCountText says for its number (one source)", () => {
  const rs = [rec([flag("a", ["archive"]), flag("b", ["archive"]), flag("c", ["archive"])])];
  assert.strictEqual(hb.handbackSidebarText(rs), hb.handbackCountText(3));
});

test("handbackKeptText: the Came home merged line's flagged part, singular and plural", () => {
  assert.strictEqual(hb.handbackKeptText(1), "1 has files flagged for review");
  assert.strictEqual(hb.handbackKeptText(3), "3 have files flagged for review");
});

test("hostRunCountText: the title and a number, with the not-checked forms; the phone row model uses it", () => {
  assert.strictEqual(hb.hostRunCountText(2, false), "Runs on the host by itself: 2");
  assert.strictEqual(hb.hostRunCountText(2), "Runs on the host by itself: 2");
  assert.strictEqual(hb.hostRunCountText(2, true), "Runs on the host by itself: 2, not all checked");
  assert.strictEqual(hb.hostRunCountText(0, true), "Runs on the host by itself: not checked");
  assert.ok(hb.hostRunCountText(1).startsWith(hb.HOSTFILE_TITLE + ": "));
});

test("changesModel: counts, short ids, status words, folds, cut and empty sentences; an error has no lists (#426)", () => {
  const m = hb.changesModel({ base: "dev", commits: [{ id: "0123456789", subject: "s" }, null, { id: "", subject: "x" }], commits_cut: true, files: [{ path: "a", status: "A" }, { path: "", status: "M" }, { path: "b", status: "Q" }], files_cut: false });
  assert.deepStrictEqual(m.commits.shown, [{ id: "01234567", subject: "s" }]);
  assert.strictEqual(m.commits.head, "1 commit not on dev");
  assert.strictEqual(m.commits.cut, "The newest 1 commit is listed; more are not.");
  assert.deepStrictEqual(m.files.shown.map((f) => f.statusText), ["added", "changed"], "an unknown letter is 'changed'");
  assert.strictEqual(m.files.cut, "");
  assert.strictEqual(m.files.head, "2 files changed");
  const e = hb.changesModel({});
  assert.strictEqual(e.commits.empty, "No commits that are not on the base branch.");
  assert.strictEqual(e.files.empty, "No changed files.");
  const err = hb.changesModel({ error: "no" });
  assert.strictEqual(err.error, "no");
  assert.strictEqual(err.commits, null);
  const big = hb.changesModel({ files: Array.from({ length: 2000 }, (_, i) => ({ path: "f" + i, status: "M" })) });
  assert.strictEqual(big.files.shown.length, 20);
  assert.strictEqual(big.files.moreText, "and 1980 more");
});

test("changesModel: a cut list says how many are shown with the right plural (#426)", () => {
  const cut = (n) => hb.changesModel({ base: "main", commits: Array.from({ length: n }, (_, i) => ({ id: "a".repeat(40), subject: "s" + i })), commits_cut: true, files: [{ path: "a", status: "M" }], files_cut: true });
  assert.strictEqual(cut(1).commits.cut, "The newest 1 commit is listed; more are not.");
  assert.strictEqual(cut(200).commits.cut, "The newest 200 commits are listed; more are not.");
  assert.strictEqual(cut(1).files.cut, "The first 1 file is listed; more are not.");
  assert.strictEqual(hb.changesModel({ base: "main", files: [{ path: "a" }, { path: "b" }], files_cut: true }).files.cut, "The first 2 files are listed; more are not.");
});
