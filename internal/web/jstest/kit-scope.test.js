// kit.css is the shared kit (palette, type, the @font-face sets and the
// primitives) that desktop and phone both load. It carries NO width media:
// a width query in it would silently make a rule desktop-only or phone-only.
// Load order is app -> kit -> phone -> desktop; index.html and login.html pin
// the part of it that exists today.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const stripComments = (s) => s.replace(/\/\*[\s\S]*?\*\//g, "");
const count = (s, needle) => s.split(needle).length - 1;

test("kit.css has no width @media", () => {
  const kit = stripComments(read("kit.css"));
  assert.doesNotMatch(kit, /@media[^{]*\b(min|max)-width/);
});

test("kit.css holds the kit", () => {
  const kit = read("kit.css");
  const css = stripComments(kit);
  assert.equal(count(css, "@font-face"), 4, "Inter + three JetBrains Mono subsets");
  assert.equal(count(css, 'font-family: "Inter"'), 1);
  assert.equal(count(css, 'font-family: "JetBrains Mono"'), 3);
  assert.equal(count(kit, "/* === kit primitives"), 1);
  assert.equal(count(kit, "/* === end kit primitives === */"), 1);
  assert.match(css, /:root\s*\{[^}]*--font-ui:/);
  assert.match(css, /:root\s*\{[^}]*--h-ctl:\s*28px/);
});

test("the kit moved out of desktop.css, it was not copied", () => {
  const desk = read("desktop.css");
  const css = stripComments(desk);
  assert.equal(count(css, "@font-face"), 0);
  assert.equal(count(desk, "=== kit primitives"), 0);
  assert.doesNotMatch(css, /:root\s*\{/);
});

test("index.html links app.css, kit.css, phone.css, desktop.css in that order", () => {
  const html = read("index.html");
  const at = ["/app.css", "/kit.css", "/phone.css", "/desktop.css"].map((h) => html.indexOf('href="' + h + '"'));
  at.forEach((i) => assert.ok(i >= 0, "all four stylesheets are linked"));
  assert.ok(at[0] < at[1] && at[1] < at[2] && at[2] < at[3], "order app, kit, phone, desktop: " + at);
});

test("login.html links kit.css after primitives.css and before desktop.css, and never app.css", () => {
  const html = read("login.html");
  const at = ["/primitives.css", "/kit.css", "/desktop.css"].map((h) => html.indexOf('href="' + h + '"'));
  at.forEach((i) => assert.ok(i >= 0, "all three stylesheets are linked"));
  assert.ok(at[0] < at[1] && at[1] < at[2], "order primitives, kit, desktop: " + at);
  assert.equal(html.indexOf("/app.css"), -1);
});
