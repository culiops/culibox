"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

// The phone's profile editor draws a narrow enum as a .seg. A seg has no empty
// state of its own, so without a "not set" segment a value once picked could
// never be cleared there (the built-in Model, 4 choices, hit this); the wider
// <select> branch has "(not set)". Five segments wrap on a 390px phone, so the
// seg takes at most 3 choices plus "not set". Pinned at the source level:
// app.js needs a DOM to run.
const APP = fs.readFileSync(path.join(__dirname, "..", "static", "app.js"), "utf8");

function body(src, name) {
  const m = new RegExp("(async )?function " + name + "\\s*\\(").exec(src);
  assert.ok(m, name + " not found");
  const open = src.indexOf("{", src.indexOf(")", m.index));
  let depth = 0;
  for (let i = open; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}" && --depth === 0) return src.slice(open, i + 1);
  }
  throw new Error("unbalanced braces in " + name);
}

test("a seg-drawn enum option in the profile editor offers a not-set segment", () => {
  const fn = body(APP, "renderPfOptions");
  const seg = fn.slice(fn.indexOf("buildSeg("), fn.indexOf("} else {", fn.indexOf("buildSeg(")));
  assert.match(seg, /value:\s*""\s*,\s*label:\s*"not set"/, "the seg branch needs a { value: \"\", label: \"not set\" } choice");
});

test("the seg is used for at most 3 choices, so with not set it stays one row", () => {
  assert.match(body(APP, "renderPfOptions"), /choices\.length > 0 && choices\.length <= 3\)/);
});

// Fix round 1: an empty or invalid typed model id holds Save. The check is the first thing saveProfile does after clearing its lines, so
// nothing (the keep question, the confirm, the PUT) runs past it, and it reads the editor's own controls.
test("saveProfile holds Save on a typed model id that is empty or invalid, before anything is sent", () => {
  const fn = body(APP, "saveProfile");
  const at = fn.indexOf('optCustomBlock($("pf-options"))');
  assert.ok(at > 0, "saveProfile asks optCustomBlock about #pf-options");
  assert.ok(at < fn.indexOf("cdSendProfile("), "before the PUT");
  assert.ok(at < fn.indexOf("askConfirm("), "before the containment question");
  assert.ok(at < fn.indexOf("pfKeepAsk("), "before the keep-websites question: a held Save raises nothing else");
});

test("the command field's re-render of the options carries the open Other... (renderPfOptions keepOpen), and loading a profile does not", () => {
  assert.match(APP, /\$\("pf-bin"\)\.addEventListener\("input", \(\) => \{\s*renderPfOptions\(readForm\(\)\.options, true\);/);
  assert.doesNotMatch(body(APP, "fillForm"), /renderPfOptions\([^)]*true/);
});
