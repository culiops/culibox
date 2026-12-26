"use strict";
// handbackview.js: the review panel, the sidebar entry and the session-row line (#346), run against the fake DOM.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const flag = (p, classes, more) => Object.assign({ path: p, classes, detail: "d", sha256: "", hash_note: "", target: "" }, more);
const REC = (more) => Object.assign({ id: "a".repeat(32), kind: "in-place", workspace: "/w", clone_of: "", branch: "", last_scan: "t", revision: 1, flags: [], inspected: 3, truncated: "" }, more);

function page(over) {
  const doc = { activeElement: null };
  const byId = {};
  byId["hb-body"] = new Node("div", doc);
  const rows = new Map(); // noticeSet, as sidenotices.js takes it
  doc.getElementById = (id) => byId[id] || null;
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => { const n = new Node("#text", doc); n.own = String(t); return n; };
  const log = { api: [], bodies: [], dialogs: [], errors: [], toasts: [], copies: [], opened: [], deadlines: [], refreshed: 0, profiles: 0 };
  const state = { records: [], width: 1280, fail: null, review: null, changes: { base: "main", commits: [], commits_cut: false, files: [], files_cut: false } };
  const ctx = vm.createContext({
    document: doc, window: { get innerWidth() { return state.width; } }, Date, Set, Promise, setTimeout, clearTimeout, encodeURIComponent,
    mobileActive: (w) => w <= 700,
    noticeSet: (id, row) => { if (row) rows.set(id, row); else rows.delete(id); },
    deadlineSignal: (ms) => { log.deadlines.push(ms); return undefined; },
    openReviewFile: (q) => log.opened.push(q),
    api: async (p, o) => {
      log.api.push([p, o && o.method || "GET"]);
      log.bodies.push(o && o.body);
      if (state.fail && state.fail.when(p, o)) throw typeof state.fail.err === "function" ? state.fail.err(p, o) : state.fail.err;
      if (p.startsWith("/api/clone-review/changes")) return typeof state.changes === "function" ? state.changes(p) : state.changes;
      if (p.startsWith("/api/clone-review")) return typeof state.review === "function" ? state.review(p) : state.review;
      return p === "/api/handback" ? { records: state.records } : null;
    },
    openDialog: (id) => log.dialogs.push(id),
    setDialogError: (id, m) => log.errors.push([id, m]),
    showToast: (m, o) => log.toasts.push([m, o]),
    copyText: (t, done) => log.copies.push({ t, done }),
    refreshSessions: () => { log.refreshed++; },
    refreshProfilesQuiet: () => { log.profiles++; },
  });
  Object.assign(ctx, over || {});
  for (const f of ["invisiblechars.js", "handbackmodel.js", "handbackview.js"]) new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  return { ctx, doc, byId, log, state, rows };
}
const tick = () => new Promise((r) => setImmediate(r));

test("openHandback renders every pending record with textContent only, and opens the dialog", async () => {
  const pg = page();
  pg.state.records = [REC({ workspace: "/w/<img src=x>", flags: [flag("a/<b>.pdf", ["extension-mismatch"], { detail: "ELF in a .pdf", sha256: "ab12", target: "" })] })];
  await pg.ctx.openHandback();
  assert.deepStrictEqual(pg.log.dialogs, ["handback-modal"]);
  const body = pg.byId["hb-body"];
  assert.strictEqual(body.querySelectorAll(".hb-rec").length, 1);
  assert.strictEqual(body.querySelector(".hb-head").textContent, "/w/<img src=x>");
  assert.strictEqual(body.querySelector(".hb-path").textContent, "a/<b>.pdf");
  assert.strictEqual(body.querySelector(".hb-path").children.length, 0, "text, not markup");
  assert.match(body.querySelector(".hb-window").textContent, /^Files created or changed while the session ran\.$/);
  assert.strictEqual(body.querySelector(".hb-shav").textContent, "ab12");
  const foot = body.querySelectorAll(".hb-foot").map((n) => n.textContent);
  assert.deepStrictEqual(foot, ["This is not a malware scan.", "These files have been on the host since the agent wrote them."]);
});

test("a copy button per SHA-256 copies it and says how that went", async () => {
  const pg = page();
  pg.state.records = [REC({ flags: [flag("x", ["executable"], { sha256: "deadbeef" })] })];
  await pg.ctx.openHandback();
  const cp = pg.byId["hb-body"].querySelector(".hb-copy");
  cp.onclick();
  assert.strictEqual(pg.log.copies[0].t, "deadbeef");
  pg.log.copies[0].done(true);
  assert.strictEqual(cp.textContent, "Copied");
});

test("a record with nothing listed says it was cut short instead of 'Nothing flagged'", async () => {
  const pg = page();
  pg.state.records = [REC({ truncated: "stopped after 500000 entries" })];
  await pg.ctx.openHandback();
  const text = pg.byId["hb-body"].textContent;
  assert.match(text, /Not everything was checked/);
  assert.match(text, /stopped after 500000 entries/);
  assert.doesNotMatch(text, /Nothing flagged/);
});

test("no pending record: the empty text, which is not a clean bill", async () => {
  const pg = page();
  await pg.ctx.openHandback();
  assert.strictEqual(pg.byId["hb-body"].textContent, "Nothing flagged. This is not a malware scan.");
});

test("a selection narrows the panel; a profile that matches nothing shows all pending", async () => {
  const pg = page();
  pg.state.records = [REC({ id: "1".repeat(32), flags: [flag("a", ["archive"])] }), REC({ id: "2".repeat(32), workspace: "/z", flags: [flag("b", ["archive"])] })];
  await pg.ctx.openHandback("2".repeat(32));
  assert.deepStrictEqual(pg.byId["hb-body"].querySelectorAll(".hb-rec").map((n) => n.dataset.id), ["2".repeat(32)]);
  await pg.ctx.openHandback({ workspace: "/nowhere" });
  assert.strictEqual(pg.byId["hb-body"].querySelectorAll(".hb-rec").length, 2);
});

test("a large directory is one collapsed group whose files are listed inside", async () => {
  const pg = page();
  const flags = Array.from({ length: 25 }, (_, i) => flag("node_modules/x/b" + i, ["executable"]));
  pg.state.records = [REC({ flags })];
  await pg.ctx.openHandback();
  const g = pg.byId["hb-body"].querySelector(".hb-gsum");
  assert.strictEqual(g.textContent, "node_modules/x — 25 files (25 executable program)");
  assert.strictEqual(pg.byId["hb-body"].querySelectorAll(".hb-file").length, 25);
});

test("the group of files with no #! line says what they are, beside the program and the script (#423)", async () => {
  const pg = page();
  const flags = [flag("t/prog", ["executable"]), flag("t/go.sh", ["exec-script"]),
    ...Array.from({ length: 25 }, (_, i) => flag("t/f" + i, ["exec-script"], { no_shebang: true }))];
  pg.state.records = [REC({ flags })];
  await pg.ctx.openHandback();
  const body = pg.byId["hb-body"];
  assert.deepStrictEqual(body.querySelectorAll(".hb-gsum").map((n) => n.textContent), ["t — 25 files with the exec bit and no #! line"]);
  assert.deepStrictEqual(body.querySelectorAll(".hb-path").slice(0, 2).map((n) => n.textContent), ["t/prog", "t/go.sh"]);
  assert.strictEqual(body.querySelectorAll(".hb-file").length, 27);
});

test("the exec-bit line is on the record beside its flags, and alone lists nothing (#423)", async () => {
  const pg = page();
  pg.state.records = [REC({ exec_all: true, flags: [flag("tool", ["executable"])] }), REC({ id: "b".repeat(32), exec_all: true })];
  await pg.ctx.openHandback();
  const body = pg.byId["hb-body"];
  assert.strictEqual(body.querySelectorAll(".hb-rec").length, 1);
  assert.strictEqual(body.querySelectorAll(".hb-foot").filter((n) => n.textContent.includes("exec bit")).length, 1);
});

test("Mark reviewed POSTs, drops the section, refreshes the list and the profiles", async () => {
  const pg = page();
  pg.state.records = [REC({ flags: [flag("x", ["archive"])] })];
  await pg.ctx.openHandback();
  pg.state.records = [];
  pg.byId["hb-body"].querySelector(".hb-reviewed").onclick();
  await tick(); await tick();
  assert.ok(pg.log.api.some(([p, m]) => p === "/api/handback/" + "a".repeat(32) + "/reviewed" && m === "POST"));
  assert.strictEqual(pg.byId["hb-body"].querySelectorAll(".hb-rec").length, 0);
  assert.strictEqual(pg.byId["hb-body"].textContent, "Nothing flagged. This is not a malware scan.");
  assert.strictEqual(pg.log.profiles, 1);
  assert.strictEqual(pg.rows.has("flagged"), false);
});

test("Mark reviewed sends the revision of the record the user saw", async () => {
  const pg = page();
  pg.state.records = [REC({ last_scan: "2026-11-22T10:00:00.123456789Z", revision: 7, flags: [flag("x", ["archive"])] })];
  await pg.ctx.openHandback();
  pg.log.bodies.length = 0; pg.log.api.length = 0;
  pg.byId["hb-body"].querySelector(".hb-reviewed").onclick();
  await tick();
  const i = pg.log.api.findIndex(([p, m]) => p.endsWith("/reviewed") && m === "POST");
  assert.ok(i >= 0);
  assert.deepStrictEqual(JSON.parse(pg.log.bodies[i]), { revision: 7 });
});

test("Mark reviewed refused with 409 refreshes the list and says what happened", async () => {
  const pg = page();
  pg.state.records = [REC({ last_scan: "t", revision: 3, flags: [flag("x", ["archive"])] })];
  await pg.ctx.openHandback();
  // The daemon scanned again: the record now holds a second file the user has not seen.
  pg.state.records = [REC({ last_scan: "t", revision: 4, flags: [flag("x", ["archive"]), flag("new.pdf", ["extension-mismatch"])] })];
  pg.state.fail = { when: (p, o) => o && o.method === "POST", err: Object.assign(new Error("record changed since it was read"), { status: 409 }) };
  const btn = pg.byId["hb-body"].querySelector(".hb-reviewed");
  btn.onclick();
  await tick(); await tick(); await tick();
  const paths = pg.byId["hb-body"].querySelectorAll(".hb-path").map((n) => n.textContent);
  assert.deepStrictEqual(paths, ["new.pdf", "x"], "the list shows the new file");
  assert.deepStrictEqual(pg.log.errors.at(-1), ["handback-modal", "This list changed since you opened it. Review it, then mark reviewed again."]);
  assert.strictEqual(pg.byId["hb-body"].querySelector(".hb-reviewed").disabled, false);
  // The next click sends the new revision (last_scan did not move).
  pg.state.fail = null;
  pg.log.bodies.length = 0; pg.log.api.length = 0;
  pg.byId["hb-body"].querySelector(".hb-reviewed").onclick();
  await tick();
  const i = pg.log.api.findIndex(([p, m]) => p.endsWith("/reviewed") && m === "POST");
  assert.deepStrictEqual(JSON.parse(pg.log.bodies[i]), { revision: 4 });
});

test("Mark reviewed refused with 500 keeps the section and shows the sentence", async () => {
  const pg = page();
  pg.state.records = [REC({ revision: 3, flags: [flag("x", ["archive"])] })];
  await pg.ctx.openHandback();
  pg.state.fail = { when: (p, o) => o && o.method === "POST", err: Object.assign(new Error("Could not record the review, so the flags stay."), { status: 500 }) };
  const btn = pg.byId["hb-body"].querySelector(".hb-reviewed");
  pg.log.profiles = 0;
  btn.onclick();
  await tick(); await tick(); await tick();
  assert.deepStrictEqual(pg.log.errors.at(-1), ["handback-modal", "Could not record the review, so the flags stay."]);
  assert.strictEqual(pg.byId["hb-body"].querySelectorAll(".hb-rec").length, 1, "the section stays: nothing was cleared");
  assert.strictEqual(btn.disabled, false, "the user can try again");
  assert.strictEqual(pg.log.profiles, 0, "the profile badges are not refreshed as if it had worked");
});

test("a 409 whose reload fails re-enables Mark reviewed and shows the error", async () => {
  const pg = page();
  pg.state.records = [REC({ revision: 3, flags: [flag("x", ["archive"])] })];
  await pg.ctx.openHandback();
  pg.state.fail = {
    when: () => true,
    err: (p, o) => (o && o.method === "POST" ? Object.assign(new Error("changed"), { status: 409 }) : Object.assign(new Error("offline"), { status: 500 })),
  };
  const btn = pg.byId["hb-body"].querySelector(".hb-reviewed");
  btn.onclick();
  await tick(); await tick(); await tick();
  assert.strictEqual(btn.disabled, false, "the user can try again");
  assert.deepStrictEqual(pg.log.errors.at(-1), ["handback-modal", "Could not load the list: offline"]);
  assert.strictEqual(pg.byId["hb-body"].querySelectorAll(".hb-rec").length, 1, "the list on screen is kept");
});

test("a stale link to records already reviewed says so, not 'Nothing flagged'", async () => {
  const pg = page();
  pg.state.records = [REC({ id: "1".repeat(32), flags: [flag("a", ["archive"])] })];
  await pg.ctx.openHandback("9".repeat(32));
  assert.strictEqual(pg.byId["hb-body"].textContent, "Already marked reviewed.");
  await pg.ctx.openHandback(["8".repeat(32), "9".repeat(32)]);
  assert.strictEqual(pg.byId["hb-body"].textContent, "Already marked reviewed.");
  // The all-pending view with nothing pending keeps the usual words.
  pg.state.records = [];
  await pg.ctx.openHandback();
  assert.strictEqual(pg.byId["hb-body"].textContent, "Nothing flagged. This is not a malware scan.");
  // A profile selection that matches nothing and nothing pending is the same.
  await pg.ctx.openHandback({ workspace: "/nowhere" });
  assert.strictEqual(pg.byId["hb-body"].textContent, "Nothing flagged. This is not a malware scan.");
  // Some of the ids still pending: those are shown.
  pg.state.records = [REC({ id: "1".repeat(32), flags: [flag("a", ["archive"])] })];
  await pg.ctx.openHandback(["1".repeat(32), "9".repeat(32)]);
  assert.strictEqual(pg.byId["hb-body"].querySelectorAll(".hb-rec").length, 1);
});

test("Mark reviewed that fails keeps the record and says so in the dialog", async () => {
  const pg = page();
  pg.state.records = [REC({ flags: [flag("x", ["archive"])] })];
  await pg.ctx.openHandback();
  pg.state.fail = { when: (p, o) => o && o.method === "POST", err: Object.assign(new Error("boom"), { status: 500 }) };
  const btn = pg.byId["hb-body"].querySelector(".hb-reviewed");
  btn.onclick();
  await tick();
  assert.strictEqual(pg.byId["hb-body"].querySelectorAll(".hb-rec").length, 1);
  assert.strictEqual(btn.disabled, false);
  assert.deepStrictEqual(pg.log.errors.at(-1), ["handback-modal", "Could not mark this reviewed: boom"]);
});

test("the sidebar row shows only while something is pending, in the model's words, with Review", async () => {
  const pg = page();
  pg.state.records = [REC({ flags: [flag("x", ["archive"]), flag("y", ["archive"])] })];
  await pg.ctx.handbackRefresh();
  const r = pg.rows.get("flagged");
  assert.strictEqual(r.text, "2 files flagged for your review");
  assert.strictEqual(r.tone, "amber");
  assert.strictEqual(r.action.label, "Review");
  r.action.run();
  await tick(); await tick();
  assert.ok(pg.byId["hb-body"].querySelector(".hb-rec"), "Review opens the panel");
  pg.state.records = [];
  await pg.ctx.handbackRefresh();
  assert.strictEqual(pg.rows.has("flagged"), false);
});

test("the phone reads the pending list like the desktop, and still never shows the sidebar entry (it has no sidebar)", async () => {
  const pg = page();
  pg.state.width = 390;
  pg.state.records = [REC({ flags: [flag("x", ["archive"])] })];
  await pg.ctx.handbackRefresh();
  assert.deepStrictEqual(pg.log.api, [["/api/handback", "GET"]]);
  assert.strictEqual(pg.rows.has("flagged"), false);
  assert.deepStrictEqual([...vm.runInContext("handbackPendingIds", pg.ctx)], ["a".repeat(32)], "the row line can tell a reviewed note from a pending one");
});

test("the phone's sessions poll reads the list on the same cadence as the desktop: once, then once per interval", async () => {
  const pg = page();
  pg.state.width = 390;
  pg.ctx.handbackOnSessions([{ id: "s1", agent: "p" }]);
  await tick();
  assert.strictEqual(pg.log.api.length, 1, "the first poll reads the list");
  pg.ctx.handbackOnSessions([{ id: "s1", agent: "p" }]);
  await tick();
  assert.strictEqual(pg.log.api.length, 1, "no read per poll");
});

test("on a phone the row's flagged line is there and one tap opens the panel for that session's records", async () => {
  const pg = page();
  pg.state.width = 390;
  pg.state.records = [REC({ id: "9".repeat(32), kind: "clone", clone_of: "/h/r", branch: "box/feat", flags: [flag("x", ["archive"])] })];
  await pg.ctx.handbackRefresh();
  const line = pg.ctx.handbackLine({ id: "s", agent: "p", handback: { id: "9".repeat(32), count: 1 } });
  assert.ok(line, "the line exists at 390 px");
  assert.strictEqual(line.tag, "button");
  assert.match(line.textContent, /flagged for your review/);
  let stopped = false;
  line.onclick({ stopPropagation() { stopped = true; } });
  await tick();
  assert.strictEqual(stopped, true, "the tap does not also open the session");
  assert.deepStrictEqual(pg.log.dialogs, ["handback-modal"]);
  assert.deepStrictEqual(pg.byId["hb-body"].querySelectorAll(".hb-rec").map((n) => n.dataset.id), ["9".repeat(32)]);
});

test("handbackview.js no longer says the view is desktop only or frozen", () => {
  const src = fs.readFileSync(path.join(STATIC, "handbackview.js"), "utf8");
  assert.doesNotMatch(src, /frozen|#340|Desktop only/i);
  assert.doesNotMatch(src, /if \(!hbDesktop\(\)\) return;/, "handbackRefresh has no phone early return");
});

test("the sessions poll: an in-place note toasts once with a Review link; the list is read once per interval, not per poll", async () => {
  const pg = page();
  const ended = { id: "s1", agent: "p", handback: { id: "h1", count: 2, in_place: true } };
  pg.ctx.handbackOnSessions([{ id: "s1", agent: "p" }]); // seeds
  await tick();
  assert.strictEqual(pg.log.api.length, 1, "the first poll reads the list");
  pg.ctx.handbackOnSessions([ended]);
  await tick();
  assert.strictEqual(pg.log.toasts.length, 1);
  assert.strictEqual(pg.log.toasts[0][0], "p: 2 files flagged for your review");
  assert.strictEqual(pg.log.toasts[0][1].warn, true);
  assert.strictEqual(pg.log.toasts[0][1].link.label, "Review");
  assert.strictEqual(pg.log.api.length, 2, "a new note reads the list again");
  pg.ctx.handbackOnSessions([ended]);
  pg.ctx.handbackOnSessions([ended]);
  await tick();
  assert.strictEqual(pg.log.toasts.length, 1, "shown once");
  assert.strictEqual(pg.log.api.length, 2, "no read per poll");
});

test("the Review link opens the panel for the note's record", async () => {
  const pg = page();
  pg.state.records = [REC({ id: "9".repeat(32), flags: [flag("x", ["archive"])] }), REC({ id: "8".repeat(32), flags: [flag("y", ["archive"])] })];
  pg.ctx.handbackToast("t", ["9".repeat(32)]);
  pg.log.toasts[0][1].link.run();
  await tick();
  assert.deepStrictEqual(pg.byId["hb-body"].querySelectorAll(".hb-rec").map((n) => n.dataset.id), ["9".repeat(32)]);
});

test("the row line shows a session's count until its records are reviewed", async () => {
  const pg = page();
  const s = { id: "s", agent: "p", handback: { id: "h1", count: 1, in_place: true } };
  assert.strictEqual(pg.ctx.handbackLine(s).textContent, "1 file flagged for your review", "before the list is known");
  pg.state.records = [REC({ id: "other", flags: [flag("x", ["archive"])] })];
  await pg.ctx.handbackRefresh();
  assert.strictEqual(pg.ctx.handbackLine(s), null, "h1 is no longer pending");
  assert.strictEqual(pg.ctx.handbackLine({ id: "t" }), null);
});

test("index.html: the panel's dialog, the sidebar entry, and the scripts in their order", () => {
  const html = fs.readFileSync(path.join(STATIC, "index.html"), "utf8");
  assert.match(html, /<dialog id="handback-modal">/);
  assert.match(html, /<span class="grow">Flagged for your review<\/span>/);
  const at = (f) => html.indexOf('<script src="/' + f + '"></script>');
  assert.match(html, /<div id="side-notices" hidden><\/div>/);
  assert.ok(!html.includes('id="side-flagged"'), "the flagged entry is a row of the notices list");
  assert.ok(at("sidenotices.js") > 0 && at("sidenotices.js") < at("handbackview.js"), "the list loads before its users");
  assert.ok(at("handbackmodel.js") > 0 && at("handbackmodel.js") < at("workhome.js"), "the model loads before workhome.js");
  assert.ok(at("handbackview.js") > 0 && at("handbackview.js") < at("app.js"), "the view loads before app.js");
});

// noteReturns cut out of app.js: a flagged return's toast links to its records, a plain one does not.
test("noteReturns: a flagged return toasts with a link; the others are plain toasts", () => {
  const src = fs.readFileSync(path.join(STATIC, "app.js"), "utf8");
  const m = /function noteReturns\(sessions\) \{[\s\S]*?\n\}\n/.exec(src);
  assert.ok(m, "noteReturns found");
  const wh = require("../static/workhome.js");
  const calls = [];
  let pollNew = false;
  const ctx = vm.createContext(Object.assign({}, wh, {
    returnsSeen: [], returnsCloneIds: [],
    showToast: (t, o) => calls.push(["toast", t, o]),
    handbackToast: (t, ids) => calls.push(["link", t, ids]),
    handbackOnSessions: () => { calls.push(["poll"]); return pollNew; },
    handbackRefresh: () => calls.push(["refresh"]),
    notHomeSeenRead: () => null, notHomeSeenWrite: () => {}, refreshProfilesQuiet: () => calls.push(["profiles"]),
  }));
  new vm.Script(m[0] + "\nglobalThis.noteReturns = noteReturns;").runInContext(ctx);
  ctx.noteReturns([
    { id: "s1", agent: "p", clone_of: "/r", return: { trigger: "exit", at: "t1", home: ["feat"], flagged: [{ id: "h1", count: 2 }] } },
    { id: "s2", agent: "q", clone_of: "/r", return: { trigger: "exit", at: "t2", home: ["x"] } },
  ]);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(calls)), [
    ["link", "p: feat came home · 2 files flagged for your review", ["h1"]],
    ["toast", "q: x came home", null], // (undefined, as JSON)
    ["refresh"],
    ["poll"],
    ["profiles"], // a clone return refreshes the badges (as before)
  ]);
});

// #424: a toast that carries a not-home count opens the home of work not home; the flagged Review link wins; the stored set is passed in.
test("noteReturns: a not-home toast links Open to the home of work not home; flagged wins; the stored set is passed to returnNews", () => {
  const src = fs.readFileSync(path.join(STATIC, "app.js"), "utf8");
  const m = /function noteReturns\(sessions\) \{[\s\S]*?\n\}\n/.exec(src);
  const wh = require("../static/workhome.js");
  const nh = [{ branch: "a", reason: "not-ff" }];
  const run = (stored, sessions) => {
    const calls = [];
    const ctx = vm.createContext(Object.assign({}, wh, {
      returnsSeen: [], returnsCloneIds: [],
      showToast: (t, o) => calls.push(["toast", t, o]),
      handbackToast: (t, ids) => calls.push(["link", t, ids]),
      handbackOnSessions: () => false, handbackRefresh: () => {},
      notHomeSeenRead: () => stored, notHomeSeenWrite: () => {}, refreshProfilesQuiet: () => {},
      openSafetyHome: async (st, c) => { calls.push(["home", st, c]); return true; },
    }));
    new vm.Script(m[0] + "\nglobalThis.noteReturns = noteReturns;").runInContext(ctx);
    ctx.noteReturns(sessions);
    return { calls, ctx };
  };
  const ses = (more) => [{ id: "s1", agent: "p", clone_of: "/r", return: Object.assign({ trigger: "exit", at: "t1", home: [], not_home: nh }, more) }];
  const a = run(null, ses());
  assert.strictEqual(a.calls[0][1], "p: 1 branch not home");
  assert.strictEqual(a.calls[0][2].link.label, "Open");
  a.calls[0][2].link.run();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(a.calls[1])), ["home", "nothome", { profile: "p" }]);
  // The stored set is passed in: the same set is silent, a changed one speaks.
  const sig = wh.notHomeSig("p", { branches: nh });
  assert.deepStrictEqual(run([sig], ses()).calls, []);
  assert.strictEqual(run([sig], ses({ not_home: [{ branch: "a", reason: "off" }] })).calls.length, 1);
  // Flagged files: the Review link wins, no second link.
  const f = run(null, ses({ flagged: [{ id: "h1", count: 1 }] }));
  assert.strictEqual(f.calls[0][0], "link");
  assert.strictEqual(f.calls.filter((c) => c[0] === "toast").length, 0);
  // A return with nothing not home stays a plain toast.
  const plain = run(null, ses({ not_home: [], home: ["x"] }));
  assert.strictEqual(plain.calls[0][2], undefined);
});

// #424: a merge refusal's toast opens the panel that holds its reason; precedence is flagged Review > merge Review > not-home Open.
test("noteReturns: a merge-refusal toast links Review to the panel of its reason, between the flagged Review and the not-home Open", () => {
  const src = fs.readFileSync(path.join(STATIC, "app.js"), "utf8");
  const m = /function noteReturns\(sessions\) \{[\s\S]*?\n\}\n/.exec(src);
  const wh = require("../static/workhome.js");
  const nh = [{ branch: "a", reason: "not-ff" }];
  const run = (sessions) => {
    const calls = [];
    const ctx = vm.createContext(Object.assign({}, wh, {
      returnsSeen: [], returnsCloneIds: [],
      showToast: (t, o) => calls.push(["toast", t, o]),
      handbackToast: (t, ids) => calls.push(["link", t, ids]),
      handbackOnSessions: () => false, handbackRefresh: () => {},
      notHomeSeenRead: () => null, notHomeSeenWrite: () => {}, refreshProfilesQuiet: () => {},
      openSafetyHome: async (st, c) => { calls.push(["home", st, c]); return true; },
    }));
    new vm.Script(m[0] + "\nglobalThis.noteReturns = noteReturns;").runInContext(ctx);
    ctx.noteReturns(sessions);
    return calls;
  };
  const ses = (more) => [{ id: "s1", agent: "p", clone_of: "/r", return: Object.assign({ trigger: "exit", at: "t1", home: ["x"] }, more) }];
  const refusal = (reason) => ({ merge: { at: "t1", branch: "feat", to: "c1", reason, paths: ["a"], merged: false } });
  const f = run(ses(refusal("flagged")));
  assert.strictEqual(f[0][0], "toast");
  assert.strictEqual(f[0][2].link.label, "Review");
  f[0][2].link.run();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(f[1])), ["home", "flagged", { sel: { cloneOf: "/r" } }]);
  const g = run(ses(refusal("guarded")));
  g[0][2].link.run();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(g[1])), ["home", "hostrun", { profile: "p", branch: "feat", of: "/r" }]);
  // the merge Review beats the not-home Open; the flagged-ids Review beats both
  const both = run(ses(Object.assign({ not_home: nh }, refusal("guarded"))));
  assert.strictEqual(both[0][2].link.label, "Review");
  both[0][2].link.run();
  assert.strictEqual(both[1][1], "hostrun");
  const top = run(ses(Object.assign({ not_home: nh, flagged: [{ id: "h1", count: 1 }] }, refusal("guarded"))));
  assert.strictEqual(top[0][0], "link");
  assert.strictEqual(top.filter((c) => c[0] === "toast").length, 0);
  // a refusal with no panel of its own: the not-home Open as before, else a plain toast
  assert.strictEqual(run(ses(Object.assign({ not_home: nh }, refusal("dirty"))))[0][2].link.label, "Open");
  assert.strictEqual(run(ses(refusal("dirty")))[0][2], undefined);
});

test("notHomeToasts: a refusal toast gets the Review link of its panel, which beats the Open link", () => {
  const src = fs.readFileSync(path.join(STATIC, "app.js"), "utf8");
  const m = /function notHomeToasts\(\) \{[\s\S]*?\n\}\n/.exec(src);
  const wh = require("../static/workhome.js");
  const calls = [];
  const merge = { at: "A", branch: "main", to: "c1", reason: "flagged", paths: ["a"], merged: false };
  const ctx = vm.createContext(Object.assign({}, wh, {
    profiles: [
      { name: "p", clone_of: "/r", not_home: { branches: [{ branch: "a", reason: "off" }], merge } },
      { name: "q", clone_of: "/s", not_home: { merge: Object.assign({}, merge, { reason: "filter" }) } },
      { name: "r", not_home: { merge: Object.assign({}, merge, { reason: "dirty" }) } },
    ],
    notHomeSeenRead: () => [], notHomeSeenWrite: () => {},
    showToast: (t, o) => calls.push([t, o]),
    openSafetyHome: async (st, c) => { calls.push(["home", st, c]); return true; },
  }));
  new vm.Script(m[0] + "\nglobalThis.notHomeToasts = notHomeToasts;").runInContext(ctx);
  ctx.notHomeToasts();
  const toasts = calls.filter((c) => c[0] !== "home");
  assert.strictEqual(toasts.length, 3);
  assert.strictEqual(toasts[0][1].link.label, "Review");
  toasts[0][1].link.run();
  toasts[1][1].link.run();
  assert.strictEqual(toasts[1][1].link.label, "Review");
  assert.strictEqual(toasts[2][1], undefined, "a refusal with no panel and no count is a plain toast");
  const homes = calls.filter((c) => c[0] === "home").map((c) => JSON.parse(JSON.stringify(c)));
  assert.deepStrictEqual(homes, [["home", "flagged", { sel: { cloneOf: "/r" } }], ["home", "hostrun", { profile: "q", branch: "main", of: "/s" }]]);
});

test("the spawn toast's return suffix leaves out an announced set and marks the one it announces", () => {
  const src = fs.readFileSync(path.join(STATIC, "app.js"), "utf8");
  const m = /function toastReturnSuffix\(s\) \{[\s\S]*?\n\}\n/.exec(src);
  assert.ok(m, "toastReturnSuffix found");
  const wh = require("../static/workhome.js");
  const nh = [{ branch: "a", reason: "not-ff" }];
  const run = (stored, ret) => {
    const writes = [];
    const ctx = vm.createContext(Object.assign({}, wh, { notHomeSeenRead: () => stored, notHomeSeenWrite: (l) => writes.push(l) }));
    new vm.Script(m[0] + "\nglobalThis.f = toastReturnSuffix;").runInContext(ctx);
    return { text: ctx.f({ agent: "p", clone: { return: ret } }), writes: JSON.parse(JSON.stringify(writes)) };
  };
  const ret = { trigger: "host", home: ["b"], not_home: nh };
  const sig = wh.notHomeSig("p", { branches: nh });
  const first = run(["x@"], ret);
  assert.strictEqual(first.text, " \u00b7 p: b came home \u00b7 1 branch not home");
  assert.deepStrictEqual(first.writes, [["x@", sig]]);
  const again = run(["x@", sig], ret);
  assert.strictEqual(again.text, " \u00b7 p: b came home");
  assert.deepStrictEqual(again.writes, []);
  assert.deepStrictEqual(run(null, ret).writes, [], "no stored list: the next load seeds it whole");
  assert.deepStrictEqual(run(["x@"], { trigger: "idle", home: [], not_home: nh }).writes, [], "an idle return marks nothing");
});

test("noteReturns: the stored list gets each sig once", () => {
  const src = fs.readFileSync(path.join(STATIC, "app.js"), "utf8");
  const m = /function noteReturns\(sessions\) \{[\s\S]*?\n\}\n/.exec(src);
  const wh = require("../static/workhome.js");
  const writes = [];
  const ctx = vm.createContext(Object.assign({}, wh, {
    returnsSeen: [], returnsCloneIds: [], showToast: () => {}, handbackToast: () => {}, handbackRefresh: () => {},
    handbackOnSessions: () => false, refreshProfilesQuiet: () => {},
    notHomeSeenRead: () => ["x@", wh.notHomeSig("p", { branches: [] })], notHomeSeenWrite: (l) => writes.push(l),
    openSafetyHome: async () => true,
  }));
  new vm.Script(m[0] + "\nglobalThis.noteReturns = noteReturns;").runInContext(ctx);
  // A return with no branches left behind marks the empty-set sig, which the list already holds.
  ctx.noteReturns([{ id: "s1", agent: "p", clone_of: "/r", return: { trigger: "exit", at: "t1", home: ["b"], not_home: [] } }]);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(writes)), [["x@", wh.notHomeSig("p", { branches: [] })]]);
});

test("notHomeToasts: each profile-load toast gets the same Open link; a refusal-only toast has none", () => {
  const src = fs.readFileSync(path.join(STATIC, "app.js"), "utf8");
  const m = /function notHomeToasts\(\) \{[\s\S]*?\n\}\n/.exec(src);
  assert.ok(m, "notHomeToasts found");
  const wh = require("../static/workhome.js");
  const calls = [];
  const ctx = vm.createContext(Object.assign({}, wh, {
    profiles: [{ name: "p", not_home: { branches: [{ branch: "a", reason: "off" }] } }],
    notHomeSeenRead: () => [], notHomeSeenWrite: () => {},
    showToast: (t, o) => calls.push([t, o]),
    openSafetyHome: async (st, c) => { calls.push(["home", st, c]); return true; },
  }));
  new vm.Script(m[0] + "\nglobalThis.notHomeToasts = notHomeToasts;").runInContext(ctx);
  ctx.notHomeToasts();
  assert.strictEqual(calls[0][0], "p: 1 branch not home");
  assert.strictEqual(calls[0][1].link.label, "Open");
  calls[0][1].link.run();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(calls[1])), ["home", "nothome", { profile: "p" }]);
});

// Item 12: the profile badge counts flags from an in-place scan too, so a new in-place note refreshes the profiles.
test("noteReturns refreshes the profiles quietly when handbackOnSessions reports a new in-place note", () => {
  const src = fs.readFileSync(path.join(STATIC, "app.js"), "utf8");
  const m = /function noteReturns\(sessions\) \{[\s\S]*?\n\}\n/.exec(src);
  const wh = require("../static/workhome.js");
  for (const [fresh, want] of [[true, 1], [false, 0]]) {
    let profiles = 0;
    const ctx = vm.createContext(Object.assign({}, wh, {
      returnsSeen: [], returnsCloneIds: [],
      showToast: () => {}, handbackToast: () => {}, handbackRefresh: () => {},
      handbackOnSessions: () => fresh,
      notHomeSeenRead: () => null, notHomeSeenWrite: () => {}, refreshProfilesQuiet: () => { profiles++; },
    }));
    new vm.Script(m[0] + "\nglobalThis.noteReturns = noteReturns;").runInContext(ctx);
    ctx.noteReturns([{ id: "s1", agent: "p", handback: { id: "h1", count: 1, in_place: true } }]);
    assert.strictEqual(profiles, want, "fresh=" + fresh);
  }
});

// --- "Runs on the host by itself" (#405) ---------------------------------------------------------

const CLONE = (more) => REC(Object.assign({ kind: "clone", workspace: "", clone_of: "/r", branch: "feat", flags: [flag("x", ["archive"])] }, more));
const HF = (rows, more) => Object.assign({ profile: "p", branch: "feat", base: "main", rows, more: 0 }, more);
const hfr = (path, kind) => ({ path, kind: kind || "agent" });
const FORBIDDEN = /\b(clean|safe|no threats)\b/i;

test("a clone record gets the section above its flags, fetched by record id, with the exact title and subline", async () => {
  const pg = page();
  pg.state.records = [CLONE({ flags: [flag("bin/tool", ["executable"])] })];
  pg.state.review = HF([hfr(".mcp.json", "mcp"), hfr("CLAUDE.md", "agent")]);
  await pg.ctx.openHandback();
  await tick();
  assert.deepStrictEqual(pg.log.api.filter((a) => a[0].startsWith("/api/clone-review")), [["/api/clone-review?record=" + "a".repeat(32), "GET"]]);
  const sec = pg.byId["hb-body"].querySelector(".hb-host");
  assert.ok(sec);
  assert.strictEqual(sec.querySelector(".hb-host-h").textContent, "Runs on the host by itself");
  assert.strictEqual(sec.querySelector(".hb-host-sub").textContent, "Host tools load or run these without asking. Open each and check it.");
  const rows = sec.querySelectorAll(".hb-hf");
  assert.deepStrictEqual(rows.map((r) => r.getAttribute("data-hf-path")), [".mcp.json", "CLAUDE.md"]);
  assert.deepStrictEqual(rows.map((r) => r.querySelector(".hb-path").textContent), [".mcp.json", "CLAUDE.md"]);
  assert.deepStrictEqual(rows.map((r) => r.querySelector(".hb-why").textContent), ["MCP server config: starts programs", "Agent instructions or settings (Claude Code and others)"]);
  // Above the #346 flags: the section comes before the flag list in the record.
  const rec = pg.byId["hb-body"].querySelector(".hb-rec");
  const kids = rec.children.map((c) => c.className.split(" ")[0]);
  assert.ok(kids.indexOf("hb-host") >= 0 && kids.indexOf("hb-host") < kids.indexOf("hb-list"), kids.join());
  assert.strictEqual(rec.querySelectorAll(".hb-file").length, 1, "the flag row is still there, and is not a guard row");
  assert.strictEqual(rec.querySelectorAll(".hb-hf").length, 2);
});

test("while the list loads the section says Checking…; an in-place record has no section and asks for nothing", async () => {
  const pg = page();
  let release;
  pg.state.review = () => new Promise((r) => { release = r; });
  pg.state.records = [CLONE({ id: "c".repeat(32), flags: [flag("x", ["archive"])] }), REC({ id: "d".repeat(32), flags: [flag("y", ["archive"])] })];
  await pg.ctx.openHandback();
  await tick();
  const secs = pg.byId["hb-body"].querySelectorAll(".hb-host");
  assert.strictEqual(secs.length, 1, "only the clone record");
  assert.match(secs[0].textContent, /Checking…/);
  assert.strictEqual(secs[0].querySelectorAll(".hb-hf").length, 0);
  assert.deepStrictEqual(pg.log.api.filter((a) => a[0].startsWith("/api/clone-review")).length, 1);
  release(HF([hfr("a")]));
  await tick();
  assert.doesNotMatch(secs[0].textContent, /Checking…/);
  assert.strictEqual(secs[0].querySelectorAll(".hb-hf").length, 1);
});

test("20 rows are shown, the rest sit behind a <details> 'and N more'", async () => {
  const pg = page();
  pg.state.records = [CLONE()];
  pg.state.review = HF(Array.from({ length: 27 }, (_, i) => hfr("f/" + i, "env")));
  await pg.ctx.openHandback();
  await tick();
  const sec = pg.byId["hb-body"].querySelector(".hb-host");
  const det = sec.querySelector("details");
  assert.ok(det);
  assert.strictEqual(det.querySelector("summary").textContent, "and 7 more");
  assert.strictEqual(sec.querySelectorAll(".hb-hf").length, 27);
  assert.strictEqual(det.querySelectorAll(".hb-hf").length, 7);
  assert.deepStrictEqual(det.querySelectorAll(".hb-hf").map((r) => r.getAttribute("data-hf-path"))[0], "f/20");
});

test("exactly 20 rows have no fold; rows the server cut say so", async () => {
  const pg = page();
  pg.state.records = [CLONE()];
  pg.state.review = HF(Array.from({ length: 20 }, (_, i) => hfr("f/" + i)));
  await pg.ctx.openHandback();
  await tick();
  assert.strictEqual(pg.byId["hb-body"].querySelectorAll(".hb-host details").length, 0);
  pg.state.review = HF([hfr("only")], { more: 3 });
  await pg.ctx.openHandback();
  await tick();
  const sec = pg.byId["hb-body"].querySelector(".hb-host");
  assert.strictEqual(sec.querySelector(".hb-host-cut").textContent, "3 more are not listed here.");
  assert.doesNotMatch(sec.textContent, /and 3 more/);
});

test("an empty list says the exact sentence; an error says its sentence and never 'None found'", async () => {
  const pg = page();
  pg.state.records = [CLONE()];
  pg.state.review = HF([]);
  await pg.ctx.openHandback();
  await tick();
  assert.strictEqual(pg.byId["hb-body"].querySelector(".hb-host .hb-host-empty").textContent, "None found in this branch's changes.");
  pg.state.review = HF([], { error: "could not read .mcp.json: too large" });
  await pg.ctx.openHandback();
  await tick();
  const sec = pg.byId["hb-body"].querySelector(".hb-host");
  assert.strictEqual(sec.querySelector(".hb-host-err").textContent, "could not read .mcp.json: too large");
  assert.doesNotMatch(sec.textContent, /None found/);
  assert.strictEqual(sec.querySelectorAll(".hb-hf").length, 0);
});

test("a request that fails is a sentence, not an empty list", async () => {
  const pg = page();
  pg.state.records = [CLONE()];
  pg.state.review = () => { throw Object.assign(new Error("server said no"), { status: 500 }); };
  await pg.ctx.openHandback();
  await tick();
  const sec = pg.byId["hb-body"].querySelector(".hb-host");
  assert.match(sec.querySelector(".hb-host-err").textContent, /Could not check the files that run on the host by themselves: server said no/);
  assert.doesNotMatch(sec.textContent, /None found/);
});

test("a hostile path is text; the section never says safe or clean", async () => {
  const evil = "--output=/tmp/x\n<img src=x onerror=alert(1)>/<b>";
  const pg = page();
  pg.state.records = [CLONE()];
  pg.state.review = HF([hfr(evil, "agent"), hfr("../x", "weird-kind")]);
  await pg.ctx.openHandback();
  await tick();
  const sec = pg.byId["hb-body"].querySelector(".hb-host");
  const row = sec.querySelectorAll(".hb-hf")[0];
  assert.strictEqual(row.getAttribute("data-hf-path"), evil);
  assert.strictEqual(row.querySelector(".hb-path").textContent, evil);
  assert.deepStrictEqual(row.querySelector(".hb-path").children.map((c) => c.tag), ["button"], "the path cell holds the button and nothing else");
  assert.strictEqual(row.querySelector(".hb-path").children[0].children.length, 0, "the path is the button's text, not markup");
  let tags = [];
  const walk = (n) => { tags.push(n.tag); (n.children || []).forEach(walk); };
  walk(sec);
  assert.ok(!tags.includes("img") && !tags.includes("b"), tags.join());
  assert.strictEqual(sec.querySelectorAll(".hb-hf")[1].querySelector(".hb-why").textContent, "Host tools load or run it by themselves");
  assert.doesNotMatch(sec.textContent.replace(evil, ""), FORBIDDEN);
});

test("a single {profile, branch} selection still says its title, subline and footer in its own section", async () => {
  const pg = page();
  pg.state.review = HF([hfr("CLAUDE.md")]);
  await pg.ctx.openHandback({ profile: "p", branch: "feat" });
  await tick();
  const body = pg.byId["hb-body"];
  assert.deepStrictEqual(body.querySelectorAll(".hb-host-h").map((h) => h.textContent), ["Changes", "Runs on the host by itself"]);
  assert.strictEqual(body.querySelectorAll(".hb-host-sub").length, 1);
  assert.strictEqual(body.querySelectorAll(".hb-foot").length, 1);
});

test("a {profile, branch} selection opens the panel with the section for that branch and no record", async () => {
  const pg = page();
  pg.state.records = [CLONE({ id: "e".repeat(32) })];
  pg.state.review = HF([hfr("CLAUDE.md", "agent")], { branch: "feat/x y" });
  await pg.ctx.openHandback({ profile: "p q", branch: "feat/x y" });
  await tick();
  assert.deepStrictEqual(pg.log.dialogs, ["handback-modal"]);
  assert.deepStrictEqual(pg.log.api.filter((a) => a[0].startsWith("/api/clone-review")), [["/api/clone-review/changes?profile=p%20q&branch=feat%2Fx%20y", "GET"], ["/api/clone-review?profile=p%20q&branch=feat%2Fx%20y", "GET"]]);
  const body = pg.byId["hb-body"];
  assert.strictEqual(body.querySelectorAll(".hb-rec").length, 1);
  assert.strictEqual(body.querySelector(".hb-head").textContent, "box/feat/x y");
  assert.strictEqual(body.querySelectorAll(".hb-host .hb-hf").length, 1);
  assert.strictEqual(body.querySelectorAll(".hb-reviewed").length, 0, "nothing to mark reviewed");
  assert.strictEqual(body.querySelectorAll(".hb-file").length, 0);
  assert.doesNotMatch(body.textContent, FORBIDDEN);
});

// --- the Changes section (#426): what the branch changes, first in the panel at a branch --------------------------------

const CH = (commits, files, more) => Object.assign({ base: "main", commits, commits_cut: false, files, files_cut: false }, more);
const cm = (id, subject) => ({ id, subject });
const fl = (path, status) => ({ path, status: status || "M" });

test("the panel at a branch reads the branch's changes first and draws its commits and files above the host-run section", async () => {
  const pg = page();
  pg.state.review = HF([hfr("CLAUDE.md", "agent")]);
  pg.state.changes = CH([cm("0123456789abcdef", "Fix the thing"), cm("fedcba9876543210", "Add the other")], [fl("a/b.go", "M"), fl("new.txt", "A"), fl("gone.md", "D")]);
  await pg.ctx.openHandback({ profile: "p q", branch: "feat/x", of: "/r" });
  await tick();
  assert.strictEqual(pg.log.api[0][0], "/api/clone-review/changes?profile=p%20q&branch=feat%2Fx", "the first read, by profile and branch");
  const body = pg.byId["hb-body"];
  const secs = body.querySelector(".hb-rec").children.filter((c) => c.tag === "section");
  assert.ok(secs[0].className.split(" ").includes("hb-changes"), "Changes is the first section");
  assert.ok(secs[1].className.split(" ").includes("hb-host"), "then the host-run section");
  assert.strictEqual(secs[0].querySelector(".hb-host-h").textContent, "Changes");
  const heads = secs[0].querySelectorAll(".hb-chg-h").map((h) => h.textContent);
  assert.deepStrictEqual(heads, ["2 commits not on main", "3 files changed"]);
  assert.deepStrictEqual(secs[0].querySelectorAll(".hb-cid").map((n) => n.textContent), ["01234567", "fedcba98"], "ids are short");
  assert.deepStrictEqual(secs[0].querySelectorAll(".hb-csub").map((n) => n.textContent), ["Fix the thing", "Add the other"]);
  assert.deepStrictEqual(secs[0].querySelectorAll(".hb-chg-st").map((n) => n.textContent), ["modified", "added", "deleted"]);
  assert.deepStrictEqual(secs[0].querySelectorAll("button.hb-open").map((n) => n.textContent), ["a/b.go", "new.txt", "gone.md"]);
});

test("a changed file opens the read-only viewer at that path, with the base the review named and the way back", async () => {
  const pg = page();
  pg.state.review = HF([]);
  pg.state.changes = CH([], [fl("src/<b>.go")]);
  await pg.ctx.openHandback({ profile: "p", branch: "feat", of: "/r" });
  await tick();
  pg.byId["hb-body"].querySelector(".hb-changes button.hb-open").click();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(pg.log.opened)), [{ profile: "p", of: "/r", branch: "feat", base: "main", path: "src/<b>.go", back: { profile: "p", branch: "feat" } }]);
});

test("a changed file clicked before the answers arrive still opens, and the changes answer fills in the base", async () => {
  const pg = page();
  let release;
  pg.state.changes = () => new Promise((r) => { release = () => r(CH([], [fl("a")], { base: "dev" })); });
  pg.state.review = HF([], { base: "" });
  await pg.ctx.openHandback({ profile: "p", branch: "feat" });
  await tick();
  assert.match(pg.byId["hb-body"].querySelector(".hb-changes").textContent, /Loading the changes/);
  release();
  await tick();
  pg.byId["hb-body"].querySelector(".hb-changes button.hb-open").click();
  assert.strictEqual(pg.log.opened[0].base, "dev");
});

test("commit subjects and paths are text: an <img> stays characters, invisible and direction characters are marked", async () => {
  const pg = page();
  const evil = "<img src=x onerror=alert(1)>";
  const bidi = "docs/CLAUDE\u202E.md\u{E0041}";
  pg.state.review = HF([]);
  pg.state.changes = CH([cm("abc", evil), cm("def", "trick\u202Esubject")], [fl(evil), fl(bidi)]);
  await pg.ctx.openHandback({ profile: "p", branch: "feat" });
  await tick();
  const sec = pg.byId["hb-body"].querySelector(".hb-changes");
  assert.strictEqual(sec.querySelectorAll("img").length, 0, "no element made from a box string");
  assert.strictEqual(sec.querySelectorAll(".hb-csub")[0].textContent, evil);
  assert.deepStrictEqual(sec.querySelectorAll(".hb-csub")[1].querySelectorAll(".inv-mark").map((m) => m.textContent), ["<U+202E>"]);
  const btns = sec.querySelectorAll("button.hb-open");
  assert.strictEqual(btns[0].textContent, evil);
  assert.deepStrictEqual(btns.map((b) => Object.keys(b.attrs)), [[], []], "no box string in an attribute");
  assert.deepStrictEqual(btns[1].querySelectorAll(".inv-mark").map((m) => m.textContent), ["<U+202E>", "<U+E0041>"]);
  btns[1].click();
  assert.strictEqual(pg.log.opened[0].path, bidi, "the click keeps the real path");
});

test("a cut commit list and a cut file list say so; a long list folds after 20 rows", async () => {
  const pg = page();
  pg.state.review = HF([]);
  const commits = []; for (let i = 0; i < 200; i++) commits.push(cm("c" + i, "s" + i));
  const files = []; for (let i = 0; i < 25; i++) files.push(fl("f" + i));
  pg.state.changes = CH(commits, files, { commits_cut: true, files_cut: true });
  await pg.ctx.openHandback({ profile: "p", branch: "feat" });
  await tick();
  const sec = pg.byId["hb-body"].querySelector(".hb-changes");
  assert.deepStrictEqual(sec.querySelectorAll(".hb-chg-h").map((h) => h.textContent), ["200 commits not on main", "25 files changed"]);
  assert.deepStrictEqual(sec.querySelectorAll(".hb-chg-cut").map((n) => n.textContent), ["The newest 200 commits are listed; more are not.", "The first 25 files are listed; more are not."]);
  const folds = sec.querySelectorAll("details.hb-host-more");
  assert.deepStrictEqual(folds.map((d) => d.querySelector("summary").textContent), ["and 180 more", "and 5 more"]);
  assert.strictEqual(sec.querySelectorAll("button.hb-open").length, 25, "every listed file is a button, folded or not");
});

test("no commits and no files say so; a failed request is its sentence, not an empty list", async () => {
  const pg = page();
  pg.state.review = HF([]);
  await pg.ctx.openHandback({ profile: "p", branch: "feat" });
  await tick();
  const sec = pg.byId["hb-body"].querySelector(".hb-changes");
  assert.deepStrictEqual(sec.querySelectorAll(".hb-chg-empty").map((n) => n.textContent), ["No commits that are not on main.", "No changed files."]);
  const bad = page();
  bad.state.review = HF([]);
  bad.state.fail = { when: (p) => p.startsWith("/api/clone-review/changes"), err: Object.assign(new Error("not found"), { status: 404 }) };
  await bad.ctx.openHandback({ profile: "p", branch: "feat" });
  await tick();
  const s2 = bad.byId["hb-body"].querySelector(".hb-changes");
  assert.strictEqual(s2.querySelector(".hb-host-err").textContent, "Could not list the changes: not found");
  assert.strictEqual(s2.querySelectorAll(".hb-chg-empty").length, 0, "an error is never painted as nothing");
  assert.ok(bad.byId["hb-body"].querySelector(".hb-host"), "the host-run section still loads");
});

test("the several-branch panel (the phone's line) lists host-run files only: no changes request per branch", async () => {
  const pg = page();
  pg.state.review = HF([hfr("a")]);
  await pg.ctx.openHandback({ profile: "p", branches: ["a", "b"] });
  await tick();
  assert.strictEqual(pg.log.api.filter((a) => a[0].startsWith("/api/clone-review/changes")).length, 0);
  assert.strictEqual(pg.byId["hb-body"].querySelectorAll(".hb-changes").length, 0);
});

test("the changes request waits for the server's 30 s, and a record's panel does not read the changes", async () => {
  const pg = page();
  pg.state.review = HF([]);
  await pg.ctx.openHandback({ profile: "p", branch: "feat" });
  await tick();
  assert.ok(pg.log.deadlines.includes(35000), "the server's 30 s plus a margin to read its sentence");
  const rec = page();
  rec.state.records = [CLONE()];
  rec.state.review = HF([]);
  await rec.ctx.openHandback();
  await tick();
  assert.strictEqual(rec.log.api.filter((a) => a[0].startsWith("/api/clone-review/changes")).length, 0, "no profile to ask by");
});

test("a branch selection reads the review without the pending list, and a newer open wins over a slow one", async () => {
  const pg = page();
  const waits = [];
  pg.state.review = (p) => new Promise((r) => waits.push([p, r]));
  const first = pg.ctx.openHandback({ profile: "p", branch: "one" });
  await tick();
  const second = pg.ctx.openHandback({ profile: "p", branch: "two" });
  await tick();
  waits[1][1](HF([hfr("two-file")]));
  waits[0][1](HF([hfr("one-file")]));
  await Promise.all([first, second]);
  await tick();
  assert.deepStrictEqual(pg.byId["hb-body"].querySelectorAll(".hb-hf").map((r) => r.getAttribute("data-hf-path")), ["two-file"]);
  assert.strictEqual(pg.log.api.filter((a) => a[0] === "/api/handback").length, 0);
});

test("no innerHTML in handbackview.js or handbackmodel.js", () => {
  for (const f of ["handbackview.js", "handbackmodel.js"]) {
    const src = fs.readFileSync(path.join(STATIC, f), "utf8").replace(/\/\/.*$/gm, "");
    assert.ok(!/innerHTML|insertAdjacentHTML|outerHTML/.test(src), f);
  }
});

// --- one click to the viewer (#405 Task 4) ------------------------------------------------------

const openBtn = (row) => row.querySelector("button");

test("a guard row is a button that opens that file by record, with the base and the way back", async () => {
  const pg = page();
  const id = "a".repeat(32);
  pg.state.records = [CLONE()];
  pg.state.review = HF([hfr(".mcp.json", "mcp"), hfr("CLAUDE.md", "agent")]);
  await pg.ctx.openHandback();
  await tick();
  const rows = pg.byId["hb-body"].querySelectorAll(".hb-hf");
  assert.deepStrictEqual(rows.map((r) => openBtn(r).tag), ["button", "button"]);
  assert.deepStrictEqual(rows.map((r) => openBtn(r).textContent), [".mcp.json", "CLAUDE.md"], "the path is the button's text");
  assert.deepStrictEqual(rows.map((r) => r.querySelector(".hb-path").textContent), [".mcp.json", "CLAUDE.md"]);
  assert.strictEqual(openBtn(rows[0]).type, "button");
  openBtn(rows[1]).click();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(pg.log.opened)), [{ record: id, profile: "p", of: "/r", branch: "feat", base: "main", path: "CLAUDE.md", back: id }]);
});

test("rows folded under 'and N more' open the viewer too", async () => {
  const pg = page();
  pg.state.records = [CLONE()];
  pg.state.review = HF(Array.from({ length: 22 }, (_, i) => hfr("f" + i)));
  await pg.ctx.openHandback();
  await tick();
  const folded = pg.byId["hb-body"].querySelector(".hb-host-more").querySelectorAll(".hb-hf");
  assert.strictEqual(folded.length, 2);
  openBtn(folded[1]).click();
  assert.strictEqual(pg.log.opened[0].path, "f21");
});

test("a #346 flag row of a clone record is a button too, with no data-hf-path (that marks guard rows only)", async () => {
  const pg = page();
  const id = "a".repeat(32);
  pg.state.records = [CLONE({ branch: "box/feat", flags: [flag("bin/tool", ["executable"]), flag("<b>x.sh", ["exec-script"])] })];
  pg.state.review = HF([hfr("CLAUDE.md")]);
  await pg.ctx.openHandback();
  await tick();
  const rows = pg.byId["hb-body"].querySelectorAll(".hb-file");
  assert.strictEqual(rows.length, 2);
  assert.deepStrictEqual(rows.map((r) => openBtn(r).textContent), ["bin/tool", "<b>x.sh"]);
  assert.strictEqual(pg.byId["hb-body"].querySelectorAll(".hb-file[data-hf-path]").length, 0);
  assert.strictEqual(pg.byId["hb-body"].querySelectorAll("[data-hf-path]").length, 1, "only the one guard row");
  openBtn(rows[1]).click();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(pg.log.opened[0])), { record: id, profile: "p", of: "/r", branch: "feat", base: "main", path: "<b>x.sh", back: id });
});

test("a flag row clicked before the host-run list has loaded still opens: the record's branch, the base said as unknown", async () => {
  const pg = page();
  pg.state.review = () => new Promise(() => {});
  pg.state.records = [CLONE({ branch: "box/feat", flags: [flag("bin/tool", ["executable"])] })];
  await pg.ctx.openHandback();
  await tick();
  openBtn(pg.byId["hb-body"].querySelector(".hb-file")).click();
  const q = JSON.parse(JSON.stringify(pg.log.opened[0]));
  assert.deepStrictEqual([q.record, q.branch, q.base, q.path], ["a".repeat(32), "feat", "", "bin/tool"]);
});

test("a flag row after a failed host-run list opens with the record's branch and no base", async () => {
  const pg = page();
  pg.state.review = { error: "git failed" };
  pg.state.records = [CLONE({ branch: "feat", flags: [flag("bin/tool", ["executable"])] })];
  await pg.ctx.openHandback();
  await tick();
  openBtn(pg.byId["hb-body"].querySelector(".hb-file")).click();
  const q = pg.log.opened[0];
  assert.deepStrictEqual([q.branch, q.base], ["feat", ""]);
});

test("flag rows inside a folder group open the viewer", async () => {
  const pg = page();
  pg.state.review = HF([]);
  const many = Array.from({ length: 22 }, (_, i) => flag("dist/f" + i + ".bin", ["archive"]));
  pg.state.records = [CLONE({ flags: many })];
  await pg.ctx.openHandback();
  await tick();
  const grouped = pg.byId["hb-body"].querySelectorAll(".hb-gd .hb-file");
  assert.ok(grouped.length > 0, "the 22 files fold into a folder group");
  openBtn(grouped[0]).click();
  assert.match(pg.log.opened[0].path, /^dist\/f\d+\.bin$/);
});

test("an in-place record's flag rows are not buttons (out of scope: there is no branch to diff)", async () => {
  const pg = page();
  pg.state.records = [REC({ flags: [flag("a.pdf", ["extension-mismatch"])] })];
  await pg.ctx.openHandback();
  assert.strictEqual(pg.byId["hb-body"].querySelectorAll("button.hb-open").length, 0);
  assert.strictEqual(pg.byId["hb-body"].querySelector(".hb-path").textContent, "a.pdf");
});

test("a branch selection's rows open by profile and branch, going back to that selection", async () => {
  const pg = page();
  pg.state.review = HF([hfr("CLAUDE.md")]);
  await pg.ctx.openHandback({ profile: "p", branch: "feat" });
  await tick();
  openBtn(pg.byId["hb-body"].querySelector(".hb-hf")).click();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(pg.log.opened)), [{ profile: "p", of: "", branch: "feat", base: "main", path: "CLAUDE.md", back: { profile: "p", branch: "feat" } }]);
});

test("a branch selection that knows its repo opens by it, and the list's own answer fills it in when it did not", async () => {
  const pg = page();
  pg.state.review = HF([hfr("CLAUDE.md")]);
  await pg.ctx.openHandback({ profile: "p", branch: "feat", of: "/known" });
  await tick();
  openBtn(pg.byId["hb-body"].querySelector(".hb-hf")).click();
  assert.strictEqual(pg.log.opened[0].of, "/known", "the came-home list's repo");
  const pg2 = page();
  pg2.state.review = HF([hfr("CLAUDE.md")], { repo: "/from-answer", tip: "0123abcd" });
  await pg2.ctx.openHandback({ profile: "p", branch: "feat" });
  await tick();
  openBtn(pg2.byId["hb-body"].querySelector(".hb-hf")).click();
  assert.strictEqual(pg2.log.opened[0].of, "/from-answer", "the answer names the repo it read");
});

test("a hostile path stays text in the button and goes to the viewer as data", async () => {
  const pg = page();
  const evil = "--output=x\n<img src=x onerror=alert(1)>";
  pg.state.records = [CLONE({ flags: [flag(evil, ["executable"])] })];
  pg.state.review = HF([hfr(evil)]);
  await pg.ctx.openHandback();
  await tick();
  const body = pg.byId["hb-body"];
  const btns = body.querySelectorAll("button.hb-open");
  assert.deepStrictEqual(btns.map((b) => b.textContent), [evil, evil]);
  assert.ok(btns.every((b) => b.children.length === 0));
  assert.deepStrictEqual(btns.map((b) => Object.keys(b.attrs)), [[], []], "no box string in a button's attributes");
  btns[0].click();
  assert.strictEqual(pg.log.opened[0].path, evil);
});

test("the review request waits longer than the server's 20 s", async () => {
  const pg = page();
  pg.state.records = [CLONE()];
  pg.state.review = HF([]);
  await pg.ctx.openHandback();
  await pg.ctx.openHandback({ profile: "p", branch: "feat" });
  await tick();
  const waits = pg.log.deadlines.filter((ms) => ms > 8000);
  assert.deepStrictEqual(waits, [25000, 35000, 25000], "the record's review, then the branch's changes (30 s server) and its review");
});

test("a path with invisible or direction-changing characters is shown with markers in every row that lists it", async () => {
  const pg = page();
  const evil = "docs/CLAUDE\u202E.md\u{E0041}";
  const shown = "docs/CLAUDE<U+202E>.md<U+E0041>";
  pg.state.records = [CLONE({ flags: [flag(evil, ["executable"])] })];
  pg.state.review = HF([hfr(evil)]);
  await pg.ctx.openHandback();
  await tick();
  const btns = pg.byId["hb-body"].querySelectorAll("button.hb-open");
  assert.deepStrictEqual(btns.map((b) => b.textContent), [shown, shown], "the guard row and the #346 row");
  assert.deepStrictEqual(btns.map((b) => b.querySelectorAll(".inv-mark").map((m) => m.textContent)), [["<U+202E>", "<U+E0041>"], ["<U+202E>", "<U+E0041>"]]);
  assert.strictEqual(pg.byId["hb-body"].querySelector(".hb-hf").dataset.hfPath, evil, "the row's data and the click keep the real path");
  btns[0].click();
  assert.strictEqual(pg.log.opened[0].path, evil);
  // A row with no way to open it (an in-place record) is plain text with the same markers.
  const pg2 = page();
  pg2.state.records = [REC({ flags: [flag(evil, ["extension-mismatch"])] })];
  await pg2.ctx.openHandback();
  assert.strictEqual(pg2.byId["hb-body"].querySelector(".hb-path").textContent, shown);
});

// --- the phone's host-run line and the multi-branch panel (#405) -----------------------------------

const hrRow = (host_run, more) => Object.assign({ id: "s", agent: "dev", clone_of: "/h/r", return: { profile: "p1", host_run } }, more);

test("handbackHostRunLine: null when nothing came home with host-run files", () => {
  const pg = page();
  assert.strictEqual(pg.ctx.handbackHostRunLine({ id: "s", agent: "dev" }), null);
  assert.strictEqual(pg.ctx.handbackHostRunLine(hrRow([])), null);
  assert.strictEqual(pg.ctx.handbackHostRunLine(hrRow([{ branch: "a", count: 1 }], { return: { profile: "p1", host_run: [{ branch: "a", count: 1 }], flagged: [{ id: "i", branch: "box/a", count: 1 }] } })), null, "a flagged branch is the flagged line's");
});

test("handbackHostRunLine: a button whose text is set with textContent, even for a hostile branch name; the tap opens the branch and stops the row's own click", async () => {
  const pg = page();
  pg.state.width = 390;
  const evil = "x<img src=x onerror=alert(1)>";
  pg.state.review = HF([hfr("CLAUDE.md")], { branch: evil });
  const line = pg.ctx.handbackHostRunLine(hrRow([{ branch: evil, count: 1 }]));
  assert.ok(line);
  assert.strictEqual(line.tag, "button");
  assert.strictEqual(line.type, "button");
  assert.strictEqual(line.className, "sub hb-line hb-host");
  assert.strictEqual(line.textContent, "Runs on the host by itself: 1");
  assert.strictEqual(line.children.length, 0, "text, not markup");
  assert.strictEqual(line.title, "Open the files that run on the host by themselves");
  let stopped = false;
  line.onclick({ stopPropagation() { stopped = true; } });
  await tick();
  assert.strictEqual(stopped, true, "the tap does not also open the session");
  assert.deepStrictEqual(pg.log.dialogs, ["handback-modal"]);
  const body = pg.byId["hb-body"];
  assert.strictEqual(body.querySelector(".hb-head").textContent, "box/" + evil, "the branch name is text in the heading");
  assert.strictEqual(body.querySelector(".hb-head").children.length, 0);
  assert.deepStrictEqual(pg.log.api.filter((a) => a[0].startsWith("/api/clone-review")), [["/api/clone-review/changes?profile=p1&branch=" + encodeURIComponent(evil), "GET"], ["/api/clone-review?profile=p1&branch=" + encodeURIComponent(evil), "GET"]]);
  assert.strictEqual(pg.log.api.filter((a) => a[0] === "/api/handback").length, 0, "no record is needed");
  // Its rows open the viewer for that branch, and the repo the row knew is passed on.
  openBtn(body.querySelector(".hb-hf")).click();
  assert.strictEqual(pg.log.opened[0].of, "/h/r");
});

test("a {profile, branches} selection renders one section per branch in the same panel, each read by its own request", async () => {
  const pg = page();
  pg.state.review = (p) => HF([hfr(p.includes("branch=b2") ? "two.json" : "one.json")], { branch: p.includes("branch=b2") ? "b2" : "b1" });
  await pg.ctx.openHandback({ profile: "p q", branches: ["b1", "b2"], of: "/h/r" });
  await tick();
  assert.deepStrictEqual(pg.log.dialogs, ["handback-modal"]);
  assert.deepStrictEqual(pg.log.api.filter((a) => a[0].startsWith("/api/clone-review")),
    [["/api/clone-review?profile=p%20q&branch=b1", "GET"], ["/api/clone-review?profile=p%20q&branch=b2", "GET"]]);
  const body = pg.byId["hb-body"];
  assert.deepStrictEqual(body.querySelectorAll(".hb-head").map((h) => h.textContent), ["box/b1", "box/b2"]);
  // The fixed sentences are said once for the whole panel, not once per branch.
  assert.deepStrictEqual(body.querySelectorAll(".hb-host-h").map((h) => h.textContent), ["Runs on the host by itself"]);
  assert.deepStrictEqual(body.querySelectorAll(".hb-host-sub").map((h) => h.textContent), ["Host tools load or run these without asking. Open each and check it."]);
  assert.deepStrictEqual(body.querySelectorAll(".hb-foot").map((h) => h.textContent), ["This is not a malware scan."]);
  assert.strictEqual(body.querySelectorAll(".hb-host-body").length, 2, "each branch keeps its own rows");
  assert.deepStrictEqual(body.querySelectorAll(".hb-hf").map((r) => r.getAttribute("data-hf-path")), ["one.json", "two.json"]);
  assert.strictEqual(body.querySelectorAll(".hb-reviewed").length, 0);
  assert.doesNotMatch(body.textContent, FORBIDDEN);
  // Back to review from a file reopens this same list of branches.
  openBtn(body.querySelectorAll(".hb-hf")[1]).click();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(pg.log.opened[0].back)), { profile: "p q", branches: ["b1", "b2"], of: "/h/r" });
  assert.strictEqual(pg.log.opened[0].branch, "b2");
});

test("a branches selection with an empty or non-string entry is not a branch selection; the single form still works", async () => {
  const pg = page();
  pg.state.review = HF([hfr("CLAUDE.md")]);
  await pg.ctx.openHandback({ profile: "p", branches: [] });
  await pg.ctx.openHandback({ profile: "p", branches: ["a", ""] });
  await pg.ctx.openHandback({ profile: "p", branches: ["a", 3] });
  assert.strictEqual(pg.log.api.filter((a) => a[0].startsWith("/api/clone-review")).length, 0, "none of those reads a review");
  await pg.ctx.openHandback({ profile: "p", branch: "feat" });
  await tick();
  assert.strictEqual(pg.byId["hb-body"].querySelectorAll(".hb-hf").length, 1);
  assert.deepStrictEqual(pg.log.api.filter((a) => a[0].startsWith("/api/clone-review")), [["/api/clone-review/changes?profile=p&branch=feat", "GET"], ["/api/clone-review?profile=p&branch=feat", "GET"]]);
});

// --- #420: why the panel lists files, and the scripts a box only edited ---------------------------

const LEAD = "Files a box brought back that can run as a program or are not what their name says. Open one to see its change.";

test("the panel says what it lists before the first record, and not on the empty state", async () => {
  const pg = page();
  pg.state.records = [REC({ flags: [flag("a.pdf", ["extension-mismatch"])] }), REC({ id: "b".repeat(32), flags: [flag("x", ["archive"])] })];
  await pg.ctx.openHandback();
  const body = pg.byId["hb-body"];
  assert.strictEqual(body.children[0].className, "hb-lead");
  assert.strictEqual(body.children[0].textContent, LEAD);
  assert.strictEqual(body.querySelectorAll(".hb-lead").length, 1, "once for the whole panel");
  assert.strictEqual(body.children[1].className, "hb-rec");
  pg.state.records = [];
  await pg.ctx.openHandback();
  assert.strictEqual(pg.byId["hb-body"].querySelectorAll(".hb-lead").length, 0);
  pg.state.records = [REC({ id: "1".repeat(32), flags: [flag("a", ["archive"])] })];
  await pg.ctx.openHandback("9".repeat(32));
  assert.strictEqual(pg.byId["hb-body"].querySelectorAll(".hb-lead").length, 0, "the already-reviewed sentence has no lead");
});

test("a branch selection (one or several) carries the lead first", async () => {
  const pg = page();
  pg.state.review = HF([]);
  await pg.ctx.openHandback({ profile: "p", branch: "feat" });
  assert.strictEqual(pg.byId["hb-body"].children[0].className, "hb-lead");
  assert.strictEqual(pg.byId["hb-body"].children[0].textContent, LEAD);
  await pg.ctx.openHandback({ profile: "p", branches: ["a", "b"] });
  assert.strictEqual(pg.byId["hb-body"].children[0].className, "hb-lead");
  assert.strictEqual(pg.byId["hb-body"].querySelectorAll(".hb-lead").length, 1);
});

test("each flag row carries its reason line above the class text", async () => {
  const pg = page();
  pg.state.records = [REC({ flags: [flag("a.pdf", ["archive", "extension-mismatch"]), flag("tool", ["exec-script"]), flag("odd", ["from-the-future"])] })];
  await pg.ctx.openHandback();
  const rows = pg.byId["hb-body"].querySelectorAll(".hb-file");
  assert.strictEqual(rows[0].querySelector(".hb-reason").textContent, "Its content is not what its name says.");
  const kids = rows[0].children.map((c) => c.className);
  assert.ok(kids.indexOf("hb-reason") > kids.indexOf("hb-path") && kids.indexOf("hb-reason") < kids.indexOf("hb-why"), kids.join());
  assert.strictEqual(rows[1].querySelector(".hb-reason").textContent, "A script with the exec bit: it can run as a program.");
  assert.strictEqual(rows[2].querySelector(".hb-reason"), null, "an unknown class has no reason line");
});

const EDITED = (paths, more) => Object.assign({ rows: paths, count: paths.length }, more);

test("an edited section lists each path as a button that opens its diff", async () => {
  const pg = page();
  pg.state.records = [CLONE()];
  pg.state.review = HF([hfr("CLAUDE.md")], { edited: EDITED(["scripts/<b>.sh", "run.sh"]) });
  await pg.ctx.openHandback();
  await tick();
  const sec = pg.byId["hb-body"].querySelector(".hb-edited");
  assert.ok(sec);
  assert.strictEqual(sec.querySelector(".hb-host-h").textContent, "Scripts edited: 2");
  assert.strictEqual(sec.querySelector(".hb-host-sub").textContent, "Scripts and other files with the exec bit that main already has and the box only changed. They are not flagged. Open one to see its change.");
  const btns = sec.querySelectorAll("button");
  assert.deepStrictEqual(btns.map((b) => b.textContent), ["scripts/<b>.sh", "run.sh"]);
  btns[0].onclick();
  assert.strictEqual(pg.log.opened.at(-1).path, "scripts/<b>.sh");
  assert.strictEqual(pg.log.opened.at(-1).record, "a".repeat(32));
  // After the host-run body, inside the same host section.
  const host = pg.byId["hb-body"].querySelector(".hb-host");
  assert.ok(host.contains(sec));
  const kids = host.children.map((c) => c.className.split(" ")[0]);
  assert.ok(kids.indexOf("hb-edited") > kids.indexOf("hb-host-body"), kids.join());
});

test("an edited section also paints on a branch with no record", async () => {
  const pg = page();
  pg.state.review = HF([], { edited: EDITED(["x.sh"]) });
  await pg.ctx.openHandback({ profile: "p", branch: "feat" });
  await tick();
  const sec = pg.byId["hb-body"].querySelector(".hb-edited");
  assert.ok(sec);
  sec.querySelector("button").onclick();
  assert.deepStrictEqual([pg.log.opened.at(-1).path, pg.log.opened.at(-1).profile, pg.log.opened.at(-1).branch], ["x.sh", "p", "feat"]);
});

test("an edited row has its own marker, not the host-run one", async () => {
  const pg = page();
  pg.state.records = [CLONE()];
  pg.state.review = HF([hfr("CLAUDE.md")], { edited: EDITED(["a.sh", "b.sh"]) });
  await pg.ctx.openHandback();
  await tick();
  const body = pg.byId["hb-body"];
  assert.deepStrictEqual(body.querySelectorAll(".hb-ed").map((r) => r.getAttribute("data-ed-path")), ["a.sh", "b.sh"]);
  assert.strictEqual(body.querySelectorAll(".hb-ed[data-hf-path]").length, 0);
  assert.deepStrictEqual(body.querySelectorAll(".hb-hf").map((r) => r.getAttribute("data-hf-path")), ["CLAUDE.md"], "only the host-run row keeps hb-hf");
});

test("edited scripts the server cut, with fewer than 20 rows, say it in one sentence", async () => {
  const pg = page();
  pg.state.records = [CLONE()];
  pg.state.review = HF([], { edited: EDITED(["a.sh"], { count: 226 }) });
  await pg.ctx.openHandback();
  await tick();
  const sec = pg.byId["hb-body"].querySelector(".hb-edited");
  assert.strictEqual(sec.querySelector(".hb-host-cut").textContent, "225 more are not listed here.");
  assert.doesNotMatch(sec.textContent, /and 225 more/);
});

test("more than 20 edited scripts collapse behind 'and N more'", async () => {
  const pg = page();
  pg.state.records = [CLONE()];
  pg.state.review = HF([], { edited: EDITED(Array.from({ length: 27 }, (_, i) => "s/" + i + ".sh"), { count: 230 }) });
  await pg.ctx.openHandback();
  await tick();
  const sec = pg.byId["hb-body"].querySelector(".hb-edited");
  assert.strictEqual(sec.querySelector(".hb-host-h").textContent, "Scripts edited: 230");
  assert.strictEqual(sec.querySelectorAll(".hb-ed").length, 27);
  const d = sec.querySelector("details");
  assert.strictEqual(d.querySelector("summary").textContent, "and 210 more");
  assert.strictEqual(d.querySelectorAll(".hb-ed").length, 7);
  assert.match(d.textContent, /203 more are not listed here\./);
  assert.strictEqual(sec.querySelectorAll(".hb-host-more").length, 1);
});

test("an edited error is a sentence, never 0", async () => {
  const pg = page();
  pg.state.records = [CLONE()];
  pg.state.review = HF([hfr("CLAUDE.md")], { edited: { rows: [], count: 0, error: "Could not tell which scripts were only edited." } });
  await pg.ctx.openHandback();
  await tick();
  const sec = pg.byId["hb-body"].querySelector(".hb-edited");
  assert.ok(sec);
  assert.strictEqual(sec.querySelector(".hb-host-err").textContent, "Could not tell which scripts were only edited.");
  assert.doesNotMatch(sec.textContent, /: 0/);
  assert.strictEqual(sec.querySelectorAll(".hb-ed").length, 0);
});

test("no edited section when count is 0 or the answer has none", async () => {
  const pg = page();
  pg.state.records = [CLONE()];
  pg.state.review = HF([hfr("CLAUDE.md")], { edited: { rows: [], count: 0 } });
  await pg.ctx.openHandback();
  await tick();
  assert.strictEqual(pg.byId["hb-body"].querySelectorAll(".hb-edited").length, 0);
  pg.state.review = HF([hfr("CLAUDE.md")]);
  await pg.ctx.openHandback();
  await tick();
  assert.strictEqual(pg.byId["hb-body"].querySelectorAll(".hb-edited").length, 0);
  pg.state.review = { error: "git failed" };
  await pg.ctx.openHandback();
  await tick();
  assert.strictEqual(pg.byId["hb-body"].querySelectorAll(".hb-edited").length, 0);
});

test("a refused Mark reviewed shows the server's sentence alone; other errors keep the prefix", async () => {
  const pg = page();
  pg.state.records = [REC({ revision: 3, flags: [flag("x", ["archive"])] })];
  await pg.ctx.openHandback();
  pg.state.fail = { when: (p, o) => o && o.method === "POST", err: Object.assign(new Error("boom"), { status: 500 }) };
  pg.byId["hb-body"].querySelector(".hb-reviewed").onclick();
  await tick(); await tick(); await tick();
  assert.deepStrictEqual(pg.log.errors.at(-1), ["handback-modal", "Could not mark this reviewed: boom"]);
  pg.state.fail = { when: (p, o) => o && o.method === "POST", err: Object.assign(new Error("Could not record the review, so the flags stay."), { status: 400 }) };
  pg.byId["hb-body"].querySelector(".hb-reviewed").onclick();
  await tick(); await tick(); await tick();
  assert.strictEqual(pg.log.errors.at(-1)[1], "Could not mark this reviewed: Could not record the review, so the flags stay.", "only a 500 carries the bare sentence");
});
