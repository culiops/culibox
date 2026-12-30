"use strict";
// appsgithub.js: the part of the Turn on dialog (and of its confirm-again form) that an app which reads GitHub has: what it reads, what the
// project does not let it read yet and the press that allows it, the repositories of other projects, and what GitHub says. The real
// appsmodel.js, appsenable.js, appsgithub.js and pfv-appsenable.js run in a vm context with NO require (as the browser runs them) against the
// shared fake DOM. The answers are the server's (internal/web/apps_github.go); each preview stays open until the test answers it.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { EvNode, Text } = require("./fakedom.js");
const FORM = require("../static/profileform.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const tick = async (n) => { for (let i = 0; i < (n || 6); i++) await new Promise((r) => setImmediate(r)); };
const plain = (v) => JSON.parse(JSON.stringify(v));

const SUMMARY = "Reads Dependabot alerts, code and metadata of 3 repositories (acme) · reaches api.github.com and www.cisa.gov · writes nothing · runs on schedule 17 */4 * * * (host time) · no paid API fees · no agent run";
const PERMISSION = { kind: "github_permission", text: "this project does not let apps read Dependabot alerts yet", fix: "allow_github", source: "github", permissions: ["vulnerability_alerts"], rev: "rev-of-the-entry" };
const HOST = { kind: "egress", text: "this project does not allow www.cisa.gov", fix: "add_host", source: "exploited", host: "www.cisa.gov" };
const TOKEN = { kind: "github_token", text: "CuliBox cannot limit the personal access token of acme to this app: use a GitHub App connection", fix: "use_github_app", source: "github" };
const target = (over) => Object.assign({
  provider: "github", connection: "github:acme", account: "acme", identity: "github-app:main:Iv1.abc", narrowed_by: "per_task",
  actions: ["contents:read", "metadata:read", "vulnerability_alerts:read"], app: "main", repos: ["shop-api", "shop-web", "old-tool"],
}, over);
const github = (over) => Object.assign({
  owners: [{ owner: "acme", app: "main", repos: ["old-tool", "shop-api", "shop-web"] }],
  permissions: [{ key: "vulnerability_alerts", words: "Dependabot alerts" }, { key: "contents", words: "code" }, { key: "metadata", words: "metadata" }],
  skipped: [], elsewhere: [], sessions: "read",
}, over);
const reply = (over) => Object.assign({
  app: "watch", version: "1.0.0", needs_hash: "h1", power_digest: "d1", summary: SUMMARY, rev: "rev-of-the-preview", targets: [target()],
  sources: [{ name: "exploited", label: "Known attacks", on: true, aws: false }, { name: "github", label: "GitHub", on: true, aws: false }],
  picks: [], unmet: [], actions: [], hosts: ["api.github.com", "www.cisa.gov"], agent: false, params: [], sso_connections: [], enabled: false, github: github(),
}, over);
const OK = { owners: [{ owner: "acme", state: "ok", missing: [], url: "" }] };
const apiErr = (msg, status, code, body) => Object.assign(new Error(msg), { status, code, body: Object.assign({ error: msg, code }, body) });

function page(over) {
  const dom = { activeElement: null, hidden: false };
  const mk = (tag) => Object.assign(new EvNode(tag, dom), { scrollIntoView() { box.shown.push(this.textContent); } });
  const dlg = mk("dialog");
  dlg.open = false;
  dlg.showModal = () => { dlg.open = true; };
  dlg.close = () => { if (!dlg.open) return; dlg.open = false; dlg.dispatchEvent({ type: "close" }); };
  const els = { "app-enable-modal": dlg, "appen-title": mk("span"), "appen-body": mk("div"), "appen-go": mk("button"), "appen-x": mk("button"), "appen-cancel": mk("button") };
  dom.getElementById = (id) => els[id] || null;
  dom.createElement = mk;
  dom.createTextNode = (t) => new Text(String(t));
  const box = Object.assign({
    document: dom, Promise, JSON, Date, Math, Array, Object, Set, Map, String, Number, URL, isFinite, encodeURIComponent, console,
    hooks: {}, previews: [], shown: [], posts: [], fail: {}, hold: {}, checks: [], check: OK, moved: [], late: [], reloads: [], saves: [],
    profiles: [{ name: "shop", editable: true, source: "runtime" }], doc: { name: "shop", bin: "claude", runtime: "box", egress_allow: ["a.example.com"], rev: "rev-of-the-preview" },
    awscEntries: [], pfappCatalog: null,
    withRev: FORM.withRev, withSchema: FORM.withSchema, staleSave: FORM.staleSave,
    pfAutoBox: FORM.pfAutoBox, pfBoxReasons: FORM.pfBoxReasons, pfMovedLine: FORM.pfMovedLine, pfHostLock: FORM.pfHostLock, pfSchema: { get: () => "s1" },
    cdSendProfile: async (p, method, body) => { box.saves.push([method, p, plain(body)]); if (box.fail.save) throw box.fail.save; return { rev: "r2" }; },
    api: async (p, opt) => {
      if (/\/preview$/.test(p)) return new Promise((res, rej) => box.previews.push({ path: p, res, rej }));
      if (/\/github-check$/.test(p)) {
        box.checks.push([p, JSON.parse(opt.body)]);
        if (box.hold.check) await box.hold.check;
        if (box.check instanceof Error) throw box.check;
        return plain(box.check);
      }
      if (p === "/api/profiles/shop") return plain(box.doc);
      const op = p.slice(p.lastIndexOf("/") + 1);
      assert.strictEqual(opt.credentials, "same-origin");
      box.posts.push([p, JSON.parse(opt.body)]);
      if (box.hold[op]) await box.hold[op];
      if (box.fail[op]) throw box.fail[op];
      return { rev: "rev-after", app: {} };
    },
    AbortController, clearTimeout: (id) => { box.timers.delete(id); }, setTimeout: (fn, ms) => { box.timers.set(++box.timerSeq, { fn, ms }); return box.timerSeq; }, timers: new Map(), timerSeq: 0,
    pfappRegisterHook: (name, fn) => { box.hooks[name] = fn; },
    pfappAgain: (name) => { box.reloads.push(name); },
    pfappProjectMoved: (name) => { box.moved.push(name); },
    pfappLate: (project, app, msg) => { box.late.push([project, app, msg]); },
    pfappSeeButton: (b, open, what) => { b.textContent = open ? "Hide" : "See"; b.setAttribute("aria-label", b.textContent + " " + what); return b; },
    pfappSeeBox: (see) => { const n = mk("div"); n.className = "appsee"; n.textContent = JSON.stringify(see); n.see = see; return n; },
  }, over);
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["deadline.js", "appsmodel.js", "appsskills.js", "appsenable.js", "appsgithub.js", "pfv-appsenable.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  return { box, els, dlg, dom, run: (code) => new vm.Script(code).runInContext(ctx) };
}

const body = (t) => t.els["appen-body"];
const go = (t) => t.els["appen-go"];
const byCls = (root, cls) => root.all("." + cls, []);
const texts = (root, cls) => byCls(root, cls).map((n) => n.textContent);
const buttons = (t) => body(t).all("button", []);
const btn = (t, label) => buttons(t).find((b) => b.textContent === label);
const links = (t) => body(t).all("a", []);
const summary = (t) => body(t).all("li", []).filter((n) => n.parent.className.includes("appen-sum")).map((n) => n.textContent);
const press = async (t, label) => { const b = btn(t, label); assert.ok(b, label + " is there"); b.onclick(); await tick(); };
const answer = async (t, r) => { t.box.previews[t.box.previews.length - 1].res(r); await tick(); };
const turnOn = async (r, over) => { const t = page(over); t.box.hooks.enable("shop", "watch"); await tick(); await answer(t, r || reply()); return t; };
// The card a confirm is opened from: approved is what its record allows.
const approved = (...targets) => ({ approval: { state: "approved", targets } });
const confirm = async (problem, r, over, card) => {
  const t = page(over);
  t.box.hooks.confirm(Object.assign({ project: "shop", app: "watch", state_text: problem.text }, approved(target()), card), problem);
  await tick();
  await answer(t, r || reply());
  return t;
};

// ---- what it reads ----------------------------------------------------------------------------------------------------------------------

test("what it reads on GitHub: one sentence with the names behind See, and who does not get the alerts", async () => {
  const t = await turnOn();
  assert.deepStrictEqual(texts(body(t), "appgh-reads"), ["Reads Dependabot alerts, code and metadata of 3 repositories (acme)."]);
  assert.deepStrictEqual(texts(body(t), "appgh-alerts"), ["Only apps of this project that you approved get the alerts, not its sessions."]);
  // The summary's own sentence of it is not said a second time; the rest of the summary is.
  assert.deepStrictEqual(summary(t), ["Reaches api.github.com and www.cisa.gov", "Writes nothing", "Runs on schedule 17 */4 * * * (host time)", "No paid API fees", "No agent run"]);
  assert.strictEqual(byCls(body(t), "appsee").length, 0);
  await press(t, "See");
  assert.deepStrictEqual(plain(byCls(body(t), "appsee")[0].see.groups[0].repos.items), ["shop-api", "shop-web", "old-tool"]);
  await press(t, "Hide");
  assert.strictEqual(byCls(body(t), "appsee").length, 0);
  assert.deepStrictEqual(texts(body(t), "appen-signs"), ['Signs in to acme as the GitHub App "main"']);
  assert.strictEqual(go(t).disabled, false);
});

test("several owners, and an app that reads no alerts", async () => {
  const gh = github({ owners: [{ owner: "acme", app: "main", repos: ["shop-web"] }, { owner: "acme-labs", app: "main", repos: ["old-tool"] }], permissions: [{ key: "contents", words: "code" }] });
  const t = await turnOn(reply({ github: gh, summary: "Reads code of 2 repositories (acme and acme-labs) · writes nothing" }));
  assert.deepStrictEqual(texts(body(t), "appgh-reads"), ["Reads code of 2 repositories (acme and acme-labs)."]);
  assert.deepStrictEqual(texts(body(t), "appgh-alerts"), []);
  assert.deepStrictEqual(summary(t), ["Writes nothing"]);
});

test("owners on a personal access token are not watched: said once, with the reason", async () => {
  const t = await turnOn(reply({ github: github({ skipped: ["acme-labs"] }), summary: SUMMARY.replace(" · reaches", " · does not cover acme-labs: it uses a personal access token · reaches") }));
  assert.deepStrictEqual(texts(body(t), "appgh-skipped"), ["The repositories of acme-labs are not watched: it uses a personal access token, and an app needs a GitHub App connection."]);
  assert.ok(!summary(t).some((l) => l.includes("acme-labs")));
  const two = await turnOn(reply({ github: github({ skipped: ["acme-labs", "acme-old"] }) }));
  assert.deepStrictEqual(texts(body(two), "appgh-skipped"), ["The repositories of acme-labs and acme-old are not watched: they use personal access tokens, and an app needs a GitHub App connection."]);
});

// ---- the permission of the project ------------------------------------------------------------------------------------------------------

test("a permission that is missing: the line, its button, and Turn on off with the reason beside it; after the press all of it is gone", async () => {
  const t = await turnOn(reply({ unmet: [PERMISSION] }));
  assert.deepStrictEqual(texts(body(t), "appgh-need-t"), ["This project does not let apps read Dependabot alerts yet."]);
  assert.strictEqual(byCls(body(t), "appen-unmet").length, 0, "not in the other list as well");
  assert.strictEqual(go(t).disabled, true);
  assert.deepStrictEqual(texts(body(t), "appen-why"), ["Let apps read Dependabot alerts first"], "not the words of a button of another line");
  await go(t).onclick();
  assert.deepStrictEqual(t.box.posts, [], "a stale click turns nothing on");
  await press(t, "Allow for apps");
  // The rev of the entry itself: it is of the permissions it names. The preview's is another one.
  assert.deepStrictEqual(t.box.posts, [["/api/projects/shop/apps/watch/allow-github", { rev: "rev-of-the-entry" }]]);
  assert.strictEqual(t.box.previews.length, 2, "the preview is read again");
  assert.deepStrictEqual(t.box.moved, ["shop"], "the page behind reads the project again");
  await answer(t, reply({ needs_hash: "h2", power_digest: "d2" }));
  assert.deepStrictEqual(texts(body(t), "appgh-need-t"), []);
  assert.strictEqual(btn(t, "Allow for apps"), undefined);
  assert.strictEqual(go(t).disabled, false);
  assert.deepStrictEqual(texts(body(t), "appen-why"), []);
  await go(t).onclick();
  assert.deepStrictEqual([t.box.posts[1][1].needs_hash, t.box.posts[1][1].power_digest], ["h2", "d2"]);
});

test("a press that was refused brings its words into view: they stand at the end, which a phone may not show", async () => {
  const t = await turnOn(reply({ unmet: [PERMISSION] }), { fail: { "allow-github": apiErr("the store is not there", 503, "") } });
  await press(t, "Allow for apps");
  assert.deepStrictEqual(t.box.shown, [], "not before the preview is on screen again");
  await answer(t, reply({ unmet: [PERMISSION] }));
  assert.deepStrictEqual(t.box.shown, ["The store is not there"]);
  // One that went well moves nothing.
  t.box.fail = {};
  await press(t, "Allow for apps");
  await answer(t, reply());
  assert.strictEqual(t.box.shown.length, 1);
});

test("a button that is gone after its press leaves the keyboard in the dialog, and never on a button that would do something else", async () => {
  const t = await turnOn(reply({ unmet: [PERMISSION] }));
  btn(t, "Allow for apps").focus();
  await press(t, "Allow for apps");
  assert.strictEqual(t.dom.activeElement.textContent, "Allow for apps", "still there while the preview is read again");
  await answer(t, reply());
  assert.strictEqual(t.dom.activeElement, body(t));
  assert.strictEqual(body(t).getAttribute("tabindex"), "-1");
});

test("while a press is out nothing else can be pressed, and the dialog stays open for the answer", async () => {
  let done;
  const t = await turnOn(reply({ unmet: [PERMISSION, HOST] }), { hold: { "allow-github": new Promise((r) => { done = r; }) } });
  btn(t, "Allow for apps").onclick();
  await tick();
  assert.ok(btn(t, "Allowing…"));
  assert.strictEqual(btn(t, "Allowing…").getAttribute("aria-busy"), "true");
  assert.strictEqual(btn(t, "Allow it").getAttribute("aria-disabled"), "true");
  btn(t, "Allow it").onclick();
  btn(t, "Allowing…").onclick();
  await tick();
  assert.strictEqual(t.box.posts.length, 1);
  assert.deepStrictEqual(t.box.saves, []);
  assert.strictEqual(t.els["appen-cancel"].disabled, true);
  assert.strictEqual(go(t).disabled, true);
  done();
  await tick();
  assert.strictEqual(t.box.previews.length, 2);
});

test("a project that only a token reaches, or none: the server's words, no press, and Turn on is off", async () => {
  const t = await turnOn(reply({ unmet: [TOKEN], targets: [], power_digest: "", github: github({ owners: [], skipped: ["acme"] }), summary: "Reads no cloud account · writes nothing",
    sources: [{ name: "github", label: "GitHub", on: false, aws: false }] }));
  assert.deepStrictEqual(summary(t), ["Writes nothing"], "it is an app that reads GitHub: that it reads no cloud account is no answer to what it reads");
  assert.deepStrictEqual(texts(body(t), "appen-unmet"), ["Before it can run:CuliBox cannot limit the personal access token of acme to this app: use a GitHub App connection"]);
  assert.deepStrictEqual(texts(body(t), "appgh-reads"), []);
  assert.deepStrictEqual(texts(body(t), "appgh-skipped"), [], "the line above says it");
  assert.deepStrictEqual(texts(body(t), "appen-off"), [], "and it has nothing to do with AWS");
  assert.strictEqual(go(t).disabled, true);
  assert.deepStrictEqual(texts(body(t), "appen-why"), ["This project needs a GitHub App connection first"]);
  assert.deepStrictEqual(t.box.checks, [], "there is no App to ask GitHub about");
});

test("a project that is read only: no button that would change it, and where it can be changed", async () => {
  const over = { profiles: [{ name: "shop", editable: false, source: "config" }] };
  const elsewhere = [{ repo: "acme/docs-site", projects: ["docs"], can_add: false, why: "this project is read-only" }];
  const t = await turnOn(reply({ unmet: [PERMISSION, HOST], github: github({ elsewhere }) }), over);
  for (const label of ["Allow for apps", "Allow it", "Add them"]) assert.strictEqual(btn(t, label), undefined, label);
  assert.deepStrictEqual(texts(body(t), "appgh-locked"), [
    "shop is set in config.json: add vulnerability_alerts to app_permissions of its github there, or Duplicate it to change it.",
    "shop is set in config.json: add www.cisa.gov to its egress_allow there, or Duplicate it to change it.",
  ]);
  assert.strictEqual(go(t).disabled, true);
  // The server knows it before this page does: its words, and the buttons are gone.
  const late = await turnOn(reply({ unmet: [PERMISSION] }), { fail: { "allow-github": apiErr("this project is read-only", 409, "project_read_only") } });
  await press(late, "Allow for apps");
  await answer(late, reply({ unmet: [PERMISSION] }));
  assert.strictEqual(btn(late, "Allow for apps"), undefined);
  assert.deepStrictEqual(texts(body(late), "dlg-err"), ["This project is read-only"]);
});

test("the project was changed meanwhile: said in one line, over the preview of now", async () => {
  const t = await turnOn(reply({ unmet: [PERMISSION] }), { fail: { "allow-github": apiErr("this project changed since you looked at it; nothing was saved, look at it again", 409, "project_changed") } });
  await press(t, "Allow for apps");
  assert.strictEqual(t.box.previews.length, 2);
  await answer(t, reply({ unmet: [Object.assign({}, PERMISSION, { rev: "newer" })], rev: "newer-preview" }));
  assert.deepStrictEqual(texts(body(t), "dlg-err"), ["This project was changed meanwhile, so nothing was saved. This is how it is now."]);
  delete t.box.fail["allow-github"];
  await press(t, "Allow for apps");
  assert.deepStrictEqual(t.box.posts[1][1], { rev: "newer" });
  await answer(t, reply());
  assert.deepStrictEqual(texts(body(t), "dlg-err"), []);
});

test("a press whose dialog is gone: a refusal goes to the card, and a change is read there", async () => {
  let done;
  const t = await turnOn(reply({ unmet: [PERMISSION] }), { hold: { "allow-github": new Promise((r) => { done = r; }) }, fail: { "allow-github": apiErr("the disk is full", 500, "save_failed") } });
  btn(t, "Allow for apps").onclick();
  await tick();
  t.dlg.close();
  done();
  await tick();
  assert.deepStrictEqual(t.box.late, [["shop", "watch", "The disk is full"]]);
  assert.strictEqual(t.box.previews.length, 1);
});

// ---- the website ------------------------------------------------------------------------------------------------------------------------

test("a website the project does not allow: what allowing it means, one save of the project, and the line is gone", async () => {
  const t = await turnOn(reply({ unmet: [HOST] }));
  assert.deepStrictEqual(texts(body(t), "appgh-need-t"), ["This project does not allow www.cisa.gov. Without it, every run fails."]);
  assert.deepStrictEqual(texts(body(t), "appgh-need-note"), ["Its sessions can then reach it too."]);
  assert.strictEqual(go(t).disabled, false, "a website is no reason against turning on");
  await press(t, "Allow it");
  assert.deepStrictEqual(t.box.saves, [["PUT", "/api/profiles/shop", { name: "shop", bin: "claude", runtime: "box", egress_allow: ["a.example.com", "www.cisa.gov"], rev: "rev-of-the-preview", schema: "s1" }]]);
  assert.deepStrictEqual(t.box.moved, ["shop"]);
  await answer(t, reply());
  assert.deepStrictEqual(texts(body(t), "appgh-need-t"), []);
});

test("the website is added only to the project as it was shown", async () => {
  const t = await turnOn(reply({ unmet: [HOST] }), { doc: { name: "shop", egress_allow: [], rev: "another" } });
  await press(t, "Allow it");
  assert.deepStrictEqual(t.box.saves, []);
  await answer(t, reply({ unmet: [HOST], rev: "another" }));
  assert.deepStrictEqual(texts(body(t), "dlg-err"), ["This project was changed meanwhile, so nothing was saved. This is how it is now."]);
  // The save itself found it changed.
  t.box.fail.save = apiErr("x", 409, "profile_changed");
  await press(t, "Allow it");
  await answer(t, reply({ unmet: [HOST], rev: "another" }));
  assert.deepStrictEqual(texts(body(t), "dlg-err"), ["This project was changed meanwhile, so nothing was saved. This is how it is now."]);
});

// A project saved as Host may hold a GitHub connection but no website (internal/config: "egress_allow and egress_open need runtime: box").
const HOST_NOTE = "This project opens on Host, which keeps no website list. Allowing it makes New session open on Box.";
const MOVED = "New session now opens on Box, because this project has websites. Host is still one click away.";
const HOST_SHOP = { name: "shop", editable: true, source: "runtime", runtime: "host" };
const HOST_SHOP_DOC = { name: "shop", bin: "claude", runtime: "host", github: { owners: [{ owner: "acme", app: "main" }] }, rev: "rev-of-the-preview" };
// The server's own rule, so a body it refuses fails here too.
function strict(t) {
  const send = t.box.cdSendProfile;
  t.box.cdSendProfile = async (p, method, b) => {
    if (b.runtime !== "box" && (b.egress_allow || []).length) throw apiErr("egress_allow and egress_open need runtime: box (set it explicitly)", 400);
    return send(p, method, b);
  };
  return t;
}

test("Allow it on a project saved as Host: it says first that the project moves to Box, sends Box with the website, and says that it moved", async () => {
  const t = strict(await turnOn(reply({ unmet: [HOST] }), { profiles: [HOST_SHOP], doc: HOST_SHOP_DOC }));
  assert.deepStrictEqual(texts(body(t), "appgh-need-note"), [HOST_NOTE]);
  assert.deepStrictEqual(texts(body(t), "appen-said"), []);
  await press(t, "Allow it");
  assert.deepStrictEqual(t.box.saves, [["PUT", "/api/profiles/shop", Object.assign({}, HOST_SHOP_DOC, { runtime: "box", egress_allow: ["www.cisa.gov"], schema: "s1" })]]);
  t.box.profiles = [Object.assign({}, HOST_SHOP, { runtime: "box" })];
  await answer(t, reply());
  assert.deepStrictEqual(texts(body(t), "dlg-err"), []);
  assert.deepStrictEqual(texts(body(t), "appgh-need-t"), [], "the need is gone");
  assert.deepStrictEqual(texts(body(t), "appen-said"), [MOVED]);
  assert.strictEqual(byCls(body(t), "appen-said")[0].getAttribute("role"), "status");
});

test("Allow it that was refused, or a later press, leaves no word of a move", async () => {
  const t = await turnOn(reply({ unmet: [HOST, PERMISSION] }), { profiles: [HOST_SHOP], doc: HOST_SHOP_DOC });
  t.box.fail.save = apiErr("The disk is full", 500);
  await press(t, "Allow it");
  await answer(t, reply({ unmet: [HOST, PERMISSION] }));
  assert.deepStrictEqual(texts(body(t), "appen-said"), []);
  assert.deepStrictEqual(texts(body(t), "dlg-err"), ["The disk is full"]);
  t.box.fail.save = null;
  await press(t, "Allow it");
  await answer(t, reply({ unmet: [PERMISSION] }));
  assert.deepStrictEqual(texts(body(t), "appen-said"), [MOVED]);
  await press(t, "Allow for apps");
  await answer(t, reply());
  assert.deepStrictEqual(texts(body(t), "appen-said"), [], "it was about the press before");
});

test("Allow it where New session opens on Box already says nothing of a move: a Box project, and a Host one something else keeps there", async () => {
  const cases = [
    [Object.assign({}, HOST_SHOP, { runtime: "box" }), Object.assign({}, HOST_SHOP_DOC, { runtime: "box" })],
    [Object.assign({}, HOST_SHOP, { host_drops: ["DOCKER_HOST (box only)"] }), HOST_SHOP_DOC],
    // Its saved tier is unknown (profiles.json cannot be read): New session opens it on Box already.
    [Object.assign({}, HOST_SHOP, { saved_tier_unknown: true }), HOST_SHOP_DOC],
  ];
  for (const [row, doc] of cases) {
    const t = strict(await turnOn(reply({ unmet: [HOST] }), { profiles: [row], doc }));
    assert.deepStrictEqual(texts(body(t), "appgh-need-note"), ["Its sessions can then reach it too."]);
    await press(t, "Allow it");
    assert.deepStrictEqual([t.box.saves[0][2].runtime, t.box.saves[0][2].egress_allow], ["box", ["www.cisa.gov"]]);
    await answer(t, reply());
    assert.deepStrictEqual(texts(body(t), "appen-said"), []);
  }
});

test("two websites missing on a Host project: the second is asked about as the Box project it is by then, never with the Host note", async () => {
  const OTHER = Object.assign({}, HOST, { text: "this project does not allow api.example.com", host: "api.example.com" });
  let read;
  const t = strict(await turnOn(reply({ unmet: [HOST, OTHER] }), { profiles: [HOST_SHOP], doc: HOST_SHOP_DOC }));
  t.box.pfappProjectMoved = async (name) => {
    t.box.moved.push(name);
    await new Promise((r) => { read = r; });
    t.box.profiles = [Object.assign({}, HOST_SHOP, { runtime: "box" })];
  };
  assert.deepStrictEqual(texts(body(t), "appgh-need-note"), [HOST_NOTE, HOST_NOTE]);
  await press(t, "Allow it");
  assert.strictEqual(t.box.previews.length, 1, "the list is read first");
  assert.strictEqual(buttons(t).find((b) => b.textContent === "Allow it").getAttribute("aria-disabled"), "true", "and nothing else can be pressed on what is about to go");
  read();
  await tick();
  await answer(t, reply({ unmet: [OTHER] }));
  assert.deepStrictEqual(texts(body(t), "appgh-need-note"), ["Its sessions can then reach it too."]);
  assert.deepStrictEqual(texts(body(t), "appen-said"), [MOVED]);
});

test("a project that could not be read again after a press: the preview is read all the same", async () => {
  const t = await turnOn(reply({ unmet: [HOST] }), { pfappProjectMoved: async () => { throw new Error("offline"); } });
  await press(t, "Allow it");
  assert.strictEqual(t.box.previews.length, 2);
  await answer(t, reply());
  assert.deepStrictEqual(texts(body(t), "appgh-need-t"), []);
  assert.deepStrictEqual(texts(body(t), "dlg-err"), [], "the press itself was done");
});

test("a server that never answers that read holds the dialog for a few seconds, then the preview is read all the same", async () => {
  const t = await turnOn(reply({ unmet: [HOST] }), { pfappProjectMoved: () => new Promise(() => {}) });
  await press(t, "Allow it");
  assert.strictEqual(t.run("pfappenOut()"), true);
  assert.strictEqual(t.box.previews.length, 1);
  const waits = [...t.box.timers.values()];
  assert.deepStrictEqual(waits.map((w) => w.ms), [5000]);
  waits[0].fn();
  await tick();
  assert.strictEqual(t.run("pfappenOut()"), false, "it can be closed again");
  assert.strictEqual(t.box.previews.length, 2);
  await answer(t, reply());
  assert.deepStrictEqual(texts(body(t), "dlg-err"), [], "the press itself was done");
  // An answer in time leaves no timer behind.
  const quick = await turnOn(reply({ unmet: [HOST] }));
  await press(quick, "Allow it");
  assert.strictEqual(quick.box.previews.length, 2);
  assert.strictEqual(quick.box.timers.size, 0);
});

// ---- the repositories of other projects -------------------------------------------------------------------------------------------------

const ELSEWHERE = [
  { repo: "acme/docs-site", projects: ["docs"], can_add: true },
  { repo: "acme/shop-mail", projects: ["mail", "old-shop"], can_add: true },
  { repo: "acme-labs/lab", projects: ["lab"], can_add: false, why: "it is reached with a personal access token: apps need a GitHub App connection" },
];

test("repositories of other projects: how many, which behind See, and Add them sends exactly those that can be added", async () => {
  const t = await turnOn(reply({ github: github({ elsewhere: ELSEWHERE }) }));
  assert.deepStrictEqual(texts(body(t), "appgh-else-t"), ["3 repositories of your other projects are not covered."]);
  assert.deepStrictEqual(texts(body(t), "appgh-else-note"), ["Sessions of this project can then read them too. 1 of them cannot be added: See says why."]);
  assert.strictEqual(byCls(body(t), "appgh-else-list").length, 0);
  const see = buttons(t).filter((b) => b.textContent === "See")[1];
  see.onclick();
  await tick();
  assert.deepStrictEqual(texts(byCls(body(t), "appgh-else-list")[0], "appgh-else-item"), [
    "acme/docs-siteIn docs", "acme/shop-mailIn mail and old-shop",
    "acme-labs/labIn labIt is reached with a personal access token: apps need a GitHub App connection",
  ]);
  await press(t, "Add them");
  assert.deepStrictEqual(t.box.posts, [["/api/projects/shop/apps/watch/add-repos", { rev: "rev-of-the-preview", repos: ["acme/docs-site", "acme/shop-mail"] }]]);
  await answer(t, reply({ github: github({ elsewhere: [ELSEWHERE[2]] }) }));
  assert.deepStrictEqual(texts(body(t), "appgh-else-t"), ["1 repository of your other projects is not covered."]);
  assert.strictEqual(btn(t, "Add them"), undefined, "nothing that could be added is left");
  assert.deepStrictEqual(texts(body(t), "appgh-else-note"), []);
});

test("what the sessions get with the repositories is the server's word for it", async () => {
  const note = async (sessions) => texts(body(await turnOn(reply({ github: github({ sessions, elsewhere: ELSEWHERE.slice(0, 1) }) }))), "appgh-else-note");
  assert.deepStrictEqual(await note("read"), ["Sessions of this project can then read them too."]);
  assert.deepStrictEqual(await note("write"), ["Sessions of this project can then read and push to them too."]);
  assert.deepStrictEqual(await note("issues"), ["Sessions of this project can then read them too, and write to their issues and pull requests."]);
  assert.deepStrictEqual(await note(""), ["Sessions of this project get them too."]);
  assert.deepStrictEqual(await note("something_new"), ["Sessions of this project get them too."]);
  assert.deepStrictEqual(await note("constructor"), ["Sessions of this project get them too."]);
});

test("none elsewhere, or not known: no line", async () => {
  for (const elsewhere of [[], null]) {
    const t = await turnOn(reply({ github: github({ elsewhere }) }));
    assert.deepStrictEqual(texts(body(t), "appgh-else-t"), [], String(elsewhere));
  }
});

test("a repository that was refused: the reason, and the list as it is now", async () => {
  const t = await turnOn(reply({ github: github({ elsewhere: ELSEWHERE.slice(0, 1) }) }), { fail: { "add-repos": apiErr("nothing was added: acme/docs-site: no other project of yours has it, or this one has it already", 409, "repo_refused", { refused: [] }) } });
  await press(t, "Add them");
  await answer(t, reply());
  assert.deepStrictEqual(texts(body(t), "dlg-err"), ["Nothing was added: acme/docs-site: no other project of yours has it, or this one has it already"]);
  assert.deepStrictEqual(texts(body(t), "appgh-else-t"), []);
});

// ---- what GitHub says ---------------------------------------------------------------------------------------------------------------------

const SETTINGS = "https://github.com/organizations/acme/settings/apps/main/permissions";
const said = (t) => texts(body(t), "appgh-check-t");
const HAS = "The GitHub App has the permissions this app needs.";
const TWO = [{ owner: "acme", app: "main", repos: ["old-tool", "shop-api", "shop-web"] }, { owner: "acme-labs", app: "main", repos: ["docs-site"] }];

test("GitHub is asked when the dialog opens and on Check again, and what it says never stops Turn on", async () => {
  let done;
  const t = await turnOn(reply(), { hold: { check: new Promise((r) => { done = r; }) }, check: { owners: [{ owner: "acme", state: "app_lacks", missing: ["Dependabot alerts"], url: SETTINGS }] } });
  assert.deepStrictEqual(t.box.checks, [["/api/projects/shop/apps/watch/github-check", {}]]);
  assert.deepStrictEqual(texts(body(t), "appgh-asking"), ["Asking GitHub…"]);
  assert.strictEqual(go(t).disabled, false);
  done();
  await tick();
  assert.deepStrictEqual(said(t), ['The GitHub App "main" does not ask for Dependabot alerts yet.']);
  assert.deepStrictEqual(links(t).map((a) => [a.textContent, a.getAttribute("href"), a.getAttribute("target"), a.getAttribute("rel")]), [["Open its settings", SETTINGS, "_blank", "noopener noreferrer"]]);
  assert.strictEqual(go(t).disabled, false);
  t.box.check = OK;
  await press(t, "Check again");
  assert.strictEqual(t.box.checks.length, 2);
  assert.deepStrictEqual(said(t), []);
  assert.deepStrictEqual(texts(body(t), "appgh-check-ok"), [HAS]);
  assert.strictEqual(links(t).length, 0);
});

test("all well is said only when each owner on screen has all, and the project itself lacks nothing", async () => {
  const none = (t, why) => {
    assert.deepStrictEqual(texts(body(t), "appgh-check-ok"), [], why);
    assert.deepStrictEqual(said(t), [], why);
    assert.strictEqual(btn(t, "Check again"), undefined, why + ": no button by itself");
  };
  for (const u of [PERMISSION, HOST]) none(await turnOn(reply({ unmet: [u] })), u.kind);
  // The answer is kept for the moment the project lacks nothing more.
  const t = await turnOn(reply({ unmet: [PERMISSION] }));
  await press(t, "Allow for apps");
  await answer(t, reply());
  assert.deepStrictEqual(texts(body(t), "appgh-check-ok"), [HAS]);
  assert.strictEqual(t.box.checks.length, 1);
  // An owner the answer does not have, and an answer that has none.
  const two = await turnOn(reply({ github: github({ owners: TWO }) }));
  assert.deepStrictEqual(texts(body(two), "appgh-check-ok"), []);
  assert.deepStrictEqual(said(two), ["acme-labs: GitHub could not be asked now."]);
  const left = await turnOn(reply({ github: github({ elsewhere: ELSEWHERE.slice(0, 1) }) }));
  await press(left, "Add them");
  await answer(left, reply({ github: github({ owners: [] }) }));
  none(left, "no owner is left");
  const empty = await turnOn(reply(), { check: { owners: [] } });
  assert.deepStrictEqual(said(empty), ["GitHub could not be asked now."]);
  assert.deepStrictEqual(texts(body(empty), "appgh-check-ok"), []);
});

test("all well with several owners: one App, or more than one", async () => {
  const check = { owners: [{ owner: "Acme", state: "ok", missing: [], url: "" }, { owner: "acme-labs", state: "ok", missing: [], url: "" }] };
  const one = await turnOn(reply({ github: github({ owners: TWO }) }), { check });
  assert.deepStrictEqual(texts(body(one), "appgh-check-ok"), [HAS]);
  const more = await turnOn(reply({ github: github({ owners: [TWO[0], Object.assign({}, TWO[1], { app: "labs" })] }) }), { check });
  assert.deepStrictEqual(texts(body(more), "appgh-check-ok"), ["The GitHub Apps have the permissions this app needs."]);
});

test("a preview with another owner, or another App of one, asks again; what was said of the others is thrown away", async () => {
  const lacks = { owners: [{ owner: "acme", state: "app_lacks", missing: ["Dependabot alerts"], url: SETTINGS }] };
  const elsewhere = [{ repo: "acme-labs/docs-site", projects: ["docs"], can_add: true }];
  for (const owners of [TWO, [Object.assign({}, TWO[0], { app: "other" })]]) {
    const t = await turnOn(reply({ github: github({ elsewhere }) }), { check: lacks });
    assert.strictEqual(said(t).length, 1);
    let done;
    t.box.hold = { check: new Promise((r) => { done = r; }) };
    t.box.check = { owners: owners.map((o) => ({ owner: o.owner, state: "ok", missing: [], url: "" })) };
    await press(t, "Add them");
    await answer(t, reply({ github: github({ owners }) }));
    assert.strictEqual(t.box.checks.length, 2);
    assert.deepStrictEqual(said(t), [], "nothing of the answer for other owners");
    assert.deepStrictEqual(texts(body(t), "appgh-asking"), ["Asking GitHub…"]);
    done();
    await tick();
    assert.deepStrictEqual(texts(body(t), "appgh-check-ok"), [HAS]);
  }
  // The same owners, in another order and other letters: what was said still stands.
  const same = await turnOn(reply({ github: github({ owners: TWO, elsewhere }) }));
  await press(same, "Add them");
  await answer(same, reply({ github: github({ owners: [TWO[1], Object.assign({}, TWO[0], { owner: "ACME" })] }) }));
  assert.strictEqual(same.box.checks.length, 1);
});

test("owners that change while GitHub is being asked: only the answer for those on screen is drawn", async () => {
  let first;
  const t = await turnOn(reply({ github: github({ elsewhere: [{ repo: "acme-labs/docs-site", projects: ["docs"], can_add: true }] }) }), { hold: { check: new Promise((r) => { first = r; }) }, check: OK });
  let second;
  t.box.hold = { check: new Promise((r) => { second = r; }) };
  await press(t, "Add them");
  await answer(t, reply({ github: github({ owners: TWO }) }));
  assert.strictEqual(t.box.checks.length, 2, "asked for the owners of now at once");
  first();
  await tick();
  assert.deepStrictEqual([texts(body(t), "appgh-check-ok"), said(t), texts(body(t), "appgh-asking")], [[], [], ["Asking GitHub…"]]);
  t.box.check = { owners: TWO.map((o) => ({ owner: o.owner, state: "ok", missing: [], url: "" })) };
  second();
  await tick();
  assert.deepStrictEqual(texts(body(t), "appgh-check-ok"), [HAS]);
});

test("with more than one owner a line that names none says whose it is, and owners fold only by name", async () => {
  const lacks = (owner) => ({ owner, state: "app_lacks", missing: ["Dependabot alerts"], url: SETTINGS });
  const not = (owner, text) => ({ owner, state: "unknown", missing: [], url: "", text });
  const ASKED = "GitHub could not be asked now", BUSY = "too many GitHub calls just now";
  const lines = async (owners, check) => said(await turnOn(reply({ github: github({ owners: owners.map((owner) => ({ owner, app: "main", repos: ["docs-site"] })) }) }), { check }));
  const both = ["acme", "acme-labs"];
  assert.deepStrictEqual(await lines(both, { owners: [not("acme", ASKED), not("acme-labs", BUSY)] }), ["acme: GitHub could not be asked now.", "acme-labs: Too many GitHub calls just now."]);
  assert.deepStrictEqual(await lines(both, { owners: both.map((o) => not(o, ASKED)) }), ["acme and acme-labs: GitHub could not be asked now."]);
  assert.deepStrictEqual(await lines(both, { owners: both.map(lacks) }), ['acme and acme-labs: The GitHub App "main" does not ask for Dependabot alerts yet.']);
  assert.deepStrictEqual(await lines(both, apiErr("x", 502, "")), ["acme and acme-labs: GitHub could not be asked now."], "a check that failed as a whole");
  // One that names its owner is said as it is; the name of another owner is not its own.
  const gone = "the GitHub App main, used for acme, is no longer set up in CuliBox: add it again";
  assert.deepStrictEqual(await lines(both, { owners: [not("acme", gone), { owner: "acme-labs", state: "ok" }] }), ["The GitHub App main, used for acme, is no longer set up in CuliBox: add it again."]);
  assert.deepStrictEqual(await lines(["acme", "acme-labs"], { owners: [{ owner: "acme", state: "ok" }, not("acme-labs", gone)] }), ["acme-labs: The GitHub App main, used for acme, is no longer set up in CuliBox: add it again."]);
  const labs = "the GitHub App main is suspended for acme-labs: unsuspend it on GitHub";
  assert.deepStrictEqual(await lines(both, { owners: [not("acme", labs), { owner: "acme-labs", state: "ok" }] }), ["acme: The GitHub App main is suspended for acme-labs: unsuspend it on GitHub."], "acme is not acme-labs");
  assert.deepStrictEqual(await lines(["github", "acme"], { owners: [not("github", ASKED), { owner: "acme", state: "ok" }] }), ["github: GitHub could not be asked now."], "a word of the sentence is no name");
  // One owner needs no name.
  assert.deepStrictEqual(await lines(["acme"], { owners: [not("acme", BUSY)] }), ["Too many GitHub calls just now."]);
  // An owner that is not on screen has no line.
  assert.deepStrictEqual(await lines(["acme"], { owners: [{ owner: "acme", state: "ok" }, lacks("acme-old")] }), []);
});

test("each state of an owner has its line and its one link", async () => {
  const check = { owners: [
    { owner: "acme", state: "not_accepted", missing: ["Dependabot alerts"], url: "https://github.com/organizations/acme/settings/installations/1" },
    { owner: "acme-labs", state: "not_installed", missing: [], url: "https://github.com/apps/main/installations/new" },
    { owner: "acme-old", state: "unknown", missing: [], url: "", text: "GitHub could not be asked now" },
    { owner: "acme-old2", state: "unknown", missing: [], url: "", text: "GitHub could not be asked now" },
    { owner: "acme-tools", state: "ok", missing: [], url: "" },
  ] };
  const owners = ["acme", "acme-labs", "acme-old", "acme-old2", "acme-tools"].map((owner) => ({ owner, app: "main", repos: ["x"] }));
  const t = await turnOn(reply({ github: github({ owners }) }), { check });
  assert.deepStrictEqual(said(t), ['The GitHub App "main" asks for Dependabot alerts. acme has not accepted it yet.', 'The GitHub App "main" is not installed on acme-labs.', "acme-old and acme-old2: GitHub could not be asked now."], "one line for the same words, with both names");
  assert.deepStrictEqual(links(t).map((a) => a.textContent), ["Open on GitHub", "Install it on GitHub"]);
  assert.deepStrictEqual(texts(body(t), "appgh-check-ok"), []);
});

test("a check that failed says so, and can be asked again", async () => {
  const t = await turnOn(reply(), { check: apiErr("x", 502, "") });
  assert.deepStrictEqual(said(t), ["GitHub could not be asked now."]);
  assert.ok(btn(t, "Check again"));
  assert.strictEqual(go(t).disabled, false);
});

test("Check again stands beside a line that has no link of its own, and under the lines when there are more", async () => {
  const beside = (t) => btn(t, "Check again").parent.parent.all("p", []).map((p) => p.textContent);
  const lacks = { owner: "acme", state: "app_lacks", missing: ["Dependabot alerts"], url: SETTINGS };
  for (const [check, want] of [
    [OK, [HAS]],
    [apiErr("x", 502, ""), ["GitHub could not be asked now."]],
  ]) {
    const t = await turnOn(reply(), { check });
    assert.strictEqual(btn(t, "Check again").parent.parent.className, "appgh-row");
    assert.deepStrictEqual(beside(t), want);
  }
  for (const owners of [[lacks], [lacks, { owner: "acme-labs", state: "unknown", missing: [], url: "", text: "GitHub could not be asked now" }]]) {
    const t = await turnOn(reply({ github: github({ owners: TWO.slice(0, owners.length) }) }), { check: { owners } });
    assert.strictEqual(btn(t, "Check again").parent.className, "appgh-check");
  }
});

test("the buttons of a line stay together", async () => {
  const t = await turnOn(reply({ github: github({ elsewhere: [{ repo: "acme/docs-site", projects: ["docs"], can_add: true }] }) }));
  const acts = btn(t, "Add them").parent;
  assert.strictEqual(acts.className, "appgh-acts");
  assert.deepStrictEqual(acts.children.map((b) => b.textContent), ["See", "Add them"]);
});

test("only an https://github.com/ address becomes a link", async () => {
  for (const url of ["", "http://github.com/a", "https://github.com.evil.example/a", "https://github.com@evil.example/", "javascript:alert(1)", "//github.com/a", "https://GitHub.com:444/a", null, 5]) {
    const t = await turnOn(reply(), { check: { owners: [{ owner: "acme", state: "app_lacks", missing: ["Dependabot alerts"], url }] } });
    assert.strictEqual(said(t).length, 1, String(url));
    assert.strictEqual(links(t).length, 0, String(url));
  }
});

test("an answer of a check that a closed dialog asked draws nothing in the next one", async () => {
  let done;
  const t = await turnOn(reply(), { hold: { check: new Promise((r) => { done = r; }) }, check: { owners: [{ owner: "acme", state: "app_lacks", missing: ["x"], url: "" }] } });
  t.dlg.close();
  t.box.hold = {};
  t.box.check = OK;
  t.box.hooks.enable("shop", "watch");
  await tick();
  await answer(t, reply());
  done();
  await tick();
  assert.deepStrictEqual(said(t), []);
});

// ---- the confirm --------------------------------------------------------------------------------------------------------------------------

const ADDED = { kind: "need_reconfirm", fix: "reconfirm", text: "Paused: This project has repositories this app was not allowed to read yet: confirm it (acme/docs-site)", repos: ["acme/docs-site"] };

const MORE = ["docs-site", "old-tool", "shop-api", "shop-web"];
const added = (over) => reply(Object.assign({ existing: true, enabled: true, keeps_approval: true, targets: [target({ repos: MORE })] }, over));
const lead = (t) => texts(body(t), "appen-lead");
const wait = (t) => texts(body(t), "appgh-wait");
const more = (t) => texts(body(t), "appgh-more");
const LABS = target({ connection: "github:acme-labs", account: "acme-labs", repos: ["docs-site"] });

test("a confirm for added repositories names them, and says that nothing is watched until it is given and that no trial is needed", async () => {
  const t = await confirm(ADDED, added());
  assert.strictEqual(t.els["appen-title"].textContent, "Confirm watch again");
  assert.deepStrictEqual(lead(t), ["This project has a repository this app was not allowed to read yet: acme/docs-site."]);
  assert.deepStrictEqual(more(t), []);
  assert.deepStrictEqual(wait(t), ["Nothing is watched until you confirm. No new trial is needed."]);
  assert.strictEqual(go(t).disabled, false);
  await go(t).onclick();
  assert.strictEqual(t.box.posts[0][0], "/api/projects/shop/apps/watch/reconfirm");
  // An approval that does not go on: the note that says so stays, and this line promises nothing.
  const again = await confirm(ADDED, added({ keeps_approval: false }));
  assert.deepStrictEqual(wait(again), ["Nothing is watched until you confirm."]);
  assert.deepStrictEqual(texts(body(again), "appen-note"), ["It needs a new trial after this, and your approval of what it did."]);
});

test("many added repositories: the count, and the names behind See", async () => {
  const t = await confirm(ADDED, added(), {}, approved(target({ repos: ["x"] })));
  assert.deepStrictEqual(lead(t), ["This project has 4 repositories this app was not allowed to read yet."]);
  buttons(t).find((b) => b.textContent === "See").onclick();
  await tick();
  assert.deepStrictEqual(texts(byCls(body(t), "appgh-new-list")[0], "appgh-new-item"), MORE.map((n) => "acme/" + n));
});

test("Add them in a confirm: its sentence names what the press approves now", async () => {
  const start = [target({ repos: ["shop-web"] })];
  const t = await confirm(ADDED, added({ targets: [target({ repos: ["docs-site", "shop-web"] })], github: github({ elsewhere: [{ repo: "acme/old-tool", projects: ["docs"], can_add: true }, { repo: "acme/shop-api", projects: ["docs"], can_add: true }] }) }), {}, approved(...start));
  assert.deepStrictEqual(lead(t), ["This project has a repository this app was not allowed to read yet: acme/docs-site."]);
  await press(t, "Add them");
  await answer(t, added({ power_digest: "d2" }));
  assert.deepStrictEqual(lead(t), ["This project has 3 repositories this app was not allowed to read yet: acme/docs-site, acme/old-tool and acme/shop-api."]);
  await go(t).onclick();
  assert.strictEqual(t.box.posts[1][1].power_digest, "d2");
});

test("a confirm refused because more changed: the sentence is of the new preview, with the owner that is new, and promises no approval that ends", async () => {
  const t = await confirm(ADDED, added(), { fail: { reconfirm: apiErr("what this app asks for changed", 409, "needs_changed") } });
  await go(t).onclick();
  await tick();
  t.box.fail = {};
  await answer(t, added({ power_digest: "d2", keeps_approval: false, targets: [target({ repos: MORE }), LABS], github: github({ owners: TWO }) }));
  assert.deepStrictEqual(lead(t), ["This project has 2 repositories this app was not allowed to read yet: acme/docs-site and acme-labs/docs-site."]);
  assert.deepStrictEqual(more(t), ["acme-labs is a new owner: this app was not allowed to read anything there yet."]);
  assert.deepStrictEqual(wait(t), ["Nothing is watched until you confirm."]);
  assert.strictEqual(go(t).disabled, false);
  await go(t).onclick();
  assert.strictEqual(t.box.posts[1][1].power_digest, "d2");
});

test("a card that is older than the preview: the names are the preview's, over all owners and without letter case", async () => {
  const t = await confirm(ADDED, added({ targets: [target({ account: "acme", repos: MORE }), LABS] }), {}, approved(target({ account: "Acme", repos: ["Shop-Web", "shop-api"] }), LABS));
  assert.deepStrictEqual(lead(t), ["This project has 2 repositories this app was not allowed to read yet: acme/docs-site and acme/old-tool."]);
  assert.deepStrictEqual(more(t), []);
  const many = await confirm(ADDED, added({ targets: [target({ repos: MORE }), LABS, target({ account: "acme-old", repos: ["x"] })], keeps_approval: false }));
  assert.deepStrictEqual(more(many), ["acme-labs and acme-old are new owners: this app was not allowed to read anything there yet."]);
});

test("more than repositories changed: another App and another permission are said too", async () => {
  const t = await confirm(ADDED, added({ keeps_approval: false, targets: [target({ repos: MORE, identity: "github-app:other:Iv1.def", app: "other", actions: ["contents:write", "metadata:read", "vulnerability_alerts:read"] })] }), {}, approved(target({ actions: ["Contents:read", "metadata:read"] })));
  assert.deepStrictEqual(lead(t), ["This project has a repository this app was not allowed to read yet: acme/docs-site."]);
  assert.deepStrictEqual(more(t), [
    'It signed in to acme as the GitHub App "main" before, and signs in as the GitHub App "other" now.',
    "It asks for new permissions too: Dependabot alerts and code (write).",
  ]);
  assert.deepStrictEqual(wait(t), ["Nothing is watched until you confirm."]);
  const one = await confirm(ADDED, added({ keeps_approval: false }), {}, approved(target({ actions: ["contents:read", "metadata:read"] })));
  assert.deepStrictEqual(more(one), ["It asks for a new permission too: Dependabot alerts."]);
});

test("a confirm that was asked for another reason keeps that reason, and names the repositories that came with it", async () => {
  const problem = { kind: "need_reconfirm", fix: "reconfirm", text: "Paused: The GitHub App of this project changed since you approved it: confirm it again" };
  const t = await confirm(problem, added({ keeps_approval: false, targets: [target({ repos: MORE, identity: "github-app:other:Iv1.def", app: "other" })] }));
  assert.deepStrictEqual(lead(t), [problem.text, "This project has a repository this app was not allowed to read yet: acme/docs-site."]);
  assert.strictEqual(more(t).length, 1);
  const only = await confirm(problem, added({ keeps_approval: false, targets: [target({ identity: "github-app:other:Iv1.def", app: "other" })] }));
  assert.deepStrictEqual(lead(only), [problem.text]);
  assert.strictEqual(more(only).length, 1);
  assert.deepStrictEqual(wait(only), []);
  // Nothing to compare: the card's words alone.
  for (const card of [{ approval: null }, {}]) {
    const plainly = await confirm(problem, added({ targets: [target()] }), {}, card);
    assert.deepStrictEqual([lead(plainly), more(plainly), wait(plainly)], [[problem.text], [], []]);
  }
});

test("repositories that are gone from the project again are not named", async () => {
  const t = await confirm(ADDED, added({ targets: [target()] }));
  assert.deepStrictEqual([lead(t), more(t), wait(t)], [[], [], []]);
});

test("without what the press would approve, the names are those the project has now", async () => {
  const owners = [{ owner: "acme", app: "main", repos: MORE.concat("x") }];
  const t = await confirm(ADDED, added({ power_digest: "", targets: undefined, unmet: [PERMISSION], github: github({ owners }) }));
  assert.deepStrictEqual(lead(t), ["This project has 2 repositories this app was not allowed to read yet: acme/docs-site and acme/x."]);
  assert.deepStrictEqual([more(t), wait(t), go(t).disabled], [[], ["Nothing is watched until you confirm."], true]);
});

test("while the first preview is out a confirm names what the card has", async () => {
  const t = page();
  t.box.hooks.confirm(Object.assign({ project: "shop", app: "watch", state_text: ADDED.text }, approved(target())), ADDED);
  await tick();
  assert.deepStrictEqual(lead(t), ["This project has a repository this app was not allowed to read yet: acme/docs-site."]);
  assert.strictEqual(go(t).disabled, true);
});

test("a confirm shows what its own press is bound to: the preview's list, not the card's of now", async () => {
  const live = [target({ repos: ["shop-web"], actions: ["contents:read"] })];
  const t = await confirm(ADDED, reply({ existing: true, enabled: true, keeps_approval: true, targets: [target({ repos: ["docs-site", "shop-web"] })] }), {}, { approval: { state: "approved", targets: live, live_targets: live } });
  await press(t, "See");
  const g = plain(byCls(body(t), "appsee")[0].see.groups[0]);
  assert.deepStrictEqual([g.items, g.repos.items], [["Dependabot alerts", "Code", "Metadata"], ["docs-site", "shop-web"]]);
  await go(t).onclick();
  assert.strictEqual(t.box.posts[0][1].power_digest, "d1", "the digest of the very preview");
});

test("a turn on that GitHub's part refuses reads the preview again, with the reason", async () => {
  const t = await turnOn(reply(), { fail: { enable: apiErr("this project does not let apps read Dependabot alerts yet", 409, "github_needed") } });
  await go(t).onclick();
  await tick();
  assert.strictEqual(t.box.previews.length, 2);
  await answer(t, reply({ unmet: [PERMISSION] }));
  assert.ok(btn(t, "Allow for apps"));
});

// ---- text, and the apps that read no GitHub -----------------------------------------------------------------------------------------------

test("what the server sends is text, never markup", async () => {
  const x = "<img src=x onerror=alert(1)>";
  const t = await turnOn(reply({
    unmet: [Object.assign({}, PERMISSION, { text: x }), Object.assign({}, HOST, { text: x, host: x })],
    github: github({ owners: [{ owner: x, app: x, repos: [x] }], permissions: [{ key: x, words: x }], skipped: [x], elsewhere: [{ repo: x, projects: [x], can_add: false, why: x }] }),
  }), { check: { owners: [{ owner: x, state: "app_lacks", missing: [x], url: "" }, { owner: x, state: "unknown", missing: [], url: "", text: x }] } });
  for (const b of buttons(t).filter((n) => n.textContent === "See")) { b.onclick(); await tick(); }
  assert.strictEqual(body(t).all("img", []).length, 0);
  assert.ok(body(t).textContent.split(x).length > 8, "the strings are there, as text");
});

test("an app that reads no GitHub has none of it: nothing is asked, and its missing website stays in the list it was in", async () => {
  const r = reply({ unmet: [HOST], summary: "Writes nothing" });
  delete r.github;
  const t = await turnOn(r);
  assert.deepStrictEqual(t.box.checks, []);
  assert.deepStrictEqual(texts(body(t), "appgh"), []);
  assert.deepStrictEqual(texts(body(t), "appen-unmet"), ["Before it can run:This project does not allow www.cisa.gov"]);
  assert.strictEqual(btn(t, "Allow it"), undefined);
});

// ---- after a save of the project ----------------------------------------------------------------------------------------------------------

test("a project saved with a repository added: which apps wait for a confirm, by the name of the card", () => {
  const t = page();
  const wait = (cards, was, now) => { t.box.args = plain({ cards, was, now }); return plain(t.run("appsGhWaits(args.cards, args.was, args.now)")); };
  const b = (...owners) => ({ owners });
  const o = (repos, over) => Object.assign({ owner: "acme", app: "main", repos }, over);
  const c = (over) => Object.assign({ app: "watch", project: "shop", enabled: true, state: "approved", approval: { targets: [target()] } }, over);
  const said = ["watch will wait for you to confirm the new repositories."];
  assert.deepStrictEqual(wait([c()], b(o(["shop-web"])), b(o(["shop-web", "shop-api"]))), said);
  assert.deepStrictEqual(wait([c()], b(o(["shop-web"])), b(o(["Shop-Web"]))), [], "the same one in another case");
  assert.deepStrictEqual(wait([c()], b(o(["shop-web", "shop-api"])), b(o(["shop-web"]))), [], "one taken away asks nothing");
  assert.deepStrictEqual(wait([c()], b(o(["shop-web"])), b(o(["shop-web"]), { owner: "acme-labs", token: "pat", repos: ["old-tool"] })), [], "an owner on a token is not read");
  assert.deepStrictEqual(wait([c()], b({ owner: "acme", token: "pat", repos: ["shop-web"] }), b(o(["shop-web"]))), said, "its owner is read from now on");
  assert.deepStrictEqual(wait([c({ state: "off", enabled: false })], b(o([])), b(o(["shop-api"]))), []);
  assert.deepStrictEqual(wait([c({ approval: { targets: [{ provider: "aws" }] } })], b(o([])), b(o(["shop-api"]))), []);
  assert.deepStrictEqual(wait([c(), c({ app: "other" })], null, b(o(["shop-api"]))).length, 2);
  assert.deepStrictEqual(wait(null, null, null), []);
});
