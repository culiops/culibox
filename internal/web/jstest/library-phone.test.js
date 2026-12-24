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
    library: [{ kind: "mcp", name: "grafana", tokens: ["grafana-main"] }, { kind: "mcp", name: "sentry" }, { kind: "mcp", name: "docs-kb" },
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
  p.box.stEntries = o.meta || META;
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

// rows: #pf-lib-list as text rows: "# group", "[x] name", "{chip}" and " -- line" appended when the row has them. The token ticks under an
// entry are rows of their own, indented: "    [x] token {PROD} -- stale line" with " (off)" when the tick cannot be taken away and its reason.
function rows(p) {
  const out = [];
  for (const n of p.$("pf-lib-list").children) {
    if (n.tag === "label") {
      const cb = n.querySelector("input");
      const t = n.querySelector(".pf-st-text");
      const chip = t.querySelector(".chip");
      const line = t.querySelector(".lib-need");
      out.push((cb.checked ? "[x] " : "[ ] ") + t.children[0].textContent + (chip ? " {" + chip.textContent + "}" : "") + (line ? " -- " + line.textContent : ""));
    } else if (n.className.split(" ").includes("pf-lib-toks")) {
      for (const l of n.children.filter((c) => c.tag === "label")) {
        const cb = l.querySelector("input");
        const t = l.querySelector(".pf-st-text");
        const chip = t.querySelector(".chip");
        const line = t.querySelector(".lib-need");
        const why = t.querySelector(".lib-why");
        out.push("    " + (cb.checked ? "[x] " : "[ ] ") + t.children[0].textContent + (chip ? " {" + chip.textContent + "}" : "") + (cb.disabled ? " (off)" : "") + (line ? " -- " + line.textContent : "") + (why ? " ~ " + why.textContent : ""));
      }
    } else out.push((n.className.split(" ").includes("pf-st-group") ? "# " : "? ") + n.textContent);
  }
  return out;
}
// lib: readForm().library as plain data (the editor runs in another realm).
const lib = (p) => {
  const l = p.run("readForm()").library;
  return l === undefined ? undefined : JSON.parse(JSON.stringify(l));
};
const row = (p, name) => p.$("pf-lib-list").children.filter((l) => l.tag === "label").find((l) => l.querySelector(".pf-st-text").children[0].textContent === name);
// tok: the tick of a token under an entry.
const tok = (p, token) => p.$("pf-lib-list").querySelectorAll(".pf-lib-tok").find((l) => l.querySelector(".pf-st-text").children[0].textContent === token);
const tickTok = (p, token, on) => {
  const cb = tok(p, token).querySelector("input");
  assert.ok(cb && !cb.disabled, "the tick of " + token + " can be taken");
  cb.checked = on;
  cb.dispatchEvent({ type: "change" });
};
const libOf = (p, name) => lib(p).find((x) => x.name === name);
const tickRow = (p, name, on) => {
  const cb = row(p, name).querySelector("input");
  assert.ok(cb, "no checkbox for " + name);
  cb.checked = on;
  cb.dispatchEvent({ type: "change" });
};

test("the Library block follows Websites in the phone editor's markup, with the label span and the list (the Apps block, F2, after it)", () => {
  const ped = HTML.slice(HTML.indexOf('<div class="ped">'), HTML.indexOf('<div class="dbd pad" id="settings"'));
  assert.match(ped, /id="pf-net-block"[\s\S]*?<\/p>\s*<\/div>\s*<div id="pf-lib-block">\s*<span class="flab">Library<\/span>\s*<p class="tiny mut" id="pf-lib-host" hidden><\/p>\s*<div id="pf-lib-list"><\/div>\s*<\/div>\s*<div id="pf-apps-block" hidden>\s*<span class="flab">Apps<\/span>\s*<div id="pf-apps-list" class="pfapp-list"><\/div>\s*<\/div>\s*<div id="pf-options">/);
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

test("a saved token choice survives fill then read, for every pick the user did not untick; a new tick has none", async () => {
  const p = page();
  p.open("work");
  await p.flush();
  assert.deepStrictEqual(lib(p).find((x) => x.name === "grafana"), { kind: "mcp", name: "grafana", tokens: ["grafana-main"] });
  tickRow(p, "sentry", false);
  tickRow(p, "atlassian", true);
  const picks = lib(p);
  assert.deepStrictEqual(picks.find((x) => x.name === "grafana"), { kind: "mcp", name: "grafana", tokens: ["grafana-main"] });
  assert.deepStrictEqual(picks.find((x) => x.name === "atlassian"), { kind: "mcp", name: "atlassian" });
  assert.ok(!picks.some((x) => x.name === "sentry"));
  // Untick then tick again: a choice is made, never guessed: the token is gone.
  tickRow(p, "grafana", false);
  tickRow(p, "grafana", true);
  assert.deepStrictEqual(lib(p).find((x) => x.name === "grafana"), { kind: "mcp", name: "grafana" });
});

test("a saved token choice is kept while the entries are not drawn yet (the library list is still loading)", async () => {
  const p = page({ entries: [] });
  p.open("work");
  assert.deepStrictEqual(rows(p), ["? Loading the library…"]);
  assert.match(p.$("pf-lib-list").textContent, /Loading the library…/);
  assert.strictEqual(lib(p).length, 5);
  assert.deepStrictEqual(lib(p).find((x) => x.name === "grafana"), { kind: "mcp", name: "grafana", tokens: ["grafana-main"] });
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
  const doc = { work: Object.assign({}, STORED.work, { library: [{ kind: "skill", name: "old-skill" }, { kind: "mcp", name: "gone-mcp", tokens: ["grafana-main"] }] }) };
  const p = page({ stored: doc });
  p.open("work");
  await p.flush();
  const r = rows(p);
  assert.ok(r.includes("[x] old-skill -- Not in the library."), r.join("\n"));
  assert.ok(r.includes("[x] gone-mcp -- Not in the library."), r.join("\n"));
  assert.strictEqual(p.run("PFL_NOT_IN_LIBRARY"), "Not in the library.");
  assert.deepStrictEqual(lib(p), [{ kind: "mcp", name: "gone-mcp", tokens: ["grafana-main"] }, { kind: "skill", name: "old-skill" }]);
  tickRow(p, "old-skill", false);
  assert.deepStrictEqual(lib(p), [{ kind: "mcp", name: "gone-mcp", tokens: ["grafana-main"] }]);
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
  const p = page({ entries: [] });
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

// ---- #448: several tokens per entry, a tick each ---------------------------------------------------------------------------
const META2 = META.concat([
  { name: "grafana-alt2", provider: "grafana", label: "Grafana", hosts: [{ host: "grafana.example.com", port: 443 }] },
  { name: "kb-a", hosts: [{ host: "mcp.kb.example.com", port: 443 }] },
  { name: "kb-b", hosts: [{ host: "mcp.kb.example.com", port: 443 }] },
]);
const KB = { name: "kb-bearer", kind: "mcp", origin: "added", auth: "bearer", token: "kb-a", source: { type: "url", url: "https://mcp.kb.example.com/mcp", host: "mcp.kb.example.com" } };
const proj448 = (library, tokens) => ({ work: { name: "work", bin: "claude", runtime: "box", base: "inherit", editable: true, rev: "r1", tokens: tokens || ["grafana-main", "grafana-alt"], library } });
const WORK2 = (library, tokens) => ({ stored: proj448(library, tokens), meta: META2, entries: ENTRIES.concat([KB]) });

test("once 8 tokens are ticked, every unticked box is off with its reason in words; unticking one turns them back on", async () => {
  const nine = Array.from({ length: 9 }, (_, i) => "grafana-" + i);
  const meta = META.concat(nine.map((name) => ({ name, provider: "grafana", label: "Grafana", hosts: [{ host: "grafana.example.com", port: 443 }] })));
  const p = page({ stored: proj448([{ kind: "mcp", name: "grafana", tokens: nine.slice(0, 7) }], nine), meta, entries: ENTRIES.concat([KB]) });
  p.open("work");
  await p.flush();
  const toks = () => rows(p).filter((r) => /^ {4}\[/.test(r) && /grafana-\d/.test(r));
  assert.ok(toks().every((r) => !/\(off\)/.test(r)), toks().join("\n"));
  tickTok(p, "grafana-7", true);
  assert.deepStrictEqual(libOf(p, "grafana").tokens, nine.slice(0, 8));
  assert.deepStrictEqual(toks().filter((r) => /\(off\)/.test(r)), ["    [ ] grafana-8 (off) ~ At most 8 tokens per entry"], toks().join("\n"));
  tickTok(p, "grafana-0", false);
  assert.deepStrictEqual(libOf(p, "grafana").tokens, nine.slice(1, 8));
  assert.ok(toks().every((r) => !/\(off\)/.test(r)), "seven again: the reason goes by itself");
});

test("two bound tokens: tick rows under the entry", async () => {
  const p = page(WORK2([{ kind: "mcp", name: "grafana" }]));
  p.open("work");
  await p.flush();
  assert.deepStrictEqual(rows(p).slice(0, 4), [
    "# MCP servers",
    "[x] grafana -- This project has more than one Grafana token. Choose which ones it uses.",
    "    [ ] grafana-main",
    "    [ ] grafana-alt",
  ]);
  const group = p.$("pf-lib-list").children.find((n) => n.className.split(" ").includes("pf-lib-toks"));
  assert.strictEqual(group.getAttribute("role"), "group");
  assert.strictEqual(group.getAttribute("aria-label"), "Tokens for grafana");
  // Each tick is a 44 px row (.pf-check), the PROD mark is a chip, and there is no select.
  assert.ok(group.children.filter((c) => c.tag === "label").every((l) => l.className.split(" ").includes("pf-check")));
  assert.strictEqual(p.$("pf-lib-list").querySelectorAll("select, button, a").length, 0);
  // Only the entries with two or more candidates have ticks; a ticked entry with one has none.
  const q = page(WORK2([{ kind: "mcp", name: "grafana" }], ["grafana-main"]));
  q.open("work");
  await q.flush();
  assert.ok(!rows(q).some((r) => r.startsWith("    ")), rows(q).join("\n"));
  // PROD chip beside a production token.
  // (The fake DOM cannot draw the Tokens picker's own production badge, so the meta says prod after the form is filled.)
  const r = page(WORK2([{ kind: "mcp", name: "grafana" }], ["grafana-main", "grafana-alt2"]));
  r.open("work");
  await r.flush();
  r.box.stEntries = META2.map((t) => (t.name === "grafana-alt2" ? Object.assign({}, t, { prod: true }) : t));
  r.run("drawLibPicker()");
  assert.ok(rows(r).includes("    [ ] grafana-alt2 {PROD}"), rows(r).join("\n"));
});

test("ticks save tokens", async () => {
  const p = page(WORK2([{ kind: "mcp", name: "grafana" }]));
  p.open("work");
  await p.flush();
  tickTok(p, "grafana-alt", true);
  assert.deepStrictEqual(libOf(p, "grafana"), { kind: "mcp", name: "grafana", tokens: ["grafana-alt"] });
  assert.ok(!rows(p)[1].includes("--"), "a choice is made: the choose line is gone: " + rows(p)[1]);
  tickTok(p, "grafana-main", true);
  assert.deepStrictEqual(libOf(p, "grafana").tokens, ["grafana-main", "grafana-alt"], "the candidates' order, not the order of the ticks");
  assert.strictEqual(p.run("pfFormIsDirty()"), true);
  tickTok(p, "grafana-main", false);
  tickTok(p, "grafana-alt", false);
  assert.deepStrictEqual(libOf(p, "grafana"), { kind: "mcp", name: "grafana" }, "nothing ticked: no choice saved");
  assert.match(rows(p)[1], /Choose which ones it uses/);
  assert.strictEqual(p.run("pfFormIsDirty()"), false);
});

test("an unrelated save keeps a desktop tokens choice, and unticking the entry takes its tokens away", async () => {
  const p = page(WORK2([{ kind: "mcp", name: "grafana", tokens: ["grafana-alt", "grafana-main"] }, { kind: "skill", name: "pre-flight" }]));
  p.open("work");
  await p.flush();
  tickRow(p, "terraform-review", true);
  assert.deepStrictEqual(libOf(p, "grafana"), { kind: "mcp", name: "grafana", tokens: ["grafana-alt", "grafana-main"] });
  assert.deepStrictEqual(rows(p).slice(1, 4), ["[x] grafana", "    [x] grafana-main", "    [x] grafana-alt"]);
  tickRow(p, "grafana", false);
  assert.ok(!libOf(p, "grafana"));
  tickRow(p, "grafana", true);
  assert.deepStrictEqual(libOf(p, "grafana"), { kind: "mcp", name: "grafana" }, "ticked again: a new pick has no tokens");
  // The page sends the choice as `tokens`, and never as the old `token`.
  const sent = p.run("JSON.stringify(readForm().library)");
  assert.ok(!/"token":/.test(sent), sent);
});

test("a saved token that is no longer bound is a ticked stale row; unticking it ends the problem", async () => {
  const p = page(WORK2([{ kind: "mcp", name: "grafana", tokens: ["grafana-main", "grafana-old"] }]));
  p.open("work");
  await p.flush();
  assert.deepStrictEqual(rows(p).slice(1, 5), ["[x] grafana", "    [x] grafana-main", "    [ ] grafana-alt", "    [x] grafana-old -- grafana-old: no longer in this project"]);
  tickTok(p, "grafana-old", false);
  assert.deepStrictEqual(libOf(p, "grafana").tokens, ["grafana-main"]);
  assert.ok(!rows(p).some((r) => /no longer/.test(r)), rows(p).join("\n"));
});

test("bearer last tick disabled, with its reason; the default shows ticked and a list back to it saves no choice", async () => {
  const p = page(WORK2([{ kind: "mcp", name: "kb-bearer" }]));
  p.open("work");
  await p.flush();
  const r = rows(p);
  const at = r.indexOf("[x] kb-bearer");
  assert.deepStrictEqual(r.slice(at, at + 3), ["[x] kb-bearer", "    [x] kb-a (off) ~ Turn the entry off to stop using it", "    [ ] kb-b"], r.join("\n"));
  assert.deepStrictEqual(libOf(p, "kb-bearer"), { kind: "mcp", name: "kb-bearer" }, "nothing is ticked for it: the default needs no saved choice");
  tickTok(p, "kb-b", true);
  assert.deepStrictEqual(libOf(p, "kb-bearer").tokens, ["kb-a", "kb-b"]);
  assert.ok(!rows(p).some((x) => /\(off\)/.test(x)), "two ticked: either can go");
  tickTok(p, "kb-a", false);
  assert.deepStrictEqual(libOf(p, "kb-bearer").tokens, ["kb-b"]);
  assert.ok(rows(p).includes("    [x] kb-b (off) ~ Turn the entry off to stop using it"), rows(p).join("\n"));
  // Back to the default alone, with no choice saved when the editor opened: no choice again.
  tickTok(p, "kb-a", true);
  tickTok(p, "kb-b", false);
  assert.deepStrictEqual(libOf(p, "kb-bearer"), { kind: "mcp", name: "kb-bearer" });
  assert.strictEqual(p.run("pfFormIsDirty()"), false);
  // A choice saved before stays, even when it is the default alone.
  const q = page(WORK2([{ kind: "mcp", name: "kb-bearer", tokens: ["kb-a", "kb-b"] }]));
  q.open("work");
  await q.flush();
  tickTok(q, "kb-b", false);
  assert.deepStrictEqual(libOf(q, "kb-bearer").tokens, ["kb-a"]);
});

test("a locked project's token ticks are off too", async () => {
  const doc = { tpl: Object.assign({}, proj448([{ kind: "mcp", name: "grafana" }]).work, { name: "tpl", editable: false }) };
  const p = page({ stored: doc, meta: META2 });
  p.box.profiles = PROFILES.concat([{ name: "tpl", editable: false, runtime: "box" }]);
  p.open("tpl");
  await p.flush();
  p.run("syncEditorActions()");
  const boxes = p.$("pf-lib-list").querySelectorAll(".pf-lib-tok input");
  assert.ok(boxes.length === 2 && boxes.every((b) => b.disabled));
});

test("the no-select note is gone, and the phone words come from the model", () => {
  const app = read("app.js");
  assert.ok(!/no token select/i.test(app), "the note about a missing select is gone");
  assert.ok(!/typeof q\.token\b|pick\.token\s*=/.test(app.slice(app.indexOf("function renderLibPicker"), app.indexOf("// --- the AWS connections block"))), "the Library block no longer reads a single token");
  const block = app.slice(app.indexOf("function syncLibBlock"), app.indexOf("// --- the AWS connections block"));
  assert.match(block, /libTokenGroup\(/);
  assert.match(app, /libTokenNext\(/);
});

test("phone.css: the token ticks are indented under their entry and keep the 44px row", () => {
  assert.match(PHONE_CSS, /#pf-lib-block \.pf-lib-toks \{[^}]*margin: 0 0 4px 28px;/);
  assert.match(PHONE_CSS, /#pf-lib-block \.lib-why \{[^}]*flex: 1 0 100%;/);
  assert.match(PHONE_CSS, /\.pf-check \{ min-height: var\(--tap\); \}/);
  assert.match(PHONE_CSS, /#pf-lib-block \.pf-lib-tok \.pf-st-text > :first-child \{[^}]*font-family: var\(--font-mono\)/);
});

test("the token ticks carry a visible Tokens label at the top of the group, and only while the group is shown", async () => {
  const p = page(WORK2([{ kind: "mcp", name: "grafana" }]));
  p.open("work");
  await p.flush();
  const group = p.$("pf-lib-list").children.find((n) => n.className.split(" ").includes("pf-lib-toks"));
  assert.strictEqual(group.children[0].tag, "span");
  assert.strictEqual(group.children[0].textContent, p.run("LIB_TOKEN_LABEL"));
  assert.strictEqual(group.children[0].textContent, "Tokens");
  assert.deepStrictEqual(group.children[0].className.split(" ").sort(), ["mut", "pf-st-line", "tiny"], "the phone's small muted label look");
  assert.strictEqual(group.children.length, 3, "the label, then a tick per token");
  // One candidate and nothing stale: no group, so no label.
  const q = page(WORK2([{ kind: "mcp", name: "grafana" }], ["grafana-main"]));
  q.open("work");
  await q.flush();
  assert.strictEqual(q.$("pf-lib-list").querySelectorAll(".pf-lib-toks").every((g) => g.children.length === 0), true);
  // Unticking the entry empties it again.
  tickRow(p, "grafana", false);
  assert.strictEqual(group.children.length, 0);
});

// ---- the browser's order of events for a checkbox press -------------------------------------------------------------------------
// A real press toggles `checked`, fires `click` (which bubbles to .ped, where app.js runs syncPfMode on every click), and only then `change`.
// The tests above fire `change` alone, so they never saw the resync reset a tick before its handler ran.
const withPed = (p) => {
  const ped = p.root.querySelector(".ped");
  ped.addEventListener("click", () => p.run("syncPfMode()"));
  return p;
};
const press = (p, cb) => {
  assert.ok(cb && !cb.disabled, "the tick can be pressed");
  cb.checked = !cb.checked;
  cb.dispatchEvent({ type: "click", bubbles: true });
  cb.dispatchEvent({ type: "change", bubbles: true });
};
const pressTok = (p, token) => press(p, tok(p, token).querySelector("input"));
const tokChecked = (p, token) => tok(p, token).querySelector("input").checked;

test("a press on a token tick toggles it: the editor's click resync does not reset it before the change", async () => {
  const p = withPed(page(WORK2([{ kind: "mcp", name: "grafana" }])));
  p.open("work");
  await p.flush();
  pressTok(p, "grafana-alt");
  assert.deepStrictEqual(libOf(p, "grafana").tokens, ["grafana-alt"]);
  assert.strictEqual(tokChecked(p, "grafana-alt"), true, "the tick stays ticked");
  pressTok(p, "grafana-main");
  assert.deepStrictEqual(libOf(p, "grafana").tokens, ["grafana-main", "grafana-alt"]);
  pressTok(p, "grafana-alt");
  assert.deepStrictEqual(libOf(p, "grafana").tokens, ["grafana-main"]);
  assert.strictEqual(tokChecked(p, "grafana-alt"), false, "and unticks");
  pressTok(p, "grafana-main");
  assert.deepStrictEqual(libOf(p, "grafana"), { kind: "mcp", name: "grafana" });
  assert.strictEqual(tokChecked(p, "grafana-main"), false);
});

test("a press on a stale token's tick unticks it (the row goes away with it)", async () => {
  const p = withPed(page(WORK2([{ kind: "mcp", name: "grafana", tokens: ["grafana-main", "grafana-old"] }])));
  p.open("work");
  await p.flush();
  pressTok(p, "grafana-old");
  assert.deepStrictEqual(libOf(p, "grafana").tokens, ["grafana-main"]);
  assert.ok(!rows(p).some((r) => /grafana-old/.test(r)), rows(p).join("\n"));
});

test("a press on a bearer entry's ticks: the second-to-last untick works, and the last stays", async () => {
  const p = withPed(page(WORK2([{ kind: "mcp", name: "kb-bearer", tokens: ["kb-a", "kb-b"] }])));
  p.open("work");
  await p.flush();
  pressTok(p, "kb-b");
  assert.deepStrictEqual(libOf(p, "kb-bearer").tokens, ["kb-a"]);
  assert.strictEqual(tokChecked(p, "kb-b"), false);
  assert.strictEqual(tokChecked(p, "kb-a"), true);
  assert.strictEqual(tok(p, "kb-a").querySelector("input").disabled, true, "the last one cannot be unticked");
  pressTok(p, "kb-b");
  assert.deepStrictEqual(libOf(p, "kb-bearer").tokens, ["kb-a", "kb-b"]);
});

test("entry and skill ticks keep working in the browser's order", async () => {
  const p = withPed(page(WORK2([{ kind: "skill", name: "pre-flight" }])));
  p.open("work");
  await p.flush();
  press(p, row(p, "pre-flight").querySelector("input"));
  assert.strictEqual(lib(p), undefined, "no picks left: no key");
  press(p, row(p, "pre-flight").querySelector("input"));
  assert.deepStrictEqual(libOf(p, "pre-flight"), { kind: "skill", name: "pre-flight" });
  press(p, row(p, "grafana").querySelector("input"));
  assert.deepStrictEqual(libOf(p, "grafana"), { kind: "mcp", name: "grafana" });
  assert.strictEqual(row(p, "grafana").querySelector("input").checked, true);
});

// #485: on the phone too, a project that runs on Host says Library entries reach box sessions only, and where a skill of its own goes.
const HOST_LINE = "Library entries reach box sessions only.";
const hostSkillsPage = (over, stored) => {
  const p = page({ stored });
  p.box.profiles = PROFILES.map((v) => Object.assign({ bin: "claude" }, v, over));
  return p;
};
const hostNote = (p) => (p.$("pf-lib-host").hidden ? null : p.$("pf-lib-host").textContent);
const seg = (p, value) => p.$("pf-runtime").querySelectorAll("button").find((b) => b.dataset.segvalue === value).click();

test("phone: a Host project has the line above the ticks; on Box it is hidden", async () => {
  const skills = { dir: "/home/u/.claude/skills", sub: "skills", call: "/<name>" };
  const p = hostSkillsPage({ host_skills: skills });
  p.open("host");
  await p.flush();
  assert.strictEqual(hostNote(p), HOST_LINE + " For Host, put a skill's folder in ~/.claude/skills and call it as /<name>.");
  assert.ok(p.$("pf-lib-list").querySelectorAll("input").length > 0, "the ticks stay");
  seg(p, "box");
  assert.strictEqual(hostNote(p), null);
  seg(p, "host");
  assert.match(hostNote(p), /put a skill's folder in ~\/\.claude\/skills/);
  // A pick of an account in the form names that account's folder.
  p.run('accountsCache.push({ name: "work", provider: "claude", config_dir: "~/accounts/work/claude" })');
  p.$("pf-account").value = "work";
  p.run("syncPfMode()");
  assert.match(hostNote(p), /put a skill's folder in ~\/accounts\/work\/claude\/skills /);
  // A program typed over the saved one: nothing is known of it until it is saved.
  p.$("pf-bin").value = "bash";
  p.run("syncPfMode()");
  assert.strictEqual(hostNote(p), HOST_LINE);
  p.open("work");
  await p.flush();
  assert.strictEqual(hostNote(p), null, "a box project is as before");
});

test("phone: a program with no skills folder that CuliBox knows says so", async () => {
  const p = hostSkillsPage({ bin: "bash" }, Object.assign({}, STORED, { host: Object.assign({}, STORED.host, { bin: "bash", library: [] }) }));
  p.open("host");
  await p.flush();
  assert.strictEqual(hostNote(p), HOST_LINE + " CuliBox knows no skills folder for bash.");
});

test("phone: the folder follows the account on the form, else the last one New session used", async () => {
  const skills = { dir: "/home/u/.claude/skills", sub: "skills", call: "/<name>" };
  const note = async (pinned, lastPick, picked) => {
    const p = hostSkillsPage({ host_skills: skills, account: pinned });
    p.box.boxLoginNow = (v) => ({ account: lastPick || v.account || "default", state: "" });
    p.open("host");
    await p.flush();
    p.run('accountsCache.push({ name: "work", provider: "claude", config_dir: "~/accounts/work/claude" })');
    p.$("pf-account").value = picked;
    p.run("syncPfMode()");
    return hostNote(p);
  };
  assert.match(await note("", "work", ""), /in ~\/accounts\/work\/claude\/skills /, "unpinned: the last pick");
  assert.match(await note("work", "", "work"), /in ~\/accounts\/work\/claude\/skills /);
  assert.match(await note("work", "", ""), /in ~\/\.claude\/skills /, "set back to default on the form, not saved yet");
});
