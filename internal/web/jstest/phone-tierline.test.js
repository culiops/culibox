"use strict";
// Batch C, Task 6 (ruling C-R2): the phone runs the same read-only /api/workspace/check, so its box line (#tier-explain-box)
// and its reach box can say "private copy" for a git folder. Nothing else on the phone may read the answer: the ws-check line,
// the Start block, the tier cards, the copy dialog before the POST and add_root stay desktop-only (#340 freeze). The functions
// are cut out of app.js and spawnpanel.js and run over the fake DOM, as empty-first.test.js does.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const APP = read("app.js");

function fnSource(src, name) {
  const m = new RegExp("(?:async )?function " + name + "\\s*\\(").exec(src);
  assert.ok(m, name + " not found");
  const open = src.indexOf("{", src.indexOf(")", m.index));
  let depth = 0;
  for (let i = open; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}" && --depth === 0) return src.slice(m.index, i + 1);
  }
  throw new Error("unbalanced braces in " + name);
}

const find = (n, id) => (n.id === id ? n : (n.children || []).reduce((hit, c) => hit || find(c, id), null));

// The box line as index.html draws it: <b>box</b> — the agent sees only <span id="tier-explain-cwd"></span>.
function boxLine(document) {
  const line = new Node("div", document);
  line.id = "tier-explain-box";
  const b = new Node("b", document);
  b.textContent = "box";
  const span = new Node("span", document);
  span.id = "tier-explain-cwd";
  line.append(b, new Text(" — the agent sees only "), span, new Text("."));
  return line;
}

function page({ desktop = true, check = null, cwd = "", profile = { name: "claude" }, seg = "", boxRuntime = "runc" } = {}) {
  const document = { createElement: (t) => new Node(t, document), createTextNode: (t) => new Text(t) };
  const line = boxLine(document);
  const ctx = vm.createContext({
    document, console, boxRuntime,
    drawerDesktop: () => desktop,
    spawnWsCheck: check,
    getCwd: () => cwd,
    shortPath: (p) => p.replace("/home/u", "~"),
    currentProfile: () => profile,
    spawnWhere: () => (seg ? { runtime: seg } : {}),
    $: (id) => find(line, id),
  });
  vm.runInContext(fnSource(read("spawnpanel.js"), "spawnCurrentTier"), ctx);
  Object.assign(ctx, require("../static/tierpick.js")); // the sentence the copy line gains (#387)
  Object.assign(ctx, require("../static/copydialog.js")); // the dialog's own verdict on a folder it cannot copy
  vm.runInContext(["spawnCopyPossible", "spawnPhoneGitRepo", "updateTierExplain"].map((n) => fnSource(APP, n)).join("\n"), ctx);
  return { ctx, line, el: (id) => (id === "tier-explain-box" ? line : find(line, id)) };
}

test("phone, a git folder: the box line says it works on a private copy of the repo", () => {
  const p = page({ desktop: false, check: { git_repo: "/home/u/work/repo", git_home: false }, cwd: "/home/u/work/repo", profile: { name: "claude" }, seg: "box" });
  p.ctx.updateTierExplain();
  assert.strictEqual(p.el("tier-explain-box").textContent, "box: works on a private copy of ~/work/repo. Uncommitted, untracked and gitignored files are not in it.");
  assert.strictEqual(p.line.children[0].tag, "b", "box stays the bold word");
  assert.strictEqual(p.line.children[0].textContent, "box");
});

test("phone, a git folder with the seg empty and a box layer: still the box tier, so the same words", () => {
  const p = page({ desktop: false, check: { git_repo: "/home/u/r", git_home: false }, cwd: "/home/u/r/sub", seg: "" });
  assert.strictEqual(p.ctx.spawnPhoneGitRepo(), "/home/u/r");
});

test("phone, not a git folder (or no answer yet), or a profile that already holds a copy: the line is today's", () => {
  for (const o of [{ check: null }, { check: { git_repo: "" } }, { check: { git_repo: "/home/u/r", git_home: false }, profile: { name: "c", clone_of: "/home/u/r" } }]) {
    const p = page({ desktop: false, cwd: "/home/u/w", profile: { name: "claude" }, seg: "box", ...o });
    p.ctx.updateTierExplain();
    assert.strictEqual(p.el("tier-explain-box").textContent, "box — the agent sees only ~/w.");
  }
});

test("phone, a linked worktree or a repo at the home folder (or no git_home verdict): no copy is promised, today's line", () => {
  for (const check of [{ git_repo: "/home/u/r", git_worktree: true, git_home: false }, { git_repo: "/home/u/r", git_home: true }, { git_repo: "/home/u/r", git_worktree: true, git_home: true }, { git_repo: "/home/u/r" }]) {
    const p = page({ desktop: false, check, cwd: "/home/u/r", seg: "box" });
    assert.strictEqual(p.ctx.spawnPhoneGitRepo(), "", JSON.stringify(check));
    p.ctx.updateTierExplain();
    assert.strictEqual(p.el("tier-explain-box").textContent, "box — the agent sees only ~/r.", JSON.stringify(check));
  }
  assert.strictEqual(page({ desktop: false, check: { git_repo: "/home/u/r", git_worktree: false, git_home: false }, seg: "box" }).ctx.spawnPhoneGitRepo(), "/home/u/r");
});

test("phone on the host tier, or with no box layer: no repo, today's line", () => {
  for (const o of [{ seg: "host" }, { boxRuntime: "", seg: "" }]) {
    const p = page({ desktop: false, check: { git_repo: "/home/u/r", git_home: false }, cwd: "/home/u/r", ...o });
    assert.strictEqual(p.ctx.spawnPhoneGitRepo(), "", JSON.stringify(o));
    p.ctx.updateTierExplain();
    assert.strictEqual(p.el("tier-explain-box").textContent, "box — the agent sees only ~/r.");
  }
});

test("desktop never reads the answer for the line: today's line, whatever the check says", () => {
  const p = page({ desktop: true, check: { git_repo: "/home/u/r", git_home: false }, cwd: "/home/u/r", seg: "box" });
  assert.strictEqual(p.ctx.spawnPhoneGitRepo(), "");
  p.ctx.updateTierExplain();
  assert.strictEqual(p.el("tier-explain-box").textContent, "box — the agent sees only ~/r.");
});

test("the line goes back to today's words, with its folder span, when the repo goes away; the folder follows a later change", () => {
  const p = page({ desktop: false, check: { git_repo: "/home/u/r", git_home: false }, cwd: "/home/u/r", seg: "box" });
  p.ctx.updateTierExplain();
  assert.strictEqual(p.line.textContent, "box: works on a private copy of ~/r. Uncommitted, untracked and gitignored files are not in it.");
  p.ctx.spawnWsCheck = null;
  p.ctx.updateTierExplain();
  assert.strictEqual(p.line.textContent, "box — the agent sees only ~/r.");
  assert.ok(find(p.line, "tier-explain-cwd"), "the folder span is back");
  assert.strictEqual(p.line.children[0].tag, "b");
  p.ctx.getCwd = () => "/home/u/other";
  p.ctx.updateTierExplain();
  assert.strictEqual(p.line.textContent, "box — the agent sees only ~/other.");
  p.ctx.getCwd = () => "";
  p.ctx.updateTierExplain();
  assert.strictEqual(p.line.textContent, "box — the agent sees only the working dir.");
});

test("updateTierExplain never writes innerHTML: the repo path reaches the line as text", () => {
  const src = fnSource(APP, "updateTierExplain");
  assert.ok(!/innerHTML/.test(src.replace(/\/\/.*$/gm, "")));
  const p = page({ desktop: false, check: { git_repo: "/home/u/<img src=x>", git_home: false }, cwd: "/home/u/x", seg: "box" });
  p.ctx.updateTierExplain();
  assert.strictEqual(p.line.textContent, "box: works on a private copy of ~/<img src=x>. Uncommitted, untracked and gitignored files are not in it.");
  assert.strictEqual(p.line.children.every((c) => c.tag === "b" || c instanceof Text), true);
});

test("the phone check feeds only the tier line and the reach box (R2)", () => {
  const APP_ = read("app.js");
  assert.ok(/checkOn: \(\) => true/.test(APP_), "the picker asks on the phone too");
  assert.match(fnSource(APP_, "spawnWsCheckOn"), /drawerDesktop\(\)/, "the ws-check line and its Start block stay desktop-only");
  assert.match(fnSource(APP_, "spawnAddsRoot"), /drawerDesktop\(\)/, "no add_root from the phone");
  assert.match(fnSource(APP_, "paintSpawnAcctHint"), /spawnAcctHint\(/, "the phone reads the account hint too (#387): its no-token line is text only");
  assert.match(fnSource(APP_, "paintSpawnAcctHint"), /if \(!desk\) return;/, "and draws no Use or Paste control");
  assert.match(fnSource(read("tierpick.js"), "renderTierPick"), /git: drawerDesktop\(\) \? tierGitNow\(\) : null/, "cards never see git on the phone");
  assert.match(fnSource(read("tierpick.js"), "tierConvertNow"), /drawerDesktop\(\)/, "no copy dialog before the POST on the phone");
  // setSpawnWsCheck: the check answer reaches the cards, the hint, the line, the reach box and the gate, each of which keeps its own desktop gate.
  assert.match(fnSource(APP_, "setSpawnWsCheck"), /updateTierExplain\(\)/);
  assert.match(fnSource(APP_, "spawnWsCheckBlock"), /spawnWsCheckOn\(\)/);
  // The only readers of the answer: no other file touches it.
  for (const f of fs.readdirSync(STATIC).filter((n) => n.endsWith(".js") && n !== "app.js" && n !== "tierpick.js")) {
    assert.ok(!/\bspawnWsCheck\b/.test(read(f).replace(/\/\/.*$/gm, "")), f + " does not read the check answer");
  }
});
