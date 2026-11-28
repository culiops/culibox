// The desktop sidebar row's provider logo carries the state the dot used to (#377). deskLogoState and deskLogoLabel
// are derived from deskDot so the two cannot disagree; the words below are the dot's words.
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const d = require("../static/deskshell.js");
const { Node, Text } = require("./fakedom.js");
const { ICON_SRC } = require("./iconpage.js");

const app = fs.readFileSync(path.join(__dirname, "..", "static", "app.js"), "utf8");
// A function cut out of app.js (a classic script that cannot be required) by name, to its closing brace.
function fnSrc(src, name) {
  const m = new RegExp("(async )?function " + name + "\\s*\\(").exec(src);
  assert.ok(m, name + " not found");
  const open = src.indexOf("{", src.indexOf(")", m.index));
  let depth = 0;
  for (let i = open; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}" && --depth === 0) return src.slice(m.index, i + 1);
  }
  throw new Error("unbalanced braces in " + name);
}

test("deskLogoState + deskLogoLabel: every state of the row, with the words the dot uses today", () => {
  const rows = [
    [{ id: "a", activity: "working" }, undefined, "working", "working"],
    [{ id: "b", activity: "waiting", need: "ask", ask: "x" }, undefined, "waiting", "waiting for input"],
    [{ id: "c", activity: "working", need: "sso" }, undefined, "waiting", "AWS sign-in needed"],
    [{ id: "c2", activity: "working", need: "store_locked" }, undefined, "waiting", "Store locked"],
    [{ id: "d", activity: "waiting", need: "turn", claude: true, summary: "x" }, undefined, "muted", "your turn"],
    [{ id: "e", activity: "idle" }, undefined, "muted", "idle"],
    [{ id: "f", activity: "crashed", exited: true }, undefined, "crashed", "crashed"],
    [{ id: "g", activity: "done", exited: true }, undefined, "muted", "ended"],
    [{ id: "h", activity: "detached" }, undefined, "muted", "detached · reconnecting"],
    [{ id: "i" }, undefined, "muted", ""],
    [{ id: "a", activity: "working" }, { takenOver: true }, "working", "open in another tab"],
    // A finished turn with a background task running (Batch E): the neutral idle dot, so a muted logo.
    [{ id: "j", activity: "idle", need: "turn", background: true, claude: true }, undefined, "muted", "your turn · background task running"],
    [{ id: "j", activity: "idle", attention: "background" }, undefined, "muted", "your turn · background task running"],
  ];
  for (const [s, opts, state, word] of rows) {
    const dot = d.deskDot(s, opts);
    const where = JSON.stringify(s) + " " + JSON.stringify(opts);
    assert.equal(dot.title, word, "dot word " + where);
    assert.equal(d.deskLogoState(dot), state, "state " + where);
    const label = d.deskLogoLabel("Claude Code session", dot, false);
    const want = "Claude Code session" + (word ? " · " + word : "");
    assert.equal(label.aria, want, "aria " + where);
    assert.equal(label.title, label.aria, "title " + where);
  }
});

test("deskLogoLabel: a shell kind and the viewed-elsewhere text", () => {
  const dot = { cls: "dot working", title: "working" };
  assert.deepEqual(d.deskLogoLabel("bash shell", dot, false), { title: "bash shell · working", aria: "bash shell · working" });
  const v = d.deskLogoLabel("bash shell", dot, true);
  assert.equal(v.aria, "bash shell · working; someone is viewing this session elsewhere");
  assert.ok(v.title.startsWith("bash shell · working\n"));
  assert.ok(v.title.endsWith("Opening it here disconnects them."));
  assert.equal(d.deskLogoLabel("Claude Code session", { cls: "dot idle", title: "" }, true).aria,
    "Claude Code session; someone is viewing this session elsewhere");
});

test("deskLogoState + deskLogoLabel: the viewed-elsewhere strings are the shared constants", () => {
  const v = d.deskLogoLabel("x", null, true);
  assert.equal(v.aria, "x" + d.DESK_VIEWED_ARIA);
  assert.equal(v.title, "x\n" + d.DESK_VIEWED_TITLE);
});

test("deskLogoState: an unknown or future dot is muted and never throws (default branch)", () => {
  for (const dot of [null, undefined, {}, { cls: "dot nonsense", title: "" }, { cls: "dot background", title: "your turn · background task running" }]) {
    assert.equal(d.deskLogoState(dot), "muted");
  }
  // Class tokens, not substrings: a class that merely contains a state word is not that state.
  assert.equal(d.deskLogoState({ cls: "dot notworking", title: "" }), "muted");
  assert.deepEqual(d.deskLogoLabel("x", null, false), { title: "x", aria: "x" });
});

// ---- Task 3: the row wiring -------------------------------------------------------------------------------------
function makeDoc() {
  const doc = {};
  doc.createElement = (t) => new Node(t, doc);
  doc.createElementNS = (ns, t) => doc.createElement(t);
  doc.createTextNode = (t) => new Text(t);
  return doc;
}
// deskKindEl runs the page's real icon scripts, deskshell.js's deskRowKind and the two logo functions.
function kindCtx(profiles) {
  const ctx = vm.createContext({
    document: makeDoc(), String, profiles, deskRowKind: d.deskRowKind,
    deskLogoState: d.deskLogoState, deskLogoLabel: d.deskLogoLabel,
  });
  vm.runInContext(ICON_SRC + "\n" + fnSrc(app, "deskKindEl") + "\nglobalThis.deskKindEl = deskKindEl;", ctx);
  return ctx;
}
const CLAUDE = { agent: "gone", claude: true };
const SHELL = { agent: "sh" };
const PROFILES = [{ name: "sh", bin: "/usr/bin/bash" }];

test("deskKindEl with a dot: classes, label and role", () => {
  const ctx = kindCtx(PROFILES);
  const dot = (cls, title) => ({ cls, title });
  const cases = [
    [CLAUDE, dot("dot working", "working"), "ak ak-claude ak-working", "Claude Code session \u00b7 working"],
    [SHELL, dot("dot working", "working"), "ak ak-shell ak-working", "bash shell \u00b7 working"],
    [CLAUDE, dot("dot waiting", "waiting for input"), "ak ak-claude ak-waiting", "Claude Code session \u00b7 waiting for input"],
    [CLAUDE, dot("dot idle", "your turn"), "ak ak-claude ak-muted", "Claude Code session \u00b7 your turn"],
    [CLAUDE, dot("dot crashed", "crashed"), "ak ak-claude ak-crashed", "Claude Code session \u00b7 crashed"],
    [CLAUDE, dot("dot done", "ended"), "ak ak-claude ak-muted", "Claude Code session \u00b7 ended"],
    [CLAUDE, dot("dot unknown", ""), "ak ak-claude ak-muted", "Claude Code session"],
  ];
  for (const [s, dt, cls, label] of cases) {
    const el = ctx.deskKindEl(s, { dot: dt, watching: false, viewed: false });
    assert.equal(el.className, cls);
    assert.equal(el.title, label);
    assert.equal(el.getAttribute("aria-label"), label);
    assert.equal(el.getAttribute("role"), "img");
  }
  // Viewed from another browser: the ring class and the long tooltip.
  const w = ctx.deskKindEl(CLAUDE, { dot: dot("dot working", "working"), watching: true, viewed: true });
  assert.equal(w.className, "ak ak-claude ak-working ak-watching");
  assert.equal(w.title, "Claude Code session \u00b7 working\n" + d.DESK_VIEWED_TITLE);
  assert.equal(w.getAttribute("aria-label"), "Claude Code session \u00b7 working" + d.DESK_VIEWED_ARIA);
  // Taken over by another tab of this browser: the ring stays, the label is the plain connection word.
  const t = ctx.deskKindEl(CLAUDE, { dot: dot("dot working", "open in another tab"), watching: true, viewed: false });
  assert.equal(t.className, "ak ak-claude ak-working ak-watching");
  assert.equal(t.title, "Claude Code session \u00b7 open in another tab");
  assert.equal(t.getAttribute("aria-label"), t.title);
  // The glyph is still the 13px mark / terminal; no opts is exactly today's element.
  assert.equal(ctx.deskKindEl(CLAUDE, { dot: dot("dot idle", ""), watching: false, viewed: false })
    .querySelector('svg[data-icon="si:claude"]').attrs.width, "13");
  assert.equal(ctx.deskKindEl(SHELL, { dot: dot("dot idle", ""), watching: false, viewed: false })
    .querySelector('svg[data-icon="terminal"]').attrs.width, "13");
  for (const o of [undefined, {}]) {
    const plain = ctx.deskKindEl(CLAUDE, o);
    assert.equal(plain.className, "ak");
    assert.equal(plain.title, "Claude Code session");
    assert.equal(plain.getAttribute("role"), null);
    assert.equal(plain.getAttribute("aria-label"), null);
  }
  assert.equal(ctx.deskKindEl({ agent: "gone", claude: false }, { dot: dot("dot working", "working") }), null, "no kind, no logo");
});

test("renderSession wiring: the logo carries the state, the dot is built and appended only when there is no logo", () => {
  const rs = fnSrc(app, "renderSession");
  assert.equal(rs.split("deskKindEl(").length - 1, 1, "deskKindEl( appears once (no comment says it)");
  assert.match(rs, /const ak = compact \? deskKindEl\(s, \{ dot: act, watching: elsewhere, viewed \}\) : null;/);
  // The dot block is behind the logo decision; a row with no logo keeps its dot, so a row never loses its state.
  assert.match(rs, /if \(!ak\) \{[\s\S]*const adot = [\s\S]*li\.appendChild\(adot\);\s*\}/);
  const at = rs.indexOf("const ak =");
  assert.ok(at > rs.indexOf("const viewed ="), "ak needs viewed");
  assert.ok(at > rs.indexOf("const act ="), "ak needs act");
  assert.ok(at < rs.indexOf("li.appendChild(adot)"), "ak is declared before the dot decision");
  assert.ok(at < rs.indexOf("sname.appendChild(ak)") && rs.split("const ak =").length === 2, "one declaration");
  // The phone: ak is null there, so the dot is built from sessionDot and appended as before.
  assert.match(rs, /const act = compact \? deskDot\(s, \{ takenOver \}\) : sessionDot\(s\);/);
  // The nested arrow no longer depends on the dot.
  assert.match(rs, /li\.insertBefore\(arrow, li\.firstChild\)/);
  // The viewer sentences come from the shared constants, not literals.
  assert.ok(!/someone is viewing this session/i.test(rs), "no literal viewer sentence in renderSession");
  assert.match(rs, /DESK_VIEWED_ARIA/);
  assert.match(rs, /DESK_VIEWED_TITLE/);
});

test("the fallback dot's viewer words are exactly what they were", () => {
  const rs = fnSrc(app, "renderSession");
  const block = rs.slice(rs.indexOf("const viewedAria"), rs.indexOf("if (label)"));
  const run = (actTitle) => {
    const ctx = vm.createContext({ DESK_VIEWED_ARIA: d.DESK_VIEWED_ARIA, act: { title: actTitle }, viewed: true });
    vm.runInContext(block + "\nglobalThis.label = label;", ctx);
    return ctx.label;
  };
  assert.equal(run("working"), "working; someone is viewing this session elsewhere");
  assert.equal(run(""), "Someone is viewing this session elsewhere");
});

test("an elevated row keeps its signal without the dot: the red write chip", () => {
  const future = new Date(Date.now() + 20 * 60000).toISOString();
  const chip = d.rowChip({ id: "x", aws: { elevated_until: future }, runtime: "box" }, Date.now(), true);
  assert.equal(chip.tone, "write");
  // The pane header keeps its ring (tabs.js); pane-header.test.js covers it.
  assert.match(fs.readFileSync(path.join(__dirname, "..", "static", "tabs.js"), "utf8"), /is-elevated/);
});
