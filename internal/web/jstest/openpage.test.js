"use strict";
// Open page (openpage.js): the button of the "Your turn" strip that shows the .html file an agent ended its turn with. The real openpage.js,
// terminal-tab.js (termResolvedOpen) and viewerpath.js; the server's resolver is a stub.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node } = require("./fakedom.js");
const { termResolvedOpen } = require("../static/terminal-tab.js");
const vp = require("../static/viewerpath.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const plain = (v) => JSON.parse(JSON.stringify(v));
const tick = () => new Promise((r) => setImmediate(r));

function fnSrc(src, name) {
  const at = src.search(new RegExp("^(async )?function " + name + "\\(", "m"));
  assert.ok(at >= 0, name);
  return src.slice(at, src.indexOf("\n}\n", at) + 2);
}

function rig(o) {
  o = Object.assign({ files: { "mockups/options.html": ["/w/mockups/options.html"] }, dock: true, agentCwd: "" }, o);
  const asked = [], opened = [];
  const doc = { createElement: (t) => new Node(t, doc) };
  const box = {
    document: doc, console, JSON, Map, Set, Promise, Object, Array, String, Number, Error,
    termResolvedOpen, ...vp,
    normalizePath: require("../static/fsops.js").normalizePath,
    terminalTabFor: () => (o.agentCwd ? { agentCwd: o.agentCwd } : null),
    opensInDock: () => o.dock,
    dockOpenFile: (sid, p, opts) => opened.push({ sid, path: p, opts: plain(opts) }),
    openFile: (p, opts) => opened.push({ path: p, opts: plain(opts) }),
    fsResolve: async (base, tokens, detail) => {
      asked.push([base, plain(tokens), !!detail]);
      if (o.fail) throw new Error("offline");
      const at = o.files[tokens[0]] || [];
      return { results: [{ token: tokens[0], candidates: at.map((p) => ({ path: p, rel: p.slice(3), worktree: "" })), more: false, elsewhere: false }] };
    },
  };
  const ctx = vm.createContext(box);
  vm.runInContext(read("openpage.js"), ctx, { filename: "openpage.js" });
  return { box, asked, opened, o, run: (s) => vm.runInContext(s, ctx) };
}
const ROW = { id: "s1", name: "box-work", runtime: "box", need: "turn", cwd: "/w", page: "mockups/options.html", state_since: "2026-12-28T01:00:00Z" };

test("the page is asked for once a turn, and named by its file", async () => {
  const r = rig();
  const got = await r.box.openPageFor(ROW);
  assert.equal(got.label, "Open page: options.html");
  assert.deepEqual(plain(got.candidates.map((c) => c.path)), ["/w/mockups/options.html"]);
  await r.box.openPageFor({ ...ROW });
  assert.deepEqual(r.asked, [["/w", ["mockups/options.html"], false]], "the poll asks nothing again");
  await r.box.openPageFor({ ...ROW, state_since: "2026-12-28T02:00:00Z" });
  assert.equal(r.asked.length, 2, "the next turn names the same file: it may be there only now");
});

test("a file that is not there has no button; an answer that did not come is asked for again", async () => {
  const none = rig({ files: {} });
  assert.equal(await none.box.openPageFor(ROW), null);
  await none.box.openPageFor(ROW);
  assert.equal(none.asked.length, 1);
  const off = rig({ fail: true });
  assert.equal(await off.box.openPageFor(ROW), null);
  off.o.fail = false;
  assert.equal((await off.box.openPageFor(ROW)).label, "Open page: options.html");
});

test("no page, no question", async () => {
  const r = rig();
  assert.equal(await r.box.openPageFor({ ...ROW, page: undefined }), null);
  assert.equal(await r.box.openPageFor(null), null);
  assert.deepEqual(r.asked, []);
});

test("a whole path is asked for below the session's own folder, and one elsewhere is not asked for", async () => {
  const at = async (page, o, row) => { const r = rig(o); await r.box.openPageFor({ ...ROW, page, ...row }); return r.asked.map((a) => a.slice(0, 2)); };
  assert.deepEqual(await at("/w/a.html"), [["/w", ["a.html"]]]);
  assert.deepEqual(await at("/w/tree/a.html", { agentCwd: "/w/tree" }), [["/w/tree", ["a.html"]]], "the folder the agent works in first");
  assert.deepEqual(await at("/w/a.html", { agentCwd: "/w/tree" }), [["/w", ["a.html"]]]);
  assert.deepEqual(await at("../a.html", { agentCwd: "/w/tree" }), [["/w", ["a.html"]]]);
  assert.deepEqual(await at("/real/w/a.html", {}, { cwd_resolved: "/real/w" }), [["/real/w", ["a.html"]]]);
  assert.deepEqual(await at("a.html", { agentCwd: "/w/tree" }), [["/w/tree", ["a.html"]]]);
  for (const p of ["/tmp/a.html", "/wide/a.html", "../a.html", "~/a.html", "/w/../etc/a.html"]) assert.deepEqual(await at(p), [], p);
  assert.deepEqual(await at("a.html", {}, { cwd: "" }), [], "no folder known");
});

test("a file the resolver found outside the session's folders is not offered; the page the agent wrote is asked for next", async () => {
  // The resolver looks in the repository's other checkouts too, which is right for a link in the terminal and not for this button.
  const files = { "options.html": ["/other/tree/options.html"], "b.html": ["/other/b.html", "/w/b.html"], "c.html": ["/wide/c.html"] };
  const r = rig({ files });
  assert.equal(await r.box.openPageFor({ ...ROW, page: "options.html" }), null);
  const next = await r.box.openPageFor({ ...ROW, page: "options.html", page_written: "/w/b.html" });
  assert.deepEqual([next.label, plain(next.candidates.map((c) => c.path))], ["Open page: b.html", ["/w/b.html"]]);
  assert.equal(await r.box.openPageFor({ ...ROW, page: "c.html" }), null);
  const tree = rig({ files, agentCwd: "/other/tree" });
  assert.equal((await tree.box.openPageFor({ ...ROW, page: "options.html" })).label, "Open page: options.html", "where the agent works now is one of its folders");
});

test("the button opens the page in the dock of its own session; on the phone in the viewer", async () => {
  for (const dock of [true, false]) {
    const r = rig({ dock });
    const b = r.box.openPageButton(ROW, await r.box.openPageFor(ROW));
    assert.equal(b.textContent, "Open page: options.html");
    assert.equal(b.type, "button");
    assert.equal(b.title, "/w/mockups/options.html");
    b.onclick({ stopPropagation() {} });
    assert.equal(r.opened.length, 1);
    assert.equal(r.opened[0].path, "/w/mockups/options.html");
    assert.equal(r.opened[0].sid, dock ? "s1" : undefined);
    assert.equal(r.opened[0].opts.view, "page", "the page, not the view the tab was left at");
    assert.equal(r.opened[0].opts.sid, dock ? undefined : "s1", "the phone's viewer goes to the pane of this session");
  }
});

test("several files of that name: the list the terminal's links use", async () => {
  const r = rig({ files: { "mockups/options.html": ["/w/a/mockups/options.html", "/w/b/mockups/options.html"] } });
  const b = r.box.openPageButton(ROW, await r.box.openPageFor(ROW));
  b.onclick({ stopPropagation() {} });
  assert.deepEqual(r.opened[0].opts.pick.items.map((i) => i.path), ["/w/a/mockups/options.html", "/w/b/mockups/options.html"]);
  assert.equal(r.opened[0].path, vp.vpPickPath("/w", "mockups/options.html"));
});

test("openPageNow: what is known now; the strip is told when an answer adds a button", async () => {
  const r = rig();
  let told = 0;
  assert.equal(r.box.openPageNow(ROW, () => told++), null);
  assert.equal(r.box.openPageNow(ROW, () => told++), null, "asked already: one question, one word back");
  await tick();
  assert.equal(told, 1);
  assert.equal(r.box.openPageNow(ROW, () => told++).label, "Open page: options.html");
  assert.equal(r.asked.length, 1);
  const none = rig({ files: {} });
  none.box.openPageNow(ROW, () => told++);
  await tick();
  assert.equal(told, 1, "nothing found: nothing to paint");
});

test("what was asked for sessions that went is let go", async () => {
  const r = rig();
  for (let i = 0; i < 300; i++) await r.box.openPageFor({ ...ROW, id: "s" + i });
  assert.ok(r.run("openPageKept.size") <= 200, String(r.run("openPageKept.size")));
});

test("the strip: the key moves with the page, the phone keeps a strip that has one, and the button is before the others", () => {
  const tabs = read("tabs.js"), app = read("app.js");
  const box = { cardContent: () => ({}), console };
  vm.createContext(box);
  vm.runInContext(fnSrc(tabs, "phoneStripWanted"), box);
  assert.equal(box.phoneStripWanted(ROW, { label: "x" }, false, false, null), false);
  assert.equal(box.phoneStripWanted(ROW, { label: "x" }, false, false, { label: "Open page: a.html" }), true);
  const body = fnSrc(app, "renderNeedsBody");
  assert.equal((body.match(/openPageButton\(/g) || []).length, 2, "the phone's row and the desktop's");
  assert.ok(body.lastIndexOf("openPageButton(") < body.lastIndexOf("stripOpenButton(s)"));
});

test("the message names a file that is not there: the page the agent wrote in the turn is offered", async () => {
  const row = { ...ROW, page: "old.html", page_written: "/w/new.html" };
  const r = rig({ files: { "new.html": ["/w/new.html"] } });
  assert.equal((await r.box.openPageFor(row)).label, "Open page: new.html");
  assert.deepEqual(r.asked.map((a) => a[1][0]), ["old.html", "new.html"]);
  await r.box.openPageFor({ ...row });
  assert.equal(r.asked.length, 2);
  const both = rig({ files: { "old.html": ["/w/old.html"], "new.html": ["/w/new.html"] } });
  assert.equal((await both.box.openPageFor(row)).label, "Open page: old.html");
  assert.equal(both.asked.length, 1);
  const out = rig({ files: { "new.html": ["/w/new.html"] } });
  assert.equal((await out.box.openPageFor({ ...row, page: "/tmp/old.html" })).label, "Open page: new.html", "the named one is outside the folder");
});
