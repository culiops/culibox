"use strict";

// Where a private copy's work goes, and what is not home (spec: work comes
// home). Pure: no DOM, no globals read, so the profile row, the spawn panel and
// the toasts all say the same thing from one place. Box-derived strings (branch
// names, errors) come back as plain text: callers set textContent, never
// innerHTML. Every top-level name is a function with a wh/workHome/notHome/
// returnToast/returnSig prefix, because the page scripts share one scope.

// workHomeSuffix: the line after a private copy's folder. The server omits
// auto_return when it is false (omitempty), so only a true value means on.
// pr: the copy's GitHub binding can push, so work leaves as a pull request;
// auto_return decides whether the box/* branches also come home.
function workHomeSuffix(p, pr) {
  if (!p || typeof p.clone_of !== "string" || p.clone_of === "") return "";
  if (pr) {
    return p.auto_return
      ? " · work comes home as a PR and as box/* branches"
      : " · work goes out as a PR; box/* return is off";
  }
  return p.auto_return
    ? " · work comes home as box/* branches"
    : " · work stays in the copy (auto-return off)";
}

// notHomeCount: how many branches a profile's last return left behind.
function notHomeCount(st) {
  return st && Array.isArray(st.branches) ? st.branches.length : 0;
}

// notHomeLabel: the short count shown on the profile row. An error with no
// branches means the clone could not be checked at all.
function notHomeLabel(st) {
  const n = notHomeCount(st);
  if (n === 0) return st && st.error ? "work not checked" : "";
  return n === 1 ? "1 branch not home" : n + " branches not home";
}

// uncommittedLabel: how many files the copy's work tree holds that no commit
// has. n is null/undefined when the server could not count (never shown as
// zero); cut means n is a floor.
function uncommittedLabel(n, cut) {
  if (typeof n !== "number" || !(n > 0)) return "";
  if (cut) return n + "+ files not committed";
  return n === 1 ? "1 file not committed" : n + " files not committed";
}

// notHomeLine: the profile row's / sidebar's whole line: the branch label and
// the uncommitted files, joined with a middle dot, each only when it has
// something to say. st is a profile's not_home view, or the same fields built
// from a session's return.
function notHomeLine(st) {
  if (!st) return "";
  return [notHomeLabel(st), uncommittedLabel(st.uncommitted, st.uncommitted_cut)].filter(Boolean).join(" \u00b7 ");
}

// notHomeReasonText: one line saying why nh did not come home. An unknown
// reason (a newer server) gets the generic line rather than nothing.
function notHomeReasonText(nh) {
  const b = "box/" + ((nh && nh.branch) || "");
  switch (nh && nh.reason) {
    case "off": return b + " was not brought home: auto-return is off for this project";
    case "not-ff": return b + " on the host has commits this branch lacks";
    case "checked-out": return b + " is checked out in your repo, so it did not move";
    case "refused": return "the host refused the history of " + b;
    case "too-large": return b + " is too large to bring home automatically";
    case "name": return b + " is not a valid branch name for the host";
    case "deferred": return b + " was not tried in this run";
    case "failed": return b + " could not be brought home";
    default: return b + " was not brought home";
  }
}

// notHomeTitle: the reason lines behind the short count, one per branch, for a
// hover title. An error with no branches gets the error itself, and with
// neither, the uncommitted files label.
function notHomeTitle(st) {
  if (!st) return "";
  const lines = Array.isArray(st.branches) ? st.branches.map(notHomeReasonText) : [];
  if (!lines.length && st.error) lines.push(st.error);
  // A chip with only uncommitted files still says what it counts.
  if (!lines.length) {
    const unc = uncommittedLabel(st.uncommitted, st.uncommitted_cut);
    if (unc) lines.push(unc);
  }
  return lines.join("\n");
}

// notHomeAction: what the profile page offers for nh. "bringhome": the Bring work home now button
// (off, deferred, failed and a reason a newer server added). "overwrite": the row's own Overwrite box/<b>…
// button (not-ff). "oldhistory": the row's own Bring home anyway… button, only for a refusal the server says an
// override can let through (`overridable`). Both ask first and name no typed command (#426). "": nothing a click
// can do (the 512 MiB cap, a branch checked out in the repo, a bad name, a refusal no flag overrides): the fix
// text says what to do.
function notHomeAction(nh) {
  switch (nh && nh.reason) {
    case "not-ff": return "overwrite";
    case "refused": return nh.overridable === true ? "oldhistory" : "";
    case "too-large":
    case "checked-out":
    case "name": return "";
    default: return "bringhome";
  }
}

// notHomeOverride: the override word the server takes for nh's row button ("overwrite", "old-history"), "" for a row
// with no such button.
function notHomeOverride(nh) {
  switch (notHomeAction(nh)) {
    case "overwrite": return "overwrite";
    case "oldhistory": return "old-history";
    default: return "";
  }
}

// notHomeOverrideLabel: the row button's words, "" for a row with none. The branch is box-written: text only.
function notHomeOverrideLabel(nh) {
  const b = (nh && nh.branch) || "";
  switch (notHomeAction(nh)) {
    case "overwrite": return "Overwrite box/" + b + "\u2026";
    case "oldhistory": return "Bring home anyway\u2026";
    default: return "";
  }
}

// notHomeOverrideAsk: the askChoice options for nh's row button, null for a row with none. One source for both pages.
function notHomeOverrideAsk(nh) {
  switch (notHomeAction(nh)) {
    case "overwrite": return notHomeOverwriteAsk([nh.branch], true);
    case "oldhistory": return notHomeOldHistoryAsk(nh);
    default: return null;
  }
}

// notHomeBring: whether the page draws one "Bring work home now" for these not-home branches: some branch is
// one a plain return can bring, or one whose fix text ends "then Bring work home now" (too-large, checked-out,
// name: after the person acts a plain fast-forward return is the next step, and the server decides again, so the
// same reason comes back if nothing changed). The button's return only fast-forwards (the server never overwrites
// a host box/<branch>), so a not-ff branch beside it stays not home and has its own Overwrite button. Those three have
// no button of their own row (notHomeAction ""): the one button is the page's.
function notHomeBring(branches) {
  return (Array.isArray(branches) ? branches : []).some((b) => {
    const r = b && b.reason;
    return notHomeAction(b) === "bringhome" || r === "too-large" || r === "checked-out" || r === "name";
  });
}

// notHomeNotFF: the branches of session s's private copy whose box/<branch> the host has moved on (reason not-ff),
// as the session's own latest return (when it ran) or the profile's last state found them: each once, sorted. The
// session menu's "Bring work home now" names them and asks before it overwrites them. Either source may be the
// newer one (the profile page's press writes only the profile's state), so when both speak only the newer one
// counts (their `at` times): an older state would ask about a branch a newer return already brought home. When
// either has no readable `at`, both count, as one that is stale only asks a question both of whose answers are
// safe. A state with nothing to show still has its `at` (and no list), so when it is the newer it drops an older
// return's list. A return with an error and no list (the host refused to run it) learned nothing, so it counts like a
// skipped one. The server overwrites only the names it is sent, so a branch the host moved after these were read
// stays not home and is asked about at the next press.
function notHomeNotFF(s, profile) {
  if (!s || !s.clone_of) return [];
  const r = s.return;
  const learned = r && !r.skipped && !(r.error && !(Array.isArray(r.not_home) && r.not_home.length));
  const ret = learned ? r : null;
  const state = profile && profile.not_home ? profile.not_home : null;
  const lists = [];
  const tr = ret ? Date.parse(ret.at) : NaN;
  const ts = state ? Date.parse(state.at) : NaN;
  const bothDated = ret && state && !Number.isNaN(tr) && !Number.isNaN(ts);
  if (ret && !(bothDated && ts > tr)) lists.push(ret.not_home);
  if (state && !(bothDated && tr > ts)) lists.push(state.branches);
  const out = new Set();
  for (const list of lists) {
    for (const b of Array.isArray(list) ? list : []) {
      if (b && b.reason === "not-ff" && typeof b.branch === "string" && b.branch !== "") out.add(b.branch);
    }
  }
  return Array.from(out).sort();
}

// notHomeOverwriteAsk: the askChoice options for overwriting the not-ff branches (notHomeNotFF, never empty).
// "confirm" overwrites them, "alt" keeps them and brings the rest home, "cancel" does nothing. Branch names are
// box-written: plain text here, which askDialog sets as text. Cancel has the focus everywhere: the host's
// commits on an overwritten branch are then reachable only from git's reflog. rowOnly (a row's own Overwrite
// button, one branch): no "Keep it", the row has nothing to keep and the rest of the list is not in this click.
function notHomeOverwriteAsk(branches, rowOnly) {
  const names = (Array.isArray(branches) ? branches : []).map((b) => "box/" + b);
  const list = names.length < 2 ? names.join("") : names.slice(0, -1).join(", ") + " and " + names[names.length - 1];
  const one = names.length === 1;
  const keep = one
    ? " Keep it leaves " + names[0] + " as it is and brings the other branches home."
    : " Keep them leaves them as they are and brings the other branches home.";
  const opts = {
    title: one ? "Overwrite " + names[0] + "?" : "Overwrite " + names.length + " branches?",
    body: one
      ? list + " on the host has commits the box's " + branches[0] + " lacks."
      : list + " on the host have commits the box's branches lack.",
    notes: [[(one
      ? "Overwrite replaces " + names[0] + " on the host with the box's " + branches[0] + "; the host's commits are then only in git's reflog."
      : "Overwrite replaces those branches on the host with the box's branches; the host's commits are then only in git's reflog.") + (rowOnly ? "" : keep)]],
    confirmLabel: "Overwrite",
    danger: true,
    focusCancel: true,
  };
  if (!rowOnly) opts.altLabel = one ? "Keep it" : "Keep them";
  return opts;
}

// notHomeDetail: the host's reason for one not-home entry as a row shows it: the entry's detail without the "clone fetch: " lead
// the CLI's sentence starts with (the page names no command, #426). Text only; "" when there is none. One helper for the desktop and
// the phone rows and for the Bring home anyway confirm.
function notHomeDetail(nh) {
  return typeof (nh && nh.detail) === "string" ? nh.detail.replace(/^clone fetch: /, "") : "";
}

// notHomeOldHistoryAsk: the askChoice options for bringing one refused branch home anyway (nh, a refused entry the server
// marked overridable). The host's reason is the entry's detail, text only, without the "clone fetch:" lead the CLI's
// sentence starts with and its closing full stop (the body adds its own). Cancel has the focus.
function notHomeOldHistoryAsk(nh) {
  const b = (nh && nh.branch) || "";
  const why = notHomeDetail(nh).replace(/\.$/, "");
  return {
    title: "Bring box/" + b + " home anyway?",
    body: "The host refused its history" + (why ? ": " + why : "") + ".",
    notes: [["Bringing it home imports history the host has not seen, for example commits a host rewrite removed. Review box/" + b + " before any merge or push."]],
    confirmLabel: "Bring it home",
    danger: true,
    focusCancel: true,
  };
}

// checkedOutPath: the worktree path in a checked-out entry's detail, "box/<b> is checked out in <path>; not
// moved" (internal/clone refuseCheckedOut); "" when the detail is not that shape.
function checkedOutPath(detail) {
  const m = typeof detail === "string" ? /^box\/\S* is checked out in (.+); not moved$/.exec(detail) : null;
  return m ? m[1] : "";
}

// notHomeFix: the action for nh's reason, the same at every width. No reason names a typed command: a not-ff or
// refused branch has its own button (notHomeAction), every other one that a return can retry has Bring work home now
// (#426). The too-large, checked-out and name texts are what the person does: neither Bring work home now nor a fetch can move such a branch, and CuliBox does
// not switch a branch in your repo (that is your work tree). The detail's path is plain text for the caller.
function notHomeFix(profile, base, nh) {
  switch (nh && nh.reason) {
    case "off": return "Use Bring work home now.";
    case "not-ff": return ""; // the row's reason line says it and its Overwrite button is the action
    case "too-large": return "Over 512 MiB. Make the branch smaller in the box (drop large files from its commits), then Bring work home now.";
    case "checked-out": {
      const path = checkedOutPath(nh.detail);
      return (path ? "Switch the worktree at " + path : "Switch your repo") + " to another branch, then Bring work home now.";
    }
    case "refused":
      return "Rebase it in the box onto origin/" + (base || "main") + (nh.overridable === true ? ", or bring it home anyway after checking it." : ".");
    case "name": return "Rename the branch in the box: letters, digits and . _ / -, starting with a letter or digit.";
    default: return "Use Bring work home now."; // deferred, failed, a reason a newer server added: the button is there at both widths
  }
}

// workHomeHb: a function of handbackmodel.js (the page loads it first; a node test
// of this file alone requires it).
function workHomeHb(name) {
  return typeof globalThis[name] === "function" ? globalThis[name] : require("./handbackmodel.js")[name];
}

// --- opt-in merge into the checked-out branch (#370) -------------------------------------------------------------
// A return's merge result m: {at, branch, from, to, merged, commits, files, reason, rule, detail, paths, attempted}. X is m.branch: the
// host branch has the box branch's name. Every string in m came from the box or the host repo: plain text only.

// mergePlural: "1 commit", "3 commits".
function mergePlural(n, one) {
  return n + " " + one + (n === 1 ? "" : "s");
}

// mergePathsText: the example paths a refusal names, joined for a sentence.
function mergePathsText(m) {
  return Array.isArray(m && m.paths) ? m.paths.join(", ") : "";
}

// mergeReasonText: why box/X was not merged into X. An unknown reason (a newer server) gets the generic line.
function mergeReasonText(m) {
  const x = (m && m.branch) || "";
  switch (m && m.reason) {
    case "detached": return "the repo has no branch checked out";
    case "diverged": return x + " has commits the box does not have";
    case "dirty": return x + " has uncommitted changes";
    // rule "tools" (a program folder of the Library): the server's own sentence says which.
    case "guarded": return (m.rule === "tools" && m.detail ? m.detail : "it changes files host tools load by themselves") + ": " + mergePathsText(m);
    case "flagged": return "it has files flagged for review: " + mergePathsText(m);
    case "filter": return "it changes files that use a git filter (such as Git LFS): " + mergePathsText(m);
    case "moved": return x + " moved while it was checked; it is tried again on the next return";
    case "override": return "you brought it home with a button that skips a check or undoes a delete; review box/" + x + " and merge it by hand";
    case "failed": return (m.attempted ? "git refused: " : "could not merge: ") + (m.detail || "");
    default: return "it was not merged";
  }
}

// mergeToastPart: what a merge result says in a toast, "" when it says nothing (no result, or one that neither merged nor
// was refused).
function mergeToastPart(m) {
  if (!m) return "";
  const x = m.branch || "";
  if (m.merged) return "merged box/" + x + " into " + x + " (" + mergePlural(m.commits || 0, "commit") + ", " + mergePlural(m.files || 0, "file") + ")";
  if (!m.reason) return "";
  // No branch (a detached HEAD): "box/ not merged into :" would name nothing.
  if (!x) return "box work not merged: " + mergeReasonText(m);
  return "box/" + x + " not merged into " + x + ": " + mergeReasonText(m);
}

// pathBreakParts: `text` cut after each "/", so a long path can wrap between names: a browser offers no break after a slash by
// itself, and overflow-wrap alone breaks inside a name ("CLAUDE.md" as "C" / "LAUDE.md"). The parts join back to `text`.
function pathBreakParts(text) {
  return String(text == null ? "" : text).match(/[^/]*\/|[^/]+/g) || [];
}

// pathBreakNodes: `text` as DOM nodes with a <wbr> after each slash: text nodes only, never innerHTML, and the text (what is
// copied, what a test reads) is unchanged. doc is the page's document.
function pathBreakNodes(text, doc) {
  const out = [];
  for (const part of pathBreakParts(text)) {
    if (out.length) out.push(doc.createElement("wbr"));
    out.push(doc.createTextNode(part));
  }
  return out;
}

// mergeRefused: a result that was refused (it carries a reason and did not merge).
function mergeRefused(m) {
  return !!m && !m.merged && typeof m.reason === "string" && m.reason !== "";
}

// mergeHomeTarget: where a refused merge's reason has its home (#424): {state, ctx} for openSafetyHome, or null when the reason
// has no panel of its own. "flagged" opens the flagged files of the project's copy; "guarded", "filter" and "override" (it
// came home over a refusal, #426) open the review of the refused branch. view is the project (its repo), name the project's name. The branch is the
// merge result's (a host branch name, so also the box/ branch's): text from a box, data in ctx.
function mergeHomeTarget(m, name, view) {
  if (!mergeRefused(m)) return null;
  const v = view || {};
  if (m.reason === "flagged") return { state: "flagged", ctx: { sel: workHomeHb("handbackProfileSel")(v) } };
  if ((m.reason === "guarded" || m.reason === "filter" || m.reason === "override") && typeof m.branch === "string" && m.branch !== "") {
    return { state: "hostrun", ctx: { profile: name, branch: m.branch, of: typeof v.clone_of === "string" ? v.clone_of : "" } };
  }
  return null;
}

// mergeSig: the announce-once key of a refusal: the profile, the commit it tried and why it was refused, so a repeated
// refusal of the same tip is news once, and a new tip or a new reason is news again.
function mergeSig(profile, m) {
  return profile + "|" + (m && m.to) + "|" + (m && m.reason);
}

// mergeHomeLine: the profile view's line for the switch, "" when it is off.
function mergeHomeLine(on) {
  return on === true ? "Merges into the checked-out branch" : "";
}

// mergeLastLine: the profile view's line for the last merge result: the merge, its range (short ids) and its time, or
// the refusal. fmt turns the result's time into text (the page's locale); "" when there is no result to show.
function mergeLastLine(m, fmt) {
  if (!m) return "";
  if (m.merged) {
    const at = typeof fmt === "function" ? fmt(m.at) : String(m.at || "");
    const range = m.from && m.to ? " (" + String(m.from).slice(0, 7) + ".." + String(m.to).slice(0, 7) + ")" : "";
    return "merged box/" + (m.branch || "") + " into " + (m.branch || "") + range + " at " + at;
  }
  return mergeToastPart(m);
}

// returnToastText: what one return says, or "" when there is nothing to say.
// A skipped run attempted nothing, so it says nothing, except before a Host
// session, where silence would read as "all home": "still coming home" when
// the time budget cut it, "work not checked" otherwise. Files flagged for review
// (#346) end the line, and a cut-short scan says so instead of saying nothing.
// An idle return (after each agent turn) only says what came home and what is
// flagged: not-home state lives on the profile and the sidebar, so a turn that
// changes nothing never repeats it. A host return (before a Host spawn) adds
// the files not committed. A merge result (#370) adds its part: the merge, or the refusal, which a caller that has
// announced it already leaves out (quietMerge). nhKnown (#424): a Set of the not-home sigs already announced; a set in it is
// left out of the line (the profile's Branches row is its home), so one set is announced once and a changed set again.
function returnToastText(profile, sum, quietMerge, nhKnown) {
  if (!sum) return "";
  if (sum.skipped) {
    if (sum.trigger !== "host") return "";
    return profile + ": " + (sum.skipped === "deferred" ? "still coming home" : "work not checked");
  }
  const home = Array.isArray(sum.home) ? sum.home : [];
  const notHome = Array.isArray(sum.not_home) ? sum.not_home : [];
  const parts = [];
  if (home.length) parts.push(home.join(", ") + " came home");
  const idle = sum.trigger === "idle";
  if (notHome.length && !idle && !(nhKnown && nhKnown.has(notHomeSig(profile, { branches: notHome })))) {
    parts.push(notHomeLabel({ branches: notHome }));
  }
  if (sum.trigger === "host") {
    const unc = uncommittedLabel(sum.uncommitted, sum.uncommitted_cut);
    if (unc) parts.push(unc);
  }
  if (sum.error && !idle) parts.push("work not checked");
  if (sum.merge && !(quietMerge && mergeRefused(sum.merge))) {
    const m = mergeToastPart(sum.merge);
    if (m) parts.push(m);
  }
  const flagged = workHomeHb("handbackNoteText")(sum.flagged);
  if (flagged) parts.push(flagged);
  if (!parts.length) {
    if (sum.trigger !== "now") return "";
    parts.push("all work is home");
  }
  return profile + ": " + parts.join(" · ");
}

// hostReturnToast: what bringing home the clones of a Host session's repo said,
// one part per clone that has something to say, "" when none does. Each summary
// carries its own profile name.
function hostReturnToast(list, nhKnown) {
  if (!Array.isArray(list)) return "";
  return list.map((sum) => returnToastText(sum && sum.profile, sum, false, nhKnown)).filter(Boolean).join(" \u00b7 ");
}

// returnSig: the dedupe key for one session's last return.
function returnSig(key, at) {
  return key + "@" + at;
}

// notHomeSig: the dedupe key for one profile's not-home state: its name and the
// sorted branch:reason pairs. Neither the run's time nor the uncommitted count
// is part of it, so a repeated return with the same state is not news.
function notHomeSig(name, st) {
  const list = st && Array.isArray(st.branches) ? st.branches : [];
  return name + "@" + list.map((b) => ((b && b.branch) || "") + ":" + ((b && b.reason) || "")).sort().join(",");
}

// notHomeAnnounceSig: the notHomeSig of the not-home set a return announces in its toast (#424), or "" when it announces none:
// a skipped return says nothing, an idle one omits not-home, and a return with no branches left behind has no set to name.
function notHomeAnnounceSig(profile, sum) {
  if (!sum || sum.skipped || sum.trigger === "idle" || notHomeCount({ branches: sum.not_home }) === 0) return "";
  return notHomeSig(profile, { branches: sum.not_home });
}

// notHomeHostSigs: the notHomeSig of every clone whose not-home set the Host spawn
// toast announced (hostReturnToast names it for a summary that was not skipped
// and has branches not home), so the next profile load does not announce the same
// set again. Each profile once.
function notHomeHostSigs(list) {
  const out = [];
  for (const sum of Array.isArray(list) ? list : []) {
    if (!sum || sum.skipped || !sum.profile) continue;
    const sigs = [];
    if (Array.isArray(sum.not_home) && sum.not_home.length) sigs.push(notHomeSig(sum.profile, { branches: sum.not_home }));
    if (mergeRefused(sum.merge)) sigs.push(mergeSig(sum.profile, sum.merge));
    for (const sig of sigs) if (!out.includes(sig)) out.push(sig);
  }
  return out;
}

// sessionNotHomeState: the not-home state behind a clone session's row (the shape notHomeLine and notHomeTitle read), or null
// for a session that is not a private copy. The session's own latest return speaks when it ran (not skipped); otherwise the
// profile's last state does.
function sessionNotHomeState(s, profile) {
  if (!s || !s.clone_of) return null;
  const r = s.return;
  if (r && !r.skipped) return { branches: r.not_home, error: r.error, uncommitted: r.uncommitted, uncommitted_cut: r.uncommitted_cut };
  return (profile && profile.not_home) || null;
}

// sessionNotHome: the not-home line for a clone session's sidebar row. "" for a session that is not a private copy.
function sessionNotHome(s, profile) {
  return notHomeLine(sessionNotHomeState(s, profile));
}

// notHomeNews: a toast for each profile whose last return left branches behind
// and whose sig is not in seen (profiles runs in step with toasts: the profile name when the toast carries the
// not-home count, else ""; merges too: the mergeHomeTarget of a refusal the toast names, else null). seen comes back pruned to the profiles that are
// still not home, so it cannot grow without bound; the input is not changed.
function notHomeNews(seen, profiles) {
  const known = new Set(Array.isArray(seen) ? seen : []);
  const toasts = [];
  const profs = [];
  const merges = [];
  const next = [];
  for (const p of Array.isArray(profiles) ? profiles : []) {
    if (!p) continue;
    const parts = [];
    let carries = false;
    let mergeLink = null;
    if (notHomeCount(p.not_home) > 0) {
      const sig = notHomeSig(p.name, p.not_home);
      next.push(sig);
      if (!known.has(sig)) { parts.push(notHomeLabel(p.not_home)); carries = true; }
    }
    // A refused merge (#370) is news once per (tip, reason), with or without branches left behind.
    const m = p.not_home && p.not_home.merge;
    if (mergeRefused(m)) {
      const sig = mergeSig(p.name, m);
      next.push(sig);
      if (!known.has(sig)) { parts.push(mergeToastPart(m)); mergeLink = mergeHomeTarget(m, p.name, p); }
    }
    if (parts.length) {
      toasts.push(p.name + ": " + parts.join(" \u00b7 "));
      profs.push(carries ? p.name : ""); // the profile whose Branches row the toast's link opens (#424)
      merges.push(mergeLink); // the review panel a refusal in the toast has its reason in, if it has one (#424)
    }
  }
  return { toasts, profiles: profs, merges, seen: next };
}

// returnNews: what one sessions poll means for returns. seen is the array of
// session return sigs already announced (null before the first poll, which only
// seeds); cloneIds the clone sessions the previous poll listed. Returns the
// toasts to show, the PROFILE sigs (notHomeSig of the return's not-home set; none
// for an idle return, whose toast omits not-home) to mark seen for
// notHomeNews so the same return is not announced twice, the next seen/cloneIds
// to keep (links runs in step with toasts: the hand-back record ids each one opens, often none; nhLinks too: the profile
// whose not-home count the toast carries, else ""; mergeLinks too: the mergeHomeTarget of a refusal the toast names, else null; nhKnown is the Set of not-home sigs already announced, #424),
// and whether the profile list needs a refresh: a new return landed or
// a clone session left the list (a kill). seen is pruned to the sessions still
// listed, so it cannot grow. Inputs are not changed.
function returnNews(seen, cloneIds, sessions, nhKnown) {
  const list = Array.isArray(sessions) ? sessions : [];
  const nextClones = list.filter((s) => s && s.clone_of).map((s) => s.id);
  const nextSeen = list.filter((s) => s && s.return).map((s) => returnSig(s.id, s.return.at));
  // A refused merge is announced once per (tip, reason), not once per return: its sig rides in seen with the
  // return sigs (and goes with the session), so the same refusal on the next return is silent.
  const refusals = list.filter((s) => s && s.return && mergeRefused(s.return.merge)).map((s) => mergeSig(s.agent, s.return.merge));
  for (const sig of refusals) if (!nextSeen.includes(sig)) nextSeen.push(sig);
  if (!Array.isArray(seen)) return { toasts: [], links: [], nhLinks: [], mergeLinks: [], sigs: [], seen: nextSeen, cloneIds: nextClones, refetch: false };
  const known = new Set(seen);
  const nhSeen = new Set(nhKnown || []);
  const toasts = [];
  const links = [];
  const nhLinks = [];
  const mergeLinks = [];
  const sigs = [];
  let fresh = false;
  for (const s of list) {
    if (!s || !s.return || known.has(returnSig(s.id, s.return.at))) continue;
    fresh = true;
    const refused = mergeRefused(s.return.merge);
    const msig = refused ? mergeSig(s.agent, s.return.merge) : "";
    const text = returnToastText(s.agent, s.return, refused && known.has(msig), nhSeen);
    const nhSig = notHomeSig(s.agent, { branches: s.return.not_home });
    const annSig = notHomeAnnounceSig(s.agent, s.return);
    const nhNew = annSig !== "" && !nhSeen.has(annSig);
    if (text) {
      toasts.push(text);
      links.push(workHomeHb("handbackNoteIds")(s.return.flagged)); // the records the toast opens, if any
      nhLinks.push(nhNew ? s.agent : ""); // the profile whose Branches row the toast opens, if it carries the count
      // the review panel for a refusal the toast names (a refusal already announced is left out of the text): the session's own
      // project and copy, since the profile list is not read here
      mergeLinks.push(refused && !known.has(msig) ? mergeHomeTarget(s.return.merge, s.agent, { clone_of: s.clone_of }) : null);
    }
    if (nhNew) nhSeen.add(annSig); // two sessions of one profile with one set in one poll: one toast
    // An idle toast omits not-home, so it must not mark the set seen: the next
    // profile poll announces a set first found by an idle return, once.
    if (s.return.trigger !== "idle") sigs.push(nhSig);
    // The merge refusal is in the toast on every trigger, so the profile load must find it seen.
    if (refused) {
      sigs.push(msig);
      known.add(msig); // two sessions of one profile refused alike in one poll: one toast
    }
  }
  const now = new Set(nextClones);
  const left = (Array.isArray(cloneIds) ? cloneIds : []).some((id) => !now.has(id));
  return { toasts, links, nhLinks, mergeLinks, sigs, seen: nextSeen, cloneIds: nextClones, refetch: fresh || left };
}

// homeCopyLines: what a clone return copied out of the box besides branches (s.clone.return.copied, #459, #316), as
// short plain lines: { text, title } each, [] for nothing. Counts and paths only; the strings are box-written, so the
// caller sets them as text.
function homeCopyLines(c) {
  if (!c || typeof c !== "object") return [];
  const out = [];
  const n = (v) => (Number.isInteger(v) && v > 0 ? v : 0);
  const list = (v) => (Array.isArray(v) ? v.filter((x) => typeof x === "string") : []);
  const docs = n(c.docs);
  const notes = n(c.notes);
  if (docs || notes) {
    const parts = [];
    if (docs) parts.push(docs + (docs === 1 ? " doc" : " docs"));
    if (notes) parts.push(notes + (notes === 1 ? " memory note" : " memory notes"));
    out.push({ text: "Brought home: " + parts.join(", "), title: list(c.paths).join("\n") });
  }
  const ni = n(c.not_ignored);
  if (ni) {
    out.push({
      text: ni === 1 ? "1 box doc is not gitignored at home: commit it in the box" : ni + " box docs are not gitignored at home: commit them in the box",
      title: "",
    });
  }
  const kept = n(c.kept);
  if (kept) out.push({ text: kept + (kept === 1 ? " doc" : " docs") + " kept the host's version (edited on both sides)", title: list(c.kept_paths).join("\n") });
  const hl = n(c.host_loaded);
  if (hl) {
    const where = typeof c.host_loaded_where === "string" && c.host_loaded_where ? c.host_loaded_where : ".claude/";
    out.push({ text: hl + (hl === 1 ? " box file" : " box files") + " not copied: host tools load " + where + " by themselves", title: "" });
  }
  if (typeof c.error === "string" && c.error) {
    const t = "Bringing box work home failed: " + c.error;
    out.push({ text: t, title: t });
  }
  return out;
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { workHomeSuffix, notHomeCount, notHomeLabel, notHomeReasonText, notHomeTitle, notHomeFix, notHomeDetail, notHomeAction, notHomeOverride, notHomeOverrideLabel, notHomeOverrideAsk, notHomeOldHistoryAsk, notHomeBring, notHomeNotFF, notHomeOverwriteAsk, returnToastText, returnSig, notHomeNews, returnNews, uncommittedLabel, notHomeLine, hostReturnToast, notHomeSig, notHomeAnnounceSig, sessionNotHome, sessionNotHomeState, notHomeHostSigs, mergeReasonText, mergeToastPart, mergeSig, mergeLastLine, mergeHomeLine, mergeRefused, mergeHomeTarget, pathBreakParts, pathBreakNodes, homeCopyLines };
}
