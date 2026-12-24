"use strict";
// Saved items in a running session (static/savedmenu.js, palette.js): the panel under a pane's ⋯, and the palette's SAVED rows. The panel
// runs on svpage.js with app.js's own menu code; the palette runs on svrig.js, so a key pressed in it is followed to the bytes a
// terminal gets.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { rig, agent, shell, block, plain, src, fnSource, OFF } = require("./svrig.js");
const { svPage, IT, settle } = require("./svpage.js");

const REVIEW = IT("p1", { name: "Review", text: "Review my changes\nand say what is risky" });
const PLAN = IT("p2", { name: "Plan", project: "proj", text: "Run a plan." });
const NOTE = IT("p3", { name: "Note", project: "docs", text: "Write it down." });
const WORD = IT("p4", { name: "Go on", text: "continue", starts: false });
const FAR = IT("p5", { name: "Far word", project: "docs", text: "continue", starts: false });
const STATUS = IT("c1", { name: "Status", kind: "command", text: "git status -s", starts: false });
const FMT = IT("c2", { name: "Format", kind: "command", project: "proj", text: "terraform fmt", starts: false });
const ELSE = IT("c3", { name: "Else", kind: "command", project: "docs", text: "make", starts: false });
const LEFT = IT("g1", { name: "Left", project: "proj", gone: true });
const ITEMS = [REVIEW, PLAN, NOTE, WORD, FAR, STATUS, FMT, ELSE, LEFT];
const HOSTILE = '<img src=x onerror="alert(1)">';

// ---- the palette ------------------------------------------------------------------------------------------------

// svrig's panes (alpha: a, beta: b, the keyboard in beta) with the real palette.js, savedmenu.js and savedspawn.js; starting a session is
// recorded. o: svrig's, {items, profiles, width}.
function pal(o) {
  o = o || {};
  const r = rig(o);
  const { ctx, DNode } = r.p;
  if (o.width) ctx.window.innerWidth = o.width;
  DNode.prototype.scrollIntoView = () => {};
  DNode.prototype.prepend = function (n) { this.insertBefore(n, this.children[0] || null); };
  const mk = (id) => { const n = new DNode("div"); n.id = id; n.on = {}; n.addEventListener = (t, fn) => { n.on[t] = fn; }; r.p.els[id] = n; r.p.doc.body.appendChild(n); return n; };
  const [dlg, inp, list] = ["palette", "pal-input", "pal-list", "pal-empty", "pal-note", "pal-insert-hint"].map(mk);
  let back = null;
  Object.assign(dlg, { open: false,
    showModal() { back = r.p.doc.activeElement; dlg.open = true; r.dialogs = 1; r.p.doc.activeElement = inp; },
    close() { dlg.open = false; r.dialogs = 0; r.p.doc.activeElement = back; if (dlg.on.close) dlg.on.close(); } });
  inp.focus = () => { r.p.doc.activeElement = inp; };
  const starts = [], loads = [], runs = [];
  Object.assign(ctx, { IS_MAC: false, profilesLoaded: true, profiles: o.profiles || [{ name: "proj", accepts_prompt: true }, { name: "docs", accepts_prompt: true }, { name: "sh" }],
    AbortController, fetch: () => new Promise(() => {}), 
    svItems: o.items === undefined ? ITEMS : o.items, svLoad: () => new Promise((done) => { loads.push((items) => { if (items) ctx.svItems = items; done(items); }); }) });
  r.p.run(fnSource("spawnform.js", "promptFieldVisible"));
  for (const f of ["shortcuts.js", "pastmodel.js", "savedspawn.js", "savedmenu.js", "palette.js"]) r.p.run(src(f));
  ctx.bindShortcut = () => {};
  ctx.svStart = async (item, project) => { starts.push([item.name, project]); return true; };
  const other = (kind, label) => ({ kind, label, run: () => { runs.push(label); } });
  ctx.paletteSessions = () => [other("session", "review session")];
  ctx.paletteShells = () => [];
  ctx.paletteCommands = () => [other("view", "review command")];
  r.p.run("initPalette()");
  const lines = () => list.children.filter((li) => li.className.startsWith("pal-row"));
  const part = (li, c) => li.children.filter((n) => n.className === c).map((n) => n.textContent).join();
  Object.assign(r, { dlg, inp, list, starts, loads, runs,
    open: () => ctx.openPalette(),
    type: (q) => { inp.value = q; inp.on.input(); },
    find: (q) => { r.open(); r.type(q); return r; },
    heads: () => list.children.filter((li) => li.className === "pal-head").map((li) => li.textContent),
    all: () => lines().map((li) => [part(li, "pal-label"), part(li, "pal-hint")]),
    row: (name) => lines().find((li) => part(li, "pal-label") === name),
    hint: (name) => part(r.row(name), "pal-hint"),
    at: (name) => { ctx.palSelect(lines().indexOf(r.row(name))); },
    selected: () => { const it = r.p.run("palItems[palSel]"); return it ? it.label : null; },
    // A key as the browser gives it: the window's capture listeners, then the palette's field while it is open, else the terminal.
    key: async (e) => {
      const ev = Object.assign({ type: "keydown", key: "Enter", repeat: false, prevented: false }, e);
      ev.preventDefault = () => { ev.prevented = true; };
      if (!dlg.open) { r.event("keydown", ev); return ev; }
      let stopped = false;
      ev.stopImmediatePropagation = () => { stopped = true; };
      for (const l of r.lis.slice()) if (l.type === "keydown" && !stopped) l.fn(ev);
      if (!stopped) inp.on.keydown(ev);
      await settle();
      return ev;
    },
    svRows: (items, front) => plain(ctx.svPaletteRows(items, front, ctx.profiles)) });
  return r;
}
const say = (rows) => rows.map((x) => [x.label, x.hint]);

test("with an agent in front: its project's and all-projects prompts go into it, another project's starts there, a command goes to its shell", () => {
  const r = pal();
  assert.deepStrictEqual(say(r.svRows(ITEMS, agent("b", "beta"))), [
    ["Plan", "in beta"], ["Go on", "in beta"], ["Review", "in beta"], ["Note", "new session in docs"],
    ["Format", "shell of beta"], ["Status", "shell of beta"],
  ]);
});

test("with a shell in front: prompts that start a session, and its project's commands into that shell", () => {
  const r = pal({ shells: [shell("s1", "a")] });
  assert.deepStrictEqual(say(r.svRows(ITEMS, r.p.ctx.lastSessions.find((s) => s.id === "s1"))), [
    ["Plan", "new session in proj"], ["Review", "new session in proj"], ["Note", "new session in docs"],
    ["Format", "in shell 1"], ["Status", "in shell 1"],
  ]);
});

test("with nothing in front: prompts that start a session, and no command: there is no place for one", () => {
  const r = pal();
  assert.deepStrictEqual(say(r.svRows(ITEMS, null)), [["Review", "new session"], ["Note", "new session in docs"], ["Plan", "new session in proj"]]);
});

test("an agent that takes no prompt gets none typed; no command where no shell can be opened; a project that takes no first message says so", () => {
  const r = pal({ profiles: [{ name: "proj" }, { name: "docs", accepts_prompt: true }] });
  assert.deepStrictEqual(say(r.svRows([REVIEW, PLAN, NOTE], agent("b", "beta", { agent_prompt: false }))),
    [["Plan", "proj takes no first message"], ["Review", "new session"], ["Note", "new session in docs"]]);
  r.p.ctx.window.shellProfile = "";
  assert.deepStrictEqual(say(r.svRows([STATUS], agent("b", "beta"))), []);
  const s = pal({ shells: [shell("s1", "a")] });
  s.p.ctx.window.shellProfile = "";
  assert.deepStrictEqual(say(s.svRows([STATUS], agent("a", "alpha"))), [["Status", "shell of alpha"]], "one that runs takes it");
  assert.deepStrictEqual(say(s.svRows([STATUS], agent("a", "alpha", { app_open: true }))), [], "an app's Open session has no shell");
});

test("Enter on a prompt types it into the session the row names, once, and that Enter never reaches the terminal", async () => {
  const r = pal().find("review");
  r.at("Review");
  assert.strictEqual(r.hint("Review"), "in beta");
  const e = await r.key();
  assert.strictEqual(e.prevented, true);
  for (let i = 0; i < 5; i++) await r.key({ repeat: true });
  assert.deepStrictEqual(r.sent(), { b: block(REVIEW.text) }, "the held key sends nothing");
  assert.strictEqual(r.dlg.open, false);
  r.event("keyup", { key: "Enter" });
  await r.key();
  assert.deepStrictEqual(r.sent(), { b: block(REVIEW.text) + "\r" }, "the person's own Enter");
  assert.deepStrictEqual(r.starts, []);
});

test("Ctrl+Enter starts a new session in the same project instead; a one-word prompt cannot, and then it does nothing", async () => {
  const r = pal().find("e");
  r.at("Review");
  assert.strictEqual(r.p.els["pal-insert-hint"].textContent, "Ctrl+↵ start a new session");
  await r.key({ ctrlKey: true });
  assert.deepStrictEqual(r.starts, [["Review", "proj"]]);
  assert.deepStrictEqual(r.sent(), {});
  assert.strictEqual(r.dlg.open, false);
  for (const name of ["Go on", "Status"]) {
    const w = pal().find(name.toLowerCase());
    w.at(name);
    assert.strictEqual(w.p.els["pal-insert-hint"].textContent, "", name);
    const e = await w.key({ ctrlKey: true });
    assert.strictEqual(e.prevented, true);
    assert.deepStrictEqual([w.starts, w.sent(), w.posts, w.dlg.open], [[], {}, [], true], name);
  }
});

test("a prompt of another project starts there with Enter, and types nothing", async () => {
  const r = pal().find("note");
  await r.key();
  assert.deepStrictEqual([r.starts, r.sent()], [[["Note", "docs"]], {}]);
});

test("a command goes to the shell of the session in front", async () => {
  const r = pal({ shells: [shell("s1", "a")] });
  r.focusOn(r.ca);
  r.ca._noteDockFocus(r.ta.el); // a press in the agent's half
  r.find("status");
  assert.strictEqual(r.hint("Status"), "shell of alpha");
  await r.key();
  assert.deepStrictEqual(r.sent(), { s1: block(STATUS.text) });
});

test("a session that may not be typed into: the row says why, and neither Enter nor a click does anything", async () => {
  for (const [over, why] of [
    [{ activity: "working" }, "beta is working; wait until it finishes"],
    [{ activity: "waiting", need: "ask" }, "beta is waiting on you; answer it first"],
    [{ need: "sso" }, "beta needs you first; see its row"],
  ]) {
    const r = pal();
    r.set("b", over);
    r.find("review");
    r.at("Review");
    assert.strictEqual(r.hint("Review"), why);
    assert.strictEqual(r.row("Review").getAttribute("aria-disabled"), "true");
    await r.key();
    r.row("Review").onclick();
    await settle();
    assert.deepStrictEqual([r.sent(), r.dlg.open, r.msgs(), r.starts], [{}, true, [], []], why);
    await r.key({ ctrlKey: true });
    assert.deepStrictEqual(r.starts, [["Review", "proj"]], "a new session can still be started");
  }
});

test("what the row says is what happens: a session that changed under the open palette is said first, and typed into only on the next Enter", async () => {
  const r = pal().find("review");
  r.at("Review");
  r.set("b", { activity: "waiting", need: "ask" });
  await r.key();
  assert.deepStrictEqual([r.sent(), r.dlg.open, r.hint("Review"), r.selected()], [{}, true, "beta is waiting on you; answer it first", "Review"]);
  r.set("b", { activity: "idle", need: "" });
  await r.key();
  assert.deepStrictEqual([r.sent(), r.dlg.open, r.hint("Review")], [{}, true, "in beta"], "the target is shown before it is used");
  await r.key({ repeat: true });
  assert.deepStrictEqual(r.sent(), {}, "a held Enter is not the next one");
  await r.key({ isComposing: true });
  assert.deepStrictEqual(r.sent(), {}, "nor one that ends a composition");
  await r.key();
  assert.deepStrictEqual(r.sent(), { b: block(REVIEW.text) });
});

test("a command whose shell is busy: the row says so, Enter types nothing and offers Copy", async () => {
  const r = pal({ shells: [shell("s1", "a")] });
  r.focusOn(r.ca);
  r.tab("s1").shows(OFF);
  r.find("status");
  assert.strictEqual(r.hint("Status"), "shell 1 is running something; wait for its prompt");
  await r.key();
  for (let i = 0; i < 3; i++) await r.key({ repeat: true });
  assert.deepStrictEqual([r.sent(), r.posts, r.dlg.open], [{}, [], false]);
  assert.deepStrictEqual(r.msgs(), ["shell 1 is running something; wait for its prompt."]);
  r.toasts[0].opt.link.run();
  assert.deepStrictEqual(r.copied, [STATUS.text]);
});

test("the target is the session that was in front when the palette opened, also when another pane comes to the front meanwhile", async () => {
  const r = pal();
  r.open();
  r.p.focus(r.ca);
  r.type("review");
  r.at("Review");
  assert.strictEqual(r.hint("Review"), "in beta");
  await r.key();
  assert.deepStrictEqual(r.sent(), { b: block(REVIEW.text) });
  const s = pal();
  s.open();
  s.drop("b");
  s.type("review");
  s.at("Review");
  assert.strictEqual(s.hint("Review"), "That session is gone");
  await s.key();
  assert.deepStrictEqual([s.sent(), s.starts], [{}, []]);
});

test("SAVED comes after SESSIONS, only for a typed query; a name counts before a first line, and only the letters as typed", () => {
  const r = pal({ items: [IT("x", { name: "Zed", text: "review this" }), REVIEW, IT("y", { name: "Rest vital ideas even when", text: "no" })] }).find("review");
  assert.deepStrictEqual(r.heads(), ["SESSIONS", "SAVED", "COMMANDS"]);
  assert.deepStrictEqual(r.all().map((x) => x[0]), ["review session", "Review", "Zed", "review command"]);
  r.type("risky");
  assert.ok(!r.row("Review"), "only the first line");
  for (const q of ["", "  ", ">review"]) {
    r.type(q);
    assert.ok(!r.heads().includes("SAVED"), JSON.stringify(q));
  }
});

test("the list is read when the palette opens; its answer adds the rows and keeps the selected one; the same list draws nothing again", async () => {
  const r = pal({ items: null }).find("review");
  assert.strictEqual(r.loads.length, 1);
  assert.deepStrictEqual(r.heads(), ["SESSIONS", "COMMANDS"]);
  r.at("review command");
  r.loads[0](ITEMS);
  await settle();
  assert.deepStrictEqual(r.heads(), ["SESSIONS", "SAVED", "COMMANDS"]);
  assert.strictEqual(r.selected(), "review command");
  r.at("Review");
  const was = r.row("Review");
  r.p.ctx.palSavedPaint();
  assert.strictEqual(r.row("Review"), was);
  r.p.ctx.svItems = [NOTE];
  r.p.ctx.palSavedPaint();
  assert.strictEqual(r.selected(), null, "the selected one is gone: Enter must not run another");
  await r.key();
  assert.deepStrictEqual([r.sent(), r.starts, r.runs], [{}, [], []]);
  const off = pal({ items: null }).find("review");
  off.loads[0](null);
  await settle();
  assert.deepStrictEqual(off.heads(), ["SESSIONS", "COMMANDS"]);
});

test("the files' answer keeps the saved rows and the selected one", async () => {
  const r = pal();
  r.p.ctx.fetch = async (url) => ({ ok: true, json: async () => (url.startsWith("/api/fs") ? { results: [{ rel: "review.go", path: "/w/review.go" }] } : { rows: [] }) });
  Object.assign(r.p.ctx, { shortPath: (x) => x, ftRootPath: "" });
  r.find("review");
  r.at("Review");
  await r.pass(200);
  await settle();
  assert.deepStrictEqual(r.heads(), ["SESSIONS", "SAVED", "FILES", "COMMANDS"]);
  assert.strictEqual(r.selected(), "Review");
});

test("a saved list that comes while past sessions are still being read does not say so twice", async () => {
  const r = pal({ items: [NOTE] });
  r.p.ctx.fetch = async (url) => ({ ok: true, json: async () => (url.startsWith("/api/fs") ? { results: [] } : { rows: [], partial: true }) });
  Object.assign(r.p.ctx, { shortPath: (x) => x, ftRootPath: "" });
  r.find("review");
  await r.pass(200);
  await settle();
  const note = () => r.p.els["pal-note"].textContent, was = note();
  assert.strictEqual(was.split("still being read").length, 2, was);
  r.p.ctx.svItems = ITEMS;
  r.p.ctx.palSavedPaint();
  assert.ok(r.row("Review"));
  assert.strictEqual(note(), was);
});

test("a hostile name, text and session name are text; the whole text is the row's title", () => {
  const r = pal({ items: [IT("x", { name: HOSTILE, text: HOSTILE + "\nmore" })] });
  r.set("b", { name: HOSTILE });
  r.find("<img");
  assert.deepStrictEqual(r.all(), [[HOSTILE, "in " + HOSTILE]]);
  assert.strictEqual(r.list.querySelectorAll("img").length, 0);
  assert.strictEqual(r.row(HOSTILE).querySelector(".pal-label").title, HOSTILE + "\nmore");
});

test("a phone's palette has no saved row and asks for none", () => {
  const r = pal({ width: 390 }).find("review");
  assert.deepStrictEqual(r.heads(), ["SESSIONS", "COMMANDS"]);
  assert.strictEqual(r.loads.length, 0);
});

// ---- the panel under ⋯ --------------------------------------------------------------------------------------------

const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");
const APP = read("app.js");
const SESSIONS = () => [agent("a", "alpha", { agent: "culipulse" }), shell("s1", "a"), agent("g", "gamma", { agent: "old" }), agent("n", "none", { agent_prompt: false, app_open: true })];
const P1 = IT("p1", { name: "Plan", project: "culipulse", text: "Run terraform plan.\nDo not apply." });
const P2 = IT("p2", { name: "Review my changes", text: "Review the changes." });
const C1 = IT("c1", { name: "Format check", kind: "command", project: "culipulse", text: "terraform fmt" });
const LIST = [P2, P1, C1, IT("d1", { name: "Other", project: "docs" }), IT("g1", { name: "Left", project: "culipulse", gone: true })];

// svpage's page with the pane's ⋯ and app.js's own #session-menu: its opening, closing, keys and outside click.
function panel(o) {
  const x = Object.assign({ list: LIST }, o);
  const t = svPage({ items: () => { if (x.list instanceof Error) throw x.list; return x.wait ? x.wait.then(() => x.list) : x.list; }, width: x.width });
  const { box, doc } = t;
  const mk = (tag, id) => { const n = doc.createElement(tag); n.id = id; doc.body.append(n); return n; };
  const menu = mk("div", "session-menu");
  menu.className = "menu";
  menu.setAttribute("aria-label", "Session actions");
  Object.assign(menu, { offsetWidth: 380, offsetHeight: 200 });
  const bar = mk("div", "bar");
  const calls = [];
  Object.assign(box, { $: (id) => doc.getElementById(id), innerHeight: 900, lastSessions: x.sessions || SESSIONS(), IS_MAC: false,
    drawerDesktop: () => box.innerWidth > 700, seenCanMark: () => false, shellDockOf: () => null, terminalTabFor: () => null, insertPlace: () => null, shellProfile: "bash" });
  for (const f of ["iconmap.js", "sessionrow.js", "kitmenu.js", "savedtype.js", "savedmenu.js"]) t.run(read(f));
  t.run("let sessionMenuSid = null, sessionMenuAnchor = null, sessionMenuRowSid = null; const cells = [];");
  for (const n of ["rowMenuOpenFor", "syncRowMenuExpanded", "closeSessionMenu", "kitMenuNodes", "openSessionMenu", "placeSessionMenu", "toggleSessionMenuAt"]) t.run(fnSource("app.js", n));
  const at = APP.indexOf('document.addEventListener("click", (e) => {\n  const menu = $("session-menu");');
  t.run(APP.slice(at, APP.indexOf("\n});\n", APP.indexOf('document.addEventListener("keydown"', at)) + 4));
  box.runSessionAction = (id) => calls.push(id);
  // What a pick does, with the state it finds.
  for (const k of ["svTypePrompt", "svTypeCommand"]) box[k] = (sid, it) => { calls.push([k, sid, it.name, it.text, menu.classList.contains("open")]); return false; };
  const cell = { bar };
  // The pane's header, as renderHeader leaves it: a new ⋯ each time.
  const header = () => {
    const more = doc.createElement("button");
    more.className = "ph-ic ph-more";
    more.rect = { left: 1000, right: 1024, top: 10, bottom: 34, width: 24, height: 24 };
    more.onclick = (e) => { e.stopPropagation(); const row = box.svMenuRow(cell, x.sid || "a"); box.toggleSessionMenuAt(more, box.lastSessions[0], row ? [row] : null); };
    bar.replaceChildren(more);
    return more;
  };
  header();
  // A click as the browser sends it: the path is fixed before the first handler runs, whatever that removes.
  const click = (n) => {
    let stop = false;
    const e = { target: n, preventDefault() {}, stopPropagation() { stop = true; } };
    const way = [];
    for (let y = n; y; y = y.parent) way.push(y);
    for (const y of way) { if (y.onclick) y.onclick(e); if (stop) return; }
    for (const fn of doc.ev.click || []) fn(e);
  };
  Object.assign(t, { menu, bar, calls, header, x,
    more: () => bar.children[0],
    press: async (n) => { click(n); await settle(); },
    // A key at what has the focus: Enter on a button is a click when nobody prevents it, a repeated one too.
    hit: async (key, more) => {
      const on = doc.activeElement, e = Object.assign({ type: "keydown", key, bubbles: true }, more);
      on.dispatchEvent(e);
      if (!e.propagationStopped) for (const fn of doc.ev.keydown || []) fn(e);
      if (!e.defaultPrevented && key === "Enter" && on.tag === "button") click(on);
      await settle();
      return e;
    },
    items: () => menu.querySelectorAll(".sv-item"),
    names: () => menu.querySelectorAll(".sv-name").map((n) => n.textContent),
    row: (label) => menu.querySelectorAll(".menu-item").find((n) => n.textContent === label),
    async show() { await t.press(t.more()); t.row("Saved").focus(); await t.hit("Enter"); return t; } });
  return t;
}
const focused = (t) => { const n = t.doc.activeElement; const m = n.querySelector && n.querySelector(".sv-name"); return m ? m.textContent : n.textContent; };

test("⋯ has one row Saved above the session's own, for a running session that can take an item, never on a phone", async () => {
  const t = panel();
  await t.press(t.more());
  assert.strictEqual(t.menu.children[0].textContent, "Saved");
  assert.strictEqual(t.menu.children[1].className, "menu-sep");
  assert.strictEqual(t.menu.classList.contains("sv-panel"), false);
  const has = (over, sid) => !!panel(over).box.svMenuRow({}, sid);
  assert.strictEqual(has({}, "a"), true);
  assert.strictEqual(has({}, "s1"), true, "a shell takes commands");
  assert.strictEqual(has({}, "n"), false, "an app's Open session that takes no prompt");
  assert.strictEqual(has({}, "zz"), false);
  assert.strictEqual(has({ sessions: [agent("a", "alpha", { exited: true })] }, "a"), false);
  assert.strictEqual(has({ width: 390 }, "a"), false);
});

test("the panel: prompts and commands of the session's project, then all projects; the keyboard on the first; the text is the title", async () => {
  const t = await panel().show();
  assert.ok(t.menu.classList.contains("open") && t.menu.classList.contains("sv-panel"), "the click that opened it does not close it");
  assert.deepStrictEqual(t.menu.querySelectorAll(".sv-head").map((n) => n.textContent), ["Prompts", "Commands"]);
  assert.deepStrictEqual(t.names(), ["Plan", "Review my changes", "Format check"]);
  assert.deepStrictEqual(t.menu.querySelectorAll(".sv-line").map((n) => n.textContent), ["Run terraform plan.", "Review the changes.", "terraform fmt"]);
  assert.deepStrictEqual(t.menu.querySelectorAll(".sv-tag").map((n) => n.textContent), ["all projects"]);
  assert.strictEqual(t.items()[0].title, P1.text);
  assert.strictEqual(focused(t), "Plan");
  assert.strictEqual(t.menu.querySelector(".sv-foot").textContent, "You press Enter to run itEdit list");
  assert.strictEqual(t.menu.getAttribute("aria-label"), "Saved prompts and commands");
});

test("only what the session can take is listed: a shell gets commands, an agent with no shell to open gets prompts", async () => {
  const s = await panel({ sid: "s1" }).show();
  assert.deepStrictEqual(s.names(), ["Format check"]);
  const t = panel({ sessions: [agent("a", "alpha", { agent: "culipulse" })] });
  t.box.shellProfile = "";
  await t.show();
  assert.deepStrictEqual(t.names(), ["Plan", "Review my changes"]);
});

test("a pick closes the panel first, then types what the row showed, though the list was read again", async () => {
  const t = await panel().show();
  t.run("svItems = svItems.map((it) => Object.assign({}, it, { text: 'something else' }))");
  const e = await t.hit("Enter");
  assert.strictEqual(e.defaultPrevented, true, "the key ends here");
  assert.deepStrictEqual(t.calls, [["svTypePrompt", "a", "Plan", P1.text, false]]);
  assert.ok(t.doc.activeElement === t.more(), "refused: the keyboard is where it was");
  const c = await panel().show();
  await c.press(c.items()[2]);
  assert.deepStrictEqual(c.calls, [["svTypeCommand", "a", "Format check", "terraform fmt", false]]);
});

test("the Enter that opened the panel, still held, picks nothing", async () => {
  const t = await panel().show();
  for (let i = 0; i < 4; i++) await t.hit("Enter", { repeat: true });
  assert.deepStrictEqual(t.calls, []);
  assert.strictEqual(t.names().length, 3);
});

test("keys: the arrows go over the rows and Edit list; Esc closes and goes back to the ⋯ that is there now", async () => {
  const t = await panel().show();
  const seen = [];
  for (let i = 0; i < 4; i++) { await t.hit("ArrowDown"); seen.push(focused(t)); }
  assert.deepStrictEqual(seen, ["Review my changes", "Format check", "Edit list", "Plan"]);
  const now = t.header(); // the header is drawn again every few seconds
  assert.ok(t.menu.classList.contains("open"));
  assert.strictEqual(focused(t), "Plan", "neither closed nor moved");
  await t.hit("Escape");
  assert.strictEqual(t.menu.classList.contains("open"), false);
  assert.ok(t.doc.activeElement === now);
});

test("a list that is read again keeps the focused row and the place; a row that is gone gives the keyboard to no other row", async () => {
  const t = await panel().show();
  await t.hit("ArrowDown");
  t.menu.querySelector(".sv-scroll").scrollTop = 40;
  t.x.list = [IT("p0", { name: "A new one" })].concat(LIST);
  await t.box.svLoad();
  t.box.svmPaint();
  assert.deepStrictEqual(t.names(), ["Plan", "A new one", "Review my changes", "Format check"]);
  assert.strictEqual(focused(t), "Review my changes");
  assert.strictEqual(t.menu.querySelector(".sv-scroll").scrollTop, 40);
  t.x.list = [P1, C1];
  await t.box.svLoad();
  t.box.svmPaint();
  assert.ok(t.doc.activeElement === t.menu);
  await t.hit("Enter");
  assert.deepStrictEqual(t.calls, []);
  const node = t.items()[0];
  t.box.svmPaint();
  assert.ok(t.items()[0] === node, "the same list draws nothing again");
});

test("while the first read is out the panel says so and nothing can be picked; then the first row has the keyboard", async () => {
  let go;
  const t = await panel({ wait: new Promise((r) => { go = r; }) }).show();
  assert.strictEqual(t.menu.textContent, "Reading…");
  assert.ok(t.doc.activeElement === t.menu);
  await t.hit("Enter");
  assert.deepStrictEqual(t.calls, []);
  go();
  await settle();
  assert.strictEqual(focused(t), "Plan");
});

test("nothing saved: one line and Add, which opens the form; the first read failed: Try again", async () => {
  const t = await panel({ list: [IT("d1", { project: "docs" })] }).show();
  assert.strictEqual(t.menu.textContent, "Nothing saved for this project yet.Add");
  assert.strictEqual(focused(t), "Add");
  await t.hit("Enter");
  assert.strictEqual(t.menu.classList.contains("open"), false);
  assert.strictEqual(t.modal.open, true);
  assert.strictEqual(t.el("saved-title").textContent, "Add prompt");
  const s = await panel({ list: [], sid: "s1" }).show();
  await s.hit("Enter");
  assert.strictEqual(s.el("saved-title").textContent, "Add command");
  const f = await panel({ list: new Error("down") }).show();
  assert.strictEqual(f.menu.textContent, "The saved list could not be loaded.Try again");
  f.x.list = LIST;
  await f.hit("Enter");
  assert.deepStrictEqual(f.names(), ["Plan", "Review my changes", "Format check"]);
  assert.ok(f.doc.activeElement === f.menu, "a second Enter picks nothing");
});

test("Edit list opens the list at the session's project; for a project that is gone, the all-projects items", async () => {
  const t = await panel().show();
  await t.press(t.row("Edit list"));
  assert.strictEqual(t.menu.classList.contains("open"), false);
  assert.deepStrictEqual([t.modal.open, t.run("svlUI.project")], [true, "culipulse"]);
  const g = panel({ sid: "g" });
  await g.show();
  assert.deepStrictEqual(g.names(), ["Review my changes"]);
  await g.press(g.row("Edit list"));
  assert.deepStrictEqual([g.modal.open, g.run("svlUI.project")], [true, ""]);
});

test("the next menu has nothing of the panel; pressing ⋯ again, a click outside and the focus going elsewhere close it", async () => {
  const clean = (t) => { assert.strictEqual(t.menu.classList.contains("sv-panel"), false); assert.strictEqual(t.menu.getAttribute("aria-label"), "Session actions"); assert.strictEqual(t.menu.getAttribute("tabindex"), null); };
  const t = await panel().show();
  t.box.openSessionMenu(t.more(), t.box.lastSessions[0], null);
  clean(t);
  assert.strictEqual(t.items().length, 0);
  t.box.svmPaint();
  assert.strictEqual(t.items().length, 0, "a late answer does not bring it back");
  for (const leave of [(x) => x.press(x.more()), (x) => x.press(x.doc.body), async (x) => { x.el("page").focus(); }]) {
    const x = await panel().show();
    await leave(x);
    assert.strictEqual(x.menu.classList.contains("open"), false);
    assert.strictEqual(x.menu.textContent, "");
    clean(x);
  }
  assert.match(fnSource("app.js", "openTabSwitcher"), /svPanelDrop\(\)/);
});

test("a hostile name, text and project are text", async () => {
  const t = await panel({ list: [IT("x", { name: HOSTILE, text: HOSTILE })] }).show();
  assert.deepStrictEqual(t.names(), [HOSTILE]);
  assert.strictEqual(t.menu.querySelectorAll("img").length, 0);
});
