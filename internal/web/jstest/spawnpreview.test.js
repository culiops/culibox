"use strict";
// spawnpreview.js: the New session dialog's pure decisions (spec 5.6).
const test = require("node:test");
const assert = require("node:assert");
const { reachSignIn } = require("../static/spawnpreview.js");
const { profileTouchLine, profileKind, reachRows, reachSummary, REACH_TITLE, reachModel, pickSpawnProfile, pickSpawnCwd, spawnCwdChoice, spawnCwdReselect, spawnGroupHolds, spawnBoxOwnedHit, spawnBoxOwnedLine, spawnWsNoteFor, spawnAcctHint, spawnNamePlaceholder, spawnHotkeyAction, ghReachValue } = require("../static/spawnpreview.js");
const { AWS_FULL_ACCESS_TEXT } = require("../static/sessionrow.js");
const { spawnWsIdleNote } = require("../static/dirpicker.js");

const sre = {
  name: "culipulse-sre", runtime: "box", bin: "claude", claude: true,
  aws_connections: ["culipulse-prod"], github_owners: ["culiops"], network: "allowlist",
};
const meta = { aws_connections: [{ name: "culipulse-prod", prod: true, write_capable: true }] };
const creds = (over) => Object.assign({
  store: { initialized: true, locked: false, platform: "linux" },
  aws: [{ name: "culipulse-prod", prod: true, elevate: { role_arn: "arn:x", max_minutes: 60, allow_iam: false } }],
}, over);
const NOW = Date.parse("2026-11-28T10:00:00Z");
const byK = (rows, k) => rows.filter((r) => r.k === k);

test("touch line: box with aws and gh", () => {
  assert.strictEqual(profileTouchLine(sre), "aws culipulse-prod · gh culiops");
});

test("touch line: box with several names, clone and nothing", () => {
  assert.strictEqual(profileTouchLine({ runtime: "box", aws_connections: ["a", "b"] }), "aws a, b");
  assert.strictEqual(profileTouchLine({ runtime: "box", clone_of: "learning-hubs" }), "private copy of learning-hubs");
  assert.strictEqual(profileTouchLine({ runtime: "box" }), "");
  assert.strictEqual(profileTouchLine({}), "");
});

// The server sends clone_of as an absolute path; the page writes home as ~ everywhere else (fsops.js shortPath reads
// window.HOME_DIR), and frame M4.1 draws "private copy of ~/culiops-agent-box".
test("touch line: a private copy's source is written with ~ for the home prefix, whole components only", () => {
  const had = Object.prototype.hasOwnProperty.call(globalThis, "window"), prev = globalThis.window;
  globalThis.window = { HOME_DIR: "/home/me" };
  try {
    const line = (clone_of) => profileTouchLine({ runtime: "box", clone_of });
    assert.strictEqual(line("/home/me/culiops-agent-box"), "private copy of ~/culiops-agent-box");
    assert.strictEqual(line("/home/me"), "private copy of ~");
    assert.strictEqual(line("/home/me2/x"), "private copy of /home/me2/x", "/home/me2 is not inside /home/me");
    assert.strictEqual(line("/srv/shared/api"), "private copy of /srv/shared/api");
    assert.strictEqual(line("~/culiops-agent-box"), "private copy of ~/culiops-agent-box", "already short");
    assert.strictEqual(line("learning-hubs"), "private copy of learning-hubs");
    assert.strictEqual(profileTouchLine({ runtime: "box", aws_connections: ["a"], clone_of: "/home/me/w" }), "aws a · private copy of ~/w");
  } finally {
    if (had) globalThis.window = prev; else delete globalThis.window;
  }
});

test("touch line: before the home directory is known the path is left as the server sent it", () => {
  assert.strictEqual(profileTouchLine({ runtime: "box", clone_of: "/home/me/w" }), "private copy of /home/me/w");
});

test("touch line: a host profile reads like any other: its credentials, or none", () => {
  assert.strictEqual(profileTouchLine({ runtime: "host", bin: "claude", claude: true }), "");
  assert.strictEqual(profileTouchLine({ runtime: "host", bin: "bash" }), "");
  assert.strictEqual(profileTouchLine({ runtime: "host", bin: "/bin/zsh" }), "");
});

test("touch line: Never run on Host is appended when the server blocks Host, after whatever else the line says", () => {
  const blocked = "this profile has credential bindings (AWS sandbox, GitHub), so it runs only in a box";
  assert.strictEqual(profileTouchLine({ runtime: "box", aws_connections: ["sandbox"], host_block: blocked }), "aws sandbox · Never run on Host");
  assert.strictEqual(profileTouchLine({ runtime: "box", host_block: blocked }), "Never run on Host");
  assert.strictEqual(profileTouchLine({ runtime: "box", host_block: "" }), "");
  assert.strictEqual(profileTouchLine({ runtime: "box", host_block: undefined }), "");
  assert.strictEqual(profileTouchLine({ runtime: "box", runtime_asked: "box", host_block: blocked }, ""), "needs a box · unavailable", "no layer: the needs-a-box line is unchanged");
});

test("profileKind: a terminal for bash and zsh, the Claude mark for a claude profile, else nothing", () => {
  assert.strictEqual(profileKind({ bin: "/bin/bash" }), "shell");
  assert.strictEqual(profileKind({ bin: "zsh" }), "shell");
  assert.strictEqual(profileKind({ bin: "claude", claude: true }), "claude");
  assert.strictEqual(profileKind({ bin: "python" }), "");
  assert.strictEqual(profileKind({}), "");
});

test("touch line: no box layer does not change a profile that does not need one", () => {
  assert.strictEqual(profileTouchLine(sre, ""), "aws culipulse-prod · gh culiops");
  assert.strictEqual(profileTouchLine(sre, "sysbox-runc"), "aws culipulse-prod · gh culiops");
});

test("reach rows: a boxed claude session with a PROD connection (max window 60)", () => {
  const rows = reachRows({ profile: sre, tier: "box", cwd: "~/culipulse", meta, creds: creds() });
  assert.deepStrictEqual(rows.map((r) => r.k), ["Files", "AWS", "GitHub", "Websites", "Account"]);
  assert.strictEqual(byK(rows, "Files")[0].v, "~/culipulse read/write · nothing else on this machine");
  const aws = byK(rows, "AWS")[0];
  assert.strictEqual(aws.v, "culipulse-prod · read · write only after you elevate (max 60 min)");
  assert.strictEqual(aws.prod, true);
  assert.strictEqual(aws.name, "culipulse-prod");
  assert.strictEqual(byK(rows, "GitHub")[0].v, "culiops/* · read, 1-hour tokens");
  assert.strictEqual(byK(rows, "Websites")[0].v, "built-in list");
  assert.strictEqual(byK(rows, "Account")[0].v, "default", "a Box row with no login fact is the bare name");
});

test("reach rows: a connection that cannot write says read only; not PROD has no tag", () => {
  const rows = reachRows({
    profile: { claude: true, aws_connections: ["billing"] }, tier: "box", cwd: "~/x",
    meta: { aws_connections: [{ name: "billing", prod: false, write_capable: false }] }, creds: null,
  });
  const aws = byK(rows, "AWS")[0];
  assert.strictEqual(aws.v, "billing · read only");
  assert.ok(!aws.prod);
});

// A machine without a box layer: /api/meta says no connection is write capable, though the credentials answer
// still lists the configured write role.
test("reach rows: meta saying not write capable wins over the configured write role", () => {
  const none = { aws_connections: [{ name: "culipulse-prod", prod: true, write_capable: false }] };
  const rows = reachRows({ profile: sre, tier: "box", cwd: "~/x", meta: none, creds: creds() });
  assert.strictEqual(byK(rows, "AWS")[0].v, "culipulse-prod · read only");
  const model = reachModel({ profile: sre, tier: "box", cwd: "~/x", meta: none, creds: creds() });
  assert.ok(!/grant a window/.test(JSON.stringify(model)), JSON.stringify(model));
  assert.match(JSON.stringify(reachModel({ profile: sre, tier: "box", cwd: "~/x", meta, creds: creds() })), /grant a window, max 60 min/);
});

test("reach rows: write-capable with no credentials answer omits the window, never invents one", () => {
  const rows = reachRows({ profile: sre, tier: "box", cwd: "~/x", meta, creds: null });
  assert.strictEqual(byK(rows, "AWS")[0].v, "culipulse-prod · read · write only after you elevate");
  assert.strictEqual(byK(rows, "Store").length, 0, "no creds answer, no Store row, no throw");
});

test("reach rows: a locked store shows before spawn when the profile has a binding", () => {
  const locked = creds({ store: { initialized: true, locked: true, platform: "linux" } });
  const rows = reachRows({ profile: sre, tier: "box", cwd: "~/x", meta, creds: locked });
  const st = byK(rows, "Store");
  assert.strictEqual(st.length, 1);
  assert.strictEqual(st[0].v, "credential store locked — unlock before spawn");
  assert.strictEqual(st[0].tone, "warn");
});

test("reach rows: a locked store is silent for a profile with no binding, an unlocked one, a keychain", () => {
  const locked = creds({ store: { initialized: true, locked: true, platform: "linux" } });
  const bare = { name: "p", claude: true, runtime: "box" };
  assert.strictEqual(byK(reachRows({ profile: bare, tier: "box", cwd: "~/x", meta, creds: locked }), "Store").length, 0);
  assert.strictEqual(byK(reachRows({ profile: sre, tier: "box", cwd: "~/x", meta, creds: creds() }), "Store").length, 0);
  const mac = creds({ store: { initialized: true, locked: true, platform: "darwin" } });
  assert.strictEqual(byK(reachRows({ profile: sre, tier: "box", cwd: "~/x", meta, creds: mac }), "Store").length, 0);
});

test("reach rows: host reaches the whole account and is not contained", () => {
  const rows = reachRows({ profile: { name: "claude", runtime: "host", claude: true }, tier: "host", cwd: "~/x", meta, creds: null });
  assert.strictEqual(byK(rows, "Files")[0].v, "your whole user account");
  assert.strictEqual(byK(rows, "Websites")[0].v, "not contained");
  assert.strictEqual(byK(rows, "AWS").length, 0);
});

test("reach rows: containment is never coloured (D23): host rows carry no tone; red is only the PROD flag", () => {
  const host = reachRows({ profile: { name: "claude", runtime: "host", claude: true }, tier: "host", cwd: "~/x" });
  for (const r of host) assert.ok(!r.tone, r.k + " must be neutral");
  const box = reachRows({ profile: sre, tier: "box", cwd: "~/x", meta, creds: creds() });
  for (const r of box) assert.ok(!r.tone, r.k);
  assert.ok(!/\.sr-row[^{]*\{[^}]*--red/.test(read("desktop.css")));
});

test("reach rows: network open, named account, tokens, non-claude has no Account row", () => {
  const rows = reachRows({
    profile: { claude: true, account: "work", network: "open", tokens: ["npm"] }, tier: "box", cwd: "~/x", meta, creds: null,
  });
  assert.strictEqual(byK(rows, "Websites")[0].v, "any public website");
  assert.strictEqual(byK(rows, "Account")[0].v, "work");
  assert.strictEqual(byK(rows, "Tokens")[0].v, "npm");
  assert.strictEqual(byK(reachRows({ profile: { name: "codex" }, tier: "box", cwd: "~/x" }), "Account").length, 0);
});

test("reach rows: nothing at all is still a list, never a throw", () => {
  assert.ok(Array.isArray(reachRows({})));
  assert.ok(Array.isArray(reachRows()));
});

test("pickSpawnProfile: the last used one when it still exists", () => {
  const ps = [{ name: "bash" }, { name: "claude" }, { name: "sre" }];
  assert.strictEqual(pickSpawnProfile(ps, { agent: "sre" }, "bash"), "sre");
});

test("pickSpawnProfile: never the shell profile when another exists", () => {
  const ps = [{ name: "bash" }, { name: "claude" }, { name: "sre" }];
  assert.strictEqual(pickSpawnProfile(ps, { agent: "bash" }, "bash"), "claude", "last used was the shell");
  assert.strictEqual(pickSpawnProfile(ps, null, "bash"), "claude", "no last used");
  assert.strictEqual(pickSpawnProfile(ps, { agent: "gone" }, "bash"), "claude", "last used no longer exists");
});

test("pickSpawnProfile: only the shell profile exists, or nothing", () => {
  assert.strictEqual(pickSpawnProfile([{ name: "bash" }], null, "bash"), "bash");
  assert.strictEqual(pickSpawnProfile([], null, "bash"), "");
  assert.strictEqual(pickSpawnProfile(undefined, null, ""), "");
});

const WS = [{ path: "/home/u/proj", label: "~/proj", boxable: true }];

test("pickSpawnCwd: the last spawn of ANOTHER profile is not prefilled", () => {
  const last = { agent: "bash", cwd: "~/ab-trust-verify/ws-host" };
  const cwd = pickSpawnCwd({ profile: { name: "claude" }, last, workspaces: WS, tier: "box" });
  assert.notStrictEqual(cwd, "~/ab-trust-verify/ws-host");
  assert.strictEqual(cwd, "/home/u/proj", "falls to the first usable workspace");
});

test("pickSpawnCwd: the same profile's last directory, the profile default beating it", () => {
  const last = { agent: "claude", cwd: "/home/u/other" };
  assert.strictEqual(pickSpawnCwd({ profile: { name: "claude" }, last, workspaces: WS, tier: "box" }), "/home/u/other");
  assert.strictEqual(pickSpawnCwd({ profile: { name: "claude", default_cwd: "/home/u/d" }, last, workspaces: WS, tier: "box" }), "/home/u/d");
});

test("pickSpawnCwd: nothing usable is an empty string", () => {
  assert.strictEqual(pickSpawnCwd({ profile: { name: "claude" }, last: null, workspaces: [], tier: "box" }), "");
});

test("name placeholder is the workspace's last component", () => {
  assert.strictEqual(spawnNamePlaceholder("/home/u/culipulse"), "auto: culipulse");
  assert.strictEqual(spawnNamePlaceholder("~/culipulse/"), "auto: culipulse");
  assert.strictEqual(spawnNamePlaceholder(""), "auto: working dir name");
});

test("the pure module touches no DOM and no network", () => {
  const src = require("node:fs").readFileSync(require("node:path").join(__dirname, "../static/spawnpreview.js"), "utf8");
  assert.ok(!/document\.|window\.|fetch\(|innerHTML/.test(src));
});

const fs = require("node:fs");
const path = require("node:path");
const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

test("the DOM half draws every server string through textContent only", () => {
  assert.ok(!/innerHTML|insertAdjacentHTML|outerHTML/.test(read("spawnpanel.js")));
});

test("index.html: the desktop nodes exist and the scripts load in dependency order", () => {
  const html = read("index.html");
  for (const id of ["spawn-plist", "spawn-reach", "spawn-foot-hint", "spawn-agent-row"]) assert.ok(html.includes('id="' + id + '"'), id);
  const at = (f) => html.indexOf('<script src="/' + f + '"></script>');
  assert.ok(at("tier.js") > 0 && at("tier.js") < at("spawnpreview.js"));
  assert.ok(at("spawnpreview.js") < at("spawnpanel.js") && at("spawnpanel.js") < at("app.js"));
});

test("base CSS hides the desktop-only nodes, so a phone never draws them (the reach box is the phone's too, #143)", () => {
  const css = read("app.css");
  assert.match(css, /#spawn-plist,\s*#spawn-foot-hint,\s*\.spawn-lbl-model\s*\{\s*display:\s*none;\s*\}/);
});

test("Ctrl/Cmd+Enter is wired on the whole spawn form, not only the first message", () => {
  const app = read("app.js");
  assert.match(app, /\$\("spawn"\)\.addEventListener\("keydown", spawnSubmitKey\);/);
  assert.match(read("spawnopts.js"), /function spawnSubmitKey\(e\) \{\s*if \(!isSubmitHotkey\(e, IS_MAC\)\) return;/);
  assert.ok(!/\$\("spawn-prompt"\)\.addEventListener\("keydown"/.test(app));
});

test("hotkey from the workspace field spawns only when it shows the directory in use", () => {
  assert.strictEqual(spawnHotkeyAction({ text: "/home/u/proj", cwd: "/home/u/proj", listOpen: false }), "submit");
  assert.strictEqual(spawnHotkeyAction({ text: " /home/u/proj ", cwd: "/home/u/proj", listOpen: false }), "submit");
  assert.strictEqual(spawnHotkeyAction({ text: "", cwd: "", listOpen: false }), "submit");
});

test("hotkey from the workspace field picks/resolves instead of spawning in the wrong directory", () => {
  // a fuzzy query typed over a resolved directory: the picker's value still holds the old one
  assert.strictEqual(spawnHotkeyAction({ text: "culi", cwd: "/home/u/old", listOpen: false }), "pick");
  assert.strictEqual(spawnHotkeyAction({ text: "~/proj", cwd: "/home/u/proj", listOpen: false }), "pick");
  // an open list with a highlighted row takes that row, even when the text matches
  assert.strictEqual(spawnHotkeyAction({ text: "/home/u/proj", cwd: "/home/u/proj", listOpen: true, highlighted: true }), "pick");
  assert.strictEqual(spawnHotkeyAction({}), "submit");
});

test("the picker's keydown ignores Ctrl/Cmd+Enter so the form hotkey is the only handler, and it asks the guard", () => {
  const app = read("app.js");
  const src = read("wspicker.js");
  const body = src.slice(src.indexOf("function onKeydown"), src.indexOf("function enter"));
  assert.match(body, /if \(e\.ctrlKey \|\| e\.metaKey\) return;/);
  assert.ok(body.indexOf("e.ctrlKey || e.metaKey") < body.indexOf("e.preventDefault();\n    enter();"));
  assert.match(app, /spawnHotkeyAction\(\{ text: \$\("spawn-ws-input"\)\.value, cwd: getCwd\(\)/);
});

// #20 review: a list left open (tabbing past the field opens it) must not block
// a submit from another field when the field already shows the directory in use.
test("a settled field submits with its list open and nothing highlighted", () => {
  assert.strictEqual(spawnHotkeyAction({ text: "/home/u/proj", cwd: "/home/u/proj", listOpen: true, highlighted: false }), "submit");
  assert.strictEqual(spawnHotkeyAction({ text: "", cwd: "", listOpen: true }), "submit");
  assert.strictEqual(spawnHotkeyAction({ text: "culi", cwd: "/home/u/proj", listOpen: true }), "pick");
});

// #20: the Spawn button and every other submit (hotkey from any field, Retry
// after unlock) go through the form's submit handler, so the guard lives there.
test("every submit of the spawn form asks the guard before spawning", () => {
  const app = read("app.js");
  const at = app.indexOf('$("spawn").addEventListener("submit"');
  assert.ok(at > 0);
  const body = app.slice(at, app.indexOf("spawnBusy = true;", at));
  assert.match(body, /spawnHotkeyAction\(\{ text: \$\("spawn-ws-input"\)\.value, cwd: getCwd\(\), listOpen: spawnWsPicker\.isOpen\(\), highlighted: spawnWsPicker\.highlighted\(\) \}\) === "pick"/);
  assert.match(body, /spawnWsPicker\.settle\(\);\s*return;/);
  const src = read("wspicker.js");
  const settle = src.slice(src.indexOf("function settle"), src.indexOf("function destroy"));
  assert.match(settle, /enter\(\);/);
});

// A legacy inline AWS binding (profile.aws_inline: name, prod, elevate_max_minutes)
// is shown like a named connection everywhere the dialog summarises reach.
const legacy = { name: "legacy", runtime: "box", bin: "claude", claude: true, aws_inline: { name: "legacy-prod", prod: true, elevate_max_minutes: 30 } };

test("touch line: an inline AWS binding is named like a connection", () => {
  assert.strictEqual(profileTouchLine(legacy), "aws legacy-prod");
  assert.strictEqual(profileTouchLine({ runtime: "box", aws_connections: ["a"], aws_inline: { name: "b" } }), "aws a, b");
  assert.strictEqual(profileTouchLine({ runtime: "box", aws_inline: {} }), "", "an unnamed inline entry is left out, never guessed");
});

test("reach rows: an inline AWS binding gets an AWS row with its PROD flag and elevate window", () => {
  const rows = reachRows({ profile: legacy, tier: "box", cwd: "~/x", meta: null, creds: null });
  const aws = byK(rows, "AWS");
  assert.strictEqual(aws.length, 1);
  assert.strictEqual(aws[0].v, "legacy-prod · read · write only after you elevate (max 30 min)");
  assert.strictEqual(aws[0].name, "legacy-prod");
  assert.strictEqual(aws[0].prod, true);
  const plain = reachRows({ profile: { claude: true, aws_inline: { name: "old" } }, tier: "box", cwd: "~/x" });
  assert.strictEqual(byK(plain, "AWS")[0].v, "old · read only");
  assert.ok(!byK(plain, "AWS")[0].prod);
});

test("reach rows: a locked store warns for a profile whose only binding is the inline AWS one", () => {
  const locked = creds({ store: { initialized: true, locked: true, platform: "linux" } });
  const rows = reachRows({ profile: legacy, tier: "box", cwd: "~/x", meta: null, creds: locked });
  assert.strictEqual(byK(rows, "Store").length, 1);
});

test("reach rows: an sso_direct connection says so and never claims write after elevate", () => {
  const p = { runtime: "box", bin: "claude", claude: true, aws_connections: ["sbx"], network: "allowlist" };
  const rows = reachRows({ profile: p, tier: "box", cwd: "/w",
    meta: { aws_connections: [{ name: "sbx", prod: false, write_capable: false, mode: "sso_direct" }] },
    creds: { store: { initialized: true, locked: false, platform: "linux" }, aws: [{ name: "sbx", mode: "sso_direct" }] } });
  assert.deepStrictEqual(byK(rows, "AWS").map((r) => r.v), ["sbx · read only · SSO role directly"]);
  // the credentials list alone is enough when meta lacks the entry
  const r2 = reachRows({ profile: p, tier: "box", cwd: "/w", meta: {}, creds: { aws: [{ name: "sbx", mode: "sso_direct" }] } });
  assert.strictEqual(byK(r2, "AWS")[0].v, "sbx · read only · SSO role directly");
  // assume_role entries are unchanged
  const r3 = reachRows({ profile: p, tier: "box", cwd: "/w", meta: { aws_connections: [{ name: "sbx" }] }, creds: { aws: [{ name: "sbx" }] } });
  assert.strictEqual(byK(r3, "AWS")[0].v, "sbx · read only");
});

test("reach rows: an inline sso_direct binding ends with the mode label", () => {
  const p = { runtime: "box", bin: "claude", claude: true, network: "allowlist", aws_inline: { name: "sbx", mode: "sso_direct" } };
  const rows = reachRows({ profile: p, tier: "box", cwd: "/w", meta: null, creds: { store: { initialized: true, locked: false, platform: "linux" }, aws: [] } });
  assert.strictEqual(byK(rows, "AWS")[0].v, "sbx · read only · SSO role directly");
  const q = { ...p, aws_inline: { name: "old" } };
  const rows2 = reachRows({ profile: q, tier: "box", cwd: "/w", meta: null, creds: { store: { initialized: true, locked: false, platform: "linux" }, aws: [] } });
  assert.strictEqual(byK(rows2, "AWS")[0].v, "old · read only");
});

test("reach rows: a private copy names the read-only original right after Files", () => {
  const rows = reachRows({ profile: { clone_of: "/h/r" }, tier: "box", cwd: "~/box-clones/r" });
  assert.deepStrictEqual(rows[1], { k: "Original", id: "original", v: "/h/r/.git read-only · the box cannot change your history", path: "/h/r/.git" });
  assert.strictEqual(rows[0].k, "Files");
});

test("reach rows: no Original row on the host tier or without a copy", () => {
  assert.strictEqual(byK(reachRows({ profile: { clone_of: "/h/r" }, tier: "host" }), "Original").length, 0);
  assert.strictEqual(byK(reachRows({ profile: {}, tier: "box", cwd: "~/x" }), "Original").length, 0);
});

const cloneProf = { clone_of: "/home/u/repo", default_cwd: "/home/u/clones/repo", clone_share: ["notes"], auto_return: true };

test("reachRows with clone:false drops Original, clone shares and Work home", () => {
  const rows = reachRows({ profile: cloneProf, tier: "box", clone: false, cwd: "~/repo" });
  assert.strictEqual(byK(rows, "Original").length, 0);
  assert.strictEqual(byK(rows, "Work home").length, 0);
  const reads = byK(rows, "Reads");
  assert.ok(reads.every((r) => !r.v.includes("notes")), "the clone shares are not read in place");
  assert.ok(!JSON.stringify(rows).includes("notes"));
});

test("reachRows with clone:true adds Work home after Original", () => {
  const had = Object.prototype.hasOwnProperty.call(globalThis, "window"), prev = globalThis.window;
  globalThis.window = { HOME_DIR: "/home/u" }; // shortPath writes home as ~
  try {
    workHomeRows();
  } finally {
    if (had) globalThis.window = prev; else delete globalThis.window;
  }
});

function workHomeRows() {
  const keys = (o) => reachRows(Object.assign({ tier: "box", clone: true, cwd: "~/clones/repo" }, o)).map((r) => r.k);
  const rows = reachRows({ profile: cloneProf, tier: "box", clone: true, cwd: "~/clones/repo" });
  const k = rows.map((r) => r.k);
  assert.strictEqual(k[k.indexOf("Original") + 1], "Work home");
  assert.strictEqual(byK(rows, "Work home")[0].v, "as box/<branch> branches in ~/repo");
  const off = reachRows({ profile: { ...cloneProf, auto_return: undefined }, tier: "box", clone: true, cwd: "~/clones/repo" });
  assert.strictEqual(byK(off, "Work home")[0].v, "work stays in the copy (auto-return off)");
  const pr = reachRows({ profile: { ...cloneProf, github_write: true }, tier: "box", clone: true, cwd: "~/clones/repo" });
  assert.ok(byK(pr, "Work home")[0].v.startsWith("work"), byK(pr, "Work home")[0].v);
  assert.deepStrictEqual(keys({ profile: {} }).filter((x) => x === "Work home"), [], "no copy, no Work home");
}

test("reachRows with clone undefined is today's", () => {
  const o = { profile: cloneProf, tier: "box", cwd: "~/clones/repo" };
  const rows = reachRows(o);
  assert.deepStrictEqual(rows, reachRows(Object.assign({}, o, { clone: undefined })));
  assert.strictEqual(rows[1].k, "Original");
  assert.strictEqual(byK(rows, "Work home").length, 0);
  assert.ok(byK(rows, "Reads")[0].v.includes("notes"));
});

test("ghReachValue: read, read and write, and personal access token wording", () => {
  assert.strictEqual(ghReachValue(["culiops"], false, false), "culiops/* · read, 1-hour tokens");
  assert.strictEqual(ghReachValue(["culiops"], true, false), "culiops/* · read and write, 1-hour tokens");
  assert.strictEqual(ghReachValue(["culiops"], true, true), "culiops/* · personal access token: what the token allows");
  assert.strictEqual(ghReachValue(["a", "b"], false, false), "a/*, b/* · read, 1-hour tokens");
});

test("reach rows: a write App and a PAT binding say so on the GitHub row", () => {
  const wr = reachRows({ profile: { ...sre, github_write: true }, tier: "box", cwd: "~/x", meta, creds: creds() });
  assert.strictEqual(byK(wr, "GitHub")[0].v, "culiops/* · read and write, 1-hour tokens");
  const pat = reachRows({ profile: { ...sre, github_write: true, github_pat: true }, tier: "box", cwd: "~/x", meta, creds: creds() });
  assert.strictEqual(byK(pat, "GitHub")[0].v, "culiops/* · personal access token: what the token allows");
});

// The BRIEF's aws-ops profile (profile-mockups/BRIEF.md, "Truth-shaped data"): the
// one fixture the read view and New session must both draw from reachModel.
const awsOps = {
  name: "aws-ops", runtime: "box", bin: "claude", claude: true,
  aws_connections: ["prod-read", "staging-read"],
  github_owners: ["culiops"],
  github_repos: [{ owner: "culiops", repos: ["payments-api"] }],
  github_permissions: { contents: "read", pull_requests: "read", issues: "read", metadata: "read" },
  tokens: ["grafana-prod", "sentry-staging"],
  context_paths: ["/home/you/other-repo/docs"],
  egress_allow: ["api.example.com", "*.example.org"],
  network: "allowlist",
};
const awsOpsMeta = {
  aws_connections: [
    { name: "prod-read", prod: true, write_capable: true, account_id: "222222222222", region: "eu-west-1" },
    { name: "staging-read", prod: false, write_capable: false, account_id: "111111111111", region: "eu-west-1" },
  ],
  static_tokens: [
    { name: "grafana-prod", prod: true, description: "Grafana service account", env: ["GRAFANA_SERVICE_ACCOUNT_TOKEN"], hosts: [{ host: "grafana.acme.example.com", port: 443 }] },
    { name: "sentry-staging", description: "", env: ["SENTRY_ACCESS_TOKEN"], hosts: [{ host: "sentry.io", port: 443 }] },
  ],
};
const awsOpsCreds = () => creds({ aws: [{ name: "prod-read", prod: true, elevate: { max_minutes: 30 } }, { name: "staging-read" }] });
const awsOpsIn = (over) => Object.assign({ profile: awsOps, tier: "box", cwd: "~/work/payments-api", meta: awsOpsMeta, creds: awsOpsCreds(), bundleImports: true }, over);
const pick = (it, keys) => Object.fromEntries(keys.map((k) => [k, it[k]]));

test("reachModel lists aws-ops as the mockup does", () => {
  const m = reachModel(awsOpsIn());
  assert.deepStrictEqual(m.cloud.map((i) => i.kind), ["AWS", "AWS", "GitHub", "Token", "Token"]);
  assert.deepStrictEqual(pick(m.cloud[0], ["kind", "name", "tag", "sub", "scope", "missing"]), {
    kind: "AWS", name: "prod-read", tag: "PROD", sub: "account 222222222222, eu-west-1",
    scope: "Read only. Write only after you grant a window, max 30 min.", missing: false,
  });
  assert.deepStrictEqual(pick(m.cloud[1], ["name", "tag", "sub", "scope"]), { name: "staging-read", tag: "", sub: "account 111111111111, eu-west-1", scope: "Read only" });
  assert.deepStrictEqual(pick(m.cloud[2], ["name", "tag", "sub", "scope"]), {
    name: "culiops", tag: "", sub: "repo payments-api", scope: "Read only: contents, pull requests, issues, metadata. 1-hour tokens.",
  });
  assert.deepStrictEqual(pick(m.cloud[3], ["name", "tag", "sub", "scope"]), {
    name: "grafana-prod", tag: "production", sub: "Grafana service account, GRAFANA_SERVICE_ACCOUNT_TOKEN", scope: "Reaches grafana.acme.example.com",
  });
  assert.deepStrictEqual(pick(m.cloud[4], ["name", "tag", "sub", "scope"]), { name: "sentry-staging", tag: "", sub: "SENTRY_ACCESS_TOKEN", scope: "Reaches sentry.io" });
  assert.strictEqual(m.tokenNote, "Long-lived; the agent can read it while it runs");

  assert.deepStrictEqual(m.reachable.map((i) => i.kind), ["Folder", "Files", "Domain", "Domain"]);
  assert.deepStrictEqual(pick(m.reachable[0], ["name", "scope"]), { name: "/home/you/other-repo/docs", scope: "Read only" });
  assert.deepStrictEqual(pick(m.reachable[1], ["name", "sub", "scope"]), {
    name: "CLAUDE.md imports", sub: "The files your CLAUDE.md pulls in with @", scope: "Read-only copies",
  });
  assert.deepStrictEqual(pick(m.reachable[2], ["name", "scope"]), { name: "api.example.com", scope: "HTTPS" });
  assert.deepStrictEqual(pick(m.reachable[3], ["name", "scope"]), { name: "*.example.org", scope: "HTTPS, its subdomains" });

  assert.strictEqual(m.network.line, "Internet only through CuliBox's proxy, HTTPS to hostnames");
  assert.strictEqual(m.network.sub, "Because this project holds cloud access and tokens, it is limited to Anthropic, AWS, GitHub and package registries, plus the websites and token hosts above.");
  assert.strictEqual(m.files, "~/work/payments-api read/write · nothing else on this machine");
  assert.strictEqual(m.original, "");
  assert.strictEqual(m.account, "default");
  assert.strictEqual(reachModel(awsOpsIn({ tier: "host" })).account, "default (~/.claude)");
  assert.strictEqual(m.store, null);
});

test("reachModel marks a bound name missing from meta, and never guesses its details", () => {
  const meta = { aws_connections: [awsOpsMeta.aws_connections[0]], static_tokens: [awsOpsMeta.static_tokens[0]] };
  const m = reachModel(awsOpsIn({ meta }));
  const staging = m.cloud.find((i) => i.name === "staging-read");
  assert.deepStrictEqual(pick(staging, ["kind", "missing", "tag", "sub", "scope"]), { kind: "AWS", missing: true, tag: "", sub: "", scope: "" });
  const sentry = m.cloud.find((i) => i.name === "sentry-staging");
  assert.strictEqual(sentry.missing, true);
  assert.strictEqual(sentry.scope, "");
  assert.strictEqual(m.cloud.find((i) => i.name === "prod-read").missing, false);
  assert.strictEqual(m.cloud.find((i) => i.name === "culiops").missing, false, "GitHub owners have no meta list to be absent from");
  assert.strictEqual(m.tokenNote, "Long-lived; the agent can read it while it runs", "a bound token is still a bound token");
  // No list in meta at all: nothing is known, so nothing is called missing.
  const none = reachModel(awsOpsIn({ meta: null }));
  assert.ok(none.cloud.every((i) => i.missing === false));
});

// A GitHub owner signs in with an App or a token entry. ProfileView carries neither name, so the caller that holds the
// stored profile says which login each owner uses (o.githubLogins, owner -> "app:<name>" | "token:<name>"); the model
// marks the owner when /api/meta no longer lists that login (spec 5.6 rule 2).
test("reachModel marks a GitHub owner whose App or token is no longer in meta, and keeps its place and repositories", () => {
  const meta = { ...awsOpsMeta, github_apps: ["acme-app"] };
  const gh = (o) => reachModel(awsOpsIn(o)).cloud.find((i) => i.kind === "GitHub");
  const gone = gh({ meta, githubLogins: { culiops: "app:acme-bot" } });
  assert.deepStrictEqual(pick(gone, ["name", "missing", "scope", "tag", "sub"]), { name: "culiops", missing: true, scope: "", tag: "", sub: "repo payments-api" });
  assert.deepStrictEqual(reachModel(awsOpsIn({ meta, githubLogins: { culiops: "app:acme-bot" } })).cloud.map((i) => i.name), ["prod-read", "staging-read", "culiops", "grafana-prod", "sentry-staging"], "the row keeps its place");
  assert.strictEqual(gh({ meta, githubLogins: { culiops: "app:acme-app" } }).missing, false);
  // A token owner: gone when /api/meta's static_tokens lacks the entry. Any defined entry counts (the server only asks that it is defined).
  assert.strictEqual(gh({ meta, githubLogins: { culiops: "token:gh-pat" } }).missing, true);
  assert.strictEqual(gh({ meta, githubLogins: { culiops: "token:grafana-prod" } }).missing, false);
  // The facts reachRows needs stay on the item.
  assert.deepStrictEqual(gone.facts, { write: false, pat: false });
  // Nothing known, nothing called missing: no login named, no github_apps list, no static_tokens list.
  assert.strictEqual(gh({ meta }).missing, false, "New session names no login");
  assert.strictEqual(gh({ meta: awsOpsMeta, githubLogins: { culiops: "app:acme-bot" } }).missing, false, "meta without github_apps");
  assert.strictEqual(gh({ meta: { ...meta, static_tokens: undefined }, githubLogins: { culiops: "token:gh-pat" } }).missing, false, "meta without static_tokens");
  assert.strictEqual(gh({ meta: null, githubLogins: { culiops: "app:acme-bot" } }).missing, false);
  assert.strictEqual(gh({ meta, githubLogins: { other: "app:acme-bot" } }).missing, false, "a login for another owner says nothing about this one");
});

test("reach rows (New session) are the same with or without a login map: the row keeps its words", () => {
  const meta = { ...awsOpsMeta, github_apps: [] };
  const plain = reachRows(awsOpsIn({ meta }));
  assert.deepStrictEqual(reachRows(awsOpsIn({ meta, githubLogins: { culiops: "app:acme-bot" } })), plain);
  assert.strictEqual(byK(plain, "GitHub")[0].v, "culiops/* · read, 1-hour tokens");
});

test("reachModel omits the imports item when bundling is off, imports are off, or the tier is host", () => {
  const kinds = (o) => reachModel(awsOpsIn(o)).reachable.map((i) => i.kind);
  assert.deepStrictEqual(kinds({ bundleImports: false }), ["Folder", "Domain", "Domain"]);
  assert.deepStrictEqual(kinds({ bundleImports: undefined }), ["Folder", "Domain", "Domain"]);
  assert.deepStrictEqual(kinds({ profile: { ...awsOps, imports_off: true } }), ["Folder", "Domain", "Domain"]);
  assert.deepStrictEqual(kinds({ tier: "host" }), [], "a host session has no folders, imports or domains to list");
});

test("reachModel: a private copy lists the paths shared from the original after the folders", () => {
  const m = reachModel(awsOpsIn({ profile: { ...awsOps, clone_of: "/h/k8s-gitops", clone_share: ["CLAUDE.md"] } }));
  // The b-clone shot's row: kind Files, the path, "From the original, read only". The CLAUDE.md imports item is
  // also a Files item, so the two are told apart by `original`, not by the kind string.
  assert.deepStrictEqual(m.reachable.map((i) => i.kind), ["Folder", "Files", "Files", "Domain", "Domain"]);
  assert.deepStrictEqual(pick(m.reachable[1], ["name", "scope", "original"]), { name: "CLAUDE.md", scope: "From the original, read only", original: true });
  assert.deepStrictEqual(pick(m.reachable[2], ["name", "original"]), { name: "CLAUDE.md imports", original: undefined });
  assert.strictEqual(m.original, "/h/k8s-gitops/.git read-only · the box cannot change your history");
});

test("reachModel: GitHub write permissions and a PAT are said in words", () => {
  const gh = (over) => reachModel(awsOpsIn({ profile: { ...awsOps, ...over } })).cloud.find((i) => i.kind === "GitHub");
  const write = gh({ github_write: true, github_permissions: { actions: "read", contents: "write", pull_requests: "write", issues: "read", metadata: "read" } });
  assert.strictEqual(write.scope, "Can write: contents, pull requests. Read only: actions, issues, metadata. 1-hour tokens.");
  const only = gh({ github_write: true, github_permissions: { contents: "write" } });
  assert.strictEqual(only.scope, "Can write: contents. 1-hour tokens.");
  const pat = gh({ github_write: true, github_pat: true });
  assert.strictEqual(pat.scope, "Personal access token, not narrowed by CuliBox: it reaches whatever the token allows.");
  const many = gh({ github_repos: [{ owner: "culiops", repos: ["a", "b"] }] });
  assert.strictEqual(many.sub, "repo a, b");
  const bare = gh({ github_repos: undefined, github_permissions: undefined });
  assert.deepStrictEqual(pick(bare, ["sub", "scope"]), { sub: "", scope: "1-hour tokens." }, "no repos or permissions sent: left out, not guessed");
});

test("reachModel: an sso_direct connection, a port, a missing window and the old-style AWS setting", () => {
  const p = { claude: true, aws_connections: ["sbx"], aws_inline: { name: "legacy-prod", prod: true, elevate_max_minutes: 30 }, tokens: ["t"] };
  const meta = {
    aws_connections: [{ name: "sbx", mode: "sso_direct", account_id: "333333333333", region: "us-east-1" }],
    static_tokens: [{ name: "t", description: "Custom", env: ["A", "B"], hosts: [{ host: "h.example.com", port: 8443 }, { host: "i.example.com", port: 443 }] }],
  };
  const m = reachModel({ profile: p, tier: "box", cwd: "~/x", meta, creds: null });
  assert.deepStrictEqual(m.cloud.map((i) => i.kind), ["AWS", "Old-style AWS", "Token"]);
  assert.strictEqual(m.cloud[0].scope, "Read only. Uses the SSO role directly.");
  assert.deepStrictEqual(pick(m.cloud[1], ["name", "tag", "scope"]), { name: "legacy-prod", tag: "PROD", scope: "Read only. Write only after you grant a window, max 30 min." });
  assert.strictEqual(m.cloud[2].sub, "Custom, A, B");
  assert.strictEqual(m.cloud[2].scope, "Reaches h.example.com:8443, i.example.com");
  // On Host nothing holds a token to its hosts: they are what it is for, not what it is limited to.
  assert.strictEqual(reachModel({ profile: p, tier: "host", cwd: "~/x", meta, creds: null }).cloud[2].scope, "For h.example.com:8443, i.example.com");
  const noWindow = reachModel({ profile: { aws_connections: ["prod-read"] }, tier: "box", meta: awsOpsMeta, creds: null });
  assert.strictEqual(noWindow.cloud[0].scope, "Read only. Write only after you grant a window.", "no credentials answer: no window length invented");
});

test("reachModel: the network sentence, an open posture shown plainly, and no network block on host or without a posture", () => {
  const net = (over, tier) => reachModel(awsOpsIn({ profile: { ...awsOps, ...over }, tier })).network;
  assert.strictEqual(net({ network: "open" }).line, "Internet only through CuliBox's proxy, HTTPS to hostnames");
  assert.strictEqual(net({ network: "open" }).sub, "Any public website (Allow any public website is on).");
  assert.strictEqual(net({ network: "" }), null);
  assert.strictEqual(net({}, "host"), null);
});

// Three postures, told apart by what the profile holds (the approved b-aws, b-created
// shots and internal/egress: an unbound box is the proxy's open mode, any public host on 443).
test("reachModel: nothing bound says any public website, not an allowlist (b-created)", () => {
  const bare = { name: "payments-readonly", runtime: "box", bin: "claude", claude: true, network: "open" };
  const m = reachModel({ profile: bare, tier: "box", cwd: "~/work/payments-api", meta: awsOpsMeta, creds: null, bundleImports: true });
  assert.deepStrictEqual(m.cloud, []);
  assert.deepStrictEqual(m.network, {
    line: "Any public website over HTTPS, through CuliBox's proxy",
    sub: "A list of websites starts once it holds cloud access or a token. Private, tailnet and host addresses stay blocked.",
    open: true,
  });
  // The same unbound profile with a domain of its own listed: still nothing is bound.
  assert.strictEqual(reachModel({ profile: { ...bare, egress_allow: ["api.example.com"] }, tier: "box" }).network.line, "Any public website over HTTPS, through CuliBox's proxy");
  // The New session row is unchanged: an unbound box is open.
  assert.deepStrictEqual(byK(reachRows({ profile: bare, tier: "box", cwd: "~/x" }), "Websites"), [{ k: "Websites", id: "websites", v: "any public website" }]);
});

test("reachModel: egress_open on a bound profile says all internet hosts, plainly", () => {
  // Bound (AWS, GitHub or a token) and open: the profile lifted its allowlist.
  for (const bound of [{ aws_connections: ["prod-read"] }, { github_owners: ["culiops"] }, { tokens: ["sentry-staging"] }, { aws_inline: { name: "legacy" } }]) {
    const n = reachModel({ profile: { claude: true, network: "open", ...bound }, tier: "box", meta: awsOpsMeta }).network;
    assert.deepStrictEqual(n, { line: "Internet only through CuliBox's proxy, HTTPS to hostnames", sub: "Any public website (Allow any public website is on).", open: true }, JSON.stringify(bound));
  }
  // A bound name that no longer exists in Credentials is still bound.
  assert.strictEqual(reachModel({ profile: { network: "open", tokens: ["gone"] }, tier: "box", meta: awsOpsMeta }).network.sub, "Any public website (Allow any public website is on).");
});

test("reachModel: any credential bound gives the allowlist sentence, whatever it is bound to", () => {
  for (const bound of [{ aws_connections: ["prod-read"] }, { github_owners: ["culiops"] }, { tokens: ["sentry-staging"] }]) {
    const n = reachModel({ profile: { claude: true, network: "allowlist", ...bound }, tier: "box", meta: awsOpsMeta }).network;
    assert.strictEqual(n.line, "Internet only through CuliBox's proxy, HTTPS to hostnames");
    assert.match(n.sub, /^Because this project holds cloud access and tokens, it is limited to Anthropic, AWS, GitHub and package registries/);
    assert.strictEqual(n.open, false);
  }
});

test("reachModel: the store lock and the account", () => {
  const locked = creds({ store: { initialized: true, locked: true, platform: "linux" } });
  const m = reachModel(awsOpsIn({ creds: locked, profile: { ...awsOps, account: "work" } }));
  assert.deepStrictEqual(m.store, { v: "credential store locked — unlock before spawn", tone: "warn" });
  assert.strictEqual(m.account, "work");
  assert.strictEqual(reachModel({ profile: { name: "codex" }, tier: "box" }).account, "");
  assert.strictEqual(reachModel({ profile: {}, tier: "host" }).files, "your whole user account");
  assert.deepStrictEqual(reachModel(), reachModel({}), "nothing at all is still a model, never a throw");
});

test("reachRows keeps today's rows and appends Reads, Imports, Websites", () => {
  const rows = reachRows(awsOpsIn());
  assert.deepStrictEqual(rows.map((r) => r.k), ["Files", "AWS", "AWS", "GitHub", "Tokens", "Reads", "Imports", "Websites", "Account"]);
  assert.strictEqual(byK(rows, "AWS")[0].v, "prod-read · read · write only after you elevate (max 30 min)");
  assert.strictEqual(byK(rows, "AWS")[0].prod, true);
  assert.strictEqual(byK(rows, "AWS")[1].v, "staging-read · read only");
  assert.strictEqual(byK(rows, "GitHub")[0].v, "culiops/* · read, 1-hour tokens");
  assert.strictEqual(byK(rows, "Tokens")[0].v, "grafana-prod, sentry-staging");
  assert.deepStrictEqual(byK(rows, "Reads")[0], { k: "Reads", id: "reads", v: "/home/you/other-repo/docs", path: "/home/you/other-repo/docs" });
  assert.deepStrictEqual(byK(rows, "Imports")[0], { k: "Imports", id: "imports", v: "CLAUDE.md imports, read-only copies" });
  // One Websites row (spec §6 words, F12): the built-in list plus the project's own websites and its tokens' hosts, the same set the
  // summary line counts ("websites: built-in list + 4").
  assert.deepStrictEqual(byK(rows, "Websites"), [{ k: "Websites", id: "websites", v: "built-in list + api.example.com, *.example.org, grafana.acme.example.com, sentry.io" }]);
  assert.strictEqual(reachSummary(awsOpsIn()).map((p) => p.t).pop(), "websites: built-in list + 4");
  // L1: the hosts the bindings add (the view's binding_hosts: a connection's or the legacy AWS binding's egress_allow, the GitHub
  // binding's, the tokens' hosts) are listed and counted too, each once, so the row matches what the proxy allows.
  const bound = awsOpsIn({ profile: { ...awsOps, binding_hosts: ["conn-extra.example.com", "sentry.io", "gh-extra.example.com"] } });
  assert.deepStrictEqual(byK(reachRows(bound), "Websites")[0].v,
    "built-in list + api.example.com, *.example.org, conn-extra.example.com, sentry.io, gh-extra.example.com, grafana.acme.example.com");
  assert.strictEqual(reachSummary(bound).map((p) => p.t).pop(), "websites: built-in list + 6");
  for (const r of rows) assert.doesNotMatch(r.k + " " + r.v, /Domain|Network|allowlist/, "no old word: " + r.k);
  // egress_open on a bound profile: any public website; no posture (an old view) with a website listed: the list alone.
  assert.strictEqual(byK(reachRows(awsOpsIn({ profile: { ...awsOps, network: "open" } })), "Websites")[0].v, "any public website");
  assert.deepStrictEqual(byK(reachRows({ profile: { egress_allow: ["api.example.com"] }, tier: "box", cwd: "~/x" }), "Websites"), [{ k: "Websites", id: "websites", v: "api.example.com" }]);
  // Reads is folders and the original's shared paths, in one list.
  const copy = reachRows(awsOpsIn({ profile: { ...awsOps, clone_of: "/h/r", clone_share: ["CLAUDE.md", "docs"] } }));
  assert.strictEqual(byK(copy, "Reads")[0].v, "/home/you/other-repo/docs, CLAUDE.md, docs");
  // The original's files are not the CLAUDE.md imports item: no Imports row unless that item is there.
  const noImports = reachRows(awsOpsIn({ bundleImports: false, profile: { ...awsOps, clone_of: "/h/r", clone_share: ["CLAUDE.md"] } }));
  assert.strictEqual(byK(noImports, "Reads")[0].v, "/home/you/other-repo/docs, CLAUDE.md");
  assert.strictEqual(byK(noImports, "Imports").length, 0);
  assert.strictEqual(byK(copy, "Imports").length, 1);
  // Without bundleImports the Imports row never appears; on host none of the three do.
  assert.strictEqual(byK(reachRows(awsOpsIn({ bundleImports: false })), "Imports").length, 0);
  const host = reachRows(awsOpsIn({ tier: "host" }));
  for (const k of ["Reads", "Imports"]) assert.strictEqual(byK(host, k).length, 0, k);
  assert.deepStrictEqual(byK(host, "Websites"), [{ k: "Websites", id: "websites", v: "not contained" }], "one Websites row on host, no list");
});

test("reachModel text never contains arn: or a token value", () => {
  const dirty = creds({
    aws: [{ name: "prod-read", prod: true, role_arn: "arn:aws:iam::222222222222:role/prod", elevate: { role_arn: "arn:aws:iam::222222222222:role/write", max_minutes: 30 } }],
  });
  const meta = {
    aws_connections: awsOpsMeta.aws_connections.map((c) => ({ ...c, role_arn: "arn:aws:iam::" + c.account_id + ":role/x", source_profile: "sso-secret-profile" })),
    static_tokens: awsOpsMeta.static_tokens.map((t) => ({ ...t, value: "ghp_SECRETVALUE", ref: "keychain:SECRETREF" })),
  };
  const o = awsOpsIn({ creds: dirty, meta });
  const text = JSON.stringify(reachModel(o)) + JSON.stringify(reachRows(o));
  assert.ok(!/arn:/i.test(text), "no ARN");
  assert.ok(!/SECRETVALUE|SECRETREF|sso-secret-profile/.test(text), "no token value, reference or source profile");
});

// The red PROD flag is a safety signal: credentials alone may know a connection is
// prod (meta lists nothing yet, e.g. awscEntries is [] before /api/meta answers).
test("reachRows keeps PROD from credentials when meta lacks the connection", () => {
  const p = { claude: true, aws_connections: ["culipulse-prod"] };
  const c = creds({ aws: [{ name: "culipulse-prod", prod: true, elevate: { max_minutes: 60 } }] });
  for (const meta of [{ aws_connections: [] }, {}, null]) {
    const aws = byK(reachRows({ profile: p, tier: "box", cwd: "~/x", meta, creds: c }), "AWS")[0];
    assert.strictEqual(aws.prod, true, JSON.stringify(meta));
    assert.strictEqual(aws.v, "culipulse-prod · read · write only after you elevate (max 60 min)");
  }
  // The model keeps its blank-for-missing rule for display, yet the fact is not lost.
  const m = reachModel({ profile: p, tier: "box", meta: { aws_connections: [] }, creds: c });
  assert.deepStrictEqual(pick(m.cloud[0], ["missing", "tag"]), { missing: true, tag: "" });
  assert.strictEqual(m.cloud[0].facts.prod, true);
  // Not prod anywhere: no flag.
  const plain = byK(reachRows({ profile: p, tier: "box", meta: { aws_connections: [] }, creds: creds({ aws: [{ name: "culipulse-prod" }] }) }), "AWS")[0];
  assert.ok(!plain.prod);
});

// --- Task 7 (#173): where the workspace came from, and the help line that says so (F38, M4.1, M4.2) ------

test("spawnCwdChoice: the profile's own default wins and says so", () => {
  const last = { agent: "claude", cwd: "/home/u/other" };
  assert.deepStrictEqual(spawnCwdChoice({ profile: { name: "claude", default_cwd: "/home/u/d" }, last, workspaces: WS, tier: "box" }), { cwd: "/home/u/d", source: "profile" });
});

test("spawnCwdChoice: the same profile's last directory is the 'last' source", () => {
  const last = { agent: "claude", cwd: "/home/u/p" };
  assert.deepStrictEqual(spawnCwdChoice({ profile: { name: "claude" }, last, workspaces: WS, tier: "box" }), { cwd: "/home/u/p", source: "last" });
});

test("spawnCwdChoice with skipScratch (the desktop): a last directory under /tmp is not prefilled; the default workspace is", () => {
  const last = { agent: "claude", cwd: "/tmp/claude-1001/x" };
  const got = spawnCwdChoice({ profile: { name: "claude" }, last, workspaces: WS, tier: "box", skipScratch: true });
  assert.deepStrictEqual(got, { cwd: "/home/u/proj", source: "default" });
  // /tmp itself, a nested path and a trailing slash are all under /tmp; /tmpfoo and /var/tmp are not.
  for (const c of ["/tmp", "/tmp/", "/tmp/a/b"]) assert.strictEqual(spawnCwdChoice({ profile: { name: "claude" }, last: { agent: "claude", cwd: c }, workspaces: WS, tier: "box", skipScratch: true }).source, "default", c);
  for (const c of ["/tmpfoo/x", "/var/tmp/x", "/home/u/tmp"]) assert.strictEqual(spawnCwdChoice({ profile: { name: "claude" }, last: { agent: "claude", cwd: c }, workspaces: WS, tier: "box", skipScratch: true }).source, "last", c);
});

test("spawnCwdChoice without skipScratch (the phone): a /tmp last directory is prefilled exactly as before", () => {
  const profile = { name: "claude" };
  for (const c of ["/tmp/claude-1001/x", "/tmp", "/tmp/", "/tmp/a/b"]) {
    const last = { agent: "claude", cwd: c };
    for (const flag of [undefined, false]) {
      const o = { profile, last, workspaces: WS, tier: "box" };
      if (flag !== undefined) o.skipScratch = flag;
      assert.deepStrictEqual(spawnCwdChoice(o), { cwd: c, source: "last" }, c + " skipScratch " + flag);
      assert.strictEqual(pickSpawnCwd(o), c, c + " pickSpawnCwd");
    }
  }
  // Only the opt-in flag changes the answer: truthy-but-not-true values do not.
  assert.strictEqual(spawnCwdChoice({ profile, last: { agent: "claude", cwd: "/tmp/x" }, workspaces: WS, tier: "box", skipScratch: 1 }).source, "last");
});

test("spawnCwdChoice: the profile default still beats a /tmp last directory, with or without skipScratch", () => {
  const last = { agent: "claude", cwd: "/tmp/claude-1001/x" };
  for (const skipScratch of [true, false]) assert.deepStrictEqual(spawnCwdChoice({ profile: { name: "claude", default_cwd: "/home/u/d" }, last, workspaces: WS, tier: "box", skipScratch }), { cwd: "/home/u/d", source: "profile" });
});

test("spawnCwdChoice: another profile's last directory, or none, falls to the default workspace", () => {
  assert.deepStrictEqual(spawnCwdChoice({ profile: { name: "claude" }, last: { agent: "bash", cwd: "/home/u/p" }, workspaces: WS, tier: "box" }), { cwd: "/home/u/proj", source: "default" });
  assert.deepStrictEqual(spawnCwdChoice({ profile: { name: "claude" }, last: null, workspaces: WS, tier: "box" }), { cwd: "/home/u/proj", source: "default" });
  assert.deepStrictEqual(spawnCwdChoice({ profile: { name: "claude" }, last: null, workspaces: [], tier: "box" }), { cwd: "", source: "default" });
  assert.deepStrictEqual(spawnCwdChoice({}), { cwd: "", source: "default" });
});

test("pickSpawnCwd is spawnCwdChoice's cwd, for every case above", () => {
  const cases = [
    { profile: { name: "claude", default_cwd: "/home/u/d" }, last: { agent: "claude", cwd: "/home/u/other" }, workspaces: WS, tier: "box" },
    { profile: { name: "claude" }, last: { agent: "claude", cwd: "/home/u/p" }, workspaces: WS, tier: "box" },
    { profile: { name: "claude" }, last: { agent: "claude", cwd: "/tmp/claude-1001/x" }, workspaces: WS, tier: "box" },
    { profile: { name: "claude" }, last: { agent: "claude", cwd: "/tmp/claude-1001/x" }, workspaces: WS, tier: "box", skipScratch: true },
    { profile: { name: "claude" }, last: { agent: "bash", cwd: "/home/u/p" }, workspaces: WS, tier: "box" },
    { profile: { name: "claude" }, last: null, workspaces: [], tier: "box" },
    {},
  ];
  for (const c of cases) assert.strictEqual(pickSpawnCwd(c), spawnCwdChoice(c).cwd, JSON.stringify(c));
});

test("spawnWsNoteFor: the frames' help lines (M4.1 'From the profile', M4.2 'Last used'), the plain caption otherwise", () => {
  assert.strictEqual(spawnWsNoteFor("last", 48), "Last used · 48 project roots · type to filter · ↵ to pick");
  assert.strictEqual(spawnWsNoteFor("last", 1), "Last used · 1 project root · type to filter · ↵ to pick");
  assert.strictEqual(spawnWsNoteFor("profile", 48), "From the project · type to filter · ↵ to pick", "no count in the profile line");
  assert.strictEqual(spawnWsNoteFor("default", 1), spawnWsIdleNote(1));
  assert.strictEqual(spawnWsNoteFor("default", 48), spawnWsIdleNote(48));
  assert.strictEqual(spawnWsNoteFor("", 3), spawnWsIdleNote(3));
  assert.strictEqual(spawnWsNoteFor(undefined, 3), spawnWsIdleNote(3));
  assert.strictEqual(spawnWsNoteFor("group", 3, "/home/u/culiops-agent-box"), "From the culiops-agent-box group's + · type to change");
  assert.strictEqual(spawnWsNoteFor("last", 3, "/home/u/x"), "Last used · " + spawnWsIdleNote(3), "cwd is ignored for the other sources");
});

// --- the reach rows keep the full text for the tooltip and mark the paths (G7, M4.1) --------------------

test("reach rows: Files and Original carry the un-abbreviated text and the path that is drawn mono", () => {
  const rows = reachRows({
    profile: { name: "agent-box", runtime: "box", clone_of: "/h/r" }, tier: "box",
    cwd: "~/box-clones/r", cwdFull: "/home/me/box-clones/r",
  });
  const files = byK(rows, "Files")[0];
  assert.strictEqual(files.v, "~/box-clones/r read/write · nothing else on this machine");
  assert.strictEqual(files.full, "/home/me/box-clones/r read/write · nothing else on this machine");
  assert.strictEqual(files.path, "~/box-clones/r");
  const orig = byK(rows, "Original")[0];
  assert.strictEqual(orig.v, "/h/r/.git read-only · the box cannot change your history");
  assert.strictEqual(orig.path, "/h/r/.git");
  assert.ok(orig.v.startsWith(orig.path));
});

test("reach rows: a workspace not yet chosen, and the host's whole account, name no path", () => {
  const none = byK(reachRows({ profile: { runtime: "box" }, tier: "box", cwd: "", cwdFull: "" }), "Files")[0];
  assert.strictEqual(none.v, "the workspace read/write · nothing else on this machine");
  assert.ok(!none.path && !none.full);
  const host = byK(reachRows({ profile: { runtime: "host" }, tier: "host", cwd: "~/x", cwdFull: "/home/me/x" }), "Files")[0];
  assert.deepStrictEqual(host, { k: "Files", id: "files", v: "your whole user account" });
});

test("reach rows: without cwdFull the text is its own full text (nothing is invented)", () => {
  const f = byK(reachRows({ profile: { runtime: "box" }, tier: "box", cwd: "~/x" }), "Files")[0];
  assert.strictEqual(f.v, "~/x read/write · nothing else on this machine");
  assert.ok(f.full === undefined || f.full === f.v);
});

test("reach rows: Reads is all machine text, and only the default account's ~/.claude is a path", () => {
  const reads = byK(reachRows({ profile: { runtime: "box", context_paths: ["CLAUDE.md", "docs/superpowers"] }, tier: "box", cwd: "~/x" }), "Reads")[0];
  assert.strictEqual(reads.v, "CLAUDE.md, docs/superpowers");
  assert.strictEqual(reads.path, reads.v);
  const dflt = byK(reachRows({ profile: { claude: true, runtime: "box" }, tier: "host", cwd: "~/x" }), "Account")[0];
  assert.strictEqual(dflt.v, "default (~/.claude)");
  assert.strictEqual(dflt.path, "~/.claude");
  const named = byK(reachRows({ profile: { claude: true, runtime: "box", account: "work" }, tier: "box", cwd: "~/x" }), "Account")[0];
  assert.deepStrictEqual(named, { k: "Account", id: "account", v: "work" });
});

test("reach Account row: Box says which login the box uses; Host keeps ~/.claude", () => {
  const accounts = [{ name: "claude-box", login_state: "token" }, { name: "work", login_state: "logged_in" }, { name: "lk", login_state: "token_locked" }];
  const acct = (profile, tier) => reachModel({ profile: Object.assign({ claude: true }, profile), tier, cwd: "~/w", accounts }).account;
  assert.strictEqual(acct({ box_claude_credential: "no" }, "box"), "default · no token for boxes (a box asks you to log in)");
  assert.strictEqual(acct({ account: "claude-box", box_claude_credential: "yes" }, "box"), "claude-box · setup-token");
  assert.strictEqual(acct({ account: "work", box_claude_credential: "no" }, "box"), "work · no token for boxes (a box asks you to log in)");
  assert.strictEqual(acct({ account: "lk", box_claude_credential: "locked" }, "box"), "lk · setup-token (store locked)");
  assert.strictEqual(acct({ box_claude_credential: "yes", secrets: ["CLAUDE_CODE_OAUTH_TOKEN"] }, "box"), "default · token from this project's secrets");
  assert.strictEqual(acct({ box_claude_credential: "no" }, "host"), "default (~/.claude)");
  assert.strictEqual(acct({ account: "work" }, "host"), "work");
  const rows = reachRows({ profile: { claude: true, box_claude_credential: "no" }, tier: "box", cwd: "~/w", accounts });
  assert.strictEqual(rows.find((r) => r.id === "account").path, undefined, "no ~/.claude path on Box");
});

test("reach Account row: the account chosen in the dialog is named, and the profile's own pin decides what is known (R-L1)", () => {
  const accounts = [{ name: "claude-box", login_state: "token" }, { name: "work", login_state: "none" }];
  const acct = (profile, chosen, tier) => reachModel({ profile: Object.assign({ claude: true }, profile), chosen, tier: tier || "box", cwd: "~/w", accounts }).account;
  // Pinned to claude-box, `default` chosen: the profile's secrets say nothing about default, so the row is the bare name, never a guess.
  assert.strictEqual(acct({ account: "claude-box", box_claude_credential: "yes" }, "default"), "default");
  assert.strictEqual(acct({ account: "claude-box", box_claude_credential: "locked" }, "default"), "default");
  // ... but a pinned profile with `default` chosen that has no secrets token is known to have none.
  assert.strictEqual(acct({ account: "claude-box", box_claude_credential: "no" }, "default"), "default · no token for boxes (a box asks you to log in)");
  // A chosen account is read from the account list, whatever the profile pins.
  assert.strictEqual(acct({ account: "claude-box", box_claude_credential: "yes" }, "work"), "work · no token for boxes (a box asks you to log in)");
  assert.strictEqual(acct({ box_claude_credential: "yes" }, "claude-box"), "claude-box · setup-token");
  // Host names the chosen account as before.
  assert.strictEqual(acct({ account: "claude-box", box_claude_credential: "yes" }, "work", "host"), "work");
  assert.strictEqual(acct({ account: "claude-box", box_claude_credential: "yes" }, "default", "host"), "default (~/.claude)");
});

test("reach rows (U3): an AWS row carries its connection's sign-in state; host-login, inline and unknown rows do not", () => {
  const c = { store: { initialized: false }, aws: [{ name: "culipulse-prod", status: "ok", source_profile: "corp", signin: { state: "signed_in", until: new Date(NOW + 10 * 60000).toISOString() } }] };
  const rows = reachRows({ profile: sre, tier: "box", cwd: "~/x", meta, creds: c, nowMs: NOW });
  assert.deepStrictEqual(byK(rows, "AWS")[0].signin, { text: "expires in 10 min", tone: "warn", needsSignIn: true, profile: "corp" });
  assert.strictEqual(byK(reachRows({ profile: sre, tier: "box", cwd: "~/x", meta, creds: null, nowMs: NOW }), "AWS")[0].signin, undefined);
  assert.strictEqual(byK(reachRows({ profile: sre, tier: "host", cwd: "~", meta, creds: c, ownLogin: ["aws"], nowMs: NOW }), "AWS")[0].signin, undefined);
  const other = { aws: [{ name: "someone-else", status: "ok", source_profile: "corp", signin: { state: "never" } }] };
  assert.strictEqual(byK(reachRows({ profile: sre, tier: "box", cwd: "~/x", meta, creds: other, nowMs: NOW }), "AWS")[0].signin, undefined);
});
test("reach rows (U3): without nowMs the clock is Date.now()", () => {
  const c = { aws: [{ name: "culipulse-prod", status: "ok", source_profile: "corp", signin: { state: "signed_in", until: new Date(Date.now() + 10 * 60000).toISOString() } }] };
  const s = byK(reachRows({ profile: sre, tier: "box", cwd: "~/x", meta, creds: c }), "AWS")[0].signin;
  assert.match(s.text, /^expires in (9|10) min$/);
});
test("reachSignIn: a config that is not ok, or no source profile, never offers Sign in", () => {
  assert.strictEqual(reachSignIn("a", { aws: [{ name: "a", status: "invalid", signin: { state: "never" } }] }, NOW), null);
  assert.strictEqual(reachSignIn("a", null, NOW), null);
  assert.strictEqual(reachSignIn("a", { aws: [] }, NOW), null);
  assert.strictEqual(reachSignIn("a", { aws: [{ name: "a", status: "ok", source_profile: "", signin: { state: "never" } }] }, NOW).needsSignIn, false);
  assert.strictEqual(reachSignIn("a", { aws: [{ name: "a", status: "ok", source_profile: "corp", signin: { state: "never" } }] }, NOW).needsSignIn, true);
});
test("reachSignIn: every broker state either gets a line or nothing, never a negative count", () => {
  const of = (state, until) => reachSignIn("a", { aws: [{ name: "a", status: "ok", source_profile: "corp", signin: { state, until } }] }, NOW);
  for (const st of ["not_sso", "unknown", "something-new"]) assert.strictEqual(of(st), null, st);
  for (const st of ["signed_in", "renewable", "expired", "never", "incomplete", "no_profile"]) assert.ok(of(st) && of(st).text !== "", st);
  assert.ok(!/-\d/.test(of("signed_in", new Date(NOW - 5 * 60000).toISOString()).text));
});

// paintReachRows: the DOM half, run against a tiny fake DOM with the real spawnpanel.js.
class RNode {
  constructor(tag) { this.tag = tag; this.children = []; this.className = ""; this.attrs = {}; this.title = ""; this._text = ""; }
  get textContent() { return this._text + this.children.map((c) => c.textContent).join(""); }
  set textContent(t) { this.children = []; this._text = String(t); }
  append(...cs) { for (const c of cs) this.children.push(typeof c === "string" ? Object.assign(new RNode("#text"), { _text: c }) : c); }
  replaceChildren(...cs) { this.children = []; this._text = ""; this.append(...cs); }
  setAttribute(k, v) { this.attrs[k] = String(v); if (k === "class") this.className = String(v); }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  removeAttribute(k) { delete this.attrs[k]; }
  get classList() { const n = this; return { add: (c) => { n.className = (n.className + " " + c).trim(); } }; }
  has(cls) { return this.className.split(/\s+/).includes(cls); }
  find(cls, out = []) { if (this.has(cls)) out.push(this); for (const c of this.children) c.find(cls, out); return out; }
}
function reachPanel() {
  const vm = require("node:vm");
  const ctx = vm.createContext({ document: { createElement: (t) => new RNode(t), createElementNS: (ns, t) => new RNode(t) }, console, desktop: true, drawerDesktop: () => ctx.desktop });
  for (const f of ["icons.js", "iconmap.js", "svgicon.js"]) new vm.Script(read(f).replace(/^const /gm, "var "), { filename: f }).runInContext(ctx);
  new vm.Script(read("spawnpanel.js"), { filename: "spawnpanel.js" }).runInContext(ctx);
  return ctx;
}

test("paintReachRows: a title, one grid, a row per fact, and every value says its full text in a tooltip", () => {
  const ctx = reachPanel();
  const box = new RNode("div");
  const rows = [
    { k: "Files", v: "~/w read/write · nothing else on this machine", full: "/home/me/w read/write · nothing else on this machine", path: "~/w" },
    { k: "AWS", v: "culipulse-prod · read only", name: "culipulse-prod", prod: true },
    { k: "Reads", v: "CLAUDE.md, docs", path: "CLAUDE.md, docs" },
    { k: "Account", v: "default (~/.claude)", path: "~/.claude" },
    { k: "Network", v: "open" },
    { k: "Store", v: "credential store locked — unlock before spawn", tone: "warn" },
  ];
  ctx.paintReachRows(box, rows, { title: "This agent will be able to" });
  assert.strictEqual(box.children.length, 2, "the title, then one grid");
  assert.ok(box.children[0].has("sr-title") && box.children[0].textContent === "This agent will be able to");
  const grid = box.children[1];
  assert.ok(grid.has("sr-grid"));
  const vals = grid.find("sr-v");
  assert.strictEqual(vals.length, rows.length, "every row has a value element");
  assert.deepStrictEqual(grid.find("sr-k").map((n) => n.textContent), rows.map((r) => r.k));
  vals.forEach((v, i) => assert.strictEqual(v.title, rows[i].full || rows[i].v, rows[i].k + " title"));
  assert.strictEqual(vals[0].title, "/home/me/w read/write · nothing else on this machine", "the tooltip is the un-abbreviated path");
  assert.strictEqual(vals[0].textContent, rows[0].v, "the text on screen is the short form");
  assert.ok(vals.every((v) => v.title !== ""));
});

test("paintReachRows: a path is its own mono span inside the value, the text around it plain", () => {
  const ctx = reachPanel();
  const box = new RNode("div");
  ctx.paintReachRows(box, [
    { k: "Files", v: "~/w read/write · nothing else", path: "~/w" },
    { k: "Account", v: "default (~/.claude)", path: "~/.claude" },
    { k: "Reads", v: "CLAUDE.md", path: "CLAUDE.md" },
    { k: "Network", v: "open" },
    { k: "Files", v: "no such path here", path: "~/zzz" },
  ], {});
  const vals = box.find("sr-v");
  const paths = (v) => v.find("sr-path").map((n) => n.textContent);
  assert.deepStrictEqual(paths(vals[0]), ["~/w"]);
  assert.strictEqual(vals[0].textContent, "~/w read/write · nothing else");
  assert.deepStrictEqual(paths(vals[1]), ["~/.claude"]);
  assert.strictEqual(vals[1].textContent, "default (~/.claude)");
  assert.deepStrictEqual(paths(vals[2]), ["CLAUDE.md"]);
  assert.deepStrictEqual(paths(vals[3]), []);
  assert.deepStrictEqual(paths(vals[4]), [], "a path the text does not hold draws nothing extra");
  assert.strictEqual(vals[4].textContent, "no such path here");
});

test("paintReachRows: the PROD flag stays red text after the connection's name, and the row keeps its tone", () => {
  const ctx = reachPanel();
  const box = new RNode("div");
  ctx.paintReachRows(box, [
    { k: "AWS", v: "culipulse-prod · read only", name: "culipulse-prod", prod: true },
    { k: "Store", v: "locked", tone: "warn" },
  ], {});
  const [aws, store] = box.find("sr-row");
  assert.deepStrictEqual(aws.find("sr-prod").map((n) => n.textContent), ["PROD"]);
  assert.ok(store.has("tone-warn"));
  assert.strictEqual(box.find("sr-title").length, 0, "no title unless one is asked for");
});

// The reach box and the workspace list as CSS (frames M4.1, M4.3); read as text like spawn-frame.test.js.
const stripC = (t) => t.replace(/\/\*[\s\S]*?\*\//g, "");
const deskBlock = (() => { const c = stripC(read("desktop.css")); return c.slice(c.indexOf("@media (min-width: 701px) {")); })();
function splitSel(list) {
  const out = [];
  let depth = 0, from = 0;
  for (let i = 0; i < list.length; i++) {
    const c = list[i];
    if (c === "(" || c === "[") depth++;
    else if (c === ")" || c === "]") depth--;
    else if (c === "," && depth === 0) { out.push(list.slice(from, i)); from = i + 1; }
  }
  out.push(list.slice(from));
  return out.map((x) => x.trim().replace(/\s+/g, " "));
}
function ruleOf(sel) {
  const out = [];
  const re = /([^{}]+)\{([^{}]*)\}/g;
  let m;
  while ((m = re.exec(deskBlock))) if (splitSel(m[1]).includes(sel)) out.push(m[2].replace(/\s+/g, " ").trim());
  return out.join(" ");
}

test("desktop.css: the reach box is the frame's .m4-reach: --bg, 12px 16px, card radius, 8px gap, no border", () => {
  const r = ruleOf("#spawn-reach");
  assert.match(r, /display:\s*flex/);
  assert.match(r, /flex-direction:\s*column/);
  assert.match(r, /gap:\s*var\(--sp-2\)/);
  assert.match(r, /padding:\s*var\(--sp-3\) var\(--sp-4\)/);
  assert.match(r, /background:\s*var\(--bg\)/);
  assert.match(r, /border-radius:\s*var\(--r-card\)/);
  assert.doesNotMatch(r, /border:\s*1px/, "the frame's .s-bg box has no border");
  const t = ruleOf(".sr-title");
  assert.match(t, /font-size:\s*var\(--t-sm\)/);
  assert.match(t, /line-height:\s*var\(--lh-sm\)/);
  assert.match(t, /font-weight:\s*(600|var\(--w-semibold\))/);
});

test("desktop.css: the reach grid is 88px | 1fr (room for a 14px glyph and Domains), 16px between the columns, 2px between rows, baseline aligned", () => {
  const g = ruleOf(".sr-grid");
  assert.match(g, /display:\s*grid/);
  assert.match(g, /grid-template-columns:\s*88px minmax\(0, 1fr\)/);
  assert.match(g, /column-gap:\s*var\(--sp-4\)/);
  assert.match(g, /row-gap:\s*2px/);
  assert.match(g, /align-items:\s*baseline/);
  assert.match(ruleOf(".sr-row"), /display:\s*contents/, "a row's two cells are cells of the one grid");
  const k = ruleOf(".sr-k");
  assert.match(k, /color:\s*var\(--muted\)/);
  assert.match(k, /font-size:\s*var\(--t-sm\)/);
  const v = ruleOf(".sr-v");
  assert.match(v, /min-width:\s*0/);
  assert.match(v, /overflow-wrap:\s*anywhere/);
  assert.match(v, /font-size:\s*var\(--t-md\)/);
  const path = ruleOf(".sr-path");
  assert.match(path, /font-family:\s*var\(--font-mono\)/);
  assert.match(path, /font-size:\s*var\(--t-sm\)/);
  assert.match(ruleOf(".sr-prod"), /color:\s*var\(--red\)/, "PROD stays red");
});

test("the reach box is painted on the phone too (#143); the profile list stays desktop-only", () => {
  assert.match(read("app.css"), /#spawn-plist,\s*#spawn-foot-hint,\s*\.spawn-lbl-model\s*\{\s*display:\s*none;\s*\}/);
  const sync = read("spawnpanel.js");
  const at = sync.indexOf("function syncSpawnPreview");
  const fn = sync.slice(at, sync.indexOf("\n}\n", at));
  assert.ok(fn.indexOf("renderSpawnReach()") < fn.indexOf("if (!spawnPanelOn())"), "renderSpawnReach is before the desktop gate");
  // The folder in full: the form's (spawnCwdFor), or the copy of the project Start uses (R27, tierpick.test.js runs it).
  assert.match(sync.slice(sync.indexOf("function renderSpawnReach"), sync.indexOf("function paintReachRows")), /const cwd = [^;\n]*spawnCwdFor\(w\);[\s\S]*cwdFull:\s*cwd,/);
});

test("desktop.css: the Workspace list is a kit menu under the field, capped at 8 rows (frame M4.3)", () => {
  assert.match(ruleOf("#spawn-ws-row"), /position:\s*relative/);
  const l = ruleOf("#spawn-ws-list");
  assert.match(l, /position:\s*absolute/);
  assert.match(l, /left:\s*0/);
  assert.match(l, /right:\s*0/);
  assert.match(l, /top:\s*58px/, "the frame's .m4-pop: 18px label + 6px + 32px input + 2px");
  assert.match(l, /z-index:\s*3/);
  assert.match(l, /max-height:\s*calc\(8 \* var\(--h-menu\) \+ 8px\)/);
  assert.match(l, /overflow-y:\s*auto/);
  assert.match(l, /padding:\s*var\(--sp-1\)/);
  assert.match(l, /background:\s*var\(--panel\)/);
  assert.match(l, /border:\s*1px solid var\(--line\)/);
  assert.match(l, /border-radius:\s*var\(--r-card\)/);
  assert.match(l, /box-shadow:\s*var\(--e-pop\)/);
  assert.match(l, /min-width:\s*0/, "the kit's 220px minimum would overflow a narrow field");
  assert.match(l, /display:\s*flex/);
  assert.match(l, /flex-direction:\s*column/);
  assert.match(ruleOf("#spawn-ws-list[hidden]"), /display:\s*none/);
});

test("desktop.css: a Workspace option is a 30px kit row, mono --t-sm, raised under the keyboard and the pointer", () => {
  const o = ruleOf("#spawn-ws-list .menu-item");
  assert.match(o, /height:\s*var\(--h-menu\)/);
  assert.match(o, /flex:\s*none/, "a row of a capped, scrolling list must not shrink");
  assert.match(o, /cursor:\s*default/);
  assert.match(ruleOf("#spawn-ws-list .menu-item[aria-selected=\"true\"]"), /background:\s*var\(--raise\)/);
  const t = ruleOf("#spawn-ws-list .menu-text");
  assert.match(t, /font-family:\s*var\(--font-mono\)/);
  assert.match(t, /font-size:\s*var\(--t-sm\)/);
  assert.match(t, /text-overflow:\s*ellipsis/);
  assert.match(ruleOf("#spawn-ws-list .wsp-hint"), /flex:\s*0 1 auto/, "the parent folder gives way before the name does");
  // The parent folder of a nested hit is machine text like the frame's `.mono.t-xs.muted` span (gate fix, DIFF M4.3).
  const hint = ruleOf("#spawn-ws-list .wsp-hint");
  assert.match(hint, /font-family:\s*var\(--font-mono\)/);
  assert.match(hint, /font-size:\s*var\(--t-xs\)/);
  assert.match(hint, /line-height:\s*var\(--lh-xs\)/);
  assert.match(hint, /color:\s*var\(--muted\)/);
  const last = ruleOf("#spawn-ws-list .wsp-last");
  assert.match(last, /flex:\s*none/);
  assert.match(last, /font-size:\s*var\(--t-sm\)/);
  assert.match(last, /color:\s*var\(--muted\)/);
});

test("desktop.css: the workspace help lines read 'Private copy of…' first, then the source line, as the frame draws them", () => {
  assert.match(ruleOf("#spawn #spawn-ws-row #spawn-copy-line"), /order:\s*1/);
  assert.match(ruleOf("#spawn #spawn-ws-row #spawn-ws-note"), /order:\s*2/);
  // The 2px under the first line belongs to the second one, whichever it is.
  assert.match(ruleOf("#spawn #spawn-ws-row #spawn-copy-line"), /margin-top:\s*0/);
  assert.match(ruleOf("#spawn #spawn-ws-row:has(> #spawn-copy-line:not([hidden])) #spawn-ws-note"), /margin-top:\s*-4px/);
  // No markup change: the phone keeps its DOM order and its pixels.
  const html = read("index.html");
  assert.ok(html.indexOf('id="spawn-ws-note"') < html.indexOf('id="spawn-copy-line"'));
});

// --- app.js wiring: the source of the prefill and the caption under the field -------------------------------

function appFn(name) {
  const src = read("app.js");
  const m = new RegExp("function " + name + "\\s*\\(").exec(src);
  assert.ok(m, name + " not found in app.js");
  const open = src.indexOf("{", src.indexOf(")", m.index));
  let depth = 0;
  for (let i = open; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}" && --depth === 0) return src.slice(m.index, i + 1);
  }
  throw new Error("unbalanced braces in " + name);
}

// The three functions that carry the source, run with a stand-in picker and the real caption words.
function captionPage(over) {
  const vm = require("node:vm");
  // typed: the text in the box when it is not the resolved folder (the user is mid-edit); null = the box shows the folder.
  const picker = { v: "", typed: null, sets: [], idleNotes: 0, value() { return this.v; }, set(x) { this.v = x; this.typed = null; this.sets.push(x); }, showIdleNote() { this.idleNotes++; } };
  const ctx = vm.createContext(Object.assign({
    console, spawnWsPicker: picker, desktop: true, drawerDesktop: () => ctx.desktop, currentProfile: () => ctx.profile, profile: null,
    onSpawnCwdChanged: () => { ctx.changed = (ctx.changed || 0) + 1; }, spawnWsNoteFor, spawnWsIdleNote,
    // applyProfileCwd's inputs: the box's text, the remembered last spawn, the roots, the tier, and the pure choice.
    $: (id) => (id === "spawn-ws-input" ? { value: picker.typed === null ? picker.v : picker.typed } : null),
    loadLastSpawn: () => ctx.last, last: null, workspacesCache: WS, segValue: () => ctx.tier, spawnWhere: () => ({ runtime: ctx.tier }), tier: "host", spawnCwdReselect, spawnGroupHolds, configCwd: "",
  }, over));
  vm.runInContext("let spawnWsSource = '', spawnWsPrefill = '';\n" + ["setSpawnCwd", "spawnWsCaption", "getCwd", "applyProfileCwd"].map(appFn).join("\n"), ctx);
  return { ctx, picker, state: () => Array.from(vm.runInContext("[spawnWsSource, spawnWsPrefill]", ctx)) };
}

test("a profile switch: the config's folder is re-chosen while untouched, and a folder the user typed stops claiming 'Default folder'", () => {
  const pg = captionPage({ configCwd: "/home/u/work" });
  pg.ctx.profile = { name: "bash" };
  pg.ctx.setSpawnCwd("/home/u/work", "config");
  assert.strictEqual(pg.ctx.spawnWsCaption(3), "Default folder · type to filter · ↵ to pick");
  pg.ctx.applyProfileCwd(); // untouched: chosen again, still the config's folder
  assert.deepStrictEqual(pg.state(), ["config", "/home/u/work"]);
  pg.picker.v = "/home/u/mine"; // the user's own folder
  pg.ctx.applyProfileCwd();
  assert.deepStrictEqual(pg.state(), ["", "/home/u/work"], "the source claim is dropped, the folder stays");
  assert.strictEqual(pg.picker.v, "/home/u/mine");
});

test("the caption names the source while the field still holds the prefilled value, on the desktop only", () => {
  const pg = captionPage();
  pg.ctx.setSpawnCwd("/home/u/p", "last");
  assert.deepStrictEqual(pg.state(), ["last", "/home/u/p"]);
  assert.deepStrictEqual(pg.picker.sets, ["/home/u/p"]);
  assert.strictEqual(pg.ctx.spawnWsCaption(48), "Last used · 48 project roots · type to filter · ↵ to pick");
  pg.picker.v = "/home/u/other"; // a pick, a typed path
  assert.strictEqual(pg.ctx.spawnWsCaption(48), "48 project roots · type to filter · ↵ to pick", "any other value drops the prefix");
  pg.picker.v = "/home/u/p";
  assert.strictEqual(pg.ctx.spawnWsCaption(48), "Last used · 48 project roots · type to filter · ↵ to pick", "picking the same folder again keeps it true");
  pg.ctx.desktop = false;
  assert.strictEqual(pg.ctx.spawnWsCaption(48), "48 project roots · type to filter · ↵ to pick", "the phone keeps its caption");
  pg.ctx.desktop = true;
  pg.ctx.setSpawnCwd("/home/u/d", "profile");
  pg.picker.v = "/home/u/d";
  assert.strictEqual(pg.ctx.spawnWsCaption(48), "From the project · type to filter · ↵ to pick");
  pg.ctx.setSpawnCwd("/home/u/x");
  pg.picker.v = "/home/u/x";
  assert.deepStrictEqual(pg.state(), ["", "/home/u/x"], "no source: a Duplicate's folder claims nothing");
  assert.strictEqual(pg.ctx.spawnWsCaption(2), "2 project roots · type to filter · ↵ to pick");
});

test("picking a profile with a default folder says 'From the profile'; one without leaves the folder and takes back a claim that is no longer true", () => {
  const pg = captionPage();
  pg.ctx.desktop = true;
  pg.ctx.profile = { name: "agent-box", default_cwd: "/home/u/ab" };
  pg.ctx.applyProfileCwd();
  assert.deepStrictEqual(pg.state(), ["profile", "/home/u/ab"]);
  assert.strictEqual(pg.picker.idleNotes, 1, "the line is redrawn at once");
  assert.strictEqual(pg.ctx.changed, 1);
  // A profile with no default, while the field still holds the previous profile's folder: that folder is a leftover, so the
  // choice made at open is made again (new-session cwd): no last spawn of this profile, so the tier's default workspace.
  pg.ctx.profile = { name: "bash" };
  pg.ctx.applyProfileCwd();
  assert.deepStrictEqual(pg.state(), ["default", "/home/u/proj"]);
  assert.deepStrictEqual(pg.picker.sets, ["/home/u/ab", "/home/u/proj"], "the field is refilled, not kept");
  assert.strictEqual(pg.picker.idleNotes, 2);
  assert.strictEqual(pg.ctx.changed, 2, "the tier line and the warnings follow the new folder");
  // That profile's own last spawn wins over the default...
  pg.ctx.setSpawnCwd("/home/u/ab", "profile");
  pg.ctx.last = { agent: "bash", cwd: "/home/u/l" };
  pg.ctx.applyProfileCwd();
  assert.deepStrictEqual(pg.state(), ["last", "/home/u/l"]);
  // ...and the last spawn of ANOTHER profile is never prefilled.
  pg.ctx.setSpawnCwd("/home/u/ab", "profile");
  pg.ctx.last = { agent: "claude", cwd: "/home/u/l" };
  pg.ctx.applyProfileCwd();
  assert.deepStrictEqual(pg.state(), ["default", "/home/u/proj"]);
  // A 'last used' folder of the previous profile is a leftover too.
  pg.ctx.last = { agent: "claude", cwd: "/home/u/l" };
  pg.ctx.setSpawnCwd("/home/u/l", "last");
  pg.ctx.applyProfileCwd();
  assert.deepStrictEqual(pg.state(), ["default", "/home/u/proj"]);
  // The user's own text is never touched: a path typed or picked after the prefill (the resolved folder differs) ...
  pg.ctx.setSpawnCwd("/home/u/ab", "profile");
  pg.picker.v = "/home/u/mine"; // a pick or a resolved typed path
  const sets = pg.picker.sets.length, idle = pg.picker.idleNotes;
  pg.ctx.applyProfileCwd();
  assert.strictEqual(pg.picker.v, "/home/u/mine");
  assert.strictEqual(pg.picker.sets.length, sets, "nothing is written over it");
  assert.deepStrictEqual(pg.state(), ["", "/home/u/ab"], "it is no more 'from the profile'");
  assert.strictEqual(pg.picker.idleNotes, idle + 1);
  // ... and text still being typed over the prefilled folder (the field and the folder differ).
  pg.ctx.setSpawnCwd("/home/u/ab", "last");
  pg.picker.typed = "/home/u/mi";
  pg.ctx.applyProfileCwd();
  assert.strictEqual(pg.picker.v, "/home/u/ab");
  assert.strictEqual(pg.picker.typed, "/home/u/mi", "the half-typed text survives the switch");
  // A folder no source claims (a Duplicate's) stays as it is.
  pg.picker.typed = null;
  pg.ctx.setSpawnCwd("/home/u/dup");
  pg.ctx.applyProfileCwd();
  assert.deepStrictEqual(pg.state(), ["", "/home/u/dup"]);
  assert.strictEqual(pg.picker.v, "/home/u/dup");
  // The same re-choice on the box tier.
  pg.ctx.setSpawnCwd("/home/u/ab", "profile");
  pg.ctx.tier = "box";
  pg.ctx.applyProfileCwd();
  assert.deepStrictEqual(pg.state(), ["default", "/home/u/proj"]);
  // No profile at all: nothing happens.
  pg.ctx.setSpawnCwd("/home/u/l", "last");
  pg.ctx.profile = null;
  pg.ctx.applyProfileCwd();
  assert.deepStrictEqual(pg.state(), ["last", "/home/u/l"]);
});

test("the dialog's profile switch takes the profile's default; the box-owned line under the field is rebuilt with the folder", () => {
  // The line is repainted by updateRuntimeWarning, which onSpawnCwdChanged calls: the re-choice goes through it.
  assert.match(appFn("onSpawnCwdChanged"), /updateRuntimeWarning\(\)/);
  assert.match(appFn("updateRuntimeWarning"), /updateSpawnBoxOwned\(\)/);
  assert.match(appFn("updateSpawnBoxOwned"), /spawnBoxOwnedHit\(getCwd\(\), host \? "host" : "box", profiles\)/);
  assert.match(read("index.html"), /id="spawn-ws-owned"[^>]*hidden/);
});

test("the phone's profile switch does not redraw the caption (its logic is as it was)", () => {
  const pg = captionPage();
  pg.ctx.desktop = false;
  pg.ctx.profile = { name: "agent-box", default_cwd: "/home/u/ab" };
  pg.ctx.applyProfileCwd();
  assert.strictEqual(pg.picker.sets[0], "/home/u/ab");
  assert.strictEqual(pg.picker.idleNotes, 0);
});

test("New session builds its picker inline, with the last used folder and the source-aware caption, and opens on spawnCwdChoice", () => {
  const init = appFn("initSpawnWsPicker");
  assert.match(init, /inline:\s*drawerDesktop\b/);
  assert.match(init, /lastUsed:\s*\(\) =>[^}]*loadLastSpawn\(\)/);
  assert.match(init, /idleText:\s*spawnWsCaption\b/);
  const open = appFn("openSpawnDialog");
  assert.match(open, /const choice = spawnCwdChoice\(\{ profile: currentProfile\(\), last, workspaces: workspacesCache, tier: spawnWhere\(\)\.runtime \|\| "", skipScratch: drawerDesktop\(\), configCwd \}\);/);
  assert.match(open, /setSpawnCwd\(choice\.cwd, choice\.source\);/);
  assert.match(open, /spawnWsPicker\.showIdleNote\(\)/);
  assert.ok(open.indexOf("setSpawnCwd(choice.cwd") < open.indexOf("spawnWsPicker.showIdleNote()"));
  assert.match(appFn("applyProfileCwd"), /setSpawnCwd\(p\.default_cwd, "profile"\)/);
  // The profile page's picker passes none of these: its list stays fixed and its rows stay as the server sent them.
  assert.doesNotMatch(read("pfv-workspace.js"), /inline:|lastUsed:|idleText:/);
});

test("scripts: the picker's helpers load before the picker, the pure choice after both of its inputs", () => {
  const html = read("index.html");
  const at = (f) => html.indexOf('<script src="/' + f + '"></script>');
  assert.ok(at("dirpicker.js") > 0 && at("dirpicker.js") < at("wspicker.js"));
  assert.ok(at("spawnpreview.js") > 0 && at("spawnpreview.js") < at("app.js"));
});

// --- new-session cwd: a host profile never keeps a box-owned copy's folder --------------------------------------

test("spawnCwdReselect: a folder the dialog filled in is chosen again for the new profile; the user's is kept", () => {
  const base = { profile: { name: "zsh" }, last: { agent: "zsh", cwd: "/home/u/z" }, workspaces: WS, tier: "host" };
  const filled = (source, cwd) => Object.assign({ source, prefill: cwd, cwd, text: cwd }, base);
  assert.deepStrictEqual(spawnCwdReselect(filled("profile", "/home/u/copy")), { cwd: "/home/u/z", source: "last" });
  assert.deepStrictEqual(spawnCwdReselect(filled("last", "/home/u/copy")), { cwd: "/home/u/z", source: "last" });
  // Another profile's last directory is never prefilled; the tier's default is.
  assert.deepStrictEqual(spawnCwdReselect(Object.assign(filled("profile", "/home/u/copy"), { last: { agent: "claude", cwd: "/home/u/c" } })), { cwd: "/home/u/proj", source: "default" });
  assert.deepStrictEqual(spawnCwdReselect(Object.assign(filled("profile", "/home/u/copy"), { last: null })), { cwd: "/home/u/proj", source: "default" });
  // The user's: a Duplicate's (no source), a default, anything that no longer equals the prefill, in the box or in the field.
  assert.strictEqual(spawnCwdReselect(filled("", "/home/u/copy")), null);
  assert.strictEqual(spawnCwdReselect(filled("default", "/home/u/proj")), null);
  assert.strictEqual(spawnCwdReselect(Object.assign(filled("profile", "/home/u/copy"), { cwd: "/home/u/picked" })), null);
  assert.strictEqual(spawnCwdReselect(Object.assign(filled("profile", "/home/u/copy"), { text: "/home/u/co" })), null);
  assert.strictEqual(spawnCwdReselect(null), null);
});

test("spawnBoxOwnedHit: a host folder at or inside a private copy's folder, whole components, deepest copy, host tier only", () => {
  const profiles = [
    { name: "claude" },
    { name: "box-a", clone_of: "/home/u/infra", default_cwd: "/home/u/box-clones/infra" },
    { name: "box-b", clone_of: "/home/u/infra/deep", default_cwd: "/home/u/box-clones/infra/deep" },
    { name: "plain", default_cwd: "/home/u/plain" }, // no clone_of: an ordinary default folder
    { name: "half", clone_of: "/home/u/half" }, // no folder yet: nothing to match
  ];
  const hit = (cwd, tier) => spawnBoxOwnedHit(cwd, tier === undefined ? "host" : tier, profiles);
  assert.deepStrictEqual(hit("/home/u/box-clones/infra"), { dir: "/home/u/box-clones/infra", of: "/home/u/infra" });
  assert.deepStrictEqual(hit("/home/u/box-clones/infra/"), { dir: "/home/u/box-clones/infra", of: "/home/u/infra" }, "a trailing slash");
  assert.deepStrictEqual(hit("/home/u/box-clones//infra/src/x"), { dir: "/home/u/box-clones/infra", of: "/home/u/infra" }, "inside, and a doubled slash");
  assert.deepStrictEqual(hit("/home/u/box-clones/infra/deep/y"), { dir: "/home/u/box-clones/infra/deep", of: "/home/u/infra/deep" }, "the deepest copy names its own original");
  assert.strictEqual(hit("/home/u/box-clones/infra2"), null, "a shared prefix is not inside");
  assert.strictEqual(hit("/home/u/box-clones"), null, "the parent of a copy is not a copy");
  assert.strictEqual(hit("/home/u/infra"), null, "the original is exactly where to go");
  assert.strictEqual(hit("/home/u/plain"), null);
  assert.strictEqual(hit("/home/u/box-clones/infra", "box"), null, "a boxed session in a copy is what a copy is for");
  assert.strictEqual(hit(""), null);
  assert.strictEqual(spawnBoxOwnedHit("/home/u/box-clones/infra", "host", null), null);
  assert.strictEqual(spawnBoxOwnedHit("/home/u/box-clones/infra", "host", [{ clone_of: "/o", default_cwd: "/" }]).dir, "/", "a copy at / holds everything");
});

test("spawnBoxOwnedLine: says why, and names the original folder to use", () => {
  const had = Object.prototype.hasOwnProperty.call(globalThis, "window"), prev = globalThis.window;
  globalThis.window = { HOME_DIR: "/home/u" };
  try {
    assert.strictEqual(spawnBoxOwnedLine({ dir: "/home/u/box-clones/infra", of: "/home/u/infra" }),
      "Host sessions can't run in a box's private copy (~/box-clones/infra). Use the original folder instead: ~/infra.");
  } finally {
    if (had) globalThis.window = prev; else delete globalThis.window;
  }
});

test("spawnAcctHint: default's locked token stops a box, and a Host session only once this machine's login has ended", () => {
  const def = (patch) => [{ name: "default", default: true, login_state: "token_locked", host_login: "ended", ...patch }];
  const P = { claude: true, box_claude_credential: "locked" };
  const host = { runtime: "host", clone: false };
  const h = (profile, acc, where) => spawnAcctHint({ profile, chosen: "default", accounts: acc, where: where || host });
  const unlock = { kind: "locked", text: "Unlock the store and this session signs in with your box token." };
  assert.deepStrictEqual(h(P, def()), unlock);
  assert.deepStrictEqual(h(P, def(), {}), unlock, "no box layer: the session runs on Host");
  assert.deepStrictEqual(h(P, def({ host_login: "aside" })), h(P, def({})), "a refused login that was set aside, too");
  for (const host_login of ["usable", "unknown", undefined]) assert.strictEqual(h(P, def({ host_login })), null, String(host_login));
  assert.strictEqual(h(P, def({ login_state: "token" })), null);
  for (const name of ["CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY"]) {
    for (const box_claude_credential of ["yes", "locked"]) {
      assert.strictEqual(h({ box_claude_credential, secrets: [name] }, def()), null, "the project's own secret wins over the token: " + name + " " + box_claude_credential);
    }
  }
  for (const host_keeps of [["CLAUDE_CONFIG_DIR env"], ["HOME env"], ["A secret", "CLAUDE_CONFIG_DIR secret"]]) {
    assert.strictEqual(h({ ...P, host_keeps }, def()), null, "the project's own Claude folder never gets the token: " + host_keeps);
  }
  assert.deepStrictEqual(h({ ...P, host_keeps: ["MY_HOME env"] }, def()), unlock);
  assert.deepStrictEqual(h({ account: "work", box_claude_credential: "yes" }, def()), unlock, "that yes may be the pinned account's");
  assert.strictEqual(h({ box_claude_credential: "" }, def()), null, "not claude");
  assert.deepStrictEqual(h(P, def(), { runtime: "box" }), { kind: "locked", text: "This account needs the store unlocked." });
  assert.strictEqual(h({ box_claude_credential: "yes" }, def(), { runtime: "box" }), null, "a box with the project's own secret");
});

test("spawnAcctHint: a default account with a token is offered to a project whose account has none", () => {
  const accounts = [{ name: "default", default: true, login_state: "token" }, { name: "claude-box", login_state: "token" }, { name: "mine", login_state: "logged_in" }];
  const h = spawnAcctHint({ profile: { account: "mine", box_claude_credential: "no" }, chosen: "mine", accounts, where: { runtime: "box" } });
  assert.deepStrictEqual(h, { kind: "nologin", account: "mine", uses: ["default", "claude-box"] });
  assert.strictEqual(spawnAcctHint({ profile: { account: "mine", box_claude_credential: "no" }, chosen: "default", accounts, where: { runtime: "box" } }), null);
});

test("the reach box names default's own token, and the project's secrets only when they are the source", () => {
  const def = [{ name: "default", default: true, login_state: "token" }];
  const acct = (profile, accounts) => reachModel({ profile: { claude: true, ...profile }, tier: "box", accounts }).account;
  assert.strictEqual(acct({ box_claude_credential: "yes" }, def), "default · setup-token");
  assert.strictEqual(acct({ box_claude_credential: "yes", secrets: ["CLAUDE_CODE_OAUTH_TOKEN"] }, def), "default · token from this project's secrets");
  assert.strictEqual(acct({ box_claude_credential: "locked" }, def), "default · setup-token (store locked)");
  // The accounts are not read yet: nothing says whose token it is, unless the project names its own.
  assert.strictEqual(acct({ box_claude_credential: "yes" }, []), "default");
  assert.strictEqual(acct({ box_claude_credential: "yes", secrets: ["ANTHROPIC_API_KEY"] }, []), "default · token from this project's secrets");
});

test("spawnAcctHint: no token for the account the box would use, for any chosen account; the locked store; nothing else", () => {
  const accounts = [{ name: "default", default: true, login_state: "logged_in" }, { name: "claude-box", login_state: "token" },
    { name: "work", login_state: "token_locked" }, { name: "mine", login_state: "logged_in" }];
  const box = { runtime: "box", clone: false }, host = { runtime: "host", clone: false };
  const locked = { kind: "locked", text: "This account needs the store unlocked." };
  const h = (profile, chosen, where, acc) => spawnAcctHint({ profile, chosen, accounts: acc || accounts, where });
  assert.deepStrictEqual(h({ box_claude_credential: "no" }, "default", box), { kind: "nologin", account: "default", uses: ["claude-box", "work"] });
  assert.deepStrictEqual(h({ box_claude_credential: "yes" }, "mine", box), { kind: "nologin", account: "mine", uses: ["claude-box", "work"] }, "a host /login is no box token (missed 1)");
  assert.deepStrictEqual(h({ account: "claude-box", box_claude_credential: "no" }, "default", box), { kind: "nologin", account: "default", uses: ["claude-box", "work"] }, "\"no\" proves no secret either");
  assert.strictEqual(h({ account: "claude-box", box_claude_credential: "yes" }, "default", box), null, "R1: cannot tell, no guess");
  assert.strictEqual(h({ box_claude_credential: "no" }, "claude-box", box), null);
  assert.strictEqual(h({ box_claude_credential: "no" }, "default", host), null, "the Host card has no box login to lack");
  assert.strictEqual(h({ box_claude_credential: "no" }, "default", {}), null, "no box layer: no tier");
  assert.strictEqual(h({ box_claude_credential: "" }, "default", box), null, "a shell or non-claude profile");
  assert.strictEqual(h({}, "default", box), null);
  // the locked cases of the older table stay as they were
  assert.deepStrictEqual(h({ box_claude_credential: "locked" }, "default", box), locked);
  assert.strictEqual(h({ box_claude_credential: "locked" }, "default", host), null);
  assert.deepStrictEqual(h({ box_claude_credential: "yes" }, "work", box), locked);
  assert.deepStrictEqual(h({ box_claude_credential: "" }, "work", host), locked, "a locked account is locked on any card");
  assert.strictEqual(h({ account: "work", box_claude_credential: "yes" }, "claude-box", box), null);
  assert.deepStrictEqual(h({ box_claude_credential: "no" }, "default", box, [{ name: "default", default: true }]), { kind: "nologin", account: "default", uses: [] });
  assert.deepStrictEqual(h({ box_claude_credential: "no" }, "mine", box, [{ name: "default", default: true }, { name: "mine", login_state: "logged_in" }]), { kind: "nologin", account: "mine", uses: [] }, "never offers the chosen account as its own substitute");
});

// #168 G1 22-28: a reach row and a profile item declare their kind, and the glyph is drawn from that id, never from the label.
const RICH = {
  runtime: "box", aws_connections: ["c1", "gone"], aws_inline: { name: "old" }, github_owners: ["culiops"], tokens: ["t1", "t-gone"],
  context_paths: ["/p"], clone_share: ["CLAUDE.md"], clone_of: "/h/orig", egress_allow: ["api.example.com"], network: "allowlist", claude: true,
};
const RICH_META = { aws_connections: [{ name: "c1", account_id: "1" }], static_tokens: [{ name: "t1" }] };

test("items declare kindId: aws_legacy, aws, github, token, folder, files, domain; the kind text is unchanged", () => {
  const m = reachModel({ profile: RICH, tier: "box", cwd: "~/x", meta: RICH_META, creds: null, bundleImports: true });
  const ids = (l) => l.map((i) => [i.kind, i.name, i.kindId]);
  assert.deepStrictEqual(ids(m.cloud), [
    ["AWS", "c1", "aws"], ["AWS", "gone", "aws"], ["Old-style AWS", "old", "aws_legacy"],
    ["GitHub", "culiops", "github"], ["Token", "t1", "token"], ["Token", "t-gone", "token"],
  ]);
  assert.deepStrictEqual(ids(m.reachable), [
    ["Folder", "/p", "folder"], ["Files", "CLAUDE.md", "files"], ["Files", "CLAUDE.md imports", "files"], ["Domain", "api.example.com", "domain"],
  ]);
  assert.ok(m.cloud.find((i) => i.name === "gone").missing, "the missing AWS item declares its kind too");
  const gone = reachModel({ profile: { runtime: "box", github_owners: ["o"], tokens: ["t"] }, tier: "box", meta: { static_tokens: [], github_apps: [] }, githubLogins: { o: "app:x" } });
  assert.deepStrictEqual(gone.cloud.map((i) => [i.kind, i.missing, i.kindId]), [["GitHub", true, "github"], ["Token", true, "token"]]);
});

test("reach rows declare id: files, original, workhome, aws, github, tokens, reads, imports, websites, account, store", () => {
  const rows = reachRows({
    profile: Object.assign({}, RICH, { account: "work" }), tier: "box", clone: true, cwd: "~/x", meta: RICH_META,
    creds: { store: { initialized: true, locked: true, platform: "linux" }, aws: [] }, bundleImports: true,
  });
  assert.deepStrictEqual(rows.map((r) => [r.k, r.id]), [
    ["Files", "files"], ["Original", "original"], ["Work home", "workhome"], ["AWS", "aws"], ["AWS", "aws"], ["AWS", "aws"],
    ["GitHub", "github"], ["Tokens", "tokens"], ["Reads", "reads"], ["Imports", "imports"], ["Websites", "websites"],
    ["Account", "account"], ["Store", "store"],
  ]);
  const host = reachRows({ profile: { runtime: "host" }, tier: "host", cwd: "~/x" });
  assert.ok(host.length >= 2 && host.every((r) => typeof r.id === "string" && r.id !== ""), "the host rows declare an id too");
});

const reachIcons = (rows) => {
  const box = new RNode("div");
  reachPanel().paintReachRows(box, rows, { title: "t" });
  return box.children[1].children.map((row) => {
    const k = row.children[0];
    return { text: k.textContent, icons: k.children.filter((c) => c.tag === "svg"), cls: k.className, k };
  });
};

test("paintReachRows: AWS, GitHub, Tokens, Reads, Imports, Websites and Store draw their glyph; Files, Original, Work home, Account stay plain", () => {
  const rows = reachRows({
    profile: Object.assign({}, RICH, { account: "work" }), tier: "box", clone: true, cwd: "~/x", meta: RICH_META,
    creds: { store: { initialized: true, locked: true, platform: "linux" }, aws: [] }, bundleImports: true,
  });
  const drawn = reachIcons(rows);
  assert.deepStrictEqual(drawn.map((d) => [d.text, d.icons.map((s) => s.attrs["data-icon"])]), [
    ["Files", []], ["Original", []], ["Work home", []], ["AWS", ["cloud"]], ["AWS", ["cloud"]], ["AWS", ["cloud"]],
    ["GitHub", ["si:github"]], ["Tokens", ["key-round"]], ["Reads", ["folder"]], ["Imports", ["files"]], ["Websites", ["globe"]],
    ["Account", []], ["Store", ["lock"]],
  ]);
  for (const d of drawn) {
    assert.strictEqual(d.cls.split(/\s+/).includes("has-ic"), d.icons.length === 1, d.text + " class");
    if (d.icons.length) {
      assert.strictEqual(d.icons[0].attrs.width, "14");
      assert.strictEqual(d.k.children[0], d.icons[0], "the glyph comes before the label");
    }
  }
});

test("renaming a label does not move a glyph: the row's id decides", () => {
  const [a, b] = reachIcons([{ k: "Something else", id: "tokens", v: "x" }, { k: "Tokens", id: "network", v: "x" }]);
  assert.strictEqual(a.text, "Something else");
  assert.deepStrictEqual(a.icons.map((s) => s.attrs["data-icon"]), ["key-round"]);
  assert.deepStrictEqual(b.icons, [], "the word Tokens with the id network draws nothing");
});

test("row without an id draws no glyph (the old shape), and a hostile id draws none", () => {
  for (const id of [undefined, "", "nope", "constructor", "__proto__", "toString", "hasOwnProperty"]) {
    const [d] = reachIcons([{ k: "AWS", id, v: "x" }]);
    assert.deepStrictEqual(d.icons, [], String(id));
    assert.strictEqual(d.text, "AWS");
    assert.ok(!d.cls.split(/\s+/).includes("has-ic"), String(id));
  }
});

test("desktop.css: the reach label without a glyph is indented 20px, the glyph has 6px after it, and the phone's reach rules live only in its own block (#143)", () => {
  assert.match(ruleOf(".sr-k:not(.has-ic)"), /padding-left:\s*20px/);
  assert.match(ruleOf(".sr-k .ui-icon"), /margin-right:\s*6px/);
  assert.match(ruleOf(".sr-k.has-ic"), /white-space:\s*nowrap/);
  const all = stripC(read("desktop.css")), app = stripC(read("app.css"));
  assert.ok(all.indexOf(".sr-k:not(.has-ic)") > all.indexOf("@media (min-width: 701px) {"), "inside the desktop block");
  // The phone's own .sr-* rules (spawn-reach-phone.test.js) are inside a max-width: 700px block; none leaks out of it.
  let outside = app;
  for (let at = outside.indexOf("@media (max-width: 700px)"); at >= 0; at = outside.indexOf("@media (max-width: 700px)")) {
    let depth = 0, i = outside.indexOf("{", at);
    do { depth += outside[i] === "{" ? 1 : outside[i] === "}" ? -1 : 0; i++; } while (depth > 0);
    outside = outside.slice(0, at) + outside.slice(i);
  }
  assert.doesNotMatch(outside, /\.sr-(k|grid)/, "no reach rule outside the phone's own block");
});

// #374: an acknowledged sso_direct connection says "Full access" from the server's full_access boolean, nothing else.
test("full access: a full_access connection says the label in the scope, the card row and the facts (#374)", () => {
  assert.strictEqual(AWS_FULL_ACCESS_TEXT, "Full access: no read-only default, no write window");
  const p = { runtime: "box", bin: "claude", claude: true, aws_connections: ["sbx"], network: "allowlist" };
  const meta = { aws_connections: [{ name: "sbx", mode: "sso_direct", full_access: true }] };
  const m = reachModel({ profile: p, tier: "box", cwd: "/w", meta, creds: null });
  assert.strictEqual(m.cloud[0].scope, AWS_FULL_ACCESS_TEXT + ".");
  assert.strictEqual(m.cloud[0].facts.fullAccess, true);
  const rows = reachRows({ profile: p, tier: "box", cwd: "/w", meta, creds: null });
  assert.strictEqual(byK(rows, "AWS")[0].v, "sbx · " + AWS_FULL_ACCESS_TEXT);
  assert.strictEqual(byK(rows, "AWS")[0].danger, AWS_FULL_ACCESS_TEXT, "the label is drawn in the danger tone");
  // the credentials view alone is enough when meta lacks the entry
  const r2 = reachRows({ profile: p, tier: "box", cwd: "/w", meta: {}, creds: { aws: [{ name: "sbx", mode: "sso_direct", full_access: true }] } });
  assert.strictEqual(byK(r2, "AWS")[0].v, "sbx · " + AWS_FULL_ACCESS_TEXT);
});

test("full access: sso_direct without full_access keeps the read-only words, and a gate state never makes the label (#374)", () => {
  const p = { runtime: "box", bin: "claude", claude: true, aws_connections: ["sbx"], network: "allowlist" };
  for (const c of [{ name: "sbx", mode: "sso_direct" }, { name: "sbx", mode: "sso_direct", state: "not_read_only", full_access_ack: { state: "acknowledged" } }, { name: "sbx", mode: "sso_direct", full_access: "true" }]) {
    const m = reachModel({ profile: p, tier: "box", cwd: "/w", meta: { aws_connections: [c] }, creds: { aws: [c] } });
    assert.strictEqual(m.cloud[0].scope, "Read only. Uses the SSO role directly.");
    assert.ok(!m.cloud[0].facts.fullAccess);
    const rows = reachRows({ profile: p, tier: "box", cwd: "/w", meta: { aws_connections: [c] }, creds: null });
    assert.ok(!byK(rows, "AWS")[0].v.includes("Full access"));
    assert.strictEqual(byK(rows, "AWS")[0].danger, undefined);
  }
});

test("paintReachRows: a row's danger part is its own red span, also after a PROD tag (#374)", () => {
  const ctx = reachPanel();
  const box = new RNode("div");
  ctx.paintReachRows(box, [
    { k: "AWS", v: "sbx · " + AWS_FULL_ACCESS_TEXT, name: "sbx", danger: AWS_FULL_ACCESS_TEXT },
    { k: "AWS", v: "live · " + AWS_FULL_ACCESS_TEXT, name: "live", prod: true, danger: AWS_FULL_ACCESS_TEXT },
    { k: "AWS", v: "ro · read only", name: "ro" },
  ], {});
  const vals = box.find("sr-v");
  const red = (v) => v.find("c-red").map((n) => n.textContent);
  assert.deepStrictEqual(red(vals[0]), [AWS_FULL_ACCESS_TEXT]);
  assert.strictEqual(vals[0].textContent, "sbx · " + AWS_FULL_ACCESS_TEXT);
  assert.deepStrictEqual(red(vals[1]), [AWS_FULL_ACCESS_TEXT]);
  assert.deepStrictEqual(vals[1].find("sr-prod").map((n) => n.textContent), ["PROD"]);
  assert.strictEqual(vals[1].textContent, "livePROD · " + AWS_FULL_ACCESS_TEXT);
  assert.deepStrictEqual(red(vals[2]), []);
});

// --- #375: a Host session on this machine's own login ---------------------------------------------------------------
const SP = require("../static/spawnpreview.js");
const { ownLoginChoices, ownLoginDefault, OWN_LOGIN_VALUE } = SP;

test("ownLoginChoices: every kind the project binds, detected or not, GitHub then AWS, the binding's words, never tokens (#375, #414)", () => {
  assert.deepStrictEqual(ownLoginChoices({ github_owners: ["acme"], aws_connections: ["staging-read", "prod"], tokens: ["t"] }),
    [{ kind: "github", label: "GitHub", note: " (read only, cannot push)" }, { kind: "aws", label: "AWS", note: " staging-read, prod" }]);
  assert.deepStrictEqual(ownLoginChoices({ github_owners: ["acme"], github_write: true }), [{ kind: "github", label: "GitHub", note: "" }]);
  assert.deepStrictEqual(ownLoginChoices({ aws_inline: { name: "x" } }), [{ kind: "aws", label: "AWS", note: "" }], "the old inline binding has no connection name");
  // what this machine has a login for does not enter: a second argument, if a caller still passes one, is ignored
  const p = { github_owners: ["acme"], aws_connections: ["a"] };
  for (const machine of [[], undefined, ["github"], ["aws"], ["github", "aws"], ["x"]]) {
    assert.deepStrictEqual(ownLoginChoices(p, machine).map((c) => c.kind), ["github", "aws"], "machine " + JSON.stringify(machine));
  }
  assert.strictEqual(ownLoginChoices.length, 1, "the machine is not a parameter");
  assert.deepStrictEqual(ownLoginChoices({ github_owners: ["acme"] }).map((c) => c.kind), ["github"]);
  assert.deepStrictEqual(ownLoginChoices({ aws_connections: ["a"] }).map((c) => c.kind), ["aws"]);
  assert.deepStrictEqual(ownLoginChoices({ github_owners: [] }), [], "an empty binding is no binding");
  assert.deepStrictEqual(ownLoginChoices({ tokens: ["t"] }), []);
  assert.deepStrictEqual(ownLoginChoices({}), []);
  assert.deepStrictEqual(ownLoginChoices(null), []);
  assert.strictEqual(OWN_LOGIN_VALUE, "this machine's login");
});

test("ownLoginDefault: GitHub when the project binds it and this machine has its own login; AWS never (D8, as the server)", () => {
  const p = { github_owners: ["acme"], aws_connections: ["a"] };
  assert.deepStrictEqual(ownLoginDefault(p, ["github", "aws"]), ["github"]);
  assert.deepStrictEqual(ownLoginDefault(p, ["github"]), ["github"]);
  assert.deepStrictEqual(ownLoginDefault(p, ["aws"]), [], "AWS is never the machine login by default");
  assert.deepStrictEqual(ownLoginDefault(p, []), []);
  assert.deepStrictEqual(ownLoginDefault(p, null), []);
  assert.deepStrictEqual(ownLoginDefault({ aws_connections: ["a"] }, ["github", "aws"]), [], "no GitHub binding, no default");
  assert.deepStrictEqual(ownLoginDefault(null, ["github"]), []);
});

test("the own-login words are the spec's (§7, mock-D3)", () => {
  assert.strictEqual(SP.OWN_LOGIN_YOURS, "your login");
  assert.strictEqual(SP.OWN_LOGIN_PROJECT, "the project's binding");
  assert.strictEqual(SP.OWN_LOGIN_NO_PUSH, " (read only, cannot push)");
  assert.strictEqual(SP.OWN_LOGIN_ONCE, "For this start only.");
  for (const gone of ["OWN_LOGIN_BINDING", "OWN_LOGIN_MACHINE", "ownLoginNoPush"]) assert.ok(!(gone in SP), gone + " has no caller left (R11)");
  assert.ok(!/Use the binding|Use this machine's login/.test(read("spawnpreview.js") + read("spawnpanel.js") + read("tierpick.js")));
});

test("reachRows on Host: a kind on this machine's login is one row saying so, with no full-access part (#375)", () => {
  const prof = { name: "p", runtime: "host", aws_connections: ["a", "b"], github_owners: ["acme"] };
  const meta = { aws_connections: [{ name: "a", write_capable: false }, { name: "b", write_capable: true, full_access: true }] };
  const rows = (extra) => reachRows(Object.assign({ profile: prof, tier: "host", meta }, extra));
  const base = rows({});
  assert.ok(base.filter((r) => r.id === "aws").length === 2);
  const aws = rows({ ownLogin: ["aws"] });
  const awsRows = aws.filter((r) => r.id === "aws");
  assert.deepEqual(awsRows, [{ k: "AWS", id: "aws", v: "this machine's login" }]);
  assert.deepEqual(aws.find((r) => r.id === "github"), base.find((r) => r.id === "github"));
  const gh = rows({ ownLogin: ["github"] });
  assert.equal(gh.find((r) => r.id === "github").v, "this machine's login");
  assert.deepEqual(gh.filter((r) => r.id === "aws"), base.filter((r) => r.id === "aws"));
  const boxBase = reachRows({ profile: prof, tier: "box", meta });
  assert.deepEqual(reachRows({ profile: prof, tier: "box", meta, ownLogin: ["aws", "github"] }), boxBase);
});

test("paintReachRows (U3): the sign-in line is text, amber when it needs you, and Sign in names its profile", () => {
  const ctx = reachPanel();
  const box = new RNode("div");
  ctx.paintReachRows(box, [{ k: "AWS", id: "aws", v: "a · read only", name: "a", signin: { text: "expired", tone: "warn", needsSignIn: true, profile: "corp" } }], {});
  const line = box.find("sr-signin")[0];
  assert.strictEqual(line.textContent, "Sign-in: expired");
  assert.ok(line.has("tone-warn"));
  const btn = box.find("sr-signin-btn")[0];
  assert.strictEqual(btn.getAttribute("aria-label"), "Sign in to corp");
  assert.strictEqual(btn.textContent, "Sign in");
  assert.ok(btn.has("btn") && btn.has("btn-sm"));
  assert.strictEqual(box.find("sr-v")[0].find("sr-signin").length, 1, "the line sits in the value cell");
});
test("paintReachRows (U3): a state that needs nothing has no button and no amber; a row without signin draws none", () => {
  const ctx = reachPanel();
  const box = new RNode("div");
  ctx.paintReachRows(box, [
    { k: "AWS", id: "aws", v: "a · read only", name: "a", signin: { text: "signed in until 11:00", tone: "ok", needsSignIn: false, profile: "corp" } },
    { k: "AWS", id: "aws", v: "b · read only", name: "b" },
  ], {});
  assert.strictEqual(box.find("sr-signin").length, 1);
  assert.ok(!box.find("sr-signin")[0].has("tone-warn"));
  assert.strictEqual(box.find("sr-signin-btn").length, 0);
});
test("paintReachRows (U3): the flow for a profile is drawn once, under the first row that uses it", () => {
  const ctx = reachPanel();
  ctx.ssoFlowNodes = () => [new RNode("p")];
  const vm = require("node:vm");
  vm.runInContext('spawnSSO.set("corp", {st:{state:"waiting"}})', ctx);
  const box = new RNode("div");
  const sg = { text: "expired", tone: "warn", needsSignIn: true, profile: "corp" };
  ctx.paintReachRows(box, [
    { k: "AWS", id: "aws", v: "a · read only", name: "a", signin: sg },
    { k: "AWS", id: "aws", v: "b · read only", name: "b", signin: sg },
  ], {});
  assert.strictEqual(box.find("sr-ssoflow").length, 1);
  const grid = box.find("sr-grid")[0];
  assert.deepStrictEqual(grid.children.map((c) => c.className.split(" ")[0]), ["sr-row", "sr-ssoflow", "sr-row"], "under the first row, before the second");
});
test("paintReachRows (U3): a gone flow shows its message as a hint, and the Sign in button stays", () => {
  const ctx = reachPanel();
  ctx.ssoFlowNodes = () => [];
  const vm = require("node:vm");
  vm.runInContext('spawnSSO.set("corp", {state:"gone", msg:"Sign-in timed out."})', ctx);
  const box = new RNode("div");
  ctx.paintReachRows(box, [{ k: "AWS", id: "aws", v: "a", name: "a", signin: { text: "expired", tone: "warn", needsSignIn: true, profile: "corp" } }], {});
  const hint = box.find("sr-ssoflow")[0].find("hint")[0];
  assert.strictEqual(hint.textContent, "Sign-in timed out.");
  assert.strictEqual(box.find("sr-signin-btn").length, 1);
});
test("paintReachRows (U3): a flow whose rows say nothing about sign-in is not drawn", () => {
  const ctx = reachPanel();
  const vm = require("node:vm");
  vm.runInContext('spawnSSO.set("corp", {st:{state:"waiting"}})', ctx);
  const box = new RNode("div");
  ctx.paintReachRows(box, [{ k: "AWS", id: "aws", v: "a", name: "a" }], {});
  assert.strictEqual(box.find("sr-ssoflow").length, 0);
});

// spawnSignIn: the flow driver, with the credentials.js calls stubbed.
function signInCtx(start) {
  const ctx = reachPanel();
  const log = { renders: 0, refetch: 0, watches: [], starts: 0, closeListeners: [] };
  const dlg = { open: true, addEventListener: (ev, fn) => log.closeListeners.push([ev, fn]) };
  ctx.$ = (id) => (id === "spawn-modal" ? dlg : null);
  ctx.renderSpawnReach = () => { log.renders++; };
  ctx.spawnCredsRefetch = () => { log.refetch++; };
  ctx.awsErrText = (er) => "ERR " + er.message;
  ctx.ssoSourceStart = async (p) => { log.starts++; return start(p); };
  ctx.ssoSourceWatch = (p, hooks) => { log.watches.push(hooks); return 7 + log.watches.length; };
  log.cleared = [];
  ctx.clearInterval = (id) => { log.cleared.push(id); };
  return { ctx, log, dlg };
}
// JSON round trip: a value made inside the vm context has that realm's prototypes, which deepStrictEqual compares.
const spawnSSOGet = (ctx, p) => JSON.parse(JSON.stringify(require("node:vm").runInContext("spawnSSO.get(" + JSON.stringify(p) + ")", ctx)));
const spawnSSOHas = (ctx, p) => require("node:vm").runInContext("spawnSSO.has(" + JSON.stringify(p) + ")", ctx);

test("spawnSignIn: a started flow is kept, watched, and a finished sign-in clears it and re-reads the credentials", async () => {
  const { ctx, log } = signInCtx(() => ({ st: { state: "waiting", code: "ABCD" } }));
  await ctx.spawnSignIn("corp");
  assert.deepStrictEqual(spawnSSOGet(ctx, "corp"), { st: { state: "waiting", code: "ABCD" } });
  assert.strictEqual(log.watches.length, 1);
  assert.ok(log.renders >= 1);
  const h = log.watches[0];
  assert.strictEqual(h.alive(), true);
  h.onState({ st: { state: "ok" } });
  assert.deepStrictEqual(spawnSSOGet(ctx, "corp"), { st: { state: "ok" } });
  const rendersBefore = log.renders;
  h.onEnd("ok");
  assert.strictEqual(spawnSSOHas(ctx, "corp"), false);
  assert.strictEqual(log.refetch, 1);
  assert.ok(log.renders > rendersBefore, "the box repaints at once, not only when the re-read lands");
  assert.doesNotThrow(() => h.onStop(1), "onStop is mandatory and callable");
});
test("spawnSignIn: a failed flow stays so Try again can run it again", async () => {
  const { ctx, log } = signInCtx(() => ({ st: { state: "waiting" } }));
  await ctx.spawnSignIn("corp");
  const h = log.watches[0];
  h.onState({ st: { state: "failed" } });
  h.onEnd("failed");
  assert.deepStrictEqual(spawnSSOGet(ctx, "corp"), { st: { state: "failed" } });
  assert.strictEqual(log.refetch, 0);
  await ctx.spawnSignIn("corp");
  assert.strictEqual(log.starts, 2);
});
test("spawnSignIn: the host command is stored as is, an error as a gone flow with the sentence; neither starts a watch", async () => {
  let a = signInCtx(() => ({ state: "cmd", command: "aws sso login --profile corp" }));
  await a.ctx.spawnSignIn("corp");
  assert.deepStrictEqual(spawnSSOGet(a.ctx, "corp"), { state: "cmd", command: "aws sso login --profile corp" });
  assert.strictEqual(a.log.watches.length, 0);
  a = signInCtx(() => ({ error: new Error("no broker") }));
  await a.ctx.spawnSignIn("corp");
  assert.deepStrictEqual(spawnSSOGet(a.ctx, "corp"), { state: "gone", msg: "ERR no broker" });
  assert.strictEqual(a.log.watches.length, 0);
});
test("spawnSignIn: ignored while a start for that profile is out; another profile is not held up", async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const { ctx, log } = signInCtx(async () => { await gate; return { st: { state: "waiting" } }; });
  const first = ctx.spawnSignIn("corp");
  await ctx.spawnSignIn("corp");
  assert.strictEqual(log.starts, 1, "the second press did not ask again");
  const other = ctx.spawnSignIn("other");
  assert.strictEqual(log.starts, 2);
  release();
  await Promise.all([first, other]);
  assert.strictEqual(log.watches.length, 2, "one watch each, none for the ignored press");
});
test("spawnPanelOpen: reopening clears the flows, and a watch of the old open stops being alive (a close and reopen within one tick too)", async () => {
  const { ctx, log } = signInCtx(() => ({ st: { state: "waiting" } }));
  await ctx.spawnSignIn("corp");
  const h = log.watches[0];
  assert.strictEqual(h.alive(), true);
  ctx.syncSpawnPreview = () => {};
  ctx.spawnPanelOn = () => false;
  ctx.spawnPanelOpen();
  assert.strictEqual(spawnSSOHas(ctx, "corp"), false);
  assert.strictEqual(h.alive(), false, "the dialog is still open, yet the old watch is not alive");
});
test("spawnSignIn: closing the dialog makes the watch not alive and a start that finishes after the close is dropped", async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const { ctx, log } = signInCtx(async () => { await gate; return { st: { state: "waiting" } }; });
  const p = ctx.spawnSignIn("corp");
  const closed = log.closeListeners.find(([ev]) => ev === "close");
  assert.ok(closed, "a close listener is registered on the dialog");
  closed[1]();
  release();
  await p;
  assert.strictEqual(spawnSSOHas(ctx, "corp"), false);
  assert.strictEqual(log.watches.length, 0);
});
test("spawnSignIn: a second press while the sign-in is waiting starts nothing; the button is disabled; Try again after a failure still works", async () => {
  const { ctx, log } = signInCtx(() => ({ st: { state: "waiting" } }));
  await ctx.spawnSignIn("corp");
  await ctx.spawnSignIn("corp");
  assert.strictEqual(log.starts, 1);
  assert.strictEqual(log.watches.length, 1);
  ctx.ssoFlowNodes = () => [];
  const row = [{ k: "AWS", id: "aws", v: "a", name: "a", signin: { text: "expired", tone: "warn", needsSignIn: true, profile: "corp" } }];
  const box = new RNode("div");
  ctx.paintReachRows(box, row, {});
  assert.strictEqual(box.find("sr-signin-btn")[0].disabled, true);
  log.watches[0].onState({ st: { state: "failed" } });
  const box2 = new RNode("div");
  ctx.paintReachRows(box2, row, {});
  assert.strictEqual(box2.find("sr-signin-btn")[0].disabled, false);
  await ctx.spawnSignIn("corp");
  assert.strictEqual(log.starts, 2);
});
test("spawnSignIn: a host-command or gone flow does not block another press", async () => {
  const { ctx, log } = signInCtx(() => ({ state: "cmd", command: "aws sso login" }));
  await ctx.spawnSignIn("corp");
  await ctx.spawnSignIn("corp");
  assert.strictEqual(log.starts, 2);
});
test("spawnSignIn: close and reopen clear the interval of each live watch, and a watch that stopped is not cleared again", async () => {
  const { ctx, log } = signInCtx(() => ({ st: { state: "waiting" } }));
  await ctx.spawnSignIn("corp"); // watch id 8
  const closed = log.closeListeners.find(([ev]) => ev === "close");
  closed[1]();
  assert.deepStrictEqual(log.cleared, [8], "close clears the watch's interval");
  await ctx.spawnSignIn("other"); // id 9
  ctx.syncSpawnPreview = () => {};
  ctx.spawnPanelOn = () => false;
  ctx.spawnPanelOpen();
  assert.deepStrictEqual(log.cleared, [8, 9], "reopen clears the next one");
  ctx.spawnPanelOn = () => true; // the stub above was for the reopen only; sign-in is the desktop's
  await ctx.spawnSignIn("third"); // id 10
  log.watches[2].onStop(10); // the watch stopped itself
  closed[1]();
  assert.deepStrictEqual(log.cleared, [8, 9], "a stopped watch is not cleared again");
});

test("spawnCwdChoice: the config's default_cwd comes after the profile's own and its last folder, before the first usable workspace", () => {
  const p = { name: "claude" };
  const c = "/home/u/work";
  assert.deepStrictEqual(spawnCwdChoice({ profile: p, last: null, workspaces: WS, tier: "box", configCwd: c }), { cwd: c, source: "config" });
  assert.deepStrictEqual(spawnCwdChoice({ profile: { ...p, default_cwd: "/home/u/d" }, workspaces: WS, tier: "box", configCwd: c }), { cwd: "/home/u/d", source: "profile" });
  assert.deepStrictEqual(spawnCwdChoice({ profile: p, last: { agent: "claude", cwd: "/home/u/p" }, workspaces: WS, tier: "box", configCwd: c }), { cwd: "/home/u/p", source: "last" });
  assert.deepStrictEqual(spawnCwdChoice({ profile: p, last: { agent: "bash", cwd: "/home/u/p" }, workspaces: WS, tier: "box", configCwd: c }), { cwd: c, source: "config" });
  assert.deepStrictEqual(spawnCwdChoice({ profile: p, last: null, workspaces: WS, tier: "box", configCwd: "" }), { cwd: "/home/u/proj", source: "default" });
});

test("spawnWsNoteFor: a folder from the config says it is the default workspace", () => {
  assert.strictEqual(spawnWsNoteFor("config", 3, "/home/u/work"), "Default folder · type to filter · ↵ to pick");
});

test("spawnCwdReselect: a config prefill is the dialog's, so a profile switch chooses again", () => {
  const o = { source: "config", prefill: "/home/u/work", cwd: "/home/u/work", text: "/home/u/work", profile: { name: "b", default_cwd: "/home/u/b" }, configCwd: "/home/u/work" };
  assert.deepStrictEqual(spawnCwdReselect(o), { cwd: "/home/u/b", source: "profile" });
  assert.strictEqual(spawnCwdReselect({ ...o, text: "/home/u/typed" }), null);
});

test("reach, Box · clone with no copy yet: a private copy made when you start, the original's .git read-only, work home as branches", () => {
  const rows = reachRows({ profile: { name: "claude", claude: true, network: "open" }, tier: "box", clone: true, copyOf: "~/work/repo", cwd: "~/work/repo" });
  const v = Object.fromEntries(rows.map((r) => [r.k, r.v]));
  assert.strictEqual(v.Files, "a private copy of ~/work/repo, made when you start · read/write");
  assert.strictEqual(v.Original, "~/work/repo/.git read-only · the box cannot change your history");
  assert.strictEqual(v["Work home"], "as box/<branch> branches in ~/work/repo");
  assert.deepStrictEqual(rows.slice(0, 3).map((r) => r.k), ["Files", "Original", "Work home"]);
  assert.strictEqual(rows[0].path, "~/work/repo");
  assert.strictEqual(rows[1].path, "~/work/repo/.git");
  assert.ok(!rows.some((r) => / read\/write · nothing else/.test(r.v) && r.v.startsWith("~/work/repo")), "never the repo itself read/write");
});

test("reach: copyOf is ignored on Host and without clone:true", () => {
  const base = { profile: { name: "c", claude: true }, cwd: "~/w", copyOf: "~/w" };
  assert.strictEqual(reachRows({ ...base, tier: "host", clone: true })[0].v, "your whole user account");
  assert.strictEqual(reachRows({ ...base, tier: "box", clone: false })[0].v, "~/w read/write · nothing else on this machine");
  assert.strictEqual(reachRows({ ...base, tier: "box" })[0].v, "~/w read/write · nothing else on this machine");
});

// I-1 (final review): the caller sends copyOf only when Start will make a NEW copy. That includes a profile whose copy is of another
// repo: its own rows (its copy, its original) would describe the wrong repo, so the rows are the new copy's. A profile whose copy is
// of this repo gets no copyOf from the caller and keeps its own rows.
test("reach, Box · clone: a copy profile of ANOTHER repo shows the new copy's rows; of this repo, its own rows", () => {
  const profA = { name: "claude-repoA", claude: true, clone_of: "/home/u/work/repoA", default_cwd: "/home/u/box-clones/claude-repoA", auto_return: true };
  const other = reachRows({ profile: profA, tier: "box", clone: true, copyOf: "~/work/repoB", cwd: "~/work/repoB" });
  const v = Object.fromEntries(other.map((r) => [r.k, r.v]));
  assert.strictEqual(v.Files, "a private copy of ~/work/repoB, made when you start · read/write");
  assert.strictEqual(v.Original, "~/work/repoB/.git read-only · the box cannot change your history");
  assert.strictEqual(v["Work home"], "as box/<branch> branches in ~/work/repoB");
  assert.ok(!other.some((r) => /repoA/.test(r.v + (r.path || ""))), "nothing says repoA");
  assert.strictEqual(other[0].path, "~/work/repoB");
  // this repo's own copy: no copyOf, the profile's own rows
  const own = reachRows({ profile: profA, tier: "box", clone: true, cwd: "~/box-clones/claude-repoA" });
  assert.ok(!own[0].v.includes("made when you start"));
  assert.match(own[0].v, /^~\/box-clones\/claude-repoA read\/write/);
  assert.ok(own.some((r) => r.k === "Original" && /repoA/.test(r.path)), "its own original");
});

test("touch line: nothing bound reads as nothing, never 'no credentials' (it read as 'not signed in')", () => {
  assert.strictEqual(profileTouchLine({ name: "claude" }, "runc"), "");
  assert.strictEqual(profileTouchLine({ name: "h", runtime: "host" }, "runc"), "", "Host too: the line leaves the tier to the cards (#340)");
  assert.strictEqual(profileTouchLine({ name: "b", host_block: "x" }, "runc"), "Never run on Host");
  assert.strictEqual(profileTouchLine({ name: "b", runtime: "box", runtime_asked: "box" }, ""), "needs a box · unavailable");
});

test("pickSpawnProfile: a profile the copy dialog made for a start that failed is picked next, while it exists", () => {
  const list = [{ name: "claude" }, { name: "claude-repo" }, { name: "zsh" }];
  assert.strictEqual(pickSpawnProfile(list, { agent: "claude" }, "zsh", "claude-repo"), "claude-repo");
  assert.strictEqual(pickSpawnProfile(list, { agent: "claude" }, "zsh", "gone"), "claude", "deleted since: today's pick");
  assert.strictEqual(pickSpawnProfile(list, { agent: "claude" }, "zsh", "zsh"), "claude", "never the shell");
  assert.strictEqual(pickSpawnProfile(list, { agent: "claude" }, "zsh"), "claude", "no record: unchanged");
  assert.strictEqual(pickSpawnProfile(list, null, "zsh", "claude-repo"), "claude-repo", "with no last spawn too (a first start)");
});

// ---- reachSummary: the one line the "What it gets" box shows closed (spec §7) -----------------------------------------------

// The summary as the user reads it: the title, the parts joined with " · ", and the closed chevron.
const sumText = (parts) => REACH_TITLE + ": " + parts.map((p) => p.t).join(" · ") + " ▸";
const WORK = { name: "work", runtime: "box", network: "allowlist", aws_connections: ["staging-read"], tokens: ["grafana-prod"],
  context_paths: ["/home/u/docs"], egress_allow: ["a.example.com", "b.example.com"] };
const WORK_META = { aws_connections: [{ name: "staging-read" }, { name: "prod-admin", full_access: true }], static_tokens: [{ name: "grafana-prod" }] };
const WORK_BOX = { profile: WORK, tier: "box", meta: WORK_META, cwd: "~/work", cwdFull: "/home/u/work" };
const WORK_HOST = { ...WORK_BOX, tier: "host" };
const NO_CREDS_BOX = { profile: { name: "c", runtime: "box", network: "open" }, tier: "box", meta: WORK_META };
const OPEN_BOX = { profile: { name: "o", runtime: "box", network: "open", aws_connections: ["staging-read"] }, tier: "box", meta: WORK_META };
const FULL = { profile: { name: "f", runtime: "box", network: "allowlist", aws_connections: ["prod-admin"] }, tier: "box", meta: WORK_META };

test("REACH_TITLE is What it gets", () => {
  assert.strictEqual(REACH_TITLE, "What it gets");
});

test("reachSummary: one line, full access in danger, websites built-in list + N", () => {
  assert.strictEqual(sumText(reachSummary(WORK_BOX)), "What it gets: AWS staging-read · token grafana-prod · 1 folder it can read · websites: built-in list + 2 ▸");
  assert.strictEqual(reachSummary(NO_CREDS_BOX).find((p) => /^websites/.test(p.t)).t, "websites: any public website");
  assert.strictEqual(reachSummary(OPEN_BOX).find((p) => /^websites/.test(p.t)).t, "websites: any public website");
  assert.strictEqual(reachSummary(WORK_HOST).find((p) => /^websites/.test(p.t)).t, "websites: not contained");
  assert.strictEqual(reachSummary(FULL).find((p) => p.tone === "danger").t, "AWS prod-admin (full access)");
  assert.deepStrictEqual(reachSummary(WORK_BOX).filter((p) => p.tone), [], "no full access, no danger part");
});

test("reachSummary: folders count, GitHub, websites with no extra domains, nothing to say", () => {
  const prof = (over) => ({ ...WORK_BOX, profile: { ...WORK, ...over } });
  const texts = (o) => reachSummary(o).map((p) => p.t);
  assert.ok(texts(prof({ context_paths: ["/a", "/b", "/c"] })).includes("3 folders it can read"));
  assert.ok(!texts(prof({ context_paths: [] })).some((t) => /folder/.test(t)));
  assert.strictEqual(texts(prof({ egress_allow: [] })).pop(), "websites: built-in list");
  assert.ok(texts(prof({ github_owners: ["acme", "culiops"] })).includes("GitHub acme, culiops"));
  // a token's own hosts are on the allowlist too: they count once with the project's domains
  const withHosts = { ...WORK_BOX, meta: { ...WORK_META, static_tokens: [{ name: "grafana-prod", hosts: [{ host: "g.example.com" }, { host: "a.example.com" }] }] } };
  assert.strictEqual(texts(withHosts).pop(), "websites: built-in list + 3");
  // no network posture on the profile, nothing bound: no websites part and no parts at all
  assert.deepStrictEqual(reachSummary({ profile: { name: "bare" }, tier: "box", meta: WORK_META }), []);
  assert.deepStrictEqual(reachSummary(undefined), []);
});

test("reachSummary on Host: AWS on this machine's login is one 'AWS your login' and no connection is listed (R4)", () => {
  const own = (kinds) => reachSummary({ ...WORK_HOST, profile: { ...WORK, github_owners: ["acme"] }, ownLogin: kinds }).map((p) => p.t);
  assert.deepStrictEqual(own(["aws"]), ["AWS your login", "GitHub acme", "token grafana-prod", "websites: not contained"]);
  assert.deepStrictEqual(own(["github", "aws"]), ["AWS your login", "GitHub your login", "token grafana-prod", "websites: not contained"]);
  assert.deepStrictEqual(own([]), ["AWS staging-read", "GitHub acme", "token grafana-prod", "websites: not contained"]);
  // on Box the choice is not a thing: ownLogin is ignored
  assert.ok(reachSummary({ ...WORK_BOX, ownLogin: ["aws"] }).some((p) => p.t === "AWS staging-read"));
  // a private copy read as in place has no original's shared files to count
  const cl = { ...WORK_BOX, profile: { ...WORK, clone_of: "/home/u/repo", clone_share: ["README.md"], context_paths: [] } };
  assert.ok(reachSummary(cl).some((p) => p.t === "1 folder it can read"), "the original's shared files are read-only reach");
  assert.ok(!reachSummary({ ...cl, clone: false }).some((p) => /folder/.test(p.t)), "clone: false drops them, as reachRows does");
});

// R16: the closed box must not hide a state that needs the user (#384-style visibility): the summary carries it in amber.
const signinCreds = (state, until) => ({ store: { initialized: true, locked: false }, aws: [{ name: "staging-read", status: "ok", source_profile: "sso-a", signin: { state, until } }] });
const LOCKED = { store: { initialized: true, locked: true, platform: "linux" }, aws: [] };

test("reachSummary carries the amber word when a row needs you: an AWS sign-in, a locked store (R16)", () => {
  const warn = (o) => reachSummary(o).filter((p) => p.tone);
  assert.deepStrictEqual(warn({ ...WORK_BOX, creds: signinCreds("expired") }), [{ t: "AWS staging-read (sign-in: expired)", tone: "warn" }]);
  assert.deepStrictEqual(warn({ ...WORK_BOX, creds: signinCreds("never") }), [{ t: "AWS staging-read (sign-in: not signed in)", tone: "warn" }]);
  const soon = new Date(Date.parse("2026-12-05T10:10:00Z")).toISOString();
  assert.deepStrictEqual(warn({ ...WORK_BOX, creds: signinCreds("signed_in", soon), nowMs: Date.parse("2026-12-05T10:00:00Z") }),
    [{ t: "AWS staging-read (sign-in: expires in 10 min)", tone: "warn" }]);
  // the part keeps its place in the line, where the connection was
  assert.strictEqual(sumText(reachSummary({ ...WORK_BOX, creds: signinCreds("expired") })),
    "What it gets: AWS staging-read (sign-in: expired) · token grafana-prod · 1 folder it can read · websites: built-in list + 2 ▸");
  // nothing needs you: no amber part
  assert.deepStrictEqual(warn({ ...WORK_BOX, creds: signinCreds("renewable") }), []);
  assert.deepStrictEqual(warn({ ...WORK_BOX, creds: null }), []);
  // the locked store is its own amber part, last
  const parts = reachSummary({ ...WORK_BOX, creds: LOCKED });
  assert.deepStrictEqual(parts[parts.length - 1], { t: "credential store locked", tone: "warn" });
  assert.deepStrictEqual(warn({ ...WORK_BOX, creds: LOCKED }), [{ t: "credential store locked", tone: "warn" }]);
  // AWS on this machine's login on Host: no connection, so no sign-in to ask for
  assert.deepStrictEqual(warn({ ...WORK_HOST, creds: signinCreds("expired"), ownLogin: ["aws"] }), []);
  // full access keeps the danger tone and still says the sign-in
  const full = reachSummary({ ...FULL, creds: { store: { initialized: true }, aws: [{ name: "prod-admin", status: "ok", source_profile: "s", signin: { state: "expired" } }] } });
  assert.deepStrictEqual(full.filter((p) => p.tone), [{ t: "AWS prod-admin (full access) (sign-in: expired)", tone: "danger" }]);
});

test("reachNeedsYou: a warn row, or an AWS sign-in that is amber or offers Sign in (R16)", () => {
  const { reachNeedsYou } = SP;
  assert.strictEqual(reachNeedsYou(reachRows({ ...WORK_BOX, creds: signinCreds("expired") })), true);
  assert.strictEqual(reachNeedsYou(reachRows({ ...WORK_BOX, creds: signinCreds("never") })), true);
  assert.strictEqual(reachNeedsYou(reachRows({ ...WORK_BOX, creds: LOCKED })), true);
  assert.strictEqual(reachNeedsYou(reachRows({ ...WORK_BOX, creds: signinCreds("renewable") })), false);
  assert.strictEqual(reachNeedsYou(reachRows(WORK_BOX)), false);
  assert.strictEqual(reachNeedsYou([{ k: "AWS", v: "x", signin: { text: "x", tone: "", needsSignIn: true } }]), true, "a Sign in button needs you");
  assert.strictEqual(reachNeedsYou([]), false);
  assert.strictEqual(reachNeedsYou(undefined), false);
});

// ---- #409: the remote MCP servers a box would leave out ---------------------------------------------------------------

const MCP_PREVIEW = [
  { name: "kb", host: "mcp.example-kb.com", port: 443, code: "not_allowed", allowable: true },
  { name: "tracker", host: "mcp.tracker.example.net", port: 443, code: "not_allowed", allowable: true },
  { name: "plain", host: "mcp.plain.example.org", port: 80, code: "http" },
];

test("reachSummary with MCP rows: an amber word after the websites, before the locked store", () => {
  const parts = reachSummary({ ...WORK_BOX, mcpRows: MCP_PREVIEW });
  assert.deepStrictEqual(parts.slice(-2), [{ t: "websites: built-in list + 2" }, { t: "3 MCP servers left out", tone: "warn" }]);
  const locked = reachSummary({ ...WORK_BOX, mcpRows: MCP_PREVIEW, creds: LOCKED }).map((p) => p.t);
  assert.deepStrictEqual(locked.slice(-3), ["websites: built-in list + 2", "3 MCP servers left out", "credential store locked"]);
  assert.strictEqual(reachSummary({ ...WORK_BOX, mcpRows: MCP_PREVIEW.slice(0, 1) }).pop().t, "1 MCP server left out");
  // Host, or no rows, or an empty list: no word
  assert.ok(!reachSummary({ ...WORK_HOST, mcpRows: MCP_PREVIEW }).some((p) => /MCP/.test(p.t)));
  assert.ok(!reachSummary({ ...WORK_BOX }).some((p) => /MCP/.test(p.t)));
  assert.ok(!reachSummary({ ...WORK_BOX, mcpRows: [] }).some((p) => /MCP/.test(p.t)));
  assert.ok(!reachSummary({ ...WORK_BOX, mcpRows: null }).some((p) => /MCP/.test(p.t)));
});

test("reachRows with MCP rows: one MCP row right after Websites; closed by default", () => {
  const rows = reachRows({ ...WORK_BOX, mcpRows: MCP_PREVIEW });
  const at = rows.findIndex((r) => r.k === "Websites");
  assert.strictEqual(rows[at + 1].k, "MCP");
  assert.strictEqual(rows[at + 1].id, "mcp");
  assert.strictEqual(rows[at + 1].mcp.lines.length, 3);
  assert.strictEqual(rows.filter((r) => r.k === "MCP").length, 1);
  assert.strictEqual(SP.reachNeedsYou(rows), false, "the MCP row alone does not open the box (mock-A-01)");
  assert.ok(!reachRows({ ...WORK_HOST, mcpRows: MCP_PREVIEW }).some((r) => r.k === "MCP"));
  assert.ok(!reachRows({ ...WORK_BOX }).some((r) => r.k === "MCP"));
  assert.ok(!reachRows({ ...WORK_BOX, mcpRows: [] }).some((r) => r.k === "MCP"));
  for (const r of rows) assert.doesNotMatch(r.k + " " + r.v, /profile|allowlist|Domain|Network/);
});
