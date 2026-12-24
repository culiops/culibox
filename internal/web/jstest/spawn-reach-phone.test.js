"use strict";
// #143: the phone's New session shows the "This agent will be able to" box, as the desktop does. Source level for the wiring (the
// gate order in syncSpawnPreview, spawnPanelOpen, spawnCredsRefetch) and the CSS, and a vm run of renderSpawnReach over the fake
// DOM for the painted rows. The browser check (390x800) is the controller's.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node: FakeNode, Text } = require("./fakedom.js");
// The real append takes strings (paintReachRows appends a label and a name as text); the shared fake takes nodes only.
class Node extends FakeNode {
  append(...cs) { super.append(...cs.map((c) => (typeof c === "string" ? new Text(c) : c))); }
}
const { copyDialogModel, cdRefusalFromCheck } = require("../static/copydialog.js");
const { reachRows, reachSummary, reachLeftOut, reachHasLibrary, reachNeedsYou, REACH_TITLE, spawnBoxGate, spawnReachNeedsBox, spawnStoreLocked } = require("../static/spawnpreview.js");
const { accHoldsCredentials } = require("../static/accessmodel.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

// The text of the `{ ... }` that opens at `open` (the index of its "{"), braces balanced.
function braced(src, open) {
  let depth = 0;
  for (let i = open; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}" && --depth === 0) return src.slice(open + 1, i);
  }
  throw new Error("unbalanced braces");
}
// A top-level function's source, from "function name(" to its closing brace at column 0.
function fnSrc(file, name) {
  const src = read(file);
  const m = new RegExp("^(?:async )?function " + name + "\\(", "m").exec(src);
  assert.ok(m, name + " is a top-level function of " + file);
  const end = src.indexOf("\n}\n", m.index);
  assert.ok(end > m.index, name + " ends at column 0");
  return src.slice(m.index, end + 2);
}
const rulesOf = (css) => [...css.replace(/\/\*[\s\S]*?\*\//g, "").matchAll(/([^{}]+)\{([^{}]*)\}/g)].map((m) => ({ sel: m[1].trim().split(/\s*,\s*/), body: m[2].replace(/\s+/g, " ").trim() }));

// Every `@media (max-width: 700px) { ... }` block of app.css, as one text.
function phoneCss() {
  const css = read("app.css");
  let out = "";
  for (const m of css.matchAll(/@media \(max-width: 700px\)\s*\{/g)) out += braced(css, m.index + m[0].length - 1) + "\n";
  return out;
}
const phoneRule = (sel) => rulesOf(phoneCss()).filter((r) => r.sel.includes(sel)).map((r) => r.body).join(" ");

test("app.css no longer hides #spawn-reach on the phone", () => {
  const css = read("app.css");
  assert.match(css, /#spawn-plist, #spawn-foot-hint, \.spawn-lbl-model \{ display: none; \}/);
  for (const r of rulesOf(css)) {
    if (!/display:\s*none/.test(r.body)) continue;
    for (const s of r.sel) {
      if (!s.includes("#spawn-reach")) continue;
      assert.ok(/:empty$|\[hidden\]$/.test(s), "#spawn-reach is hidden only when empty or [hidden]: " + s);
    }
  }
});

test("syncSpawnPreview paints the reach box before the desktop gate, and the profile list stays behind it", () => {
  const fn = fnSrc("spawnpanel.js", "syncSpawnPreview");
  const gate = fn.indexOf("if (!spawnPanelOn())");
  assert.ok(gate > 0);
  assert.ok(fn.indexOf("renderSpawnReach()") > 0 && fn.indexOf("renderSpawnReach()") < gate, "renderSpawnReach runs on the phone too");
  assert.ok(!/renderSpawnOwnLogin/.test(read("spawnpanel.js")), "the own-login block is gone: Change is on the Host card (#414)");
  assert.ok(fn.indexOf("spawnPlistSelect()") > gate, "the profile list is desktop-only");
});

test("spawnCredsRefetch and spawnPanelOpen read the credential state on the phone too; only the profile list is desktop-only", () => {
  assert.ok(!/spawnPanelOn/.test(fnSrc("spawnpanel.js", "spawnCredsRefetch")), "no desktop guard on the credentials read");
  const open = fnSrc("spawnpanel.js", "spawnPanelOpen");
  const gate = open.indexOf("if (!spawnPanelOn()) return;");
  assert.ok(gate > 0);
  assert.ok(open.indexOf("spawnCredsRefetch()") > 0 && open.indexOf("spawnCredsRefetch()") < gate, "creds are read before the gate");
  assert.ok(open.indexOf("renderSpawnPlist()") > gate, "the profile list is built behind the gate");
});

test("the phone's reach box has its own rules (a card, two columns, muted keys, a PROD chip, a warn row), and an empty box draws nothing", () => {
  const box = phoneRule("#spawn-reach");
  assert.match(box, /background:\s*var\(--panel\)/);
  assert.match(box, /border:\s*1px solid var\(--border\)/);
  assert.match(box, /padding:\s*\d+px \d+px/);
  assert.match(phoneRule("#spawn-reach:empty"), /display:\s*none/, "no empty padded card");
  assert.match(phoneRule(".sr-title"), /font-size:\s*12px/);
  assert.match(phoneRule(".sr-title"), /font-weight:\s*600/);
  assert.match(phoneRule(".sr-grid"), /grid-template-columns:\s*88px minmax\(0, 1fr\)/);
  assert.match(phoneRule(".sr-row"), /display:\s*contents/);
  assert.match(phoneRule(".sr-k"), /color:\s*var\(--muted\)/);
  assert.match(phoneRule(".sr-v"), /color:\s*var\(--fg\)/);
  assert.match(phoneRule(".sr-prod"), /color:\s*var\(--danger\)/, "PROD stays a red cue");
  assert.match(phoneRule(".sr-prod"), /border:\s*1px solid var\(--danger\)/);
  assert.match(phoneRule("#spawn-reach .c-red"), /color:\s*var\(--danger\)/, "the full-access part is red; .c-red is desktop.css's, so the phone needs its own");
  assert.match(phoneRule(".sr-row.tone-warn .sr-v"), /color:\s*var\(--warn\)/, "the warn row uses --warn, never --warn-fg (an agent needs you)");
  // The AWS row's sign-in line (#143): its own line, muted, and the warn colour in the warn tone, like the desktop reach box.
  assert.match(phoneRule("#spawn-reach .sr-signin"), /display:\s*block/, "its own line, not run on after the row's value");
  assert.match(phoneRule("#spawn-reach .sr-signin"), /color:\s*var\(--muted\)/);
  assert.match(phoneRule("#spawn-reach .sr-signin.tone-warn"), /color:\s*var\(--warn\)/, "--warn, never --warn-fg");
  assert.ok(!/--warn-fg/.test(phoneRule("#spawn-reach .sr-signin.tone-warn")));
});

test("every var(--x) a phone .sr-* rule reads without a fallback is declared (tokens.css, app.css's :root or kit.css's :root)", () => {
  // The kit (kit.css) is linked at every width and carries the palette and spacing tokens, so no token is desktop-only
  // any more: a .sr-* rule that reads a name nothing declares would silently drop the declaration.
  const kitCss = read("kit.css");
  const rootAt = kitCss.indexOf(":root {");
  assert.ok(rootAt >= 0, "kit.css has a :root block");
  const declared = (css) => new Set([...css.matchAll(/(--[a-z0-9-]+)\s*:/g)].map((m) => m[1]));
  const kitRoot = declared(braced(kitCss, kitCss.indexOf("{", rootAt)));
  const known = new Set([...declared(read("tokens.css")), ...declared(braced(read("app.css"), read("app.css").indexOf("{", read("app.css").indexOf(":root {")))), ...kitRoot]);
  assert.ok(kitRoot.has("--red") && kitRoot.has("--sp-2"), "kit.css's :root holds the tokens the phone's rules read: " + [...kitRoot].slice(0, 6));
  for (const t of ["--panel", "--border", "--fg", "--muted", "--danger", "--warn"]) assert.ok(known.has(t), t + " is declared");
  let checked = 0;
  for (const r of rulesOf(phoneCss())) {
    if (!r.sel.some((s) => /\.sr-|#spawn-reach/.test(s))) continue;
    checked++;
    for (const m of r.body.matchAll(/var\(\s*(--[a-z0-9-]+)\s*(,)?/g)) {
      if (known.has(m[1])) continue;
      assert.ok(m[2], r.sel.join(", ") + " reads " + m[1] + ", which nothing declares, with no fallback");
    }
  }
  assert.ok(checked >= 8, "the phone .sr-* rules were found: " + checked);
});

test("both .sr-* rule sets point at each other, so a change is made in both", () => {
  assert.match(read("desktop.css"), /app\.css's phone block/);
  assert.match(read("app.css"), /desktop\.css's \.sr-\* rules/);
});

// ---- renderSpawnReach over a fake DOM ---------------------------------------------------------------------------

const awsProfile = { name: "aws-ops", runtime: "box", runtime_asked: "box", bin: "claude", aws_connections: ["staging"], github_owners: ["culiops"] };
const awscEntries = [{ name: "staging", prod: true, write_capable: true }];

function page(over) {
  const summaries = [];
  const reach = new Node("div");
  const acctRow = new Node("div"); acctRow.hidden = true;
  const calls = [];
  const ctx = vm.createContext(Object.assign({
    console, Object, Array, String,
    window: { innerWidth: 390 },
    document: { createElement: (t) => new Node(t), createTextNode: (t) => new Text(t) },
    mobileActive: (w) => Number(w) <= 700,
    $: (id) => (id === "spawn-reach" ? reach : id === "spawn-account-row" ? acctRow : null),
    profile: awsProfile, metaLoaded: true, boxRuntime: "runc", boxUnavailableReason: "", boxDaemonReason: "",
    awscEntries, stEntries: [], bundleImports: [], spawnCreds: null, accountsCache: [],
    currentProfile: () => ctx.profile,
    spawnGateInput: () => ({ profile: ctx.profile, metaLoaded: ctx.metaLoaded, boxRuntime: ctx.boxRuntime, boxUnavailableReason: ctx.boxUnavailableReason, boxDaemonReason: ctx.boxDaemonReason, tier: "box" }),
    spawnWhere: () => ({ runtime: "box" }),
    spawnCurrentTier: () => "box",
    spawnCwdFor: () => "/home/u/infra", shortPath: (p) => p.replace("/home/u", "~"),
    spawnOwnLoginPicked: () => [],
    spawnOwnLoginForReach: () => ctx.spawnOwnLoginPicked(), // spawnpanel.js's (N1): on screen, the list the start sends
    spawnPhoneGitRepo: () => "",
    tierPhoneConvertNow: () => false, // R28: the phone's start plan (tierpick.js); none unless a test gives one
    spawnWsCheck: null, copyDialogModel, cdRefusalFromCheck, // spawnCopyPossible below is app.js's own, over the dialog's own verdict
    iconOf: () => "", ICON_REACH: {}, uiIcon: () => new Node("svg"),
    spawnBoxGate, spawnReachNeedsBox, REACH_TITLE, reachNeedsYou,
    accHoldsCredentials, spawnMCPFetch: () => null, // the left-out MCP preview (#409): a test that wants it gives its own
    spawnLibFetch: () => ({}), reachLeftOut, reachHasLibrary, // the library preview (Task 21), answered with nothing: a test that wants it gives its own
    reachSummary: (o) => { summaries.push(o); return reachSummary(o); },
    reachRows: (o) => { calls.push(o); return reachRows(o); },
  }, over));
  vm.runInContext(["spawnPanelEl", "renderSpawnReach", "paintReachRows"].map((n) => fnSrc("spawnpanel.js", n)).join("\n") + "\n" + fnSrc("app.js", "spawnCopyPossible"), ctx);
  return { ctx, reach, calls, summaries };
}
// What the box drew: the summary line (or the title of a box with no summary), then one [key, value text] per row, whether the rows
// are in the grid itself or inside the summary's body.
const gridRows = (g) => g.children.map((r) => [r.children[0].textContent, r.children[1].textContent]);
const drawn = (box) => box.children.map((c) => (c.className === "sr-grid" ? gridRows(c) : c.className === "reach-body" ? gridRows(c.children[0]) : c.textContent));

test("renderSpawnReach on the phone asks reachRows for the phone's words and paints the same rows as the desktop", () => {
  const locked = { store: { initialized: true, locked: true, platform: "linux" }, aws: [] };
  assert.strictEqual(spawnStoreLocked(locked), true);
  const on = (width) => {
    const p = page({ window: { innerWidth: width } });
    p.ctx.spawnCreds = locked;
    p.ctx.renderSpawnReach();
    return p;
  };
  const phone = on(390), desk = on(1280);
  assert.strictEqual(phone.calls.length, 1);
  assert.strictEqual(phone.calls[0].desktop, false);
  assert.strictEqual(desk.calls[0].desktop, true);
  const rows = (p) => drawn(p.reach)[1];
  assert.ok(rows(phone).length >= 3, "files, aws and the store at least: " + JSON.stringify(rows(phone)));
  const store = (r) => r.find((x) => x[0] === "Store");
  assert.ok(store(rows(phone)) && /before spawn$/.test(store(rows(phone))[1]), JSON.stringify(store(rows(phone))));
  assert.ok(/before starting$/.test(store(rows(desk))[1]));
  const strip = (r) => r.map((x) => (x[0] === "Store" ? [x[0], x[1].replace(/spawn$|starting$/, "")] : x));
  assert.deepStrictEqual(strip(rows(phone)), strip(rows(desk)), "the phone differs from the desktop only in the Store verb");
  // The locked store needs the user (R16): the summary says so and the box opens by default.
  assert.strictEqual(drawn(phone.reach)[0], "What it gets: AWS staging · GitHub culiops · credential store locked ▾");
  // The prod connection keeps its PROD tag, which the phone's CSS draws in --danger.
  assert.ok(phone.reach.querySelector(".sr-prod"));
});

test("renderSpawnReach draws one .reach-sum button, closed by default; a click shows today's rows (spec §7)", () => {
  const p = page({});
  p.ctx.renderSpawnReach();
  const sums = p.reach.querySelectorAll(".reach-sum");
  assert.strictEqual(sums.length, 1);
  const b = sums[0];
  assert.strictEqual(b.tag, "button");
  assert.strictEqual(b.attrs.type, "button");
  assert.strictEqual(b.attrs["aria-expanded"], "false");
  assert.strictEqual(b.textContent, "What it gets: AWS staging · GitHub culiops ▸");
  const body = p.reach.querySelector(".reach-body");
  assert.strictEqual(body.hidden, true, "the rows are hidden");
  assert.ok(body.querySelector(".sr-grid"), "but they are there, today's rows");
  assert.strictEqual(p.reach.querySelectorAll(".sr-title").length, 0, "no second heading over the summary");
  b.click();
  assert.strictEqual(b.attrs["aria-expanded"], "true");
  assert.strictEqual(body.hidden, false);
  assert.strictEqual(b.textContent, "What it gets: AWS staging · GitHub culiops ▾");
  assert.ok(!/This agent will be able to/.test(p.reach.textContent), "the old heading is gone");
  b.click();
  assert.strictEqual(b.attrs["aria-expanded"], "false");
  assert.strictEqual(body.hidden, true);
});

test("the box stays open across a redraw once opened, and a full-access connection is a danger span in the summary", () => {
  const p = page({ awscEntries: [{ name: "staging", full_access: true }] });
  p.ctx.renderSpawnReach();
  p.reach.querySelector(".reach-sum").click();
  p.ctx.renderSpawnReach(); // any form change redraws the box
  assert.strictEqual(p.reach.querySelector(".reach-sum").attrs["aria-expanded"], "true", "the user's open stands while the dialog is open");
  assert.strictEqual(p.reach.querySelector(".reach-body").hidden, false);
  const danger = p.reach.querySelector(".reach-sum").querySelectorAll(".tone-danger");
  assert.deepStrictEqual(danger.map((n) => n.textContent), ["AWS staging (full access)"]);
  p.reach.dataset.open = ""; // the dialog opening again resets it
  p.ctx.renderSpawnReach();
  assert.strictEqual(p.reach.querySelector(".reach-sum").attrs["aria-expanded"], "false");
});

// R16: a closed box must not hide a row that needs the user. It opens by default and the summary carries the amber part; the user
// can still close it, and that close stands across redraws until the dialog opens again.
test("a row that needs you opens the box by default and the summary says it in amber; the user's close stands (R16)", () => {
  const expired = { store: { initialized: true, locked: false }, aws: [{ name: "staging", status: "ok", source_profile: "sso-a", signin: { state: "expired" } }] };
  const p = page({ window: { innerWidth: 1280 }, spawnPanelOn: () => false }); // no Sign in button here: its flow is the next tests'
  p.ctx.spawnCreds = expired;
  p.ctx.renderSpawnReach();
  const sum = () => p.reach.querySelector(".reach-sum");
  assert.strictEqual(sum().attrs["aria-expanded"], "true", "open by default");
  assert.strictEqual(p.reach.querySelector(".reach-body").hidden, false);
  assert.strictEqual(sum().textContent, "What it gets: AWS staging (sign-in: expired) · GitHub culiops ▾");
  assert.deepStrictEqual(sum().querySelectorAll(".tone-warn").map((n) => n.textContent), ["AWS staging (sign-in: expired)"]);
  // the row's own sign-in line is in the open rows
  assert.ok(p.reach.querySelector(".reach-body").textContent.includes("Sign-in: expired"));
  sum().click();
  assert.strictEqual(sum().attrs["aria-expanded"], "false");
  p.ctx.renderSpawnReach();
  assert.strictEqual(sum().attrs["aria-expanded"], "false", "the user's close stands across a redraw");
  assert.strictEqual(sum().querySelectorAll(".tone-warn").length, 1, "and the summary still says it");
  p.reach.dataset.open = ""; // the dialog opening again
  p.ctx.renderSpawnReach();
  assert.strictEqual(sum().attrs["aria-expanded"], "true");
  // nothing needs you: closed, as before
  p.ctx.spawnCreds = { store: { initialized: true, locked: false }, aws: [{ name: "staging", status: "ok", source_profile: "sso-a", signin: { state: "renewable" } }] };
  p.reach.dataset.open = "";
  p.ctx.renderSpawnReach();
  assert.strictEqual(sum().attrs["aria-expanded"], "false");
  assert.strictEqual(sum().querySelectorAll(".tone-warn").length, 0);
});

test("the amber part has a colour on both layouts (R16)", () => {
  const desk = rulesOf(read("desktop.css")).filter((r) => r.sel.some((s) => /\.reach-sum \.tone-warn$/.test(s))).map((r) => r.body).join(" ");
  assert.match(desk, /color:\s*var\(--amber\)/);
  assert.match(phoneRule("#spawn-reach .reach-sum .tone-warn"), /color:\s*var\(--warn\)/);
});

test("renderSpawnReach hands the summary the same input as the rows (tier, own login, clone)", () => {
  const p = page({ spawnOwnLoginPicked: () => ["aws"], spawnCurrentTier: () => "host", spawnWhere: () => ({ runtime: "host", clone: false }) });
  p.ctx.renderSpawnReach();
  assert.strictEqual(p.summaries.length, 1);
  assert.strictEqual(p.summaries[0].tier, "host");
  assert.deepStrictEqual(p.summaries[0].ownLogin, ["aws"]);
  assert.strictEqual(p.summaries[0].clone, false);
  assert.strictEqual(p.reach.querySelector(".reach-sum").textContent, "What it gets: AWS your login · GitHub culiops · websites: not contained ▸");
});

test("renderSpawnReach on the phone, a git folder (spawnPhoneGitRepo): the rows start with the private copy, the original and the work home (R2)", () => {
  const p = page({ spawnPhoneGitRepo: () => "/home/u/work/repo" });
  p.ctx.renderSpawnReach();
  assert.strictEqual(p.calls[0].clone, true);
  assert.strictEqual(p.calls[0].copyOf, "~/work/repo");
  const rows = drawn(p.reach)[1];
  assert.deepStrictEqual(rows.slice(0, 3).map((r) => r[0]), ["Files", "Original", "Work home"]);
  assert.strictEqual(rows[0][1], "a private copy of ~/work/repo, made when you start · read/write");
  assert.strictEqual(rows[1][1], "~/work/repo/.git read-only · the box cannot change your history");
  assert.strictEqual(rows[2][1], "as box/<branch> branches in ~/work/repo");
});

test("renderSpawnReach on the phone with no repo (spawnPhoneGitRepo \"\"): the rows are today's, with no copy rows", () => {
  const p = page({});
  p.ctx.renderSpawnReach();
  assert.strictEqual(p.calls[0].clone, undefined);
  assert.strictEqual(p.calls[0].copyOf, "");
  const keys = drawn(p.reach)[1].map((r) => r[0]);
  assert.ok(!keys.includes("Original") && !keys.includes("Work home"), JSON.stringify(keys));
  assert.ok(/read\/write/.test(drawn(p.reach)[1][0][1]) && !/private copy/.test(drawn(p.reach)[1][0][1]));
});

test("renderSpawnReach hands reachRows the profile as it is, the account on screen as `chosen`, and the account list (#384, R-L1)", () => {
  const acctSel = { value: "default" };
  const pinned = Object.assign({}, awsProfile, { claude: true, account: "claude-box", box_claude_credential: "yes" });
  const accounts = [{ name: "claude-box", login_state: "token" }];
  const p = page({
    profile: pinned, accountsCache: accounts,
    $: (id) => (id === "spawn-reach" ? p.reach : id === "spawn-account-row" ? { hidden: false } : id === "spawn-account" ? acctSel : null),
  });
  p.ctx.renderSpawnReach();
  assert.strictEqual(p.calls[0].profile, pinned, "the profile's own pin is untouched");
  assert.strictEqual(p.calls[0].chosen, "default");
  assert.strictEqual(p.calls[0].accounts, accounts);
  const acct = drawn(p.reach)[1].find((r) => r[0] === "Account");
  assert.strictEqual(acct[1], "default", "pinned profile + default chosen + a secrets token: no guess");
  acctSel.value = "claude-box";
  p.ctx.renderSpawnReach();
  assert.strictEqual(drawn(p.reach)[1].find((r) => r[0] === "Account")[1], "claude-box · setup-token");
});

test("renderSpawnReach with no profile paints nothing (an empty box, which the phone's :empty rule hides) and does not throw", () => {
  const p = page({ profile: null });
  p.reach.append(new Node("div"));
  assert.doesNotThrow(() => p.ctx.renderSpawnReach());
  assert.strictEqual(p.reach.children.length, 0);
  assert.strictEqual(p.calls.length, 0);
});

test("renderSpawnReach with a box-less machine paints the needs-a-box rows alone, not the host rows", () => {
  const p = page({ boxRuntime: "", boxUnavailableReason: "Docker is not installed" });
  assert.doesNotThrow(() => p.ctx.renderSpawnReach());
  assert.strictEqual(p.calls.length, 0, "reachRows would describe the host");
  const want = spawnReachNeedsBox("Docker is not installed").map((r) => [r.k, r.v]);
  assert.deepStrictEqual(drawn(p.reach), ["What it gets", want]);
  assert.strictEqual(p.reach.children[0].className, "sr-title", "a title and rows, no summary button: the reason is shown, not hidden behind a click");
  assert.strictEqual(p.reach.querySelectorAll(".reach-sum").length, 0);
  assert.ok(p.reach.querySelector(".tone-warn"));
});

test("renderSpawnReach with the store locked and no creds answer yet does not throw and draws the box", () => {
  for (const creds of [null, { store: { initialized: true, locked: true, platform: "linux" } }, { aws: null, store: null }]) {
    const p = page();
    p.ctx.spawnCreds = creds;
    assert.doesNotThrow(() => p.ctx.renderSpawnReach(), JSON.stringify(creds));
    const d = drawn(p.reach);
    // a locked store needs the user (R16): named in the line, and the box opens
    const locked = !!(creds && creds.store && creds.store.locked);
    assert.strictEqual(d[0], locked ? "What it gets: AWS staging · GitHub culiops · credential store locked ▾" : "What it gets: AWS staging · GitHub culiops ▸");
    assert.ok(d[1].length >= 1, "never a title over an empty grid");
  }
});

test("the phone draws a sign-in row as text only: no Sign in button, no flow, no onclick; the desktop still draws the button", () => {
  const vmx = require("node:vm");
  const signin = { text: "expired", tone: "warn", needsSignIn: true, profile: "corp" };
  const rows = [{ k: "AWS", id: "aws", v: "a · read only", name: "a", signin }, { k: "AWS", id: "aws", v: "b · read only", name: "b", signin }];
  const flow = (p) => p.ctx.spawnSSO.set("corp", { st: { state: "waiting" } });
  const paint = (desktop) => {
    const p = page({ drawerDesktop: () => desktop, ssoFlowNodes: () => [new Node("p")], spawnSSOStarting: new Set(), spawnSSOWaiting: () => false, spawnSignIn: () => { p.started++; } });
    p.started = 0;
    vmx.runInContext("var spawnSSO = new Map();", p.ctx);
    vmx.runInContext(["spawnPanelOn"].map((n) => fnSrc("spawnpanel.js", n)).join("\n"), p.ctx);
    flow(p);
    p.ctx.paintReachRows(p.reach, rows, {});
    return p;
  };
  const anyOnclick = (n) => !!n.onclick || (n.children || []).some(anyOnclick);
  const phone = paint(false);
  assert.strictEqual(phone.reach.querySelectorAll(".sr-signin").length, 2, "the state is said as text on the phone");
  assert.strictEqual(phone.reach.querySelectorAll(".sr-signin")[0].textContent, "Sign-in: expired");
  assert.ok(phone.reach.querySelectorAll(".sr-signin")[0].className.includes("tone-warn"));
  // A separate element of its own (the stylesheet puts it on its own line), not text run into the value: the value's own
  // text node stays "a · read only", and the line is a span child of the value cell carrying the warn class.
  const cell = phone.reach.querySelectorAll(".sr-v")[0];
  const line = phone.reach.querySelectorAll(".sr-signin")[0];
  assert.strictEqual(line.tag, "span");
  assert.strictEqual(line.parentNode, cell, "a child of the AWS row's value cell");
  assert.deepStrictEqual(line.className.split(/\s+/), ["sr-signin", "tone-warn"], "the warn class, on the line itself");
  assert.strictEqual(cell.textContent, "a \u00b7 read onlySign-in: expired", "without the stylesheet the texts abut: the line must be its own block");
  assert.strictEqual(phone.reach.querySelectorAll(".sr-signin-btn").length, 0, "no Sign in button on the phone");
  assert.strictEqual(phone.reach.querySelectorAll(".sr-ssoflow").length, 0, "no flow panel on the phone");
  assert.ok(!anyOnclick(phone.reach), "nothing on the phone is clickable");
  assert.strictEqual(phone.started, 0);
  const desk = paint(true);
  assert.strictEqual(desk.reach.querySelectorAll(".sr-signin-btn").length, 2, "the desktop draws the button");
  assert.strictEqual(desk.reach.querySelectorAll(".sr-ssoflow").length, 1, "and the flow, once");
});

test("spawnSignIn never starts or watches on the phone", async () => {
  const log = { starts: 0, watches: 0 };
  const ctx = vm.createContext({
    console, Set, Map, drawerDesktop: () => false, $: () => null, renderSpawnReach: () => {},
    ssoSourceStart: async () => { log.starts++; return { st: { state: "waiting" } }; },
    ssoSourceWatch: () => { log.watches++; return 1; },
  });
  vm.runInContext(["let spawnSSO = new Map(), spawnSSOStarting = new Set(), spawnSSOTimers = new Set(), spawnSSOGen = 0, spawnSSOCloseHooked = false;", fnSrc("spawnpanel.js", "spawnPanelOn"), fnSrc("spawnpanel.js", "spawnSSOWaiting"), fnSrc("spawnpanel.js", "spawnSignIn")].join("\n"), ctx);
  await ctx.spawnSignIn("corp");
  assert.deepStrictEqual(log, { starts: 0, watches: 0 });
});

test("source: paintReachRows draws its button and flow behind spawnPanelOn(), and spawnSignIn returns first thing on the phone", () => {
  const src = fnSrc("spawnpanel.js", "paintReachRows");
  assert.match(src, /!s\.needsSignIn \|\| !spawnPanelOn\(\)/);
  assert.match(src, /p && spawnPanelOn\(\) && spawnSSO\.has\(p\)/);
  assert.match(fnSrc("spawnpanel.js", "spawnSignIn"), /^async function spawnSignIn\(profile\) \{\n  if \(!spawnPanelOn\(\)\) return;/);
});

test("renderSpawnReach on Box · clone with a git repo checked and no copy yet paints a private copy of the repo, not the repo read/write", () => {
  const tierGitRepo = (g) => (g && typeof g.repo === "string" ? g.repo : "");
  const on = (convert, check = { git_repo: "/home/u/work/repo", git_worktree: false, git_home: false }) => {
    const p = page({
      spawnWhere: () => ({ runtime: "box", clone: true }),
      spawnWsCheck: check,
      tierGitNow: () => ({ repo: "/home/u/work/repo" }), tierGitRepo, tierConvertNow: () => convert, tierPlannedProfile: () => null,
    });
    p.ctx.renderSpawnReach();
    return p;
  };
  const yes = on(true);
  assert.strictEqual(yes.calls[0].copyOf, "~/work/repo");
  const rows = drawn(yes.reach)[1];
  assert.ok(rows[0][1].startsWith("a private copy of ~/work/repo, made when you start"), JSON.stringify(rows[0]));
  assert.strictEqual(rows[1][0], "Original");
  assert.strictEqual(rows[2][0], "Work home");
  const no = on(false);
  assert.ok(!no.calls[0].copyOf);
  assert.strictEqual(drawn(no.reach)[1][0][1], "~/infra read/write · nothing else on this machine");
  // A linked worktree and a repo at the home folder are never copied (the dialog offers Host only): no copy rows, today's Files row.
  for (const check of [{ git_repo: "/home/u/work/repo", git_worktree: true, git_home: false }, { git_repo: "/home/u/work/repo", git_worktree: false, git_home: true }, { git_repo: "/home/u/work/repo" }]) {
    const hostOnly = on(true, check);
    assert.ok(!hostOnly.calls[0].copyOf, JSON.stringify(check));
    const keys = drawn(hostOnly.reach)[1].map((r) => r[0]);
    assert.ok(!keys.includes("Original") && !drawn(hostOnly.reach)[1][0][1].includes("private copy"), JSON.stringify([check, keys]));
  }
  // clone not picked: today's row even when a conversion would be offered
  const inPlace = page({ spawnWhere: () => ({ runtime: "box", clone: false }), tierGitNow: () => ({ repo: "/home/u/work/repo" }), tierGitRepo, tierConvertNow: () => true });
  inPlace.ctx.renderSpawnReach();
  assert.ok(!inPlace.calls[0].copyOf);
});

test("setSpawnWsCheck repaints the reach box from the check answer (C-L4), through renderSpawnReach only", () => {
  const seen = [];
  const ctx = vm.createContext({
    spawnWsCheck: null, renderTierPick() {}, paintSpawnAcctHint() {}, paintSpawnWsCheck() {}, paintRuntimeWarn() {}, updateTierExplain() {}, syncSpawnGate() {},
    renderSpawnReach: () => seen.push(ctx.spawnWsCheck),
    syncSpawnPreview: () => seen.push("whole preview"),
  });
  vm.runInContext(fnSrc("app.js", "setSpawnWsCheck"), ctx);
  const check = { git_repo: "/home/u/work/repo" };
  ctx.setSpawnWsCheck(check);
  assert.deepStrictEqual(seen, [check], "the reach box repaints once, after the check is stored");
});

test("the reach summary is a button styled on the phone and the desktop; the danger tone and the open body have rules", () => {
  const sum = phoneRule("#spawn-reach .reach-sum");
  assert.match(sum, /color:\s*var\(--fg\)/);
  assert.match(sum, /text-align:\s*left/);
  assert.match(phoneRule(".tone-danger"), /color:\s*var\(--danger\)/);
  const desk = rulesOf(read("desktop.css")).filter((r) => r.sel.includes("#spawn-reach .reach-sum")).map((r) => r.body).join(" ");
  assert.match(desk, /text-align:\s*left/);
  assert.match(desk, /cursor:\s*pointer/);
  assert.match(rulesOf(read("desktop.css")).filter((r) => r.sel.includes("#spawn .tone-danger")).map((r) => r.body).join(" "), /color:\s*var\(--red\)/);
  assert.match(read("index.html"), /id="spawn-reach" role="group" aria-label="What it gets"/);
});

// ---- #409: the MCP row and spawnMCPFetch ---------------------------------------------------------------------------------------

const MCP_ROWS = [
  { name: "kb", host: "mcp.example-kb.com", port: 443, code: "not_allowed", allowable: true },
  { name: "plain", host: "mcp.plain.example.org", port: 80, code: "http" },
];

test("an MCP row draws accMCPLines for the row's lines and the project, and the summary says the amber word", () => {
  const seen = [];
  const lines = new Node("div");
  lines.className = "mcp-lines";
  const p = page({
    spawnMCPFetch: () => MCP_ROWS,
    accMCPLines: (m, project, ask) => { seen.push({ m, project, ask }); return lines; },
    profile: { ...awsProfile, name: "work", editable: true },
    closeDialog: (id) => seen.push({ closed: id }),
    spawnMCP: { key: "", rows: null, asked: null },
  });
  p.ctx.renderSpawnReach();
  assert.strictEqual(seen.length, 1);
  assert.strictEqual(seen[0].project, "work");
  assert.deepStrictEqual(seen[0].m.lines.map((l) => l.name), ["kb", "plain"]);
  assert.strictEqual(seen[0].ask.asked, null);
  assert.ok(p.reach.querySelector(".reach-sum").textContent.includes("2 MCP servers left out"));
  assert.ok(p.reach.querySelector(".tone-warn"));
  const row = p.reach.querySelectorAll(".sr-row").find((r) => r.children[0].textContent === "MCP");
  assert.ok(row, "the row is there");
  assert.strictEqual(row.children[1].children[0], lines, "its value is the lines");
  assert.strictEqual(p.reach.querySelector(".reach-body").hidden, true, "closed by default: the MCP row does not need you");
  // the confirm: set() asks and redraws; the open hook closes the dialog first
  seen[0].ask.set("kb", null);
  assert.strictEqual(seen[seen.length - 1].ask.asked, "kb");
  seen[seen.length - 1].ask.beforeOpen();
  assert.deepStrictEqual(seen[seen.length - 1], { closed: "spawn-modal" });
});

test("no MCP row when the preview is not asked: Host, or a project with no credentials", () => {
  const seen = [];
  const p = page({ spawnCurrentTier: () => "host", spawnMCPFetch: () => { seen.push("host"); return MCP_ROWS; }, accMCPLines: () => new Node("div") });
  p.ctx.renderSpawnReach();
  assert.deepStrictEqual(seen, []);
  assert.ok(!p.reach.textContent.includes("MCP"));
  const bare = page({ profile: { name: "bare", runtime: "box", bin: "claude" }, spawnMCPFetch: () => { seen.push("bare"); return MCP_ROWS; }, accMCPLines: () => new Node("div") });
  bare.ctx.renderSpawnReach();
  assert.deepStrictEqual(seen, []);
});

test("a project saved as Host with a credential still asks the preview when Box is picked, and Allow is offered; Host picked asks nothing (#409)", () => {
  const asked = [];
  const seen = [];
  const hostSaved = { name: "work", runtime: "host", runtime_asked: "host", bin: "claude", aws_connections: ["staging"], editable: true, egress_allow: [] };
  const mk = (tier) => page({
    profile: hostSaved, spawnCurrentTier: () => tier,
    spawnMCPFetch: (pr) => { asked.push([tier, pr.name]); return MCP_ROWS; },
    accMCPLines: (m, project) => { seen.push({ m, project }); return new Node("div"); },
    closeDialog() {}, spawnMCP: { key: "", rows: null, asked: null },
  });
  const box = mk("box");
  box.ctx.renderSpawnReach();
  assert.deepStrictEqual(asked, [["box", "work"]]);
  assert.strictEqual(seen[0].m.lines[0].allow, true, "the editor can take the host whatever runtime the project is saved with");
  assert.strictEqual(seen[0].m.note, "");
  mk("host").ctx.renderSpawnReach();
  assert.deepStrictEqual(asked, [["box", "work"]], "Host asks nothing");
});

function fetchPage(replies, over) {
  const calls = [];
  let paints = 0;
  const p = page(Object.assign({
    api: (url) => { calls.push(url); return new Promise((resolve, reject) => replies.push({ url, resolve, reject })); },
    deadlineSignal: () => undefined,
    accMCPLines: () => new Node("div"),
    closeDialog() {},
    profile: { ...awsProfile, name: "work", editable: true },
  }, over || {}));
  vm.runInContext(read("spawnpanel.js").match(/^const spawnMCP = .*$/m)[0] + "\n" + fnSrc("spawnpanel.js", "spawnMCPFetch") + "\n" + fnSrc("spawnpanel.js", "spawnMCPReset"), p.ctx);
  p.ctx.spawnMCPFetch = vm.runInContext("spawnMCPFetch", p.ctx);
  p.calls = calls;
  p.paints = () => paints;
  const render = p.ctx.renderSpawnReach;
  p.ctx.renderSpawnReach = () => { paints++; render(); };
  return p;
}
const tickP = () => new Promise((r) => setImmediate(r));

test("spawnMCPFetch asks once per project and account, then redraws with the rows", async () => {
  const replies = [];
  const p = fetchPage(replies);
  p.ctx.renderSpawnReach();
  p.ctx.renderSpawnReach();
  assert.deepStrictEqual(p.calls, ["/api/profiles/work/mcp-left-out"], "one read for the pair, however often the box redraws");
  assert.ok(!p.reach.textContent.includes("MCP"));
  replies[0].resolve(MCP_ROWS);
  await tickP();
  assert.ok(p.reach.querySelector(".reach-sum").textContent.includes("2 MCP servers left out"));
  p.ctx.renderSpawnReach();
  assert.strictEqual(p.calls.length, 1);
  // another account is another question, and its URL carries the account
  p.ctx.accountsCache = [{ name: "a b" }];
  p.ctx.$ = ((base) => (id) => (id === "spawn-account-row" ? { hidden: false } : id === "spawn-account" ? { value: "a b" } : base(id)))(p.ctx.$);
  p.ctx.renderSpawnReach();
  assert.deepStrictEqual(p.calls[1], "/api/profiles/work/mcp-left-out?account=a%20b");
});

test("spawnMCPFetch drops a reply for a stale key", async () => {
  const replies = [];
  const p = fetchPage(replies);
  p.ctx.renderSpawnReach(); // asks for `work`
  p.ctx.profile = { ...awsProfile, name: "other", editable: true };
  p.ctx.renderSpawnReach(); // asks for `other`
  assert.strictEqual(replies.length, 2);
  replies[0].resolve(MCP_ROWS); // the answer for `work` arrives late
  await tickP();
  assert.ok(!p.reach.textContent.includes("MCP"), "nothing drawn for work while other is on screen");
  replies[1].resolve([]);
  await tickP();
  assert.ok(!p.reach.textContent.includes("MCP"));
});

test("spawnMCPFetch: a failed read, a non-list reply and a reopen draw nothing, and Start is never touched", async () => {
  const replies = [];
  const p = fetchPage(replies);
  p.ctx.renderSpawnReach();
  replies[0].reject(new Error("boom"));
  await tickP();
  assert.ok(!p.reach.textContent.includes("MCP"));
  p.ctx.spawnMCPReset();
  p.ctx.renderSpawnReach();
  replies[1].resolve({ not: "a list" });
  await tickP();
  assert.ok(!p.reach.textContent.includes("MCP"));
  assert.strictEqual(replies.length, 2, "a reset asks again");
});

test("spawnMCPFetch: a failed read is asked again on the next redraw, once per pair while the dialog is open (#409)", async () => {
  for (const fail of [(r) => r.reject(new Error("HTTP 502")), (r) => r.resolve({ not: "a list" }), (r) => r.resolve(null)]) {
    const replies = [];
    const p = fetchPage(replies);
    p.ctx.renderSpawnReach();
    fail(replies[0]);
    await tickP();
    assert.strictEqual(p.paints(), 1, "a failure does not redraw by itself (no tight loop)");
    p.ctx.renderSpawnReach(); // the next redraw asks again
    assert.strictEqual(replies.length, 2, "the failed pair is asked again");
    replies[1].resolve(MCP_ROWS);
    await tickP();
    assert.ok(p.reach.querySelector(".reach-sum").textContent.includes("2 MCP servers left out"), "the retry's rows are drawn");
  }
  // A second failure for the same pair is the last ask until the dialog opens again.
  const replies = [];
  const p = fetchPage(replies);
  p.ctx.renderSpawnReach();
  replies[0].reject(new Error("down"));
  await tickP();
  p.ctx.renderSpawnReach();
  replies[1].reject(new Error("down"));
  await tickP();
  p.ctx.renderSpawnReach();
  p.ctx.renderSpawnReach();
  assert.strictEqual(replies.length, 2, "one retry per pair per open");
  assert.ok(!p.reach.textContent.includes("MCP"));
  p.ctx.spawnMCPReset();
  p.ctx.renderSpawnReach();
  assert.strictEqual(replies.length, 3, "a fresh open asks again");
});

test("spawnMCPFetch: only the latest read for the pair on screen acts: A, B, back to A, the first A fails late, the second A's rows are drawn (#409)", async () => {
  const replies = [];
  const p = fetchPage(replies);
  const work = p.ctx.profile;
  p.ctx.renderSpawnReach(); // A1
  p.ctx.profile = { ...awsProfile, name: "other", editable: true };
  p.ctx.renderSpawnReach(); // B
  p.ctx.profile = work;
  p.ctx.renderSpawnReach(); // A2
  assert.deepStrictEqual(p.calls, ["/api/profiles/work/mcp-left-out", "/api/profiles/other/mcp-left-out", "/api/profiles/work/mcp-left-out"]);
  replies[0].reject(new Error("late failure of A1"));
  await tickP();
  replies[2].resolve(MCP_ROWS);
  await tickP();
  assert.ok(p.reach.querySelector(".reach-sum").textContent.includes("2 MCP servers left out"), "A2's rows are drawn");
  p.ctx.renderSpawnReach();
  assert.strictEqual(p.calls.length, 3, "no extra read: A1's failure neither forgot the pair nor spent its retry");
  // A late success of a superseded read is dropped too: it never replaces the latest read's answer.
  replies[1].resolve([{ name: "zz", host: "z.example.com", port: 443, code: "not_allowed", allowable: true }]);
  await tickP();
  assert.ok(!p.reach.textContent.includes("zz"));
  // A reset voids every read in flight.
  p.ctx.spawnMCPReset();
  p.ctx.renderSpawnReach(); // A3
  p.ctx.spawnMCPReset();
  p.ctx.renderSpawnReach(); // A4
  replies[3].reject(new Error("A3 fails after the reset"));
  await tickP();
  replies[4].resolve(MCP_ROWS);
  await tickP();
  assert.ok(p.reach.querySelector(".reach-sum").textContent.includes("2 MCP servers left out"), "A4's rows are drawn");
  assert.strictEqual(p.calls.length, 5);
});

test("the MCP preview of a Start that runs another project asks for a saved project only: a Template start that makes one asks for the Template (#409)", () => {
  const template = { name: "claude", runtime: "box", bin: "claude", aws_connections: ["staging"], editable: true, egress_allow: [] };
  const copy = { name: "work-copy", runtime: "box", bin: "claude", aws_connections: ["staging"], editable: true, egress_allow: [], default_cwd: "/home/u/work-copy" };
  const ask = (plan) => {
    const asked = [];
    const p = page({
      profile: template, profiles: [template, copy], tierPhoneConvertNow: () => true,
      tierStartPlan: () => plan,
      spawnMCPFetch: (pr) => { asked.push(pr.name); return null; },
    });
    vm.runInContext(fnSrc("tierpick.js", "tierPlannedProfile"), p.ctx);
    p.ctx.renderSpawnReach();
    return asked;
  };
  // Start makes a new project (it copies the Template's bindings): the Template is asked, never the name not saved yet.
  assert.deepStrictEqual(ask({ mode: "make", name: "repo-2" }), ["claude"]);
  // A plan naming a project the list does not hold (yet) falls back the same way, whatever its mode.
  assert.deepStrictEqual(ask({ mode: "convert", name: "ghost" }), ["claude"]);
  assert.deepStrictEqual(ask({ mode: "use", name: "ghost" }), ["claude"]);
  // A saved project Start uses or converts is the one asked (R27).
  assert.deepStrictEqual(ask({ mode: "use", name: "work-copy" }), ["work-copy"]);
  assert.deepStrictEqual(ask({ mode: "convert", name: "work-copy" }), ["work-copy"]);
});

test("desktop.css: .mcp-host wraps whole first and inside only when it alone is wider (no nowrap); the sidebar brand name keeps its nowrap (#409)", () => {
  const rules = rulesOf(read("desktop.css"));
  const body = (sel) => rules.filter((r) => r.sel.includes(sel)).map((r) => r.body).join(" ");
  const host = body(".mcp-host");
  assert.match(host, /display:\s*inline-block/);
  assert.match(host, /max-width:\s*100%/);
  assert.match(host, /overflow-wrap:\s*anywhere/);
  assert.doesNotMatch(host, /white-space:\s*nowrap/);
  assert.match(body(".side-name"), /white-space:\s*nowrap/, "an unrelated rule an earlier edit changed by mistake");
});
