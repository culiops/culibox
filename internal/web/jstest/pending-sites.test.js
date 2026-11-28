"use strict";
// Source-level pins for where the shared pending helpers (pending.js) are
// applied: Credentials load, file-tree directory load, Restart and + Shell.
// The DOM half needs a browser, so these pin the wiring the way
// pagehost.test.js does; pending.test.js covers the helpers' behaviour.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

function body(src, name) {
  const m = new RegExp("(async )?function " + name + "\\s*\\(").exec(src);
  assert.ok(m, name + " not found");
  const open = src.indexOf("{", src.indexOf(")", m.index));
  let depth = 0;
  for (let i = open; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}" && --depth === 0) return src.slice(open, i + 1);
  }
  throw new Error("unbalanced braces in " + name);
}

// The text of the first `finally { ... }` block in src at or after `from`.
function finallyBlock(src, from) {
  const i = src.indexOf("finally", from);
  assert.ok(i >= 0, "no finally block");
  const open = src.indexOf("{", i);
  let depth = 0;
  for (let j = open; j < src.length; j++) {
    if (src[j] === "{") depth++;
    else if (src[j] === "}" && --depth === 0) return src.slice(open, j + 1);
  }
  throw new Error("unbalanced finally");
}

test("loadCredentials shows a pending region before refreshStore and clears it in finally", () => {
  const b = body(read("credentials.js"), "loadCredentials");
  const start = b.indexOf('pendingRegion(document.getElementById("creds-body"), "Loading credentials…")');
  assert.ok(start >= 0, "pendingRegion on #creds-body");
  assert.ok(start < b.indexOf("refreshStore()"), "started before refreshStore");
  assert.match(finallyBlock(b, start), /done\(\)/);
  assert.ok(b.indexOf("renderCredentials(view)") > start, "still renders after the load");
});

test("ftRenderDir shows a pending region around the list call and clears it before appending", () => {
  const b = body(read("filetree.js"), "ftRenderDir");
  const start = b.indexOf('pendingRegion(container, "Loading…")');
  assert.ok(start >= 0, "pendingRegion on the container");
  assert.ok(start < b.indexOf("/api/fs/list"), "started before the list call");
  const fin = finallyBlock(b, start);
  assert.match(fin, /done\(\)/);
  // The error row is appended after the line is gone, not before.
  assert.ok(b.indexOf(fin) < b.indexOf('"ft-err"'), "done() runs before the error row");
});

test("ftLoadRoot shows its pending line in the live tree, not the off-DOM box", () => {
  const b = body(read("filetree.js"), "ftLoadRoot");
  const start = b.indexOf('pendingRegion(ftTreeEl, "Loading…")');
  assert.ok(start >= 0, "pendingRegion on ftTreeEl");
  assert.match(finallyBlock(b, start), /done\(\)/);
});

test("restartSession: a trigger gets withPending, no trigger gets a toast cleared in finally", () => {
  const b = body(read("app.js"), "restartSession");
  assert.match(read("app.js"), /async function restartSession\(s, trigger\)/);
  assert.match(b, /withPending\(trigger, "Restarting…"/);
  const start = b.indexOf('pendingToast("Restarting " + (s.name || s.id) + "…")');
  assert.ok(start >= 0, "toast for the trigger-less path");
  assert.match(finallyBlock(b, start), /done\(\)/);
});

test("spawnShellIn: a trigger gets withPending, no trigger gets a toast over the shell call only", () => {
  const src = read("app.js");
  assert.match(src, /async function spawnShellIn\(cell, placement = "below", trigger, label = "Starting shell…"\)/);
  assert.match(body(src, "spawnShellIn"), /withPending\(trigger, label,/);
  const run = body(src, "spawnShellRun");
  const start = run.indexOf('pendingToast("Starting shell…")');
  assert.ok(start >= 0, "toast helper");
  assert.ok(start > run.indexOf("openSpawnDialog"), "after the form fallback branch");
  assert.ok(start < run.indexOf('"/shell"'), "started before the shell call");
  const fin = finallyBlock(run, start);
  assert.match(fin, /done\(\)/);
  // The toast covers the one call: it is cleared before refreshSessions.
  assert.ok(run.indexOf(fin) < run.indexOf("await refreshSessions()"));
});

test("killSession: a toast covers the DELETE and becomes its result in finally", () => {
  const src = read("app.js");
  const b = body(src, "killSession");
  const start = b.indexOf('pendingToast("Ending " + ');
  assert.ok(start >= 0, "toast helper with an Ending… label");
  assert.ok(start < b.indexOf('method: "DELETE"'), "started before the DELETE");
  // The 300ms clock starts at the click, not after the row re-render.
  assert.ok(start < b.indexOf("await refreshSessions()"), "started before the first refreshSessions");
  assert.ok(b.indexOf("lastSessions") < start, "name lookup precedes the toast");
  assert.ok(b.indexOf("killing.add(id)") < start, "after the early return and killing.add");
  // The first refresh sits inside the try, so a throw still reaches finally.
  const tryAt = b.indexOf("try {", start);
  assert.ok(tryAt >= 0 && tryAt < b.indexOf("await refreshSessions()"), "refresh inside try");
  const fin = finallyBlock(b, start);
  assert.match(fin, /done\(result\)/);
  // The pending toast turns into the outcome (#171 F64): the failure is the
  // result handed to done(), not a second toast that done() could hide.
  assert.match(b, /result = \{ msg: "End failed: " \+ e\.message, opts: \{ error: true, human: f\.text, detail: f\.detail \} \}/);
  assert.ok(b.indexOf('"End failed: "') < b.indexOf(fin), "the failure result is set before done() runs");
  assert.doesNotMatch(b, /showToast\("End failed/, "no separate error toast");
});

test("buildReplyComposer: the Send button wears Sending… while the POST runs; the outcome is the line under the field, not a toast (F65)", () => {
  const src = read("app.js");
  const b = body(src, "buildReplyComposer");
  const start = b.indexOf('withPending(send, "Sending…"');
  assert.ok(start >= 0, "withPending on the Send button");
  const call = b.slice(start, b.indexOf("if (ok)", start));
  assert.match(call, /sendReplyFor\(s, text, [^\n]*\{ quiet: true \}\)/, "the desktop send asks for no Sent toast");
  // pendingSends is latched before and cleared in the finally, as before.
  assert.ok(b.indexOf("pendingSends.add(s.id)") < start);
  assert.match(finallyBlock(b, start), /pendingSends\.delete\(s\.id\)/);
  // The phone's senders keep the toast: only the composer opts out.
  assert.match(body(src, "sendReplyFor"), /if \(!\(opts && opts\.quiet\)\) showToast\("Sent"\)/);
  assert.match(src, /sendReplyFor\(s, digit\)/, "the phone card's quick replies call it with no options");
  assert.match(src, /sendReplyFor\(s, text\)\.then/, "the phone's reply sheet too");
});

test("trigger buttons hand themselves to the action instead of a disabled/finally guard", () => {
  const term = read("terminal-tab.js");
  assert.match(term, /restartSession\(\{ id: this\.id \}, rb\)/);
  assert.ok(!/rb\.disabled = (true|false)/.test(term), "no ad-hoc guard on the restart button");
  const tabs = read("tabs.js");
  // The icon-sized buttons (dock "+" in an overflow:hidden strip, flex:none
  // "+sh") pass a short label so they do not grow into a sentence; "+ Shell"
  // keeps the default "Starting shell…".
  assert.match(tabs, /spawnShellIn\(this, this\.dock \? this\.dock\.placement : "below", add, "…"\)/);
  assert.match(tabs, /spawnShellIn\(this, undefined, sh, "…"\)/);
  assert.match(tabs, /spawnShellIn\(this, this\.dock \? this\.dock\.placement : "below", sh\)/);
  assert.ok(!/(add|sh)\.disabled = (true|false)/.test(tabs), "no ad-hoc guards on the + Shell buttons");
});

test("the tree's pending line takes the tree font and indents like a child row", () => {
  const css = read("app.css");
  assert.match(css, /#filetree \.pending-line\s*\{[^}]*font-size:\s*inherit/);
  assert.match(css, /#filetree \.pending-line\s*\{[^}]*--ft-indent/);
  assert.match(body(read("filetree.js"), "ftRenderDir"), /--ft-indent/);
});

test("anLoad: on the desktop page a pending region replaces the blanking Loading… (cleared in finally); the phone keeps its text", () => {
  const b = body(read("analytics.js"), "anLoad");
  const region = b.indexOf('pendingRegion(body, "Loading…")');
  assert.ok(region >= 0, "pendingRegion on the body");
  assert.ok(region < b.indexOf("api("), "the pending region starts before the first api( call");
  assert.match(b, /if \(anIsPage\(\)\) \{[^}]*pendingRegion\(body, "Loading…"\)[^}]*\}\s*else body\.replaceChildren\(anEmpty\("Loading…"\)\)/, "gated on the desktop page; the phone's text is as it was");
  assert.strictEqual(b.split('anEmpty("Loading…")').length - 1, 1, "the only Loading… text left is the phone's");
  assert.match(finallyBlock(b, region), /done\(\)/);
});

test("auPaintTable: the loading row holds a pendingLine, not Loading… text", () => {
  const b = body(read("auditpage.js"), "auPaintTable");
  assert.match(b, /pendingLine\("Loading…"\)/);
  assert.ok(!/auMessageRow\("Loading…"/.test(b), "no Loading… handed to auMessageRow");
  assert.ok(!/"Loading…"[^)]*"au-empty"/.test(b));
});

test("accEventsCard and actFilesCard / actEmptyText callers use pendingLine for the loading state", () => {
  const acc = body(read("accesstab.js"), "accEventsCard");
  assert.match(acc, /pendingLine\("Loading…"\)/);
  assert.ok(!/accEl\([^)]*"Loading…"/.test(acc), "no Loading… text handed to accEl");
  assert.ok(!/: "Loading…"/.test(acc), "no Loading… string left as the message");
  const actSrc = read("activitytab.js");
  const files = body(actSrc, "actFilesCard");
  assert.match(files, /pendingLine\("Loading…"\)/);
  assert.ok(!/actEl\([^)]*"Loading…"/.test(files), "no Loading… text handed to actEl");
  assert.ok(!/: "Loading…"/.test(files));
  // The table's empty text is a plain string for the empty states; loading is a line of its own.
  assert.ok(!/"Loading…"/.test(body(actSrc, "actEmptyText")), "actEmptyText no longer carries Loading…");
  assert.match(actSrc, /pendingLine\("Loading…"\)/);
});

test("the +sh chip is labelled for a screen reader (its own block, not the Shell button's)", () => {
  const src = read("tabs.js");
  const from = src.indexOf('className = "cell-sh"');
  assert.ok(from >= 0, "the chip is built in tabs.js");
  const to = src.indexOf("ctl.append(sh", from);
  assert.ok(to > from);
  assert.match(src.slice(from, to), /sh\.setAttribute\("aria-label", "New shell beside this session"\)/);
});
