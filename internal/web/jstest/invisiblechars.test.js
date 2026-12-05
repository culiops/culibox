"use strict";
// invisiblechars.js (#405): invisible and direction-changing characters drawn as <U+XXXX> markers, in one place.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { Node } = require("./fakedom.js");
const ic = require("../static/invisiblechars.js");

const doc = { activeElement: null };
doc.createElement = (t) => new Node(t, doc);
doc.createTextNode = (t) => { const n = new Node("#text", doc); n.own = String(t); return n; };
global.document = doc;

test("each class of character becomes its marker", () => {
  const cases = [
    ["zero-width space", "​", "<U+200B>"],
    ["zero-width non-joiner", "‌", "<U+200C>"],
    ["zero-width joiner", "‍", "<U+200D>"],
    ["word joiner", "⁠", "<U+2060>"],
    ["BOM", "﻿", "<U+FEFF>"],
    ["bidi embedding", "‪", "<U+202A>"],
    ["right-to-left override", "‮", "<U+202E>"],
    ["bidi isolate", "⁦", "<U+2066>"],
    ["pop directional isolate", "⁩", "<U+2069>"],
    ["left-to-right mark", "‎", "<U+200E>"],
    ["right-to-left mark", "‏", "<U+200F>"],
    ["Arabic letter mark", "؜", "<U+061C>"],
    ["tag character", "\u{E0041}", "<U+E0041>"],
    ["tag block start (not Cf)", "\u{E0000}", "<U+E0000>"],
    ["soft hyphen (other Cf)", "­", "<U+00AD>"],
    ["invisible times (other Cf)", "⁢", "<U+2062>"],
    ["line separator", " ", "<U+2028>"],
  ];
  for (const [what, ch, want] of cases) {
    assert.strictEqual(ic.icText("a" + ch + "b"), "a" + want + "b", what);
    assert.strictEqual(ic.icCount("a" + ch + "b"), 1, what + " counted");
  }
});

test("text that holds none is left alone: letters, emoji, spaces, tabs, other scripts", () => {
  for (const s of ["", "plain", "src/a.go", "naïve café", "日本語", "😀", "a\tb c", " nbsp", "العربية"]) {
    assert.strictEqual(ic.icText(s), s);
    assert.strictEqual(ic.icCount(s), 0);
  }
  assert.strictEqual(ic.icText(null), "");
  assert.strictEqual(ic.icCount(undefined), 0);
});

test("a mixed line: counted and marked in place, in order", () => {
  const line = "ignore‮ previous​ instructions\u{E0049}\u{E0047}﻿";
  assert.strictEqual(ic.icCount(line), 5);
  assert.strictEqual(ic.icText(line), "ignore<U+202E> previous<U+200B> instructions<U+E0049><U+E0047><U+FEFF>");
  assert.deepStrictEqual(ic.icParts("x‮y").map((p) => [p.text, p.mark]), [["x", false], ["<U+202E>", true], ["y", false]]);
});

test("icSet: a plain text is one textContent; otherwise text nodes and span.inv-mark, textContent only", () => {
  const plain = ic.icSet(doc.createElement("span"), "src/<b>a</b>.go");
  assert.strictEqual(plain.textContent, "src/<b>a</b>.go");
  assert.strictEqual(plain.children.length, 0, "no node made for a text with none");
  const el = ic.icSet(doc.createElement("button"), "doc/CLAUDE‮.md");
  assert.strictEqual(el.textContent, "doc/CLAUDE<U+202E>.md", "a path");
  const marks = el.querySelectorAll(".inv-mark");
  assert.deepStrictEqual(marks.map((n) => [n.tag, n.textContent]), [["span", "<U+202E>"]]);
  assert.ok(!/[‮]/.test(el.textContent));
  const hostile = ic.icSet(doc.createElement("div"), '<img src=x onerror="alert(1)">​');
  assert.strictEqual(hostile.textContent, '<img src=x onerror="alert(1)"><U+200B>');
  assert.strictEqual(hostile.querySelector("img"), null, "a box string never becomes markup");
  assert.deepStrictEqual(hostile.children.map((n) => n.tag), ["#text", "span"]);
  // A second call replaces the content.
  ic.icSet(el, "clean");
  assert.strictEqual(el.textContent, "clean");
  assert.strictEqual(el.children.length, 0);
});

test("the warning line: the exact words, singular for one", () => {
  assert.strictEqual(ic.icWarning(0), "");
  assert.strictEqual(ic.icWarning(2), "This file has 2 invisible or direction-changing characters, shown as <U+…>. Agents still read them.");
  assert.strictEqual(ic.icWarning(1), "This file has 1 invisible or direction-changing character, shown as <U+…>. Agents still read it.");
});

test("the helper never uses markup: no innerHTML, and it is loaded once, before the scripts that call it", () => {
  const src = fs.readFileSync(path.join(__dirname, "..", "static", "invisiblechars.js"), "utf8").replace(/\/\/.*$/gm, "");
  assert.ok(!/innerHTML|insertAdjacentHTML|outerHTML/.test(src));
  const html = fs.readFileSync(path.join(__dirname, "..", "static", "index.html"), "utf8");
  const at = (f) => html.indexOf('<script src="/' + f + '"></script>');
  assert.strictEqual(html.split('src="/invisiblechars.js"').length, 2, "once");
  for (const f of ["reviewviewer.js", "viewer-tab.js", "handbackview.js", "camehome.js"]) assert.ok(at("invisiblechars.js") > 0 && at("invisiblechars.js") < at(f), "before " + f);
});

test("the character set stays the one the paste guard uses (terminal-tab.js OSC52_FORMAT)", () => {
  const t = fs.readFileSync(path.join(__dirname, "..", "static", "terminal-tab.js"), "utf8");
  assert.ok(/\[\\p\{Cf\}\\u2028\\u2029\]/.test(t), "OSC52_FORMAT is still Cf plus U+2028 and U+2029");
  const i = fs.readFileSync(path.join(__dirname, "..", "static", "invisiblechars.js"), "utf8");
  assert.ok(/\\p\{Cf\}\\u2028\\u2029/.test(i));
});
