"use strict";
// Settings > Servers (serverspage.js) against the shared fake DOM, with the page's real serversmodel.js, linktrust.js (ltDate) and
// dockcrumbs.js (relTime). api, srvAsk, srvReload, srvLook, copyText and location are the test's own.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");
const { settingsHeadSpec } = require("../static/settingshead.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const KEY = "cbs_" + "aB3d".repeat(7), MADE = "cbs_" + "zY9x".repeat(7);
const LINK = (host = "https://prd.example.com:9443") => host + "/#server=" + KEY;
const CODE = (n = 1) => "cbl_" + "AB3D".repeat(6) + "X" + n;
const flush = async () => { for (let i = 0; i < 4; i++) await new Promise((r) => setImmediate(r)); };
const NOW = Date.parse("2026-12-29T10:00:00Z");
const status = (over) => ({ name: "prd-3", color: "#b45309", working: 0, waiting: 0, finished: 0, ...over });

async function page({ early, linksOff = false, origin = "https://home-pc.example.com", servers = [], links = [], address = "", corrupt = false, newer = false } = {}) {
  const doc = { activeElement: null };
  // As in a browser, what is taken off the page loses the focus, also when it is put back at once.
  const blur = (n) => { if (n.contains && doc.activeElement && n.contains(doc.activeElement)) doc.activeElement = null; };
  doc.createElement = (t) => {
    const n = new Node(t, doc);
    n.select = () => { n.selected = true; };
    n.appendChild = (c) => { if (c.parent) blur(c); return Node.prototype.appendChild.call(n, c); };
    n.replaceChildren = (...cs) => { n.children.forEach(blur); Node.prototype.replaceChildren.apply(n, cs); };
    return n;
  };
  doc.createTextNode = (t) => new Text(t);
  const body = doc.createElement("div");
  doc.getElementById = (id) => (id === "srv-body" ? body : id === "set-act-servers-page" ? p.headAdd : null);
  const p = { doc, body, servers, links, address, calls: [], waits: [], asked: [], reloads: 0, codes: 0, kept: [], late: [], codeDead: false, aimed: [], copied: [], copyOK: true, answer: { ok: true, status: status() }, fail: {}, headAdd: doc.createElement("button") };
  class FakeDate extends Date { constructor(...a) { super(...(a.length ? a : [NOW])); } static now() { return NOW; } }
  const refuse = (code, message, st = 409) => Object.assign(new Error(message), { code, status: st });
  p.refuse = refuse;
  const u = new URL(origin);
  const box = {
    document: doc, console, URL, Date: FakeDate, Math, JSON, Promise, Map, Set, Number, clearTimeout,
    setTimeout: (fn, ms) => (ms > 60e3 ? p.late.push([fn, ms]) : setTimeout(fn, ms)),
    location: { origin, protocol: u.protocol, hostname: u.hostname, host: u.host },
    ACTION_TIMEOUT_MS: 60000,
    docsUrl: (f, v) => "https://docs.example.com/" + v + "/" + f, docsVersion: "v9",
    api: async (url, o) => {
      const method = (o && o.method) || "GET", sent = o && o.body ? JSON.parse(o.body) : undefined;
      p.calls.push([method, url, sent]);
      if (method !== "GET") p.waits.push(o.timeoutMs);
      if (p.hold && p.hold[method]) await new Promise((r) => { p.hold[method].push(r); });
      if (p.fail[method + " " + url]) throw p.fail[method + " " + url];
      if (url === "/api/servers") {
        if (method === "POST") p.servers = [...p.servers, { id: "n" + p.servers.length, ...sent, added: "2026-12-29T09:00:00Z" }];
        if (method === "DELETE") p.servers = p.servers.filter((s) => s.id !== sent.id);
        if (method === "PATCH") p.servers = p.servers.map((s) => (s.id === sent.id ? { ...s, label: sent.label.trim() } : s));
        return { servers: p.servers, corrupt, newer };
      }
      if (url === "/api/status-links" && linksOff) throw refuse("links_unreadable", "status-tokens.json cannot be read.");
      if (url === "/api/status-links" && method === "GET") return { links: p.links, address: p.address };
      if (url === "/api/login-codes") return { code: CODE(++p.codes) };
      if (url === "/api/status-links") {
        const info = { id: "L" + (p.links.length + 1), name: "link", created_at: NOW / 1000 };
        p.links = [...p.links, info];
        return { key: MADE, info };
      }
      if (method === "DELETE") { p.links = p.links.filter((l) => "/api/status-links/" + l.id !== url); return null; }
      throw new Error("unexpected " + url);
    },
    copyText: (text, done) => { p.copied.push(text); done(p.copyOK); },
  };
  box.window = box;
  box.globalThis = box;
  Object.assign(box, iconStubs(() => doc.createElement("svg")));
  const ctx = vm.createContext(box);
  const run = (...files) => { for (const f of files) new vm.Script(read(f), { filename: f }).runInContext(ctx); };
  run("serversmodel.js", "linktrust.js", "dockcrumbs.js", "servers.js");
  // servers.js draws the marks of a row itself (srvSigns, srvPaintSigns); what asks, keeps or opens is the test's.
  Object.assign(box, {
    srvAsk: async (url, key) => { p.asked.push([url, key]); return p.held ? new Promise((r) => { p.held.push(r); }) : p.answer; },
    srvStateOf: (id) => (p.stateOf ? p.stateOf(id) : null),
    srvReload: async () => { p.reloads++; },
    srvKeepCode: (id, code) => { p.kept.push([id, code]); },
    srvLiveCode: (id) => (p.codeDead ? "" : (p.kept.findLast((k) => k[0] === id) || ["", ""])[1]),
    srvAim: (el, id, url) => { el.href = url + "/"; p.aimed.push(id); },
    srvLook: (s) => p.look ? p.look(s) : ({ name: s.label || s.name || new URL(s.url).host, own: s.name || new URL(s.url).host, color: s.color, text: "3 working", kind: "working", amber: false, off: false }),
  });
  run("serverspage.js");
  p.box = box;
  p.$ = (sel) => body.querySelector(sel);
  p.$$ = (sel) => body.querySelectorAll(sel);
  p.btn = (text) => body.querySelectorAll("button").find((b) => b.textContent === text && !b.hidden);
  p.press = async (text) => { const b = p.btn(text); assert.ok(b, "a button " + text); b.focus(); b.click(); await flush(); };
  p.say = () => body.textContent;
  p.posts = (url) => p.calls.filter((c) => c[0] === "POST" && c[1] === url);
  p.add = async (text) => { if (!p.$(".sp-link")) { box.serversPageAdd(); await flush(); } p.$(".sp-link").value = text; await p.press("Add"); };
  p.err = () => { const e = p.$(".sp-form .sp-err"); return e && !e.hidden ? e.textContent : ""; };
  box.loadServersPage();
  if (early) early(p);
  await flush();
  return p;
}
const row = (id, over) => ({ id, url: `https://${id}.example.com`, key: KEY, name: id, color: "#b45309", added: "2026-12-29T00:00:00Z", ...over });

test("no server and an address: how to add one, and this machine's own link", async () => {
  const p = await page();
  assert.match(p.say(), /No other server yet/);
  assert.match(p.say(), /Open CuliBox on your other machine, go to Settings, Servers and press Copy link\. Then press Add server here and paste it\./);
  assert.match(p.say(), /Show this machine on another CuliBox/);
  assert.match(p.say(), /It cannot open a session, read one or type in one\./);
  assert.strictEqual(p.$(".sp-addr").value, "https://home-pc.example.com");
  assert.ok(p.btn("Copy link"));
});

test("the list: name, address and the sidebar's own words, painted in place", async () => {
  const p = await page({ servers: [row("a"), row("b")] });
  const rows = p.$$(".sp-srv");
  assert.strictEqual(rows.length, 2);
  assert.strictEqual(rows[0].querySelector(".sp-name").textContent, "a");
  assert.strictEqual(rows[0].querySelector(".sp-url").textContent, "https://a.example.com");
  assert.strictEqual(rows[0].querySelector(".sp-state").textContent, "3 working");
  p.look = () => ({ name: "<img src=x>", color: "", text: "1 waiting for you", kind: "waiting", amber: true, off: false });
  p.box.serversPageTick();
  assert.strictEqual(p.$$(".sp-srv")[0], rows[0]);
  assert.strictEqual(rows[0].querySelector(".sp-name").textContent, "<img src=x>");
  assert.strictEqual(rows[0].querySelector(".sp-state").textContent, "1 waiting for you");
  assert.ok(rows[0].classList.contains("is-waiting"));
  const icons = () => rows[0].querySelectorAll("svg").map((e) => e.getAttribute("data-icon"));
  assert.deepStrictEqual(icons(), ["server", "hand"], "the sidebar's own marks");
  assert.ok(p.$("img") === null, "gone");
});

test("every error under the field keeps what was typed and saves nothing", async () => {
  const p = await page({ servers: [row("prd")] });
  const check = async (text, says) => {
    await p.add(text);
    assert.strictEqual(p.err(), says);
    assert.strictEqual(p.$(".sp-link").value, text);
    assert.strictEqual(p.$(".sp-link").getAttribute("aria-invalid"), "true");
    assert.ok(p.doc.activeElement === p.$(".sp-link"), "the focus");
    assert.strictEqual(p.btn("Add").disabled, false);
  };
  await check("hello", "That is not a server link. Copy it on the other machine: Settings, Servers, Copy link.");
  await check("http://prd:9000", "That is the machine's address, not its link. Open CuliBox there, go to Settings, Servers, press Copy link, and paste what it copied.");
  await check(LINK("https://home-pc.example.com"), "That is this machine.");
  assert.strictEqual(p.asked.length, 0, "nobody is asked for those three");
  p.answer = { ok: false, code: 401 };
  await check(LINK(), "That link was removed on the other machine. Make a new one there.");
  for (const code of [0, 404, 502]) {
    p.answer = { ok: false, code };
    await check(LINK(), "No answer from prd.example.com:9443. Check that CuliBox v0.86.0 or later runs there and that this device can reach it.");
  }
  assert.strictEqual(p.posts("/api/servers").length, 0);
  p.answer = { ok: true, status: status() };
  p.fail["POST /api/servers"] = p.refuse("duplicate", "That server is already in the list.");
  await check(LINK(), "prd.example.com:9443 is already in the list.");
  p.fail["POST /api/servers"] = p.refuse("self", "That is this machine.");
  await check(LINK(), "That is this machine.");
  p.fail["POST /api/servers"] = p.refuse("cap", "Too many servers. Remove one first.");
  await check(LINK(), "Too many servers. Remove one first.");
  assert.strictEqual(p.reloads, 0);
  assert.strictEqual(p.$$(".sp-srv").length, 1);
});

test("the good path: asked once, saved with the name it gave, the sidebar reads the list once", async () => {
  const p = await page();
  p.answer = { ok: true, status: status({ name: "prd-3" }) };
  await p.add("  " + LINK("https://PRD.example.com:9443") + "\n");
  assert.deepStrictEqual(p.asked, [["https://prd.example.com:9443", KEY]]);
  assert.deepStrictEqual(p.posts("/api/servers").map((c) => c[2]), [{ url: "https://prd.example.com:9443", key: KEY, name: "prd-3", color: "#b45309" }]);
  assert.strictEqual(p.reloads, 1);
  assert.ok(p.$(".sp-form") === null, "the form closes");
  assert.strictEqual(p.$$(".sp-srv").length, 1);
  assert.strictEqual(p.say().includes(KEY), false);
  assert.ok(p.doc.activeElement === p.headAdd, "the focus");
  assert.ok(p.$(".sp-note") === null, "gone");
});

test("Add server pressed while the page still loads opens the form once it has", async () => {
  const p = await page({ early: (q) => q.box.serversPageAdd() });
  assert.ok(p.$(".sp-link"));
  assert.ok(p.doc.activeElement === p.$(".sp-link"), "the focus");
});

test("a new link for a row whose link was removed says what to do with that row", async () => {
  const p = await page({ servers: [row("prd", { url: "https://prd.example.com:9443" })] });
  p.stateOf = () => ({ code: 401 });
  p.fail["POST /api/servers"] = p.refuse("duplicate", "That server is already in the list.");
  await p.add(LINK());
  assert.strictEqual(p.err(), "prd.example.com:9443 is already in the list. Remove its row first, then add it with the new link.");
});

test("links that are off say why, with no Retry that cannot work; the list still works", async () => {
  const p = await page({ servers: [row("a")], linksOff: true });
  assert.match(p.say(), /status-tokens\.json cannot be read\./);
  assert.strictEqual(p.btn("Retry"), undefined);
  assert.strictEqual(p.btn("Copy link"), undefined);
  assert.strictEqual(p.$$(".sp-srv").length, 1);
});

test("while it asks, the button says so and a second press asks nothing", async () => {
  const p = await page();
  p.held = [];
  await p.add(LINK());
  assert.ok(p.btn("Adding…"));
  assert.strictEqual(p.btn("Adding…").disabled, true);
  p.$(".sp-form").onsubmit({ preventDefault() {} });
  await flush();
  assert.strictEqual(p.asked.length, 1);
  p.held[0]({ ok: true, status: status() });
  await flush();
  assert.strictEqual(p.posts("/api/servers").length, 1);
});

test("Cancel, or leaving the page, while it asks: the late answer saves nothing", async () => {
  for (const stop of [(p) => p.press("Cancel"), async (p) => p.box.serversPageLeave()]) {
    const p = await page();
    p.held = [];
    await p.add(LINK());
    await stop(p);
    p.held[0]({ ok: true, status: status() });
    await flush();
    assert.strictEqual(p.posts("/api/servers").length, 0);
    assert.strictEqual(p.reloads, 0);
    assert.ok(p.$(".sp-form") === null, "gone");
  }
});

test("an http address on an https page is saved without asking, under its host", async () => {
  const p = await page();
  await p.add(LINK("http://100.64.0.7:9000"));
  assert.strictEqual(p.asked.length, 0);
  assert.deepStrictEqual(p.posts("/api/servers")[0][2], { url: "http://100.64.0.7:9000", key: KEY, name: "100.64.0.7:9000", color: "" });
});

test("one host name on two ports: the note about the shared sign-in", async () => {
  const p = await page({ origin: "https://home-pc.example.com:9000" });
  await p.add(LINK("https://home-pc.example.com:8899"));
  assert.strictEqual(p.$(".sp-note").textContent, "home-pc.example.com and this page share one address name, so signing in there signs you out here.");
});

test("Copy link: two presses make one key, and the link carries the address in the field", async () => {
  const p = await page();
  await p.press("Copy link");
  await p.press("Copy link");
  assert.strictEqual(p.posts("/api/status-links").length, 1);
  assert.deepStrictEqual(p.copied, [1, 2].map((n) => "https://home-pc.example.com/#server=" + MADE + "&login=" + CODE(n)));
  assert.ok(p.$(".sp-hand") === null, "gone");
  assert.match(p.$(".sp-said").textContent, /^Copied\./);
  assert.strictEqual(p.$$(".sp-made").length, 1);
  assert.match(p.$(".sp-made").textContent, /^Link made \S+ ?\S*Never used/);
  p.$(".sp-addr").value = "https://pc.example.com:9443/";
  await p.press("Copy link");
  assert.strictEqual(p.copied[2], "https://pc.example.com:9443/#server=" + MADE + "&login=" + CODE(3));
  assert.strictEqual(p.posts("/api/status-links").length, 1);
});

test("two quick presses, before the first answer, make one key too", async () => {
  const p = await page();
  const b = p.btn("Copy link");
  b.click();
  b.click();
  await flush();
  assert.strictEqual(p.posts("/api/status-links").length, 1);
});

test("opened by a name over http, the field has the address the server found, not one it refuses", async () => {
  const at = async (origin, address) => (await page({ origin, address })).$(".sp-addr").value;
  assert.strictEqual(await at("http://pc:9000", "http://100.64.0.7:9000"), "http://100.64.0.7:9000");
  assert.strictEqual(await at("http://pc:9000", ""), "http://pc:9000", "nothing better: the page still offers the field");
  assert.strictEqual(await at("http://192.168.1.5:9000", "https://front.example.com"), "http://192.168.1.5:9000", "an address that works stays");
  assert.strictEqual(await at("https://pc.example.com", "http://100.64.0.7:9000"), "https://pc.example.com");
});

test("Rename: the row asks for a name, Save keeps it here, and focus comes back to the button", async () => {
  const p = await page({ servers: [row("a", { name: "PROD" }), row("b")] });
  await p.press("Rename");
  const input = p.$(".sp-rename-in");
  assert.strictEqual(input.value, "PROD");
  assert.strictEqual(input.placeholder, "PROD");
  assert.strictEqual(input.selected, true);
  assert.strictEqual(input.maxLength, 40);
  assert.ok(p.doc.activeElement === input, "the focus");
  assert.match(p.$(".sp-rename").textContent, /Only this CuliBox shows this name\. Leave it empty for the name that machine gives: PROD\./);
  assert.strictEqual(p.$$(".sp-srv").length, 2, "the other row stays");
  input.value = " prd-3 ";
  await p.press("Save");
  assert.deepStrictEqual(p.calls.filter((c) => c[0] === "PATCH"), [["PATCH", "/api/servers", { id: "a", label: "prd-3" }]]);
  assert.ok(p.$(".sp-rename") === null, "gone");
  assert.strictEqual(p.$$(".sp-srv")[0].querySelector(".sp-name").textContent, "prd-3");
  assert.strictEqual(p.reloads, 1, "the sidebar reads the list");
  assert.strictEqual(p.doc.activeElement.getAttribute("aria-label"), "Rename prd-3");
  await p.press("Rename");
  assert.strictEqual(p.$(".sp-rename-in").value, "prd-3");
  assert.strictEqual(p.$(".sp-rename-in").placeholder, "PROD", "what an empty field goes back to");
});

test("Rename: Enter saves, Escape and Cancel do not, and Escape stays in the row", async () => {
  const p = await page({ servers: [row("a")] });
  const patches = () => p.calls.filter((c) => c[0] === "PATCH").length;
  await p.press("Rename");
  p.$(".sp-rename-in").value = "x";
  let stopped = 0;
  p.$(".sp-rename-in").onkeydown({ key: "Escape", preventDefault() {}, stopPropagation() { stopped++; } });
  await flush();
  assert.deepStrictEqual([stopped, patches(), !!p.$(".sp-rename")], [1, 0, false]);
  assert.strictEqual(p.doc.activeElement.getAttribute("aria-label"), "Rename a");
  await p.press("Rename");
  await p.press("Cancel");
  assert.deepStrictEqual([patches(), !!p.$(".sp-rename")], [0, false]);
  await p.press("Rename");
  p.$(".sp-rename-in").value = "x";
  p.$(".sp-rename").onsubmit({ preventDefault() {} });
  await flush();
  assert.strictEqual(patches(), 1);
});

test("Rename: a tick, or another part of the page, never loses what is being typed", async () => {
  const p = await page({ servers: [row("a"), row("b")] });
  await p.press("Rename");
  const input = p.$(".sp-rename-in");
  input.value = "half a na";
  p.box.serversPageTick();
  assert.ok(p.$(".sp-rename-in") === input, "the same field");
  p.box.serversPageAdd();
  await flush();
  assert.strictEqual(p.$(".sp-rename-in").value, "half a na");
  await p.press("Remove"); // of the other row: one question at a time
  assert.ok(p.$(".sp-rename") === null, "gone");
  await p.press("Rename");
  assert.ok(p.$(".is-arm") === null, "gone");
});

test("Rename that fails keeps the text and says why; a server another tab removed leaves the list", async () => {
  const p = await page({ servers: [row("a"), row("b")] });
  await p.press("Rename");
  p.$(".sp-rename-in").value = "x";
  p.fail["PATCH /api/servers"] = p.refuse("failed", "Could not change the list of servers. The full error is in the CuliBox log.", 500);
  await p.press("Save");
  assert.match(p.$(".sp-rename .sp-err").textContent, /^Could not change the list/);
  assert.strictEqual(p.$(".sp-rename-in").value, "x");
  assert.strictEqual(p.btn("Save").disabled, false);
  p.box.serversPageAdd();
  await flush();
  assert.match(p.$(".sp-rename .sp-err").textContent, /^Could not change the list/, "a repaint keeps the error");
  p.fail["PATCH /api/servers"] = p.refuse("not_found", "That server is not in the list.", 404);
  await p.press("Save");
  assert.ok(p.$(".sp-rename") === null, "gone");
  assert.strictEqual(p.$$(".sp-srv").length, 1);
  assert.match(p.say(), /That server is not in the list\./);
  assert.strictEqual(p.doc.activeElement.getAttribute("aria-label"), "Remove b");
  assert.strictEqual(p.reloads, 1);
});

test("Rename: Save with the name that machine gives keeps following it", async () => {
  const p = await page({ servers: [row("a", { name: "PROD", label: "prd-3" })] });
  await p.press("Rename");
  p.$(".sp-rename-in").value = " PROD ";
  await p.press("Save");
  assert.deepStrictEqual(p.calls.at(-1), ["PATCH", "/api/servers", { id: "a", label: "" }]);
});

test("Rename on its way: one request, and Cancel, Escape and typing wait for the answer", async () => {
  const p = await page({ servers: [row("a")] });
  p.hold = { PATCH: [] };
  await p.press("Rename");
  const input = p.$(".sp-rename-in");
  input.value = "x";
  await p.press("Save");
  p.$(".sp-rename").onsubmit({ preventDefault() {} });
  input.onkeydown({ key: "Escape", preventDefault() {}, stopPropagation() {} });
  await flush();
  assert.strictEqual(p.hold.PATCH.length, 1);
  assert.deepStrictEqual([p.btn("Save").disabled, p.btn("Cancel").disabled, input.readOnly, p.$(".sp-rename-in") === input], [true, true, true, true]);
  p.hold.PATCH[0]();
  await flush();
  assert.ok(p.$(".sp-rename") === null, "gone");
  assert.strictEqual(p.$(".sp-name").textContent, "x");
});

test("Rename answered late: the page that was left stays empty, and the name typed for another row stays", async () => {
  const left = await page({ servers: [row("a")] });
  left.hold = { PATCH: [] };
  await left.press("Rename");
  await left.press("Save");
  left.box.serversPageLeave();
  left.hold.PATCH[0]();
  await flush();
  assert.strictEqual(left.say(), "");

  for (const fails of [false, true]) {
    const p = await page({ servers: [row("a"), row("b")] });
    p.hold = { PATCH: [] };
    await p.press("Rename");
    p.$(".sp-rename-in").value = "x";
    await p.press("Save");
    await p.press("Rename"); // b's: a's row is the one with the field
    const input = p.$(".sp-rename-in");
    input.value = "half a na";
    if (fails) p.fail["PATCH /api/servers"] = p.refuse("failed", "Disk full.", 500);
    p.hold.PATCH[0]();
    await flush();
    assert.ok(p.$(".sp-rename-in") === input, "the same field");
    assert.strictEqual(input.value, "half a na");
    assert.ok(p.doc.activeElement === input, "the focus stays where the person types");
    assert.strictEqual(/Could not rename a: Disk full\./.test(p.say()), fails);
    assert.strictEqual(p.$(".sp-name").textContent, fails ? "a" : "x");
  }
});

test("Add and Remove that end while a name is typed leave the focus in its field", async () => {
  const p = await page({ servers: [row("a"), row("b"), row("c")] });
  p.held = [];
  await p.add(LINK());
  await p.press("Rename");
  const input = p.$(".sp-rename-in");
  p.held[0]({ ok: true, status: status() });
  await flush();
  assert.strictEqual(p.$$(".sp-srv").length, 4);
  assert.ok(p.doc.activeElement === input, "the focus");

  const q = await page({ servers: [row("a"), row("b")] });
  q.hold = { DELETE: [] };
  await q.press("Remove");
  await q.press("Remove");
  await q.press("Rename"); // b's
  q.hold.DELETE[0]();
  await flush();
  assert.ok(q.doc.activeElement === q.$(".sp-rename-in"), "the focus");
  await q.press("Cancel");
  assert.strictEqual(q.doc.activeElement.getAttribute("aria-label"), "Rename b");
});

test("what ends or fails late never takes the focus from the field someone types in", async () => {
  // Add fails while a name is typed.
  const p = await page({ servers: [row("a"), row("b")] });
  p.held = [];
  await p.add(LINK());
  await p.press("Rename");
  p.held[0]({ ok: false, code: 0 });
  await flush();
  assert.match(p.err(), /^No answer from/);
  assert.ok(p.doc.activeElement === p.$(".sp-rename-in"), "the focus");

  // A rename ends while the link is typed, then while another row asks.
  const q = await page({ servers: [row("a"), row("b")] });
  q.hold = { PATCH: [] };
  q.box.serversPageAdd();
  await q.press("Rename");
  await q.press("Save");
  q.$(".sp-link").focus();
  q.hold.PATCH[0]();
  await flush();
  assert.ok(q.$(".sp-rename") === null, "gone");
  assert.ok(q.doc.activeElement === q.$(".sp-link"), "the focus");
  await q.press("Rename");
  await q.press("Save");
  await q.press("Remove");
  const asks = q.doc.activeElement.getAttribute("aria-label");
  assert.strictEqual(asks, "Cancel removing b");
  q.hold.PATCH[1]();
  await flush();
  assert.strictEqual(q.doc.activeElement && q.doc.activeElement.getAttribute("aria-label"), asks);
});

test("no change of the list waits for ever: each request has the page's deadline", async () => {
  const p = await page({ servers: [row("a")] });
  await p.add(LINK());
  await p.press("Rename");
  await p.press("Save");
  await p.press("Remove");
  await p.press("Remove");
  assert.deepStrictEqual(p.waits, [60000, 60000, 60000]);
});

test("an address that cannot go in a link makes no key", async () => {
  const p = await page();
  for (const bad of ["", "pc", "http://pc.example.com", "https://pc.example.com/x"]) {
    p.$(".sp-addr").value = bad;
    await p.press("Copy link");
    assert.match(p.$(".sp-own .sp-err").textContent, /^Start the address with https:\/\//);
    assert.strictEqual(p.$(".sp-addr").value, bad);
  }
  assert.strictEqual(p.posts("/api/status-links").length, 0);
  assert.deepStrictEqual(p.copied, []);
});

test("a refused clipboard shows the link to copy by hand, selected; pressing again makes no second key", async () => {
  const p = await page();
  p.copyOK = false;
  await p.press("Copy link");
  const hand = p.$(".sp-hand");
  assert.strictEqual(hand.value, "https://home-pc.example.com/#server=" + MADE + "&login=" + CODE());
  assert.strictEqual(hand.readOnly, true);
  assert.strictEqual(hand.selected, true);
  assert.ok(p.doc.activeElement === hand, "the focus");
  assert.match(p.say(), /Copy this link by hand\./);
  await p.press("Copy link");
  assert.strictEqual(p.posts("/api/status-links").length, 1);
  assert.strictEqual(p.$$(".sp-hand").length, 1);
});

test("on loopback: the server's address, or none and the way to one", async () => {
  const a = await page({ origin: "http://127.0.0.1:8899", address: "https://pc.example.com" });
  assert.strictEqual(a.$(".sp-addr").value, "https://pc.example.com");
  const p = await page({ origin: "http://127.0.0.1:8899" });
  assert.ok(p.$(".sp-addr") === null, "gone");
  assert.strictEqual(p.btn("Copy link"), undefined);
  assert.match(p.say(), /Other machines cannot reach this CuliBox yet: it answers only on this computer\. Give it an address on your private network first, then come back for the link\./);
  assert.doesNotMatch(p.say(), /Paste this link there/, "there is no link yet");
  const how = p.$$("a").find((x) => x.textContent === "How to do that");
  assert.strictEqual(how.href, "https://docs.example.com/v9/docs/REMOTE-ACCESS.md#two-machines");
  assert.ok(how.classList.contains("btn"), "a button, as in the mockup");
  assert.strictEqual(how.rel, "noopener noreferrer");
  assert.strictEqual(how.target, "_blank");
});

test("links made: when, last used, and Remove asks inside the row", async () => {
  const p = await page({ links: [{ id: "L1", created_at: NOW / 1000 - 86400, last_used_at: NOW / 1000 - 5 }, { id: "L2", created_at: NOW / 1000 - 86400 }] });
  const rows = () => p.$$(".sp-made");
  assert.match(rows()[0].textContent, /Last used just now/);
  assert.match(rows()[1].textContent, /Never used/);
  rows()[0].querySelector("button").click();
  await flush();
  assert.match(rows()[0].textContent, /The other CuliBox will say "link removed"\./);
  assert.strictEqual(p.calls.some((c) => c[0] === "DELETE"), false);
  assert.strictEqual(p.doc.activeElement.textContent, "Cancel");
  await p.press("Cancel");
  assert.match(p.doc.activeElement.textContent, /^Remove/);
  rows()[0].querySelector("button").click();
  await flush();
  rows()[0].querySelectorAll("button").find((b) => b.textContent === "Remove").click();
  await flush();
  assert.deepStrictEqual(p.calls.filter((c) => c[0] === "DELETE"), [["DELETE", "/api/status-links/L1", undefined]]);
  assert.strictEqual(rows().length, 1);
});

test("removing the link just made forgets its key: the next press makes a new one", async () => {
  const p = await page();
  p.copyOK = false;
  await p.press("Copy link");
  p.$(".sp-made").querySelector("button").click();
  await flush();
  p.$(".sp-made").querySelectorAll("button").find((b) => b.textContent === "Remove").click();
  await flush();
  assert.ok(p.$(".sp-hand") === null, "a dead link is not offered");
  await p.press("Copy link");
  assert.strictEqual(p.posts("/api/status-links").length, 2);
});

test("leaving the page takes the key and the typed link off it", async () => {
  const p = await page();
  p.copyOK = false;
  await p.press("Copy link");
  p.box.serversPageAdd();
  p.$(".sp-link").value = LINK();
  p.box.serversPageLeave();
  assert.strictEqual(p.$$("input").some((i) => String(i.value).includes("cbs_")), false);
  p.box.loadServersPage();
  await flush();
  await p.press("Copy link");
  assert.strictEqual(p.posts("/api/status-links").length, 2);
});

test("removing a server asks in its row, tells the sidebar, and a failure keeps the row", async () => {
  const p = await page({ servers: [row("a"), row("b")] });
  const arm = async () => { p.$$(".sp-srv")[0].querySelectorAll("button").find((b) => b.textContent === "Remove").click(); await flush(); };
  await arm();
  assert.match(p.$$(".sp-srv")[0].textContent, /Remove a from this list\?/);
  p.fail["DELETE /api/servers"] = p.refuse("failed", "Could not change the list of servers. The full error is in the CuliBox log.", 500);
  await p.press("Remove");
  assert.match(p.say(), /Could not change the list of servers\./);
  assert.strictEqual(p.$$(".sp-srv").length, 2);
  p.fail = {};
  await arm();
  p.$$(".sp-srv")[0].querySelectorAll("button").find((b) => b.textContent === "Remove").click();
  await flush();
  assert.deepStrictEqual(p.calls.at(-1), ["DELETE", "/api/servers", { id: "a" }]);
  assert.strictEqual(p.$$(".sp-srv").length, 1);
  assert.strictEqual(p.reloads, 1);
});

test("a repaint of the rows keeps the half-typed link", async () => {
  const p = await page({ servers: [row("a")], links: [{ id: "L1", created_at: NOW / 1000 }] });
  p.box.serversPageAdd();
  const input = p.$(".sp-link");
  input.value = "https://half";
  p.box.serversPageTick();
  p.$(".sp-made").querySelector("button").click();
  await flush();
  assert.ok(p.$(".sp-link") === input, "the same field");
  assert.strictEqual(input.value, "https://half");
});

test("a list that cannot be used, and one that cannot be loaded", async () => {
  assert.match((await page({ corrupt: true })).say(), /servers\.json is damaged/);
  const newer = (await page({ corrupt: true, newer: true })).say();
  assert.match(newer, /servers\.json was written by a newer CuliBox/);
  assert.doesNotMatch(newer, /delete|damaged/i);
  const p = await page();
  p.fail["GET /api/servers"] = new Error("down");
  p.box.loadServersPage();
  await flush();
  assert.match(p.say(), /Could not load your servers\. Try again\./);
  assert.doesNotMatch(p.say(), /No other server yet/);
  p.fail = {};
  await p.press("Retry");
  assert.match(p.say(), /No other server yet/);
});

test("the page is wired: tab after Device tokens, its panel, a footer with only Done, the head, the hooks", () => {
  const html = read("index.html"), shell = read("shell.js");
  const tab = html.indexOf('data-tab="servers-page"');
  assert.ok(tab > html.indexOf('data-tab="tokens"') && tab < html.indexOf('data-tab="accounts"'));
  assert.match(html, /<div class="dbd pad" id="servers-page" role="tabpanel" hidden>\s*<div class="set-head"><\/div>\s*<div id="srv-body"><\/div>\s*<\/div>/);
  const foot = /<div class="dft" id="foot-servers-page" hidden>([\s\S]*?)<\/div>/.exec(html)[1];
  assert.deepStrictEqual([...foot.matchAll(/<button[^>]*>([^<]*)</g)].map((m) => m[1]), ["Done"]);
  assert.deepStrictEqual(settingsHeadSpec("servers-page", {}), {
    title: "Servers",
    desc: "Other CuliBox machines you work on. They show in the sidebar with what needs you.",
    action: { id: "set-act-servers-page", label: "Add server" },
  });
  assert.match(read("settingshead.js"), /"set-act-servers-page": \(\) => serversPageAdd\(\)/);
  assert.match(shell, /name === "servers-page" && typeof loadServersPage === "function"\) loadServersPage\(\)/);
  assert.match(shell, /name !== "servers-page" && typeof serversPageLeave === "function"\) serversPageLeave\(\)/);
  assert.match(shell, /d\.id === "settings-modal" && typeof serversPageLeave === "function"\) serversPageLeave\(\)/);
  assert.doesNotMatch(read("app.css"), /data-tab="servers-page"\] \{ display: none/, "the phone shows this tab");
});

test("the phone has its own Add server button, the desktop only the head's", async () => {
  const p = await page();
  const b = p.$(".sp-add");
  assert.strictEqual(b.textContent, "Add server");
  b.click();
  await flush();
  assert.ok(p.$(".sp-link"));
  assert.match(read("desktop.css"), /#servers-page \.sp-add \{ display: none; \}/);
});

test("Copy link: the link signs one browser in, with a new code at each press, and says so", async () => {
  const p = await page();
  await p.press("Copy link");
  await p.press("Copy link");
  assert.deepStrictEqual(p.copied, [1, 2].map((n) => `https://home-pc.example.com/#server=${MADE}&login=${CODE(n)}`));
  assert.strictEqual(p.posts("/api/status-links").length, 1);
  assert.strictEqual(p.$(".sp-said-box").textContent, "Copied. Paste it on the other machine, under Add server.For 10 minutes it also signs in one browser here, so don't share it.");
  assert.match(p.say(), /For 10 minutes after Copy link, the link also signs in one browser here, once\./, "and the page says it before the press");
  p.copyOK = false;
  await p.press("Copy link");
  assert.strictEqual(p.$(".sp-hand").value, `https://home-pc.example.com/#server=${MADE}&login=${CODE(3)}`);
  assert.match(p.$(".sp-said-box").textContent, /so don't share it\.$/);
});

test("Copy link pressed twice at once makes one code: a second would end the one in the clipboard", async () => {
  const p = await page();
  p.hold = { POST: [] };
  p.btn("Copy link").click();
  p.btn("Copy link").click();
  await flush();
  while (p.hold.POST.length) { p.hold.POST.shift()(); await flush(); }
  assert.strictEqual(p.posts("/api/login-codes").length, 1);
  assert.strictEqual(p.copied.length, 1);
  p.hold = null;
  await p.press("Copy link");
  assert.strictEqual(p.copied.length, 2, "and the button works again");
});

test("no code, no link: the reason shows, and the next press tries again", async () => {
  const p = await page();
  p.fail["POST /api/login-codes"] = p.refuse("failed", "Could not change the links.", 500);
  await p.press("Copy link");
  assert.deepStrictEqual(p.copied, []);
  assert.match(p.say(), /Could not change the links\./);
  p.fail = {};
  await p.press("Copy link");
  assert.strictEqual(p.copied.length, 1);
});

test("Add with a sign-in code: Open signs in; the code never goes to this CuliBox or onto the page", async () => {
  const p = await page();
  await p.add(LINK() + "&login=" + CODE());
  assert.strictEqual(p.err(), "");
  assert.deepStrictEqual(p.posts("/api/servers").map((c) => c[2]), [{ url: "https://prd.example.com:9443", key: KEY, name: "prd-3", color: "#b45309" }]);
  assert.deepStrictEqual(p.kept, [["n0", CODE()]]);
  const open = p.$(".sp-open");
  assert.strictEqual(open.textContent, "Open prd-3");
  assert.deepStrictEqual([p.aimed, open.href], [["n0"], "https://prd.example.com:9443/"]);
  assert.match(p.$(".sp-note-box").textContent, /^prd-3 is added\. Within 10 minutes of Copy link, your first click opens it signed in\./);
  assert.ok(!JSON.stringify(p.calls).includes("cbl_"), "not in any request");
  assert.ok(!p.asked.some((a) => JSON.stringify(a).includes("cbl_")), "nor in the question to the other machine");
  assert.ok(!p.say().includes("cbl_"));
});

test("Open goes when its ten minutes are over, by the timer or the next answer", async () => {
  for (const end of [(p) => p.late[0][0](), (p) => p.box.serversPageTick()]) {
    const p = await page();
    await p.add(LINK() + "&login=" + CODE());
    end(p);
    assert.ok(p.$(".sp-open"), "not while the code lives");
    assert.ok(p.late.length === 1 && p.late[0][1] >= 10 * 60e3);
    p.codeDead = true;
    end(p);
    assert.ok(p.$(".sp-open") === null);
    assert.strictEqual(p.$(".sp-note-box").textContent, "");
    p.box.serversPageLeave();
    p.late[0][0]();
  }
});

test("removing any link ends the sign-in code there, so the page stops saying the copied one works", async () => {
  const p = await page({ links: [{ id: "old", name: "link", created_at: NOW / 1000 - 86400 }] });
  await p.press("Copy link");
  assert.match(p.say(), /For 10 minutes it also signs in one browser here/);
  const first = p.$$("button").filter((b) => b.textContent === "Remove");
  const made = p.copied[0];
  const at = p.links.findIndex((l) => l.id === "old");
  first[at].focus(); first[at].click(); await flush();
  await p.press("Remove");
  assert.deepStrictEqual(p.links.map((l) => l.id), ["L2"], "the old one went");
  assert.doesNotMatch(p.say(), /Copied|For 10 minutes it also/);
  await p.press("Copy link");
  assert.strictEqual(p.copied[1].split("&login=")[0], made.split("&login=")[0], "its own link still stands: the same key, a new code");
});

test("leaving the page takes the copied link out of the copy hook, and only that", async () => {
  const p = await page();
  await p.press("Copy link");
  p.box.__lastCopied = p.copied[0];
  p.box.serversPageLeave();
  assert.strictEqual(p.box.__lastCopied, "");
  const q = await page();
  await q.press("Copy link");
  q.box.__lastCopied = "something else";
  q.box.serversPageLeave();
  assert.strictEqual(q.box.__lastCopied, "something else");
});

test("Add with a link that has no code: the row, and no Open", async () => {
  const p = await page();
  await p.add(LINK());
  assert.ok(p.$(".sp-open") === null);
  assert.deepStrictEqual(p.kept, []);
  assert.strictEqual(p.$(".sp-note-box").textContent, "");
});

test("a server that is in the list already: its new link still signs this browser in", async () => {
  const p = await page({ servers: [row("a", { label: "mine" })] });
  p.fail["POST /api/servers"] = p.refuse("duplicate", "already");
  await p.add("https://a.example.com/#server=" + KEY + "&login=" + CODE());
  assert.ok(p.$(".sp-form") === null, "the form is done");
  assert.deepStrictEqual(p.kept, [["a", CODE()]]);
  assert.match(p.$(".sp-note-box").textContent, /^mine is already in the list\. Within 10 minutes of Copy link, your first click opens it signed in\./);
  // Its old link was removed there: the row must be made anew, as before.
  const q = await page({ servers: [row("a")] });
  q.stateOf = () => ({ code: 401 });
  q.fail["POST /api/servers"] = q.refuse("duplicate", "already");
  await q.add("https://a.example.com/#server=" + KEY + "&login=" + CODE());
  assert.match(q.err(), /is already in the list\. Remove its row first/);
  assert.deepStrictEqual(q.kept, []);
});

test("Open follows the list: a new name is on the button, and a removed server takes it along", async () => {
  const p = await page();
  await p.add(LINK() + "&login=" + CODE());
  const open = p.$(".sp-open");
  await p.press("Rename");
  p.$(".sp-rename-in").value = "attic";
  await p.press("Save");
  assert.strictEqual(open.textContent, "Open attic");
  assert.match(p.$(".sp-note-box").textContent, /^attic is added\./);
  assert.ok(p.$(".sp-open") === open, "the same link, painted in place");
  await p.press("Remove");
  await p.press("Remove");
  assert.ok(p.$(".sp-open") === null);
  assert.strictEqual(p.$(".sp-note-box").textContent, "");
});
