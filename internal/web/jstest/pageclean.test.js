"use strict";
// pageclean.js: an agent's HTML page in, what the script-free frame may hold out. DOMPurify and DOMParser need a DOM that node does
// not have, so what is tested here is every decision the walk takes (they are functions of strings) and the wiring round DOMPurify.
// The real thing was run in Chromium on a hostile file with a second listener that logs every connection.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const P = require("../static/pageclean.js");

const src = fs.readFileSync(path.join(__dirname, "..", "static", "pageclean.js"), "utf8").replace(/^\s*\/\/.*$/gm, "");

test("the frame's sandbox and policy are exactly these", () => {
  assert.equal(P.PAGE_FRAME_SANDBOX, "allow-same-origin");
  assert.equal(P.PAGE_CSP, "default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; form-action 'none'; base-uri 'none'");
});

test("the CSS is taken out whole, whatever it holds", () => {
  assert.deepEqual(P.pageCssOut("a<style>x{content:'<b'}</style>b"), { text: 'a<style data-cb-css="0"></style>b', css: ["x{content:'<b'}"] });
  const two = P.pageCssOut("<STYLE media=\"print\">p{}</STYLE ><style>/* the <header> */q{}</style>");
  assert.deepEqual(two.css, ["p{}", "/* the <header> */q{}"]);
  assert.equal(two.text, '<style data-cb-css="0" media="print"></style><style data-cb-css="1"></style>');
});

test("a <style> that is not a tag is left alone: in a script, a comment, a title, a longer name", () => {
  for (const s of ['<script>var a = "<style>";</script><p>kept</p>', "<!-- <style> --><p>kept</p>", "<title>the <style> tag</title><p>kept</p>",
    "<textarea><style></textarea><p>kept</p>", "<stylesheet>x</stylesheet><p>kept</p>"]) {
    assert.deepEqual(P.pageCssOut(s), { text: s, css: [] }, s);
  }
  const mixed = P.pageCssOut('<script>"<style>"</script><p>kept</p><style>p{}</style>');
  assert.deepEqual(mixed.css, ["p{}"]);
  assert.ok(mixed.text.includes("<p>kept</p>"));
});

test("a style that never closes runs to the end, as in a browser, and a tag that never closes is text", () => {
  assert.deepEqual(P.pageCssOut("a<style>p{}"), { text: 'a<style data-cb-css="0"></style>', css: ["p{}"] });
  assert.deepEqual(P.pageCssOut("a<style "), { text: "a<style ", css: [] });
});

test("taking the CSS out of a hostile 2 MiB file stays fast", () => {
  for (const unit of ["<style ", "<style>", "<!--", "<script", "</style", "<style></style>"]) {
    const t0 = process.hrtime.bigint();
    P.pageCssOut(unit.repeat(Math.floor((2 << 20) / unit.length)));
    const ms = Number(process.hrtime.bigint() - t0) / 1e6;
    assert.ok(ms < 3000, unit + " took " + ms + " ms");
  }
});

test("the CSS goes back with nothing in it that HTML could read as a tag", () => {
  assert.equal(P.pageCssIn("a{content:'</style>'}b{content:'</STYLE '}"), "a{content:'<\\/style>'}b{content:'<\\/STYLE '}");
  assert.equal(P.pageCssIn("a{background:url(\"data:image/svg+xml,<svg xmlns='x'></svg>\")}"), "a{background:url(\"data:image/svg+xml,\\3c svg xmlns='x'><\\/svg>\")}");
  assert.ok(!/<[a-z\/!?]/i.test(P.pageCssIn("/* <header> <!-- <?x </style */")));
  assert.equal(P.pageCssIn("@media (400px <= width){}"), "@media (400px <= width){}", "a range query is not a tag");
  assert.equal(P.pageCssIn("\n<!--\np{}\n-->"), "\n\np{}\n-->", "the old way to hide CSS keeps its first rule");
});

test("a name is one printable line of at most 80 characters", () => {
  assert.equal(P.pageName("  a\n\u001b[2J\"b\"  "), "a [2J'b'");
  assert.equal(P.pageName("x\u202egnp\u200b y\u2028z"), "xgnp y z");
  assert.equal(P.pageName("é".repeat(5000)).length, 80);
  assert.equal([...P.pageName("😀".repeat(100))].length, 80, "never half of a character");
  assert.equal(P.pageName(" \n\t "), "");
  assert.equal(P.pageName(null), "");
});

test("the line says what was left out, and nothing when nothing was", () => {
  const line = (o) => P.pageLeftOutLine(Object.assign({ scripts: 0, images: 0, sheets: 0, other: 0 }, o));
  assert.equal(line({}), "");
  assert.equal(P.pageLeftOutLine({ scripts: 1, images: 2, other: 0 }), "Scripts and 2 remote images were left out.");
  assert.equal(line({ scripts: 3 }), "Scripts were left out.");
  assert.equal(line({ images: 1 }), "1 remote image was left out.");
  assert.equal(line({ sheets: 1 }), "1 style sheet was left out.");
  assert.equal(line({ sheets: 2, other: 1 }), "2 style sheets and 1 other file were left out.");
  assert.equal(line({ scripts: 1, images: 1, sheets: 1, other: 2 }), "Scripts, 1 remote image, 1 style sheet and 2 other files were left out.");
});

test("an address in the page: links are set aside, images from the folder are fetched for it, the rest goes", () => {
  const act = (tag, attr, v) => P.pageAttr(tag, attr, v);
  assert.deepEqual(act("a", "href", "https://x.example/"), { act: "link" });
  assert.deepEqual(act("a", "xlink:href", "#part"), { act: "link" });
  assert.deepEqual(act("area", "href", "x"), { act: "link" });
  assert.deepEqual(act("a", "href", " "), { act: "drop" });
  assert.deepEqual(act("img", "src", "shots/a b.png"), { act: "image" });
  assert.deepEqual(act("img", "src", "../a.png?v=2#x"), { act: "image" });
  assert.deepEqual(act("img", "src", "data:image/png;base64,AA=="), { act: "keep" });
  assert.deepEqual(act("img", "src", "DATA:image/svg+xml,%3Csvg/%3E"), { act: "keep" });
  for (const v of ["https://x.example/a.png", "//x.example/a.png", "/api/fs/read?path=x", "/\\x", "\\\\x\\a.png", "java\nscript:1", "blob:http://h/1", "data:text/html,x", "file:///a.png", "ht\ttps://x", "a\u0001b.png"]) {
    assert.deepEqual(act("img", "src", v), { act: "drop", left: "images" }, JSON.stringify(v));
  }
  assert.deepEqual(act("image", "href", "https://x.example/a.png"), { act: "drop", left: "images" });
  assert.deepEqual(act("use", "href", "#icon"), { act: "keep" });
  assert.deepEqual(act("lineargradient", "xlink:href", " #g"), { act: "keep" });
  assert.deepEqual(act("use", "href", "sprite.svg#icon"), { act: "drop", left: "other" });
  for (const t of ["video", "audio", "source", "track", "input", "iframe", "embed", "frame"]) assert.deepEqual(act(t, "src", "a.mp4"), { act: "drop", left: "other" }, t);
  for (const a of ["srcset", "ping", "background", "poster", "action", "formaction", "data", "autofocus", "target", "data-cb-link", "data-cb-img", "data-cb-opt", "data-cb-on"]) assert.equal(act("div", a, "x").act, "drop", a);
  for (const a of ["class", "id", "style", "data-choice", "alt", "for", "checked"]) assert.deepEqual(act("div", a, "x"), { act: "keep" }, a);
});

test("what the page's CSS asks for from outside is counted", () => {
  assert.deepEqual(P.pageCssLeft("@import 'a.css';@IMPORT url(//x/y);b{background:url( 'http://x/a.png')}c{mask:url(#m)}d{background:url(data:image/png;base64,A)}e{src:url(f.woff2)}"), { sheets: 2, other: 2 });
  assert.deepEqual(P.pageCssLeft("p{color:red}"), { sheets: 0, other: 0 });
});

test("DOMPurify gets the whole document with the settings below, and its safety check stays on", () => {
  assert.deepEqual([...P.PAGE_PURIFY.FORBID_TAGS].sort(), ["base", "embed", "form", "frame", "iframe", "link", "meta", "noscript", "object", "script", "template"]);
  assert.equal(P.PAGE_PURIFY.WHOLE_DOCUMENT, true);
  assert.ok(!("SAFE_FOR_XML" in P.PAGE_PURIFY) && !/SAFE_FOR_XML/.test(src));
  assert.ok(Object.isFrozen(P.PAGE_PURIFY) && Object.isFrozen(P.PAGE_PURIFY.FORBID_TAGS));
  assert.match(src, /opts\.purify\.sanitize\(cut\.text, Object\.assign\(\{\}, PAGE_PURIFY\)\)/);
  assert.ok(src.indexOf(".sanitize(") > 0 && src.indexOf(".sanitize(") < src.indexOf("pageCssBack(doc, cut.css)"), "the CSS goes back after the cleaning");
});

test("ids that are also names of the document's own (before, title, links) stay: a page's CSS-only tabs hang on them", () => {
  assert.equal(P.PAGE_PURIFY.SANITIZE_DOM, false);
  for (const tag of ["input", "div", "label", "a"]) assert.deepEqual(P.pageAttr(tag, "id", "before"), { act: "keep" }, tag);
  assert.deepEqual(P.pageAttr("input", "name", "title"), { act: "keep" }, "radio buttons are a group by their name");
  // A name on an image is the one left that could stand in for a property of the frame's document (document.body), which CuliBox reads.
  assert.deepEqual(P.pageAttr("img", "name", "body"), { act: "drop" });
  for (const t of ["form", "embed", "object", "iframe"]) assert.ok(P.PAGE_PURIFY.FORBID_TAGS.includes(t), t + " has a name on the document too");
});

test("an icon drawn once and used again (<use href=\"#icon\">) is kept", () => {
  assert.ok(P.PAGE_PURIFY.ADD_TAGS.includes("use"));
});

test("a letter that gets longer in lower case moves no cut", () => {
  assert.deepEqual(P.pageCssOut("<h1>\u0130stanbul \u0130zmir</h1><STYLE>p{}</STYLE><p>kept</p>"),
    { text: '<h1>\u0130stanbul \u0130zmir</h1><STYLE data-cb-css="0"></style><p>kept</p>'.replace("<STYLE ", "<style "), css: ["p{}"] });
});

// A document for pageUses: tree is [tag, attributes, ...children]. outerHTML is as long as what it stands for.
function useDoc(...tree) {
  const all = [];
  const make = ([tag, attrs, ...kids], parentElement) => {
    const el = { localName: tag, id: attrs.id || "", parentElement, attributes: Object.keys(attrs).map((name) => ({ name, value: attrs[name] })) };
    el.removeAttributeNode = (x) => { el.attributes = el.attributes.filter((y) => y !== x); };
    all.push(el);
    el.outerHTML = "<" + tag + JSON.stringify(attrs) + ">" + kids.map((k) => (typeof k === "string" ? k : make(k, el).outerHTML)).join("");
    return el;
  };
  tree.forEach((t) => make(t, null));
  return {
    querySelectorAll: (q) => all.filter((e) => e.localName === q), getElementById: (id) => (id ? all.find((e) => e.id === id) || null : null),
    left: () => all.filter((e) => e.localName === "use").map((e) => e.attributes.some((x) => /href$/.test(x.name))),
  };
}
const usesLeft = (...tree) => { const d = useDoc(...tree); P.pageUses(d); return d.left(); };
const use = (to, more) => ["use", Object.assign({ href: "#" + to }, more)];

test("an icon drawn once is used as often as the page likes", () => {
  assert.deepEqual(usesLeft(["symbol", { id: "i" }, ["path", { d: "M0 0" }]], use("i"), ["g", { id: "page" }, use("i"), ["use", { "xlink:href": " #i" }]]), [true, true, true]);
});

test("<use> cannot multiply: what is used itself holds none, and is none", () => {
  // Ten levels of ten uses each are a few hundred bytes and ten thousand million copies: measured, the tab stopped.
  assert.deepEqual(usesLeft(["g", { id: "a" }, ["rect", {}]], ["g", { id: "b" }, use("a")], use("b")), [false, true], "the use inside #b, which is used");
  assert.deepEqual(usesLeft(["g", { id: "a" }, ["rect", {}]], use("a", { id: "u" }), use("u")), [false, true], "the use that is #u, which is used");
  assert.deepEqual(usesLeft(["g", { id: "a" }, use("a")]), [false], "a drawing that uses itself");
});

test("<use> has one limit for all it copies, long words and long lines too", () => {
  assert.deepEqual(usesLeft(["text", { id: "t" }, "x".repeat(P.PAGE_USE_COPIES * 0.6)], use("t"), use("t")), [true, false]);
  assert.deepEqual(usesLeft(["path", { id: "p", d: "M".repeat(P.PAGE_USE_COPIES * 0.6) }], use("p"), use("p")), [true, false]);
});

test("CuliBox's own number comes before the page's, for a browser keeps the first of two", () => {
  assert.equal(P.pageCssOut("<style data-cb-css=0>p{}</style>").text, '<style data-cb-css="0" data-cb-css=0></style>');
  assert.equal(P.pageCssOut("<style/media=print>p{}</style>").text, '<style data-cb-css="0"/media=print></style>');
});

test("each piece of CSS goes back once, whatever numbers the page writes", () => {
  // 100 tags with the number of one 200 KB piece made 20 MB of it (measured): a 2 MiB file could stop CuliBox's own tab.
  const tag = (n) => ({ n, textContent: "page's own", getAttribute() { return this.n; }, removeAttribute() { this.n = null; } });
  const tags = ["0", "0", "1", "0", "7", "x", null].map(tag);
  P.pageCssBack({ querySelectorAll: () => tags }, ["a{}", "b{}"]);
  assert.deepEqual(tags.map((t) => t.textContent), ["a{}", "", "b{}", "", "", "", ""]);
  assert.ok(tags.every((t) => t.n === null));
});

test("a question is read once, however many options name it", () => {
  // Read for each option, a 1 MB question over 61,000 options of one name held the tab for half an hour and more (measured, multiplied out).
  let reads = 0;
  const el = (attrs, up) => ({
    localName: "div", attributes: [], hasAttribute: (k) => k in attrs, setAttribute() {},
    getAttribute(k) { if (k === "data-question") reads++; return k in attrs ? attrs[k] : null; },
    closest(sel) { return sel === "[data-question]" ? (up || null) : null; },
  });
  const q = el({ "data-question": "Layout" }), blank = el({ "data-question": " " });
  const all = [q, ...Array.from({ length: 500 }, () => el({ "data-choice": "A" }, q)), el({ "data-choice": "B" }, q), blank, el({ "data-choice": "C" }, blank), el({ "data-choice": "D" })];
  const got = P.pageWalk({ querySelectorAll: () => all });
  assert.deepEqual(got.options, [{ q: "Layout", multi: false, names: ["A", "B"] }, { q: "", multi: false, names: ["C", "D"] }]);
  assert.equal(reads, 2, "once for each question");
});

test("the browser does not move the page when an image arrives above the place it is read at", () => {
  // Chromium's scroll anchoring moves it, which PageView takes for the reader's own scroll: every rewrite of the file moved the page down.
  assert.match(fs.readFileSync(path.join(__dirname, "../static/pageclean.js"), "utf8"), /const PAGE_OWN_CSS = "html\{overflow-anchor:none!important\}/);
});

test("a <use> of nothing loses its address and stops nothing", () => {
  assert.deepEqual(usesLeft(["symbol", { id: "i" }, ["path", { d: "M0 0" }]], use("i"), use(""), use("i")), [true, false, true], "the good ones beside it");
  assert.deepEqual(usesLeft(["div", { id: "" }], use(""), use("gone"), ["g", { id: "a%62" }], use("a%62")), [false, false, false]);
});

test("a long run of spaces does not hold the page: a tag's, an address's", () => {
  const gap = " ".repeat(2 << 20);
  for (const [what, run] of [["<style", () => P.pageCssOut("<style" + gap + "x></style>")], ["src", () => P.pageAttr("img", "src", "a" + gap + "b")],
    ["href", () => P.pageAttr("use", "href", "a" + gap + "b")], ["css", () => P.pageCssIn(gap + "x")], ["name", () => P.pageName("a" + gap + "b")]]) {
    const t0 = process.hrtime.bigint();
    run();
    const ms = Number(process.hrtime.bigint() - t0) / 1e6;
    assert.ok(ms < 3000, what + " took " + ms + " ms");
  }
  assert.deepEqual(P.pageCssOut("<style media=print  /  >p{}</style>").text, '<style data-cb-css="0" media=print></style>');
});
