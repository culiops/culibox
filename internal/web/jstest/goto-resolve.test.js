"use strict";
// Go to file asks the resolver (spec 5.4 point 1). filesdrawer.js is a classic script that needs the page, so the real
// drawerGoSearch / drawerGoChoose / drawerGoMove / drawerGoRender are lifted into a vm (the pattern of dock-layout.test.js and
// action-timeout.test.js) over the real drawerfiles.js helpers and a fetch / fsResolve the test controls. The vm has no
// `require`, so a global these functions call that the page does not define fails here the way it fails in the browser.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
function fnSource(file, name) {
  const text = read(file);
  const m = new RegExp("^(?:async )?function " + name + "\\(", "m").exec(text);
  assert.ok(m, name + " is a top-level function of " + file);
  const end = text.indexOf("\n}\n", m.index);
  assert.ok(end > m.index, name + " ends at column 0");
  return text.slice(m.index, end + 2);
}
const tick = async () => { for (let i = 0; i < 6; i++) await new Promise((r) => setImmediate(r)); };

// A page with a tree root /w. `resolve(base, tokens, detail, signal)` and `search(url)` are the test's.
function page({ resolve, search, root = "/w" } = {}) {
  const calls = { shown: [], resolve: [], fetch: [], rendered: [] };
  const els = new Map();
  const el = (id) => {
    if (!els.has(id)) els.set(id, { id, hidden: false, children: [], attrs: {}, value: "", setAttribute(k, v) { this.attrs[k] = v; }, removeAttribute(k) { delete this.attrs[k]; }, blur() {}, replaceChildren() {} });
    return els.get(id);
  };
  const ctx = vm.createContext({
    console, setTimeout, clearTimeout, AbortController, Promise, Math, Number, String, Array, Object,
    ftRoot: () => root,
    drawerEl: el,
    drawerShowFile: (p, o) => { calls.shown.push([p, o]); return true; },
    fsResolve: async (b, t, det, sig) => { calls.resolve.push([b, t, det, sig]); return resolve(b, t, det, sig); },
    fetch: async (url) => { calls.fetch.push(url); const data = search(url); return { ok: data !== null, json: async () => data }; },
    relativeTo: (r, p) => p.slice(r.length + 1),
  });
  const run = (s) => new vm.Script(s).runInContext(ctx);
  run(read("viewerpath.js").replace(/if \(typeof module[\s\S]*$/, "").replace('"use strict";', ""));
  run(read("drawerfiles.js").replace(/if \(typeof module[\s\S]*$/, ""));
  run("const DRAWER_GO_FETCH_MS = 4000, DRAWER_GO_DIFFER_MS = 1500; let drawerGoChoosing = false, drawerGoSeq = 0, drawerGoAbort = null, drawerGoRows = [], drawerGoActive = -1; function drawerGoReset() { drawerGoRows = []; }");
  run("function drawerGoRender(rows, note) { drawerGoRows = rows; drawerGoActive = -1; rendered.push({ rows, note }); }");
  ctx.rendered = calls.rendered;
  for (const n of ["drawerGoSearch", "goResolve", "drawerGoChoose", "drawerGoDiffer"]) run(fnSource("filesdrawer.js", n));
  return { ctx, run, calls };
}

const HITS = { results: [{ path: "/w/lib/app.js" }, { path: "/w/src/app.js" }] };
const ANSWER = { results: [{ token: "app.js", candidates: [{ path: "/w/src/app.js", rel: "src/app.js", worktree: "", mtime: 3, same: 0 }], more: false, elsewhere: false }], truncated: false };

test("a pasted name asks the resolver with the tree root and lists its rows first, under Exact matches", async () => {
  const p = page({ resolve: () => ANSWER, search: () => HITS });
  await p.run("drawerGoSearch('app.js:12:3', 0)");
  assert.equal(p.calls.resolve.length, 1);
  const [base, tokens, detail] = p.calls.resolve[0];
  assert.deepEqual([base, tokens, detail], ["/w", ["app.js"], true]);
  assert.ok(p.calls.resolve[0][3], "bounded by an abort signal");
  const { rows, note } = p.calls.rendered[0];
  assert.deepEqual(rows.map((r) => r.heading ? "# " + r.label : r.path), ["# Exact matches", "/w/src/app.js", "/w/lib/app.js"]);
  assert.deepEqual([rows[1].line, rows[1].col], [12, 3]);
  assert.ok(!note);
});

test("a plain word never asks the resolver", async () => {
  const p = page({ resolve: () => ANSWER, search: () => HITS });
  await p.run("drawerGoSearch('main', 0)");
  assert.equal(p.calls.resolve.length, 0);
  assert.equal(p.calls.rendered[0].rows.length, 2);
});

test("a resolver failure leaves the fuzzy rows, with no message", async () => {
  const p = page({ resolve: () => { throw new Error("resolve: HTTP 500"); }, search: () => HITS });
  await p.run("drawerGoSearch('app.js', 0)");
  const { rows, note } = p.calls.rendered[0];
  assert.deepEqual(rows.map((r) => r.path), ["/w/lib/app.js", "/w/src/app.js"]);
  assert.ok(!note);
});

test("a resolver answer that is not the expected shape leaves the fuzzy rows too", async () => {
  const p = page({ resolve: () => ({ nope: 1 }), search: () => HITS });
  await p.run("drawerGoSearch('app.js', 0)");
  assert.equal(p.calls.rendered[0].rows.length, 2);
});

test("the fuzzy search failing still shows the resolver's rows; both failing says the search is unavailable", async () => {
  let p = page({ resolve: () => ANSWER, search: () => null });
  await p.run("drawerGoSearch('app.js', 0)");
  assert.deepEqual(p.calls.rendered[0].rows.map((r) => r.heading ? "#" : r.path), ["#", "/w/src/app.js"]);
  p = page({ resolve: () => { throw new Error("x"); }, search: () => null });
  await p.run("drawerGoSearch('app.js', 0)");
  assert.deepEqual([p.calls.rendered[0].rows.length, p.calls.rendered[0].note], [0, "file search unavailable"]);
});

test("a candidate from another checkout carries from; the answer's elsewhere flag decides", async () => {
  const ans = { results: [{ token: "a.js", candidates: [{ path: "/o/a.js", rel: "a.js", worktree: "feat-x" }], more: false, elsewhere: true }] };
  const p = page({ resolve: () => ans, search: () => ({ results: [] }) });
  await p.run("drawerGoSearch('a.js', 0)");
  const r = p.calls.rendered[0].rows[1];
  assert.deepEqual([r.path, r.from, r.hint], ["/o/a.js", "feat-x", "a.js · feat-x"]);
  const main = { results: [{ token: "a.js", candidates: [{ path: "/m/a.js", rel: "a.js", worktree: "" }], more: false, elsewhere: true }] };
  const q = page({ resolve: () => main, search: () => ({ results: [] }) });
  await q.run("drawerGoSearch('a.js', 0)");
  const m = q.calls.rendered[0].rows[1];
  assert.deepEqual([m.from, m.hint], ["", "a.js · main checkout"], "§6: the main checkout is named");
});

test("drawerGoChoose passes line, col, from and differ to drawerShowFile", async () => {
  const p = page({ resolve: () => ANSWER, search: () => HITS });
  const differ = [{ path: "/z/a.js", worktree: "z", mtime: 9, rel: "a.js" }];
  p.run("drawerGoRows = [{ heading: true, label: 'Exact matches' }, { exact: true, path: '/o/a.js', line: 12, col: 3, from: 'feat-x', differ: " + JSON.stringify(differ) + " }]");
  await p.run("drawerGoChoose(1)");
  assert.equal(p.calls.shown.length, 1);
  assert.deepEqual(p.calls.shown[0], ["/o/a.js", { line: 12, col: 3, from: "feat-x", differ }]);
  assert.equal(p.calls.resolve.length, 0, "a resolver row already knows what it needs");
});

test("drawerGoChoose on the heading opens nothing", async () => {
  const p = page({ resolve: () => ANSWER, search: () => HITS });
  p.run("drawerGoRows = [{ heading: true, label: 'Exact matches' }]");
  await p.run("drawerGoChoose(0)");
  assert.equal(p.calls.shown.length, 0);
});

test("a fuzzy row asks the resolver for the other versions of its file, then opens with them", async () => {
  const differ = [{ path: "/z/lib/app.js", worktree: "z", mtime: 9 }];
  const p = page({ resolve: () => ({ results: [{ token: "app.js", candidates: [{ path: "/w/lib/app.js", rel: "lib/app.js", worktree: "", differ }], more: false, elsewhere: false }] }), search: () => HITS });
  p.run("drawerGoRows = [{ label: 'app.js', hint: 'lib', path: '/w/lib/app.js' }]");
  await p.run("drawerGoChoose(0)");
  assert.deepEqual(p.calls.resolve[0].slice(0, 3), ["/w/lib", ["app.js"], true]);
  assert.deepEqual(p.calls.shown[0], ["/w/lib/app.js", { line: undefined, col: undefined, from: undefined, differ: [{ path: "/z/lib/app.js", worktree: "z", mtime: 9, rel: "lib/app.js" }] }]);
});

test("a fuzzy row whose resolver ask fails still opens, without differ", async () => {
  const p = page({ resolve: () => { throw new Error("down"); }, search: () => HITS });
  p.run("drawerGoRows = [{ label: 'app.js', hint: 'lib', path: '/w/lib/app.js' }]");
  await p.run("drawerGoChoose(0)");
  assert.equal(p.calls.shown.length, 1);
  assert.equal(p.calls.shown[0][0], "/w/lib/app.js");
  assert.equal(p.calls.shown[0][1].differ, undefined);
});

test("drawerGoChoose: the list went away while the ask was out, so nothing opens", async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const p = page({ resolve: async () => { await gate; return { results: [] }; }, search: () => HITS });
  p.run("drawerGoRows = [{ label: 'app.js', hint: 'lib', path: '/w/lib/app.js' }]");
  const done = p.run("drawerGoChoose(0)");
  p.run("drawerGoRows = []");
  release();
  await done; await tick();
  assert.equal(p.calls.shown.length, 0);
});

test("a slow answer for an older query is discarded: it does not render into the newer query's list", async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const p = page({ resolve: async () => { await gate; return ANSWER; }, search: () => HITS });
  const done = p.run("drawerGoSearch('app.js', 0)");
  p.run("drawerGoSeq = 1"); // a newer query (drawerGoStop bumps it)
  release();
  await done; await tick();
  assert.equal(p.calls.rendered.length, 0);
});
