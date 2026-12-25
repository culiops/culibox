"use strict";
// The desktop pane header as m1-1 / m1-2 draw it (#172 Task 3: F13 F14 F18 G6): the meta
// `haiku-4.5 · ctx 35% · $3.12`, Files as a toggle after the view tabs, "Open terminal" a
// small secondary button. tabs.js and app.js are classic scripts that cannot be required,
// so renderHeader / paintDrawerTabs / stripOpenButton are cut out by name and run in vm
// against a tiny DOM, with the real pure scripts (deskshell, usage, analytics) beside them.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");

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
// The Cell class's renderHeader() method, as a function taking `this`.
function methodSrc(src, name) {
  const start = src.indexOf("  " + name + "() {");
  assert.ok(start >= 0, name + " not found");
  const end = src.indexOf("\n  }\n", start);
  return "(function " + src.slice(start, end + 4).trim().replace(/^\w+\(\)/, "()") + ")";
}

// A DOM node reduced to what the cut-out code touches.
function el(tag) {
  const e = {
    tag, children: [], attrs: {}, dataset: {}, title: "", hidden: false, onclick: null, _cls: "",
    get className() { return e._cls; },
    set className(v) { e._cls = v; },
    classList: {
      contains: (c) => e._cls.split(/\s+/).includes(c),
      add: (c) => { if (!e.classList.contains(c)) e._cls = (e._cls + " " + c).trim(); },
      toggle: (c, on) => {
        const has = e.classList.contains(c);
        const want = on === undefined ? !has : !!on;
        if (want && !has) e._cls = (e._cls + " " + c).trim();
        if (!want && has) e._cls = e._cls.split(/\s+/).filter((x) => x !== c).join(" ");
      },
    },
    append(...kids) { for (const k of kids) e.children.push(typeof k === "string" ? { tag: "#text", textContent: k, children: [], attrs: {}, classList: { contains: () => false } } : k); },
    appendChild(k) { e.children.push(k); return k; },
    replaceChildren(...kids) { e.children = []; e.append(...kids); },
    setAttribute(k, v) { e.attrs[k] = String(v); },
    getAttribute(k) { return k in e.attrs ? e.attrs[k] : null; },
    get textContent() { return e.children.map((k) => k.textContent).join(""); },
    set textContent(v) { e.children = []; if (v !== "") e.append(String(v)); },
    all() { return e.children.flatMap((k) => (k.all ? [k, ...k.all()] : [k])); },
    // Only the selectors the cut-out code uses: a single `.class`, and `[data-k]`.
    querySelector(sel) {
      assert.match(sel, /^\.[\w-]+$/, "unexpected selector " + sel);
      return e.all().find((n) => n.classList && n.classList.contains(sel.slice(1))) || null;
    },
    querySelectorAll(sel) {
      assert.strictEqual(sel, "[data-k]", "unexpected selector " + sel);
      return e.all().filter((n) => n.dataset && n.dataset.k !== undefined);
    },
  };
  return e;
}
const svgIcon = () => { const s = el("svg"); s.setAttribute("aria-hidden", "true"); return s; };

const { iconStubs } = require("./iconpage.js");
const desk = require("../static/deskshell.js");
const usage = require("../static/usage.js");
require("../static/analytics.js");

const TAB_SRC = read("tabs.js");
const APP_SRC = read("app.js");

// calls that are the header's own bookkeeping (the meta observer and fit), not a press
const userCalls = (c) => !/^(ro\.|fitPaneMeta)/.test(c);

// A header for one cell. `opts`: usage, session, narrow, tabs (kinds), view, drawer, maximized.
function header(opts = {}) {
  const sess = opts.session === undefined ? { id: "s1", name: "agent-box", activity: "working", runtime: "box", cost_usd: 3.12 } : opts.session;
  const u = opts.usage === undefined ? { model: "claude-opus-5-5", effort: "high", pct: 35, contextTokens: 70000 } : opts.usage;
  const term = opts.files ? null : { kind: "terminal", id: "s1", name: "agent-box", usage: () => u, status: () => "connected", activity: () => "working" };
  const fileTab = { kind: "viewer", path: "/work/README.md", name: "README.md" };
  const active = term || fileTab;
  const calls = [];
  const cell = {
    tabs: opts.tabCount > 1 ? [active, { kind: "viewer", path: "/work/b.md", name: "b.md" }] : [active], activeTab: active, view: opts.view || "terminal", _narrow: !!opts.narrow, _hdrKey: "",
    bar: el("div"), activate() {}, setView() {}, toggleView(v) { calls.push("toggleView:" + v); }, dock: null,
    _dockShell: () => (opts.dock ? { id: "as1" } : null), syncHalf() {},
    _shells: () => ({ shells: [], off: [] }), _shEls: null, // no shell off screen: + Shell (the Shells form is shells-reopen.test.js's)
    _metaRo: { disconnect() { calls.push("ro.disconnect"); }, observe(n) { calls.push("ro.observe:" + n.className); } },
  };
  const ctx = vm.createContext({
    document: { createElement: el }, window: { shellProfile: "bash" }, Date, String, JSON, Math, Number, Array, Object,
    lastSessions: sess ? [sess] : [], boxRuntime: "runc", maximized: opts.maximized ? cell : null, focusedCell: cell, IS_MAC: false,
    ...iconStubs(svgIcon),
    shellsKey: () => "", paneHeaderModel: desk.paneHeaderModel, headerSyncKey: desk.headerSyncKey, headerDot: desk.headerDot,
    paneTabs: desk.paneTabs, paneFilesToggle: desk.paneFilesToggle, paneTabsClass: desk.paneTabsClass, paneTitle: desk.paneTitle,
    usageTitle: usage.usageTitle, tabIcon: () => svgIcon(), acctBadgeEl: () => null,
    cellTerminal: (c) => (c.activeTab && c.activeTab.kind === "terminal" ? c.activeTab : null),
    shortcutHint: (id, mac) => (id === "files.toggle" ? "Ctrl+Shift+E" : "Ctrl+Shift+`"),
    openPaneView: (sid, v) => calls.push("openPaneView:" + sid + ":" + v), closeDrawerFor() {}, setFocusedCell() {},
    headerDrawerPress: (c, kind, sid) => calls.push("drawerPress:" + kind + ":" + sid),
    halfOf: (c) => (c._dockShell() && opts.half) || null, maxKeyHint: () => " (Ctrl+Shift+Enter)",
    toggleMax: () => calls.push("toggleMax"), toggleHalf: (c, h) => calls.push("toggleHalf:" + h),
    svMenuRow: (c, sid) => (opts.saved ? { label: "Saved", sid } : null),
    spawnShellIn() {}, toggleSessionMenuAt: (e, s, items) => { calls.menu = items; }, removeCell() {}, openTabSwitcher() {},
    paintDrawerTabs: undefined, fitPaneMeta: (m) => calls.push("fitPaneMeta:" + m.className),
  });
  ctx.paintDrawerTabs = (c) => {
    // The real one, over the real bar: the drawer is open on s1 when opts.drawer.
    const run = vm.runInContext("(" + fnSrc(APP_SRC, "paintDrawerTabs") + ")", vm.createContext({
      cellTerminal: ctx.cellTerminal, drawerState: { open: opts.drawer ? "files" : null, sessionId: "s1" }, focusedCell: cell,
    }));
    run(c);
  };
  vm.runInContext("globalThis.renderHeader = " + methodSrc(TAB_SRC, "renderHeader"), ctx);
  ctx.renderHeader.call(cell);
  const all = cell.bar.all();
  const byClass = (c) => all.filter((n) => n.classList && n.classList.contains(c));
  return { cell, bar: cell.bar, all, byClass, calls, ctx };
}

test("a wide terminal pane's meta reads haiku-4.5 · effort high · ctx 35% · $3.12, in the kit's .ph-meta, in header order", () => {
  const h = header({ usage: { model: "claude-haiku-4-5-20251001", effort: "high", pct: 35, contextTokens: 70000 } });
  const [meta] = h.byClass("ph-meta");
  assert.ok(meta, "a .ph-meta wraps the three");
  assert.strictEqual(meta.textContent, "haiku-4.5 \u00B7 effort high \u00B7 ctx 35% \u00B7 $3.12");
  const main = h.bar.children[0];
  assert.deepStrictEqual(main.children.map((n) => n.classList.contains("ph-meta")).lastIndexOf(true), main.children.length - 1, "the meta is the last slot of the left column");
  const [model] = h.byClass("ph-model");
  assert.strictEqual(model.textContent, "haiku-4.5");
  assert.strictEqual(model.title, "claude-haiku-4-5-20251001 \u00B7 effort high", "the raw id leads the model's title, then the effort (this session has no cwd)");
  const [cost] = h.byClass("ph-cost");
  assert.strictEqual(cost.textContent, "$3.12");
  assert.ok(cost.title, "the cost keeps its explanatory title");
});

test("the meta carries effort and the working folder between the model and ctx: model · effort · folder · ctx · cost", () => {
  const h = header({ session: { id: "s1", name: "w448", activity: "working", runtime: "box", cost_usd: 1.2, cwd: "/elsewhere" }, usage: { model: "claude-opus-5-5", effort: "high", cwd: "/home/u/w448", pct: 34, contextTokens: 70000 } });
  const [meta] = h.byClass("ph-meta");
  assert.strictEqual(meta.textContent, "opus-5.5 \u00B7 effort high \u00B7 ~/w448 \u00B7 ctx 34% \u00B7 $1.20");
  assert.deepStrictEqual(meta.children.map((u) => u.className), ["ph-mi mi-model", "ph-mi mi-effort", "ph-mi mi-folder", "ph-mi mi-ctx", "ph-mi mi-cost"], "the wrap drops from the end: cost, ctx, folder, effort, then the model");
  assert.deepStrictEqual(meta.children.map((u) => u.children[0].classList.contains("ph-msep")), [false, true, true, true, true]);
  const [folder] = h.byClass("ph-folder");
  assert.strictEqual(folder.textContent, "~/w448");
  assert.strictEqual(folder.title, "/home/u/w448", "the hover title is the full path");
  assert.strictEqual(h.byClass("ph-effort")[0].textContent, "effort high");
  assert.strictEqual(h.byClass("ph-effort")[0].title, "effort high", "the capped unit keeps its full text in the title");
});

test("a missing effort or cwd leaves out only that unit, with no stray separator", () => {
  const noEffort = header({ usage: { model: "claude-opus-5-5", cwd: "/home/u/w448", pct: 34, contextTokens: 1 } });
  assert.strictEqual(noEffort.byClass("ph-meta")[0].textContent, "opus-5.5 \u00B7 ~/w448 \u00B7 ctx 34% \u00B7 $3.12");
  assert.strictEqual(noEffort.byClass("ph-effort").length, 0);
  const noCwd = header({ usage: { model: "claude-opus-5-5", effort: "high", pct: 34, contextTokens: 1 } });
  assert.strictEqual(noCwd.byClass("ph-meta")[0].textContent, "opus-5.5 \u00B7 effort high \u00B7 ctx 34% \u00B7 $3.12");
  assert.strictEqual(noCwd.byClass("ph-folder").length, 0);
});

test("a narrow pane shows no effort and no folder", () => {
  const h = header({ narrow: true, usage: { model: "claude-opus-5-5", effort: "high", cwd: "/home/u/w448", pct: 34, contextTokens: 1 } });
  assert.strictEqual(h.byClass("ph-effort").length + h.byClass("ph-folder").length, 0);
  assert.strictEqual(h.byClass("ph-meta").length, 0);
});

test("the ctx stays a button into Activity: text `ctx 35%`, a title starting `Context used`", () => {
  const h = header();
  const [ctx] = h.byClass("ph-ctx");
  assert.strictEqual(ctx.tag, "button");
  assert.strictEqual(ctx.textContent, "ctx 35%");
  assert.match(ctx.title, /^Context used 35%/);
  assert.match(ctx.title, /click for context by tool/);
  ctx.onclick({ stopPropagation() {} });
  assert.deepStrictEqual(h.calls.filter(userCalls), ["openPaneView:s1:activity"]);
});

// The meta gives way in the order cost, then ctx, then model (F14: the model label is the point, the cost goes
// first). The wrap places units in DOM order and drops the LAST first, so the DOM order is the priority:
// model, ctx, cost. A separator leads every unit but the first, so whatever is left never ends on a lone "·".
test("the meta units are in priority order (model, effort, ctx, cost) and each separator leads its unit", () => {
  const h = header({ usage: { model: "claude-haiku-4-5-20251001", effort: "high", pct: 35, contextTokens: 70000 } });
  const seps = h.all.filter((n) => n.classList && n.classList.contains("ph-msep"));
  assert.strictEqual(seps.length, 3);
  assert.ok(seps.every((n) => n.textContent === " · " && n.attrs["aria-hidden"] === "true"), "decoration, not text a reader hears");
  const [meta] = h.byClass("ph-meta");
  assert.deepStrictEqual(meta.children.map((u) => u.className), ["ph-mi mi-model", "ph-mi mi-effort", "ph-mi mi-ctx", "ph-mi mi-cost"], "the last unit is the first to give way: cost");
  assert.deepStrictEqual(meta.children.map((u) => u.children[0].classList.contains("ph-msep")), [false, true, true, true], "a separator leads every unit but the first");
  assert.deepStrictEqual(meta.children.map((u) => u.children[u.children.length - 1].className), ["ph-model", "ph-effort", "ph-ctx", "ph-cost"], "the value is the unit's last child: no trailing separator to dangle");
  assert.strictEqual(meta.textContent, "haiku-4.5 \u00B7 effort high \u00B7 ctx 35% \u00B7 $3.12");
  // Dropping from the end leaves a clean line at every step.
  const text = (n) => meta.children.slice(0, n).map((u) => u.textContent).join("");
  assert.deepStrictEqual([4, 3, 2, 1].map(text), ["haiku-4.5 \u00B7 effort high \u00B7 ctx 35% \u00B7 $3.12", "haiku-4.5 \u00B7 effort high \u00B7 ctx 35%", "haiku-4.5 \u00B7 effort high", "haiku-4.5"]);
});

test("no usage and no cost: no meta slot at all; a lone cost keeps no stray separator", () => {
  const none = header({ usage: null, session: { id: "s1", name: "x", activity: "working", runtime: "box" } });
  assert.strictEqual(none.byClass("ph-meta").length, 0);
  const costOnly = header({ usage: null });
  assert.strictEqual(costOnly.byClass("ph-meta")[0].textContent, "$3.12");
  assert.strictEqual(costOnly.all.filter((n) => n.classList && n.classList.contains("ph-msep")).length, 0);
});

test("a narrow pane is dot, name and ONE chip: no meta, no model, no ctx, no cost", () => {
  const h = header({ narrow: true });
  assert.strictEqual(h.byClass("ph-meta").length, 0);
  assert.strictEqual(h.byClass("ph-model").length + h.byClass("ph-ctx").length + h.byClass("ph-cost").length, 0);
  assert.strictEqual(h.byClass("ph-chip").length, 1);
  assert.strictEqual(h.byClass("ph-name").length, 1);
  assert.strictEqual(h.byClass("ph-dot").length, 1);
});

// G4-D1 (M6.4): the header's dot is `dot dot-run is-elevated` while the session has a live write window: the kit's red
// ring (desktop.css .dot.is-elevated), the same class the sidebar row's dot takes. The phone's header is never built here.
const live = (min) => new Date(Date.now() + min * 60000 + 30000).toISOString();
const elevatedSession = (until) => ({
  id: "s1", name: "agent-box", activity: "working", runtime: "box", cost_usd: 3.12,
  aws_connections: [{ name: "culipulse-prod", label: "culipulse-prod", account_id: "111122223333", role_arn: "arn:aws:iam::111122223333:role/agent-ops-read", elevated_until: until }],
});

test("the header dot wears is-elevated while the session has a live write window, beside the write chip, and not otherwise (G4-D1)", () => {
  const on = header({ session: elevatedSession(live(23)) });
  const [dot] = on.byClass("ph-dot");
  assert.ok(dot, "the header has its dot");
  assert.deepStrictEqual(dot.className.split(/\s+/).filter((c) => c !== "dot" && c !== "working").sort(), ["is-elevated", "ph-dot"], "the activity classes stay, ph-dot stays, the ring class is added");
  assert.ok(on.byClass("ph-chip").some((c) => c.classList.contains("write")), "the write chip is up too");
  const off = header();
  assert.ok(!off.byClass("ph-dot")[0].classList.contains("is-elevated"), "no window, no ring");
  assert.ok(!header({ session: elevatedSession(new Date(Date.now() - 60000).toISOString()) }).byClass("ph-dot")[0].classList.contains("is-elevated"), "a lapsed window the list still carries: no ring");
  assert.ok(header({ session: elevatedSession(live(23)), narrow: true }).byClass("ph-dot")[0].classList.contains("is-elevated"), "a narrow header too");
  assert.strictEqual(header({ files: true }).byClass("ph-dot").length, 0, "a pane of files has no dot to ring");
});

test("the header is rebuilt when the window opens or closes, so the ring follows it (the sync key moves)", () => {
  const key = (session) => header({ session }).cell._hdrKey;
  assert.notStrictEqual(key(elevatedSession(live(23))), key(elevatedSession(undefined)), "opened");
  assert.notStrictEqual(key(elevatedSession(live(23))), key(elevatedSession(new Date(Date.now() - 60000).toISOString())), "closed");
});

test("a terminal pane's tabs are Terminal, Activity, Access; Files is a button after the separator, before + Shell", () => {
  const h = header();
  const tabs = h.byClass("ph-tab");
  assert.deepStrictEqual(tabs.map((b) => b.textContent), ["Terminal", "Activity", "Access"]);
  const side = h.bar.children[1];
  const order = side.children.map((n) => n.classList.contains("ph-tabs") ? "tabs" : n.classList.contains("ph-sep") ? "sep" : n.classList.contains("ph-files") ? "files" : n.classList.contains("ph-shell") ? "shell" : n.classList.contains("ph-ics") ? "ics" : "?");
  assert.deepStrictEqual(order, ["tabs", "sep", "files", "shell", "ics"]);
  const [files] = h.byClass("ph-files");
  assert.strictEqual(files.tag, "button");
  assert.strictEqual(files.className, "btn btn-ghost btn-sm ph-files");
  assert.strictEqual(files.title, "Files dock (Ctrl+Shift+E)");
  assert.strictEqual(files.attrs["aria-label"], "Files");
  assert.strictEqual(files.attrs["aria-pressed"], "false");
  assert.strictEqual(files.dataset.k, "files");
  assert.deepStrictEqual(files.children.map((n) => n.className), ["ph-ico", "ph-lbl"], "icon and word both kept: the narrow rule picks");
  assert.strictEqual(files.textContent, "Files");
  files.onclick({ stopPropagation() {} });
  assert.deepStrictEqual(h.calls.filter(userCalls), ["drawerPress:files:s1"]);
});

test("with the Files drawer open exactly ONE tab looks selected, and Files is the pressed button", () => {
  const h = header({ drawer: true });
  const selected = h.byClass("ph-tab").filter((b) => b.classList.contains("on"));
  assert.strictEqual(selected.length, 1);
  assert.strictEqual(selected[0].textContent, "Terminal");
  const [files] = h.byClass("ph-files");
  assert.strictEqual(files.attrs["aria-pressed"], "true");
  assert.ok(!files.classList.contains("ph-tab"), "Files is not a tab: no tab look on it");
  assert.ok(!files.classList.contains("open"), "and no second selected class");
  const closed = header({ drawer: false });
  assert.strictEqual(closed.byClass("ph-files")[0].attrs["aria-pressed"], "false");
});

test("Activity open and the drawer open: still one selected tab (Activity), Files pressed beside it", () => {
  const h = header({ drawer: true, view: "activity" });
  const selected = h.byClass("ph-tab").filter((b) => b.classList.contains("on"));
  assert.deepStrictEqual(selected.map((b) => b.textContent), ["Activity"]);
  assert.strictEqual(h.byClass("ph-files")[0].attrs["aria-pressed"], "true");
});

test("a pane of files is unchanged: Files alone as its one tab, no toggle button, no meta", () => {
  const h = header({ files: true, session: null, usage: null });
  const tabs = h.byClass("ph-tab");
  assert.deepStrictEqual(tabs.map((b) => b.textContent), ["Files"]);
  assert.strictEqual(tabs[0].dataset.k, "files");
  assert.strictEqual(h.byClass("ph-tabs")[0].className, "ph-tabs one");
  assert.strictEqual(h.byClass("ph-files").length, 0);
  assert.strictEqual(h.byClass("ph-meta").length, 0);
  const open = header({ files: true, session: null, usage: null, drawer: false });
  assert.strictEqual(open.byClass("ph-tab")[0].attrs["aria-pressed"], "false");
});

test("paintDrawerTabs sets aria-pressed on the Files control and nothing else, tab or toggle", () => {
  const run = (drawer) => {
    const cell = { bar: el("div") };
    const tab = el("button"); tab.className = "ph-tab"; tab.dataset.k = "files";
    const tog = el("button"); tog.className = "btn btn-ghost btn-sm ph-files"; tog.dataset.k = "files";
    const view = el("button"); view.className = "ph-tab on"; view.dataset.v = "activity"; view.setAttribute("aria-pressed", "true");
    cell.bar.append(tab, tog, view);
    const ctx = vm.createContext({ cellTerminal: () => ({ id: "s1" }), drawerState: drawer, focusedCell: cell });
    vm.runInContext("globalThis.p = " + fnSrc(APP_SRC, "paintDrawerTabs"), ctx);
    ctx.p(cell);
    return { tab, tog, view };
  };
  const open = run({ open: "files", sessionId: "s1" });
  assert.strictEqual(open.tab.attrs["aria-pressed"], "true");
  assert.strictEqual(open.tog.attrs["aria-pressed"], "true");
  assert.strictEqual(open.view.attrs["aria-pressed"], "true", "a view tab is untouched");
  assert.ok(!open.tab.classList.contains("open") && !open.tog.classList.contains("open"), "no .open class: the pressed state is aria-pressed");
  const closed = run({ open: null, sessionId: "s1" });
  assert.strictEqual(closed.tog.attrs["aria-pressed"], "false");
  const other = run({ open: "files", sessionId: "s2" });
  assert.strictEqual(other.tog.attrs["aria-pressed"], "false", "the drawer is open on another session's pane");
});

test("the ask strip's Open terminal is a small secondary button, as drawn", () => {
  const calls = [];
  const ctx = vm.createContext({ document: { createElement: el }, closeDrawerFor: (id) => calls.push("close:" + id), openTerminal: (id, n, o) => calls.push("open:" + id + ":" + n + ":" + !!(o && o.agent)) });
  vm.runInContext("globalThis.f = " + fnSrc(APP_SRC, "stripOpenButton"), ctx);
  const b = ctx.f({ id: "s1", name: "agent-box" });
  assert.strictEqual(b.className, "btn btn-sm");
  assert.strictEqual(b.textContent, "Open terminal");
  assert.strictEqual(b.type, "button");
  b.onclick();
  assert.deepStrictEqual(calls, ["close:s1", "open:s1:agent-box:true"], "the agent that asks, not what was left in front of it");
});

test("the header's Terminal, pressed on a pane that shows a file, brings the agent, not what was left in front of it", () => {
  const h = header();
  const file = { kind: "viewer", path: "/work/b.md", name: "b.md" };
  const got = [];
  Object.assign(h.cell, { activeTab: file, activate: (t, o) => got.push([t.id, !!(o && o.agent)]) });
  h.byClass("ph-tab")[0].onclick({ stopPropagation() {} });
  assert.deepStrictEqual(got, [["s1", true]]);
});

test("+ Shell is the kit's ghost button, not a bespoke one, and keeps its hooks", () => {
  const h = header();
  const [sh] = h.byClass("ph-shell");
  assert.strictEqual(sh.className, "btn btn-ghost btn-sm ph-shell");
  assert.strictEqual(sh.textContent, "+ Shell");
  assert.match(sh.title, /^New shell for this session/);
  assert.strictEqual(sh.hidden, false);
  const none = header({ files: true, session: null, usage: null });
  assert.strictEqual(none.byClass("ph-shell")[0].className, "btn btn-ghost btn-sm ph-shell", "a pane of files too");
});

// A unit the wrap pushed off the first line is clipped; fitPaneMeta marks it .mi-off (visibility:
// hidden: out of the tab order and out of the accessibility tree). renderHeader runs it after every
// build and keeps ONE observer on the current meta, so a resize that moves a unit re-runs it.
test("renderHeader fits the meta after building it and observes it, replacing the old observation", () => {
  const h = header();
  const [meta] = h.byClass("ph-meta");
  assert.deepStrictEqual(h.calls.filter((c) => /^(ro|fitPaneMeta)/.test(c)), ["ro.disconnect", "ro.observe:ph-meta", "fitPaneMeta:ph-meta"]);
  assert.ok(meta.children.every((u) => !u.classList.contains("mi-off")), "built visible; the fit decides");
  const narrow = header({ narrow: true });
  assert.deepStrictEqual(narrow.calls.filter((c) => /^(ro|fitPaneMeta)/.test(c)), ["ro.disconnect"], "no meta: the old observation is dropped, nothing new");
});

test("fitPaneMeta toggles .mi-off on the units the wrap left below the line, using metaUnitsOff", () => {
  const mk = (tops) => tops.map((t) => { const u = { top: t, classes: new Set(), getBoundingClientRect() { return { top: t, bottom: t + 16 }; } }; u.classList = { toggle: (c, on) => { if (on) u.classes.add(c); else u.classes.delete(c); } }; return u; });
  const ctx = vm.createContext({ metaUnitsOff: desk.metaUnitsOff, Array });
  vm.runInContext("globalThis.f = " + fnSrc(TAB_SRC, "fitPaneMeta"), ctx);
  const run = (tops, box) => {
    const units = mk(tops);
    ctx.f({ children: units, getBoundingClientRect: () => box });
    return units.map((u) => u.classes.has("mi-off"));
  };
  assert.deepStrictEqual(run([100, 100, 100], { top: 100, bottom: 116 }), [false, false, false]);
  assert.deepStrictEqual(run([100, 100, 116], { top: 100, bottom: 116 }), [false, false, true]);
  assert.deepStrictEqual(run([116, 116, 116], { top: 100, bottom: 116 }), [true, true, true]);
  assert.deepStrictEqual(run([0, 0, 0], { top: 0, bottom: 0 }), [false, false, false], "no layout: nothing hidden");
  // And back: a unit that fits again is shown again (the same units, re-fitted).
  const units = mk([100, 116, 132]);
  const meta = { children: units, getBoundingClientRect: () => ({ top: 100, bottom: 116 }) };
  ctx.f(meta);
  assert.deepStrictEqual(units.map((u) => u.classes.has("mi-off")), [false, true, true]);
  units.forEach((u, i) => { u.getBoundingClientRect = () => ({ top: 100, bottom: 116 }); });
  ctx.f(meta);
  assert.deepStrictEqual(units.map((u) => u.classes.has("mi-off")), [false, false, false]);
});

// tabIcon and dockIcon (tabs.js) are the vendored glyphs: ICON_PANE_TAB and ICON_DOCK_PLACE, drawn by uiIcon at 14px.
function iconWorld() {
  const { Node } = require("./fakedom.js");
  const doc = { createElement: (t) => new Node(t, doc), createElementNS: (_ns, t) => new Node(t, doc) };
  const ctx = vm.createContext({ document: doc, console });
  for (const f of ["icons.js", "iconmap.js", "svgicon.js"]) vm.runInContext(read(f), ctx, { filename: f });
  const tabs = read("tabs.js");
  vm.runInContext(fnSrc(tabs, "tabIcon") + "\n" + fnSrc(tabs, "dockIcon"), ctx);
  return ctx;
}

test("view tab glyphs", () => {
  const ctx = iconWorld();
  for (const [kind, name] of [["terminal", "square-terminal"], ["activity", "activity"], ["access", "shield"], ["files", "folder-tree"]]) {
    const svg = vm.runInContext("tabIcon(" + JSON.stringify(kind) + ")", ctx);
    assert.strictEqual(svg.getAttribute("data-icon"), name, kind);
    assert.strictEqual(svg.getAttribute("width"), "14", kind);
    assert.strictEqual(svg.getAttribute("aria-hidden"), "true", kind);
  }
  assert.strictEqual(vm.runInContext('tabIcon("constructor")', ctx).children.length, 0, "an unknown tab draws nothing");
});

test("dock placement glyphs", () => {
  const ctx = iconWorld();
  for (const [kind, name] of [["below", "panel-bottom"], ["right", "panel-right"], ["own", "square-stack"], ["hide", "x"], ["nope", "x"]]) {
    const svg = vm.runInContext("dockIcon(" + JSON.stringify(kind) + ")", ctx);
    assert.strictEqual(svg.getAttribute("data-icon"), name, kind);
    assert.strictEqual(svg.getAttribute("width"), "14", kind);
  }
});

// #168 S2: the header's own glyphs come from the vendored set (uiIcon, through iconmap.js), never from text, and the
// controls that are only a glyph keep their name in aria-label. The chip's glyph is declared by the model (deskshell.js).
const iconOf = (n) => (n && n.attrs ? n.attrs["data-icon"] : undefined);
const svgs = (n) => n.all().filter((k) => k.tag === "svg");

test("header glyphs", () => {
  const h = header({ tabCount: 2 });
  const [more] = h.byClass("ph-more");
  assert.deepStrictEqual(svgs(more).map((n) => [iconOf(n), n.attrs.width]), [["ellipsis", "14"]], "ph-more is the ellipsis, drawn, not the text ⋯");
  assert.strictEqual(more.textContent, "");
  const [max] = h.byClass("ph-max");
  assert.deepStrictEqual(svgs(max).map((n) => [iconOf(n), n.attrs.width]), [["maximize", "14"]]);
  assert.strictEqual(max.textContent, "");
  const [pinnedMax] = header({ maximized: true }).byClass("ph-max");
  assert.deepStrictEqual(svgs(pinnedMax).map(iconOf), ["minimize"], "pinned: the way back is minimize");
  assert.ok(pinnedMax.classList.contains("pin"));
  const [del] = h.byClass("ph-del");
  assert.deepStrictEqual(svgs(del).map((n) => [iconOf(n), n.attrs.width]), [["x", "14"]]);
  assert.strictEqual(del.textContent, "");
  // The switcher's count: a 12 px chevron-down, then ` · N` as text.
  const [cnt] = h.byClass("ph-cnt");
  assert.deepStrictEqual(svgs(cnt).map((n) => [iconOf(n), n.attrs.width]), [["chevron-down", "12"]]);
  assert.strictEqual(cnt.textContent, " · 2");
  assert.ok(!cnt.textContent.includes("▾"), "no text caret");
  assert.strictEqual(header().byClass("ph-cnt").length, 0, "one tab: no switcher");
  // + Shell: the wide header keeps its words; the plus is there for the narrow rule (CSS) to pick, like the tabs' icons.
  const [sh] = h.byClass("ph-shell");
  assert.strictEqual(sh.textContent, "+ Shell", "wide keeps the words");
  assert.deepStrictEqual(svgs(sh).map((n) => [iconOf(n), n.attrs.width, n.attrs.class.split(" ").includes("ph-sh-i")]), [["plus", "14", true]]);
  assert.strictEqual(sh.attrs["aria-label"], "Shell");
  // The narrow header (the JS verdict) draws the same controls the same way.
  const nar = header({ narrow: true, tabCount: 2 });
  assert.deepStrictEqual(svgs(nar.byClass("ph-more")[0]).map(iconOf), ["ellipsis"]);
  assert.deepStrictEqual(svgs(nar.byClass("ph-shell")[0]).map(iconOf), ["plus"]);
});

test("header chip draws its declared tier icon before the word, 11 px; the write and cloud chips draw none", () => {
  const chipOf = (session, narrow) => header({ session, narrow }).byClass("ph-chip");
  const one = (chip) => svgs(chip).map((n) => [iconOf(n), n.attrs.width]);
  const [host] = chipOf({ id: "s1", name: "a", activity: "idle", runtime: "host" });
  assert.deepStrictEqual(one(host), [["triangle-alert", "11"]]);
  assert.strictEqual(host.textContent, "host");
  assert.strictEqual(host.children[0].tag, "svg", "the glyph leads the word");
  assert.ok(host.classList.contains("host") && host.classList.contains("has-tier"));
  const [box] = chipOf({ id: "s1", name: "a", activity: "idle", runtime: "box" });
  assert.deepStrictEqual(one(box), [["box", "11"]]);
  const [clone] = chipOf({ id: "s1", name: "a", activity: "idle", runtime: "box", clone_of: "/r" });
  assert.deepStrictEqual(one(clone), [["copy", "11"]], "a clone draws the clone tier glyph");
  assert.deepStrictEqual(one(chipOf({ id: "s1", name: "a", activity: "idle", runtime: "host" }, true)[0]), [["triangle-alert", "11"]], "narrow keeps it");
  const soon = new Date(Date.now() + 30 * 60000).toISOString();
  const conn = { name: "a", label: "a", account_id: "1", role_arn: "arn:aws:iam::1:role/r" };
  const w = chipOf({ id: "s1", name: "a", activity: "idle", runtime: "box", aws_connections: [{ ...conn, elevated_until: soon }] });
  assert.deepStrictEqual(w.map((c) => c.classList.contains("write")), [false, true]);
  assert.deepStrictEqual(one(w[1]), [], "the write chip has no glyph");
  const r = chipOf({ id: "s1", name: "a", activity: "idle", runtime: "box", aws_connections: [conn] });
  assert.deepStrictEqual(r.map((c) => c.classList.contains("cloud")), [false, true]);
  assert.deepStrictEqual(one(r[1]), [], "the cloud chip has no glyph");
});

test("every icon-only control has an aria-label", () => {
  for (const opts of [{}, { narrow: true }, { maximized: true }, { tabCount: 2 }]) {
    const h = header(opts);
    for (const cls of ["ph-more", "ph-max", "ph-del", "ph-shell"]) {
      for (const b of h.byClass(cls)) {
        assert.ok(b.attrs["aria-label"] && b.attrs["aria-label"].trim(), cls + " names itself (" + JSON.stringify(opts) + ")");
      }
    }
  }
});

// Slice 1g: an Open session from an app run has no companion shell (the server refuses one with 409
// app_open), so no pane of it offers + Shell; every other pane is as it was.
test("+ Shell is hidden on a pane of an app_open session, and only there", () => {
  const open = header({ session: { id: "s1", name: "app - think", activity: "working", runtime: "box", app_open: true } });
  assert.strictEqual(open.byClass("ph-shell")[0].hidden, true, "an Open session's pane has no + Shell");
  const narrow = header({ narrow: true, session: { id: "s1", name: "app - think", activity: "working", runtime: "box", app_open: true } });
  assert.strictEqual(narrow.byClass("ph-shell")[0].hidden, true, "narrow too");
  assert.strictEqual(header().byClass("ph-shell")[0].hidden, false, "an ordinary session keeps it");
  const notTrue = header({ session: { id: "s1", name: "x", activity: "working", runtime: "box", app_open: "yes" } });
  assert.strictEqual(notTrue.byClass("ph-shell")[0].hidden, false, "only a real true marks the kind");
  assert.strictEqual(header({ files: true, session: null, usage: null }).byClass("ph-shell")[0].hidden, false, "a pane of files is not an Open session");
});

// The phone's strip keeps its own +sh button (renderBar); it holds to the same fact. renderBar is not cut out
// by this harness, so the rule is pinned in its source: the button's hidden flag reads the session's app_open.
test("the strip's +sh reads app_open of the pane's session", () => {
  const src = methodSrc(TAB_SRC, "renderBar");
  const at = src.indexOf('className = "cell-sh"');
  assert.ok(at > 0, "renderBar builds the +sh button");
  const rule = src.slice(at, src.indexOf("sh.onclick", at));
  assert.match(rule, /sh\.hidden = [^;]*app_open/, "hidden depends on app_open");
  assert.match(rule, /window\.shellProfile/, "and still on there being a shell template");
});

// --- maximize beside a dock (UI slice A) ---------------------------------------------------------------------------------

const maxOf = (h) => { const [b] = h.byClass("ph-max"); return b && { title: b.title, name: b.getAttribute("aria-label"), pin: b.classList.contains("pin"), stay: b.classList.contains("stay") }; };

test("one Maximize in the header: beside a visible dock it is the agent's half and always drawn, without one the whole pane", () => {
  const alone = header();
  assert.deepStrictEqual(maxOf(alone), { title: "Maximize (Ctrl+Shift+Enter)", name: "Maximize", pin: false, stay: false });
  alone.byClass("ph-max")[0].onclick({ stopPropagation() {} });
  assert.ok(alone.calls.includes("toggleMax"));
  const dock = header({ dock: true });
  assert.strictEqual(dock.byClass("ph-max").length, 1);
  assert.deepStrictEqual(maxOf(dock), { title: "Maximize (Ctrl+Shift+Enter)", name: "Maximize the agent", pin: false, stay: true });
  dock.byClass("ph-max")[0].onclick({ stopPropagation() {} });
  assert.ok(dock.calls.includes("toggleHalf:agent") && !dock.calls.includes("toggleMax"));
  const half = header({ dock: true, maximized: true, half: "agent" });
  assert.deepStrictEqual(maxOf(half), { title: "Restore (Ctrl+Shift+Enter)", name: "Show both halves", pin: true, stay: false });
});

const menuOf = (h) => { h.byClass("ph-more")[0].onclick({ stopPropagation() {}, preventDefault() {}, currentTarget: null }); return [...(h.calls.menu || [])].map((i) => i.label); };

test("a pane maximized as a whole keeps its way back in the menu once it has a dock; a narrow header has every one there", () => {
  assert.deepStrictEqual(menuOf(header({ dock: true, maximized: true })), ["Restore pane"]);
  assert.ok(header({ dock: true, maximized: true }).byClass("ph-more")[0].classList.contains("stay"));
  assert.deepStrictEqual(menuOf(header({ dock: true })), []);
  const last = "Close pane (the session keeps running)";
  assert.deepStrictEqual(menuOf(header({ narrow: true })), ["Maximize pane", last]);
  assert.deepStrictEqual(menuOf(header({ narrow: true, maximized: true })), ["Restore pane", last]);
  assert.deepStrictEqual(menuOf(header({ narrow: true, dock: true })), ["Maximize the agent", last]);
  assert.deepStrictEqual(menuOf(header({ narrow: true, dock: true, maximized: true })), ["Maximize the agent", "Restore pane", last]);
  assert.deepStrictEqual(menuOf(header({ narrow: true, dock: true, maximized: true, half: "agent" })), ["Show both halves", last]);
});

test("Saved is the last of the pane's own rows, in a group of its own, for the session as it is at the press", () => {
  assert.deepStrictEqual(menuOf(header({ saved: true })), ["Saved"]);
  assert.deepStrictEqual(menuOf(header({ saved: true, narrow: true })), ["Maximize pane", "Close pane (the session keeps running)", undefined, "Saved"]);
  const h = header({ saved: true });
  menuOf(h);
  assert.strictEqual(h.calls.menu.at(-1).sid, "s1");
  assert.deepStrictEqual(menuOf(header({ saved: true, narrow: true, files: true, session: null, usage: null })).includes("Saved"), false, "a pane of files has no session");
});
