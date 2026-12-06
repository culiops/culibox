"use strict";
// #375, #414: which kinds a Host start takes from this machine's own login. The Host card says it on its Uses line, and Change opens
// one radio pair per kind this machine has a login for (desktop only). A Host start sends the list the Host lines show, the default
// until Change was used, on the desktop and the phone (R30); an absent field is the server's default (D8), for API callers. The real tier.js, spawnpreview.js, spawnpanel.js and tierpick.js run in one scope
// against the shared fake DOM; app.js is read as source.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const { ICON_SRC } = require("./iconpage.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const { spawnPayload } = require("../static/spawnform.js");

// The spec's `work` (mock-D2/D3): GitHub (read only) and AWS staging-read bound, a token, and a folder Host leaves out.
const WORK = {
  name: "work", runtime: "box", github_owners: ["acme"], github_permissions: { contents: "read" }, aws_connections: ["staging-read"],
  tokens: ["grafana-prod"], host_drops: ["context paths"], host_guardrail: ["AWS binding", "GitHub binding", "token binding"],
};

function page(over) {
  const doc = { activeElement: null };
  doc.createElement = (t) => new Node(t, doc);
  doc.createElementNS = (ns, t) => doc.createElement(t);
  doc.createTextNode = (t) => new Text(t);
  const els = {};
  for (const id of ["tierpick", "tierpick-host", "tierpick-doc", "runtime-seg", "spawn"]) els[id] = doc.createElement("div");
  els["spawn-ws-input"] = doc.createElement("input");
  els["tierpick-host"].hidden = true;
  els["runtime-seg"].dataset.value = "box";
  const calls = [];
  const box = {
    console, document: doc, window: { HOME_DIR: "/home/u", innerWidth: 1280 }, els, calls,
    boxRuntime: "runc", cloneUnavailable: "", ownLogins: ["github"], profile: WORK, cwd: "/home/u/w", desktop: true, awscEntries: [],
    $: (id) => els[id] || null,
    currentProfile: () => box.profile,
    getCwd: () => box.cwd,
    shortPath: (p) => p,
    drawerDesktop: () => box.desktop,
    segValue: (el) => (el && el.dataset && el.dataset.value) || "",
    setSegValue: (el, v) => { el.dataset.value = v; },
    setSpawnCwd: () => {}, onSpawnCwdChanged: () => {}, updateRuntimeWarning: () => {}, syncCritRmRow: () => {},
    // tierPick's own calls (a card pick): Change and the radios must never cause one.
    paintSpawnAcctHint: () => calls.push("tierPick"),
  };
  Object.assign(box, over || {});
  const ctx = vm.createContext(box);
  vm.runInContext([ICON_SRC, read("tier.js"), read("docslinks.js"), read("spawnpreview.js"), read("spawnpanel.js"), read("tierpick.js")].join("\n"), ctx);
  // spawnpanel.js's page-wide derive steps read the whole dialog: counted here, not run.
  box.syncSpawnPreview = () => calls.push("syncSpawnPreview");
  box.syncSpawnCopyLine = () => {};
  box.syncSpawnGate = () => {};
  const run = (code) => {
    const r = vm.runInContext(code, ctx);
    return r && typeof r === "object" ? JSON.parse(JSON.stringify(r)) : r;
  };
  const host = els["tierpick-host"];
  return { box, els, calls, run, host, doc };
}
const cards = (pg) => pg.els.tierpick.querySelectorAll('div[role="radio"]');
const changeBtn = (pg) => pg.host.querySelector("button.tp-change");
const groups = (pg) => pg.host.querySelectorAll('div[role="radiogroup"]');
const radiosOf = (g) => g.querySelectorAll("input");
const labelsOf = (g) => g.querySelectorAll("label").map((l) => l.textContent);
const checkedOf = (g) => g.querySelectorAll("label").filter((l) => l.querySelector("input").checked).map((l) => l.textContent);
const usesLine = (pg) => pg.host.querySelectorAll(".tp-host-l").map((n) => n.textContent).find((t) => t.startsWith("Uses: "));
const pick = (g, text) => {
  const lab = g.querySelectorAll("label").find((l) => l.textContent === text);
  assert.ok(lab, "a radio labelled " + text);
  const r = lab.querySelector("input");
  r.checked = true;
  r.onchange({ target: r });
  return r;
};
const isInsideRadio = (n) => { for (let x = n.parent; x; x = x.parent) if (x.attrs && x.attrs.role === "radio") return true; return false; };

test("Change lists every kind the project binds, detected or not; radio order puts the default first; For this start only", () => {
  const pg = page();
  pg.run('tierPick("host")');
  assert.strictEqual(pg.host.hidden, false);
  assert.strictEqual(usesLine(pg), "Uses: AWS staging-read · GitHub your login · token grafana-prod Change", "the default is on the Uses line before Change");
  const ch = pg.host.querySelectorAll("button.tp-change");
  assert.strictEqual(ch.length, 1);
  assert.strictEqual(ch[0].textContent, "Change");
  assert.strictEqual(ch[0].attrs.type, "button");
  assert.strictEqual(ch[0].attrs["aria-expanded"], "false");
  assert.strictEqual(groups(pg).length, 0, "closed until Change");
  ch[0].click();
  assert.strictEqual(changeBtn(pg).attrs["aria-expanded"], "true");
  const gs = groups(pg);
  assert.strictEqual(gs.length, 2, "an AWS group too, though this machine has no AWS login: the project binds it");
  assert.strictEqual(gs[0].querySelector(".tp-own-k").textContent, "GitHub:");
  assert.strictEqual(gs[0].attrs["aria-label"], "GitHub");
  assert.deepStrictEqual(labelsOf(gs[0]), ["your login", "the project's binding (read only, cannot push)"]);
  assert.deepStrictEqual(checkedOf(gs[0]), ["your login"]);
  assert.deepStrictEqual(labelsOf(gs[1]), ["the project's binding staging-read", "your login"]);
  assert.deepStrictEqual(checkedOf(gs[1]), ["the project's binding staging-read"]);
  assert.ok(radiosOf(gs[0]).every((r) => r.type === "radio" && r.attrs.name === "tp-own-github"), "one native radio group per kind");
  assert.strictEqual(pg.host.querySelector(".tp-own-once").textContent, "For this start only.");
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), ["github"], "opening Change alone changes nothing: the default shown is sent (R30)");
  // A writable binding has nothing to warn about.
  pg.box.profile = { ...WORK, github_write: true };
  pg.run("renderTierPick()");
  assert.deepStrictEqual(labelsOf(groups(pg)[0]), ["your login", "the project's binding"]);

  // Both logins on this machine: AWS's default is the binding, so it comes first.
  const both = page({ ownLogins: ["github", "aws"] });
  both.run('tierPick("host")');
  changeBtn(both).click();
  const [gh, aws] = groups(both);
  assert.deepStrictEqual(labelsOf(gh), ["your login", "the project's binding (read only, cannot push)"]);
  assert.strictEqual(aws.querySelector(".tp-own-k").textContent, "AWS:");
  assert.deepStrictEqual(labelsOf(aws), ["the project's binding staging-read", "your login"]);
  assert.deepStrictEqual(checkedOf(aws), ["the project's binding staging-read"]);

  // No login on this machine: Change is still there (the project binds both), binding first and checked, and nothing is sent.
  const none = page({ ownLogins: [] });
  none.run('tierPick("host")');
  assert.strictEqual(usesLine(none), "Uses: AWS staging-read · GitHub the project's binding · token grafana-prod Change");
  changeBtn(none).click();
  assert.strictEqual(groups(none).length, 2);
  for (const g of groups(none)) assert.strictEqual(checkedOf(g)[0].startsWith("the project's binding"), true);
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), ["github"]);
  assert.deepStrictEqual(none.run("spawnOwnLoginToSend()"), []);
  // A project that binds neither GitHub nor AWS has nothing to choose: no Change.
  const tokensOnly = page({ ownLogins: ["github", "aws"], profile: { ...WORK, github_owners: [], aws_connections: [] } });
  tokensOnly.run('tierPick("host")');
  assert.strictEqual(changeBtn(tokensOnly), null);
  // Change closes again.
  changeBtn(both).click();
  assert.strictEqual(groups(both).length, 0);
});

// The reach box's rows for what the screen says now: reachRows with the own-login list "What it gets" draws (spawnOwnLoginForReach).
const reachOwn = (pg) => {
  const rows = pg.run('reachRows({ profile: currentProfile(), tier: "host", cwd: "/home/u/w", meta: { aws_connections: [], static_tokens: [] }, ownLogin: spawnOwnLoginForReach() })');
  const v = (k) => (rows.find((r) => r.k === k) || {}).v;
  return { github: v("GitHub"), aws: v("AWS") };
};

test("#414 rework: a project that binds GitHub (read only) and AWS offers both kinds on a machine with no detected login, and every surface follows a pick", () => {
  const pg = page({ ownLogins: [], awscEntries: [] });
  pg.box.profile = { ...WORK, tokens: [] };
  pg.run('tierPick("host")');
  const BIND_GH = "the project's binding (read only, cannot push)", BIND_AWS = "the project's binding staging-read";
  assert.strictEqual(usesLine(pg), "Uses: AWS staging-read · GitHub the project's binding Change", "no detection: the binding, as before");
  changeBtn(pg).click();
  const [gh, aws] = groups(pg);
  assert.strictEqual(groups(pg).length, 2);
  assert.deepStrictEqual(labelsOf(gh), [BIND_GH, "your login"], "GitHub: the binding first");
  assert.deepStrictEqual(checkedOf(gh), [BIND_GH]);
  assert.deepStrictEqual(labelsOf(aws), [BIND_AWS, "your login"], "AWS: the binding first");
  assert.deepStrictEqual(checkedOf(aws), [BIND_AWS]);
  for (const g of groups(pg)) assert.strictEqual(radiosOf(g).length, 2, "both radios");
  assert.deepStrictEqual(pg.run("spawnOwnLoginPicked()"), [], "the default is unchanged: no login detected");
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), []);
  assert.deepStrictEqual(reachOwn(pg), { github: "acme/* · read, 1-hour tokens", aws: "staging-read · read only" });

  // GitHub on your login, then AWS.
  pick(gh, "your login");
  assert.deepStrictEqual(pg.run("spawnOwnLoginPicked()"), ["github"]);
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), ["github"]);
  assert.strictEqual(usesLine(pg), "Uses: AWS staging-read · GitHub your login Change");
  assert.strictEqual(reachOwn(pg).github, "this machine's login");
  assert.strictEqual(reachOwn(pg).aws, "staging-read · read only");
  pick(groups(pg)[1], "your login");
  assert.deepStrictEqual(pg.run("spawnOwnLoginPicked()"), ["github", "aws"]);
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), ["github", "aws"], "the wire's fixed order");
  assert.deepStrictEqual(spawnPayload({ agent: "work", runtime: "host", hostOwnLogin: pg.run("spawnOwnLoginToSend()") }).host_own_login, ["github", "aws"]);
  assert.strictEqual(usesLine(pg), "Uses: AWS your login · GitHub your login Change");
  assert.deepStrictEqual(reachOwn(pg), { github: "this machine's login", aws: "this machine's login" });
  assert.deepStrictEqual(checkedOf(groups(pg)[0]), ["your login"]);
  assert.deepStrictEqual(checkedOf(groups(pg)[1]), ["your login"]);

  // Back to the binding for both: [] again, and the words and rows with it.
  pick(groups(pg)[0], BIND_GH);
  pick(groups(pg)[1], BIND_AWS);
  assert.deepStrictEqual(pg.run("spawnOwnLoginPicked()"), []);
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), []);
  assert.strictEqual(usesLine(pg), "Uses: AWS staging-read · GitHub the project's binding Change");
  assert.deepStrictEqual(reachOwn(pg), { github: "acme/* · read, 1-hour tokens", aws: "staging-read · read only" });

  // A GitHub-only project and an AWS-only project each offer just their kind.
  for (const [over, kind] of [[{ aws_connections: [] }, "GitHub:"], [{ github_owners: [], github_permissions: undefined }, "AWS:"]]) {
    const one = page({ ownLogins: [] });
    one.box.profile = { ...WORK, ...over };
    one.run('tierPick("host")');
    changeBtn(one).click();
    assert.deepStrictEqual(groups(one).map((g) => g.querySelector(".tp-own-k").textContent), [kind]);
  }
});

test("#414 rework: with this machine's GitHub login detected, GitHub keeps 'your login' first and checked; AWS stays the binding first", () => {
  const pg = page({ ownLogins: ["github"] });
  pg.run('tierPick("host")');
  changeBtn(pg).click();
  const [gh, aws] = groups(pg);
  assert.deepStrictEqual(labelsOf(gh), ["your login", "the project's binding (read only, cannot push)"]);
  assert.deepStrictEqual(checkedOf(gh), ["your login"]);
  assert.deepStrictEqual(labelsOf(aws), ["the project's binding staging-read", "your login"]);
  assert.deepStrictEqual(checkedOf(aws), ["the project's binding staging-read"]);
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), ["github"]);
  assert.strictEqual(reachOwn(pg).github, "this machine's login");
  // Choosing AWS "your login" works on a machine whose AWS login was not detected; the default for GitHub stays.
  pick(aws, "your login");
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), ["github", "aws"]);
  assert.strictEqual(usesLine(pg), "Uses: AWS your login · GitHub your login · token grafana-prod Change");
});

test("picking the binding for GitHub makes spawnOwnLoginToSend [] and the Uses line say 'GitHub the project's binding'", () => {
  const pg = page({ ownLogins: ["github", "aws"] });
  pg.run('tierPick("host")');
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), ["github"], "R30: the default the Uses line shows is sent before Change too");
  assert.deepStrictEqual(pg.run("spawnOwnLoginPicked()"), ["github"], "the default before Change");
  changeBtn(pg).click();
  const before = pg.calls.filter((c) => c === "syncSpawnPreview").length;
  pick(groups(pg)[0], "the project's binding (read only, cannot push)");
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), [], "Review Focus 1: an explicit empty list");
  assert.deepStrictEqual(pg.run("spawnOwnLoginPicked()"), []);
  assert.strictEqual(usesLine(pg), "Uses: AWS staging-read · GitHub the project's binding · token grafana-prod Change");
  assert.ok(pg.calls.filter((c) => c === "syncSpawnPreview").length > before, "the reach box follows");
  assert.deepStrictEqual(spawnPayload({ agent: "work", runtime: "host", hostOwnLogin: pg.run("spawnOwnLoginToSend()") }).host_own_login, []);
  // AWS on your login too: the binding's connection leaves the Uses line (R4), and both kinds are sent.
  pick(groups(pg)[1], "your login");
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), ["aws"]);
  assert.strictEqual(usesLine(pg), "Uses: AWS your login · GitHub the project's binding · token grafana-prod Change");
  pick(groups(pg)[0], "your login");
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), ["github", "aws"], "the wire's fixed order");
  assert.deepStrictEqual(checkedOf(groups(pg)[0]), ["your login"]);
  assert.deepStrictEqual(checkedOf(groups(pg)[1]), ["your login"]);
  // Back to the defaults by hand: still sent, as picked (the server default could differ by then).
  pick(groups(pg)[1], "the project's binding staging-read");
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), ["github"]);
});

test("a profile change forgets the Change choice (spawnOwnLoginToSend is the default again)", () => {
  const pg = page();
  pg.run('tierPick("host")');
  changeBtn(pg).click();
  pick(groups(pg)[0], "the project's binding (read only, cannot push)");
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), []);
  pg.run("spawnOwnLoginReset()"); // syncRuntimeField, on a profile change and on every open
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), [], "C3: the reset forgets what was drawn; nothing undrawn is sent");
  assert.deepStrictEqual(pg.run("spawnOwnLoginPicked()"), ["github"], "the default again");
  pg.run("renderTierPick()"); // syncRuntimeField's next step
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), ["github"], "the default again, sent as shown (R30)");
  assert.strictEqual(groups(pg).length, 0, "Change is closed again");
  assert.match(read("app.js"), /tierReset\(\);[^\n]*\n\s*spawnOwnLoginReset\(\);/, "syncRuntimeField resets it with the card");
  // A runtime change forgets it too (tierPick), so Host -> Box -> Host starts from the default.
  changeBtn(pg).click();
  pick(groups(pg)[0], "the project's binding (read only, cannot push)");
  pg.run('tierPick("box")');
  assert.strictEqual(pg.run("spawnOwnLoginToSend()"), null, "nothing is sent on Box");
  assert.deepStrictEqual(pg.run("spawnOwnLoginPicked()"), [], "nothing on Box");
  assert.strictEqual(pg.host.hidden, true, "the Host lines go with the Host card");
  assert.strictEqual(pg.host.children.length, 0);
  pg.run('tierPick("host")');
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), ["github"], "back on Host: the default, not the earlier pick");
  assert.strictEqual(groups(pg).length, 0);
});

test("the phone sends the list its Host lines show (R30), and has no Change: a pick made on the desktop does not travel", () => {
  const pg = page();
  pg.run('tierPick("host")');
  changeBtn(pg).click();
  pick(groups(pg)[0], "the project's binding (read only, cannot push)");
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), []);
  pg.box.desktop = false; // narrowed to the phone after Change: the phone shows the default, and sends it
  pg.els["runtime-seg"].dataset.value = "host";
  assert.deepStrictEqual(pg.run("spawnOwnLoginPicked()"), ["github"], "the phone's Uses line says the default");
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), [], "C3: its lines are not drawn yet, so nothing the screen said is sent: the binding");
  pg.run('spawnOwnLoginShown("phone", spawnOwnLoginPicked())'); // what app.js updateTierExplain does when it draws the phone's Host lines
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), ["github"], "and once drawn, that is what it sends");
  assert.deepStrictEqual(spawnPayload({ agent: "work", runtime: "host", hostOwnLogin: pg.run("spawnOwnLoginToSend()") }).host_own_login, ["github"]);
  // A phone that never had a desktop: no Change anywhere; the default shown is sent on Host, nothing on Box.
  const ph = page({ desktop: false });
  ph.els["runtime-seg"].dataset.value = "host";
  assert.strictEqual(ph.run("spawnOwnLoginView()"), null);
  ph.run('spawnOwnLoginShown("phone", spawnOwnLoginPicked())');
  assert.deepStrictEqual(ph.run("spawnOwnLoginToSend()"), ["github"]);
  assert.deepStrictEqual(ph.run("spawnOwnLoginPicked()"), ["github"]);
  ph.els["runtime-seg"].dataset.value = "box";
  assert.deepStrictEqual(ph.run("spawnOwnLoginPicked()"), []);
  assert.strictEqual(ph.run("spawnOwnLoginToSend()"), null, "nothing on Box");
});

test("spawnOwnLoginPicked: a kind picked as your login stays when the machine's detection changes; only the default follows it", () => {
  const pg = page({ ownLogins: ["github", "aws"] });
  pg.run('tierPick("host")');
  changeBtn(pg).click();
  pick(groups(pg)[1], "your login");
  assert.deepStrictEqual(pg.run("spawnOwnLoginPicked()"), ["github", "aws"]);
  pg.box.ownLogins = ["github"]; // the next /api/meta says the AWS login is gone: the pick is the user's, the server takes it
  assert.deepStrictEqual(pg.run("spawnOwnLoginPicked()"), ["github", "aws"]);
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), ["github", "aws"], "C3: what the Host lines drew");
  pg.run("renderTierPick()");
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), ["github", "aws"], "still the user's pick after the redraw");
  assert.deepStrictEqual(checkedOf(groups(pg)[1]), ["your login"]);
  // The GitHub default is what follows the detection: picked back to the binding it stays the binding.
  pick(groups(pg)[0], "the project's binding (read only, cannot push)");
  pg.box.ownLogins = [];
  pg.run("renderTierPick()");
  assert.deepStrictEqual(pg.run("spawnOwnLoginPicked()"), ["aws"]);
  // No meta yet (the page global not set): no default, but Change still offers what the project binds.
  const bare = page();
  delete bare.box.ownLogins;
  bare.run('tierPick("host")');
  assert.deepStrictEqual(bare.run("spawnOwnLoginPicked()"), []);
  assert.strictEqual(changeBtn(bare).textContent, "Change");
});

// C3 (security fix-wave Low 1, R30): the list a Host start sends is the one the Host lines drew, never one recomputed at Start from
// the 30 s /api/meta poll. A poll that changes this machine's logins while Host is picked redraws the lines (spawnOwnLoginsChanged,
// from applyBoxMeta), so the list sent follows what is on screen.
test("C3 desktop: a GitHub login gained after the Host lines were drawn is not sent until the lines say so", () => {
  const pg = page({ ownLogins: [] });
  pg.els["spawn-modal"] = { open: true };
  pg.run('tierPick("host")');
  assert.strictEqual(usesLine(pg), "Uses: AWS staging-read · GitHub the project's binding · token grafana-prod Change");
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), []);
  pg.box.ownLogins = ["github"]; // the poll's applyBoxMeta, before anything redraws
  assert.strictEqual(usesLine(pg), "Uses: AWS staging-read · GitHub the project's binding · token grafana-prod Change", "the screen still says the binding");
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), [], "so the binding is sent, never ['github']");
  pg.run("spawnOwnLoginsChanged()"); // what applyBoxMeta calls when the kinds changed
  assert.strictEqual(usesLine(pg), "Uses: AWS staging-read · GitHub your login · token grafana-prod Change", "redrawn from the new answer");
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), ["github"], "and the list sent is the one now on screen");
  // The login goes away again: the same, the other way.
  pg.box.ownLogins = [];
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), ["github"], "drawn, so sent; the server refuses nothing it would not");
  pg.run("spawnOwnLoginsChanged()");
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), []);
  // A closed dialog is not redrawn by a poll, and Box sends nothing whatever was drawn.
  pg.els["spawn-modal"].open = false;
  pg.box.ownLogins = ["github"];
  pg.run("spawnOwnLoginsChanged()");
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), []);
  pg.els["spawn-modal"].open = true;
  pg.run('tierPick("box")');
  pg.run("spawnOwnLoginsChanged()");
  assert.strictEqual(pg.run("spawnOwnLoginToSend()"), null, "nothing on Box");
});

test("C3: a Host card that draws no Host lines (Host off for this project) records nothing, so nothing is sent from an older draw", () => {
  const pg = page({ ownLogins: ["github"] });
  pg.run('tierPick("host")');
  assert.deepStrictEqual(pg.run("spawnOwnLoginToSend()"), ["github"]);
  pg.box.profile = Object.assign({}, WORK, { host_block: "box_only" });
  pg.run("spawnOwnLoginReset(); renderTierPick()"); // a profile change: syncRuntimeField resets, then redraws
  assert.strictEqual(pg.host.hidden, true, "no Host lines");
  assert.deepStrictEqual(pg.run("spawnOwnLoginDrawn"), { desktop: null, phone: null, reach: null });
});

test("C3: applyBoxMeta asks for the redraw only when this machine's login kinds changed", () => {
  const app = read("app.js");
  const m = /\nfunction applyBoxMeta\(/.exec(app);
  const src = app.slice(m.index + 1, app.indexOf("\n}\n", m.index) + 2);
  const calls = [];
  const ctx = vm.createContext({ ownLogins: [], spawnOwnLoginsChanged: () => calls.push([...ctx.ownLogins]) });
  vm.runInContext(src + "\nthis.apply = applyBoxMeta;", ctx);
  ctx.apply({ own_logins: [] });
  assert.deepStrictEqual(calls, [], "same kinds: no redraw");
  ctx.apply({ own_logins: ["github"] });
  ctx.apply({ own_logins: ["github", "gitlab"] });
  ctx.apply({ own_logins: [] });
  assert.deepStrictEqual(JSON.parse(JSON.stringify(calls)), [["github"], []], "one redraw per change, after ownLogins holds the new kinds");
  // A page without spawnpanel.js (no hook) still reads the kinds.
  const bare = vm.createContext({ ownLogins: [] });
  vm.runInContext(src + "\nthis.apply = applyBoxMeta;", bare);
  bare.apply({ own_logins: ["aws"] });
  assert.deepStrictEqual([...bare.ownLogins], ["aws"]);
});

test("cards are div role=radio with aria-checked; Space and Enter pick; a click on Change or a radio does not re-pick", () => {
  const pg = page({ profile: { ...WORK, host_block: "" } });
  pg.run("renderTierPick()");
  const cs = cards(pg);
  assert.strictEqual(cs.length, 3);
  assert.strictEqual(pg.els.tierpick.children.length, 3, "the radiogroup holds the three cards and nothing else");
  for (const c of cs) {
    assert.strictEqual(c.tag, "div");
    assert.ok(c.className.split(" ").includes("tp"));
    assert.strictEqual(c.attrs["aria-pressed"], undefined, "a radio, not a toggle button");
  }
  // work has no private-copy setup, so Box · clone is off: out of the tab order, as a disabled button was
  assert.deepStrictEqual(cs.map((c) => c.tabIndex), [0, -1, 0], "each enabled card is in the tab order");
  assert.deepStrictEqual(cs.map((c) => c.attrs["aria-checked"]), ["true", "false", "false"]);
  const key = (el, k, extra) => {
    const ev = Object.assign({ key: k, prevented: false, preventDefault() { this.prevented = true; } }, extra);
    el.onkeydown(ev);
    return ev;
  };
  const enter = key(cs[2], "Enter");
  assert.ok(enter.prevented);
  assert.strictEqual(pg.els.tierpick.dataset.value, "host");
  assert.deepStrictEqual(cards(pg).map((c) => c.attrs["aria-checked"]), ["false", "false", "true"]);
  const space = key(cards(pg)[0], " ");
  assert.ok(space.prevented, "Space does not scroll the dialog");
  assert.strictEqual(pg.els.tierpick.dataset.value, "box");
  for (const [k, extra] of [["a", {}], ["Enter", { ctrlKey: true }], ["Enter", { metaKey: true }], ["Tab", {}]]) {
    const ev = key(cards(pg)[2], k, extra);
    assert.strictEqual(ev.prevented, false, k + " " + JSON.stringify(extra) + " is not the card's");
    assert.strictEqual(pg.els.tierpick.dataset.value, "box");
  }
  // Change and the radios live outside the radiogroup, under the Host card: never inside a radio (R17).
  key(cards(pg)[2], " ");
  changeBtn(pg).click();
  const ch = changeBtn(pg);
  const radios = radiosOf(groups(pg)[0]);
  for (const n of [ch, ...radios]) {
    assert.ok(!isInsideRadio(n), "not inside a role=radio");
    assert.ok(!pg.els.tierpick.contains(n), "not inside the radiogroup");
  }
  const picks = pg.calls.filter((c) => c === "tierPick").length;
  ch.click(); // closes
  changeBtn(pg).click(); // opens again
  pick(groups(pg)[0], "the project's binding (read only, cannot push)");
  assert.strictEqual(pg.calls.filter((c) => c === "tierPick").length, picks, "no card pick from Change or a radio");
  assert.strictEqual(pg.els.tierpick.dataset.value, "host");
  // A disabled card is a radio that says so, out of the tab order, and nothing picks it.
  const blocked = page({ profile: { ...WORK, host_block: "it runs only in a box" } });
  blocked.run("renderTierPick()");
  const h = cards(blocked)[2];
  assert.strictEqual(h.attrs["aria-disabled"], "true");
  assert.strictEqual(h.tabIndex, -1);
  assert.strictEqual(h.title, "It runs only in a box.");
  assert.ok(!h.onclick && !h.onkeydown, "no handler on a disabled card");
  assert.strictEqual(blocked.host.hidden, true);
});

test("the focus stays on the control the user used: a card, Change, a radio", () => {
  const pg = page({ ownLogins: ["github", "aws"] });
  pg.run("renderTierPick()");
  const host = cards(pg)[2];
  host.focus();
  host.onkeydown({ key: " ", preventDefault() {} });
  const now = pg.doc.activeElement;
  assert.ok(now !== host && pg.els.tierpick.contains(now), "the redrawn card");
  assert.strictEqual(now.attrs["aria-checked"], "true");
  assert.strictEqual(now.attrs["data-tp-focus"], "card-host");
  changeBtn(pg).focus();
  changeBtn(pg).click();
  assert.strictEqual(pg.doc.activeElement, changeBtn(pg), "Change, redrawn open");
  const r = groups(pg)[1].querySelectorAll("input")[1]; // AWS: your login
  r.focus();
  r.checked = true;
  r.onchange({ target: r });
  const f = pg.doc.activeElement;
  assert.ok(f !== r && pg.host.contains(f), "the same radio after the redraw, so arrow keys keep working");
  assert.strictEqual(f.attrs.name, "tp-own-aws");
  assert.strictEqual(f.attrs.value, "mine");
  assert.strictEqual(f.checked, true);
  // A redraw while the focus is elsewhere leaves it there.
  const other = pg.doc.createElement("input");
  other.focus();
  pg.run("renderTierPick()");
  assert.strictEqual(pg.doc.activeElement, other);
});

test("the Host lines are text nodes only: a server name with markup stays text", () => {
  const evil = "<img src=x onerror=alert(1)>";
  const pg = page({ ownLogins: ["github", "aws"], profile: { ...WORK, aws_connections: [evil], host_drops: [evil] } });
  pg.run('tierPick("host")');
  changeBtn(pg).click();
  assert.ok(usesLine(pg).includes("AWS " + evil));
  assert.ok(labelsOf(groups(pg)[1]).includes("the project's binding " + evil));
  assert.strictEqual(pg.host.querySelectorAll("img").length, 0);
  for (const f of ["tierpick.js", "spawnpanel.js"]) assert.ok(!/innerHTML|insertAdjacentHTML|outerHTML/.test(read(f)), f);
});

test("the submit never calls hostDropsConfirm and sends host_drops_bindings on Host with drops or a guardrail", () => {
  const src = read("app.js");
  assert.ok(!/hostDropsConfirm/.test(src) && !/hostDropsConfirm/.test(read("tierpick.js")));
  const at = src.indexOf('$("spawn").addEventListener("submit"');
  assert.ok(at > 0);
  const body = src.slice(at, src.indexOf("spawnSession(toSend", at));
  assert.ok(!/askConfirm|hostFull/.test(body), "no modal anywhere in the submit");
  assert.match(body, /const hostDrops = w\.runtime === "host" \? tierHostDrops\(currentProfile\(\)\) : \[\];/);
  assert.match(body, /const hostGuardrail = w\.runtime === "host" \? tierHostGuardrail\(currentProfile\(\)\) : \[\];/);
  const call = body.slice(body.indexOf("spawnPayload({"));
  assert.match(call, /hostDropsBindings: hostDrops\.length > 0 \|\| hostGuardrail\.length > 0,/);
  assert.match(call, /hostOwnLogin: spawnOwnLoginToSend\(\),/);
  assert.ok(!/spawnOwnLoginPicked/.test(body), "the submit reads the list through spawnOwnLoginToSend (R30: what the Host lines show)");
  // The copy dialog turns the start into a Box clone: no machine login to take.
  assert.match(body, /if \(copied\) \{[\s\S]*?delete req\.host_own_login;/);
});

test("the page reads own_logins from every /api/meta answer the box fields come from; unknown kinds are dropped", () => {
  const app = read("app.js");
  assert.match(app, /\nlet ownLogins = \[\];/);
  const src = (name) => {
    const m = new RegExp("function " + name + "\\(").exec(app);
    const end = app.indexOf("\n}\n", m.index);
    return app.slice(m.index, end + 2);
  };
  const ctx = vm.createContext({ ownLogins: [] });
  vm.runInContext(src("applyBoxMeta") + "\nthis.apply = applyBoxMeta;", ctx);
  ctx.apply({ own_logins: ["github", "aws"] });
  assert.deepStrictEqual([...ctx.ownLogins], ["github", "aws"]);
  ctx.apply({ own_logins: ["aws", "gitlab", 3, null] });
  assert.deepStrictEqual([...ctx.ownLogins], ["aws"]);
  ctx.apply({ own_logins: "github" });
  assert.deepStrictEqual([...ctx.ownLogins], []);
  ctx.apply(null);
  assert.deepStrictEqual([...ctx.ownLogins], []);
});

test("the old Credentials on Host block is gone, with its CSS and words (R11)", () => {
  const html = read("index.html");
  assert.ok(!/spawn-ownlogin|Credentials on Host/.test(html));
  for (const f of ["app.css", "desktop.css"]) assert.ok(!/spawn-ownlogin|\.sr-own/.test(read(f)), f);
  for (const f of ["spawnpanel.js", "spawnpreview.js", "tierpick.js", "app.js"]) {
    assert.ok(!/renderSpawnOwnLogin|OWN_LOGIN_BINDING|OWN_LOGIN_MACHINE|ownLoginNoPush|tierGuardrailLine|tierGuardrailParts|tierDropsLine|TP_GUARD_TAIL|tierOwnLoginGuard|tierOwnDep/.test(read(f)), f);
  }
  // #tierpick-host: after the radiogroup, before the docs link; hidden on the phone like the cards.
  const g = html.indexOf('id="tierpick"'), h = html.indexOf('id="tierpick-host"'), d = html.indexOf('id="tierpick-doc"');
  assert.ok(g > 0 && h > html.indexOf("</div>", g) && h < d, "a sibling after the radiogroup's closing tag");
  assert.match(html, /<div class="tierpick-host" id="tierpick-host" hidden><\/div>/);
  assert.match(read("app.css"), /#tierpick, #tierpick-host, /);
});

test("radios in the form have their own small-box rule, so #spawn input { width: 100% } does not stretch them (#375)", () => {
  const css = read("app.css");
  assert.match(css, /#spawn label\.spawn-check input\[type="radio"\] \{[^}]*width: 16px;[^}]*flex: none;/);
});
