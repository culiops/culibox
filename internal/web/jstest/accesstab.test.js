"use strict";
// accesstab.js: the Access view on the kit (#176), against the shared fake DOM (the
// repo has no jsdom). The page's real accessmodel.js, sessionrow.js, steerrail.js, elevation.js and elevbanner.js run
// beside it, so the rows are the model's own; app.js and the pane (tabs.js) are stand-ins. Fixtures use made-up ids
// (111122223333, culipulse-prod, agent-ops-read), never a real account.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const MIN = 60000;
const iso = (min) => new Date(Date.now() + min * MIN + 30000).toISOString(); // +30 s: floor() reads exactly `min`
const ago = (min) => new Date(Date.now() - min * MIN).toISOString();
const tick = () => new Promise((r) => setImmediate(r));

const BASE = "arn:aws:iam::111122223333:role/agent-ops-read";
const WRITE = "arn:aws:iam::111122223333:role/agent-ops-write";
const conn = (over) => Object.assign({
  name: "culipulse-prod", label: "culipulse-prod", account_id: "111122223333", role_arn: BASE, region: "us-east-1",
  prod: true, write_capable: true, base_access: "none_found", base_checked_at: ago(120),
  elevate: { role_arn: WRITE, max_minutes: 60, allow_iam: false },
}, over);
const claudeBox = (over) => Object.assign({
  id: "s1", agent: "claude", runtime: "box", cwd: "/home/u/culipulse", account: "",
  created: new Date(Date.now() - (2 * 86400 + 5 * 3600) * 1000).toISOString(),
  aws_connections: [conn()], github: { owners: ["culiops"] },
}, over);
const open = (min, over) => claudeBox(Object.assign({ aws_connections: [conn({ elevated_until: iso(min) })] }, over));
const status = (over) => Object.assign({
  stats: { mints: 2, last_mint: ago(30) },
  connections: [{ name: "culipulse-prod", stats: { mints: 2, last_mint: ago(30) } }],
  recent: [], approvals: [], elevate: { host_sessions: [] },
  egress: { mode: "allowlist", allowed: 214, denied: 3 },
  sso: { sources: [{ expired: false, names: ["culipulse-prod"] }] },
}, over);
const granted = (over) => Object.assign({ ts: Date.now() - 2 * MIN, action: "granted", minutes: 30, name: "culipulse-prod", reason: "rotate KMS key" }, over);

// One page: the scripts the view leans on, in a shared global scope like the browser.
function page() {
  const doc = { activeElement: null };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  doc.body = doc.createElement("body");
  const box = {
    document: doc, window: { innerWidth: 1280 }, console, Date, JSON, Map, Set, Math, Promise,
    lastSessions: [], paneViewRenderers: {}, boxRuntime: "runc",
    terminalTabFor: () => null,
    shortPath: (p) => (String(p).startsWith("/home/u/") ? "~" + String(p).slice(7) : p),
    mobileActive: () => false, positionDrawer() {},
    audits: [], grants: [], toasts: [],
    openAudit: (o) => box.audits.push({ ...o }),
    showToast: (m, o) => box.toasts.push([m, !!(o && o.error)]),
    refreshSessions() {},
    opened: [],
    openCameHome: async (name, o) => { box.opened.push([name, o.at]); return true; },
    ssoStarting: new Set(), ssoModel: () => ({}),
    acctCanonical: require("../static/accounts.js").acctCanonical,
    // Fake timers: a test fires an interval by hand and can see which are still live.
    timers: new Map(),
    setInterval: (fn) => { box.timerSeq = (box.timerSeq || 0) + 1; box.timers.set(box.timerSeq, fn); return box.timerSeq; },
    clearInterval: (id) => { box.timers.delete(id); },
    // credentials.js's ssoFlowNodes is its own test's: here it records what it was asked and draws one node per state.
    flowCalls: [],
    ssoFlowNodes: (sso, profile, onRetry) => {
      box.flowCalls.push({ sso, profile, onRetry });
      if (!sso) return [];
      const n = doc.createElement("p");
      n.className = "flow-stub";
      n.textContent = sso.state === "cmd" ? "cmd:" + sso.command : (sso.st && sso.st.state) + ":" + profile;
      return [n];
    },
    renderSSOBody: () => { const d = doc.createElement("div"); d.className = "ssocard"; return d; },
    fetch: async () => ({ status: 204 }),
  };
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["duration.js", "pending.js", "tier.js", "sessionrow.js", "steerrail.js", "elevation.js", "accessmodel.js", "librarymodel.js", "accesstab.js", "elevbanner.js", "safetyhome.js"]) {
    new vm.Script(read(f), { filename: f }).runInContext(ctx);
  }
  box.elevGrant = async (sid, o) => { box.grants.push({ sid, ...o }); return null; };
  return { box, doc, host: doc.createElement("div"), lex: (name) => vm.runInContext(name, ctx) };
}

// A mounted, loaded view for session `s` whose /aws status is `aws` (null: the 204 of an unbound session).
async function mount(s, aws, extra) {
  const p = page();
  Object.assign(p.box, extra || {});
  p.box.lastSessions = [s];
  p.box.fetch = async (url) => (/\/aws$/.test(url) && aws ? { status: 200, json: async () => aws } : { status: 204 });
  p.handle = p.box.paneViewRenderers.access(p.host, s.id);
  await tick();
  return p;
}

const classes = (n) => n.className.split(/\s+/).filter(Boolean);
const has = (n, ...cs) => cs.every((c) => classes(n).includes(c));
const buttons = (n) => n.querySelectorAll("button");
const btn = (n, text) => buttons(n).find((b) => b.textContent === text);
// What Chromium does a couple of frames after the focused control becomes :disabled (focus fixup): focus falls to
// <body>. An aria-disabled control keeps it. Call after anything that could have disabled a button.
const settle = (doc) => { const a = doc.activeElement; if (a && a.disabled) doc.activeElement = doc.body; };

// ---- M6.3: containment ------------------------------------------------------------------------------

test("containment is a card with four cells (Tier, Workspace, Network, Agent account) and Started / Model rows", async () => {
  const { host } = await mount(claudeBox(), status(), { terminalTabFor: () => ({ usage: () => ({ model: "opus-5.5", effort: "high" }) }) });
  const card = host.querySelector("section.ac-cont.card");
  assert.ok(card, "section.card.ac-cont");
  const [head, cells, kvs] = card.children;
  assert.strictEqual(head.className, "card-head");
  assert.deepStrictEqual(head.children.map((c) => [c.tag, c.className, c.textContent]), [
    ["h2", "t-md w-600", "Containment"], ["span", "ph-spacer", ""], ["span", "mono t-sm muted", "box · runc"],
  ]);

  assert.strictEqual(cells.className, "ac-cells");
  assert.strictEqual(cells.children.length, 4);
  assert.ok(cells.children.every((c) => has(c, "ac-cell") && c.children.length === 2));
  assert.ok(cells.children.every((c) => c.children[0].tag === "span" && c.children[0].className === "t-sm muted"), "the label is span.t-sm.muted");
  assert.ok(cells.children.every((c) => c.children[1].tag === "span" && c.children[1].className === "t-md"), "the value is span.t-md");
  assert.deepStrictEqual(cells.children.map((c) => [c.children[0].textContent, c.children[1].textContent]), [
    ["Tier", "box"], ["Workspace", "~/culipulse"], ["Websites", "listed only · 214 allowed · 3 denied"], ["Agent account", "default"],
  ]);
  const chip = cells.children[0].children[1].children[0];
  assert.ok(has(chip, "chip", "chip-box", "chip-fg"), "Tier is a box chip whose word is the value");
  const ws = cells.children[1].children[1].children[0];
  assert.ok(has(ws, "mono", "t-sm"), "the workspace path is mono t-sm");
  assert.strictEqual(cells.children[1].children[1].title, "/home/u/culipulse", "the full path rides in the title");
  assert.strictEqual(cells.children[2].children[1].children.length, 0, "Network is plain text");
  assert.strictEqual(cells.children[3].children[1].children.length, 0, "Agent account is plain text");

  assert.strictEqual(kvs.className, "ac-kvs");
  assert.deepStrictEqual(kvs.children.map((c) => [c.tag, c.className]), [
    ["span", "t-sm muted"], ["span", "t-md tnum"], ["span", "t-sm muted"], ["span", "t-md"],
  ], "label and value are siblings in one grid");
  assert.strictEqual(kvs.children[0].textContent, "Started");
  assert.match(kvs.children[1].textContent, /^\d\d:\d\d · 2d 5h ago$/);
  assert.strictEqual(kvs.children[2].textContent, "Model");
  assert.strictEqual(kvs.children[3].textContent, "opus-5.5 · high");
  assert.ok(has(kvs.children[3].querySelector("span"), "mono", "t-sm"), "the model name is mono, its effort is sans");
  assert.strictEqual(kvs.children[3].querySelector("span").textContent, "opus-5.5");
});

// ---- U5: the clone block says what is not home ----------------------------------------------------------

const cloneBox = (over) => claudeBox(Object.assign({ clone_of: "/home/u/src", clone: {} }, over));
const homeBtn = (host) => btn(host, "Bring work home now");

// The press goes to the profile's fast-forward-only route: `api` records the path and options and answers per `answer`.
const homeApi = (calls, answer) => async (path, opts) => { calls.push([path, opts && opts.method]); if (answer) return answer(path); return { started: true }; };
const refuse = (status, message) => () => { const e = new Error(message); e.status = status; throw e; };

test("the clone block (#424): the not-home line is a link to the Came home page, and the card has no Bring work home now for it", async () => {
  const s = cloneBox({ agent: "my agent/x" });
  const calls = [];
  const p = await mount(s, null, { sessionNotHomeLine: () => "1 branch not home", api: homeApi(calls) });
  const kvs = p.host.querySelector(".ac-kvs");
  const i = kvs.children.findIndex((c) => c.textContent === "Cloned from");
  const block = kvs.children[i + 1];
  const link = block.children.find((c) => c.textContent === "1 branch not home");
  assert.ok(link && link.tag === "button" && has(link, "safety-home"), "the line is a safety-home link");
  assert.strictEqual(homeBtn(p.host), undefined, "the action lives at the home now");
  link.onclick({ stopPropagation() {} });
  await tick();
  assert.deepStrictEqual(p.box.opened, [["my agent/x", "nothome"]], "opens the session's own project");
  assert.deepStrictEqual(calls, [], "the link starts no return");
});

test("the clone block (#424): a not-home line with unsent commits still has one link and no button", async () => {
  const p = await mount(cloneBox({ clone: { head_in_host: false } }), null, { sessionNotHomeLine: () => "1 branch not home" });
  assert.ok(p.host.querySelectorAll("button").some((b) => has(b, "safety-home")));
  assert.strictEqual(homeBtn(p.host), undefined);
});

test("the clone block (U5): a refusal (409 busy or not a clone) toasts its text and the button is usable again", async () => {
  for (const [status, msg] of [[409, "a return is already running"], [409, "not a private copy"], [503, "<b>the box layer</b> is not available"]]) {
    const calls = [];
    const p = await mount(cloneBox({ clone: { head_in_host: false } }), null, { sessionNotHomeLine: () => "", api: homeApi(calls, refuse(status, msg)) });
    const b = homeBtn(p.host);
    b.onclick();
    assert.strictEqual(b.attrs["aria-disabled"], "true");
    await tick();
    assert.deepStrictEqual(p.box.toasts, [["Bring work home failed: " + msg, true]], "an error toast carrying the server's text");
    assert.strictEqual(homeBtn(p.host).attrs["aria-disabled"], undefined, "re-enabled");
    assert.strictEqual(calls.length, 1);
  }
});

test("the clone block (U5): the unsent-commits button POSTs the profile's fast-forward route and never reaches the session's forced route", async () => {
  const s = cloneBox({ clone: { head_in_host: false } });
  const calls = [];
  const sessionCalls = [];
  const p = await mount(s, null, {
    sessionNotHomeLine: () => "",
    api: homeApi(calls), bringHomeNow: async (x) => { sessionCalls.push(x); },
    postSessionAction: async (...a) => { sessionCalls.push(a); return { ok: true }; },
    fetch: async (u, o) => { calls.push(["fetch " + u, o && o.method]); return { status: 204 }; },
  });
  homeBtn(p.host).onclick();
  await tick();
  assert.deepStrictEqual(sessionCalls, []);
  assert.ok(!calls.some((c) => /\/api\/sessions\/[^/]+\/bring-home/.test(c[0])), "no /api/sessions/{id}/bring-home");
  assert.ok(calls.some((c) => c[0] === "/api/profiles/claude/bring-home"));
  assert.deepStrictEqual(p.box.toasts, [["Bringing work home\u2026", false]]);
});

test("the clone block: a return started here is asked after, so the count and the not-home lines follow it; a refused one, or a phone, asks nothing", async () => {
  const run = async (over) => {
    const read = [];
    const p = await mount(cloneBox({ clone: { head_in_host: false } }), null, Object.assign({ sessionNotHomeLine: () => "", api: homeApi([]), cameHomeStarted: async (n) => { read.push(n); } }, over));
    homeBtn(p.host).onclick();
    await tick();
    return read;
  };
  assert.deepStrictEqual(await run({}), ["claude"]);
  assert.deepStrictEqual(await run({ api: homeApi([], refuse(409, "busy")) }), []);
  assert.deepStrictEqual(await run({ mobileActive: () => true }), []);
});

test("the clone block (U5): commits the host does not have draw the button with no not-home line", async () => {
  const p = await mount(cloneBox({ clone: { head_in_host: false, branch: "feat", base: "main", ahead: 2 } }), null, { sessionNotHomeLine: () => "" });
  assert.ok(homeBtn(p.host), "head_in_host === false is enough");
});

test("the clone block (U5): the button follows head_in_host itself, not the copy string (a rewritten clone says no 'not sent to host')", async () => {
  const s = cloneBox({ clone: { head_in_host: false, rewritten: true, refreshed: true, branch: "feat", base: "main" } });
  const p = await mount(s, null, { sessionNotHomeLine: () => "" });
  assert.ok(!p.host.textContent.includes("not sent to host"), "the string is not drawn for a rewritten clone, so a string match would draw no button");
  assert.ok(homeBtn(p.host), "head_in_host false alone draws it");
  // the return lands: the flag flips and the next poll repaints without the button
  p.box.lastSessions = [Object.assign({}, s, { clone: Object.assign({}, s.clone, { head_in_host: true }) })];
  p.lex("accViews").get("s1")(false);
  assert.strictEqual(homeBtn(p.host), undefined, "gone once the work is home, though nothing else on the card changed");
});

test("the clone block (U5): a repaint while a return is out leaves a usable button when it ends", async () => {
  let release;
  const p = await mount(cloneBox({ clone: { head_in_host: false } }), null, { sessionNotHomeLine: () => "", api: () => new Promise((r) => { release = r; }) });
  homeBtn(p.host).onclick();
  p.lex("accViews").get("s1")(true); // a repaint draws a new button while the request is out
  const mid = homeBtn(p.host);
  assert.strictEqual(mid.attrs["aria-disabled"], "true", "disabled while out");
  release();
  await tick();
  const after = homeBtn(p.host);
  assert.strictEqual(after.attrs["aria-disabled"], undefined, "the button now on screen is usable");
});

test("the clone block (U5): nothing not home and nothing unsent means no button", async () => {
  const quiet = await mount(cloneBox(), null, { sessionNotHomeLine: () => "" });
  assert.strictEqual(homeBtn(quiet.host), undefined);
  const home = await mount(cloneBox({ clone: { head_in_host: true } }), null, { sessionNotHomeLine: () => "" });
  assert.strictEqual(homeBtn(home.host), undefined, "head_in_host true is home");
  // a session that is not a clone, and one on the host (no menu item), never gets it
  const plain = await mount(claudeBox(), null, { sessionNotHomeLine: () => "1 branch not home" });
  assert.strictEqual(homeBtn(plain.host), undefined);
  const hostSess = await mount(cloneBox({ runtime: "host" }), null, { sessionNotHomeLine: () => "1 branch not home" });
  assert.strictEqual(homeBtn(hostSess.host), undefined);
});

test("the clone block (#424): a box string is the link's text, whole, and no element is made from it", async () => {
  const evil = '<img src=x onerror=alert(1)> branch not home';
  const p = await mount(cloneBox(), null, { sessionNotHomeLine: () => evil });
  const line = p.host.querySelector(".ac-kvs").querySelectorAll("button").find((d) => d.textContent === evil);
  assert.ok(line && has(line, "safety-home"), "the string is the link's text, whole");
  assert.strictEqual(line.children.length, 0, "no element was made from it");
});

test("the clone block (U5): a double press of the unsent-commits button starts one return", async () => {
  let release;
  const calls = [];
  const p = await mount(cloneBox({ clone: { head_in_host: false } }), null, {
    sessionNotHomeLine: () => "",
    api: (path) => { calls.push(path); return new Promise((r) => { release = r; }); },
  });
  const b = homeBtn(p.host);
  b.onclick();
  b.onclick();
  assert.strictEqual(calls.length, 1, "the second press is refused while the first is out");
  assert.strictEqual(b.attrs["aria-disabled"], "true");
  release();
  await tick();
  assert.strictEqual(b.attrs["aria-disabled"], undefined, "the button is usable again afterwards");
  b.onclick();
  assert.strictEqual(calls.length, 2);
  release();
});

test("a session with no usage reading draws only the Started row, and one with no start time draws no kvs at all", async () => {
  const a = await mount(claudeBox(), status());
  assert.deepStrictEqual(a.host.querySelector(".ac-kvs").children.map((c) => c.textContent).filter((t) => t === "Started" || t === "Model"), ["Started"]);
  const b = await mount(claudeBox({ created: undefined }), status());
  assert.strictEqual(b.host.querySelector(".ac-kvs"), null);
});

test("the product's own containment facts stay: readable paths, clone, left out of the box, in the same label / value grid", async () => {
  const s = claudeBox({ context_paths: ["/home/u/notes", "/home/u/ref"], clone_of: "/home/u/src", bundle_drops: [{ kind: "settings", name: "*", reason: "not copied" }] });
  const { host } = await mount(s, status());
  const kvs = host.querySelector(".ac-kvs");
  const labels = kvs.children.filter((c) => c.className === "t-sm muted").map((c) => c.textContent);
  assert.deepStrictEqual(labels, ["Started", "Readable host paths", "Cloned from", "Left out of the box"]);
  assert.strictEqual(kvs.children.length, labels.length * 2, "every label has one value");
  const paths = kvs.children[3];
  assert.deepStrictEqual(paths.querySelectorAll("div").map((d) => d.textContent), ["/home/u/notes", "/home/u/ref"]);
  assert.ok(paths.querySelectorAll("div").every((d) => has(d, "mono", "t-sm")));
});

test("a host session that dropped bindings shows a Dropped on Host row in the same grid (#359)", async () => {
  const { host } = await mount(claudeBox({ runtime: "host", host_dropped: ["AWS binding", "GitHub binding"] }), status());
  const kvs = host.querySelector(".ac-kvs");
  const at = kvs.children.findIndex((c) => c.textContent === "Dropped on Host");
  assert.ok(at >= 0 && at % 2 === 0, "a label cell");
  assert.strictEqual(kvs.children[at + 1].textContent, "AWS binding and GitHub binding");
  const none = await mount(claudeBox({ runtime: "host" }), status());
  assert.ok(!none.host.querySelector(".ac-kvs").children.some((c) => c.textContent === "Dropped on Host"));
});

test("locked files show in the same grid as a textContent-only value (macOS #96)", async () => {
  const { host } = await mount(claudeBox({ locked_files: ["CLAUDE.md", "<b>x</b>"] }), status());
  const kvs = host.querySelector(".ac-kvs");
  const i = kvs.children.findIndex((c) => c.textContent === "Locked files");
  assert.ok(i >= 0);
  assert.match(kvs.children[i + 1].textContent, /^Locked on your Mac while this session runs: CLAUDE\.md, <b>x<\/b> \(/);
  assert.strictEqual(kvs.children[i + 1].querySelectorAll("b").length, 0);
});

test("a host session says so: a host chip and the line that it is not contained", async () => {
  const { host } = await mount({ id: "s1", agent: "bash", runtime: "host", cwd: "/home/u/w" }, null);
  const tier = host.querySelector(".ac-cell");
  assert.strictEqual(tier.children[0].textContent, "Tier");
  assert.ok(has(tier.querySelector(".chip"), "chip-host", "chip-fg"));
  assert.strictEqual(tier.querySelector(".chip").textContent, "host");
  assert.match(tier.textContent, /not contained/);
  assert.ok(!has(tier.querySelector(".chip"), "chip-box"));
});

test("a host session with no credentials draws only the containment card", async () => {
  const { host } = await mount({ id: "s1", agent: "bash", runtime: "host", cwd: "/home/u/w" }, null);
  const cards = host.querySelectorAll("section");
  assert.strictEqual(cards.length, 1);
  assert.ok(has(cards[0], "card", "ac-cont"));
  assert.strictEqual(host.querySelector(".ac-creds"), null);
  assert.strictEqual(host.querySelector(".ac-events"), null);
  assert.strictEqual(host.querySelector("table"), null);
});

test("a session that left the list says so and draws no card", async () => {
  const { host, box, handle } = await mount(claudeBox(), status());
  box.lastSessions = [];
  handle.update();
  assert.strictEqual(host.querySelectorAll("section").length, 0);
  assert.match(host.textContent, /This session is no longer listed\./);
});

// ---- M6.3 / M6.4: cloud credentials -----------------------------------------------------------------

test("cloud credentials: a card of connection rows (name + PROD, sub-line, Scope, SSO, Last credential, action) and the base-role note", async () => {
  const { host } = await mount(claudeBox(), status());
  const card = host.querySelector("section.ac-creds.card");
  assert.ok(card, "section.card.ac-creds");
  const head = card.children[0];
  assert.deepStrictEqual(head.children.map((c) => [c.tag, c.className, c.textContent]), [
    ["h2", "t-md w-600", "Cloud credentials"], ["span", "ph-spacer", ""], ["span", "t-sm muted tnum", "2 mints · last " + new Date(ago(30)).toTimeString().slice(0, 5)],
  ]);
  const blocks = card.querySelectorAll(".ac-blk");
  assert.strictEqual(blocks.length, 2, "the AWS connection (PROD first), then GitHub");
  const [aws, gh] = blocks;

  const row = aws.children[0];
  assert.strictEqual(row.className, "ac-conn");
  assert.strictEqual(row.children.length, 5, "four cells and the actions");
  assert.deepStrictEqual(row.children.slice(0, 4).map((c) => c.className), ["ac-cell", "ac-cell", "ac-cell", "ac-cell"]);
  assert.strictEqual(row.children[4].className, "ac-acts");
  const id = row.children[0];
  const name = id.querySelector(".ac-name");
  assert.deepStrictEqual(name.children.map((c) => [c.tag, c.textContent]), [["span", "culipulse-prod"], ["span", "PROD"]]);
  assert.ok(has(name.children[0], "mono", "t-md", "w-500", "ellipsis"));
  assert.strictEqual(name.children[0].title, "culipulse-prod");
  assert.ok(has(name.children[1], "chip", "chip-prod"));
  const sub = id.children[1];
  assert.ok(has(sub, "t-sm", "muted", "ellipsis"));
  assert.strictEqual(sub.textContent, "account 111122223333 · role agent-ops-read · us-east-1");
  assert.strictEqual(sub.title, sub.textContent);

  const lv = (c) => [c.children[0].textContent, c.children[1].textContent];
  assert.deepStrictEqual(row.children.slice(1, 4).map(lv), [["Scope", "read"], ["SSO", "valid"], ["Last credential", new Date(ago(30)).toTimeString().slice(0, 5)]]);
  assert.strictEqual(row.children[1].children[1].children.length, 0, "a read scope is plain fg text, no tone span");
  assert.ok(has(row.children[2].children[1].children[0], "c-ok"), "valid is green");
  assert.ok(has(row.children[3].children[1].children[0], "tnum"));
  assert.deepStrictEqual(buttons(row.children[4]).map((b) => b.textContent), ["Elevate…"]);
  assert.ok(has(buttons(row)[0], "btn", "btn-sm") && !has(buttons(row)[0], "btn-danger") && !has(buttons(row)[0], "btn-primary"), "Elevate… is the plain secondary button");

  const note = aws.children[1];
  assert.strictEqual(note.className, "ac-connnote");
  assert.strictEqual(note.children[0].textContent, "Base role: no broad writes found");
  assert.ok(has(note.children[0], "t-sm", "muted"));
  assert.match(note.children[0].title, /^checked \d\d:\d\d · scoped write grants are not detected$/);

  // GitHub: Scope —, Status ok (green), Last token, an empty actions cell, and no base-role note.
  const g = gh.children[0];
  assert.strictEqual(g.children.length, 5);
  assert.strictEqual(g.querySelector(".ac-name").children.length, 1, "no PROD chip");
  assert.strictEqual(g.children[0].children[1].textContent, "owners: culiops");
  assert.deepStrictEqual(g.children.slice(1, 4).map((c) => c.children[0].textContent), ["Scope", "Status", "Last token"]);
  assert.strictEqual(g.children[1].children[1].textContent, "—");
  assert.strictEqual(g.children[4].children.length, 0, "an empty actions cell keeps the grid");
  assert.strictEqual(gh.children.length, 1);
});

test("an elevated connection row shows \"write (elevated)\" in red and no Drop; the pane has exactly one Drop control (the banner's)", async () => {
  const s = open(12);
  const p = await mount(s, status({ approvals: [granted()] }));
  const row = p.host.querySelector(".ac-conn");
  const scope = row.children[1];
  assert.strictEqual(scope.children[0].textContent, "Scope");
  const val = scope.children[1].children[0];
  assert.strictEqual(val.textContent, "write (elevated)");
  assert.ok(has(val, "c-red", "w-500"), "red 500");
  assert.match(row.children[0].children[1].textContent, /role agent-ops-write/);
  assert.strictEqual(p.host.querySelector(".ac-connnote"), null, "the base-role note is absent while the window is open");
  assert.deepStrictEqual(buttons(row).map((b) => b.textContent), ["Extend"], "under EXTEND_UNDER the row offers Extend, never Drop");

  const drops = (n) => buttons(n).filter((b) => /^drop/i.test(b.textContent));
  assert.deepStrictEqual(drops(p.host).map((b) => b.textContent), [], "the Access view draws no Drop control of its own");

  // The pane: header, the banner, the view. elevbanner.js is the page's own.
  const pane = p.doc.createElement("div");
  const bar = p.doc.createElement("div");
  bar.className = "cell-bar";
  pane.append(bar, p.host);
  const cell = { bar, el: pane };
  p.box.paneElevSync(cell, s);
  assert.deepStrictEqual(drops(pane).map((b) => b.textContent), ["Drop now"], "one Drop in the pane");
  assert.ok(cell._elev.contains(drops(pane)[0]), "and it is the banner's");
  p.handle.update();
  assert.strictEqual(drops(pane).length, 1, "still one after the view repaints");
});

// G3-D1 / I1 end to end, with the page's real accLoad and elevbanner.js: a window that ends elsewhere leaves the list
// first, the cached status still says open, and the banner (drawn from the list alone) goes at that sync; the forced
// read that lands later re-syncs the panes and asks for nothing more.
test("accLoad answers once the read is stored, so an early-ended window's banner is already gone and the read lands quietly (G3-D1, I1)", async () => {
  const p = page();
  const { box, doc } = p;
  const s = open(23);
  const live = () => status({ approvals: [granted()], elevation: { active: true, name: "culipulse-prod", until: s.aws_connections[0].elevated_until } });
  const over = () => status({ approvals: [granted(), { ts: Date.now(), action: "dropped", name: "culipulse-prod", reason: "" }], elevation: { active: false, name: "culipulse-prod" } });
  let reply = live();
  const urls = [];
  box.fetch = async (url) => { urls.push(url); return /\/aws$/.test(url) ? { status: 200, json: async () => reply } : { status: 204 }; };
  const bar = doc.createElement("div");
  bar.className = "cell-bar";
  const pane = doc.createElement("div");
  pane.append(bar);
  const cell = { bar, el: pane };
  cell.syncElev = () => box.paneElevSync(cell, box.lastSessions.find((x) => x.id === "s1") || null);
  box.cells = [cell];

  box.lastSessions = [s];
  cell.syncElev();
  await tick();
  assert.ok(cell._elev, "the window is open: a banner");
  assert.strictEqual(urls.filter((u) => /\/aws$/.test(u)).length, 1, "one forced read for the new window");

  // Dropped elsewhere: the next list has no window; the cached status is still the old one.
  reply = over();
  box.lastSessions = [claudeBox()];
  cell.syncElev();
  assert.strictEqual(cell._elev, null, "the banner goes at the sync that drops the window: the cached status keeps nothing up");
  await tick();
  assert.strictEqual(cell._elev, null, "and the forced read landing changes nothing");
  assert.strictEqual(urls.filter((u) => /\/aws$/.test(u)).length, 2, "one read for the change, none for the re-sync");
});

// I1, the failure path with the page's real accLoad: the follow-up read answers 500, accLoadDone keeps the old status
// (which says open), and no later poll asks again. The banner must already be gone.
test("a window that ends elsewhere while the real accLoad's follow-up read fails: no stale banner (I1)", async () => {
  const p = page();
  const { box, doc } = p;
  const s = open(23);
  let fail = false;
  box.fetch = async (url) => /\/aws$/.test(url)
    ? (fail ? { status: 500 } : { status: 200, json: async () => status({ approvals: [granted()], elevation: { active: true, name: "culipulse-prod", until: s.aws_connections[0].elevated_until } }) })
    : { status: 204 };
  const bar = doc.createElement("div");
  bar.className = "cell-bar";
  const pane = doc.createElement("div");
  pane.append(bar);
  const cell = { bar, el: pane };
  cell.syncElev = () => box.paneElevSync(cell, box.lastSessions.find((x) => x.id === "s1") || null);
  box.cells = [cell];
  box.lastSessions = [s];
  cell.syncElev();
  await tick();
  assert.match(cell._elev.children[1].textContent, /“rotate KMS key”$/, "the first read landed: the reason");
  fail = true;
  box.lastSessions = [claudeBox()]; // dropped elsewhere
  cell.syncElev();
  assert.strictEqual(cell._elev, null, "gone at that sync");
  await tick();
  assert.strictEqual(p.lex("accData").get("s1").failed, true, "the follow-up read failed and kept the stale status");
  assert.strictEqual(p.lex("accData").get("s1").aws.elevation.active, true);
  for (let i = 0; i < 4; i++) { cell.syncElev(); await tick(); }
  assert.strictEqual(cell._elev, null, "no later poll brings it back");
});

// I1, the stale reason, with the page's real accLoad: a new window opens elsewhere and its read answers 500, accLoadDone
// keeps the previous window's approvals, and the banner must not draw that window's reason for this one.
test("a new window opens elsewhere and the real accLoad's read fails: the banner has no reason, not the previous window's; a later read for a changed window brings the new one (I1)", async () => {
  const p = page();
  const { box, doc } = p;
  const approvals = { list: [granted({ ts: Date.now() - 5 * MIN, reason: "first window" })] };
  let fail = false;
  box.fetch = async (url) => /\/aws$/.test(url)
    ? (fail ? { status: 500 } : { status: 200, json: async () => status({ approvals: approvals.list }) })
    : { status: 204 };
  const bar = doc.createElement("div");
  bar.className = "cell-bar";
  const pane = doc.createElement("div");
  pane.append(bar);
  const cell = { bar, el: pane };
  cell.syncElev = () => box.paneElevSync(cell, box.lastSessions.find((x) => x.id === "s1") || null);
  box.cells = [cell];
  const span = () => cell._elev.children[1].textContent;
  const at = (s) => { box.lastSessions = [s]; cell.syncElev(); };

  at(open(23));
  await tick();
  assert.match(span(), /“first window”$/, "the first window's read landed: its reason");
  at(claudeBox());
  await tick();
  assert.ok(!cell._elev);

  fail = true; // the next window's read fails and keeps the first window's status
  const second = open(30);
  at(second);
  await tick();
  assert.strictEqual(p.lex("accData").get("s1").failed, true);
  assert.strictEqual(p.lex("accData").get("s1").aws.approvals[0].reason, "first window");
  assert.ok(cell._elev, "the window is the list's: the banner is up");
  assert.doesNotMatch(span(), /“|first window/, "but with no reason: the old one is not this window's");
  for (let i = 0; i < 3; i++) { at(second); await tick(); }
  assert.doesNotMatch(span(), /“/);

  fail = false; // extended elsewhere: a new signature, and this read lands
  approvals.list = [granted({ ts: Date.now() - 5 * MIN, reason: "first window" }), granted({ ts: Date.now(), action: "extended", reason: "second window" })];
  at(open(60));
  await tick();
  assert.match(span(), /“second window”$/);
});

// F5 with the page's real accPrune: elevbanner's poll forgets what an Access view's update() would have.
test("a banner poll forgets the cached status of a session that left the list, with no Access view mounted (F5)", () => {
  const { box, doc, lex } = page();
  const data = lex("accData");
  const entry = () => ({ aws: null, egress: null, at: Date.now(), inflight: false, loaded: true, failed: false });
  data.set("gone", entry());
  data.set("s1", entry());
  lex("accDrafts").set("gone", { minutes: 30 });
  lex("ELEV_READ").set("gone", "culipulse-prod@2099-01-01T10:00:00Z");
  lex("ELEV_READ").set("s1", "culipulse-prod@2099-01-01T10:00:00Z");
  const bar = doc.createElement("div");
  bar.className = "cell-bar";
  const cell = { bar, el: doc.createElement("div") };
  cell.el.append(bar);
  box.lastSessions = [];
  box.paneElevSync(cell, null);
  assert.strictEqual(data.has("gone"), true, "the page before its first poll forgets nothing");
  box.lastSessions = [claudeBox()];
  box.paneElevSync(cell, claudeBox());
  assert.strictEqual(data.has("gone"), false, "a session that left has no cached status");
  assert.strictEqual(lex("accDrafts").has("gone"), false, "nor draft");
  assert.strictEqual(lex("ELEV_READ").has("gone"), false, "nor the record of the window its read was for");
  assert.strictEqual(lex("ELEV_READ").has("s1"), true);
  assert.strictEqual(data.has("s1"), true, "a listed session keeps it");
});

test("accLoad returns a promise that settles after the status is stored and the Access view repainted", async () => {
  const { box, lex } = page();
  box.lastSessions = [open(12)];
  let painted = 0;
  lex("accViews").set("s1", () => { painted++; });
  box.fetch = async (url) => (/\/aws$/.test(url) ? { status: 200, json: async () => status() } : { status: 204 });
  const r = box.accLoad("s1", true);
  assert.strictEqual(typeof r.then, "function");
  assert.strictEqual(lex("accData").get("s1").inflight, true);
  await r;
  const d = lex("accData").get("s1");
  assert.strictEqual(d.inflight, false);
  assert.strictEqual(d.loaded, true);
  assert.strictEqual(painted, 1, "the view repaints before the promise settles");
  const again = box.accLoad("s1", true);
  assert.strictEqual(typeof again.then, "function", "a forced read after one has settled starts another");
  assert.strictEqual(box.accLoad("s1", true), undefined, "a read while one is in flight is dropped");
  await again;
});

test("a window with plenty of time left offers no row action at all (Extend appears under 20 minutes)", async () => {
  const { host } = await mount(open(23), status({ approvals: [granted()] }));
  assert.deepStrictEqual(buttons(host.querySelector(".ac-conn")).map((b) => b.textContent), []);
  const soon = await mount(open(19), status({ approvals: [granted()] }));
  assert.deepStrictEqual(buttons(soon.host.querySelector(".ac-conn")).map((b) => b.textContent), ["Extend"]);
});

test("the lapse and leftover lines render under the connection's sub-line, the leftover in red", async () => {
  const aws = status({
    approvals: [{ ts: Date.now() - 3 * MIN, action: "expired", name: "culipulse-prod", reason: "" }],
    elevation: { active: false, name: "culipulse-prod", last_valid: iso(10) },
  });
  const { host } = await mount(claudeBox(), aws);
  const id = host.querySelector(".ac-conn").children[0];
  const notes = id.querySelectorAll(".ac-note");
  assert.strictEqual(notes.length, 2);
  const subAt = id.children.findIndex((c) => has(c, "ellipsis") && has(c, "muted"));
  assert.ok(subAt >= 0, "the sub-line");
  const after = id.children.slice(subAt + 1);
  assert.ok(after.length === notes.length && after.every((n, i) => n === notes[i]), "the two lines follow the sub-line, in the same cell");
  const [ended, leftover] = notes;
  assert.match(ended.textContent, /^Write access ended (\d{1,2} \w{3} )?\d\d:\d\d$/);
  assert.ok(has(ended, "t-sm", "muted") && !has(ended, "c-red"), "the lapse is muted: it is over");
  assert.match(leftover.textContent, /^Credentials already issued stay valid until \d\d:\d\d$/);
  assert.ok(has(leftover, "t-sm", "c-red"), "the leftover is red: live write credentials are write");
  assert.strictEqual(host.querySelector(".ac-conn").children[1].textContent, "Scoperead");
});

test("the lapse alone is one muted line; an open window or a plain session has none", async () => {
  const ended = await mount(claudeBox(), status({ approvals: [{ ts: Date.now() - 3 * MIN, action: "dropped", name: "culipulse-prod", reason: "" }] }));
  assert.deepStrictEqual(ended.host.querySelectorAll(".ac-note").map((n) => classes(n).includes("muted")), [true]);
  const live = await mount(open(25), status({
    approvals: [{ ts: Date.now() - 30 * MIN, action: "expired", name: "culipulse-prod", reason: "" }, granted()],
    elevation: { active: true, name: "culipulse-prod", until: iso(25), last_valid: iso(25) },
  }));
  assert.strictEqual(live.host.querySelector(".ac-note"), null, "an open window is the whole story");
  const plain = await mount(claudeBox(), status());
  assert.strictEqual(plain.host.querySelector(".ac-note"), null);
});

test("SSO expired: the cell says so in red (an error, never amber) and the sign-in card hangs under its connection", async () => {
  const s = claudeBox({ need: "sso", aws_connections: [conn({ sso_expired: true })] });
  const { host } = await mount(s, status({ sso: { sources: [{ expired: true, names: ["culipulse-prod"] }] } }));
  const row = host.querySelector(".ac-conn");
  const val = row.children[2].children[1].children[0];
  assert.strictEqual(val.textContent, "expired");
  assert.ok(has(val, "c-red"), "sso_expired is in the plan's error class");
  assert.ok(!has(val, "c-amber"), "amber is only for an agent blocked on the user (F21)");
  const blk = host.querySelector(".ac-blk");
  const sso = blk.querySelector(".ac-sso");
  assert.ok(sso && sso.querySelector(".ssocard"), "the card is renderSSOBody's");
  assert.ok(blk.children.indexOf(sso) > blk.children.indexOf(row));
});

// ---- U3: the SSO cell says when the sign-in ends, and signs in right there ----------------------------------------------

const left = (min) => new Date(Date.now() + (min - 0.5) * MIN).toISOString(); // ceil() reads exactly `min`, a moment of test time later too
const signinAws = (signin, over) => status(Object.assign({ connections: [{ name: "culipulse-prod", stats: { mints: 2, last_mint: ago(30) }, signin }] }, over));
const ssoCellOf = (host) => host.querySelector(".ac-conn").children[2];
// A page whose fetch answers the status (a GET of .../aws) from `get()` and the sign-in POST from `post(body)`.
async function mountSign(s, get, post) {
  const posts = [];
  const p = page();
  p.box.lastSessions = [s];
  p.box.fetch = async (url, init) => {
    if (init && init.method === "POST") {
      posts.push({ url, body: JSON.parse(init.body), init });
      const r = await post(posts.length);
      return { status: r.status, json: async () => r.body };
    }
    const aws = get();
    return /\/aws$/.test(url) && aws ? { status: 200, json: async () => aws } : { status: 204 };
  };
  p.posts = posts;
  p.handle = p.box.paneViewRenderers.access(p.host, s.id);
  await tick();
  return p;
}
const fireTimers = async (p) => { for (const fn of [...p.box.timers.values()]) await fn(); await tick(); };

test("the SSO cell (U3): minutes left read bold, never amber; the broker's expired flag stays red; a long sign-in reads green", async () => {
  const soon = await mount(claudeBox(), signinAws({ state: "signed_in", until: left(12) }));
  let cell = ssoCellOf(soon.host);
  assert.strictEqual(cell.children[1].children[0].textContent, "expires in 12 min");
  assert.ok(has(cell.children[1].children[0], "w-600") && !has(cell.children[1].children[0], "c-amber") && !has(cell.children[1].children[0], "c-ok"));
  const ok = await mount(claudeBox(), signinAws({ state: "signed_in", until: left(40) }));
  assert.ok(has(ssoCellOf(ok.host).children[1].children[0], "c-ok"), "an hour or less but over 15 min is green");
  assert.strictEqual(ssoCellOf(ok.host).children[1].children[0].textContent, "expires in 40 min");
  const renews = await mount(claudeBox(), signinAws({ state: "renewable" }));
  cell = ssoCellOf(renews.host);
  assert.strictEqual(cell.children[1].textContent, "renews on use");
  assert.strictEqual(cell.children[1].children.length, 0, "a plain note is plain text, no tone span");
  const flagged = await mount(claudeBox({ aws_connections: [conn({ sso_expired: true })] }), signinAws({ state: "signed_in", until: left(12) }, { sso: { sources: [{ expired: true, names: ["culipulse-prod"] }] } }));
  cell = ssoCellOf(flagged.host);
  assert.strictEqual(cell.children[1].children[0].textContent, "expired", "the broker's flag wins over the recorded line");
  assert.ok(has(cell.children[1].children[0], "c-red"));
  const none = await mount(claudeBox(), status());
  assert.strictEqual(ssoCellOf(none.host).children[1].textContent, "valid", "no signin: today's text");
  assert.strictEqual(buttons(ssoCellOf(none.host)).length, 0);
});

test("the SSO cell (U3): Sign in appears only when the sign-in needs it, and the state shows no button when it does not", async () => {
  for (const [signin, wantBtn] of [
    [{ state: "signed_in", until: left(12) }, true], [{ state: "signed_in", until: left(-3) }, true], [{ state: "expired" }, true], [{ state: "never" }, true],
    [{ state: "signed_in", until: left(40) }, false], [{ state: "renewable" }, false], [{ state: "incomplete" }, false], [{ state: "no_profile" }, false],
  ]) {
    const { host } = await mount(claudeBox(), signinAws(signin));
    assert.strictEqual(buttons(ssoCellOf(host)).length, wantBtn ? 1 : 0, JSON.stringify(signin));
  }
  const { host } = await mount(claudeBox(), signinAws({ state: "expired" }));
  const b = btn(ssoCellOf(host), "Sign in");
  assert.strictEqual(b.getAttribute("aria-label"), "Sign in to culipulse-prod");
  assert.strictEqual(b.dataset.acAct, "signin");
});

test("Sign in (U3): posts the connection's name to the session's own sso-login route and draws the flow with ssoFlowNodes", async () => {
  const login = { state: "waiting", uri: "https://device.sso.us-east-1.amazonaws.com/", uri_trusted: true, code: "ABCD-EFGH" };
  const p = await mountSign(claudeBox(), () => signinAws({ state: "expired" }), async () => ({ status: 200, body: { login } }));
  btn(ssoCellOf(p.host), "Sign in").onclick();
  await tick();
  assert.strictEqual(p.posts.length, 1);
  assert.strictEqual(p.posts[0].url, "/api/sessions/s1/aws/sso-login", "the existing session route, no new endpoint");
  assert.deepStrictEqual(p.posts[0].body, { name: "culipulse-prod" });
  assert.strictEqual(p.posts[0].init.headers["Content-Type"], "application/json");
  const wrap = p.host.querySelector(".ac-sso");
  assert.ok(wrap, "the flow hangs under the row");
  assert.strictEqual(wrap.querySelector(".flow-stub").textContent, "waiting:culipulse-prod");
  const call = p.box.flowCalls[p.box.flowCalls.length - 1];
  assert.strictEqual(JSON.stringify(call.sso), JSON.stringify({ st: login }), "the daemon's flow, as ssoFlowNodes reads it");
  assert.strictEqual(call.profile, "culipulse-prod");
  assert.strictEqual(btn(ssoCellOf(p.host), "Sign in").getAttribute("aria-disabled"), "true", "Sign in is inert while the flow waits");
  assert.strictEqual(p.box.timers.size, 1, "one watch runs while the flow waits");
});

test("Sign in (U3): a second press while the request is out or the flow waits is ignored", async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const login = { state: "waiting", uri: "https://device.sso.us-east-1.amazonaws.com/", uri_trusted: true, code: "ABCD" };
  const p = await mountSign(claudeBox(), () => signinAws({ state: "expired" }), async () => { await gate; return { status: 200, body: { login } }; });
  const press = () => btn(ssoCellOf(p.host), "Sign in").onclick();
  press();
  await tick();
  press();
  press();
  assert.strictEqual(p.posts.length, 1, "pressed twice while the request is out: one request");
  release();
  await tick();
  await tick();
  press();
  assert.strictEqual(p.posts.length, 1, "pressed while the flow waits: still one request");
  assert.strictEqual(p.box.timers.size, 1, "and one watch");
});

test("Sign in (U3): the watch re-reads the status, follows the flow to ok and stops; the line is the daemon's own state", async () => {
  const waiting = { state: "waiting", uri: "https://device.sso.us-east-1.amazonaws.com/", uri_trusted: true, code: "ABCD" };
  let reads = 0;
  let login = waiting;
  const sources = () => ({ sso: { sources: [{ expired: false, names: ["culipulse-prod"], login }] } });
  const p = await mountSign(claudeBox(), () => { reads++; return signinAws(login.state === "ok" ? { state: "signed_in", until: iso(480) } : { state: "expired" }, sources()); },
    async () => ({ status: 200, body: { login: waiting } }));
  btn(ssoCellOf(p.host), "Sign in").onclick();
  await tick();
  const r0 = reads;
  await fireTimers(p);
  assert.ok(reads > r0, "a tick re-reads the status");
  assert.strictEqual(p.host.querySelector(".flow-stub").textContent, "waiting:culipulse-prod");
  login = { state: "ok" };
  await fireTimers(p);
  assert.strictEqual(p.host.querySelector(".flow-stub").textContent, "ok:culipulse-prod");
  assert.strictEqual(p.box.timers.size, 0, "the watch stopped when the flow ended");
  assert.strictEqual(buttons(ssoCellOf(p.host)).length, 0, "the re-read says signed in, so Sign in is gone");
  assert.match(ssoCellOf(p.host).children[1].textContent, /^signed in until \d\d:\d\d$/);
});

test("Sign in (U3): the watch stops when the view closes or the session changes, and a flow the daemon dropped returns Sign in", async () => {
  const waiting = { state: "waiting", uri: "https://device.sso.us-east-1.amazonaws.com/", uri_trusted: true, code: "ABCD" };
  const mk = () => mountSign(claudeBox(), () => signinAws({ state: "expired" }), async () => ({ status: 200, body: { login: waiting } }));
  const a = await mk();
  btn(ssoCellOf(a.host), "Sign in").onclick();
  await tick();
  assert.strictEqual(a.box.timers.size, 1);
  a.handle.dispose();
  assert.strictEqual(a.box.timers.size, 0, "closing the view stops the watch");

  const b = await mk();
  b.box.lastSessions = [claudeBox(), claudeBox({ id: "s2" })];
  btn(ssoCellOf(b.host), "Sign in").onclick();
  await tick();
  assert.strictEqual(b.box.timers.size, 1);
  b.handle.update("s2");
  assert.strictEqual(b.box.timers.size, 0, "another session stops the first one's watch");

  const c = await mk(); // the status carries no flow for the connection: the daemon dropped it
  btn(ssoCellOf(c.host), "Sign in").onclick();
  await tick();
  await fireTimers(c);
  assert.strictEqual(c.box.timers.size, 0);
  assert.strictEqual(c.host.querySelector(".ac-sso"), null, "no flow left to draw");
  assert.strictEqual(btn(ssoCellOf(c.host), "Sign in").getAttribute("aria-disabled"), null, "Sign in is live again");
});

test("Sign in (U3): a host that cannot start it shows its command; a refusal toasts; Try again starts another", async () => {
  const cmd = await mountSign(claudeBox(), () => signinAws({ state: "expired" }), async () => ({ status: 502, body: { error: "x", command: "aws sso login --profile corp" } }));
  btn(ssoCellOf(cmd.host), "Sign in").onclick();
  await tick();
  assert.strictEqual(cmd.host.querySelector(".flow-stub").textContent, "cmd:aws sso login --profile corp");
  assert.strictEqual(cmd.box.timers.size, 0);
  btn(ssoCellOf(cmd.host), "Sign in").onclick();
  await tick();
  assert.strictEqual(cmd.posts.length, 2, "Sign in is not stuck after a 502");

  const no = await mountSign(claudeBox(), () => signinAws({ state: "expired" }), async () => ({ status: 403, body: { error: "x" } }));
  btn(ssoCellOf(no.host), "Sign in").onclick();
  await tick();
  assert.deepStrictEqual(no.box.toasts, [["Only a signed-in browser session can start an AWS sign-in.", true]]);
  assert.strictEqual(no.host.querySelector(".ac-sso"), null);

  const failed = { state: "failed" };
  const f = await mountSign(claudeBox(), () => signinAws({ state: "expired" }), async (n) => ({ status: 200, body: { login: n === 1 ? failed : { state: "waiting", code: "Z" } } }));
  btn(ssoCellOf(f.host), "Sign in").onclick();
  await tick();
  const retry = f.box.flowCalls[f.box.flowCalls.length - 1];
  assert.strictEqual(JSON.stringify(retry.sso), JSON.stringify({ st: failed }));
  retry.onRetry();
  await tick();
  assert.strictEqual(f.posts.length, 2, "Try again is the same Sign in");
});

test("Sign in (U3): a failed flow or a host command goes once the connection is signed in some other way", async () => {
  for (const [name, reply] of [
    ["a failed flow", { status: 200, body: { login: { state: "failed" } } }],
    ["a host command", { status: 502, body: { error: "x", command: "aws sso login --profile corp" } }],
  ]) {
    let signin = { state: "expired" };
    const p = await mountSign(claudeBox(), () => signinAws(signin), async () => reply);
    btn(ssoCellOf(p.host), "Sign in").onclick();
    await tick();
    assert.ok(p.host.querySelector(".ac-sso .flow-stub"), name + " shows under the row while the row still needs a sign-in");
    signin = { state: "signed_in", until: left(40) }; // signed in on the Credentials screen, in New session, or on the host
    await p.lex("accLoad")("s1", true); // the next status read
    assert.match(ssoCellOf(p.host).children[1].textContent, /^expires in 40 min$/, name);
    assert.strictEqual(buttons(ssoCellOf(p.host)).length, 0);
    assert.strictEqual(p.host.querySelector(".ac-sso"), null, name + " is gone once the row is signed in");
    signin = { state: "expired" }; // and it does not come back by itself
    await p.lex("accLoad")("s1", true);
    assert.strictEqual(p.host.querySelector(".ac-sso"), null, name + " does not return");
  }
});

test("Sign in (U3): while the agent waits on that sign-in the card below owns it: no second Sign in, no second flow", async () => {
  const s = claudeBox({ need: "sso", aws_connections: [conn({ sso_expired: true })] });
  const { host, box } = await mount(s, signinAws({ state: "expired" }, { sso: { sources: [{ expired: true, names: ["culipulse-prod"] }] } }));
  assert.strictEqual(buttons(ssoCellOf(host)).length, 0);
  assert.ok(host.querySelector(".ac-sso .ssocard"));
  assert.strictEqual(box.flowCalls.length, 0);
  const idle = claudeBox({ aws_connections: [conn({ sso_expired: true })] }); // flagged, the agent not blocked on it
  const q = await mount(idle, signinAws({ state: "expired" }, { sso: { sources: [{ expired: true, names: ["culipulse-prod"] }] } }));
  assert.strictEqual(ssoCellOf(q.host).children[1].children[0].textContent, "expired");
  assert.strictEqual(buttons(ssoCellOf(q.host)).length, 1, "the placeholder promises a card later; Sign in works now");
});

test("a sign-in status that is neither valid nor expired stays neutral text, and nothing in the Access view is amber", async () => {
  // The model names only valid / expired / unknown ("" for static keys or a status not read yet); an unknown one is a dash.
  const { host } = await mount(claudeBox({ aws_connections: [conn()] }), status({ sso: { sources: [] } }));
  const sso = host.querySelector(".ac-conn").children[2];
  assert.strictEqual(sso.children[0].textContent, "SSO");
  assert.strictEqual(sso.children[1].textContent, "—");
  assert.strictEqual(sso.children[1].children.length, 0, "plain fg text, no tone span");
  const src = read("accesstab.js").replace(/\/\/.*$/gm, "");
  assert.doesNotMatch(src, /amber/, "the view applies no amber class");
  assert.doesNotMatch(accessCss(), /amber/, "and its rules name none");
});

test("a broker error on a connection is one red line under its row", async () => {
  const aws = status({ connections: [{ name: "culipulse-prod", stats: { mints: 2, last_mint: ago(30), last_error: "sts: access denied" } }] });
  const { host } = await mount(claudeBox(), aws);
  const notes = host.querySelector(".ac-blk").querySelectorAll(".ac-connnote");
  assert.deepStrictEqual(notes.map((n) => n.textContent), ["Base role: no broad writes found", "sts: access denied"]);
  assert.ok(has(notes[1].children[0], "t-sm", "c-red"));
});

// ---- M6.3 / M6.4: recent credential events -----------------------------------------------------------

// Six rows, newest first: an elevated mint, the grant that opened the window, a GitHub mint, an older mint, a denied
// scope from days ago, a broker error.
function eventsStatus() {
  return status({
    recent: [
      { time: ago(5), provider: "aws", entry: "culipulse-prod", outcome: "minted", elevated: true },
      { time: ago(40), provider: "github", subject: "culiops", outcome: "minted" },
      { time: ago(60), provider: "aws", entry: "culipulse-prod", outcome: "minted", elevated: false },
      { time: new Date(Date.now() - 6 * 86400000).toISOString(), provider: "aws", entry: "culipulse-prod", outcome: "denied_scope" },
      { time: new Date(Date.now() - 7 * 86400000).toISOString(), provider: "aws", entry: "culipulse-prod", outcome: "sts_error" },
    ],
    approvals: [granted({ ts: Date.now() - 20 * MIN })],
  });
}
const evRows = (host) => host.querySelectorAll("section.ac-events.card table.tbl tbody tr");
const evCells = (tr) => tr.querySelectorAll("td");

test("recent events: the Time / Provider / Subject / Outcome / Elevated heads; tinted rows are exactly the tint rows; \"yes\" is red; \"denied scope\" is muted", async () => {
  const { host } = await mount(open(12), eventsStatus());
  const table = host.querySelector(".ac-events.card table.tbl");
  assert.ok(table, "the events card holds a kit table");
  assert.ok(has(table, "ac-tbl"));
  const heads = table.querySelectorAll("thead th");
  assert.deepStrictEqual(heads.map((h) => h.textContent), ["Time", "Provider", "Subject", "Outcome", "Elevated"]);
  assert.ok(heads.every((h) => classes(h).length === 0), "every head is left-aligned and unclassed (no .num here)");
  assert.ok(heads.every((h) => h.getAttribute("scope") === "col"));

  const rows = evRows(host);
  assert.strictEqual(rows.length, 6);
  const tinted = rows.filter((r) => has(r, "is-elevated"));
  assert.deepStrictEqual(tinted.map((r) => evCells(r)[1].textContent), ["aws", "approval"], "the elevated mint and the grant, nothing else");
  assert.ok(rows.filter((r) => !has(r, "is-elevated")).every((r) => r.className === ""), "an untinted row carries no class");

  // Time and Provider: sub cells, the time tabular.
  for (const r of rows) {
    const c = evCells(r);
    assert.strictEqual(c.length, 5);
    assert.ok(has(c[0], "sub", "tnum") && has(c[1], "sub"));
    assert.strictEqual(c[3].className, "", "Outcome carries no class: its tone is on a span");
    assert.strictEqual(c[4].className, "", "Elevated carries no class");
  }
  assert.match(evCells(rows[0])[0].textContent, /^\d\d:\d\d$/);
  assert.match(evCells(rows[4])[0].textContent, /^\d{1,2} \w{3} \d\d:\d\d$/, "an earlier day carries its date");

  // Outcome: minted green, a refusal muted (never red), an error red, a person's decision plain.
  const out = (i) => evCells(rows[i])[3];
  assert.strictEqual(out(0).children[0].textContent, "minted");
  assert.ok(has(out(0).children[0], "c-ok"));
  assert.strictEqual(out(1).textContent, "you (browser)");
  assert.strictEqual(out(1).children.length, 0, "plain fg text, no span");
  assert.strictEqual(out(4).children[0].textContent, "denied scope");
  assert.ok(has(out(4).children[0], "muted") && !has(out(4).children[0], "c-red"), "denied scope is muted, never red");
  assert.strictEqual(out(5).children[0].textContent, "sts error");
  assert.ok(has(out(5).children[0], "c-red"), "a broker error is red");

  // Elevated: "yes" red 500, "no" plain, the approval's blank.
  const el = (i) => evCells(rows[i])[4];
  assert.strictEqual(el(0).children[0].textContent, "yes");
  assert.ok(has(el(0).children[0], "c-red", "w-500"));
  assert.strictEqual(el(1).textContent, "");
  assert.strictEqual(el(2).textContent, "no");
  assert.strictEqual(el(2).children.length, 0, "no is plain fg text");
});

test("event subjects: a credential is its mono name; an approval is a sentence with the name mono and the reason muted in quotes", async () => {
  const { host } = await mount(open(12), eventsStatus());
  const rows = evRows(host);
  const subj = (i) => evCells(rows[i])[2];
  assert.ok(has(subj(0), "ac-subj"));
  assert.strictEqual(subj(0).children.length, 1);
  assert.ok(has(subj(0).children[0], "mono", "t-sm"));
  assert.strictEqual(subj(0).textContent, "culipulse-prod");
  const ap = subj(1);
  assert.strictEqual(ap.textContent, "granted 30 min on culipulse-prod · “rotate KMS key”");
  assert.ok(ap.children[0] instanceof Text && ap.children[0].textContent === "granted 30 min on ", "the sentence is a text node");
  const parts = ap.children.filter((c) => c instanceof Node);
  assert.deepStrictEqual(parts.map((c) => [c.tag, c.className, c.textContent]), [["span", "mono t-sm", "culipulse-prod"], ["span", "muted", " · “rotate KMS key”"]]);
  assert.strictEqual(subj(2).textContent, "culiops");
});

test("an approval without a reason or a connection stays a plain sentence", async () => {
  const aws = status({ approvals: [
    { ts: Date.now() - 2 * MIN, action: "sso_login_ok", name: "", reason: "" },
    { ts: Date.now() - 4 * MIN, action: "dropped", name: "culipulse-prod", reason: "" },
  ] });
  const { host } = await mount(claudeBox(), aws);
  const rows = evRows(host);
  assert.strictEqual(evCells(rows[0])[2].textContent, "sign-in ok");
  assert.strictEqual(evCells(rows[0])[2].children.length, 0);
  assert.strictEqual(evCells(rows[1])[2].textContent, "dropped on culipulse-prod");
  assert.deepStrictEqual(evCells(rows[1])[2].children.filter((c) => c instanceof Node).map((c) => c.textContent), ["culipulse-prod"], "only the name is a span; there is no reason span");
  assert.ok(rows.every((r) => !has(r, "is-elevated")), "a drop is not write access");
});

test("the card head says \"Last 20 ·\" and \"Full history in Audit\" calls openAudit({session: sid})", async () => {
  const { host, box } = await mount(open(12), eventsStatus());
  const head = host.querySelector(".ac-events").children[0];
  assert.strictEqual(head.className, "card-head");
  assert.deepStrictEqual(head.children.map((c) => [c.tag, c.className, c.textContent]), [
    ["h2", "t-md w-600", "Recent credential events"], ["span", "ph-spacer", ""], ["span", "t-sm muted", "Last 20 ·"], ["button", "link t-sm", "Full history in Audit"],
  ]);
  const full = head.children[3];
  assert.strictEqual(full.type, "button");
  full.click();
  assert.deepStrictEqual(box.audits, [{ session: "s1" }]);
});

test("an events card with nothing to show says why, without a table", async () => {
  const none = await mount(claudeBox(), status());
  assert.strictEqual(none.host.querySelector("table"), null);
  assert.match(none.host.querySelector(".ac-events").textContent, /No credential events yet\./);
  assert.strictEqual(none.host.querySelector(".ac-events button").textContent, "Full history in Audit", "the link stays: the history may hold what the list does not");
  // A read that failed before anything loaded.
  const p = page();
  p.box.lastSessions = [claudeBox()];
  p.box.fetch = async () => ({ status: 500 });
  p.box.paneViewRenderers.access(p.host, "s1");
  await tick();
  assert.match(p.host.querySelector(".ac-events").textContent, /Could not read the credential log\./);
});

test("before the first read the events card holds the shared pending line, not a plain Loading… text", () => {
  const p = page();
  p.box.lastSessions = [claudeBox()];
  p.box.fetch = () => new Promise(() => {});
  p.box.paneViewRenderers.access(p.host, "s1");
  const card = p.host.querySelector(".ac-events");
  const line = card.querySelector(".pending-line");
  assert.ok(line, "the pending line is in the events card");
  assert.strictEqual(line.textContent, "Loading…");
  assert.ok(has(line, "pending-late"), "delayed by CSS");
  assert.doesNotMatch(card.textContent, /No credential events yet|Could not read/);
});

test("write-window decisions that could not be read say so under the table", async () => {
  const aws = eventsStatus();
  delete aws.approvals;
  const { host } = await mount(open(12), aws);
  assert.match(host.querySelector(".ac-events").textContent, /Write-window decisions are unavailable right now\./);
  assert.strictEqual(evRows(host).length, 5);
});

// ---- the keyboard: a button the keyboard is on is never [disabled], and a repaint hands it back ------------

test("Elevate… stays a focusable button while a grant or drop is in flight: aria-disabled and a click guard, never [disabled]", async () => {
  const { doc, host, handle, lex } = await mount(claudeBox(), status());
  const first = btn(host, "Elevate…");
  first.focus();
  lex("accBusy").add("s1");
  handle.update();
  settle(doc);
  const busy = btn(host, "Elevate…");
  assert.strictEqual(busy.getAttribute("aria-disabled"), "true", "closed-looking");
  assert.strictEqual(busy.disabled, false, "but not [disabled]: that would drop the keyboard to <body>");
  assert.ok(doc.activeElement === busy, "the keyboard is on the button the repaint built");
  assert.ok(host.contains(doc.activeElement));
  busy.click();
  assert.strictEqual(host.querySelector('[data-ac="reason"]'), null, "a press while busy opens no panel");
  lex("accBusy").delete("s1");
  handle.update();
  const live = btn(host, "Elevate…");
  assert.strictEqual(live.getAttribute("aria-disabled"), null);
  assert.ok(doc.activeElement === live, "and back again, still on it");
  live.click();
  const reason = host.querySelector('[data-ac="reason"]');
  assert.ok(reason, "a press when idle opens the panel");
  assert.ok(doc.activeElement === reason, "and the panel takes the keyboard to its reason field");
});

test("Extend keeps focus the same way", async () => {
  const { doc, host, handle, lex } = await mount(open(12), status({ approvals: [granted()] }));
  btn(host, "Extend").focus();
  lex("accBusy").add("s1");
  handle.update();
  settle(doc);
  const busy = btn(host, "Extend");
  assert.strictEqual(busy.getAttribute("aria-disabled"), "true");
  assert.strictEqual(busy.disabled, false);
  assert.ok(doc.activeElement === busy);
  busy.click();
  assert.strictEqual(host.querySelector('[data-ac="reason"]'), null);
  lex("accBusy").delete("s1");
  handle.update();
  assert.ok(doc.activeElement === btn(host, "Extend"));
});

test("an Elevate… the row cannot offer (another connection holds the window) says why in its title and is aria-disabled", async () => {
  const s = claudeBox({ aws_connections: [conn({ name: "culipulse-prod", elevated_until: iso(25) }), conn({ name: "culipulse-dev", label: "culipulse-dev", prod: false })] });
  const aws = status({ approvals: [granted()], connections: [{ name: "culipulse-prod", stats: { mints: 1, last_mint: ago(5) } }, { name: "culipulse-dev", stats: { mints: 0 } }] });
  const { host } = await mount(s, aws);
  const dev = host.querySelectorAll(".ac-conn").find((r) => r.children[0].querySelector(".ac-name").children[0].textContent === "culipulse-dev");
  const b = btn(dev, "Elevate…");
  assert.ok(b);
  assert.strictEqual(b.getAttribute("aria-disabled"), "true");
  assert.strictEqual(b.disabled, false);
  assert.strictEqual(b.title, "Drop culipulse-prod first");
});

test("the reason a blocked Elevate… gives is the model's own sentence, verbatim, and the view writes none of its own", async () => {
  // Credentials issued for culipulse-prod before a Drop are still valid: the server's conn_blocked sentence names why the
  // other connection cannot be elevated yet. Both sentences already ship (elevation.js grantPanel, shown in the grant panel).
  const sentence = "Credentials already issued for culipulse-prod are still valid; wait until they expire.";
  const s = claudeBox({ aws_connections: [conn(), conn({ name: "culipulse-dev", label: "culipulse-dev", prod: false })] });
  const aws = status({
    connections: [{ name: "culipulse-prod", stats: { mints: 1, last_mint: ago(5) } }, { name: "culipulse-dev", stats: { mints: 0 } }],
    elevation: { active: false, name: "culipulse-prod", last_valid: iso(10) },
    elevate: { host_sessions: [], conn_blocked: { "culipulse-dev": sentence } },
  });
  const { host } = await mount(s, aws);
  const rowOf = (name) => host.querySelectorAll(".ac-conn").find((r) => r.children[0].querySelector(".ac-name").children[0].textContent === name);
  const dev = btn(rowOf("culipulse-dev"), "Elevate…");
  assert.strictEqual(dev.getAttribute("aria-disabled"), "true");
  assert.strictEqual(dev.title, sentence);
  const prod = btn(rowOf("culipulse-prod"), "Elevate…");
  assert.strictEqual(prod.getAttribute("aria-disabled"), null, "the connection the credentials came from is not blocked by them");
  assert.ok(!prod.title, "and gives no reason");
  assert.doesNotMatch(read("accesstab.js").replace(/\/\/.*$/gm, ""), /Drop [^"\n]*first|"[^"\n]* first"/, "no wording of its own: it comes from grantPanel");
});

test("Full history in Audit keeps focus when the events card is rebuilt under it", async () => {
  const { doc, host, handle, lex } = await mount(open(12), eventsStatus());
  const before = btn(host, "Full history in Audit");
  before.focus();
  lex("accData").get("s1").aws.recent.unshift({ time: ago(1), provider: "aws", entry: "culipulse-prod", outcome: "minted", elevated: true });
  handle.update();
  settle(doc);
  assert.strictEqual(evRows(host).length, 7, "the card was rebuilt with the new row");
  const after = btn(host, "Full history in Audit");
  assert.ok(after !== before, "a new node");
  assert.ok(doc.activeElement === after, "the keyboard went with it, not to <body>");
});

// G3-D3: fill() used to give the keyboard back by the button's POSITION among the section's buttons, so with three
// connections Cancel on the first landed on the third's Elevate…, and Cancel on the others fell to the view host. It is
// the control's identity now (its connection and its action), and a closed panel's Cancel goes to its own row's Elevate….
const THREE = () => claudeBox({ aws_connections: [conn(), conn({ name: "culipulse-dev", label: "culipulse-dev", prod: false }), conn({ name: "culipulse-stage", label: "culipulse-stage", prod: false })] });
const THREE_STATUS = () => status({ connections: ["culipulse-prod", "culipulse-dev", "culipulse-stage"].map((name) => ({ name, stats: { mints: 1, last_mint: ago(5) } })) });
const ownerOf = (n) => {
  let b = n;
  while (b && !classes(b).includes("ac-blk")) b = b.parent;
  return b ? b.querySelector(".ac-name").children[0].textContent : null;
};

test("Cancel on any of three connections gives the keyboard to THAT connection's Elevate…, not another's and not the view (G3-D3)", async () => {
  for (const name of ["culipulse-prod", "culipulse-dev", "culipulse-stage"]) {
    const { doc, host } = await mount(THREE(), THREE_STATUS());
    const elevates = () => buttons(host).filter((b) => b.textContent === "Elevate…");
    assert.strictEqual(elevates().length, 3);
    elevates().find((b) => ownerOf(b) === name).click();
    const panel = host.querySelector(".ac-panel");
    assert.ok(panel && ownerOf(panel) === name, "the panel opened under " + name);
    const cancel = btn(panel, "Cancel");
    cancel.focus();
    cancel.click();
    assert.strictEqual(host.querySelector(".ac-panel"), null, "the panel closed");
    const a = doc.activeElement;
    assert.ok(a && a !== host, name + ": focus is not on the view host");
    assert.strictEqual(a.textContent, "Elevate…", name + ": it is an Elevate…");
    assert.strictEqual(ownerOf(a), name, "and it is " + name + "'s");
    assert.ok(elevates().includes(a), "a button of the rebuilt section, not a stale node");
  }
});

test("Cancel on the one connection goes to its Elevate…, and an open window's Extend is where Cancel returns on an extending row", async () => {
  const one = await mount(claudeBox(), status());
  btn(one.host, "Elevate…").click();
  btn(one.host, "Cancel").focus();
  btn(one.host, "Cancel").click();
  assert.ok(one.doc.activeElement === btn(one.host, "Elevate…"), "the seeded single connection too (it used to fall to the view host)");
  const ext = await mount(open(12), status({ approvals: [granted()] }));
  btn(ext.host, "Extend").click();
  btn(ext.host, "Cancel").focus();
  btn(ext.host, "Cancel").click();
  assert.ok(ext.doc.activeElement === btn(ext.host, "Extend"), "an Extend row gets its Extend back");
});

test("a repaint keeps the keyboard on the same control of the same connection, among three of them (G3-D3)", async () => {
  const { doc, host, handle, lex } = await mount(THREE(), THREE_STATUS());
  const on = (name) => buttons(host).filter((b) => b.textContent === "Elevate…").find((b) => ownerOf(b) === name);
  for (const name of ["culipulse-stage", "culipulse-dev", "culipulse-prod"]) {
    on(name).focus();
    lex("accBusy").add("s1");
    handle.update();
    lex("accBusy").delete("s1");
    handle.update();
    assert.ok(doc.activeElement === on(name), name + ": still on its own Elevate…");
  }
  // A panel's own buttons are identified the same way: the window choices and Grant keep the keyboard on themselves.
  on("culipulse-dev").click();
  const panel = () => host.querySelector(".ac-panel");
  const seg = () => buttons(panel()).filter((b) => /min$/.test(b.textContent));
  assert.ok(seg().length >= 2, "the panel offers windows");
  seg()[1].focus();
  const label = seg()[1].textContent;
  lex("accBusy").add("s1");
  handle.update();
  assert.strictEqual(doc.activeElement.textContent, label, "the window choice keeps the keyboard when the section is rebuilt");
  assert.strictEqual(ownerOf(doc.activeElement), "culipulse-dev");
  lex("accBusy").delete("s1");
});

test("when the control the keyboard was on is gone and its row is too, it goes to the view, not <body>", async () => {
  const { box, doc, host, handle } = await mount(claudeBox(), status());
  btn(host, "Elevate…").click();
  btn(host, "Cancel").focus();
  box.lastSessions = []; // the session leaves the list: no panel, no row, no Elevate…
  handle.update();
  assert.strictEqual(host.querySelector(".ac-panel"), null);
  assert.ok(doc.activeElement === host, "focus is on the view host (tabindex -1)");
});

test("a poll that changes nothing rebuilds nothing", async () => {
  const { host, handle } = await mount(open(12), eventsStatus());
  const sels = ["section.ac-cont", "section.ac-creds", "section.ac-events"];
  const nodes = sels.map((q) => host.querySelector(q));
  assert.ok(nodes.every(Boolean));
  handle.update();
  handle.update();
  assert.deepStrictEqual(sels.map((q, i) => host.querySelector(q) === nodes[i]), [true, true, true]);
});

// ---- the grant panel: unchanged in behaviour, on kit parts -------------------------------------------

test("the grant panel keeps its data-ac fields, the typing guard and Enter; Grant is aria-disabled until the form is valid", async () => {
  const { doc, host, box, handle, lex } = await mount(claudeBox(), status());
  btn(host, "Elevate…").click();
  const panel = host.querySelector(".ac-panel");
  assert.ok(panel);
  assert.strictEqual(panel.getAttribute("role"), "group");
  assert.strictEqual(panel.getAttribute("aria-label"), "Grant write access · culipulse-prod");
  assert.match(panel.children[0].textContent, /^Grant write on culipulse-prod to this session\. Credentials already issued stay valid until they expire\.$/);

  const seg = panel.querySelector(".seg");
  assert.strictEqual(seg.getAttribute("aria-label"), "Window");
  const items = seg.querySelectorAll(".seg-item");
  assert.deepStrictEqual(items.map((b) => b.textContent), ["30 min", "60 min"]);
  assert.deepStrictEqual(items.map((b) => b.getAttribute("aria-pressed")), ["true", "false"]);
  items[1].click();
  assert.deepStrictEqual(items.map((b) => b.getAttribute("aria-pressed")), ["false", "true"]);
  items[0].click();

  const reason = panel.querySelector('[data-ac="reason"]');
  const typed = panel.querySelector('[data-ac="typed"]');
  assert.ok(has(reason, "input") && reason.tag === "input" && reason.maxLength === 200);
  assert.ok(has(typed, "input", "mono") && typed.tag === "input", "a prod binding asks for its label");
  assert.ok(doc.activeElement === reason);
  assert.ok(panel.querySelector("label").htmlFor === reason.id);

  const cancel = btn(panel, "Cancel");
  const grant = buttons(panel).find((b) => /^Grant write/.test(b.textContent));
  assert.ok(has(cancel, "btn") && has(grant, "btn", "btn-primary"));
  assert.strictEqual(grant.textContent, "Grant write · 30 min");
  assert.strictEqual(grant.getAttribute("aria-disabled"), "true");
  assert.strictEqual(grant.disabled, false, "aria-disabled, never [disabled]");
  grant.click();
  assert.deepStrictEqual(box.grants, [], "an incomplete form sends nothing");

  reason.value = "rotate KMS key";
  reason.oninput();
  assert.strictEqual(grant.getAttribute("aria-disabled"), "true", "a prod label is still to type");
  typed.value = "culipulse-prod";
  typed.oninput();
  assert.strictEqual(grant.getAttribute("aria-disabled"), null);

  // The typing guard: a field with focus keeps the credentials section where it is.
  const creds = host.querySelector(".ac-creds");
  lex("accData").get("s1").aws.stats.mints = 3;
  handle.update();
  assert.ok(host.querySelector(".ac-creds") === creds, "the section is not rebuilt under the operator's typing");
  assert.strictEqual(reason.value, "rotate KMS key");

  // Enter in a field sends it.
  reason.focus();
  reason.onkeydown({ key: "Enter", preventDefault() {} });
  await tick();
  assert.deepStrictEqual(box.grants, [{ sid: "s1", name: "culipulse-prod", minutes: 30, reason: "rotate KMS key", confirm_label: "culipulse-prod" }]);
});

test("the grant panel says what the window can read and pass, and warns when IAM changes are allowed (#211, #302)", async () => {
  const texts = (p) => [...p.querySelectorAll("p"), ...p.querySelectorAll(".ac-warn")].map((n) => n.textContent);
  let m = await mount(claudeBox(), status());
  btn(m.host, "Elevate…").click();
  let t = texts(m.host.querySelector(".ac-panel"));
  assert.ok(t.includes("Cannot pass IAM roles (set pass_role_prefix to allow Lambda/ECS applies)"), t.join("|"));
  assert.ok(!t.some((x) => /Can read objects|Can pass roles|advisory/.test(x)), "nothing extra when no option is set");
  const BP = "Cannot change bucket policies, ACLs or public access blocks";
  assert.strictEqual(t.filter((x) => x === BP).length, 1, "no box prefix: the exposure calls are denied on every bucket (#307)");
  assert.ok(!t.some((x) => /can still be exposed|^Can change bucket/.test(x)), t.join("|"));
  // #324: the resource policies of the other denied data are blocked in every window; KMS is what remains.
  const RP = "Cannot change the resource policies of DynamoDB tables, SSM parameters or secrets. KMS key policies and grants can still change";
  assert.strictEqual(t.filter((x) => x === RP).length, 1, "the resource-policy line is shown in every window (#324)");

  const el = { role_arn: WRITE, max_minutes: 60, allow_iam: true, box_bucket_prefix: "culibox-", pass_role_prefix: "lab-" };
  m = await mount(claudeBox({ aws_connections: [conn({ elevate: el })] }), status());
  btn(m.host, "Elevate…").click();
  t = texts(m.host.querySelector(".ac-panel"));
  assert.ok(t.includes("Can read objects in buckets named culibox-*"), t.join("|"));
  // #307 review: the bucket and data-read blocks bind these credentials only, not code running as a passed role.
  assert.ok(t.includes("Can pass roles named lab-*. Code running as one of these roles is not bound by this window's blocks"), t.join("|"));
  assert.ok(!t.some((x) => /^Cannot pass IAM roles/.test(x)));
  const BPBox = "Can change bucket policies, ACLs and public access blocks only on buckets named culibox-*, so those can be made public";
  assert.strictEqual(t.filter((x) => x === BPBox).length, 1, "with a box prefix: the exception is named (#307)");
  assert.ok(!t.includes(BP), t.join("|"));
  assert.strictEqual(t.filter((x) => x === RP).length, 1, "no option changes the resource-policy line (#324)");
  const span = [...m.host.querySelectorAll(".ac-panel p")].find((p) => p.textContent === BPBox).querySelector(".mono");
  assert.strictEqual(span && span.textContent, "culibox-*", "the prefix is shown as code");
  assert.ok(t.includes("With IAM changes allowed, the agent can create and use its own roles and change existing ones, so this window's blocks are advisory."), t.join("|"));
});

// #392: the lines a grant panel shows before the click, in the approved words (design 5.5).
const GUARDRAIL_LEAD = "Write windows need the CuliBox guardrail on this account's write role. Run";
const GUARDRAIL_TAIL = " in docs/aws/agent-role, then grant again.";
const GUARDRAIL_LINE = GUARDRAIL_LEAD + " terraform apply" + GUARDRAIL_TAIL;
const PROD_LINE = "This connection is marked production and its account allows deletes. Turn the opt-out off in docs/aws/agent-role, or remove the production mark.";
const DANGER_LINE = "This account allows deletes: this window can delete databases, instances, volumes, snapshots and backups.";
const CANNOT_LINE = "Cannot delete databases, instances, volumes, snapshots, backups or VPCs, or schedule a key's deletion.";
const KMS_LINE = "Cannot change the resource policies of DynamoDB tables, SSM parameters or secrets. KMS key policies and grants can still change";

test("the Access grant panel shows the apply step for a missing or outdated guardrail, with the command and a copy button (#392)", async () => {
  const withG = (g) => status({ elevate: { host_sessions: [], guardrail: g } });
  const warns = (m) => m.host.querySelectorAll(".ac-panel .ac-warn").filter((w) => w.textContent.startsWith("Write windows need"));
  for (const g of [{ "culipulse-prod": "attached" }, { "culipulse-prod": "unverified" }, { other: "missing" }, { other: "outdated" }, {}, undefined]) {
    const m = await mount(claudeBox(), withG(g));
    btn(m.host, "Elevate…").click();
    assert.strictEqual(warns(m).length, 0, "no line for " + JSON.stringify(g));
  }
  for (const state of ["missing", "outdated"]) {
    const m = await mount(claudeBox(), withG({ "culipulse-prod": state }));
    btn(m.host, "Elevate…").click();
    const [w] = warns(m);
    assert.strictEqual(warns(m).length, 1, state);
    assert.ok(has(w, "ac-warn"));
    assert.ok(!has(w, "ac-danger"), "the apply step is not the red line");
    const code = w.querySelector("code");
    assert.strictEqual(code.textContent, "terraform apply");
    assert.strictEqual(w.textContent, GUARDRAIL_LINE + " Copy", state);
    // Grant is untouched by the refusal: the server decides.
    const panel = m.host.querySelector(".ac-panel");
    const grant = buttons(panel).find((b) => /^Grant write/.test(b.textContent));
    assert.ok(grant && grant.disabled !== true, "Grant is not disabled by the refusal");
    const plain = await mount(claudeBox(), withG({}));
    btn(plain.host, "Elevate…").click();
    const gp = buttons(plain.host.querySelector(".ac-panel")).find((b) => /^Grant write/.test(b.textContent));
    assert.strictEqual(gp.getAttribute("aria-disabled"), grant.getAttribute("aria-disabled"), "the same Grant state with and without the refusal");
    // Copy: the command goes through copyText, and the toast says whether it worked.
    const copy = btn(w, "Copy");
    assert.strictEqual(copy.type, "button");
    const copied = [];
    m.box.copyText = (t, done) => { copied.push(t); done(copied.length === 1); };
    copy.onclick();
    copy.onclick();
    assert.deepStrictEqual(copied, ["terraform apply", "terraform apply"]);
    assert.deepStrictEqual(m.box.toasts.slice(-2), [["Command copied", false], ["Could not copy. Select the command and copy it.", true]]);
  }
});

// #392 (Review Focus 4): "unverified" and "not_checked" show nothing before the click. Grant runs the live check,
// and its 409 text shows in the error line.
test("an unverified or not-checked guardrail shows no pre-click line (#392)", async () => {
  const withG = (g, r) => status({ elevate: { host_sessions: [], guardrail: g, guardrail_reason: r } });
  for (const r of ["timeout", "missing_permissions", "sso_expired", "not_checked", "error", undefined]) {
    const m = await mount(claudeBox(), withG({ "culipulse-prod": "unverified" }, r && { "culipulse-prod": r }));
    btn(m.host, "Elevate…").click();
    const panel = m.host.querySelector(".ac-panel");
    assert.strictEqual(panel.querySelectorAll(".ac-warn").filter((w) => /guardrail|check/i.test(w.textContent)).length, 0, "no guardrail line for " + String(r));
    assert.strictEqual(panel.querySelectorAll(".ac-danger").length, 0);
    assert.ok(!/Cannot delete/.test(panel.textContent), "no cannot line either");
    assert.strictEqual(panel.querySelector("code"), null);
    // The form complete: Grant is live, never aria-disabled by the missing line.
    const reason = m.host.querySelector('[data-ac="reason"]');
    const typed = m.host.querySelector('[data-ac="typed"]');
    reason.value = "rotate KMS key"; reason.oninput();
    typed.value = "culipulse-prod"; typed.oninput();
    const grant = buttons(m.host.querySelector(".ac-panel")).find((b) => /^Grant write/.test(b.textContent));
    assert.ok(grant, "Grant button present");
    assert.notStrictEqual(grant.getAttribute("aria-disabled"), "true", "Grant is live for " + String(r));
  }
});

test("an opted-out account shows the red line and no cannot line (#392)", async () => {
  const m = await mount(claudeBox({ aws_connections: [conn({ prod: false })] }), status({ elevate: { host_sessions: [], guardrail: { "culipulse-prod": "deletes_allowed" } } }));
  btn(m.host, "Elevate…").click();
  const panel = m.host.querySelector(".ac-panel");
  const red = panel.querySelectorAll(".ac-danger");
  assert.strictEqual(red.length, 1);
  assert.strictEqual(red[0].textContent, DANGER_LINE);
  assert.ok(has(red[0], "ac-warn", "ac-danger"));
  assert.ok(!/Cannot delete/.test(panel.textContent), "no cannot line");
  assert.ok(!panel.textContent.includes("Write windows need"), "not the apply step");
  assert.ok(!panel.textContent.includes(PROD_LINE));
  const grant = buttons(panel).find((b) => /^Grant write/.test(b.textContent));
  assert.ok(grant && grant.disabled !== true, "Grant stays enabled: the server decides");
});

test("a prod connection on an opted-out account shows the production refusal, not the red line (#392)", async () => {
  const m = await mount(claudeBox(), status({ elevate: { host_sessions: [], guardrail: { "culipulse-prod": "deletes_allowed" } } }));
  btn(m.host, "Elevate…").click();
  const panel = m.host.querySelector(".ac-panel");
  const warns = panel.querySelectorAll(".ac-warn").filter((w) => w.textContent === PROD_LINE);
  assert.strictEqual(warns.length, 1);
  assert.ok(!has(warns[0], "ac-danger"), "a refusal, not the red line");
  assert.strictEqual(warns[0].querySelector("code"), null);
  assert.strictEqual(buttons(warns[0]).length, 0);
  assert.strictEqual(panel.querySelectorAll(".ac-danger").length, 0);
  assert.ok(!panel.textContent.includes(DANGER_LINE));
  const grant = buttons(panel).find((b) => /^Grant write/.test(b.textContent));
  assert.ok(grant && grant.disabled !== true, "Grant stays enabled: the server decides");
});

test("an attached guardrail adds the cannot-delete line (#392)", async () => {
  const m = await mount(claudeBox(), status({ elevate: { host_sessions: [], guardrail: { "culipulse-prod": "attached" } } }));
  btn(m.host, "Elevate…").click();
  const panel = m.host.querySelector(".ac-panel");
  const ps = panel.querySelectorAll("p").map((p) => p.textContent);
  assert.strictEqual(ps.filter((x) => x === CANNOT_LINE).length, 1);
  assert.strictEqual(ps.indexOf(CANNOT_LINE), ps.indexOf(KMS_LINE) + 1, "right after the KMS line");
  assert.ok(has(panel.querySelectorAll("p").find((p) => p.textContent === CANNOT_LINE), "t-sm", "muted"));
  assert.strictEqual(panel.querySelectorAll(".ac-danger").length, 0);
  assert.ok(!panel.textContent.includes("Write windows need"));
  // No line when the state is anything else.
  for (const g of [{ "culipulse-prod": "missing" }, { "culipulse-prod": "unverified" }, { other: "attached" }, {}]) {
    const x = await mount(claudeBox(), status({ elevate: { host_sessions: [], guardrail: g } }));
    btn(x.host, "Elevate…").click();
    assert.ok(!x.host.querySelector(".ac-panel").textContent.includes("Cannot delete"), JSON.stringify(g));
  }
});

// #392 design G4: after a restart a non-prod first grant on an opted-out account shows no line before the click (the
// state is unverified / not_checked). The grant's own check fills the server's cache, and the reload the grant triggers
// reads it, so the next panel (Extend) shows the red line with nothing done by the operator.
test("a grant's own check reaches the panel: the next Extend shows the red line on an opted-out account (#392)", async () => {
  const unverified = status({ elevate: { host_sessions: [], guardrail: { "culipulse-prod": "unverified" }, guardrail_reason: { "culipulse-prod": "not_checked" } } });
  const optedOut = status({ elevate: { host_sessions: [], guardrail: { "culipulse-prod": "deletes_allowed" } } });
  const { host, box } = await mount(claudeBox({ aws_connections: [conn({ prod: false })] }), unverified);
  btn(host, "Elevate…").click();
  await tick(); // the read the open panel starts ends before the grant's own reload
  let panel = host.querySelector(".ac-panel");
  assert.strictEqual(panel.querySelectorAll(".ac-danger").length, 0, "no red line before the first grant");
  const reason = host.querySelector('[data-ac="reason"]');
  reason.value = "rotate KMS key"; reason.oninput();
  // The daemon: the grant ran its check, cached deletes_allowed, opened a window; the status read now says so.
  let reads = 0;
  box.fetch = async (url) => { if (/\/aws$/.test(url)) { reads++; return { status: 200, json: async () => optedOut }; } return { status: 204 }; };
  box.elevGrant = async (sid, o) => { box.grants.push({ sid, ...o }); box.lastSessions = [open(12, { aws_connections: [conn({ prod: false, elevated_until: iso(12) })] })]; return null; };
  host.querySelector('[data-ac="reason"]').onkeydown({ key: "Enter", preventDefault() {} });
  await tick();
  assert.strictEqual(box.grants.length, 1);
  assert.ok(reads >= 1, "the grant reloads the session's AWS status");
  btn(host, "Extend").click();
  panel = host.querySelector(".ac-panel");
  const red = panel.querySelectorAll(".ac-danger");
  assert.strictEqual(red.length, 1, "the Extend panel shows the red line");
  assert.strictEqual(red[0].textContent, DANGER_LINE);
});

test("the steer rail grant panel shows no line for an unverified guardrail, and Grant stays live (#392)", () => {
  const p = page();
  const build = p.lex("buildElevPanel");
  const gp = (over) => Object.assign({ role: "agent-ops-write", windows: [30, 60], needLabel: false, label: "", hostSessions: [], blocked: "", blockedText: "", guardrailMissing: false }, over);
  const s = { id: "s1" };
  for (const reason of ["timeout", "missing_permissions", "", "not_checked"]) {
    const box = build(s, gp({ guardrailUnverified: true, guardrailReason: reason }), false);
    assert.strictEqual(box.querySelectorAll(".warnbox").length, 0, "no warnbox for " + reason);
    assert.strictEqual(box.querySelector("code"), null);
    assert.strictEqual(buttons(box).find((b) => b.textContent === "Grant write").disabled, false);
  }
  // "missing" wins over "unverified": the one line is the apply step.
  const both = build(s, gp({ guardrailMissing: true, guardrailUnverified: true }), false);
  assert.strictEqual(both.querySelectorAll(".warnbox").length, 1);
  assert.strictEqual(both.querySelector(".warnbox").textContent, GUARDRAIL_LINE + " Copy");
});

// #331: after a restart the broker holds no check result. The wire says unverified / not_checked (never an absent key),
// and no panel shows a pre-click guardrail line for it; Grant runs the check live (#392).
test("a role never checked since CuliBox started shows no pre-click line in the Access panel and the steer rail (#392)", async () => {
  const m = await mount(claudeBox(), status({ elevate: { host_sessions: [], guardrail: { "culipulse-prod": "unverified" }, guardrail_reason: { "culipulse-prod": "not_checked" } } }));
  btn(m.host, "Elevate…").click();
  const panel = m.host.querySelector(".ac-panel");
  assert.strictEqual(panel.querySelectorAll(".ac-warn").filter((w) => /guardrail|checked/.test(w.textContent)).length, 0);
  assert.ok(!/could not check|has not checked/.test(panel.textContent));
  assert.strictEqual(panel.querySelector("code"), null);
  const grant = buttons(panel).find((b) => /^Grant write/.test(b.textContent));
  assert.ok(grant && grant.disabled !== true, "Grant is not disabled");
  // The steer rail reads the same fields (the legacy key "" is covered in elevation.test.js).
  const p = page();
  const build = p.lex("buildElevPanel");
  const gp = { role: "agent-ops-write", windows: [30, 60], needLabel: false, label: "", hostSessions: [], blocked: "", blockedText: "", guardrailMissing: false, guardrailUnverified: true, guardrailReason: "not_checked" };
  const box = build({ id: "s1" }, gp, false);
  assert.strictEqual(box.querySelectorAll(".warnbox").length, 0);
});

// #331 (spec 8): the allow_iam line also names the boundary, only when the guardrail is attached.
test("the allow_iam line names the permissions boundary only when the guardrail is attached (#331)", async () => {
  const BOUNDARY = " Roles and users it creates must carry the permissions boundary agentbox-workload-boundary; existing ones are not bound by it.";
  const BASE = "With IAM changes allowed, the agent can create and use its own roles and change existing ones, so this window's blocks are advisory.";
  const line = async (allowIAM, g) => {
    const el = { role_arn: WRITE, max_minutes: 60, allow_iam: allowIAM };
    const m = await mount(claudeBox({ aws_connections: [conn({ elevate: el })] }), status({ elevate: { host_sessions: [], guardrail: g } }));
    btn(m.host, "Elevate…").click();
    return m.host.querySelectorAll(".ac-panel .ac-warn").map((w) => w.textContent).filter((x) => x.startsWith("With IAM changes allowed"));
  };
  assert.deepStrictEqual(await line(true, { "culipulse-prod": "attached" }), [BASE + BOUNDARY]);
  for (const g of [{ "culipulse-prod": "missing" }, { "culipulse-prod": "unverified" }, { other: "attached" }, {}, undefined]) {
    assert.deepStrictEqual(await line(true, g), [BASE], "no boundary sentence for " + JSON.stringify(g));
  }
  assert.deepStrictEqual(await line(false, { "culipulse-prod": "attached" }), [], "allow_iam off: no line at all");
});

test("the allow_iam boundary sentence also shows on an opted-out account (#392)", async () => {
  const BOUNDARY = " Roles and users it creates must carry the permissions boundary agentbox-workload-boundary; existing ones are not bound by it.";
  const BASE = "With IAM changes allowed, the agent can create and use its own roles and change existing ones, so this window's blocks are advisory.";
  for (const prod of [false, true]) {
    const el = { role_arn: WRITE, max_minutes: 60, allow_iam: true };
    const m = await mount(claudeBox({ aws_connections: [conn({ elevate: el, prod })] }), status({ elevate: { host_sessions: [], guardrail: { "culipulse-prod": "deletes_allowed" } } }));
    btn(m.host, "Elevate…").click();
    const lines = m.host.querySelectorAll(".ac-panel .ac-warn").map((w) => w.textContent).filter((x) => x.startsWith("With IAM changes allowed"));
    assert.deepStrictEqual(lines, [BASE + BOUNDARY], "prod " + prod);
  }
});

test("the steer rail grant panel has no allow_iam line, attached or not (#331)", () => {
  const p = page();
  const build = p.lex("buildElevPanel");
  const gp = { role: "agent-ops-write", windows: [30, 60], needLabel: false, label: "", hostSessions: [], blocked: "", blockedText: "", guardrailMissing: false, guardrailAttached: true, allowIAM: true };
  assert.ok(!/permissions boundary/.test(build({ id: "s1" }, gp, false).textContent));
});

test("the Access grant panel warns for the picked connection only (#331)", async () => {
  const two = claudeBox({ aws_connections: [conn({ name: "a" }), conn({ name: "b", prod: false })] });
  const st = status({
    connections: [{ name: "a", stats: { mints: 0 } }, { name: "b", stats: { mints: 0 } }],
    elevate: { host_sessions: [], guardrail: { a: "attached", b: "missing" } },
  });
  const m = await mount(two, st);
  const els = buttons(m.host).filter((b) => b.textContent === "Elevate…");
  els[0].click();
  assert.ok(!m.host.querySelector(".ac-panel").textContent.includes("Write windows need"), "a is attached");
  btn(m.host.querySelector(".ac-panel"), "Cancel").click();
  buttons(m.host).filter((b) => b.textContent === "Elevate…")[1].click();
  assert.ok(m.host.querySelector(".ac-panel").textContent.includes(GUARDRAIL_LINE), "b is missing");
});

test("the steer rail grant panel renders the same apply step in a warnbox, and Grant stays live (#392)", () => {
  const p = page();
  const { doc, lex } = p;
  const build = lex("buildElevPanel");
  const gp = (over) => Object.assign({ role: "agent-ops-write", windows: [30, 60], needLabel: false, label: "", hostSessions: [], blocked: "", blockedText: "", guardrailMissing: false }, over);
  const s = { id: "s1" };
  const lines = (box) => box.querySelectorAll(".warnbox").filter((w) => w.textContent.includes("Write windows need"));
  assert.strictEqual(lines(build(s, gp(), false)).length, 0, "no warning unless missing");
  assert.strictEqual(lines(build(s, gp({ guardrailOutdated: true }), false)).length, 1, "outdated shows the same step");
  const box = build(s, gp({ guardrailMissing: true }), false);
  const [w] = lines(box);
  assert.strictEqual(lines(box).length, 1);
  assert.strictEqual(w.children.length, 1);
  const line = w.children[0];
  assert.strictEqual(line.tag, "p");
  assert.strictEqual(line.textContent, GUARDRAIL_LINE + " Copy");
  assert.strictEqual(line.querySelector("code").textContent, "terraform apply");
  const copy = btn(line, "Copy");
  const copied = [];
  p.box.copyText = (t, done) => { copied.push(t); done(true); };
  copy.onclick();
  assert.deepStrictEqual(copied, ["terraform apply"]);
  assert.deepStrictEqual(p.box.toasts.slice(-1), [["Command copied", false]]);
  const grant = buttons(box).find((b) => b.textContent === "Grant write");
  assert.strictEqual(grant.disabled, false, "the warning does not disable Grant");
  // A blocker still closes Grant, as before; the warning adds nothing to that.
  const blocked = build(s, gp({ guardrailMissing: true, blocked: "another box uses /w" }), false);
  assert.strictEqual(buttons(blocked).find((b) => b.textContent === "Grant write").disabled, true);
  void doc;
});

test("the steer rail grant panel shows the red line or the production refusal in a warnbox, and no cannot line (#392)", () => {
  const p = page();
  const build = p.lex("buildElevPanel");
  const gp = (over) => Object.assign({ role: "agent-ops-write", windows: [30, 60], needLabel: false, label: "", hostSessions: [], blocked: "", blockedText: "", guardrailMissing: false }, over);
  const s = { id: "s1" };
  const red = build(s, gp({ guardrailDeletesAllowed: true }), false);
  const boxes = red.querySelectorAll(".warnbox");
  assert.strictEqual(boxes.length, 1);
  assert.ok(has(boxes[0], "warnbox", "danger"));
  assert.strictEqual(boxes[0].textContent, DANGER_LINE);
  assert.strictEqual(buttons(red).find((b) => b.textContent === "Grant write").disabled, false);
  const prod = build(s, gp({ guardrailDeletesAllowed: true, needLabel: true, label: "x" }), false);
  const pb = prod.querySelectorAll(".warnbox");
  assert.strictEqual(pb.length, 1);
  assert.ok(!has(pb[0], "danger"));
  assert.strictEqual(pb[0].textContent, PROD_LINE);
  assert.strictEqual(pb[0].querySelector("code"), null);
  const att = build(s, gp({ guardrailAttached: true }), false);
  assert.strictEqual(att.querySelectorAll(".warnbox").length, 0, "attached: the rail shows no reach lines");
  assert.ok(!att.textContent.includes("Cannot delete"));
});

test("a grant in flight greys Grant and Cancel without disabling them, and the keyboard stays on the field it was in", async () => {
  const { doc, host, box, handle, lex } = await mount(claudeBox(), status());
  btn(host, "Elevate…").click();
  const reason = host.querySelector('[data-ac="reason"]');
  const typed = host.querySelector('[data-ac="typed"]');
  reason.value = "rotate KMS key"; reason.oninput();
  typed.value = "culipulse-prod"; typed.oninput();
  let release;
  box.elevGrant = (sid, o) => { box.grants.push({ sid, ...o }); return new Promise((r) => { release = r; }); };
  typed.focus();
  typed.onkeydown({ key: "Enter", preventDefault() {} });
  assert.strictEqual(box.grants.length, 1);
  assert.ok(lex("accBusy").has("s1"));
  settle(doc);
  const now = host.querySelector('[data-ac="typed"]');
  assert.ok(doc.activeElement === now, "the repaint kept the field the keyboard was in");
  const panel = host.querySelector(".ac-panel");
  const cancel = btn(panel, "Cancel");
  const grant = buttons(panel).find((b) => /^Grant write/.test(b.textContent));
  for (const b of [cancel, grant]) {
    assert.strictEqual(b.getAttribute("aria-disabled"), "true");
    assert.strictEqual(b.disabled, false);
  }
  cancel.click();
  assert.ok(host.querySelector(".ac-panel"), "Cancel does nothing while the request is out");
  grant.click();
  assert.strictEqual(box.grants.length, 1, "and a second press sends no second request");
  assert.match(panel.textContent, /Sending…/);
  release(null);
  await tick();
  assert.ok(!lex("accBusy").has("s1"));
  assert.strictEqual(host.querySelector(".ac-panel"), null, "a granted panel closes");
  void handle;
});

test("a refused grant keeps the panel, its draft and its error", async () => {
  const { host, box } = await mount(claudeBox(), status());
  btn(host, "Elevate…").click();
  const reason = host.querySelector('[data-ac="reason"]');
  reason.value = "rotate KMS key"; reason.oninput();
  const typed = host.querySelector('[data-ac="typed"]');
  typed.value = "culipulse-prod"; typed.oninput();
  box.elevGrant = async () => { throw new Error("A window is already open on another connection."); };
  typed.onkeydown({ key: "Enter", preventDefault() {} });
  await tick();
  const err = host.querySelector(".ac-err");
  assert.strictEqual(err.textContent, "A window is already open on another connection.");
  assert.strictEqual(err.getAttribute("role"), "alert");
  assert.strictEqual(err.hidden, false);
  assert.strictEqual(host.querySelector('[data-ac="reason"]').value, "rotate KMS key", "the draft survives the repaint");
});

test("Extend opens the same panel, worded for an extension", async () => {
  const { host } = await mount(open(12), status({ approvals: [granted()] }));
  btn(host, "Extend").click();
  const panel = host.querySelector(".ac-panel");
  assert.match(panel.getAttribute("aria-label"), /^Extend write access/);
  assert.match(panel.children[0].textContent, /^Extend write on culipulse-prod/);
  assert.ok(buttons(panel).some((b) => /^Extend · \d+ min$/.test(b.textContent)));
});

// ---- source and styles ---------------------------------------------------------------------------------

test("the source: no [disabled] on a view button, no row Drop, no markup parsing, and the banner's globals kept as they were", () => {
  const src = read("accesstab.js").replace(/\/\/.*$/gm, "");
  assert.doesNotMatch(src, /\.disabled\s*=/, "a button the keyboard may hold is aria-disabled");
  assert.doesNotMatch(src, /["']Drop["']|["']dgr["']|includes\("drop"\)/, "the row's Drop is gone: the banner owns the only one");
  assert.doesNotMatch(src, /innerHTML|outerHTML|insertAdjacentHTML|document\.write/);
  assert.match(src, /aria-disabled/);
  for (const keep of ["const accData", "const accBusy", "const accViews", "function accLoad\\(sid, force\\)", "async function accDrop\\(sid, repaint\\)"]) {
    assert.match(src, new RegExp(keep), keep + " (elevbanner.js reads it)");
  }
  assert.match(src, /ACCESS_REFRESH_MS = 15000/, "the 15 s status refresh");
  assert.match(src, /openAudit\(\{ session: sid \}\)/);
  assert.match(read("accesstab.js"), /return ok;/, "accDrop still answers true / false");
  for (const old of ["ac-card", "ac-head", "ac-title", "ac-meta", "ac-lab", "ac-val", "ac-rowblk", "ac-evrow", "ac-evhead", "ac-link", "ac-ok", "ac-bad", "ac-write", "ac-need"]) {
    assert.ok(!new RegExp("[\"' ]" + old + "[\"' ]").test(src), old + " is gone");
  }
});

test("Full history in Audit is a bare kit .link: no UA button chrome, the 2px ring kept, and the head leaves room for the ring", async () => {
  const strip = (c) => c.replace(/\/\*[\s\S]*?\*\//g, "");
  const { host } = await mount(open(12), eventsStatus());
  const full = btn(host, "Full history in Audit");
  assert.ok(has(full, "link", "t-sm") && full.tag === "button" && full.type === "button");
  // The kit's .link resets the button's own chrome, and nothing the view adds puts any of it back.
  const kit = /\.link \{([^}]*)\}/.exec(strip(read("kit.css")));
  assert.ok(kit, "the kit .link rule");
  for (const d of [/background:\s*none/, /border:\s*0/, /padding:\s*0/, /color:\s*var\(--accent\)/]) assert.match(kit[1], d);
  assert.match(strip(read("kit.css")), /:where\(\.btn, \.seg-item, \.nav-item, \.menu-item, \.link, \.input\) \{ font: inherit; \}/, "and the font is the line's, not the button default");
  assert.doesNotMatch(accessCss(), /\.link/, "no Access rule restyles it");
  // The ring: primitives.css gives every :focus-visible 2px at offset 2 (desktop.css sets the width and offset), and no
  // rule anywhere takes it off a .link.
  assert.match(strip(read("primitives.css")), /:focus-visible \{ outline: var\(--focus\); outline-offset: var\(--focus-off\); \}/);
  assert.match(strip(read("kit.css")), /--focus-w: 2px; --focus-off: 2px;/);
  for (const f of ["primitives.css", "app.css", "kit.css", "desktop.css"]) {
    for (const m of strip(read(f)).matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
      if (/\.link(?![\w-])/.test(m[1])) assert.doesNotMatch(m[2], /outline|box-shadow:\s*none/, f + ": " + m[1].trim() + " leaves the ring alone");
    }
  }
  // The ring sits 2px out at offset 2 (4px beyond the button); the card head's 12px / 16px padding keeps it inside the card.
  assert.match(strip(read("kit.css")), /\.card-head \{[^}]*padding:\s*var\(--sp-3\) var\(--sp-4\)/);
});

// Every class the view puts on screen is defined by a stylesheet (classnames.test.js cannot see a class that goes
// through accEl()), so a typo or a rename never renders unstyled.
test("every class on the drawn view is defined in a stylesheet", async () => {
  const strip = (c) => c.replace(/\/\*[\s\S]*?\*\//g, "");
  const defined = new Set();
  for (const f of ["tokens.css", "primitives.css", "app.css", "kit.css", "desktop.css"]) {
    for (const m of strip(read(f)).matchAll(/\.(-?[_a-zA-Z][\w-]*)/g)) defined.add(m[1]);
  }
  const used = new Set();
  const walk = (n) => { for (const c of n.children) { if (c instanceof Node) { classes(c).forEach((k) => used.add(k)); walk(c); } } };
  const views = [];
  // Elevated, with the grant panel open on an Extend, a broker error and every event shape.
  const a = await mount(open(12), Object.assign(eventsStatus(), {
    connections: [{ name: "culipulse-prod", stats: { mints: 2, last_mint: ago(30), last_error: "sts: access denied" } }],
  }));
  btn(a.host, "Extend").click();
  views.push(a);
  // Closed, with the lapse and leftover lines, the SSO card and the grant panel with a host warning.
  const b = await mount(claudeBox({ need: "sso", aws_connections: [conn({ sso_expired: true })] }), status({
    approvals: [{ ts: Date.now() - 3 * MIN, action: "expired", name: "culipulse-prod", reason: "" }],
    elevation: { active: false, name: "culipulse-prod", last_valid: iso(10) },
    sso: { sources: [{ expired: true, names: ["culipulse-prod"] }] },
    elevate: { host_sessions: [{ name: "audit-shell" }], blocked: "Another session holds the write window." },
  }));
  btn(b.host, "Elevate…").click();
  views.push(b);
  // A host session, an unloaded one and one that left the list.
  views.push(await mount({ id: "s1", agent: "bash", runtime: "host", cwd: "/home/u/w", clone_of: "/home/u/src" }, null));
  const gone = await mount(claudeBox(), status());
  gone.box.lastSessions = [];
  gone.handle.update();
  views.push(gone);
  // #388: the refused hosts, a shared file host's confirm open, and the line for a profile that cannot take a domain.
  const c = await mount(claudeBox(), status({ egress: { mode: "allowlist", allowed: 1, denied: 2, denied_hosts: [{ host: "storage.googleapis.com", count: 2, allowable: true }] } }),
    { profiles: [{ name: "claude", runtime: "box", editable: true, tokens: ["t"] }], pfvAllowHost: async () => "added" });
  btn(c.host, "Allow…").click();
  views.push(c);
  views.push(await mount(claudeBox(), status({ egress: { mode: "allowlist", allowed: 1, denied: 2, denied_hosts: [{ host: "a.example.org", count: 1, allowable: true }] } }), { profiles: [] }));
  for (const v of views) walk(v.host);
  // Hooks: found again by the tests and the gates, never styled (their look is the kit's .card). classnames.test.js's HOOKS
  // lists them too.
  const HOOKS = new Set(["ac-cont", "ac-creds"]);
  const missing = [...used].filter((k) => !defined.has(k) && !HOOKS.has(k));
  assert.deepStrictEqual(missing, [], "classes with no CSS rule");
  for (const k of ["ac-wrap", "ac-cont", "ac-creds", "ac-events", "ac-conn", "ac-note", "ac-tbl", "ac-panel", "ac-sso"]) assert.ok(used.has(k), "the walk reached " + k);
});

const desktopCss = () => read("desktop.css").replace(/\/\*[\s\S]*?\*\//g, "");
const accessCss = () => {
  const css = desktopCss();
  const a = css.indexOf('.pane-view[data-view="access"]');
  const b = css.indexOf('.pane-view[data-view="activity"]', a);
  assert.ok(a > 0 && b > a, "the Access block is findable, ahead of the Activity block");
  return css.slice(a, b);
};

test("the Access rules replace the legacy ones: nothing of the old card, grid-row or event-grid layout is left", () => {
  const css = desktopCss();
  for (const old of [".ac-card", ".ac-head", ".ac-title", ".ac-meta", ".ac-lab", ".ac-val", ".ac-sub", ".ac-cols", ".ac-tier", ".ac-kv", ".ac-kvv", ".ac-cloneline", ".ac-ok", ".ac-bad", ".ac-write", ".ac-need", ".ac-rowblk", ".ac-row", ".ac-id", ".ac-nameline", ".ac-prod", ".ac-plead", ".ac-prole", ".ac-ev", ".ac-evrow", ".ac-evhead", ".ac-evt", ".ac-evs", ".ac-link"]) {
    assert.ok(!new RegExp("\\" + old.replace(/ /g, "\\s+\\") + "(?![\\w-])").test(css), old + " is gone");
  }
  assert.doesNotMatch(css, /\.ac-pcol \.fld|\.ac-pcol\.grow/, "the panel's fields are the kit's .input");
});

test("the view's CSS uses kit values only: no hex, no color-mix, no heavy weight, no --faint text, no legacy --danger", () => {
  const block = accessCss();
  assert.doesNotMatch(block, /#[0-9a-fA-F]{3,8}\b/);
  assert.doesNotMatch(block, /color-mix|@layer|\(\?<[=!]/);
  assert.doesNotMatch(block, /font-weight:\s*(bold|[789]00)/);
  assert.doesNotMatch(block, /(^|[^-])color:\s*var\(--faint\)/);
  assert.doesNotMatch(block, /var\(--danger\)/);
});

test("the port traps are handled: the view root sets the 20px line, h2 and p lose their margin, empty slots own no box", () => {
  const block = accessCss();
  assert.match(block, /\.ac-wrap\s*\{[^}]*line-height:\s*var\(--lh-md\)/);
  assert.match(block, /\.ac-wrap :where\(h2, p\)\s*\{\s*margin:\s*0/);
  assert.match(block, /\.ac-wrap > div\s*\{\s*display:\s*contents/);
  // §D1: the view is a column of cards 16px apart inside 20px 24px of padding.
  assert.match(block, /\.ac-wrap\s*\{[^}]*display:\s*flex[^}]*flex-direction:\s*column[^}]*gap:\s*var\(--sp-4\)[^}]*padding:\s*var\(--sp-5\) var\(--sp-6\)/);
  assert.match(block, /\.pane-view\[data-view="access"\]\s*\{\s*container-type:\s*inline-size/);
});

test("containment is the frame's: four equal cells with a hairline between, a 140px label column under them", () => {
  const block = accessCss();
  assert.match(block, /\.ac-cells\s*\{[^}]*display:\s*grid[^}]*grid-template-columns:\s*repeat\(4, minmax\(0, 1fr\)\)/);
  assert.match(block, /\.ac-cell\s*\{[^}]*display:\s*flex[^}]*flex-direction:\s*column[^}]*gap:\s*2px[^}]*padding:\s*var\(--sp-3\) var\(--sp-4\)[^}]*min-width:\s*0/);
  assert.match(block, /\.ac-cell \+ \.ac-cell\s*\{[^}]*border-left:\s*1px solid var\(--line\)/);
  assert.match(block, /\.ac-kvs\s*\{[^}]*display:\s*grid[^}]*grid-template-columns:\s*140px minmax\(0, 1fr\)[^}]*row-gap:\s*var\(--sp-1\)[^}]*padding:\s*var\(--sp-3\) var\(--sp-4\)[^}]*border-top:\s*1px solid var\(--line\)/);
});

test("the connection row is the frame's grid: 2fr, three 1fr and a 160px action cell, cells without padding, a rule between blocks, the note pulled up 8px", () => {
  const block = accessCss();
  assert.match(block, /\.ac-conn\s*\{[^}]*display:\s*grid[^}]*grid-template-columns:\s*minmax\(0, 2fr\) repeat\(3, minmax\(0, 1fr\)\) 160px[^}]*align-items:\s*center[^}]*column-gap:\s*var\(--sp-4\)[^}]*padding:\s*var\(--sp-3\) var\(--sp-4\)/);
  assert.match(block, /\.ac-conn > \.ac-cell\s*\{[^}]*padding:\s*0/);
  assert.match(block, /\.ac-blk \+ \.ac-blk\s*\{[^}]*border-top:\s*1px solid var\(--line\)/);
  assert.match(block, /\.ac-name\s*\{[^}]*display:\s*flex[^}]*align-items:\s*center[^}]*gap:\s*var\(--sp-2\)[^}]*min-width:\s*0/);
  assert.match(block, /\.ac-acts\s*\{[^}]*display:\s*flex[^}]*justify-content:\s*flex-end[^}]*gap:\s*var\(--sp-2\)/);
  assert.match(block, /\.ac-connnote\s*\{[^}]*padding:\s*0 var\(--sp-4\) var\(--sp-3\)[^}]*margin-top:\s*calc\(-1 \* var\(--sp-2\)\)/);
  assert.match(block, /\.ac-note\s*\{[^}]*white-space:\s*normal/, "the window lines wrap, they never ellipsize");
});

test("the events table is the frame's: fixed layout, 120 / 112 / 160 / 96 columns, a wrapping 6px-padded subject, the tint kept on hover", () => {
  const block = accessCss();
  assert.match(block, /\.ac-events\s*\{[^}]*overflow:\s*hidden/);
  assert.match(block, /\.ac-tbl\s*\{[^}]*table-layout:\s*fixed/);
  for (const [n, w] of [[1, 120], [2, 112], [4, 160], [5, 96]]) {
    assert.match(block, new RegExp("\\.ac-tbl th:nth-child\\(" + n + "\\)\\s*\\{[^}]*width:\\s*" + w + "px"));
  }
  assert.match(block, /\.ac-tbl td\.ac-subj\s*\{[^}]*white-space:\s*normal[^}]*overflow-wrap:\s*anywhere[^}]*height:\s*auto[^}]*padding-top:\s*6px[^}]*padding-bottom:\s*6px[^}]*line-height:\s*var\(--lh-md\)/);
  // The kit's `.tbl tbody tr:hover` (0,2,2) out-weighs `.tbl tr.is-elevated` (0,2,1): a tinted row keeps its tint on hover.
  assert.match(block, /\.ac-tbl tbody tr\.is-elevated:hover\s*\{[^}]*background:\s*var\(--red-tint\)/);
  // The Outcome head is left-aligned here (Activity's is .num), so nothing here right-aligns a cell.
  assert.doesNotMatch(block, /\.ac-tbl[^{]*\{[^}]*text-align:\s*right/);
});

test("a narrow pane (under 800px) stacks the connection row, halves the containment grid and lets the table scroll in its card", () => {
  const block = accessCss();
  const m = /@container \(max-width: 799px\)\s*\{([\s\S]*?\n  \})/.exec(block);
  assert.ok(m, "a narrow-pane container query");
  assert.ok(block.indexOf("@container (max-width: 799px)") > block.indexOf(".ac-tbl td.ac-subj"), "after the base rules it overrides");
  assert.match(m[1], /\.ac-cells\s*\{[^}]*repeat\(2, minmax\(0, 1fr\)\)/);
  assert.match(m[1], /\.ac-conn\s*\{[^}]*grid-template-columns:\s*repeat\(3, minmax\(0, 1fr\)\) auto/);
  assert.match(m[1], /\.ac-conn > \.ac-cell:first-child\s*\{[^}]*grid-column:\s*1 \/ -1/);
  assert.match(m[1], /\.ac-events\s*\{[^}]*overflow-x:\s*auto/);
  assert.match(m[1], /\.ac-tbl\s*\{[^}]*table-layout:\s*auto/);
});

test("the panel is built on kit parts: a divided inset box, kit buttons, the kit .seg and .input, red errors from --red", () => {
  const block = accessCss();
  assert.match(block, /\.ac-panel\s*\{[^}]*display:\s*flex[^}]*flex-direction:\s*column[^}]*border:\s*1px solid var\(--line\)[^}]*border-radius:\s*var\(--r-ctl\)/);
  assert.match(block, /\.ac-err\s*\{[^}]*color:\s*var\(--red\)/);
  assert.match(block, /\.ac-pbtns\s*\{[^}]*justify-content:\s*flex-end/);
  assert.doesNotMatch(block, /\.ac-[\w-]+ \.btn[^{]*\{[^}]*padding/, "no page rule resizes a kit button");
});

test("full access (#374): the connection row says \"full access\" in red and a verdict-carrying mint row is tagged with the verdict in its title", async () => {
  const v = "not read-only: s3:Put*: not a read verb";
  const fa = claudeBox({ aws_connections: [conn({ mode: "sso_direct", full_access: true, base_access: "writes", role_arn: "", hours: 4 })] });
  const { host } = await mount(fa, status({ recent: [{ time: ago(2), provider: "aws", entry: "culipulse-prod", outcome: "minted", full_access: v }, { time: ago(3), provider: "aws", entry: "culipulse-prod", outcome: "minted" }] }));
  const scope = host.querySelector(".ac-conn").children[1];
  assert.strictEqual(scope.children[1].textContent, "full access");
  assert.ok(has(scope.children[1].children[0], "c-red", "w-500"));
  const rows = evRows(host);
  const tag = rows[0].querySelectorAll("span").find((n) => n.textContent === " \u00b7 full access");
  assert.ok(tag, "the tagged row carries a full access tag");
  assert.strictEqual(evCells(rows[0])[2].title, v, "the subject cell title holds the verdict");
  assert.ok(!rows[1].querySelectorAll("span").some((n) => n.textContent === " \u00b7 full access"), "an untagged mint has none");
});

test("a host session on this machine's login shows 'Uses this machine's login' after 'Dropped on Host', in the same grid (#375)", async () => {
  const { host } = await mount(claudeBox({ runtime: "host", host_dropped: ["AWS binding"], host_own_login: ["github"] }), status());
  const kvs = host.querySelector(".ac-kvs");
  const at = kvs.children.findIndex((c) => c.textContent === "Uses this machine's login");
  assert.ok(at >= 0 && at % 2 === 0, "a label cell");
  assert.strictEqual(kvs.children[at + 1].textContent, "GitHub");
  assert.strictEqual(kvs.children[at - 1].textContent, "AWS binding", "right after the Dropped on Host value");
  const none = await mount(claudeBox({ runtime: "host" }), status());
  assert.ok(!none.host.querySelector(".ac-kvs").children.some((c) => c.textContent === "Uses this machine's login"));
});

// ---- #388: the recently refused hosts under the Network cell ------------------------------------------------------

const DEN = (host, count, allowable) => ({ host, count, last: 1700000000, allowable });
const BOUND_PROFILE = { name: "claude", editable: true, runtime: "box", aws_connections: ["culipulse-prod"] };
const refusedStatus = (hosts) => status({ egress: { mode: "allowlist", allowed: 214, denied: 9, denied_hosts: hosts } });
const askOf = (host) => host.querySelector(".ac-deny-ask");
const allowBtn = (host, h) => buttons(host).find((b) => b.textContent === "Allow…" && b.dataset.acConn === h);
async function mountRefused(hosts, over, s) {
  const calls = [];
  const p = await mount(s || claudeBox(), refusedStatus(hosts), Object.assign({
    profiles: [BOUND_PROFILE], pfvAllowHost: async (profile, h) => { calls.push([profile, h]); return "added"; },
  }, over));
  p.calls = calls;
  return p;
}

test("refused hosts: the Network cell is followed by 'Recently refused:' and at most five hosts as text, newest first", async () => {
  const hosts = [DEN("a.example.org", 3, true), DEN("<b>b.example.org</b>", 1, false), DEN("c.example.org", 1, true), DEN("d.example.org", 1, true),
    DEN("e.example.org", 1, true), DEN("f.example.org", 1, true)];
  const { host } = await mountRefused(hosts);
  const card = host.querySelector("section.ac-cont.card");
  const [, cells, block] = card.children;
  assert.strictEqual(cells.className, "ac-cells");
  assert.strictEqual(cells.children[2].children[1].textContent, "listed only · 214 allowed · 9 denied", "the Websites cell is unchanged");
  assert.strictEqual(block.className, "ac-refused");
  assert.strictEqual(block.children[0].textContent, "Recently refused:");
  const rows = block.querySelectorAll(".ac-ref-row");
  assert.deepStrictEqual(rows.map((r) => r.children[0].textContent), ["a.example.org", "<b>b.example.org</b>", "c.example.org", "d.example.org", "e.example.org"]);
  assert.ok(rows.every((r) => has(r.children[0], "mono", "t-sm") && r.children[0].children.length === 0), "a host is text in a mono span, never markup");
  assert.strictEqual(rows[0].children[1].textContent, "×3", "a repeat count is shown");
  assert.deepStrictEqual(rows.map((r) => r.querySelectorAll("button").map((b) => b.textContent)), [["Allow…"], [], ["Allow…"], ["Allow…"], ["Allow…"]],
    "Allow… only where the proxy says the host can be allowed");
  assert.strictEqual(askOf(host), null, "nothing is asked until Allow… is pressed");
});

test("refused hosts: no list at all when the proxy named none", async () => {
  for (const hosts of [undefined, []]) {
    const { host } = await mountRefused(hosts);
    assert.strictEqual(host.querySelector(".ac-refused"), null);
  }
});

test("refused hosts: Allow… opens an inline confirm with the exact sentence, focus on Cancel; nothing is saved or opened yet", async () => {
  const p = await mountRefused([DEN("api.example.org", 1, true)]);
  allowBtn(p.host, "api.example.org").click();
  const ask = askOf(p.host);
  assert.ok(ask, "the confirm is drawn in the Access tab, under its host, not as a modal");
  assert.strictEqual(ask.getAttribute("role"), "group");
  const q = ask.querySelector("p");
  assert.strictEqual(q.textContent, "Allow api.example.org for every session of claude? From its next connection the agent can send and receive anything there. CuliBox does not see what it sends.");
  assert.deepStrictEqual(ask.querySelectorAll("p").length, 1, "no shared-host line for an ordinary host");
  assert.deepStrictEqual(buttons(ask).map((b) => b.textContent), ["Cancel", "Open claude with api.example.org filled in"]);
  assert.strictEqual(p.doc.activeElement, btn(ask, "Cancel"), "Cancel has the keyboard");
  assert.deepStrictEqual(p.calls, []);
  assert.strictEqual(p.box.toasts.length, 0);
});

test("refused hosts: a shared file host gets the upload line under the sentence", async () => {
  for (const h of ["acct.blob.core.windows.net", "storage.googleapis.com", "b.storage.googleapis.com"]) {
    const p = await mountRefused([DEN(h, 1, true)]);
    allowBtn(p.host, h).click();
    const ps = askOf(p.host).querySelectorAll("p");
    assert.strictEqual(ps.length, 2, h);
    assert.ok(ps[0].textContent.startsWith("Allow " + h + " for every session of claude?"));
    assert.strictEqual(ps[1].textContent, "This host stores files for anyone: allowing it lets the agent upload data there.");
  }
});

test("refused hosts: Cancel and Escape close the confirm and give the keyboard back to that host's Allow…", async () => {
  const p = await mountRefused([DEN("a.example.org", 1, true), DEN("b.example.org", 1, true)]);
  allowBtn(p.host, "b.example.org").click();
  btn(askOf(p.host), "Cancel").click();
  assert.strictEqual(askOf(p.host), null);
  assert.strictEqual(p.doc.activeElement, allowBtn(p.host, "b.example.org"));
  allowBtn(p.host, "a.example.org").click();
  let stopped = false;
  askOf(p.host).onkeydown({ key: "Escape", preventDefault() {}, stopPropagation() { stopped = true; } });
  assert.strictEqual(askOf(p.host), null);
  assert.ok(stopped, "Escape is the confirm's own: it does not close the pane or the dialog behind it");
  assert.strictEqual(p.doc.activeElement, allowBtn(p.host, "a.example.org"));
  assert.deepStrictEqual(p.calls, []);
  askOf(p.host) || allowBtn(p.host, "a.example.org").click();
  askOf(p.host).onkeydown({ key: "Enter", preventDefault() {}, stopPropagation() {} });
  assert.ok(askOf(p.host), "another key leaves it open");
});

test("refused hosts: only one confirm is open; asking about another host moves it", async () => {
  const p = await mountRefused([DEN("a.example.org", 1, true), DEN("b.example.org", 1, true)]);
  allowBtn(p.host, "a.example.org").click();
  allowBtn(p.host, "b.example.org").click();
  assert.strictEqual(p.host.querySelectorAll(".ac-deny-ask").length, 1);
  assert.match(askOf(p.host).querySelector("p").textContent, /^Allow b\.example\.org /);
});

test("refused hosts: 'Open … filled in' hands the profile and the host to the profile page and closes the confirm; the Access tab saves nothing", async () => {
  const puts = [];
  const p = await mountRefused([DEN("api.example.org", 1, true)], { fetch: async (url, o) => { if (o && o.method) puts.push([o.method, url]); return { status: 204 }; } });
  allowBtn(p.host, "api.example.org").click();
  btn(askOf(p.host), "Open claude with api.example.org filled in").click();
  await tick();
  assert.deepStrictEqual(p.calls, [["claude", "api.example.org"]]);
  assert.strictEqual(askOf(p.host), null);
  assert.deepStrictEqual(puts, [], "no write request from the Access tab");
});

test("refused hosts: without a box profile that has a binding the hosts show, with one muted line and no Allow…", async () => {
  for (const profiles of [[], [{ name: "claude", editable: true, runtime: "box" }], [{ name: "claude", runtime: "host", tokens: ["t"] }]]) {
    const { host } = await mountRefused([DEN("a.example.org", 1, true)], { profiles });
    assert.strictEqual(host.querySelectorAll(".ac-ref-row").length, 1);
    assert.strictEqual(allowBtn(host, "a.example.org"), undefined);
    const note = host.querySelector(".ac-refused .ac-ref-note");
    assert.strictEqual(note.textContent, "Allowing a website needs a project with credentials.");
    assert.ok(has(note, "t-sm", "muted"));
  }
  const ok = await mountRefused([DEN("a.example.org", 1, true)]);
  assert.strictEqual(ok.host.querySelector(".ac-ref-note"), null);
});

test("refused hosts: a poll that repaints keeps the confirm open and the keyboard on its button", async () => {
  const p = await mountRefused([DEN("a.example.org", 1, true)]);
  allowBtn(p.host, "a.example.org").click();
  btn(askOf(p.host), "Open claude with a.example.org filled in").focus();
  p.handle.update(); // same model: no repaint
  assert.strictEqual(p.doc.activeElement, btn(askOf(p.host), "Open claude with a.example.org filled in"));
  // A newer reply names one more refusal of the host: the card is rebuilt, the confirm stays, the keyboard is where it was.
  const d = p.lex("accData").get("s1");
  d.aws = refusedStatus([DEN("a.example.org", 2, true)]);
  p.handle.update();
  assert.ok(askOf(p.host), "still asking");
  assert.strictEqual(p.doc.activeElement, btn(askOf(p.host), "Open claude with a.example.org filled in"));
  // The host drops off the list: there is nothing left to ask about.
  d.aws = refusedStatus([DEN("z.example.org", 1, true)]);
  p.handle.update();
  assert.strictEqual(askOf(p.host), null);
});

test("refused hosts: a host the profile already lists reads 'allowed now' (muted) and has no Allow…", async () => {
  const profiles = [Object.assign({}, BOUND_PROFILE, { egress_allow: ["a.example.org"] })];
  const { host } = await mountRefused([DEN("a.example.org", 1, true), DEN("b.example.org", 1, true)], { profiles });
  const rows = host.querySelectorAll(".ac-ref-row");
  assert.strictEqual(allowBtn(host, "a.example.org"), undefined);
  const now = rows[0].children.find((c) => c.textContent === "allowed now");
  assert.ok(now && has(now, "t-sm", "muted"));
  assert.ok(allowBtn(host, "b.example.org"));
});

test("refused hosts: a profile from config.json that qualifies is told where to add the host", async () => {
  const profiles = [{ name: "claude", editable: false, source: "config", runtime: "box", tokens: ["t"] }];
  const { host } = await mountRefused([DEN("a.example.org", 1, true)], { profiles });
  assert.strictEqual(host.querySelector(".ac-ref-note").textContent, "claude is set in config.json: add the host to its egress_allow there.");
  assert.strictEqual(allowBtn(host, "a.example.org"), undefined);
});

test("refused hosts: what the profile page answers shows as one short line, 'added' none", async () => {
  const say = async (answer) => {
    const p = await mountRefused([DEN("api.example.org", 1, true)], { pfvAllowHost: async () => answer });
    allowBtn(p.host, "api.example.org").click();
    btn(askOf(p.host), "Open claude with api.example.org filled in").click();
    await tick();
    return p.box.toasts;
  };
  assert.deepStrictEqual(await say("added"), []);
  assert.deepStrictEqual(await say("present"), [["api.example.org is already in claude's websites. Save it there if it is not saved yet.", false]]);
  assert.deepStrictEqual(await say("refused"), [["Settings holds unsaved changes. Save or discard them, then open it again.", false]]);
  assert.deepStrictEqual(await say("unavailable"), [["Could not open the project claude here.", false]]);
});

test("refused hosts: a long host wraps inside the confirm instead of widening its button past the card (#388)", async () => {
  const long = "a".repeat(60) + "." + "b".repeat(60) + "." + "c".repeat(15) + ".example.org";
  const p = await mountRefused([DEN(long, 1, true)]);
  allowBtn(p.host, long).click();
  const open = btn(askOf(p.host), "Open claude with " + long + " filled in");
  assert.ok(has(open, "btn", "btn-sm", "ac-deny-open"), "the open button carries the class the wrapping rule is on");
  const css = read("desktop.css").replace(/\/\*[\s\S]*?\*\//g, "");
  const rule = [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)].find((m) => /\.ac-deny-open\b/.test(m[1]));
  assert.ok(rule, ".ac-deny-open has a rule");
  assert.match(rule[2], /white-space:\s*normal/);
  assert.match(rule[2], /overflow-wrap:\s*anywhere/);
  assert.match(rule[2], /max-width:\s*100%/);
  assert.match(rule[2], /min-width:\s*0/);
});

test("refused hosts: the confirm panel is drawn on --bg like the grant panel, so its buttons (--raise) show at rest", () => {
  const css = read("desktop.css").replace(/\/\*[\s\S]*?\*\//g, "");
  const rule = [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)].find((m) => m[1].trim() === ".ac-deny-ask");
  assert.ok(rule);
  assert.match(rule[2], /background:\s*var\(--bg\)/);
  assert.doesNotMatch(rule[2], /background:\s*var\(--raise\)/);
});

// ---- #409: the left-out MCP servers as lines under "Left out of the box" ---------------------------------------------

const MCPD = (name, host, code, over) => Object.assign({ kind: "mcp", name, reason: "r", host, port: 443, code: code || "not_allowed", allowable: (code || "not_allowed") === "not_allowed" }, over);
const WORK_PROJECT = { name: "work", editable: true, runtime: "box", aws_connections: ["staging-read"], egress_allow: [] };
const LOCAL_STDIO = { kind: "mcp", name: "local-stdio", reason: "command x does not exist inside the box image" };
const mcpSession = (drops) => claudeBox({ id: "s1", agent: "work", runtime: "box", bundle_drops: drops });
async function mountMCP(drops, over) {
  const calls = [];
  const p = await mount(mcpSession(drops), status(), Object.assign({
    profiles: [WORK_PROJECT], pfvAllowHost: async (project, h) => { calls.push([project, h]); return "added"; },
  }, over));
  p.calls = calls;
  return p;
}
const kvOf = (host, label) => {
  const kvs = host.querySelector(".ac-kvs");
  const at = kvs.children.findIndex((c) => c.textContent === label);
  return at < 0 ? null : kvs.children[at + 1];
};
const mcpAllow = (host, i) => buttons(host).filter((b) => b.textContent === "Allow for this project…")[i || 0];

test("Left out of the box lists coded MCP drops as lines with Allow", async () => {
  const p = await mountMCP([MCPD("kb", "mcp.example-kb.com"), MCPD("tracker", "mcp.tracker.example.net"), MCPD("plain", "mcp.plain.example.org", "http", { port: 80 }), LOCAL_STDIO]);
  const kv = kvOf(p.host, "Left out of the box");
  assert.ok(kv, "the kv is drawn");
  const lines = kv.querySelectorAll(".mcp-line");
  assert.strictEqual(lines.length, 3);
  assert.strictEqual(lines[0].textContent, "kb — mcp.example-kb.com is not allowed" + "Allow for this project…");
  assert.strictEqual(lines[2].textContent, "plain — uses http; a box connects over https only");
  const host0 = lines[0].querySelector(".mcp-host");
  assert.ok(host0 && has(host0, "mono") && host0.textContent === "mcp.example-kb.com", "the host is its own mono span");
  assert.strictEqual(buttons(kv).filter((b) => b.textContent === "Allow for this project…").length, 2);
  assert.ok(has(mcpAllow(p.host, 0), "btn", "btn-sm"));
  assert.strictEqual(kv.textContent.split("local-stdio — command x does not exist inside the box image").length, 2, "the old text once");
  assert.ok(kv.textContent.indexOf("not allowed") < kv.textContent.indexOf("local-stdio"), "lines first, the old text after");
  assert.strictEqual(askOf(p.host), null);
});

test("Left out of the box: only coded drops: lines alone; only the old kind: today's text, no lines", async () => {
  const only = await mountMCP([MCPD("kb", "mcp.example-kb.com")]);
  assert.ok(!kvOf(only.host, "Left out of the box").textContent.includes("local-stdio"));
  const old = await mountMCP([LOCAL_STDIO]);
  const kv = kvOf(old.host, "Left out of the box");
  assert.strictEqual(kv.textContent, "local-stdio — command x does not exist inside the box image");
  assert.strictEqual(kv.querySelectorAll(".mcp-line").length, 0);
});

test("MCP Allow: an inline confirm under the line with the server's own sentence, focus on Cancel, Esc closes, Open hands the project and host over", async () => {
  const p = await mountMCP([MCPD("kb", "mcp.example-kb.com"), MCPD("tracker", "mcp.tracker.example.net"), LOCAL_STDIO]);
  mcpAllow(p.host, 0).click();
  const asks = p.host.querySelectorAll(".ac-deny-ask");
  assert.strictEqual(asks.length, 1);
  const q = asks[0].querySelector("p");
  assert.strictEqual(q.textContent, "Allow mcp.example-kb.com for every session of work? From its next connection the agent can send and receive anything there. CuliBox does not see what it sends. kb comes back in the next session.");
  assert.ok(q.textContent.endsWith("kb comes back in the next session."));
  assert.ok(asks[0].parent.className.split(/\s+/).includes("mcp-line"), "the confirm hangs under its own line");
  assert.deepStrictEqual(buttons(asks[0]).map((b) => b.textContent), ["Cancel", "Open work with mcp.example-kb.com filled in"]);
  assert.strictEqual(p.doc.activeElement, btn(asks[0], "Cancel"));
  let stopped = false;
  askOf(p.host).onkeydown({ key: "Escape", preventDefault() {}, stopPropagation() { stopped = true; } });
  assert.strictEqual(askOf(p.host), null);
  assert.ok(stopped);
  assert.strictEqual(p.doc.activeElement, mcpAllow(p.host, 0), "the keyboard goes back to that line's Allow");
  mcpAllow(p.host, 1).click();
  assert.match(askOf(p.host).querySelector("p").textContent, /^Allow mcp\.tracker\.example\.net /);
  assert.strictEqual(p.host.querySelectorAll(".ac-deny-ask").length, 1);
  btn(askOf(p.host), "Open work with mcp.tracker.example.net filled in").click();
  await tick();
  assert.deepStrictEqual(p.calls, [["work", "mcp.tracker.example.net"]]);
  assert.strictEqual(askOf(p.host), null);
});

test("accMCPLines: two servers on one host open one confirm, under the one asked", async () => {
  const p = await mountMCP([MCPD("kb", "mcp.example-kb.com"), MCPD("kb2", "mcp.example-kb.com")]);
  mcpAllow(p.host, 1).click();
  const ask = askOf(p.host);
  assert.strictEqual(p.host.querySelectorAll(".ac-deny-ask").length, 1);
  assert.ok(ask.querySelector("p").textContent.endsWith("kb2 comes back in the next session."));
  const lines = p.host.querySelectorAll(".mcp-line");
  assert.ok(!lines[0].contains(ask) && lines[1].contains(ask));
});

test("MCP lines: the notes, a listed host and a shared host", async () => {
  const kb = [MCPD("kb", "mcp.example-kb.com")];
  const cfg = await mountMCP(kb, { profiles: [{ ...WORK_PROJECT, editable: false }] });
  assert.ok(!mcpAllow(cfg.host, 0));
  assert.strictEqual(cfg.host.querySelector(".ac-ref-note").textContent, "work is set in config.json: add the host to its egress_allow there.");
  const none = await mountMCP(kb, { profiles: [{ name: "work", editable: true }] });
  assert.strictEqual(none.host.querySelector(".ac-ref-note").textContent, "Allowing a website needs a project with credentials.");
  const listed = await mountMCP(kb, { profiles: [{ ...WORK_PROJECT, egress_allow: ["mcp.example-kb.com"] }] });
  assert.ok(!mcpAllow(listed.host, 0));
  assert.strictEqual(listed.host.querySelector(".mcp-line").textContent, "kb — mcp.example-kb.com is allowed now; back in the next session");
  const sh = await mountMCP([MCPD("s", "acct.blob.core.windows.net")]);
  mcpAllow(sh.host, 0).click();
  assert.strictEqual(askOf(sh.host).querySelectorAll("p").length, 2, "the shared-file-host line follows");
});

test("MCP lines: hostile server names and hosts are text, never markup", async () => {
  const p = await mountMCP([MCPD("<img src=x onerror=alert(1)>", "<b>h.example.com</b>")]);
  const line = p.host.querySelector(".mcp-line");
  assert.ok(line.textContent.includes("<img src=x onerror=alert(1)>"));
  assert.ok(line.textContent.includes("<b>h.example.com</b>"));
  assert.ok(!line.querySelectorAll("img").length && !line.querySelectorAll("b").length);
});

test("MCP lines: the host is its own span for not_allowed, port and local, and none for http, bad_url or an unknown code (#409)", async () => {
  const p = await mountMCP([MCPD("kb", "mcp.example-kb.com"), MCPD("pt", "h.example.com", "port", { port: 8443 }), MCPD("ip", "10.0.0.5", "local"),
    MCPD("pl", "mcp.plain.example.org", "http", { port: 80 }), MCPD("bu", "", "bad_url"), MCPD("x", "h.example.org", "newer_code")]);
  const hosts = p.host.querySelectorAll(".mcp-line").map((l) => l.querySelectorAll(".mcp-host").map((h) => h.textContent));
  assert.deepStrictEqual(hosts, [["mcp.example-kb.com"], ["h.example.com"], ["10.0.0.5"], [], [], []]);
  assert.strictEqual(p.host.querySelectorAll(".mcp-line")[0].textContent.startsWith("kb \u2014 mcp.example-kb.com is not allowed"), true);
  assert.strictEqual(p.host.querySelectorAll(".mcp-line")[5].textContent, "x \u2014 r", "a code this page does not know says the server's words");
});

test("MCP lines: a project saved as Host that holds a credential still gets Allow in the Access tab (#409)", async () => {
  const p = await mountMCP([MCPD("kb", "mcp.example-kb.com")], { profiles: [{ ...WORK_PROJECT, runtime: "host" }] });
  assert.ok(mcpAllow(p.host, 0));
});

// ---- The Library's drops under "Left out of the box" ------------------------------------------------------

test("Left out of the box: a credential drop shows its provider label, a not_allowed drop keeps Allow; a coded skill drop is text, not a line", async () => {
  const p = await mountMCP([
    { kind: "mcp", name: "sentry", code: "credential", provider: "Sentry" },
    MCPD("docs-kb", "mcp.example-kb.com"),
    { kind: "skill", name: "x", code: "host_skill" },
  ]);
  const kv = kvOf(p.host, "Left out of the box");
  const lines = kv.querySelectorAll(".mcp-line");
  assert.strictEqual(lines.length, 2, "the skill is not an MCP line");
  assert.strictEqual(lines[0].textContent, "sentry — needs a Sentry token");
  assert.strictEqual(lines[1].textContent, "docs-kb — mcp.example-kb.com is not allowed" + "Allow for this project…");
  assert.ok(kv.textContent.endsWith("x — your own Claude setup has a skill with this name"), "the skill's line follows the MCP lines");
  assert.ok(!kv.textContent.includes("undefined"));
});

test("Left out of the box: a skill drop alone is the non-coded text, with or without a code", async () => {
  const plain = await mountMCP([{ kind: "skill", name: "x", reason: "not available in this box" }]);
  assert.strictEqual(kvOf(plain.host, "Left out of the box").textContent, "x — not available in this box");
  assert.strictEqual(kvOf(plain.host, "Left out of the box").querySelectorAll(".mcp-line").length, 0);
  const coded = await mountMCP([{ kind: "skill", name: "x", code: "image", reason: "not available in this box" }]);
  assert.strictEqual(kvOf(coded.host, "Left out of the box").textContent, "x — not available in this box");
  assert.strictEqual(kvOf(coded.host, "Left out of the box").querySelectorAll(".mcp-line").length, 0);
});

// ---- #448: a stale token's left-out line has Choose tokens, which opens the project's Library block ---------------------

const STALE_DROP = { kind: "mcp", name: "sentry-staging", entry: "sentry", reason: "r", code: "token_stale", provider: "Sentry" };
const chooseBtn = (host) => buttons(host).filter((b) => b.textContent === "Choose tokens")[0];

test("a token_stale drop is a line by its server name with Choose tokens, which opens the project's Library block", async () => {
  const opened = [];
  const p = await mountMCP([STALE_DROP, MCPD("other", "", "image", { allowable: false })], { pfvOpenLibrary: async (project) => { opened.push(project); return "opened"; } });
  const kv = kvOf(p.host, "Left out of the box");
  const lines = kv.querySelectorAll(".mcp-line");
  assert.strictEqual(lines[0].textContent, "sentry-staging — a chosen token is no longer in this project" + "Choose tokens");
  assert.strictEqual(lines[1].textContent, "other — not available in this box", "no action on another code");
  assert.strictEqual(buttons(kv).filter((b) => b.textContent === "Choose tokens").length, 1);
  assert.ok(has(chooseBtn(p.host), "btn", "btn-sm"));
  assert.strictEqual(buttons(kv).filter((b) => b.textContent === "Allow for this project…").length, 0, "never an Allow for a token");
  chooseBtn(p.host).click();
  await tick();
  assert.deepStrictEqual(opened, ["work"]);
  assert.strictEqual(p.box.toasts.length, 0, "opened: no word");
});

test("Choose tokens says why it could not open: the project's unsaved changes, or no project here; the phone opens its own editor", async () => {
  for (const [said, want] of [["refused", "Settings holds unsaved changes. Save or discard them, then open it again."], ["unavailable", "Could not open the project work here."]]) {
    const p = await mountMCP([STALE_DROP], { pfvOpenLibrary: async () => said });
    chooseBtn(p.host).click();
    await tick();
    assert.deepStrictEqual(p.box.toasts, [[want, false]], said);
  }
  const none = await mountMCP([STALE_DROP], {});
  chooseBtn(none.host).click();
  await tick();
  assert.deepStrictEqual(none.box.toasts, [["The project page is not available here.", true]]);
  const calls = [];
  const phone = await mountMCP([STALE_DROP], { mobileActive: () => true, window: { innerWidth: 390 }, pfvOpenLibrary: async () => { calls.push("desktop"); return "opened"; }, pfPhoneOpenLibrary: async (n) => { calls.push("phone " + n); return "opened"; } });
  chooseBtn(phone.host).click();
  await tick();
  assert.deepStrictEqual(calls, ["phone work"]);
});

// ---- Library 3b: a shadowed program is not something left out ------------------------------------------------------------

test("a tool_shadow is a Tools line of its own, never under Left out of the box", async () => {
  const shadow = { kind: "tool", name: "terragrunt", code: "tool_shadow", reason: "the box's own kubectl is used" };
  const only = await mountMCP([shadow]);
  assert.strictEqual(kvOf(only.host, "Left out of the box"), null);
  assert.strictEqual(kvOf(only.host, "Tools").textContent, "terragrunt — the box's own kubectl is used");
  const both = await mountMCP([shadow, { kind: "tool", name: "sops", code: "tool_missing" }, MCPD("kb", "mcp.example-kb.com")]);
  const out = kvOf(both.host, "Left out of the box").textContent;
  assert.ok(out.includes("sops — not installed yet") && !out.includes("terragrunt"), out);
  assert.strictEqual(kvOf(both.host, "Tools").textContent, "terragrunt — the box's own kubectl is used");
  assert.strictEqual(kvOf((await mountMCP([LOCAL_STDIO])).host, "Tools"), null);
});

// ---- #485: Library skills of a Host session --------------------------------------------------------------------------------
test("#485: the containment card of a Host session lists Library skills by call name, then what was left out", async () => {
  const s = claudeBox({ runtime: "host", aws_connections: [], github: undefined,
    library_skills: [{ name: "pdf", call: "/lib-x:pdf" }, { name: "b", call: "<b>bold</b>" }],
    bundle_drops: [{ kind: "skill", name: "<i>x</i>", entry: "x", code: "copy_changed" }, { kind: "mcp", name: "grafana", entry: "grafana", code: "needs_box" }, { kind: "tool", name: "kubectl", entry: "kubectl", code: "needs_box" }] });
  const { host } = await mount(s, null);
  assert.strictEqual(kvOf(host, "Library skills").textContent, "/lib-x:pdf, <b>bold</b>", "a call name is text");
  const left = kvOf(host, "Not loaded from the library");
  assert.deepStrictEqual(left.querySelectorAll(".mcp-line").map((l) => l.textContent), [
    "<i>x</i> \u2014 its stored copy changed. Remove it and add it again",
    "Box sessions only: grafana, kubectl",
  ]);
  assert.strictEqual(buttons(left).length, 0);
  assert.strictEqual(kvOf(host, "Left out of the box"), null, "a Host session has no box");
});

test("#485: a Host session with no Library says nothing of it, and a box session's card is unchanged", async () => {
  const plain = await mount(claudeBox({ runtime: "host" }), null);
  assert.strictEqual(kvOf(plain.host, "Library skills"), null);
  assert.strictEqual(kvOf(plain.host, "Not loaded from the library"), null);
  const box = await mount(claudeBox({ library_skills: [{ name: "pdf", call: "/lib-x:pdf" }] }), status());
  assert.strictEqual(kvOf(box.host, "Library skills"), null);
});
