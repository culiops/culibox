"use strict";
// The phone project editor's Library block (Task 22, mock P1): index.html #pf-lib-block after Websites, app.js renderLibPicker / syncLibBlock,
// readForm's `library`. Runs the real editor over phoneeditor.js with the real librarymodel.js and pfv-library.js (its entry loader and
// PFL_NOT_IN_LIBRARY), no require, as the page runs them.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { editorPage } = require("./phoneeditor.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const HTML = read("index.html");
const PHONE_CSS = read("phone.css");

const ENTRIES = [
  { name: "grafana", kind: "mcp", origin: "shipped", provider: "grafana", provider_label: "Grafana", source: { type: "image" } },
  { name: "sentry", kind: "mcp", origin: "shipped", provider: "sentry", provider_label: "Sentry", source: { type: "image" } },
  { name: "atlassian", kind: "mcp", origin: "shipped", provider: "atlassian", provider_label: "Atlassian", source: { type: "image" } },
  { name: "playwright", kind: "mcp", origin: "shipped", every_box: true, source: { type: "image" } },
  { name: "docs-kb", kind: "mcp", origin: "added", source: { type: "url", url: "https://mcp.example-kb.com/mcp", host: "mcp.example-kb.com" } },
  { name: "pre-flight", kind: "skill", origin: "shipped", scripts: 0, source: { type: "image" } },
  { name: "terraform-review", kind: "skill", origin: "added", scripts: 0, source: { type: "git" } },
  { name: "incident-notes", kind: "skill", origin: "added", scripts: 1, source: { type: "git" } },
];
const META = [
  { name: "grafana-main", provider: "grafana", label: "Grafana", hosts: [{ host: "grafana.example.com", port: 443 }] },
  { name: "grafana-alt", provider: "grafana", label: "Grafana", hosts: [{ host: "grafana.example.com", port: 443 }] },
  { name: "sentry-prod", provider: "sentry", label: "Sentry", hosts: [] },
];
const STORED = {
  work: {
    name: "work", bin: "claude", runtime: "box", base: "inherit", editable: true, rev: "r1", tokens: ["grafana-main"],
    library: [{ kind: "mcp", name: "grafana", token: "grafana-main" }, { kind: "mcp", name: "sentry" }, { kind: "mcp", name: "docs-kb" },
      { kind: "skill", name: "pre-flight" }, { kind: "skill", name: "terraform-review" }],
  },
  bare: { name: "bare", bin: "claude", runtime: "box", base: "inherit", editable: true, rev: "r1" },
  host: { name: "host", bin: "claude", runtime: "host", base: "inherit", editable: true, rev: "r1", library: [{ kind: "skill", name: "pre-flight" }] },
};
const PROFILES = [
  { name: "work", editable: true, runtime: "box", binding_hosts: ["grafana.example.com"] },
  { name: "bare", editable: true, runtime: "box" },
  { name: "host", editable: true, runtime: "host" },
];

// page: the editor with the library loader of pfv-library.js behind GET /api/library. libraryReply: what that answers (a function, or an Error to fail).
function page(over) {
  const o = over || {};
  const p = editorPage({ stored: o.stored || STORED, profiles: PROFILES });
  p.box.stEntries = META;
  p.box.pfvRegisterEditor = () => {};
  const asked = [];
  const apiBefore = p.box.api;
  p.box.api = async (u, op) => {
    if (u === "/api/library") {
      asked.push(u);
      if (o.fail) throw new Error(o.fail);
      return { entries: o.entries || ENTRIES };
    }
    return apiBefore(u, op);
  };
  new vm.Script(read("pfv-library.js"), { filename: "pfv-library.js" }).runInContext(p.ctx);
  p.asked = asked;
  return p;
}

// rows: #pf-lib-list as text rows: "# group", "[x] name", "{chip}" and " -- line" appended when the row has them.
function rows(p) {
  return p.$("pf-lib-list").children.map((n) => {
    if (n.tag === "label") {
      const cb = n.querySelector("input");
      const t = n.querySelector(".pf-st-text");
      const chip = t.querySelector(".chip");
      const line = t.querySelector(".lib-need");
      return (cb.checked ? "[x] " : "[ ] ") + t.children[0].textContent + (chip ? " {" + chip.textContent + "}" : "") + (line ? " -- " + line.textContent : "");
    }
    return (n.className.split(" ").includes("pf-st-group") ? "# " : "? ") + n.textContent;
  });
}
// lib: readForm().library as plain data (the editor runs in another realm).
const lib = (p) => {
  const l = p.run("readForm()").library;
  return l === undefined ? undefined : JSON.parse(JSON.stringify(l));
};
const row = (p, name) => p.$("pf-lib-list").querySelectorAll("label").find((l) => l.querySelector(".pf-st-text").children[0].textContent === name);
const tickRow = (p, name, on) => {
  const cb = row(p, name).querySelector("input");
  assert.ok(cb, "no checkbox for " + name);
  cb.checked = on;
  cb.dispatchEvent({ type: "change" });
};

test("the Library block follows Websites in the phone editor's markup, with the label span and the list", () => {
  const ped = HTML.slice(HTML.indexOf('<div class="ped">'), HTML.indexOf('<div class="dbd pad" id="settings"'));
  assert.match(ped, /id="pf-net-block"[\s\S]*?<\/p>\s*<\/div>\s*<div id="pf-lib-block">\s*<span class="flab">Library<\/span>\s*<div id="pf-lib-list"><\/div>\s*<\/div>\s*<div id="pf-options">/);
});

test("a saved project draws the P1 rows: MCP servers then Skills, the chip inline after the name, the problem line under it", async () => {
  const p = page();
  p.open("work");
  await p.flush();
  assert.deepStrictEqual(rows(p), [
    "# MCP servers",
    "[x] grafana",
    "[x] sentry -- Needs a Sentry token in this project.",
    "[ ] atlassian",
    "[x] docs-kb -- mcp.example-kb.com is not in this project's websites.",
    "# Skills",
    "[x] pre-flight",
    "[x] terraform-review",
    "[ ] incident-notes {runs 1 script}",
  ]);
  const g = p.$("pf-lib-list").children[0];
  assert.strictEqual(g.tag, "span");
  assert.deepStrictEqual(g.className.split(" ").sort(), ["mut", "pf-st-group", "tiny"]);
  const r = row(p, "sentry");
  assert.strictEqual(r.className, "pf-check");
  assert.deepStrictEqual(r.children.map((c) => c.tag), ["input", "span"]);
  const t = r.children[1];
  assert.strictEqual(t.className, "pf-st-text");
  assert.strictEqual(t.children[1].className, "tiny pf-st-line lib-need");
  const chipRow = row(p, "incident-notes").children[1];
  assert.deepStrictEqual(chipRow.children.map((c) => c.className), ["", "chip chip-needs lib-chip"], "the chip follows the name inline");
  // No token select and no link on the phone.
  assert.strictEqual(p.$("pf-lib-list").querySelectorAll("select, button, a").length, 0);
  // The block carries no every-box entry (playwright is always on).
  assert.ok(!row(p, "playwright"));
});

test("ticking changes readForm().library; unticking takes the pick away; the order of the picks is not a change", async () => {
  const p = page();
  p.open("bare");
  await p.flush();
  assert.strictEqual(lib(p), undefined, "no picks: no key");
  tickRow(p, "pre-flight", true);
  tickRow(p, "atlassian", true);
  assert.deepStrictEqual(lib(p), [{ kind: "mcp", name: "atlassian" }, { kind: "skill", name: "pre-flight" }]);
  tickRow(p, "pre-flight", false);
  assert.deepStrictEqual(lib(p), [{ kind: "mcp", name: "atlassian" }]);
  tickRow(p, "atlassian", false);
  assert.strictEqual(lib(p), undefined);
});

test("a saved token survives fill then read, for every pick the user did not untick; a new tick has none", async () => {
  const p = page();
  p.open("work");
  await p.flush();
  assert.deepStrictEqual(lib(p).find((x) => x.name === "grafana"), { kind: "mcp", name: "grafana", token: "grafana-main" });
  tickRow(p, "sentry", false);
  tickRow(p, "atlassian", true);
  const picks = lib(p);
  assert.deepStrictEqual(picks.find((x) => x.name === "grafana"), { kind: "mcp", name: "grafana", token: "grafana-main" });
  assert.deepStrictEqual(picks.find((x) => x.name === "atlassian"), { kind: "mcp", name: "atlassian" });
  assert.ok(!picks.some((x) => x.name === "sentry"));
  // Untick then tick again: a choice is made, never guessed: the token is gone.
  tickRow(p, "grafana", false);
  tickRow(p, "grafana", true);
  assert.deepStrictEqual(lib(p).find((x) => x.name === "grafana"), { kind: "mcp", name: "grafana" });
});

test("a saved token is kept while the entries are not drawn yet (the library list is still loading)", async () => {
  const p = page({ entries: [] });
  p.open("work");
  assert.deepStrictEqual(rows(p), ["? Loading the library…"]);
  assert.match(p.$("pf-lib-list").textContent, /Loading the library…/);
  assert.strictEqual(lib(p).length, 5);
  assert.deepStrictEqual(lib(p).find((x) => x.name === "grafana"), { kind: "mcp", name: "grafana", token: "grafana-main" });
});

test("pfFormIsDirty flips on a tick and back on the untick", async () => {
  const p = page();
  p.open("work");
  await p.flush();
  assert.strictEqual(p.run("pfFormIsDirty()"), false);
  tickRow(p, "incident-notes", true);
  assert.strictEqual(p.run("pfFormIsDirty()"), true);
  tickRow(p, "incident-notes", false);
  assert.strictEqual(p.run("pfFormIsDirty()"), false);
  tickRow(p, "docs-kb", false);
  tickRow(p, "docs-kb", true);
  assert.strictEqual(p.run("pfFormIsDirty()"), false, "the same picks in another order are not a change");
});

test("the entries come from the shared loader (one GET /api/library), and the rows draw when it answers", async () => {
  const p = page();
  p.open("work");
  assert.match(p.$("pf-lib-list").textContent, /Loading the library…/);
  await p.flush();
  assert.strictEqual(rows(p)[0], "# MCP servers");
  p.open("bare");
  await p.flush();
  assert.strictEqual(p.asked.length, 1, "cached: no second fetch");
  // The answer lands for the form that is open now, with the ticks it holds.
  const q = page();
  q.open("bare");
  await q.flush();
  tickRow(q, "pre-flight", true);
  assert.strictEqual(lib(q).length, 1);
});

test("a failed load says so with the loader's words and keeps the picks", async () => {
  const p = page({ fail: "boom" });
  p.open("work");
  await p.flush();
  assert.match(p.$("pf-lib-list").textContent, /Could not load the library: boom/);
  assert.strictEqual(lib(p).length, 5);
});

test("a pick the library lacks is drawn ticked with PFL_NOT_IN_LIBRARY, kept on save, and can be unticked", async () => {
  const doc = { work: Object.assign({}, STORED.work, { library: [{ kind: "skill", name: "old-skill" }, { kind: "mcp", name: "gone-mcp", token: "grafana-main" }] }) };
  const p = page({ stored: doc });
  p.open("work");
  await p.flush();
  const r = rows(p);
  assert.ok(r.includes("[x] old-skill -- Not in the library."), r.join("\n"));
  assert.ok(r.includes("[x] gone-mcp -- Not in the library."), r.join("\n"));
  assert.strictEqual(p.run("PFL_NOT_IN_LIBRARY"), "Not in the library.");
  assert.deepStrictEqual(lib(p), [{ kind: "mcp", name: "gone-mcp", token: "grafana-main" }, { kind: "skill", name: "old-skill" }]);
  tickRow(p, "old-skill", false);
  assert.deepStrictEqual(lib(p), [{ kind: "mcp", name: "gone-mcp", token: "grafana-main" }]);
});

test("the problem lines follow the form: a token ticked in Tokens, or a website added, clears them (syncPfMode runs on every input)", async () => {
  const p = page();
  p.open("work");
  await p.flush();
  const need = (n) => (row(p, n).querySelector(".lib-need") || { textContent: "" }).textContent;
  assert.match(need("sentry"), /Needs a Sentry token/);
  const cb = p.$("pf-st-list").querySelectorAll("input[data-token]").find((x) => x.dataset.token === "sentry-prod") || null;
  // The Tokens picker draws the instance's tokens: stEntries here are META.
  assert.ok(cb, "the Tokens picker lists sentry-prod");
  cb.checked = true;
  p.run("syncPfMode()");
  assert.strictEqual(need("sentry"), "");
  assert.match(need("docs-kb"), /mcp.example-kb.com is not in this project's websites\./);
  p.$("pf-egress-allow").value = "mcp.example-kb.com";
  p.run("syncPfMode()");
  assert.strictEqual(need("docs-kb"), "");
  cb.checked = false;
  p.$("pf-egress-allow").value = "";
  p.run("syncPfMode()");
  assert.match(need("sentry"), /Needs a Sentry token/);
  // A line that stayed the same stayed the same node (no focus lost on a redraw).
  const before = row(p, "grafana");
  p.run("syncPfMode()");
  assert.strictEqual(row(p, "grafana"), before);
});

test("a Host project keeps the block on, like Tokens and Websites; a tick saves it as Box, no picks stays Host", async () => {
  const p = page();
  p.open("host");
  await p.flush();
  const boxes = () => p.$("pf-lib-list").querySelectorAll("input");
  assert.ok(boxes().length > 0);
  assert.ok(boxes().every((b) => !b.disabled), "on for a Host project");
  // The stored pick is a library entry: readForm sends Box, as it does for a token or a website.
  assert.strictEqual(p.run("readForm()").runtime, "box");
  tickRow(p, "pre-flight", false);
  assert.strictEqual(lib(p), undefined);
  assert.strictEqual(p.run("readForm()").runtime, "host", "no picks: Host stays Host");
  tickRow(p, "atlassian", true);
  assert.strictEqual(p.run("readForm()").runtime, "box", "a tick moves a Host project to Box on save");
  assert.deepStrictEqual(lib(p), [{ kind: "mcp", name: "atlassian" }]);
  // The same for a Host project that held nothing.
  const q = page({ stored: Object.assign({}, STORED, { bare: Object.assign({}, STORED.bare, { runtime: "host" }) }) });
  q.open("bare");
  await q.flush();
  assert.strictEqual(q.run("readForm()").runtime, "host");
  tickRow(q, "pre-flight", true);
  assert.strictEqual(q.run("readForm()").runtime, "box");
  assert.match(q.run('pfMovedLine(pfBoxReasons(readForm()))'), /^New session now opens on Box, because this project has library entries\./);
});

test("a locked project (a built-in template) has the block disabled, the picks kept", async () => {
  const locked = Object.assign({}, STORED, { tpl: Object.assign({}, STORED.work, { name: "tpl", editable: false }) });
  const p = page({ stored: locked });
  p.box.profiles = PROFILES.concat([{ name: "tpl", editable: false, runtime: "box" }]);
  p.open("tpl");
  await p.flush();
  p.run("syncEditorActions()");
  const boxes = p.$("pf-lib-list").querySelectorAll("input");
  assert.ok(boxes.length > 0 && boxes.every((b) => b.disabled), "off for a locked project");
  assert.strictEqual(lib(p).length, 5);
  p.open("work");
  await p.flush();
  assert.ok(p.$("pf-lib-list").querySelectorAll("input").every((b) => !b.disabled));
});

test("a list that loaded empty still draws the saved picks as Not in the library; a retry in flight says Loading, not the stale failure", async () => {
  const p = page({ entries: [{ name: "x", kind: "mcp", every_box: true, source: { type: "image" } }] });
  p.open("work");
  await p.flush();
  assert.ok(rows(p).includes("[x] pre-flight -- Not in the library."), rows(p).join("\n"));
  assert.strictEqual(lib(p).length, 5);
  // A failed ask, then the retry (forced past the wait): the failure text is not shown while it is in flight.
  const f = page({ fail: "boom" });
  f.open("work");
  await f.flush();
  assert.match(f.$("pf-lib-list").textContent, /Could not load the library: boom/);
  f.run("pflFailedAt = 0");
  f.run('renderLibPicker({ library: [{ kind: "skill", name: "pre-flight" }] })');
  assert.strictEqual(f.$("pf-lib-list").textContent, "Loading the library…");
  await f.flush();
  assert.match(f.$("pf-lib-list").textContent, /Could not load the library: boom/);
});

test("a rejected ask redraws nothing and throws nothing", async () => {
  const p = page();
  p.box.pflLoad = () => Promise.reject(new Error("x"));
  p.open("work");
  await p.flush();
  assert.strictEqual(lib(p).length, 5);
});

test("phone.css: #pf-lib-block rules (the P1 ones, with the scoped .chip restore) sit inside the one phone media block", () => {
  const at = PHONE_CSS.indexOf("#pf-lib-block");
  assert.ok(at > 0, "rules present");
  const media = PHONE_CSS.indexOf("@media (max-width: 700px) {");
  assert.ok(media >= 0 && media < at);
  assert.strictEqual((PHONE_CSS.match(/^@media/gm) || []).length, 1, "still the one block");
  assert.match(PHONE_CSS, /#pf-lib-block \.pf-st-text \{[^}]*display: flex;[^}]*flex-wrap: wrap;[^}]*align-items: center;/);
  assert.match(PHONE_CSS, /#pf-lib-block \.lib-need \{[^}]*flex: 1 0 100%;[^}]*color: var\(--warn\);/);
  assert.match(PHONE_CSS, /#pf-lib-block \.chip \{[^}]*display: inline-flex;[^}]*min-height: 0;[^}]*height: 18px;[^}]*font-size: 11px;/);
  assert.match(PHONE_CSS, /#pf-lib-block \.pf-st-group \{[^}]*margin-top: 12px;/);
});
