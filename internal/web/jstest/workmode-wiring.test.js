// Source checks for the work-mode cards in the profile editor: app.js and
// index.html are read as text (no DOM here), the way checkbox-theme.test.js
// reads the CSS. The pure rules are pinned in workmode.test.js; these pin that
// the editor actually goes through them.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

const STATIC = path.join(__dirname, "..", "static");
const app = fs.readFileSync(path.join(STATIC, "app.js"), "utf8");
const html = fs.readFileSync(path.join(STATIC, "index.html"), "utf8");
const profileform = fs.readFileSync(path.join(STATIC, "profileform.js"), "utf8");

// body: the braces-balanced body of `function name(...) {`.
function body(src, name) {
  const m = new RegExp("(?:async )?function " + name + "\\(").exec(src);
  assert.ok(m, "function " + name + " not found");
  const open = src.indexOf("{", src.indexOf(")", m.index));
  let depth = 0;
  for (let i = open; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}" && --depth === 0) return src.slice(open, i + 1);
  }
  assert.fail("unbalanced braces in " + name);
}

test("the old clone carry-over is gone", () => {
  assert.doesNotMatch(app, /cloneToSend/);
  assert.doesNotMatch(app, /pfLoadedClone/);
  assert.doesNotMatch(profileform, /cloneToSend/);
});

test("readForm sends the work-mode fields through wmFieldsToSend, and only there", () => {
  const b = body(app, "readForm");
  assert.match(b, /wmFieldsToSend\(/);
  assert.match(b, /pfMode\(\)/);
  assert.doesNotMatch(b, /\bp\.default_cwd\b/, "default_cwd comes from wmFieldsToSend");
});

test("saveProfile refuses an incomplete copy before the PUT starts", () => {
  const b = body(app, "saveProfile");
  const at = b.indexOf("wmFormError(");
  assert.ok(at > 0, "saveProfile must call wmFormError");
  assert.ok(at < b.indexOf("withPending("), "wmFormError must run before withPending");
  assert.match(b, /wmErrText\(/);
  assert.match(b, /wmShareWarningsText\(/);
  assert.ok(b.indexOf("wmShareWarningsText(") > b.lastIndexOf("fillForm("), "the share warning is shown after the refetch, which clears it");
  assert.match(b, /\$\("pf-copy-warn"\)\.hidden = !/, "un-hides pf-copy-warn");
});

test("saveProfile scrolls the share warning into view after un-hiding it", () => {
  const b = body(app, "saveProfile");
  const shown = b.indexOf('$("pf-copy-warn").hidden = !shareWarn');
  assert.ok(shown > 0, "un-hides pf-copy-warn");
  const m = /\$\("pf-copy-warn"\)\.scrollIntoView\(\{ block: "nearest" \}\)/.exec(b);
  assert.ok(m, "scrolls pf-copy-warn with block nearest");
  assert.ok(m.index > shown, "the scroll follows the un-hide");
});

test("duplicateProfile gives a copy profile a fresh copy directory", () => {
  const b = body(app, "duplicateProfile");
  assert.match(b, /wmCopyDirSuggestion\(/);
  assert.ok(b.indexOf("wmCopyDirSuggestion(") < b.indexOf("fillForm("), "before fillForm");
});

test("duplicateProfile decides on the form's mode, and drops the source's copy dir when no fresh one exists", () => {
  const b = body(app, "duplicateProfile");
  assert.match(b, /pfMode\(\)\s*===\s*"copy"/);
  assert.doesNotMatch(b, /if \(draft\.clone_of\)/, "clone_of is omitted when the folder field is cleared");
  assert.match(b, /delete draft\.default_cwd/);
  assert.ok(b.indexOf('pfMode() === "copy"') < b.indexOf("delete draft.default_cwd"));
});

test("fillForm shows the folder to copy in the workspace field", () => {
  const b = body(app, "fillForm");
  assert.match(b, /renderPfWorkspaceOptions\(\s*copy \? p\.clone_of/);
  assert.match(b, /pfSavedMode\s*=/);
  assert.match(b, /pfSavedCopyDir\s*=/);
});

test("syncPfMode is display only", () => {
  const b = body(app, "syncPfMode");
  assert.doesNotMatch(b, /\bfetch\(|\bapi\(|getBoundingClientRect|offsetHeight|offsetWidth|clientHeight|getComputedStyle|innerHTML/);
  assert.match(b, /wmCardState\(/);
  assert.match(b, /wmSwitchNote\(/);
  assert.match(b, /wmNeedsGitHubHint\(/);
});

test("syncPfMode: the folder card tells the truth on the host tier", () => {
  const b = body(app, "syncPfMode");
  assert.ok(b.includes("wmFolderCopy("), "syncPfMode calls wmFolderCopy(");
  assert.match(b, /\(metaLoaded && !boxRuntime\) \|\| segValue\(\$\("pf-runtime"\)\) === "host"/, "no box layer means every session is host");
  assert.match(b, /\$\("pf-mode-folder-body"\)\.textContent/);
  assert.match(b, /\$\("pf-mode-diff-commit"\)\.textContent/);
  assert.ok(html.includes('id="pf-mode-folder-body"') && html.includes('id="pf-mode-diff-commit"'));
});

test("duplicateProfile clears the saved-mode memory, so no stale switch note names a directory that was never made", () => {
  const b = body(app, "duplicateProfile");
  const fill = b.indexOf("fillForm(draft)");
  assert.ok(fill > 0);
  const after = b.slice(fill);
  assert.match(after, /pfSavedMode\s*=\s*"folder"/);
  assert.match(after, /pfSavedCopyDir\s*=\s*""/);
  assert.ok(after.indexOf("syncPfMode()") > after.indexOf("pfSavedCopyDir"), "re-synced after the reset");
});

test("the editor lock closes the work-mode radios too, and syncPfMode runs after it, then only the keep-websites question", () => {
  assert.match(app, /\.ped input\[type=radio\]/);
  const b = body(app, "syncEditorActions");
  // paintPfKeep (#414 Task 14) only shows or hides Save and fills #pf-keep: it re-enables nothing Desk's lock (syncPfMode) closed.
  assert.ok(b.trimEnd().replace(/\}$/, "").trimEnd().endsWith("syncPfMode();\n  // Last: the keep-websites question decides whether Save is on screen (its two buttons are the save while it lists websites).\n  paintPfKeep();"),
    "syncPfMode() then paintPfKeep() end the pass");
  assert.doesNotMatch(body(app, "paintPfKeep"), /\.disabled = false|classList\.remove\("off"\)/, "paintPfKeep never re-enables a control");
});

test("the meta reads set cloneUnavailable beside boxRuntime", () => {
  assert.match(app, /let cloneUnavailable = ""/);
  const n = (app.match(/cloneUnavailable = \(meta && meta\.clone_unavailable\) \|\| ""/g) || []).length;
  assert.strictEqual(n, 2);
});

test("index.html carries the two cards with their exact copy", () => {
  assert.ok(html.includes("<b>Work in this folder</b>"));
  assert.ok(html.includes("The agent edits your files directly. Your git history stays read-only: you review and commit yourself."));
  assert.ok(html.includes("<b>Work on a private copy</b>"));
  assert.ok(html.includes("The agent gets its own copy: it can commit, branch and push. Your folder is untouched until its work comes home."));
  assert.ok(html.includes("What's the difference?"));
  assert.ok(html.includes('id="pf-cwd-lab"'));
  for (const id of ["pf-mode-block", "pf-copy-block", "pf-copy-dir", "pf-copy-share", "pf-copy-gh", "pf-copy-warn", "pf-copy-err", "pf-mode-hint", "pf-mode-switch", "pf-mode-copy-why"]) {
    assert.ok(html.includes('id="' + id + '"'), id);
  }
});

test("readForm reads the auto-return switch only through wmFieldsToSend", () => {
  const b = body(app, "readForm");
  assert.match(b, /autoReturn:\s*\$\("pf-clone-autoreturn"\)\.checked/);
  assert.doesNotMatch(b, /clone_no_auto_return/, "wmFieldsToSend alone decides whether the field goes out");
  assert.ok(html.includes('id="pf-clone-autoreturn"') && html.includes("Bring work home automatically"));
  assert.ok(html.includes('id="pf-nothome"'));
});

test("fillForm sets the switch from the loaded profile", () => {
  const b = body(app, "fillForm");
  assert.match(b, /pf-clone-autoreturn"\)\.checked\s*=\s*!p\.clone_no_auto_return/);
});

test("how work comes home: the table row is host-aware and no longer names the CLI", () => {
  assert.ok(!html.includes("when you run culibox clone fetch"));
  assert.ok(html.includes("As box/&lt;branch&gt; on its own, or as a PR the agent pushes"));
  assert.ok(html.includes('id="pf-mode-diff-home"'));
  assert.match(body(app, "syncPfMode"), /\$\("pf-mode-diff-home"\)\.textContent\s*=\s*folderCopy\.homeCell/);
});

test("the sessions poll hands the list to noteReturns, which only applies returnNews", () => {
  const poll = body(app, "refreshSessionsRun");
  assert.match(poll, /lastSessions = sessions;\s*sessionsLoaded = true;[^\n]*\n[^\n]*seatSync\(lastSessions\);[^\n]*\n[^\n]*keptAsk\(\);\s*noteReturns\(lastSessions\)/);
  const b = body(app, "noteReturns");
  assert.match(b, /returnNews\(/);
  assert.match(b, /refreshProfilesQuiet\(\)/);
  assert.doesNotMatch(b, /loadProfiles\(/, "a background return must not rebuild the dialog's controls");
  assert.doesNotMatch(b, /returnSig\(|returnToastText\(/, "the decisions live in workhome.js");
  assert.match(body(app, "loadProfiles"), /notHomeToasts\(\)/);
  assert.match(body(app, "notHomeToasts"), /notHomeNews\(/);
  assert.match(app, /"ab\.notHomeSeen"/);
  // Storage reads and writes are guarded.
  assert.match(body(app, "notHomeSeenRead"), /try \{[\s\S]*localStorage[\s\S]*\} catch/);
  assert.match(body(app, "notHomeSeenWrite"), /try \{[\s\S]*localStorage[\s\S]*\} catch/);
});

test("the quiet profile refresh repaints not-home state only", () => {
  const b = body(app, "refreshProfilesQuiet");
  assert.match(b, /renderProfileList\(\)/);
  assert.match(b, /renderSpawnPlist\(\)/);
  assert.match(b, /renderPfNotHome\(/);
  assert.doesNotMatch(b, /renderOptions\(|renderProfileSeg\(|loadProfiles\(|\$\("agent"\)\.replaceChildren|fillForm\(/,
    "option controls, the profile segment and the editor form are never rebuilt");
});

test("bringHomeNow shows its toast once", () => {
  const b = body(app, "bringHomeNow");
  assert.strictEqual((b.match(/Bringing work home…/g) || []).length, 1);
});

test("work-home text from box and server stays text: no innerHTML in the new renderers", () => {
  for (const fn of ["renderPfNotHome", "noteReturns", "bringHomeNow", "sessionWorkHome", "toastReturnSuffix", "toastHostReturnSuffix", "sessionNotHomeLine", "markHostNotHomeSeen"]) {
    assert.doesNotMatch(body(app, fn), /innerHTML|insertAdjacentHTML/, fn);
  }
  assert.match(body(app, "renderPfNotHome"), /d\.textContent = notHomeDetail\(b\)/, "nh.detail shows beside the reason");
});

test("a session with no profile gets no work-home suffix; the spawn line and the rows call workHomeSuffix", () => {
  const b = body(app, "sessionWorkHome");
  assert.match(b, /p \? workHomeSuffix\(p, !!\(s\.clone && s\.clone\.push_repo\)\) : ""/);
  assert.match(body(app, "sessionNotHomeLine"), /sessionNotHome\(s, profiles\.find/);
  assert.match(app, /toastHostReturnSuffix\(s\)(?: \+ toastKeptSuffix\(s\))?,\s*\{ undo[^\n]*\n\s*markHostNotHomeSeen\(s\.host_return\)/, "the Host toast marks what it announced as seen");
  assert.match(app, /toastReturnSuffix\(s\) \+ toastHostReturnSuffix\(s\)/, "the spawn toast appends the Host return");
  assert.match(body(app, "toastHostReturnSuffix"), /hostReturnToast\(s\.host_return, new Set\(notHomeSeenRead\(\) \|\| \[\]\)\)/, "the Host toast leaves out the sets already announced (#424)");
  const sp = fs.readFileSync(path.join(STATIC, "spawnpanel.js"), "utf8");
  assert.match(body(sp, "syncSpawnCopyLine"), /workHomeSuffix\(p, !!\(p\.clone_of && p\.github_write\)\)/);
  assert.match(body(sp, "renderSpawnPlist"), /sp-nothome/);
});

test("the profile row shows work that has not come home, and the menu dispatches bringhome", () => {
  const b = body(app, "renderProfileList");
  assert.ok(b.indexOf('"pnothome"') > 0);
  assert.match(body(app, "runSessionAction"), /bringhome: \(\) => bringHomeNow\(s\)/);
  assert.match(body(app, "bringHomeNow"), /postSessionAction\(s\.id, "bring-home", ACTION_TIMEOUT_MS, overwrite\)/);
  const css = fs.readFileSync(path.join(STATIC, "app.css"), "utf8");
  assert.doesNotMatch(css, /\.pnothome[^{]*\{[^}]*display:\s*none/, "never hidden");
});

test("the not-home chips wrap and shrink; the profile name keeps a floor width", () => {
  const css = fs.readFileSync(path.join(STATIC, "app.css"), "utf8");
  const rule = (sel) => new RegExp("(?:^|\\n)\\s*" + sel.replace(/[.]/g, "\\.") + "\\s*\\{([^}]*)\\}").exec(css);
  const shared = /\.pitem \.pnothome, \.sp-nothome \{([^}]*)\}/.exec(css)[1];
  assert.match(shared, /white-space:\s*normal/);
  assert.match(shared, /min-width:\s*0/);
  assert.doesNotMatch(shared, /nowrap/);
  const pn = rule(".pitem .pnothome")[1];
  assert.match(pn, /flex:\s*0 1 auto/);
  assert.match(pn, /max-width:\s*60%/);
  assert.match(rule(".sp-nothome")[1], /max-width:\s*100%/);
  const nm = rule(".pitem .pnm")[1];
  assert.match(nm, /min-width:\s*8ch/);
  assert.match(nm, /text-overflow:\s*ellipsis/);
  assert.match(body(app, "renderProfileList"), /nm\.className = "pnm"/);
});

test("legacy form: the merge checkbox sits under auto-return and goes through the shared helpers (#370)", () => {
  const i = html.indexOf('id="pf-clone-autoreturn"'), j = html.indexOf('id="pf-clone-merge"');
  assert.ok(j > i && j < html.indexOf('id="pf-nothome"'), "right under Bring work home automatically");
  assert.ok(html.includes("Merge into the checked-out branch"));
  const f = body(app, "fillForm");
  assert.match(f, /paintPfMerge\(/);
  assert.match(body(app, "paintPfMerge"), /wmMergeSwitch\(/);
  assert.match(f, /pfMergeAckRepo\s*=\s*""/, "a load forgets an earlier confirmation");
  const r = body(app, "readForm");
  assert.match(r, /mergeHome:\s*\$\("pf-clone-merge"\)\.checked/);
  assert.match(r, /mergeAck:\s*wmMergeAcked\(/);
  assert.doesNotMatch(r, /pfLoaded\.clone_merge_home/, "the switch is read from the form, a stored one no longer rides along");
  assert.match(app, /\$\("pf-clone-autoreturn"\)\.addEventListener\("change"/);
  assert.match(app, /\$\("pf-clone-merge"\)\.addEventListener\("change"[\s\S]*wmMergeTurnOn\([\s\S]*cdAskMergeHome/);
});

test("legacy form: the phone's not-home block also shows the merge line and the last merge or refusal (#370)", () => {
  const b = body(app, "renderPfNotHome");
  assert.match(b, /mergeHomeLine\(view && view\.merge_home\)/);
  assert.match(b, /mergeLastLine\(/);
  assert.doesNotMatch(b, /innerHTML/);
});

// run: a function of app.js built from its source with the globals it reads, over the fake DOM.
const { Node, Text } = require("./fakedom.js");
function harness(names, globals) {
  const doc = { createElement: (t) => new Node(t, doc), createTextNode: (t) => new Text(t) };
  const els = {};
  const $ = (id) => (els[id] = els[id] || new Node("div", doc));
  const g = Object.assign({ $, document: doc, mobileActive: () => false, window: { innerWidth: 390 } }, globals);
  const src = names.map((n) => "function " + n + body(app, n).replace(/^\{/, "(" + /function [\w]+\(([^)]*)\)/.exec(app.slice(app.indexOf("function " + n + "(")))[1] + ") {")).join("\n");
  const keys = Object.keys(g);
  const fn = new Function(...keys, src + "\nreturn {" + names.join(",") + "};")(...keys.map((k) => g[k]));
  return { fn, $, els };
}
const wm = require("../static/workmode.js"), wh = require("../static/workhome.js");

test("the lock pass of syncEditorActions repaints the merge switch after it re-enables every checkbox (#370)", () => {
  const b = body(app, "syncEditorActions");
  const loop = b.indexOf(".ped input[type=checkbox]");
  const paint = b.indexOf("paintPfMerge(");
  assert.ok(loop > 0 && paint > loop, "paintPfMerge runs after the loop that sets disabled = locked");
  assert.match(b.slice(paint, paint + 160), /st\.locked/);
});

test("paintPfMerge: no auto-return keeps the box off and disabled, also after a lock pass (#370)", () => {
  const { fn, $ } = harness(["paintPfMerge"], { wmMergeSwitch: wm.wmMergeSwitch });
  for (const id of ["pf-clone-merge", "pf-clone-merge-lab"]) $(id);
  fn.paintPfMerge(false, true, false);
  assert.strictEqual($("pf-clone-merge").checked, false);
  assert.strictEqual($("pf-clone-merge").disabled, true);
  $("pf-clone-merge").disabled = false; // what the lock loop does to every unlocked checkbox
  fn.paintPfMerge(false, false, false);
  assert.strictEqual($("pf-clone-merge").disabled, true);
  assert.strictEqual($("pf-clone-merge-lab").classList.contains("pf-off"), true);
  fn.paintPfMerge(true, true, true);
  assert.strictEqual($("pf-clone-merge").disabled, true, "locked");
  fn.paintPfMerge(true, true, false);
  assert.strictEqual($("pf-clone-merge").disabled, false);
  assert.strictEqual($("pf-clone-merge").checked, true);
});

test("renderPfNotHome: a merge-on profile still shows 'could not be read' when the last check failed (#370)", () => {
  const view = { name: "p", merge_home: true, not_home: { at: "2026-11-25T10:00:00Z", error: "git said no", merge: { branch: "main", to: "c1", reason: "dirty" } } };
  const g = Object.assign({ profiles: [view], handbackCountText: () => "", openHandback: () => {}, handbackProfileSel: () => ({}) }, wh);
  const { fn, $ } = harness(["renderPfNotHome"], g);
  fn.renderPfNotHome("p");
  const text = $("pf-nothome").children.map((r) => r.textContent);
  assert.strictEqual(text.length, 2, JSON.stringify(text));
  assert.match(text[0], /^Merges into the checked-out branch/);
  assert.match(text[1], /git said no/, "the error row is not hidden by the merge row");
});

// #424: the editor's not-home block is the phone's home for this state (the desktop modal draws it too), so it carries the action.
for (const [label, phone] of [["phone", true], ["desktop modal", false]]) {
  test("renderPfNotHome (" + label + "): a bringable not-home branch gets one Bring work home now that starts this project's return (#424)", () => {
    const view = { name: "pro<j>", not_home: { at: "2026-12-09T10:00:00Z", branches: [{ branch: "a", reason: "deferred" }, { branch: "b", reason: "not-ff" }] } };
    const calls = [];
    const g = Object.assign({ profiles: [view], handbackCountText: () => "", openHandback: () => {}, handbackProfileSel: () => ({}), mobileActive: () => phone,
      cameHomeBringHome: (...a) => calls.push(a) }, wh);
    const { fn, $ } = harness(["renderPfNotHome"], g);
    fn.renderPfNotHome("pro<j>");
    const acts = [];
    const walk = (n) => { if (n && n.children) { if (/\bpf-nh-act\b/.test(n.className || "")) acts.push(n); n.children.forEach(walk); } };
    walk($("pf-nothome"));
    assert.strictEqual(acts.length, 1);
    const b = acts[0];
    assert.strictEqual(b.tag, "button");
    assert.strictEqual(b.textContent, "Bring work home now");
    for (const c of ["btn", "btn-sm"]) assert.ok(new RegExp("\\b" + c + "\\b").test(b.className), c);
    b.onclick();
    assert.deepStrictEqual(calls, [["pro<j>", b]]);
  });
}

// #425: the too-large, checked-out and name texts end "then Bring work home now", so the one button is drawn for them, at both widths.
for (const [label, phone] of [["phone", true], ["desktop modal", false]]) {
  test("renderPfNotHome (" + label + "): a list of only too-large, checked-out and name draws the one Bring work home now (#425)", () => {
    for (const reason of ["too-large", "checked-out", "name"]) {
      const view = { name: "p", not_home: { at: "2026-12-09T10:00:00Z", branches: [{ branch: "a", reason, detail: "box/a is checked out in /w; not moved" }] } };
      const calls = [];
      const g = Object.assign({ profiles: [view], handbackCountText: () => "", openHandback: () => {}, handbackProfileSel: () => ({}), mobileActive: () => phone,
        cameHomeBringHome: (...a) => calls.push(a) }, wh);
      const { fn, $ } = harness(["renderPfNotHome"], g);
      fn.renderPfNotHome("p");
      const acts = [];
      const walk = (n) => { if (n && n.children) { if (/\bpf-nh-act\b/.test(n.className || "")) acts.push(n); n.children.forEach(walk); } };
      walk($("pf-nothome"));
      assert.strictEqual(acts.length, 1, reason);
      assert.strictEqual(acts[0].textContent, "Bring work home now");
      acts[0].onclick();
      assert.deepStrictEqual(calls, [["p", acts[0]]], reason);
    }
  });
}

test("renderPfNotHome: no Bring work home now when only an override or no branch is left (#424, #426)", () => {
  const mk = (branches) => ({ name: "p", not_home: { at: "2026-12-09T10:00:00Z", branches, error: branches.length ? undefined : "git said no" } });
  for (const branches of [[{ branch: "a", reason: "not-ff" }], [{ branch: "a", reason: "refused" }], [{ branch: "a", reason: "refused", overridable: true }], []]) {
    const g = Object.assign({ profiles: [mk(branches)], handbackCountText: () => "", openHandback: () => {}, handbackProfileSel: () => ({}), cameHomeBringHome() {}, cameHomeOverride() {} }, wh);
    const { fn, $ } = harness(["renderPfNotHome"], g);
    fn.renderPfNotHome("p");
    const acts = [];
    const walk = (n) => { if (n && n.children) { if (/\bpf-nh-act\b/.test(n.className || "")) acts.push(n); n.children.forEach(walk); } };
    walk($("pf-nothome"));
    assert.strictEqual(acts.length, 0, JSON.stringify(branches));
  }
});

// #426: a not-ff or overridable refused branch has its own button where it is listed, at both widths; no typed command or flag.
for (const [label, phone] of [["phone", true], ["desktop modal", false]]) {
  test("renderPfNotHome (" + label + "): not-ff has Overwrite box/<b>\u2026, an overridable refusal Bring home anyway\u2026, a plain one neither; each starts the confirm (#426)", () => {
    const detail = "clone fetch: refusing r: it carries commit abc that /w had. In the box: git rebase origin/main.";
    const view = { name: "p", not_home: { at: "2026-12-09T10:00:00Z", base: "main", branches: [
      { branch: "<i>x", reason: "not-ff" }, { branch: "r", reason: "refused", overridable: true, detail }, { branch: "q", reason: "refused", detail: "clone fetch: refusing q: no shared history" }] } };
    const calls = [];
    const g = Object.assign({ profiles: [view], handbackCountText: () => "", openHandback: () => {}, handbackProfileSel: () => ({}), mobileActive: () => phone,
      cameHomeBringHome() {}, cameHomeOverride: (...a) => calls.push(a) }, wh);
    const { fn, $ } = harness(["renderPfNotHome"], g);
    fn.renderPfNotHome("p");
    const rows = $("pf-nothome").children;
    const btns = [];
    const walk = (n) => { if (n && n.children) { if (n.tag === "button") btns.push(n); n.children.forEach(walk); } };
    rows.forEach(walk);
    assert.deepStrictEqual(btns.map((b) => b.textContent), ["Overwrite box/<i>x\u2026", "Bring home anyway\u2026"], "no Bring work home now, no Copy command");
    for (const b of btns) {
      assert.match(b.className, /\bbtn\b/); assert.match(b.className, /\bbtn-sm\b/); assert.match(b.className, /\bpf-nh-own\b/);
      assert.strictEqual(b.type, "button");
    }
    const text = rows.map((r) => r.textContent).join("\n");
    assert.ok(!/clone fetch|allow-old-history|culibox/.test(text), "the words name no command or flag, and the detail has lost the CLI's \"clone fetch: \" lead");
    assert.ok(text.includes("refusing r: it carries commit abc that /w had. In the box: git rebase origin/main.") && text.includes("refusing q: no shared history"));
    assert.ok(text.includes("Rebase it in the box onto origin/main, or bring it home anyway after checking it."));
    assert.ok(text.includes("Rebase it in the box onto origin/main.\n") || text.endsWith("Rebase it in the box onto origin/main."));
    btns[0].onclick();
    btns[1].onclick();
    assert.deepStrictEqual(calls, [["p", view.not_home.branches[0], btns[0]], ["p", view.not_home.branches[1], btns[1]]]);
    const el = $("pf-nothome").children[0];
    assert.ok(!el.children.some((c) => c.tag === "img"), "the branch is text");
  });
}

// #424: the editor's flagged button is drawn at every width, and a refused merge's row has the Review link to its panel.
for (const [label, phone] of [["phone", true], ["desktop modal", false]]) {
  test("renderPfNotHome (" + label + "): the flagged button is there and opens the project's review panel (#424)", () => {
    const view = { name: "p", clone_of: "/r", flagged: 2 };
    const opened = [];
    const g = Object.assign({ profiles: [view], handbackCountText: (n) => n + " files flagged for your review", openHandback: (sel) => opened.push(sel),
      handbackProfileSel: (v) => ({ cloneOf: v.clone_of }), mobileActive: () => phone }, wh);
    const { fn, $ } = harness(["renderPfNotHome"], g);
    fn.renderPfNotHome("p");
    const btns = [];
    const walk = (n) => { if (n && n.children) { if (/\bpf-flagged\b/.test(n.className || "")) btns.push(n); n.children.forEach(walk); } };
    walk($("pf-nothome"));
    assert.strictEqual(btns.length, 1);
    assert.strictEqual(btns[0].textContent, "2 files flagged for your review");
    btns[0].onclick();
    assert.deepStrictEqual(opened, [{ cloneOf: "/r" }]);
  });

  test("renderPfNotHome (" + label + "): a merge refused for flagged / guarded / filter gets a Review link to that panel; other reasons and merges get none (#424)", () => {
    const evil = '<img src=x onerror=1>"';
    const mk = (merge) => ({ name: "p", clone_of: "/r", merge_home: true, not_home: { at: "2026-12-09T10:00:00Z", merge } });
    const run = (merge) => {
      const links = [];
      const safetyHomeLink = (lab, state, ctx, opts) => { const b = new Node("button", { createElement: () => null }); b.textContent = lab; b.className = "btn btn-ghost btn-sm safety-home " + ((opts && opts.cls) || ""); links.push({ lab, state, ctx, b }); return b; };
      const g = Object.assign({ profiles: [mk(merge)], handbackCountText: () => "", openHandback: () => {}, handbackProfileSel: (v) => ({ cloneOf: v.clone_of }), mobileActive: () => phone, safetyHomeLink }, wh);
      const { fn, $ } = harness(["renderPfNotHome"], g);
      fn.renderPfNotHome("p");
      return { links, $ };
    };
    const base = { at: "t", branch: evil, to: "c1", merged: false, paths: ["x"] };
    const fl = run(Object.assign({ reason: "flagged" }, base));
    assert.deepStrictEqual(fl.links.map((l) => [l.lab, l.state]), [["Review", "flagged"]]);
    assert.deepStrictEqual(JSON.parse(JSON.stringify(fl.links[0].ctx)), { sel: { cloneOf: "/r" } });
    const mergeRow = fl.$("pf-nothome").children[0];
    assert.ok(/\bpf-nh-merge\b/.test(mergeRow.className) && mergeRow.children.includes(fl.links[0].b), "in the merge row");
    assert.match(fl.links[0].b.className, /\bpf-nh-home\b/);
    for (const reason of ["guarded", "filter"]) {
      const r = run(Object.assign({ reason }, base));
      assert.deepStrictEqual(r.links.map((l) => [l.lab, l.state]), [["Review", "hostrun"]], reason);
      assert.deepStrictEqual(JSON.parse(JSON.stringify(r.links[0].ctx)), { profile: "p", branch: evil, of: "/r" }, "the branch is data");
      assert.ok(r.$("pf-nothome").children[0].textContent.includes("box/" + evil), "and text in the row");
    }
    for (const reason of ["dirty", "diverged", "moved", "failed", "detached"]) assert.strictEqual(run(Object.assign({ reason }, base)).links.length, 0, reason);
    assert.strictEqual(run({ at: "t", branch: "main", merged: true, commits: 1 }).links.length, 0);
  });
}

test("renderPfNotHome: the last-merge line has a break opportunity after every slash and its text is unchanged (#370)", () => {
  const view = { name: "p", merge_home: true, not_home: { at: "2026-11-25T10:00:00Z", merge: { branch: "main", to: "c1", reason: "guarded", paths: ["docs/handover/deep/CLAUDE.md"] } } };
  const g = Object.assign({ profiles: [view], handbackCountText: () => "", openHandback: () => {}, handbackProfileSel: () => ({}), safetyHomeLink: () => ({ tag: "button" }) }, wh);
  const { fn, $ } = harness(["renderPfNotHome"], g);
  fn.renderPfNotHome("p");
  const detail = $("pf-nothome").children[0].children[1];
  assert.ok(detail.children.some((n) => n.tag === "wbr"), "wbr nodes, never innerHTML");
  assert.match(detail.textContent, /docs\/handover\/deep\/CLAUDE\.md$/);
});

// --- #414 Task 14 (R22): the phone editor (the legacy app.js form: readForm, runtimeToSend, saveProfile) gives a project access in one
// save, as the project page does. No block is closed on Host. A project saved as Host keeps its credentials there, and the question every
// Host save asks names them; one that names no tier is sent as runtime "box" (pfAutoBox), says so (pfMovedLine), and its first credential
// asks which websites to keep (keephosts.js, D9) unless the draft keeps open access. Run for real over the editor's markup
// (phoneeditor.js, R7). -----------------------------------------------------------------------------------------------------------
const { editorPage } = require("./phoneeditor.js");
const HOSTP = { name: "ops", bin: "claude", runtime: "host", default_cwd: "/home/u/code/ops", rev: "r1" };
const HOSTP_ROW = { name: "ops", editable: true, runtime: "host", default_cwd: "/home/u/code/ops" };
const hostPage = (keep, over) => editorPage(Object.assign({ profiles: [HOSTP_ROW], stored: { ops: HOSTP }, awsc: [{ name: "sandbox", label: "Sandbox" }], keep }, over));
// The same project naming no tier, on an instance whose default is Host: its row reads Host, though nobody chose it.
const BAREP = { name: "ops", bin: "claude", default_cwd: "/home/u/code/ops", rev: "r1" };
const barePage = (keep, over) => hostPage(keep, Object.assign({ stored: { ops: BAREP } }, over));
const puts = (pg) => pg.sent.filter((x) => x[0] === "PUT");
// Every question the form asks, whole; answer true or false.
const recordAsks = (pg, answer) => { const l = []; pg.box.askConfirm = async (a) => { l.push(a); return answer; }; return l; };
const hostBody = (creds) => 'Sessions from "ops" will run with no container, as your user, with everything you can reach: your whole home directory, your SSH keys, your Docker socket. ' +
  (creds ? "Its credentials (" + creds + ") come along as the default, not a limit: any program running as you can get them. " : "") + "Save it that way?";
const asks = (pg) => pg.sent.filter((x) => /\/keep-hosts$/.test(x[1]));

// Review Focus 3, on the phone: the seg shows Host because the instance's default is Host, not because anyone picked it.
test("a project that names no tier, on an instance that defaults to Host, given its first credential: runtime box in the one PUT, and the note says why", async () => {
  const pg = barePage({ hosts: [], history: true }); // it has run in a box and reached nothing left to keep: no question
  pg.open("ops");
  assert.strictEqual(pg.run('segValue($("pf-runtime"))'), "host", "the seg reads Host");
  const cb = pg.$("pf-awsc-list").querySelector("input[data-awsc]");
  assert.strictEqual(cb.disabled, false, "the picker is on while the seg is on Host");
  pg.tick("sandbox");
  assert.strictEqual(cb.disabled, false, "and stays on once ticked (no awsFieldsState host rule)");
  assert.strictEqual(pg.$("pf-awsc-list").querySelector(".pf-st-entry").classList.contains("off"), false);
  for (const id of ["pf-gh-block", "pf-st-block"]) {
    assert.ok(pg.$(id).querySelectorAll(".fld, .btn, input[type=checkbox]").every((n) => !n.disabled), id + " is on while the seg is on Host");
  }
  const draft = pg.run("readForm()");
  assert.strictEqual(draft.runtime, "box");
  assert.deepStrictEqual(Array.from(draft.aws_connections), ["sandbox"]);
  await pg.flush();
  assert.strictEqual(pg.$("pf-save").hidden, false);
  assert.strictEqual(pg.$("pf-save").textContent, "Save", "no Save as host question: the save writes Box");
  await pg.run("saveProfile()");
  assert.deepStrictEqual(pg.box.asked, [], "no containment question for a save that writes Box");
  assert.strictEqual(puts(pg).length, 1);
  assert.strictEqual(puts(pg)[0][1], "/api/profiles/ops");
  assert.strictEqual(puts(pg)[0][2].runtime, "box");
  assert.deepStrictEqual(puts(pg)[0][2].aws_connections, ["sandbox"]);
  const moved = pg.run('pfMovedLine(["credentials"])');
  assert.strictEqual(moved, "New session now opens on Box, because this project holds credentials. Host is still one click away.");
  assert.strictEqual(pg.$("pf-moved-note").textContent, moved);
});

test("the same with a token: it is moved, and tapping the lit Host does not change that (nothing was asked)", async () => {
  const pg = barePage({ hosts: [], history: true });
  pg.box.stEntries = [{ name: "grafana-prod", env: ["GRAFANA_TOKEN"], hosts: [{ host: "grafana.example.com", port: 443 }] }];
  pg.open("ops");
  pg.$("pf-runtime").querySelectorAll("button")[1].click();
  const cb = pg.$("pf-st-list").querySelector("input[type=checkbox]");
  cb.checked = true;
  cb.dispatchEvent({ type: "change" });
  pg.run("paintPfKeep()"); // what the .ped listener runs on that edit
  await pg.flush();
  await pg.run("saveProfile()");
  assert.deepStrictEqual(pg.box.asked, []);
  assert.strictEqual(puts(pg).length, 1);
  assert.deepStrictEqual([puts(pg)[0][2].runtime, puts(pg)[0][2].tokens], ["box", ["grafana-prod"]]);
  assert.strictEqual(pg.$("pf-moved-note").textContent, pg.run('pfMovedLine(["credentials"])'));
});

test("a project saved as Host keeps its first credential on Host: no keep question, the save asks and names it, Cancel writes nothing", async () => {
  const pg = hostPage({ hosts: [{ host: "pypi.org", count: 520 }], history: true });
  pg.open("ops");
  pg.tick("sandbox");
  await pg.flush();
  assert.strictEqual(asks(pg).length, 0, "Host has no list to cut");
  assert.strictEqual(pg.$("pf-keep").hidden, true);
  assert.strictEqual(pg.run("readForm()").runtime, "host");
  assert.strictEqual(pg.$("pf-save").textContent, "Save…", "it asks");
  let asked = recordAsks(pg, false);
  await pg.run("saveProfile()");
  assert.deepStrictEqual(asked.map((a) => [a.title, a.body]), [["Save as host", hostBody("AWS sandbox")]]);
  assert.strictEqual(puts(pg).length, 0, "Cancel writes nothing");
  asked = recordAsks(pg, true);
  await pg.run("saveProfile()");
  assert.strictEqual(asked.length, 1);
  assert.strictEqual(puts(pg).length, 1);
  assert.deepStrictEqual([puts(pg)[0][2].runtime, puts(pg)[0][2].aws_connections], ["host", ["sandbox"]]);
  assert.strictEqual(pg.$("pf-moved-note").hidden, true, "nothing moved");
});

test("a Box project that holds a credential, switched to Host: the question names it, and the PUT keeps it on Host", async () => {
  const stored = Object.assign({}, HOSTP, { runtime: "box", aws_connections: ["sandbox"] });
  const pg = hostPage(null, { profiles: [Object.assign({}, HOSTP_ROW, { runtime: "box", aws_connections: ["sandbox"] })], stored: { ops: stored } });
  pg.open("ops");
  const host = pg.$("pf-runtime").querySelectorAll("button")[1];
  assert.strictEqual(host.disabled, false, "its credentials do not lock Host");
  host.click();
  const asked = recordAsks(pg, true);
  await pg.run("saveProfile()");
  assert.deepStrictEqual(asked.map((a) => a.body), [hostBody("AWS sandbox")]);
  assert.deepStrictEqual([puts(pg)[0][2].runtime, puts(pg)[0][2].aws_connections], ["host", ["sandbox"]]);
});

test("a draft (New, Duplicate) on Host with a credential is asked about by name and saved as Host; Cancel posts nothing", async () => {
  const pg = hostPage(null);
  pg.run("selectedProfile = ''; fillForm({ name: 'ops-2', bin: 'claude', aws_connections: ['sandbox'], default_cwd: '/home/u/code/ops' })");
  pg.$("pf-runtime").querySelectorAll("button")[1].click();
  const posts = () => pg.sent.filter((x) => x[0] === "POST");
  let asked = recordAsks(pg, false);
  await pg.run("saveProfile()");
  assert.deepStrictEqual(asked.map((a) => a.body), [hostBody("AWS sandbox").replace('"ops"', '"ops-2"')]);
  assert.strictEqual(posts().length, 0, "Cancel posts nothing");
  asked = recordAsks(pg, true);
  await pg.run("saveProfile()");
  assert.strictEqual(posts().length, 1);
  assert.deepStrictEqual([posts()[0][1], posts()[0][2].runtime, posts()[0][2].aws_connections], ["/api/profiles", "host", ["sandbox"]]);
});

// The line the project page's Access block shows, under the credential blocks. The seg is on screen, so there is no button here.
test("#pf-host-creds: the project page's own line, shown while the save would leave a credential on Host, following every edit", async () => {
  const line = /const PFC_HOST_CREDS_LINE = ("[^"]*");/.exec(fs.readFileSync(path.join(STATIC, "pfv-cloud.js"), "utf8"));
  assert.ok(line, "pfv-cloud.js has the line");
  const pg = hostPage({ hosts: [], history: true });
  pg.open("ops");
  const el = pg.$("pf-host-creds");
  assert.ok(el, "#pf-host-creds is in the editor");
  assert.strictEqual(el.textContent, JSON.parse(line[1]), "one wording in both places");
  assert.strictEqual(el.hidden, true, "no credential yet");
  pg.tick("sandbox");
  assert.strictEqual(el.hidden, false);
  assert.strictEqual(el.querySelectorAll("button").length, 0);
  // Under the credential blocks: after Tokens, before the websites.
  const kids = el.parent.children;
  assert.ok(kids.indexOf(pg.$("pf-st-block")) < kids.indexOf(el) && kids.indexOf(el) < kids.indexOf(pg.$("pf-net-block")));
  const [box, host] = pg.$("pf-runtime").querySelectorAll("button");
  box.click();
  assert.strictEqual(el.hidden, true, "on Box they are a limit");
  host.click();
  assert.strictEqual(el.hidden, false);
  const cb = pg.$("pf-awsc-list").querySelector("input[data-awsc]");
  cb.checked = false;
  cb.dispatchEvent({ type: "change" });
  pg.run("paintPfKeep()"); // what the .ped listener runs on that edit
  assert.strictEqual(el.hidden, true);
  // A website makes this very save a Box one, though the seg still shows Host: the line would be false.
  pg.tick("sandbox");
  assert.strictEqual(el.hidden, false);
  pg.$("pf-egress-allow").value = "pypi.org";
  pg.run("paintPfKeep()");
  assert.deepStrictEqual([pg.run('segValue($("pf-runtime"))'), pg.run("readForm()").runtime, el.hidden], ["host", "box", true]);
  pg.$("pf-egress-allow").value = "";
  pg.run("paintPfKeep()");
  assert.strictEqual(el.hidden, false);
  // A load of another project starts from that project.
  pg.open("ops");
  assert.strictEqual(el.hidden, true);
  // One that names no tier only reads Host: its first credential moves it.
  const bare = barePage({ hosts: [], history: true });
  bare.open("ops");
  bare.tick("sandbox");
  assert.deepStrictEqual([bare.run('segValue($("pf-runtime"))'), bare.$("pf-host-creds").hidden], ["host", true]);
});

// The form shows such a project on Box and saves it there, so its first credential is asked about like any other Box project's.
test("a project saved as Host that something else keeps on Box: the first credential asks which websites to keep, and the PUT names Box", async () => {
  const pg = hostPage({ hosts: [{ host: "pypi.org", count: 520 }], history: true }, { profiles: [Object.assign({}, HOSTP_ROW, { host_drops: ["DOCKER_HOST (box only)"] })] });
  pg.open("ops");
  pg.tick("sandbox");
  await pg.flush();
  assert.strictEqual(asks(pg).length, 1);
  assert.strictEqual(pg.$("pf-host-creds").hidden, true);
  await pg.run('saveProfile(["pypi.org"])');
  assert.deepStrictEqual([puts(pg)[0][2].runtime, puts(pg)[0][2].egress_allow], ["box", ["pypi.org"]]);
});

test("the first credential with a box history: #pf-keep shows the question and #pf-save is hidden; Save with 1 website sends the host and runtime box in one PUT", async () => {
  const pg = barePage({ hosts: [{ host: "pypi.org", count: 520 }], history: true });
  pg.open("ops");
  assert.strictEqual(pg.$("pf-keep").hidden, true, "nothing to ask before the first credential");
  pg.tick("sandbox");
  assert.strictEqual(pg.$("pf-save").disabled, true, "Save waits for the answer");
  await pg.flush();
  assert.strictEqual(asks(pg).length, 1);
  assert.strictEqual(asks(pg)[0][0], "POST");
  assert.strictEqual(asks(pg)[0][1], "/api/profiles/ops/keep-hosts");
  assert.deepStrictEqual([asks(pg)[0][2].aws_connections, asks(pg)[0][2].runtime], [["sandbox"], "box"], "asked with the draft, as it will be sent");
  const keep = pg.$("pf-keep");
  assert.strictEqual(keep.hidden, false);
  assert.strictEqual(keep.querySelector(".keep-title").textContent, "Keep these websites reachable?");
  assert.deepStrictEqual(keep.querySelectorAll(".keep-host").map((n) => n.textContent), ["pypi.org"]);
  assert.strictEqual(pg.$("pf-save").hidden, true, "the question's two buttons are the save");
  // Another pass keeps the panel (and its ticks) and asks nothing again.
  pg.run("syncEditorActions()");
  assert.strictEqual(asks(pg).length, 1);
  assert.strictEqual(pg.$("pf-save").hidden, true);
  const save = keep.querySelector(".keep-save");
  assert.strictEqual(save.textContent, "Save with 1 website");
  save.click();
  await pg.flush();
  assert.strictEqual(puts(pg).length, 1);
  const body = puts(pg)[0][2];
  assert.deepStrictEqual(body.egress_allow, ["pypi.org"]);
  assert.strictEqual(body.runtime, "box");
  assert.deepStrictEqual(body.aws_connections, ["sandbox"]);
  assert.strictEqual(pg.$("pf-moved-note").textContent, pg.run('pfMovedLine(["credentials"])'), "the line names the user's edit, not the kept websites");
});

test("Save without them saves the credential alone; unticking it hides the question and brings Save back, and a new tick does not ask again", async () => {
  const pg = barePage({ hosts: [{ host: "pypi.org", count: 3 }, { host: "ghcr.io", count: 1 }], history: true });
  pg.open("ops");
  pg.tick("sandbox");
  await pg.flush();
  const cb = pg.$("pf-awsc-list").querySelector("input[data-awsc]");
  cb.checked = false;
  cb.dispatchEvent({ type: "change" });
  assert.strictEqual(pg.$("pf-keep").hidden, true);
  assert.strictEqual(pg.$("pf-save").hidden, false);
  pg.tick("sandbox");
  assert.strictEqual(asks(pg).length, 1, "asked once per load of the form");
  assert.strictEqual(pg.$("pf-save").hidden, true);
  pg.$("pf-keep").querySelector(".keep-without").click();
  await pg.flush();
  assert.strictEqual(puts(pg).length, 1);
  assert.strictEqual(puts(pg)[0][2].egress_allow, undefined);
  assert.strictEqual(puts(pg)[0][2].runtime, "box");
});

test("no box history: the one-line D9 text, Save stays and saves; a failed ask: the muted line, Save stays", async () => {
  const none = barePage({ hosts: [], history: false });
  none.open("ops");
  none.tick("sandbox");
  await none.flush();
  assert.strictEqual(none.$("pf-keep").hidden, false);
  assert.match(none.$("pf-keep").textContent, /^Keep these websites reachable\?This project has not run in a box yet, so there is nothing to keep\./);
  assert.strictEqual(none.$("pf-keep").querySelectorAll("button").length, 0);
  assert.strictEqual(none.$("pf-save").hidden, false);
  assert.strictEqual(none.$("pf-save").disabled, false);
  await none.run("saveProfile()");
  assert.strictEqual(puts(none).length, 1);
  const failed = barePage(new Error("no answer"));
  failed.open("ops");
  failed.tick("sandbox");
  await failed.flush();
  assert.strictEqual(failed.$("pf-keep").textContent, "Could not check which websites this project's box reached, so this saves without keeping any.");
  assert.strictEqual(failed.$("pf-save").hidden, false);
  assert.strictEqual(failed.$("pf-save").disabled, false);
});

test("the first credential of a project that keeps open access to websites: no question, the plain save", async () => {
  const open = { name: "web", bin: "claude", runtime: "box", default_cwd: "/home/u/code/web", egress_open: true, rev: "r1" };
  const pg = editorPage({ profiles: [{ name: "web", editable: true, runtime: "box", egress_open: true }], stored: { web: open }, awsc: [{ name: "sandbox" }], keep: { hosts: [{ host: "pypi.org", count: 1 }], history: true } });
  pg.open("web");
  pg.tick("sandbox");
  await pg.flush();
  assert.strictEqual(asks(pg).length, 0);
  assert.strictEqual(pg.$("pf-keep").hidden, true);
  assert.strictEqual(pg.$("pf-save").hidden, false);
  await pg.run("saveProfile()");
  assert.strictEqual(puts(pg)[0][2].egress_open, true);
  assert.deepStrictEqual(pg.said.filter(Boolean), [], "nothing on the error line");
  assert.strictEqual(pg.$("pf-moved-note").hidden, true, "already on Box: no moved line (F11: the note under the form)");
});

test("readable folders on a Host project: the row stays, and a path saves the project as Box with the moved line", async () => {
  const pg = hostPage({ hosts: [], history: true });
  pg.open("ops");
  assert.strictEqual(pg.$("pf-context-row").hidden, false);
  pg.$("pf-context").value = "/home/u/docs";
  pg.run("syncEditorActions()");
  assert.strictEqual(pg.$("pf-context-row").hidden, false);
  await pg.run("saveProfile()");
  assert.strictEqual(puts(pg)[0][2].runtime, "box");
  assert.deepStrictEqual(puts(pg)[0][2].context_paths, ["/home/u/docs"]);
  assert.strictEqual(pg.$("pf-moved-note").textContent, pg.run('pfMovedLine(["folders it can read"])'));
});

test("Desk keeps its folder and credentials fixed on the phone: the AWS picker stays off", () => {
  const desk = { name: "desk", bin: "claude", runtime: "box", default_cwd: "/home/u/Desk", rev: "r1" };
  const pg = editorPage({ profiles: [{ name: "desk", desk: true, editable: true, runtime: "box", default_cwd: "/home/u/Desk" }], stored: { desk }, awsc: [{ name: "sandbox" }] });
  pg.open("desk");
  assert.strictEqual(pg.$("pf-awsc-list").querySelector("input[data-awsc]").disabled, true);
  assert.strictEqual(pg.$("pf-keep").hidden, true);
});

// --- Task 14 fix round 1 (I1): websites and open access are box-only items like the rest (spec §12, D2): the Network block is on for a
// Host project, and the save that adds one moves it to Box with the line. --------------------------------------------------------------
test("a Host project given a website: one PUT with runtime box and egress_allow, and the line names the websites", async () => {
  const pg = hostPage({ hosts: [], history: true });
  pg.open("ops");
  assert.strictEqual(pg.$("pf-net-block").hidden, false, "the Network block is shown on a Host project");
  assert.ok(pg.$("pf-net-block").querySelectorAll(".fld, input[type=checkbox]").every((n) => !n.disabled), "and is on");
  pg.$("pf-egress-allow").value = "pypi.org";
  pg.run("syncEditorActions()");
  assert.strictEqual(pg.$("pf-save").textContent, "Save", "the save writes Box: no Save as host question");
  await pg.run("saveProfile()");
  assert.deepStrictEqual(pg.box.asked, []);
  assert.strictEqual(puts(pg).length, 1);
  assert.strictEqual(puts(pg)[0][2].runtime, "box");
  assert.deepStrictEqual(puts(pg)[0][2].egress_allow, ["pypi.org"]);
  assert.strictEqual(asks(pg).length, 0, "no credential: no keep-websites question");
  assert.strictEqual(pg.$("pf-moved-note").textContent, pg.run('pfMovedLine(["websites"])'));
});

test("a Host project given Allow all internet hosts: egress_open true and runtime box in one PUT", async () => {
  const pg = hostPage({ hosts: [], history: true });
  pg.open("ops");
  pg.$("pf-egress-open").checked = true;
  pg.run("syncEditorActions()");
  await pg.run("saveProfile()");
  assert.strictEqual(puts(pg).length, 1);
  assert.strictEqual(puts(pg)[0][2].egress_open, true);
  assert.strictEqual(puts(pg)[0][2].runtime, "box");
  assert.strictEqual(pg.$("pf-moved-note").textContent, pg.run('pfMovedLine(["websites"])'));
});

test("a Host project's first credential with Allow all internet hosts ticked: no keep-websites question, one PUT", async () => {
  const pg = hostPage({ hosts: [{ host: "pypi.org", count: 3 }], history: true });
  pg.open("ops");
  pg.$("pf-egress-open").checked = true;
  pg.$("pf-egress-open").dispatchEvent({ type: "change" });
  pg.tick("sandbox");
  await pg.flush();
  assert.strictEqual(asks(pg).length, 0, "the network is not cut: nothing to ask");
  assert.strictEqual(pg.$("pf-keep").hidden, true);
  assert.strictEqual(pg.$("pf-save").hidden, false);
  await pg.run("saveProfile()");
  assert.strictEqual(puts(pg).length, 1);
  const body = puts(pg)[0][2];
  assert.deepStrictEqual([body.runtime, body.egress_open, body.aws_connections], ["box", true, ["sandbox"]]);
  assert.strictEqual(pg.$("pf-moved-note").textContent, pg.run('pfMovedLine(["websites"])'), "its credential could stay on Host: the websites are why it moved");
});

// Found in the fix round's browser check: typing a website on a Host project left Save reading "Save…" (it asks nothing: the save writes
// Box). The per-edit pass the .ped input/change listener runs (paintPfKeep) keeps the caption with what Save writes, as syncEditorActions does.
test("the per-edit pass keeps Save's caption with what the save writes: a website typed on a Host project reads Save", () => {
  const pg = hostPage({ hosts: [], history: true });
  pg.open("ops");
  assert.strictEqual(pg.$("pf-save").textContent, "Save…", "a Host project's save asks");
  pg.$("pf-egress-allow").value = "pypi.org";
  pg.run("paintPfKeep()"); // what the .ped input listener runs on a keystroke
  assert.strictEqual(pg.$("pf-save").textContent, "Save");
  pg.$("pf-egress-allow").value = "";
  pg.run("paintPfKeep()");
  assert.strictEqual(pg.$("pf-save").textContent, "Save…");
  assert.match(app, /for \(const ev of \["input", "change"\]\) \$\("manage"\)\.querySelector\("\.ped"\)\.addEventListener\(ev, paintPfKeep\);/);
});

// F6 (final review I4): on the phone the first credential in the GitHub or Tokens block hides Save, and #pf-keep sits above them (under
// AWS connections), off-screen (measured at 390x800). Each time the question comes on screen it is brought into view, once.
test("F6: the keep-websites question is scrolled into view (block nearest) when it shows, once per showing", async () => {
  const pg = barePage({ hosts: [{ host: "pypi.org", count: 520 }], history: true });
  pg.open("ops");
  const keep = pg.$("pf-keep");
  const scrolls = [];
  keep.scrollIntoView = (o) => scrolls.push(JSON.parse(JSON.stringify(o)));
  pg.tick("sandbox");
  await pg.flush();
  assert.strictEqual(keep.hidden, false, "the question is on screen");
  assert.strictEqual(pg.$("pf-save").hidden, true, "Save is hidden: the question's buttons are the save");
  assert.deepStrictEqual(scrolls, [{ block: "nearest" }], "brought into view once");
  pg.run("syncEditorActions()");
  pg.run("paintPfKeep()");
  assert.strictEqual(scrolls.length, 1, "a later pass with the panel already up does not scroll again");
  // Gone (unticked) and back (ticked again): it comes on screen again, so it is brought into view again.
  const cb = pg.$("pf-awsc-list").querySelector("input[data-awsc]");
  cb.checked = false;
  cb.dispatchEvent({ type: "change" });
  assert.strictEqual(keep.hidden, true);
  assert.strictEqual(scrolls.length, 1, "hiding it scrolls nothing");
  pg.tick("sandbox");
  assert.strictEqual(keep.hidden, false);
  assert.deepStrictEqual(scrolls, [{ block: "nearest" }, { block: "nearest" }], "shown again: brought into view again");
});

// F11 (final review M2): the "New session now opens on Box…" line after a successful save is a note, not the error line.
test("F11: a save that moved the project to Box says so in the editor's neutral status note, never through the error line", async () => {
  const pg = barePage({ hosts: [], history: true });
  pg.open("ops");
  pg.tick("sandbox");
  await pg.flush();
  await pg.run("saveProfile()");
  const moved = pg.run('pfMovedLine(["credentials"])');
  const note = pg.$("pf-moved-note");
  assert.ok(note, "#pf-moved-note is in the editor");
  assert.strictEqual(note.hidden, false);
  assert.strictEqual(note.textContent, moved);
  assert.deepStrictEqual(note.className.split(" ").sort(), ["mut", "tiny"], "muted, like the editor's other notes: no warn or error class");
  assert.strictEqual(note.getAttribute("role"), "status");
  assert.ok(!pg.said.includes(moved), "not on the error line: " + JSON.stringify(pg.said));
  // A load of the form (another project, the same one again) clears it, and so does the next save that moves nothing.
  pg.open("ops");
  assert.strictEqual(note.hidden, true);
  assert.strictEqual(note.textContent, "");
});
