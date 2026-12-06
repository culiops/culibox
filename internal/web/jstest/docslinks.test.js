"use strict";
// Links to the public docs, pinned to the running version (DC24, batch C task 14).
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const { docsRef, docsUrl, DOCS_REPO_URL } = require("../static/docslinks.js");

const STATIC = path.join(__dirname, "..", "static");
const HTML = fs.readFileSync(path.join(STATIC, "index.html"), "utf8");
const APPCSS = fs.readFileSync(path.join(STATIC, "app.css"), "utf8");
const DESKCSS = fs.readFileSync(path.join(STATIC, "desktop.css"), "utf8");

test("docs links pin to a release tag and use main otherwise", () => {
  assert.strictEqual(DOCS_REPO_URL, "https://github.com/culiops/culibox");
  for (const [v, ref] of [["v0.40.0", "v0.40.0"], ["v0.40.0-3-gabc1234", "main"], ["v0.40.0-dirty", "main"], ["abc1234", "main"], ["", "main"], [undefined, "main"],
    [null, "main"], [{}, "main"], ["v1.2", "main"], ["v1.2.3/../x", "main"], ["v1.2.3\n", "main"], ["V1.2.3", "main"], ["1.2.3", "main"]])
    assert.strictEqual(docsRef(v), ref, String(v));
  assert.strictEqual(docsUrl("docs/SECURITY.md", "v0.40.0"), "https://github.com/culiops/culibox/blob/v0.40.0/docs/SECURITY.md");
  assert.strictEqual(docsUrl("docs/", ""), "https://github.com/culiops/culibox/tree/main/docs");
  assert.strictEqual(docsUrl("docs/CLONE-MODE.md#starting-a-clone-over", "v1.2.3"), "https://github.com/culiops/culibox/blob/v1.2.3/docs/CLONE-MODE.md#starting-a-clone-over");
  assert.strictEqual(docsUrl("README.md", "v0.40.0-dirty"), "https://github.com/culiops/culibox/blob/main/README.md");
});

// The page's globals around docslinks.js: a fake document that knows its links, as the browser does.
function page() {
  const doc = { };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const root = new Node("body", doc);
  doc.querySelectorAll = (sel) => root.querySelectorAll(sel);
  const ctx = vm.createContext({ document: doc, console });
  vm.runInContext(fs.readFileSync(path.join(STATIC, "docslinks.js"), "utf8"), ctx);
  return { ctx, root, run: (c) => vm.runInContext(c, ctx) };
}

test("every docs link opens a new tab without an opener, and its text is text", () => {
  const { run } = page();
  const a = run('docsLinkEl("How <b>containment</b> works", "docs/SECURITY.md")');
  assert.strictEqual(a.tag, "a");
  assert.strictEqual(a.target, "_blank");
  assert.strictEqual(a.rel, "noopener noreferrer");
  assert.strictEqual(a.href, "https://github.com/culiops/culibox/blob/main/docs/SECURITY.md");
  assert.strictEqual(a.textContent, "How <b>containment</b> works");
  assert.deepStrictEqual(a.className.split(/\s+/), ["link", "docs-link"]);
});

test("docsSetVersion: links already drawn follow the version, and a bad version is main", () => {
  const { ctx, root, run } = page();
  const a = run('docsLinkEl("Docs", "docs/")');
  root.append(a);
  run('docsSetVersion("v0.40.0")');
  assert.strictEqual(a.href, "https://github.com/culiops/culibox/tree/v0.40.0/docs");
  assert.strictEqual(run('docsLinkEl("x", "README.md")').href, "https://github.com/culiops/culibox/blob/v0.40.0/README.md");
  run('docsSetVersion("v0.40.0-dirty")');
  assert.strictEqual(a.href, "https://github.com/culiops/culibox/tree/main/docs");
  run("docsSetVersion(undefined)");
  assert.strictEqual(a.href, "https://github.com/culiops/culibox/tree/main/docs");
  assert.strictEqual(ctx.docsVersion, undefined, "the version lives in the script's lexical scope only");
});

test("index.html: Docs in the sidebar footer and About, both hidden on the phone by their own rule", () => {
  assert.ok(HTML.includes('id="side-docs" class="docs-link" target="_blank" rel="noopener noreferrer"'));
  assert.ok(HTML.includes('id="about-docs"'));
  assert.ok(/<a id="side-docs"[^>]*data-docs-path="docs\/"/.test(HTML));
  assert.ok(/<a id="about-docs"[^>]*data-docs-path="docs\/"[^>]*>Docs<\/a>/.test(HTML));
  assert.ok(HTML.indexOf('id="side-docs"') < HTML.indexOf('id="side-settings"'), "Docs before Settings");
  assert.ok(HTML.indexOf('id="about-docs"') < HTML.indexOf('id="kbd-open-about"'), "Docs before Keyboard shortcuts");
  const at = (f) => HTML.indexOf('<script src="/' + f + '"></script>');
  assert.ok(at("docslinks.js") > 0);
  for (const f of ["steerrail.js", "tierpick.js", "copydialog.js", "app.js"]) assert.ok(at("docslinks.js") < at(f), "docslinks.js before " + f);
  assert.match(APPCSS, /@media[^{]*max-width:\s*700px[\s\S]*?\.docs-link\s*\{\s*display:\s*none/);
  assert.ok(!/#spawn-plist, #spawn-foot-hint[^{]*\.docs-link/.test(APPCSS), "the pinned hidden lists are untouched");
  assert.match(APPCSS, /\n\s*\.docs-link\s*\{\s*display:\s*none;\s*\}/, "its own rule, hidden below the desktop");
  assert.match(DESKCSS, /a\.docs-link\s*\{\s*display:\s*inline;/, "desktop.css shows it");
  assert.match(DESKCSS, /p\.docs-link\s*\{\s*display:\s*block;/);
});

test("index.html: How containment works has its own desktop-only element after #tierpick, never inside the radiogroup (C-L3)", () => {
  const i = HTML.indexOf('id="tierpick"');
  const close = HTML.indexOf("</div>", i);
  const doc = HTML.indexOf('id="tierpick-doc"');
  assert.ok(doc > close, "a sibling after the radiogroup's closing tag");
  assert.ok(HTML.indexOf('id="effort-row"') > doc);
  assert.match(DESKCSS, /\.tierpick-doc/);
});

test("the in-sentence docs link reads as plain text on the phone and as a link on the desktop", () => {
  assert.match(APPCSS, /\.docs-cite\s*\{[^}]*pointer-events:\s*none/);
  assert.match(DESKCSS, /\.docs-cite\s*\{[^}]*pointer-events:\s*auto/);
});
