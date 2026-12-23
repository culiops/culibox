"use strict";
// workhome.js: the wording for where a private copy's work goes and what is not home.
const test = require("node:test");
const assert = require("node:assert");
const { workHomeSuffix, notHomeCount, notHomeLabel, notHomeReasonText, notHomeTitle, notHomeFix, returnToastText, returnSig, notHomeNews, returnNews, uncommittedLabel, notHomeLine, hostReturnToast, notHomeSig, notHomeAnnounceSig, sessionNotHome, sessionNotHomeState, notHomeHostSigs, mergeReasonText, mergeToastPart, mergeSig, mergeLastLine, mergeHomeLine, mergeHomeTarget, homeCopyLines } = require("../static/workhome.js");

const ON = " · work comes home as box/* branches";
const OFF = " · work stays in the copy (auto-return off)";

test("suffix: pr says work goes out as a PR; auto_return decides whether box/* comes home too", () => {
  const PR_ON = " · work comes home as a PR and as box/* branches";
  const PR_OFF = " · work goes out as a PR; box/* return is off";
  assert.strictEqual(workHomeSuffix({ clone_of: "/r", auto_return: true }, true), PR_ON);
  assert.strictEqual(workHomeSuffix({ clone_of: "/r", auto_return: false }, true), PR_OFF);
  assert.strictEqual(workHomeSuffix({ clone_of: "/r" }, true), PR_OFF);
  assert.strictEqual(workHomeSuffix({ clone_of: "/r", auto_return: true }, false), ON);
  assert.strictEqual(workHomeSuffix({ clone_of: "/r" }, false), OFF);
  assert.strictEqual(workHomeSuffix({ clone_of: "" }, true), "");
  assert.strictEqual(workHomeSuffix(null, true), "");
});

test("suffix: on and off for a private copy, empty for anything else", () => {
  assert.strictEqual(workHomeSuffix({ clone_of: "/r", auto_return: true }), ON);
  assert.strictEqual(workHomeSuffix({ clone_of: "/r", auto_return: false }), OFF);
  // the server omits auto_return when it is false (omitempty), so a missing value is off
  assert.strictEqual(workHomeSuffix({ clone_of: "/r" }), OFF);
  assert.strictEqual(workHomeSuffix({ clone_of: "", auto_return: true }), "");
  assert.strictEqual(workHomeSuffix({}), "");
  assert.strictEqual(workHomeSuffix(null), "");
  assert.strictEqual(workHomeSuffix(undefined), "");
});

test("count: branches of a state, 0 for no state", () => {
  assert.strictEqual(notHomeCount(null), 0);
  assert.strictEqual(notHomeCount({ branches: [] }), 0);
  assert.strictEqual(notHomeCount({ branches: [{ branch: "a" }, { branch: "b" }] }), 2);
});

test("label: empty, singular, plural, and the error-only label", () => {
  assert.strictEqual(notHomeLabel(null), "");
  assert.strictEqual(notHomeLabel({ branches: [] }), "");
  assert.strictEqual(notHomeLabel({ branches: [{ branch: "feat", reason: "off" }] }), "1 branch not home");
  assert.strictEqual(notHomeLabel({ branches: [{ branch: "a" }, { branch: "b" }] }), "2 branches not home");
  assert.strictEqual(notHomeLabel({ branches: [], error: "could not check" }), "work not checked");
  // branches win over the error when both are present
  assert.strictEqual(notHomeLabel({ branches: [{ branch: "a" }], error: "x" }), "1 branch not home");
});

test("reason text: one line per known reason, naming box/<branch>", () => {
  const r = (reason) => notHomeReasonText({ branch: "feat", reason });
  assert.strictEqual(r("not-ff"), "box/feat on the host has commits this branch lacks");
  assert.strictEqual(r("off"), "box/feat was not brought home: auto-return is off for this project");
  assert.strictEqual(r("checked-out"), "box/feat is checked out in your repo, so it did not move");
  assert.strictEqual(r("refused"), "the host refused the history of box/feat");
  assert.strictEqual(r("too-large"), "box/feat is too large to bring home automatically");
  assert.strictEqual(r("name"), "box/feat is not a valid branch name for the host");
  assert.strictEqual(r("deferred"), "box/feat was not tried in this run");
  assert.strictEqual(r("failed"), "box/feat could not be brought home");
});

test("reason text: an unknown reason from a newer server gets the generic line", () => {
  assert.strictEqual(notHomeReasonText({ branch: "feat", reason: "bogus" }), "box/feat was not brought home");
  assert.strictEqual(notHomeReasonText({ branch: "feat", reason: "" }), "box/feat was not brought home");
  // a prototype key is not a reason: it must not reach an inherited property
  assert.strictEqual(notHomeReasonText({ branch: "feat", reason: "constructor" }), "box/feat was not brought home");
  assert.strictEqual(notHomeReasonText({ branch: "feat", reason: "__proto__" }), "box/feat was not brought home");
});

test("reason text: a box-derived branch name is passed through verbatim", () => {
  assert.strictEqual(notHomeReasonText({ branch: "<img src=x>", reason: "not-ff" }),
    "box/<img src=x> on the host has commits this branch lacks");
});

test("fix: each reason, with and without -base", () => {
  const f = (base, reason) => notHomeFix("work", base, { branch: "feat", reason });
  // #426: off, deferred, failed (and a reason a newer server adds) have the Bring work home now button at both widths: no typed command.
  assert.strictEqual(f("main", "off"), "Use Bring work home now.");
  assert.strictEqual(f("master", "off"), "Use Bring work home now.");
  // #426: a not-ff or refused branch has a button, so its fix names no typed command or flag.
  assert.strictEqual(f("main", "not-ff"), "");
  assert.strictEqual(f("master", "not-ff"), "");
  assert.strictEqual(f("main", "refused"), "Rebase it in the box onto origin/main.", "a refusal no flag overrides: only the rebase");
  assert.strictEqual(f("master", "refused"), "Rebase it in the box onto origin/master.");
  const ov = (base) => notHomeFix("work", base, { branch: "feat", reason: "refused", overridable: true });
  assert.strictEqual(ov("main"), "Rebase it in the box onto origin/main, or bring it home anyway after checking it.");
  assert.strictEqual(ov("master"), "Rebase it in the box onto origin/master, or bring it home anyway after checking it.");
  for (const r of ["not-ff", "refused"]) for (const o of [true, undefined]) assert.ok(!/clone fetch|allow-old-history|`/.test(notHomeFix("work", "dev", { branch: "feat", reason: r, overridable: o })), r + " names no command");
  for (const reason of ["deferred", "failed"]) {
    assert.strictEqual(f("main", reason), "Use Bring work home now.");
    assert.strictEqual(f("master", reason), "Use Bring work home now.");
    assert.ok(!/clone fetch|`/.test(f("master", reason)), reason + " names no command");
  }
});

test("fix: too-large, checked-out and name say the one thing to do, the same at both widths (#425)", () => {
  const big = "Over 512 MiB. Make the branch smaller in the box (drop large files from its commits), then Bring work home now.";
  const name = "Rename the branch in the box: letters, digits and . _ / -, starting with a letter or digit.";
  for (const desktop of [true, false, undefined]) {
    for (const base of ["main", "master", ""]) {
      assert.strictEqual(notHomeFix("work", base, { branch: "feat", reason: "too-large" }, desktop), big);
      assert.strictEqual(notHomeFix("work", base, { branch: "feat", reason: "name" }, desktop), name);
      assert.strictEqual(notHomeFix("work", base, { branch: "feat", reason: "checked-out", detail: "box/feat is checked out in /home/you/work/k; not moved" }, desktop),
        "Switch the worktree at /home/you/work/k to another branch, then Bring work home now.");
    }
  }
  assert.ok(!/clone fetch/.test(notHomeFix("work", "main", { branch: "feat", reason: "too-large" }, false)), "the phone no longer offers a fetch that fails again");
});

test("fix: checked-out reads the path from the detail and falls back to your repo when it does not parse", () => {
  const f = (detail) => notHomeFix("work", "main", { branch: "feat", reason: "checked-out", detail });
  assert.strictEqual(f("box/feat is checked out in /a b/c; d; not moved"), "Switch the worktree at /a b/c; d to another branch, then Bring work home now.");
  assert.strictEqual(f("box/feat is checked out in <img src=x>; not moved"), "Switch the worktree at <img src=x> to another branch, then Bring work home now.", "the path is plain text");
  const fallback = "Switch your repo to another branch, then Bring work home now.";
  for (const d of [undefined, null, "", "checked out at /home/you/work/k", "box/feat is checked out in ; not moved", "box/feat is checked out in /x", 7]) assert.strictEqual(f(d), fallback, String(d));
  assert.strictEqual(notHomeFix("work", "main", { branch: "feat", reason: "checked-out" }), fallback);
});

test("fix: an unknown reason gets the generic fix", () => {
  assert.strictEqual(notHomeFix("work", "main", { branch: "feat", reason: "bogus" }), "Use Bring work home now.");
  assert.strictEqual(notHomeFix("work", "main", { branch: "feat", reason: "constructor" }), "Use Bring work home now.");
});

test("fix: an empty base is treated as main", () => {
  assert.strictEqual(notHomeFix("work", "", { branch: "feat", reason: "off" }), "Use Bring work home now.");
  assert.strictEqual(notHomeFix("work", undefined, { branch: "feat", reason: "refused" }), "Rebase it in the box onto origin/main.");
});

test("toast: nothing to say gives empty", () => {
  assert.strictEqual(returnToastText("p", null), "");
  assert.strictEqual(returnToastText("p", undefined), "");
  assert.strictEqual(returnToastText("p", { trigger: "exit", home: [], not_home: [] }), "");
});

test("toast: a skipped run gives empty, whatever else it carries", () => {
  assert.strictEqual(returnToastText("p", { trigger: "exit", skipped: "in-use", home: ["box/feat"], not_home: [] }), "");
  assert.strictEqual(returnToastText("p", { trigger: "now", skipped: "unavailable", not_home: [{ branch: "feat", reason: "off" }] }), "");
});

test("toast: home only, not home only, and both", () => {
  assert.strictEqual(returnToastText("p", { trigger: "exit", home: ["box/feat"], not_home: [] }), "p: box/feat came home");
  assert.strictEqual(returnToastText("p", { trigger: "exit", home: [], not_home: [{ branch: "feat", reason: "not-ff" }] }), "p: 1 branch not home");
  assert.strictEqual(returnToastText("p", { trigger: "exit", home: [], not_home: [{ branch: "a", reason: "off" }, { branch: "b", reason: "off" }] }),
    "p: 2 branches not home");
  assert.strictEqual(returnToastText("p", { trigger: "exit", home: ["box/feat"], not_home: [{ branch: "x", reason: "not-ff" }] }),
    "p: box/feat came home · 1 branch not home");
  assert.strictEqual(returnToastText("p", { trigger: "exit", home: ["box/a", "box/b"], not_home: [] }), "p: box/a, box/b came home");
});

test("toast: a manual run with nothing to do says all work is home", () => {
  assert.strictEqual(returnToastText("p", { trigger: "now", home: [], not_home: [] }), "p: all work is home");
  assert.strictEqual(returnToastText("p", { trigger: "exit", home: [], not_home: [] }), "");
});

test("toast: an error with nothing home says work not checked", () => {
  assert.strictEqual(returnToastText("p", { trigger: "now", error: "could not check" }), "p: work not checked");
});

test("toast: box-derived strings are passed through as text", () => {
  assert.strictEqual(returnToastText("p", { trigger: "exit", home: ["box/<img src=x>"], not_home: [] }),
    "p: box/<img src=x> came home");
});

test("sig: name at at", () => {
  assert.strictEqual(returnSig("p", "2026-10-31T10:00:00Z"), "p@2026-10-31T10:00:00Z");
});

test("news: one toast for a new sig, none for the same sig again", () => {
  const profiles = [{ name: "p", not_home: { at: "A", branches: [{ branch: "feat", reason: "off" }] } }];
  const first = notHomeNews([], profiles);
  assert.deepStrictEqual(first, { toasts: ["p: 1 branch not home"], profiles: ["p"], merges: [null], seen: ["p@feat:off"] });
  const again = notHomeNews(first.seen, profiles);
  assert.deepStrictEqual(again, { toasts: [], profiles: [], merges: [], seen: ["p@feat:off"] });
});

test("news: a different not-home set toasts again", () => {
  const seen = ["p@feat:off"];
  const profiles = [{ name: "p", not_home: { at: "B", branches: [{ branch: "a", reason: "off" }, { branch: "b", reason: "not-ff" }] } }];
  assert.deepStrictEqual(notHomeNews(seen, profiles), { toasts: ["p: 2 branches not home"], profiles: ["p"], merges: [null], seen: ["p@a:off,b:not-ff"] });
});

test("notHomeSig: a missing branch or reason is empty, never the word undefined", () => {
  assert.strictEqual(notHomeSig("p", { branches: [{ branch: "a" }, { reason: "off" }, null] }), "p@:,:off,a:");
  assert.ok(!notHomeSig("p", { branches: [{ branch: "a" }] }).includes("undefined"));
});

test("news: no toast for a profile with no branches, even with an error", () => {
  const profiles = [
    { name: "a", not_home: null },
    { name: "b", not_home: { at: "A", branches: [], error: "could not check" } },
    { name: "c" },
  ];
  assert.deepStrictEqual(notHomeNews([], profiles), { toasts: [], profiles: [], merges: [], seen: [] });
});

test("news: seen is pruned to the sigs still not home, and the input is not mutated", () => {
  const seen = ["gone@x:off", "p@feat:off"];
  const profiles = [
    { name: "p", not_home: { at: "A", branches: [{ branch: "feat", reason: "off" }] } },
    { name: "q", not_home: { at: "C", branches: [{ branch: "x", reason: "off" }] } },
  ];
  assert.deepStrictEqual(notHomeNews(seen, profiles), { toasts: ["q: 1 branch not home"], profiles: ["q"], merges: [null], seen: ["p@feat:off", "q@x:off"] });
  assert.deepStrictEqual(seen, ["gone@x:off", "p@feat:off"]);
});

test("news: a box-derived branch name never reaches a toast as markup", () => {
  const profiles = [{ name: "p", not_home: { at: "A", branches: [{ branch: "<img src=x>", reason: "not-ff" }] } }];
  const { toasts } = notHomeNews([], profiles);
  assert.deepStrictEqual(toasts, ["p: 1 branch not home"]);
  assert.ok(!toasts.join("").includes("<img"));
});

test("notHomeTitle: one reason line per branch, or the error alone", () => {
  assert.strictEqual(notHomeTitle(null), "");
  assert.strictEqual(
    notHomeTitle({ branches: [{ branch: "a", reason: "not-ff" }, { branch: "b", reason: "checked-out" }] }),
    "box/a on the host has commits this branch lacks\nbox/b is checked out in your repo, so it did not move");
  assert.strictEqual(notHomeTitle({ branches: [], error: "clone unreadable" }), "clone unreadable");
  // A chip that only has uncommitted files still gets a title.
  assert.strictEqual(notHomeTitle({ branches: [], uncommitted: 3 }), "3 files not committed");
  assert.strictEqual(notHomeTitle({ uncommitted: 4, uncommitted_cut: true }), "4+ files not committed");
});

const EXIT = (id, agent, at, home) => ({ id, agent, clone_of: "/r", return: { trigger: "exit", at, home: home || ["feat"] } });

test("returnNews: the first poll seeds silently and asks for nothing", () => {
  const n = returnNews(null, [], [EXIT("s1", "p", "t1")]);
  assert.deepStrictEqual(n.toasts, []);
  assert.deepStrictEqual(n.sigs, []);
  assert.strictEqual(n.refetch, false);
  assert.deepStrictEqual(n.seen, [returnSig("s1", "t1")]);
  assert.deepStrictEqual(n.cloneIds, ["s1"]);
});

test("returnNews: a new sig toasts once, marks the profile sig seen, and asks for a refetch", () => {
  const first = returnNews(null, [], [EXIT("s1", "p", "t1")]);
  const list = [EXIT("s1", "p", "t1"), EXIT("s2", "p", "t2")];
  const n = returnNews(first.seen, first.cloneIds, list);
  assert.deepStrictEqual(n.toasts, ["p: feat came home"]);
  assert.deepStrictEqual(n.sigs, [notHomeSig("p", { branches: [] })]);
  assert.strictEqual(n.refetch, true);
  const again = returnNews(n.seen, n.cloneIds, list);
  assert.deepStrictEqual(again.toasts, []);
  assert.deepStrictEqual(again.sigs, []);
  assert.strictEqual(again.refetch, false);
});

test("returnNews: a skipped return is news for the profile list but says nothing", () => {
  const first = returnNews(null, [], [{ id: "s1", agent: "p", clone_of: "/r" }]);
  const sk = { id: "s1", agent: "p", clone_of: "/r", return: { trigger: "exit", at: "t9", skipped: "off" } };
  const n = returnNews(first.seen, first.cloneIds, [sk]);
  assert.deepStrictEqual(n.toasts, []);
  assert.strictEqual(n.refetch, true);
});

test("returnNews: a clone session leaving the list asks for a refetch; a plain one does not", () => {
  const first = returnNews(null, [], [EXIT("s1", "p", "t1"), { id: "sh", agent: "x" }]);
  const gone = returnNews(first.seen, first.cloneIds, [{ id: "sh", agent: "x" }]);
  assert.strictEqual(gone.refetch, true);
  assert.deepStrictEqual(gone.toasts, []);
  assert.deepStrictEqual(gone.seen, [], "seen is pruned to the sessions still listed");
  const plainGone = returnNews(gone.seen, gone.cloneIds, []);
  assert.strictEqual(plainGone.refetch, false);
});

test("returnNews: tolerates a missing list", () => {
  assert.deepStrictEqual(returnNews(["x"], ["s1"], null).toasts, []);
});

// --- flagged files handed back (#346) ----------------------------------------
test("returnToastText: flagged files end the line with their count", () => {
  const sum = { trigger: "exit", home: ["box/feat"], not_home: [], flagged: [{ id: "h1", count: 2, branch: "feat" }] };
  assert.strictEqual(returnToastText("p", sum), "p: box/feat came home · 2 files flagged for your review");
  assert.ok(returnToastText("p", sum).endsWith("2 files flagged for your review"));
  assert.strictEqual(returnToastText("p", { trigger: "exit", flagged: [{ id: "h1", count: 1 }] }), "p: 1 file flagged for your review");
});

test("returnToastText: a cut-short scan with nothing flagged does not read as nothing flagged", () => {
  const t = returnToastText("p", { trigger: "exit", home: [], not_home: [], flagged: [{ id: "h1", count: 0, truncated: true }] });
  assert.strictEqual(t, "p: Not everything was checked — open the review");
  assert.doesNotMatch(t, /\b(clean|safe|no threats)\b/i);
});

test("returnToastText: a skipped return says nothing even with flagged notes", () => {
  assert.strictEqual(returnToastText("p", { trigger: "exit", skipped: "in-use", flagged: [{ id: "h1", count: 2 }] }), "");
});

test("returnNews: a flagged return toasts once and carries the record ids for the link", () => {
  const flagged = { id: "s1", agent: "p", clone_of: "/r", return: { trigger: "exit", at: "t1", home: [], flagged: [{ id: "h1", count: 2 }] } };
  const first = returnNews(null, [], [{ id: "s1", agent: "p", clone_of: "/r" }]);
  const n = returnNews(first.seen, first.cloneIds, [flagged]);
  assert.deepStrictEqual(n.toasts, ["p: 2 files flagged for your review"]);
  assert.deepStrictEqual(n.links, [["h1"]]);
  const plain = returnNews(first.seen, first.cloneIds, [EXIT("s9", "p", "t9")]);
  assert.deepStrictEqual(plain.links, [[]], "links runs in step with toasts");
});

// --- uncommitted files and the idle/host triggers (#369) ----------------------
test("uncommittedLabel: empty for unknown or none, singular, plural, floor when cut", () => {
  assert.strictEqual(uncommittedLabel(null, false), "");
  assert.strictEqual(uncommittedLabel(undefined, false), "");
  assert.strictEqual(uncommittedLabel(0, false), "");
  assert.strictEqual(uncommittedLabel(0, true), "");
  assert.strictEqual(uncommittedLabel(1, false), "1 file not committed");
  assert.strictEqual(uncommittedLabel(3, false), "3 files not committed");
  assert.strictEqual(uncommittedLabel(3, true), "3+ files not committed");
  assert.strictEqual(uncommittedLabel(1, true), "1+ files not committed");
});

test("notHomeLine: branches and uncommitted joined, each alone, or empty", () => {
  const b = [{ branch: "a", reason: "off" }];
  assert.strictEqual(notHomeLine({ branches: b, uncommitted: 3 }), "1 branch not home · 3 files not committed");
  assert.strictEqual(notHomeLine({ branches: b }), "1 branch not home");
  assert.strictEqual(notHomeLine({ branches: [], uncommitted: 2, uncommitted_cut: true }), "2+ files not committed");
  assert.strictEqual(notHomeLine({ branches: [], error: "x", uncommitted: 1 }), "work not checked · 1 file not committed");
  assert.strictEqual(notHomeLine({ branches: [], uncommitted: 0 }), "");
  assert.strictEqual(notHomeLine(null), "");
  assert.strictEqual(notHomeLabel({ branches: b, uncommitted: 3 }), "1 branch not home", "notHomeLabel is branches only");
});

test("toast: an idle return says only what came home and what is flagged", () => {
  const nh = [{ branch: "a", reason: "off" }];
  assert.strictEqual(returnToastText("p", { trigger: "idle", home: [], not_home: nh, uncommitted: 3 }), "");
  assert.strictEqual(returnToastText("p", { trigger: "idle", home: [], error: "boom" }), "");
  assert.strictEqual(returnToastText("p", { trigger: "idle", home: ["box/feat"], not_home: nh, error: "boom", uncommitted: 2 }), "p: box/feat came home");
  const f = returnToastText("p", { trigger: "idle", home: [], flagged: [{ id: "h1", count: 2, branch: "feat" }] });
  assert.match(f, /^p: /);
});

test("toast: a host return adds the uncommitted files", () => {
  const nh = [{ branch: "a", reason: "off" }, { branch: "b", reason: "not-ff" }];
  const t = returnToastText("p", { trigger: "host", home: [], not_home: nh, uncommitted: 3 });
  assert.strictEqual(t, "p: 2 branches not home · 3 files not committed");
  assert.strictEqual(returnToastText("p", { trigger: "host", home: ["box/x"], uncommitted: 1 }), "p: box/x came home · 1 file not committed");
  assert.strictEqual(returnToastText("p", { trigger: "host", home: [], uncommitted: 4, uncommitted_cut: true }), "p: 4+ files not committed");
  assert.strictEqual(returnToastText("p", { trigger: "host", home: [] }), "");
});

test("toast: a skipped host return says whether the work is still coming or was not checked", () => {
  assert.strictEqual(returnToastText("p", { trigger: "host", skipped: "deferred" }), "p: still coming home");
  assert.strictEqual(returnToastText("p", { trigger: "host", skipped: "other-instance", error: "docker down", uncommitted: 3 }), "p: work not checked");
  assert.strictEqual(returnToastText("p", { trigger: "host", skipped: "in-use" }), "p: work not checked");
  assert.strictEqual(returnToastText("p", { trigger: "host", skipped: "unavailable" }), "p: work not checked");
  // Other triggers stay silent when skipped.
  assert.strictEqual(returnToastText("p", { trigger: "idle", skipped: "unchanged" }), "");
  assert.strictEqual(returnToastText("p", { trigger: "exit", skipped: "other-instance" }), "");
  assert.strictEqual(returnToastText("p", { trigger: "now", skipped: "deferred" }), "");
});

test("toast: an exit return is unchanged by uncommitted", () => {
  assert.strictEqual(returnToastText("p", { trigger: "exit", home: [], not_home: [{ branch: "a", reason: "off" }], uncommitted: 3 }), "p: 1 branch not home");
});

test("hostReturnToast: one part per clone that has something to say, joined", () => {
  assert.strictEqual(hostReturnToast(null), "");
  assert.strictEqual(hostReturnToast([]), "");
  assert.strictEqual(hostReturnToast([{ trigger: "host", profile: "p", home: [] }]), "");
  const one = { trigger: "host", profile: "p", home: ["box/x"] };
  const two = { trigger: "host", profile: "q", home: [], uncommitted: 2 };
  const skip = { trigger: "host", profile: "r", skipped: "other-instance", uncommitted: 9 };
  assert.strictEqual(hostReturnToast([one]), "p: box/x came home");
  assert.strictEqual(hostReturnToast([one, skip, two]), "p: box/x came home · r: work not checked · q: 2 files not committed");
});

test("hostReturnToast: a profile name is passed through as text", () => {
  assert.strictEqual(hostReturnToast([{ trigger: "host", profile: "<b>", home: ["box/x"] }]), "<b>: box/x came home");
});

test("notHomeSig: name and the sorted branch:reason list; uncommitted is not part of it", () => {
  const a = { branches: [{ branch: "b", reason: "off" }, { branch: "a", reason: "not-ff" }], uncommitted: 3 };
  assert.strictEqual(notHomeSig("p", a), "p@a:not-ff,b:off");
  assert.strictEqual(notHomeSig("p", { branches: [{ branch: "a", reason: "not-ff" }, { branch: "b", reason: "off" }], uncommitted: 9 }), "p@a:not-ff,b:off");
  assert.strictEqual(notHomeSig("p", null), "p@");
});

test("news: same not-home set with a different at is one toast; a changed reason is a second; uncommitted alone is none", () => {
  const prof = (at, reason, uncommitted) => [{ name: "p", not_home: { at, uncommitted, branches: [{ branch: "feat", reason }] } }];
  const first = notHomeNews([], prof("A", "off"));
  assert.strictEqual(first.toasts.length, 1);
  const again = notHomeNews(first.seen, prof("B", "off"));
  assert.deepStrictEqual(again.toasts, []);
  const unc = notHomeNews(again.seen, prof("C", "off", 7));
  assert.deepStrictEqual(unc.toasts, []);
  const changed = notHomeNews(unc.seen, prof("D", "not-ff", 7));
  assert.strictEqual(changed.toasts.length, 1);
  assert.deepStrictEqual(changed.seen, [notHomeSig("p", { branches: [{ branch: "feat", reason: "not-ff" }] })]);
});

test("returnNews: an exit return marks the profile's notHomeSig, not a per-run sig", () => {
  const nh = [{ branch: "feat", reason: "off" }];
  const exit = (id, at) => ({ id, agent: "p", clone_of: "/r", return: { trigger: "exit", at, home: [], not_home: nh } });
  const first = returnNews(null, [], [EXIT("s0", "p", "t0")]);
  const n = returnNews(first.seen, first.cloneIds, [EXIT("s0", "p", "t0"), exit("s1", "t1")]);
  assert.deepStrictEqual(n.toasts, ["p: 1 branch not home"]);
  assert.deepStrictEqual(n.sigs, [notHomeSig("p", { branches: nh })]);
});

test("returnNews: an idle return announces nothing and marks nothing, so the profile poll announces a new not-home set once", () => {
  const nh = [{ branch: "feat", reason: "off" }];
  const idle = (id, at) => ({ id, agent: "p", clone_of: "/r", return: { trigger: "idle", at, home: [], not_home: nh, uncommitted: 3 } });
  const first = returnNews(null, [], [idle("s1", "t0")]);
  const n = returnNews(first.seen, first.cloneIds, [idle("s1", "t0"), idle("s2", "t2")]);
  assert.deepStrictEqual(n.toasts, [], "an idle return says nothing about not-home");
  assert.deepStrictEqual(n.sigs, [], "an idle return does not mark the profile sig seen");
  assert.strictEqual(n.refetch, true, "a new return still refreshes the profile list");
  // The next profile poll sees the set for the first time: one toast, then none.
  const prof = [{ name: "p", not_home: { at: "A", branches: nh } }];
  const poll1 = notHomeNews([], prof);
  assert.deepStrictEqual(poll1.toasts, ["p: 1 branch not home"]);
  assert.deepStrictEqual(notHomeNews(poll1.seen, prof).toasts, []);
});

test("sessionNotHome: the session's own latest return wins, else the profile; nothing for a non-clone", () => {
  const prof = { name: "p", not_home: { at: "A", branches: [{ branch: "x", reason: "off" }, { branch: "y", reason: "off" }], uncommitted: 5 } };
  const s = { id: "s1", agent: "p", clone_of: "/r", return: { trigger: "idle", at: "t", home: [], not_home: [{ branch: "a", reason: "off" }], uncommitted: 3 } };
  assert.strictEqual(sessionNotHome(s, prof), "1 branch not home · 3 files not committed");
  const cut = { ...s, return: { ...s.return, not_home: [], uncommitted: 3, uncommitted_cut: true } };
  assert.strictEqual(sessionNotHome(cut, prof), "3+ files not committed");
  const skipped = { ...s, return: { trigger: "idle", at: "t", skipped: "unchanged" } };
  assert.strictEqual(sessionNotHome(skipped, prof), "2 branches not home · 5 files not committed");
  assert.strictEqual(sessionNotHome({ id: "s1", agent: "p", clone_of: "/r" }, prof), "2 branches not home · 5 files not committed");
  assert.strictEqual(sessionNotHome({ id: "s1", agent: "p", clone_of: "/r" }, undefined), "");
  assert.strictEqual(sessionNotHome({ id: "s2", agent: "p", return: s.return }, prof), "");
  assert.strictEqual(sessionNotHome(null, prof), "");
});

test("notHomeHostSigs: one sig per announced not-home set, so the profile load does not announce it again", () => {
  const nh = [{ branch: "feat", reason: "off" }];
  const list = [
    { trigger: "host", profile: "p", home: [], not_home: nh },
    { trigger: "host", profile: "p", home: [], not_home: nh },
    { trigger: "host", profile: "q", home: ["box/x"], not_home: [] },
    { trigger: "host", profile: "r", skipped: "other-instance", not_home: nh },
    { trigger: "host", not_home: nh },
    null,
  ];
  assert.deepStrictEqual(notHomeHostSigs(list), [notHomeSig("p", { branches: nh })]);
  assert.deepStrictEqual(notHomeHostSigs(null), []);
  // What the toast announced, the profile poll then finds already seen.
  const prof = [{ name: "p", not_home: { at: "A", branches: nh } }];
  assert.deepStrictEqual(notHomeNews(notHomeHostSigs(list), prof).toasts, []);
});

// --- opt-in merge into the checked-out branch (#370) --------------------------
const MG = (over) => Object.assign({ at: "t1", branch: "main", from: "aaa1111", to: "bbb2222", merged: false }, over);

test("merge toast parts: the merged line, singular and plural", () => {
  assert.strictEqual(mergeToastPart(MG({ merged: true, commits: 3, files: 5 })), "merged box/main into main (3 commits, 5 files)");
  assert.strictEqual(mergeToastPart(MG({ merged: true, commits: 1, files: 1 })), "merged box/main into main (1 commit, 1 file)");
  assert.strictEqual(mergeToastPart(null), "");
  assert.strictEqual(mergeToastPart(MG({})), "", "neither merged nor refused: nothing to say");
});

test("merge toast parts: each refusal reason has its exact words", () => {
  const part = (reason, extra) => mergeToastPart(MG(Object.assign({ reason }, extra)));
  assert.strictEqual(part("detached"), "box/main not merged into main: the repo has no branch checked out");
  assert.strictEqual(part("diverged"), "box/main not merged into main: main has commits the box does not have");
  assert.strictEqual(part("dirty"), "box/main not merged into main: main has uncommitted changes");
  assert.strictEqual(part("guarded", { paths: [".claude/x", "CLAUDE.md"] }), "box/main not merged into main: it changes files host tools load by themselves: .claude/x, CLAUDE.md");
  assert.strictEqual(part("flagged", { paths: ["run.sh"] }), "box/main not merged into main: it has files flagged for review: run.sh");
  assert.strictEqual(part("filter", { paths: ["big.bin"] }), "box/main not merged into main: it changes files that use a git filter (such as Git LFS): big.bin");
  assert.strictEqual(part("moved"), "box/main not merged into main: main moved while it was checked; it is tried again on the next return");
  assert.strictEqual(part("override", { detail: "it carries commit 0123456789ab that came home over a refusal on box/main" }),
    "box/main not merged into main: you brought it home with a button that skips a check or undoes a delete; review box/main and merge it by hand");
  assert.strictEqual(part("failed", { attempted: true, detail: "untracked file in the way" }), "box/main not merged into main: git refused: untracked file in the way");
  assert.strictEqual(part("failed", { detail: "cannot check git attributes: x" }), "box/main not merged into main: could not merge: cannot check git attributes: x");
  assert.strictEqual(mergeReasonText(MG({ reason: "dirty" })), "main has uncommitted changes");
  assert.strictEqual(mergeReasonText(MG({ reason: "from-a-newer-server" })), "it was not merged");
});

test("a merge refused for a program folder says the server's sentence; every other guarded one reads as before", () => {
  const { LIBF_KIND_ONE } = require("../static/libraryfolders.js");
  const why = "the commits touch a " + LIBF_KIND_ONE + " of your Library, or a file a link there leads to; merge by hand";
  const guarded = (over) => mergeToastPart(MG({ reason: "guarded", paths: ["tools/deploy", "tools/lib/a"], ...over }));
  const older = "box/main not merged into main: it changes files host tools load by themselves: tools/deploy, tools/lib/a";
  assert.strictEqual(guarded({ rule: "tools", detail: why }), "box/main not merged into main: " + why + ": tools/deploy, tools/lib/a");
  assert.strictEqual(guarded({ detail: "the commits touch files host tools load or run by themselves (hooks) or a submodule" }), older, "stored without a rule");
  assert.strictEqual(guarded({ rule: "from-a-newer-server", detail: why }), older);
  assert.strictEqual(guarded({ rule: "tools" }), older, "no sentence to show");
  assert.strictEqual(mergeLastLine(MG({ reason: "guarded", rule: "tools", detail: why, paths: ["tools/deploy"] })).endsWith(why + ": tools/deploy"), true);
});

test("merge toast parts: a refusal with no branch does not name empty branches", () => {
  const part = (m) => mergeToastPart({ at: "t1", branch: "", merged: false, ...m });
  assert.strictEqual(part({ reason: "detached" }), "box work not merged: the repo has no branch checked out");
  assert.strictEqual(part({ reason: "failed", detail: "cannot read HEAD: x" }), "box work not merged: could not merge: cannot read HEAD: x");
  assert.strictEqual(mergeLastLine({ at: "t1", branch: "", reason: "detached" }), "box work not merged: the repo has no branch checked out");
});

test("mergeSig: profile, to and reason", () => {
  assert.strictEqual(mergeSig("p", MG({ reason: "dirty" })), "p|bbb2222|dirty");
});

test("a returned summary's merge rides the toast: merged shows on an idle return too", () => {
  const merged = MG({ merged: true, commits: 2, files: 4 });
  assert.strictEqual(returnToastText("p", { trigger: "idle", home: [], merge: merged }), "p: merged box/main into main (2 commits, 4 files)");
  assert.strictEqual(returnToastText("p", { trigger: "exit", home: ["main"], merge: merged }), "p: main came home · merged box/main into main (2 commits, 4 files)");
  assert.strictEqual(returnToastText("p", { trigger: "idle", home: [], merge: MG({ reason: "dirty" }) }), "p: box/main not merged into main: main has uncommitted changes");
});

test("merge refusal is announced once: a new at with the same (to, reason) is silent; a new to is a second toast", () => {
  const poll = (at, to, reason) => [{ id: "s1", agent: "p", clone_of: "/r", return: { trigger: "idle", at, home: [], merge: MG({ at, to, reason }) } }];
  const first = returnNews(null, [], [{ id: "s1", agent: "p", clone_of: "/r" }]);
  const a = returnNews(first.seen, first.cloneIds, poll("t1", "c1", "dirty"));
  assert.deepStrictEqual(a.toasts, ["p: box/main not merged into main: main has uncommitted changes"]);
  assert.ok(a.sigs.includes(mergeSig("p", MG({ to: "c1", reason: "dirty" }))), "the profile load must find it seen");
  const b = returnNews(a.seen, a.cloneIds, poll("t2", "c1", "dirty"));
  assert.deepStrictEqual(b.toasts, [], "same (to, reason), new at");
  const c = returnNews(b.seen, b.cloneIds, poll("t3", "c2", "dirty"));
  assert.strictEqual(c.toasts.length, 1, "a new to is news");
  const d = returnNews(c.seen, c.cloneIds, poll("t4", "c2", "diverged"));
  assert.strictEqual(d.toasts.length, 1, "a new reason is news");
});

test("a merged line is announced on every merge, however alike", () => {
  const poll = (at) => [{ id: "s1", agent: "p", clone_of: "/r", return: { trigger: "idle", at, home: [], merge: MG({ at, merged: true, commits: 1, files: 1 }) } }];
  const first = returnNews(null, [], [{ id: "s1", agent: "p", clone_of: "/r" }]);
  const a = returnNews(first.seen, first.cloneIds, poll("t1"));
  const b = returnNews(a.seen, a.cloneIds, poll("t2"));
  assert.strictEqual(a.toasts.length, 1);
  assert.strictEqual(b.toasts.length, 1);
  assert.deepStrictEqual(a.sigs, [], "a merged line is not a refusal: nothing for the profile load to dedupe");
});

test("merge refusal from the profile load: once per (to, reason), also with nothing else not home", () => {
  const prof = (at, to, reason) => [{ name: "p", not_home: { at, merge: MG({ at, to, reason }) } }];
  const first = notHomeNews([], prof("A", "c1", "dirty"));
  assert.deepStrictEqual(first.toasts, ["p: box/main not merged into main: main has uncommitted changes"]);
  assert.deepStrictEqual(first.seen, ["p|c1|dirty"]);
  const again = notHomeNews(first.seen, prof("B", "c1", "dirty"));
  assert.deepStrictEqual(again.toasts, []);
  const moved = notHomeNews(again.seen, prof("C", "c2", "dirty"));
  assert.strictEqual(moved.toasts.length, 1);
  assert.deepStrictEqual(moved.seen, ["p|c2|dirty"], "pruned to the current one");
  // A merged state, or none, announces nothing and prunes.
  const ok = notHomeNews(moved.seen, [{ name: "p", not_home: { at: "D", merge: MG({ merged: true, commits: 1, files: 1 }) } }]);
  assert.deepStrictEqual(ok, { toasts: [], profiles: [], merges: [], seen: [] });
});

test("the session toast and the profile load do not both announce one refusal", () => {
  const list = [{ id: "s1", agent: "p", clone_of: "/r", return: { trigger: "exit", at: "t1", home: [], merge: MG({ to: "c1", reason: "dirty" }) } }];
  const first = returnNews(null, [], [{ id: "s1", agent: "p", clone_of: "/r" }]);
  const n = returnNews(first.seen, first.cloneIds, list);
  assert.strictEqual(n.toasts.length, 1);
  const prof = [{ name: "p", not_home: { at: "t1", merge: MG({ to: "c1", reason: "dirty" }) } }];
  assert.deepStrictEqual(notHomeNews(n.sigs, prof).toasts, []);
});

test("a host return's merge refusal is marked seen like its not-home set", () => {
  const sum = { trigger: "host", profile: "p", home: [], not_home: [], merge: MG({ to: "c1", reason: "dirty" }) };
  assert.deepStrictEqual(notHomeHostSigs([sum]), ["p|c1|dirty"]);
  assert.strictEqual(hostReturnToast([sum]), "p: box/main not merged into main: main has uncommitted changes");
});

test("profile line: the switch's words when on, then the last merge or the refusal", () => {
  assert.strictEqual(mergeHomeLine(true), "Merges into the checked-out branch");
  assert.strictEqual(mergeHomeLine(false), "");
  assert.strictEqual(mergeHomeLine(undefined), "");
  const fmt = (at) => "<" + at + ">";
  assert.strictEqual(mergeLastLine(MG({ merged: true, commits: 2, files: 1, at: "T" }), fmt), "merged box/main into main (aaa1111..bbb2222) at <T>");
  const full = MG({ merged: true, at: "T", from: "0123456789abcdef0123456789abcdef01234567", to: "fedcba9876543210fedcba9876543210fedcba98" });
  assert.strictEqual(mergeLastLine(full, fmt), "merged box/main into main (0123456..fedcba9) at <T>");
  assert.strictEqual(mergeLastLine(MG({ merged: true, at: "T", from: "", to: "" }), fmt), "merged box/main into main at <T>");
  assert.strictEqual(mergeLastLine(MG({ reason: "dirty" }), fmt), "box/main not merged into main: main has uncommitted changes");
  assert.strictEqual(mergeLastLine(null, fmt), "");
  assert.strictEqual(mergeLastLine(MG({}), fmt), "");
});

test("pathBreakParts: split after each slash so a long path can wrap between names (#370)", () => {
  const { pathBreakParts } = require("../static/workhome.js");
  assert.deepStrictEqual(pathBreakParts("docs/handover/CLAUDE.md"), ["docs/", "handover/", "CLAUDE.md"]);
  assert.deepStrictEqual(pathBreakParts("a b/c"), ["a b/", "c"]);
  assert.deepStrictEqual(pathBreakParts("/a//b/"), ["/", "a/", "/", "b/"]);
  assert.deepStrictEqual(pathBreakParts("none"), ["none"]);
  assert.deepStrictEqual(pathBreakParts(""), []);
  assert.strictEqual(pathBreakParts("x/y/z").join(""), "x/y/z", "the words are unchanged");
});

test("pathBreakNodes: text nodes with a wbr after each slash, the text itself unchanged (#370)", () => {
  const { pathBreakNodes } = require("../static/workhome.js");
  const { Node, Text } = require("./fakedom.js");
  const doc = { createElement: (t) => new Node(t, doc), createTextNode: (t) => new Text(t) };
  const nodes = pathBreakNodes("a/b/c.md", doc);
  assert.deepStrictEqual(nodes.map((n) => (n instanceof Text ? "t:" + n.textContent : n.tag)), ["t:a/", "wbr", "t:b/", "wbr", "t:c.md"]);
  assert.strictEqual(nodes.map((n) => n.textContent).join(""), "a/b/c.md");
  assert.deepStrictEqual(pathBreakNodes("", doc), []);
});

// U5: the profile page's not-home hints become actions.
const w = require("../static/workhome.js");

test("notHomeAction: a plain return is a button, not-ff and an overridable refusal have their own, the rest has none (#426)", () => {
  for (const r of ["off", "deferred", "failed", "new-reason"]) assert.strictEqual(w.notHomeAction({ reason: r }), "bringhome", r);
  assert.strictEqual(w.notHomeAction({ reason: "not-ff" }), "overwrite");
  assert.strictEqual(w.notHomeAction({ reason: "not-ff", overridable: true }), "overwrite");
  assert.strictEqual(w.notHomeAction({ reason: "refused", overridable: true }), "oldhistory");
  assert.strictEqual(w.notHomeAction({ reason: "refused" }), "", "a refusal the flag cannot override has no button");
  assert.strictEqual(w.notHomeAction({ reason: "refused", overridable: "yes" }), "", "only the boolean true counts");
  // too-large is the 512 MiB cap: a button can only fail again, so it keeps its fix text.
  for (const r of ["too-large", "checked-out", "name"]) assert.strictEqual(w.notHomeAction({ reason: r }), "", r);
  assert.strictEqual(w.notHomeAction(null), "bringhome", "no row: the unknown case");
});

test("the row button's word, label and confirm come from one place (#426)", () => {
  const nf = { branch: "feat", reason: "not-ff" }, rf = { branch: "<i>x", reason: "refused", overridable: true, detail: "clone fetch: refusing <i>x: it carries commit abc that /r had." };
  assert.deepStrictEqual([w.notHomeOverride(nf), w.notHomeOverride(rf), w.notHomeOverride({ reason: "refused" }), w.notHomeOverride({ reason: "off" })], ["overwrite", "old-history", "", ""]);
  assert.deepStrictEqual([w.notHomeOverrideLabel(nf), w.notHomeOverrideLabel(rf), w.notHomeOverrideLabel({ reason: "refused" })], ["Overwrite box/feat\u2026", "Bring home anyway\u2026", ""]);
  assert.strictEqual(w.notHomeOverrideAsk({ reason: "off", branch: "a" }), null);
  assert.strictEqual(w.notHomeOverrideAsk({ reason: "refused", branch: "a" }), null);
  // Overwrite: the session menu's words (one source), with no "Keep it": the row has nothing to keep.
  const ow = w.notHomeOverrideAsk(nf);
  const menu = w.notHomeOverwriteAsk(["feat"]);
  assert.deepStrictEqual([ow.title, ow.body, ow.confirmLabel, ow.danger, ow.focusCancel], [menu.title, menu.body, menu.confirmLabel, true, true]);
  assert.strictEqual(ow.title, "Overwrite box/feat?");
  assert.strictEqual(ow.body, "box/feat on the host has commits the box's feat lacks.");
  assert.ok(!("altLabel" in ow), "no Keep it");
  assert.ok(menu.altLabel === "Keep it" && /Keep it leaves/.test(menu.notes[0][0]), "the session menu keeps its Keep it");
  assert.strictEqual(ow.notes[0][0], "Overwrite replaces box/feat on the host with the box's feat; the host's commits are then only in git's reflog.");
  // Bring home anyway: the host's reason as text, Cancel focused.
  const old = w.notHomeOverrideAsk(rf);
  assert.strictEqual(old.title, "Bring box/<i>x home anyway?");
  assert.strictEqual(old.body, "The host refused its history: refusing <i>x: it carries commit abc that /r had.");
  assert.strictEqual(old.notes[0][0], "Bringing it home imports history the host has not seen, for example commits a host rewrite removed. Review box/<i>x before any merge or push.");
  assert.deepStrictEqual([old.confirmLabel, old.danger, old.focusCancel, "altLabel" in old], ["Bring it home", true, true, false]);
  assert.strictEqual(w.notHomeOldHistoryAsk({ branch: "b" }).body, "The host refused its history.", "no detail: no colon");
  assert.ok(!/allow-old-history|clone fetch/.test(JSON.stringify([ow, old])), "no typed command in either confirm");
});

test("notHomeBring: one button whenever a plain return can bring any branch, a not-ff beside it included", () => {
  const nh = (...rs) => rs.map((reason, i) => ({ branch: "b" + i, reason }));
  assert.strictEqual(w.notHomeBring(nh("off", "deferred")), true);
  assert.strictEqual(w.notHomeBring(nh("off", "deferred", "not-ff")), true, "the return only fast-forwards: it cannot overwrite the not-ff branch");
  assert.strictEqual(w.notHomeBring(nh("failed", "refused")), true);
  assert.strictEqual(w.notHomeBring(nh("not-ff")), false, "nothing a button could bring");
  assert.strictEqual(w.notHomeBring(nh("refused")), false);
  for (const r of ["too-large", "checked-out", "name"]) {
    assert.strictEqual(w.notHomeBring(nh(r)), true, r + ": its fix text ends with Bring work home now, so the button is there");
    assert.strictEqual(w.notHomeAction({ branch: "b", reason: r }), "", r + ": no button on its own row");
  }
  assert.strictEqual(w.notHomeBring(nh("not-ff", "refused", "checked-out")), true);
  assert.strictEqual(w.notHomeBring([]), false);
  assert.strictEqual(w.notHomeBring(null), false);
});

test("notHomeNotFF: the not-ff branches the session's last return or the profile's state found, each once, sorted", () => {
  const ret = (...nh) => ({ clone_of: "/r", return: { trigger: "idle", at: "t", not_home: nh } });
  const prof = (...nh) => ({ name: "p", not_home: { at: "t", branches: nh } });
  // R2 (UXB3): the box committed again after the host moved box/feat-x; the idle return said not-ff.
  assert.deepStrictEqual(w.notHomeNotFF(ret({ branch: "feat-x", reason: "not-ff" }), null), ["feat-x"]);
  // Only not-ff: an overwrite is what the other reasons are not about.
  assert.deepStrictEqual(w.notHomeNotFF(ret({ branch: "a", reason: "checked-out" }, { branch: "b", reason: "refused" }, { branch: "c", reason: "off" }), null), []);
  // Either source can know it (the profile page's press writes only the profile's state); both: once.
  assert.deepStrictEqual(w.notHomeNotFF(ret(), prof({ branch: "fix-y", reason: "not-ff" })), ["fix-y"]);
  assert.deepStrictEqual(w.notHomeNotFF(ret({ branch: "z", reason: "not-ff" }, { branch: "feat-x", reason: "not-ff" }), prof({ branch: "feat-x", reason: "not-ff" })), ["feat-x", "z"]);
  // Both dated: only the newer source counts. A newer return without the branch means it came home since.
  const sess = (t, ...nh) => ({ clone_of: "/r", return: { trigger: "idle", at: t, not_home: nh } });
  const pst = (t, ...nh) => ({ name: "p", not_home: { at: t, branches: nh } });
  const nf = { branch: "feat-x", reason: "not-ff" };
  assert.deepStrictEqual(w.notHomeNotFF(sess("2026-11-30T10:05:00Z"), pst("2026-11-30T10:00:00Z", nf)), [], "newer return, older profile state: no ask");
  assert.deepStrictEqual(w.notHomeNotFF(sess("2026-11-30T10:00:00Z"), pst("2026-11-30T10:05:00Z", nf)), ["feat-x"], "newer profile state asks");
  assert.deepStrictEqual(w.notHomeNotFF(sess("2026-11-30T10:00:00Z", nf), pst("2026-11-30T10:05:00Z")), [], "newer profile state without it: no ask");
  assert.deepStrictEqual(w.notHomeNotFF(sess("2026-11-30T10:05:00Z", nf), pst("2026-11-30T10:00:00Z")), ["feat-x"], "newer return asks");
  // Equal times are the usual case (one return writes both records with one time): both count, so neither side's
  // branch is lost. The Go side writes RFC 3339 with nanoseconds and its own zone; the other side is the same instant in Z.
  const goTime = "2026-11-30T17:05:00.123456789+07:00", zTime = "2026-11-30T10:05:00.123456789Z";
  assert.deepStrictEqual(w.notHomeNotFF(sess(goTime, nf), pst(zTime)), ["feat-x"], "equal times: the return's branch counts");
  assert.deepStrictEqual(w.notHomeNotFF(sess(zTime), pst(goTime, nf)), ["feat-x"], "equal times: the state's branch counts");
  // The server's state with nothing to show carries its time and no list (cloneHooks.NotHome): when newer, it
  // drops an older return's list (the branch came home through the profile page or `culibox clone fetch`).
  const bare = (t) => ({ name: "p", not_home: { at: t } });
  assert.deepStrictEqual(w.notHomeNotFF(sess("2026-11-30T10:00:00Z", nf), bare("2026-11-30T10:05:00Z")), [], "newer state with nothing left: no ask");
  assert.deepStrictEqual(w.notHomeNotFF(sess("2026-11-30T10:05:00Z", nf), bare("2026-11-30T10:00:00Z")), ["feat-x"], "older state with nothing left: the return asks");
  // No readable time on one side: both count, as before.
  assert.deepStrictEqual(w.notHomeNotFF(sess("2026-11-30T10:05:00Z"), { name: "p", not_home: { branches: [nf] } }), ["feat-x"]);
  assert.deepStrictEqual(w.notHomeNotFF(sess("t"), pst("2026-11-30T10:05:00Z", nf)), ["feat-x"]);
  // A skipped return knows nothing; the profile's state still speaks.
  const skipped = { clone_of: "/r", return: { trigger: "now", skipped: "unavailable", not_home: [{ branch: "q", reason: "not-ff" }] } };
  assert.deepStrictEqual(w.notHomeNotFF(skipped, prof({ branch: "feat-x", reason: "not-ff" })), ["feat-x"]);
  // A return the host refused to run (a clone_of that became box-owned) has an error and no list: it knows nothing,
  // so it must not outrank the state that does, however fresh its time.
  const refused = { clone_of: "/r", return: { trigger: "now", at: "2026-11-30T10:10:00Z", error: "refused" } };
  assert.deepStrictEqual(w.notHomeNotFF(refused, pst("2026-11-30T10:00:00Z", nf)), ["feat-x"], "a refused return does not hide the state's branch");
  // One that could not check the clone but kept the earlier list still speaks.
  const kept = { clone_of: "/r", return: { trigger: "idle", at: "2026-11-30T10:10:00Z", error: "x", not_home: [nf] } };
  assert.deepStrictEqual(w.notHomeNotFF(kept, null), ["feat-x"]);
  // Nothing known, malformed, or not a private copy: nothing to ask about.
  assert.deepStrictEqual(w.notHomeNotFF({ clone_of: "/r" }, null), []);
  assert.deepStrictEqual(w.notHomeNotFF({ clone_of: "/r", return: { not_home: "x" } }, { not_home: { branches: [null, { reason: "not-ff" }, { branch: "", reason: "not-ff" }] } }), []);
  assert.deepStrictEqual(w.notHomeNotFF({ return: { not_home: [{ branch: "a", reason: "not-ff" }] } }, null), []);
  assert.deepStrictEqual(w.notHomeNotFF(null, null), []);
});

test("notHomeOverwriteAsk: names every branch it would overwrite, says where the host's commits go, Cancel first", () => {
  const one = w.notHomeOverwriteAsk(["feat-x"]);
  assert.strictEqual(one.title, "Overwrite box/feat-x?");
  assert.strictEqual(one.body, "box/feat-x on the host has commits the box's feat-x lacks.");
  assert.deepStrictEqual(one.notes, [["Overwrite replaces box/feat-x on the host with the box's feat-x; the host's commits are then only in git's reflog. " +
    "Keep it leaves box/feat-x as it is and brings the other branches home."]]);
  assert.strictEqual(one.confirmLabel, "Overwrite");
  assert.strictEqual(one.altLabel, "Keep it");
  // Destructive: Cancel has the focus on the desktop and on the phone.
  assert.strictEqual(one.danger, true);
  assert.strictEqual(one.focusCancel, true);

  const two = w.notHomeOverwriteAsk(["feat-x", "fix-y"]);
  assert.strictEqual(two.title, "Overwrite 2 branches?");
  assert.strictEqual(two.body, "box/feat-x and box/fix-y on the host have commits the box's branches lack.");
  assert.deepStrictEqual(two.notes, [["Overwrite replaces those branches on the host with the box's branches; the host's commits are then only in git's reflog. " +
    "Keep them leaves them as they are and brings the other branches home."]]);
  assert.strictEqual(two.altLabel, "Keep them");
  assert.strictEqual(w.notHomeOverwriteAsk(["a", "b", "c"]).body, "box/a, box/b and box/c on the host have commits the box's branches lack.");
  // Branch names are box-written text: the opts carry them as plain strings (askDialog sets textContent).
  assert.ok(w.notHomeOverwriteAsk(["<img src=x>"]).body.startsWith("box/<img src=x> on the host"));
});

// --- A not-home set is announced once (#424) ---------------------------------------------------------

test("returnToastText leaves out a not-home set already announced", () => {
  const nhKnown = new Set([notHomeSig("p", { branches: [{ branch: "a", reason: "not-ff" }] })]);
  const sum = { trigger: "exit", home: ["b"], not_home: [{ branch: "a", reason: "not-ff" }] };
  assert.strictEqual(returnToastText("p", sum, false, nhKnown), "p: b came home");
  assert.strictEqual(returnToastText("p", { trigger: "exit", home: [], not_home: sum.not_home }, false, nhKnown), "");
});

test("returnToastText announces a changed set", () => {
  const nhKnown = new Set([notHomeSig("p", { branches: [{ branch: "a", reason: "not-ff" }] })]);
  const t = returnToastText("p", { trigger: "exit", home: ["b"], not_home: [{ branch: "a", reason: "refused" }] }, false, nhKnown);
  assert.ok(t.includes("1 branch not home"), t);
  const two = returnToastText("p", { trigger: "exit", home: [], not_home: [{ branch: "a", reason: "not-ff" }, { branch: "c", reason: "off" }] }, false, nhKnown);
  assert.strictEqual(two, "p: 2 branches not home");
});

test("returnNews marks and links", () => {
  const nh = [{ branch: "a", reason: "not-ff" }];
  const first = returnNews(null, [], [{ id: "s1", agent: "p", clone_of: "/r" }, { id: "s2", agent: "q", clone_of: "/r" }]);
  const list = [
    { id: "s1", agent: "p", clone_of: "/r", return: { trigger: "exit", at: "t1", home: [], not_home: nh } },
    { id: "s2", agent: "q", clone_of: "/r", return: { trigger: "idle", at: "t2", home: ["x"], not_home: nh } },
  ];
  const n = returnNews(first.seen, first.cloneIds, list);
  assert.deepStrictEqual(n.toasts, ["p: 1 branch not home", "q: x came home"]);
  assert.deepStrictEqual(n.sigs, [notHomeSig("p", { branches: nh })], "an idle return marks nothing");
  assert.deepStrictEqual(n.nhLinks, ["p", ""]);
});

test("returnNews: a set already known is silent, links nothing; a flagged-only toast has no not-home link", () => {
  const nh = [{ branch: "a", reason: "not-ff" }];
  const first = returnNews(null, [], [{ id: "s1", agent: "p", clone_of: "/r" }]);
  const list = [{ id: "s1", agent: "p", clone_of: "/r", return: { trigger: "exit", at: "t1", home: ["b"], not_home: nh } }];
  const known = new Set([notHomeSig("p", { branches: nh })]);
  const n = returnNews(first.seen, first.cloneIds, list, known);
  assert.deepStrictEqual(n.toasts, ["p: b came home"]);
  assert.deepStrictEqual(n.nhLinks, [""]);
  assert.strictEqual(known.size, 1, "the caller's set is not changed");
});

test("returnNews: two sessions of one profile with the same set announce it once", () => {
  const nh = [{ branch: "a", reason: "not-ff" }];
  const first = returnNews(null, [], []);
  const list = [
    { id: "s1", agent: "p", clone_of: "/r", return: { trigger: "exit", at: "t1", home: [], not_home: nh } },
    { id: "s2", agent: "p", clone_of: "/r", return: { trigger: "exit", at: "t2", home: ["z"], not_home: nh } },
  ];
  const n = returnNews(first.seen, first.cloneIds, list);
  assert.deepStrictEqual(n.toasts, ["p: 1 branch not home", "p: z came home"]);
  assert.deepStrictEqual(n.nhLinks, ["p", ""]);
});

test("hostReturnToast passes the known set", () => {
  const nh = [{ branch: "a", reason: "not-ff" }];
  const sum = { trigger: "host", profile: "p", home: ["box/x"], not_home: nh };
  assert.strictEqual(hostReturnToast([sum]), "p: box/x came home · 1 branch not home");
  const known = new Set([notHomeSig("p", { branches: nh })]);
  assert.strictEqual(hostReturnToast([sum], known), "p: box/x came home");
});

test("notHomeNews: profiles runs in step with toasts, naming the profile whose toast carries a not-home count", () => {
  const nh = { branches: [{ branch: "a", reason: "not-ff" }] };
  const n = notHomeNews([], [{ name: "p", not_home: nh }, { name: "q", not_home: { branches: [], merge: { merged: false, reason: "dirty", branch: "main", tip: "t" } } }]);
  assert.strictEqual(n.profiles.length, n.toasts.length);
  assert.deepStrictEqual(n.profiles, ["p", ""], "a refusal-only toast has no not-home count to open");
  const seenAll = notHomeNews([notHomeSig("p", nh)], [{ name: "p", not_home: nh }]);
  assert.deepStrictEqual(seenAll.toasts, []);
  assert.deepStrictEqual(seenAll.profiles, []);
});

test("notHomeAnnounceSig: the sig of the set a return announces, empty when it announces none", () => {
  const nh = [{ branch: "a", reason: "not-ff" }];
  assert.strictEqual(notHomeAnnounceSig("p", { trigger: "exit", not_home: nh }), notHomeSig("p", { branches: nh }));
  assert.strictEqual(notHomeAnnounceSig("p", { trigger: "host", not_home: nh }), notHomeSig("p", { branches: nh }));
  assert.strictEqual(notHomeAnnounceSig("p", { trigger: "idle", not_home: nh }), "", "an idle return omits not-home");
  assert.strictEqual(notHomeAnnounceSig("p", { trigger: "exit", skipped: "off", not_home: nh }), "", "a skipped return says nothing");
  assert.strictEqual(notHomeAnnounceSig("p", { trigger: "exit", not_home: [] }), "");
  assert.strictEqual(notHomeAnnounceSig("p", { trigger: "exit" }), "");
  assert.strictEqual(notHomeAnnounceSig("p", null), "");
});

test("sessionNotHomeState: the session's own return when it ran, else the profile's state; null for a non-clone (#424)", () => {
  const prof = { not_home: { branches: [{ branch: "p" }] } };
  assert.strictEqual(sessionNotHomeState({}, prof), null);
  assert.strictEqual(sessionNotHomeState({ clone_of: "/r" }, prof), prof.not_home);
  assert.strictEqual(sessionNotHomeState({ clone_of: "/r", return: { skipped: true } }, undefined), null);
  const st = sessionNotHomeState({ clone_of: "/r", return: { not_home: [{ branch: "r" }], uncommitted: 2 } }, prof);
  assert.deepStrictEqual(st.branches, [{ branch: "r" }]);
  assert.strictEqual(st.uncommitted, 2);
  assert.strictEqual(sessionNotHome({ clone_of: "/r", return: { not_home: [{ branch: "r" }], uncommitted: 2 } }, prof), "1 branch not home \u00b7 2 files not committed");
});

// --- a refused merge opens the review panel that holds the reason (#424) ------------------------------------------

test("mergeHomeTarget: flagged opens the flagged files of the project, guarded, filter and override the review of that branch, the rest nothing", () => {
  const view = { name: "p", clone_of: "/r", default_cwd: "/c" };
  assert.deepStrictEqual(mergeHomeTarget(MG({ reason: "flagged", paths: ["x"] }), "p", view), { state: "flagged", ctx: { sel: { cloneOf: "/r" } } });
  for (const reason of ["guarded", "filter", "override"]) {
    assert.deepStrictEqual(mergeHomeTarget(MG({ reason, paths: ["x"] }), "p", view), { state: "hostrun", ctx: { profile: "p", branch: "main", of: "/r" } }, reason);
  }
  for (const reason of ["detached", "diverged", "dirty", "moved", "failed", "from-a-newer-server"]) assert.strictEqual(mergeHomeTarget(MG({ reason }), "p", view), null, reason);
  assert.strictEqual(mergeHomeTarget(MG({ merged: true, commits: 1 }), "p", view), null, "a merge that happened has nothing to review");
  assert.strictEqual(mergeHomeTarget(null, "p", view), null);
  assert.strictEqual(mergeHomeTarget(MG({ reason: "guarded" }), "p", { name: "p" }).ctx.of, "", "a profile without a repo says so");
  assert.strictEqual(mergeHomeTarget(MG({ reason: "guarded", branch: "" }), "p", view), null, "no branch to open");
  const evil = '<img src=x onerror=1>"';
  assert.strictEqual(mergeHomeTarget(MG({ reason: "guarded", branch: evil }), "p", view).ctx.branch, evil, "data, not markup");
});

test("notHomeNews: a refusal toast that can open its panel carries the target; a set already seen, or another reason, does not", () => {
  const prof = (reason, extra) => [{ name: "p", clone_of: "/r", not_home: { at: "A", merge: MG(Object.assign({ reason, paths: ["a"] }, extra)) } }];
  const n = notHomeNews([], prof("flagged"));
  assert.strictEqual(n.toasts.length, 1);
  assert.deepStrictEqual(n.merges, [{ state: "flagged", ctx: { sel: { cloneOf: "/r" } } }]);
  assert.deepStrictEqual(notHomeNews([], prof("guarded")).merges, [{ state: "hostrun", ctx: { profile: "p", branch: "main", of: "/r" } }]);
  assert.deepStrictEqual(notHomeNews([], prof("dirty")).merges, [null], "a reason with no panel has no link");
  assert.deepStrictEqual(notHomeNews([mergeSig("p", MG({ reason: "flagged" }))], prof("flagged")).toasts, [], "seen: no toast");
  // not-home count beside the refusal: both parts stay, the profile for the Open link is still reported
  const both = notHomeNews([], [{ name: "p", clone_of: "/r", not_home: { at: "A", branches: [{ branch: "a", reason: "off" }], merge: MG({ reason: "flagged", paths: ["a"] }) } }]);
  assert.deepStrictEqual(both.profiles, ["p"]);
  assert.strictEqual(both.merges[0].state, "flagged");
  // a count-only toast: no merge target
  assert.deepStrictEqual(notHomeNews([], [{ name: "p", not_home: { at: "A", branches: [{ branch: "a", reason: "off" }] } }]).merges, [null]);
});

test("returnNews: a return whose toast says the merge refusal carries the target, for the session's project and copy", () => {
  const ses = (merge, more) => [{ id: "s1", agent: "p", clone_of: "/r", return: Object.assign({ trigger: "exit", at: "t1", home: ["x"], merge }, more) }];
  const first = returnNews(null, [], [{ id: "s1", agent: "p", clone_of: "/r" }]);
  const a = returnNews(first.seen, first.cloneIds, ses(MG({ reason: "flagged", paths: ["a"] })));
  assert.deepStrictEqual(a.mergeLinks, [{ state: "flagged", ctx: { sel: { cloneOf: "/r" } } }]);
  const g = returnNews(first.seen, first.cloneIds, ses(MG({ reason: "filter", paths: ["a"] })));
  assert.deepStrictEqual(g.mergeLinks, [{ state: "hostrun", ctx: { profile: "p", branch: "main", of: "/r" } }]);
  // the same refusal on the next return is left out of the toast, so it has no link either
  const b = returnNews(a.seen, a.cloneIds, ses(MG({ at: "t2", reason: "flagged", paths: ["a"] }), { at: "t2" }));
  assert.deepStrictEqual(b.toasts, ["p: x came home"]);
  assert.deepStrictEqual(b.mergeLinks, [null]);
  // a merge that happened, or one with another reason, has none
  assert.deepStrictEqual(returnNews(first.seen, first.cloneIds, ses(MG({ merged: true, commits: 1, files: 1 }))).mergeLinks, [null]);
  assert.deepStrictEqual(returnNews(first.seen, first.cloneIds, ses(MG({ reason: "dirty" }))).mergeLinks, [null]);
  assert.deepStrictEqual(returnNews(null, [], ses(MG({ reason: "flagged" }))).mergeLinks, [], "the seeding poll has no toasts");
});

test("notHomeDetail: the host's reason as the row shows it, without the CLI's \"clone fetch: \" lead; text and shape otherwise untouched (#426)", () => {
  const w = require("../static/workhome.js");
  assert.strictEqual(w.notHomeDetail({ detail: "clone fetch: refusing r: no shared history." }), "refusing r: no shared history.");
  assert.strictEqual(w.notHomeDetail({ detail: "checked out at /w" }), "checked out at /w");
  assert.strictEqual(w.notHomeDetail({ detail: "has clone fetch: inside" }), "has clone fetch: inside", "only the lead");
  assert.strictEqual(w.notHomeDetail({}), "");
  assert.strictEqual(w.notHomeDetail(null), "");
  assert.strictEqual(w.notHomeDetail({ detail: 7 }), "");
  // The confirm builds on it: lead and closing full stop gone.
  assert.strictEqual(w.notHomeOldHistoryAsk({ branch: "b", detail: "clone fetch: refusing b: x." }).body, "The host refused its history: refusing b: x.");
});

test("home copy: one line for docs and notes, paths in the title", () => {
  assert.deepStrictEqual(homeCopyLines({ docs: 3, notes: 2, paths: ["a.md", "b.md"] }),
    [{ text: "Brought home: 3 docs, 2 memory notes", title: "a.md\nb.md" }]);
  assert.strictEqual(homeCopyLines({ docs: 1 })[0].text, "Brought home: 1 doc");
  assert.strictEqual(homeCopyLines({ notes: 1 })[0].text, "Brought home: 1 memory note");
});
test("home copy: not ignored, kept and host-loaded lines", () => {
  const l = homeCopyLines({ not_ignored: 2, kept: 1, kept_paths: ["docs/x.md"], host_loaded: 1, host_loaded_where: ".claude/" });
  assert.deepStrictEqual(l.map((x) => x.text), [
    "2 box docs are not gitignored at home: commit them in the box",
    "1 doc kept the host's version (edited on both sides)",
    "1 box file not copied: host tools load .claude/ by themselves"]);
  assert.strictEqual(l[1].title, "docs/x.md");
  assert.strictEqual(homeCopyLines({ not_ignored: 1 })[0].text, "1 box doc is not gitignored at home: commit it in the box");
});
test("home copy: plural kept and host-loaded, file name as where", () => {
  const l = homeCopyLines({ kept: 2, host_loaded: 2, host_loaded_where: "CLAUDE.md" });
  assert.deepStrictEqual(l.map((x) => x.text), [
    "2 docs kept the host's version (edited on both sides)",
    "2 box files not copied: host tools load CLAUDE.md by themselves"]);
});
test("home copy: an error is its own line, alone when nothing else", () => {
  assert.deepStrictEqual(homeCopyLines({ error: "disk full" }),
    [{ text: "Bringing box work home failed: disk full", title: "Bringing box work home failed: disk full" }]);
  const l = homeCopyLines({ docs: 1, error: "x" });
  assert.strictEqual(l.length, 2);
  assert.strictEqual(l[1].text, "Bringing box work home failed: x");
});
test("home copy: nothing to report is no line", () => {
  assert.deepStrictEqual(homeCopyLines(null), []);
  assert.deepStrictEqual(homeCopyLines({}), []);
  assert.deepStrictEqual(homeCopyLines({ docs: 0, notes: 0 }), []);
});
