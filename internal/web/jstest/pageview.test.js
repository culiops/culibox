"use strict";
// The Page view (pageview.js) on a fake document: when the frame is drawn, what a press in it says, which files are fetched for it.
// pageClean is a stand-in here (pageclean.test.js has the real one's decisions; the real DOMPurify and a hostile page are the browser check's).
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { EvNode } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const src = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const plain = (v) => JSON.parse(JSON.stringify(v));
const settle = async () => { for (let i = 0; i < 30; i++) await new Promise((r) => setImmediate(r)); };

function rig(page, o) {
  const log = { attrs: [], picks: [], links: [], fetched: [], timers: [], keys: [] };
  const doc = {};
  class El extends EvNode {
    setAttribute(k, v) { super.setAttribute(k, v); if (this.tag === "iframe") log.attrs.push(k); }
    set srcdoc(v) { log.attrs.push("srcdoc"); this.doc_ = v; }
    get srcdoc() { return this.doc_; }
    hasAttribute(k) { return k in this.attrs; }
    toggleAttribute(k, on) { if (on) this.attrs[k] = ""; else delete this.attrs[k]; }
    closest(sel) { for (let n = this; n; n = n.parent) if (n.is && n.is(sel)) return n; return null; }
  }
  doc.createElement = (t) => new El(t, doc);
  const files = (o && o.files) || {};
  const ctx = vm.createContext({
    console, Map, Set, Array, Object, Number, String, Promise, Math, AbortController, encodeURIComponent, decodeURIComponent,
    document: doc,
    DOMPurify: {},
    DOMParser: class { parseFromString() { return {}; } },
    KeyboardEvent: function (type, init) { return Object.assign({ type }, init); },
    setTimeout: (fn, ms) => { log.timers.push(fn); return log.timers.length; },
    PAGE_FRAME_SANDBOX: "allow-same-origin",
    pageLeftOutLine: (l) => (l.scripts || l.images || l.other ? "left:" + [l.scripts, l.images, l.other].join(",") : ""),
    pageClean: (text) => { if (text === "bad") throw new Error("no"); return Object.assign({ html: "<h>" + text, options: [], links: [], images: [], leftOut: { scripts: 0, images: 0, sheets: 0, other: 0 } }, page); },
    boxFileURL: (sid, p) => "/box/" + sid + p,
    fetch: async (url, init) => {
      log.fetched.push(url);
      const f = files[url];
      if (!f) return { ok: false, headers: { get: () => null }, blob: async () => { throw new Error("read"); } };
      return { ok: true, headers: { get: (k) => (/length/i.test(k) ? (f.nolen ? null : String(f.size)) : f.type) }, blob: async () => ({ type: f.type, size: f.size, id: url }) };
    },
    FileReader: class { readAsDataURL(b) { this.result = "data:" + b.type + ";base64," + b.id; setImmediate(() => this.onload()); } },
  });
  vm.runInContext(src("pageview.js"), ctx, { filename: "pageview.js" });
  ctx.__o = { path: "/p/m/options.html", box: (o && o.box) || "", onPick: (g, n) => log.picks.push([g, n]), onLink: (u) => log.links.push(u) };
  const view = vm.runInContext("new PageView(__o)", ctx);
  const frame = view.el.querySelector("iframe");
  // The browser loads the frame: a document of its own, holding `build`'s elements.
  const load = (build) => {
    const root = new EvNode("#document", doc);
    root.getElementById = (id) => root.querySelectorAll('[id="' + id + '"]')[0] || null;
    const win = { scrollY: 0, to: [], max: 1e9, scrollTo(a) { this.to.push(a); this.scrollY = Math.min(a.top, this.max); } };
    root.defaultView = win;
    const el = (tag, attrs, parent) => { const n = new El(tag, doc); for (const [k, v] of Object.entries(attrs || {})) n.setAttribute(k, v); (parent || root).appendChild(n); return n; };
    const made = build ? build(el) : null;
    frame.contentDocument = root;
    frame.contentWindow = win;
    frame.dispatchEvent({ type: "load" });
    return { root, win, made, click: (n) => { const e = { type: "click", bubbles: true, target: n }; n.dispatchEvent(e); return e; } };
  };
  return { ctx, view, frame, log, load, El };
}
const OPTS = [{ q: "", multi: false, names: ["A", "B"] }, { q: "Colour?", multi: true, names: ["Red"] }];

test("the frame's sandbox is the constant and is set before its text", () => {
  const r = rig();
  r.view.setText("x");
  assert.equal(r.frame.getAttribute("sandbox"), "allow-same-origin");
  assert.ok(r.log.attrs.indexOf("sandbox") >= 0 && r.log.attrs.indexOf("sandbox") < r.log.attrs.indexOf("srcdoc"));
  assert.equal(r.log.attrs.filter((a) => a === "sandbox").length, 1, "and never written again");
  assert.equal(r.frame.srcdoc, "<h>x");
});

test("source pins: one frame in the whole page, the constant for its sandbox, no blob: and no scripts", () => {
  const strip = (s) => s.replace(/\/\*[\s\S]*?\*\//g, "").replace(/^\s*\/\/.*$/gm, "").replace(/\s\/\/ .*$/gm, "");
  const code = strip(src("pageview.js"));
  assert.match(code, /setAttribute\("sandbox", PAGE_FRAME_SANDBOX\)/);
  assert.equal((code.match(/sandbox/g) || []).length, 1, "the attribute is written in one place");
  assert.doesNotMatch(code, /createObjectURL|blob:|allow-scripts|innerHTML|insertAdjacentHTML|document\.write/);
  const makers = fs.readdirSync(STATIC).filter((f) => f.endsWith(".js") && /createElement\(\s*["'`]iframe/i.test(strip(src(f))));
  assert.deepEqual(makers, ["pageview.js"]);
});

test("a press on an option says its question and name; a press on the page beside them says nothing", () => {
  const r = rig({ options: OPTS });
  r.view.setText("x");
  const f = r.load((el) => ({ a: el("div", { "data-cb-opt": "0:1" }), red: el("div", { "data-cb-opt": "1:0" }), bad: el("div", { "data-cb-opt": "7:0" }), other: el("p") }));
  const inner = new r.El("b", {});
  f.made.a.appendChild(inner);
  f.click(inner);
  r.log.timers.splice(0).forEach((t) => t());
  f.click(f.made.red);
  f.click(f.made.other);
  f.click(f.made.bad);
  assert.deepEqual(r.log.picks, [[0, "B"], [1, "Red"]]);
});

test("one press on a label around an input counts once: the browser reports it twice, in one go", () => {
  const r = rig({ options: OPTS });
  r.view.setText("x");
  const f = r.load((el) => { const l = el("label", { "data-cb-opt": "0:0" }); return { l, i: el("input", {}, l) }; });
  f.click(f.made.l);
  f.click(f.made.i);
  assert.deepEqual(r.log.picks, [[0, "A"]]);
  r.log.timers.splice(0).forEach((t) => t()); // the browser is done with that press
  f.click(f.made.i);
  assert.equal(r.log.picks.length, 2, "the next press is a press of its own");
});

test("a link is handed over with the address the page wrote; one that names a place in the page scrolls there", () => {
  const r = rig({ links: ["https://example.com/a", "#two", "#gone"] });
  r.view.setText("x");
  const f = r.load((el) => ({ out: el("a", { "data-cb-link": "0" }), two: el("a", { "data-cb-link": "1" }), gone: el("a", { "data-cb-link": "2" }), at: el("h2", { id: "two" }) }));
  f.made.at.rect = { top: 300 };
  f.win.scrollY = 50;
  const e = f.click(f.made.out);
  assert.equal(e.defaultPrevented, true);
  assert.deepEqual(r.log.links, ["https://example.com/a"]);
  f.click(f.made.two);
  assert.equal(f.win.scrollY, 350);
  f.click(f.made.gone);
  assert.equal(f.win.scrollY, 350);
  assert.equal(r.log.links.length, 1);
  f.made.out.dispatchEvent({ type: "keydown", key: "Enter", bubbles: true });
  assert.equal(r.log.links.length, 2, "Enter opens the link that has the keyboard");
});

test("an option that is itself a link is picked, and a real link inside an option opens", () => {
  const r = rig({ options: OPTS, links: ["#", "https://example.com/", "#x"] });
  r.view.setText("x");
  const f = r.load((el) => { const card = el("div", { "data-cb-opt": "0:1" }); return { self: el("a", { "data-cb-opt": "0:0", "data-cb-link": "0" }), out: el("a", { "data-cb-link": "1" }, card), jump: el("a", { "data-cb-link": "2" }, card) }; });
  const press = (n) => { f.click(n); r.log.timers.splice(0).forEach((t) => t()); };
  press(f.made.self);
  assert.deepEqual(r.log.picks, [[0, "A"]]);
  press(f.made.out);
  assert.deepEqual(r.log.links, ["https://example.com/"]);
  assert.equal(r.log.picks.length, 1);
  press(f.made.jump);
  assert.deepEqual(r.log.picks[1], [0, "B"]);
});

test("showPicks marks what is picked, also in a frame that loads after it", () => {
  const r = rig({ options: OPTS });
  r.view.setText("x");
  const build = (el) => ({ a: el("div", { "data-cb-opt": "0:0" }), b: el("div", { "data-cb-opt": "0:1" }), red: el("div", { "data-cb-opt": "1:0" }) });
  const on = (f) => ["a", "b", "red"].filter((k) => f.made[k].hasAttribute("data-cb-on"));
  r.view.showPicks({ groups: [{ on: ["B"] }, { on: ["Red"] }] });
  const f = r.load(build);
  assert.deepEqual(on(f), ["b", "red"]);
  r.view.showPicks({ groups: [{ on: ["A"] }, { on: [] }] });
  assert.deepEqual(on(f), ["a"]);
});

test("a small option is marked without the badge, which would cover its words", () => {
  const r = rig({ options: OPTS });
  r.view.setText("x");
  const f = r.load((el) => ({ a: el("div", { "data-cb-opt": "0:0" }), red: el("div", { "data-cb-opt": "1:0" }) }));
  f.made.a.rect = { width: 400, height: 200 };
  f.made.red.rect = { width: 90, height: 48 };
  r.view.showPicks({ groups: [{ on: ["A"] }, { on: ["Red"] }] });
  assert.equal(f.made.a.getAttribute("data-cb-on"), "");
  assert.equal(f.made.red.getAttribute("data-cb-on"), "small");
  assert.match(src("pageclean.js"), /\[data-cb-on=small\]::after\{content:none!important\}/);
});

test("marking measures every option before it writes to one", () => {
  // A size read after a write lays the page out again, once for each option: 2000 options of one name took 31 s (measured in Chromium).
  const v = rig({ options: [{ q: "", multi: false, names: ["A"] }] });
  v.view.setText("x");
  const order = [];
  v.load((el) => {
    for (let i = 0; i < 3; i++) {
      const n = el("i", { "data-cb-opt": "0:0" });
      const set = n.setAttribute.bind(n);
      n.getBoundingClientRect = () => { order.push("read"); return { width: 200, height: 80 }; };
      n.setAttribute = (k, val) => { order.push("write"); set(k, val); };
    }
    return {};
  });
  v.view.showPicks({ groups: [{ q: "", multi: false, names: ["A"], on: ["A"] }] });
  assert.deepEqual(order, ["read", "read", "read", "write", "write", "write"]);
});

test("a redraw and a frame put back in the page keep the place it was read at", () => {
  const r = rig();
  r.view.setText("one");
  let f = r.load();
  f.win.scrollY = 420;
  assert.equal(r.view.scroll, 420);
  r.view.setText("two");
  f.win.scrollY = 0; // the browser is loading the new text
  f = r.load();
  assert.equal(f.win.scrollY, 420);
  assert.equal(f.win.to[0].behavior, "instant", "the page's own smooth scrolling has no part in it");
  // Taken out of the page and put back: the browser loads the frame again, and before that shows an empty document.
  r.frame.contentDocument = { defaultView: { scrollY: 0 } };
  assert.equal(r.view.scroll, 420);
  f = r.load();
  assert.equal(f.win.scrollY, 420);
  r.view.scroll = 30;
  assert.equal(f.win.scrollY, 30);
});

test("a page still too short for the place grows into it as its images arrive, until the reader scrolls", () => {
  const r = rig();
  r.view.setText("one");
  r.view.scroll = 500;
  const build = (el) => el("img");
  let f = r.load(build);
  f.win.max = 200; r.view.scroll = 500;
  assert.equal(f.win.scrollY, 200);
  assert.equal(r.view.scroll, 500);
  f.win.max = 900;
  f.root.dispatchEvent({ type: "load" });
  assert.equal(f.win.scrollY, 500);
  f.win.scrollY = 90;
  f.root.dispatchEvent({ type: "scroll" });
  f.root.dispatchEvent({ type: "load" });
  assert.equal(f.win.scrollY, 90);
});

test("images beside the page are read through the file route and handed over as data:", async () => {
  const u = (p) => "/api/fs/read?path=" + encodeURIComponent(p);
  const r = rig({ images: ["shots/a%20b.png?v=2", "no.png", "notes.md"] },
    { files: { [u("/p/m/shots/a b.png")]: { type: "image/png", size: 10 }, [u("/p/m/notes.md")]: { type: "application/json", size: 5 } } });
  r.view.setText("x");
  const f = r.load((el) => [el("img", { "data-cb-img": "0" }), el("img", { "data-cb-img": "1" }), el("img", { "data-cb-img": "2" })]);
  await settle();
  assert.deepEqual(r.log.fetched, [u("/p/m/shots/a b.png"), u("/p/m/no.png"), u("/p/m/notes.md")]);
  assert.equal(f.made[0].getAttribute("src"), "data:image/png;base64," + u("/p/m/shots/a b.png"));
  assert.equal(f.made[1].getAttribute("src"), null);
  assert.equal(f.made[2].getAttribute("src"), null, "a file that is not an image is not shown as one");
  assert.equal(r.view.el.querySelector(".pg-left").textContent, "left:0,0,2");
  assert.equal(r.view.el.querySelector(".pg-left").hidden, false);
  const again = r.load((el) => [el("img", { "data-cb-img": "0" })]);
  assert.match(again.made[0].getAttribute("src"), /^data:image\/png/, "a frame that loads again gets them again");
  assert.equal(r.log.fetched.length, 3, "without asking twice");
});

test("a box file's images come through the box route", async () => {
  const r = rig({ images: ["a.png"] }, { box: "s9", files: { "/box/s9/p/m/a.png": { type: "image/png", size: 1 } } });
  r.view.setText("x");
  await settle();
  assert.deepEqual(r.log.fetched, ["/box/s9/p/m/a.png"]);
});

test("at most 40 files and 10 MB together; the rest is counted as left out", async () => {
  const u = (p) => "/api/fs/read?path=" + encodeURIComponent("/p/m/" + p);
  const names = Array.from({ length: 45 }, (_, i) => i + ".png");
  const files = Object.fromEntries(names.map((n) => [u(n), { type: "image/png", size: 10 }]));
  let r = rig({ images: [...names, "0.png"] }, { files });
  r.view.setText("x");
  await settle(); await settle(); await settle(); await settle(); await settle();
  assert.equal(r.log.fetched.length, 40);
  assert.equal(r.view.el.querySelector(".pg-left").textContent, "left:0,0,5");
  const MB = 1024 * 1024;
  r = rig({ images: ["a.png", "b.png", "c.png"] }, { files: { [u("a.png")]: { type: "image/png", size: 6 * MB }, [u("b.png")]: { type: "image/png", size: 5 * MB, nolen: true }, [u("c.png")]: { type: "image/png", size: 4 * MB } } });
  r.view.setText("x");
  const f = r.load((el) => [0, 1, 2].map((i) => el("img", { "data-cb-img": String(i) })));
  await settle();
  assert.deepEqual(f.made.map((n) => n.getAttribute("src") !== null), [true, false, true]);
});

test("one image in very many places is drawn in the first of them; the rest is counted as left out", () => {
  // The address is the whole image, and each <img> takes it again: about 1 ms for each MB (measured in Chromium).
  const r = rig({ images: ["a.png", "b.png"] });
  r.view.readImages = () => {};
  r.view.setText("x");
  const build = (el) => ({ all: Array.from({ length: 100 }, () => el("img", { "data-cb-img": "0" })), small: el("img", { "data-cb-img": "1" }) });
  const f = r.load(build);
  r.view.pics.set("a.png", "data:" + "A".repeat(1 << 20));
  r.view.drawImages();
  const drawn = (x) => x.made.all.filter((i) => i.getAttribute("src")).length;
  assert.equal(drawn(f), 63);
  r.view.pics.set("b.png", "data:b");
  r.view.drawImages();
  assert.equal(drawn(f), 63, "a second look adds none");
  assert.equal(f.made.small.getAttribute("src"), "data:b", "a small one still has room");
  assert.equal(r.view.left.textContent, "left:0,0,37");
  assert.equal(drawn(r.load(build)), 63, "a frame put back starts again");
  assert.equal(r.view.left.textContent, "left:0,0,37");
});

test("images of an older text do not reach a newer one", async () => {
  const u = "/api/fs/read?path=" + encodeURIComponent("/p/m/a.png");
  const r = rig({ images: ["a.png"] }, { files: { [u]: { type: "image/png", size: 1 } } });
  r.view.setText("one");
  r.view.setText("two");
  await settle();
  assert.equal(r.log.fetched.length, 2);
  r.view.dispose();
  r.view.dispose();
});

test("a page that cannot be cleaned is not drawn, and says where the file is", () => {
  const r = rig({ options: OPTS });
  r.view.setText("good");
  assert.deepEqual(plain(r.view.options), OPTS);
  r.view.setText("bad");
  assert.equal(r.frame.hidden, true);
  assert.equal(r.frame.srcdoc, "");
  assert.deepEqual(plain(r.view.options), []);
  assert.equal(r.view.el.querySelector(".viewer-msg").textContent, "The page could not be drawn. Source shows the file.");
  r.view.setText("good");
  assert.equal(r.frame.hidden, false);
  assert.equal(r.view.el.querySelector(".viewer-msg").hidden, true);
});

test("a shortcut pressed in the page reaches CuliBox; plain typing does not", () => {
  const r = rig();
  r.view.setText("x");
  const f = r.load((el) => el("p"));
  r.view.el.addEventListener("keydown", (e) => { r.log.keys.push(e.code); if (e.code === "KeyS") e.preventDefault(); });
  const key = (o) => { const e = Object.assign({ type: "keydown", bubbles: true }, o); f.made.dispatchEvent(e); return e; };
  assert.equal(key({ key: "s", code: "KeyS", ctrlKey: true }).defaultPrevented, true);
  assert.equal(key({ key: "c", code: "KeyC", ctrlKey: true }).defaultPrevented, false);
  key({ key: "x", code: "KeyX" });
  key({ key: "Escape", code: "Escape" });
  assert.deepEqual(r.log.keys, ["KeyS", "KeyC", "Escape"]);
});
