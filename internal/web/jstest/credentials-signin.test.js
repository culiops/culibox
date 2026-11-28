"use strict";
// #141: the AWS table's sign-in column says what the SSO token cache says, not that the config parses.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { credSignIn, credTableRows, credMissingProfileFix, credAWSActions } = require("../static/credentials.js");

const NOW = new Date(2026, 10, 16, 12, 0, 0); // local time, so the clock-time expectations hold in any zone
const iso = (d) => d.toISOString();
const sin = (state, extra) => ({ state, ...extra });
const awsE = (name, extra) => ({
  name, kind: "aws", account_id: "210987654321", role_arn: "arn:aws:iam::210987654321:role/Role",
  region: "ap-southeast-1", status: "ok", source: "web", prod: false, used_by: [], base: null, ...extra,
});

test("credSignIn: green only for a signed-in session, with its expiry in words", () => {
  const today = new Date(2026, 10, 16, 15, 4, 0);
  assert.deepStrictEqual(credSignIn({ status: "ok", signin: sin("signed_in", { until: iso(today) }) }, NOW),
    { cls: "ready", text: "Signed in", sub: "until 15:04" });
  const tomorrow = new Date(2026, 10, 17, 9, 5, 0);
  assert.strictEqual(credSignIn({ status: "ok", signin: sin("signed_in", { until: iso(tomorrow) }) }, NOW).sub, "until 2026-11-17 09:05");
  // no readable expiry: still signed in, no invented time
  assert.deepStrictEqual(credSignIn({ status: "ok", signin: sin("signed_in") }, NOW), { cls: "ready", text: "Signed in", sub: "" });
});

test("credSignIn: signed in is not shown once its expiry has passed, and it is not called expired either (the server may say renewable)", () => {
  const past = new Date(2026, 10, 16, 11, 0, 0);
  const s = credSignIn({ status: "ok", signin: sin("signed_in", { until: iso(past) }) }, NOW);
  assert.deepStrictEqual(s, { cls: "idle", text: "Sign-in may have expired", sub: "reload to re-check" });
});

test("credSignIn: an incomplete SSO profile is amber and names the profile", () => {
  const s = credSignIn({ status: "ok", source_profile: "half-p", signin: sin("incomplete") }, NOW);
  assert.deepStrictEqual([s.cls, s.text], ["locked", "SSO profile incomplete"]);
  assert.strictEqual(s.sub, "half-p's SSO settings are missing or do not match its sso-session");
  assert.strictEqual(credSignIn({ status: "ok", signin: sin("incomplete") }, NOW).sub, "SSO settings are missing or do not match the sso-session");
});

test("credSignIn: expired is amber, never signed in, renewable and unknown are neutral, none of them green", () => {
  const exp = credSignIn({ status: "ok", signin: sin("expired", { until: iso(new Date(2026, 10, 16, 8, 0)) }) }, NOW);
  assert.deepStrictEqual([exp.cls, exp.text], ["locked", "Sign-in expired"]);
  const never = credSignIn({ status: "ok", signin: sin("never") }, NOW);
  assert.deepStrictEqual([never.cls, never.text], ["idle", "Not signed in"]);
  const ren = credSignIn({ status: "ok", signin: sin("renewable", { until: iso(new Date(2026, 10, 16, 8, 0)) }) }, NOW);
  assert.deepStrictEqual([ren.cls, ren.text], ["idle", "Renews on use"]);
  const unk = credSignIn({ status: "ok", signin: sin("unknown") }, NOW);
  assert.deepStrictEqual([unk.cls, unk.text], ["idle", "Unknown"]);
  for (const s of [exp, never, ren, unk]) assert.notStrictEqual(s.cls, "ready");
});

test("credSignIn: expired and never-signed-in say where the sign-in is: Edit for a web entry, the host command for a config.json one", () => {
  const web = { kind: "aws", source: "web", source_profile: "corp" }, seed = { kind: "aws", source: "config", source_profile: "corp" };
  for (const st of ["expired", "never"]) {
    assert.strictEqual(credSignIn({ ...web, status: "ok", signin: sin(st) }, NOW).sub, "Edit, then Check to sign in");
    assert.strictEqual(credSignIn({ ...seed, status: "ok", signin: sin(st) }, NOW).sub, "run: aws sso login --profile corp");
  }
  assert.strictEqual(credSignIn({ ...seed, source_profile: "", status: "ok", signin: sin("never") }, NOW).sub, "sign in on the host");
});

test("credSignIn: a web entry names Edit in its sign-in hint", () => {
  for (const st of ["expired", "never"]) {
    assert.match(credSignIn({ kind: "aws", source: "web", status: "ok", signin: sin(st) }, NOW).sub, /Edit/);
  }
});

test("credSignIn: a missing, new or garbled signin never reads as ready", () => {
  for (const e of [{ status: "ok" }, { status: "ok", signin: null }, { status: "ok", signin: {} }, { status: "ok", signin: sin("ready") }, { status: "ok", signin: sin("ok") }]) {
    const s = credSignIn(e, NOW);
    assert.deepStrictEqual([s.cls, s.text], ["idle", "Unknown"], JSON.stringify(e));
  }
});

test("credSignIn: a profile that is not SSO says so; sso_direct needs one", () => {
  assert.deepStrictEqual(credSignIn({ status: "ok", signin: sin("not_sso") }, NOW), { cls: "idle", text: "Not SSO", sub: "no sign-in needed" });
  const d = credSignIn({ status: "ok", mode: "sso_direct", signin: sin("not_sso") }, NOW);
  assert.deepStrictEqual([d.cls, d.text], ["locked", "Not an SSO profile"]);
});

test("credSignIn: a source profile missing from the AWS config is amber, not ready", () => {
  const s = credSignIn({ status: "ok", source_profile: "gone", signin: sin("no_profile") }, NOW);
  assert.deepStrictEqual([s.cls, s.text], ["locked", "Profile not found"]);
  assert.match(s.sub, /gone/);
});

test("credMissingProfileFix: a web entry is told to create the profile or use Change profile; a config.json one to edit the file", () => {
  const gone = { status: "ok", source_profile: "gone", signin: sin("no_profile") };
  assert.strictEqual(credMissingProfileFix({ ...gone, kind: "aws", source: "web" }),
    "gone is not in this machine's AWS config. Create it with: aws configure sso --profile gone. Or use Change profile to pick one this machine has.");
  assert.strictEqual(credMissingProfileFix({ ...gone, kind: "aws", source: "config" }),
    "gone is not in this machine's AWS config. Create it with: aws configure sso --profile gone. Or change source_profile in config.json to a profile this machine has.");
});

test("credMissingProfileFix: nothing for another state, a config that is not ok, or an entry with no source profile", () => {
  const web = { kind: "aws", source: "web", source_profile: "corp" };
  assert.strictEqual(credMissingProfileFix({ ...web, status: "ok", signin: sin("never") }), "");
  assert.strictEqual(credMissingProfileFix({ ...web, status: "invalid", signin: sin("no_profile") }), "");
  assert.strictEqual(credMissingProfileFix({ ...web, source_profile: "", status: "ok", signin: sin("no_profile") }), "");
  assert.strictEqual(credMissingProfileFix({ ...web, status: "ok" }), "");
  assert.strictEqual(credMissingProfileFix(null), "");
});

test("credMissingProfileFix: a name the sign-in rule refuses is named with no command to paste, and no Change profile button", () => {
  const e = (sp, over) => ({ kind: "aws", status: "ok", source: "web", source_profile: sp, signin: sin("no_profile"), ...over });
  const t = credMissingProfileFix(e("-x"));
  assert.strictEqual(t, "-x is not in this machine's AWS config. Use Edit to pick one this machine has.");
  assert.ok(!t.includes("aws configure"), t);
  assert.strictEqual(credMissingProfileFix(e("-x", { source: "config" })), "-x is not in this machine's AWS config. Change source_profile in config.json to a profile this machine has.");
  assert.ok(!credMissingProfileFix(e("a b")).includes("aws configure"));
  assert.ok(!credMissingProfileFix(e("x".repeat(65))).includes("aws configure"));
  assert.strictEqual(credMissingProfileFix(e("")), "");
  assert.match(credMissingProfileFix(e("corp-1.dev_x")), /Create it with: aws configure sso --profile corp-1\.dev_x\./);
  assert.strictEqual(credAWSActions(e("-x")).fixprofile, false);
  assert.strictEqual(credAWSActions(e("")).fixprofile, false);
  assert.strictEqual(credAWSActions(e("corp-1.dev_x")).fixprofile, true);
});

test("credAWSActions: fixprofile is for a web entry whose profile is missing, not a config.json one", () => {
  const e = (over) => ({ kind: "aws", status: "ok", source: "web", source_profile: "gone", signin: sin("no_profile"), ...over });
  assert.strictEqual(credAWSActions(e()).fixprofile, true);
  assert.strictEqual(credAWSActions(e({ source: "config" })).fixprofile, false, "Edit does not change a config.json entry");
  assert.strictEqual(credAWSActions(e({ signin: sin("never") })).fixprofile, false);
  assert.strictEqual(credAWSActions(e({ signin: sin("no_profile") })).signin, false, "the two buttons are never both offered");
});

test("credTableRows aws: a web connection with a missing profile has a Change profile action in the sign-in cell; a config.json one has none", () => {
  const rows = credTableRows({ key: "aws", entries: [
    awsE("a", { source_profile: "gone", signin: sin("no_profile") }),
    awsE("b", { source_profile: "gone", signin: sin("no_profile"), source: "config" }),
  ] });
  assert.deepStrictEqual(rows[0].cells[2].action, { id: "fixprofile", label: "Change profile" });
  assert.strictEqual(rows[0].cells[2].text, "Profile not found");
  assert.match(rows[0].cells[2].sub, /gone/);
  assert.strictEqual(rows[1].cells[2].action, undefined);
});

test("credSignIn: an entry whose config is not ok keeps the config status, whatever the cache says", () => {
  assert.deepStrictEqual(credSignIn({ status: "invalid", signin: sin("signed_in") }, NOW), { cls: "invalid", text: "Invalid", sub: "" });
  assert.deepStrictEqual(credSignIn({ status: "missing" }, NOW), { cls: "missing", text: "Missing", sub: "" });
});

test("credTableRows aws: the third cell is the sign-in state, or the config status when the config is not ok", () => {
  const rows = credTableRows({ key: "aws", entries: [
    awsE("a", { source_profile: "corp", signin: sin("never") }),
    awsE("b", { source_profile: "corp", signin: sin("expired") }),
    awsE("c", { status: "invalid", source_profile: "corp" }),
  ] });
  assert.deepStrictEqual(rows.map((r) => [r.cells[2].kind, r.cells[2].text, r.cells[2].cls]),
    [["st", "Not signed in", "idle"], ["st", "Sign-in expired", "locked"], ["st", "Invalid", "invalid"]]);
  // The table row has its own Sign in button, so the "Edit, then Check" hint is gone (the phone card keeps it: see credSignIn).
  assert.strictEqual(rows[0].cells[2].sub, "");
  assert.deepStrictEqual(rows[0].cells[2].action, { id: "signin", label: "Sign in" });
  assert.deepStrictEqual(rows[1].cells[2].action, { id: "signin", label: "Sign in" });
  assert.strictEqual(rows[1].cells[2].sub, "");
  assert.strictEqual(rows[2].cells[2].action, undefined, "an entry whose config is not ok has none");
});

test("credTableRows aws: a signed-in row keeps its until line and has no Sign in action", () => {
  const rows = credTableRows({ key: "aws", entries: [awsE("a", { source_profile: "corp", signin: sin("signed_in", { until: "2999-01-01T12:00:00Z" }) })] });
  assert.strictEqual(rows[0].cells[2].action, undefined);
  assert.match(rows[0].cells[2].sub, /^until /);
});

test("credAWSCard: the phone card shows the same sign-in state as the table", () => {
  const src = fs.readFileSync(path.join(__dirname, "../static/credentials.js"), "utf8");
  const card = src.slice(src.indexOf("function credAWSCard"), src.indexOf("function credAppCard"));
  assert.match(card, /credSignIn\(e/);
  assert.match(card, /chip:/);
});

test("css: the neutral sign-in chip exists on the phone and on the page, scoped to the credentials screen", () => {
  const app = fs.readFileSync(path.join(__dirname, "../static/app.css"), "utf8");
  const desk = fs.readFileSync(path.join(__dirname, "../static/desktop.css"), "utf8");
  assert.match(app, /:is\(#creds, #cred-drawer\) \.st\.idle \{/);
  assert.match(desk, /:is\(#creds, #cred-drawer\) \.st\.idle \{/);
});

test("css: the host command in a row's sign-in panel (.cred-sso) is in the mono face on the credentials page, from the tokens", () => {
  const desk = fs.readFileSync(path.join(__dirname, "../static/desktop.css"), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
  const m = /#page-host > #settings-modal\.as-page :is\(#creds, #cred-drawer\) \.cred-sso \.cmd \{([^}]*)\}/.exec(desk);
  assert.ok(m, "a .cred-sso .cmd rule on the page, written for the tab and the drawer");
  assert.match(m[1], /font-family: var\(--font-mono\)/);
  assert.match(m[1], /font-size: var\(--t-xs\)/);
  assert.doesNotMatch(m[1], /font-weight: 700|\d+px/);
  // The command the panel draws is a .cmd inside the .cred-sso holder (ssoFlowNodes), so the rule reaches it.
  const src = fs.readFileSync(path.join(__dirname, "../static/credentials.js"), "utf8");
  assert.match(src, /awsEl\("code", "cmd", sso\.command\)/);
  assert.match(src, /credEl\("div", "cred-sso"\)/);
});

test("credTableRows aws: an ok entry's Used by cell carries the Use in profile action, an invalid one has none", () => {
  const rows = credTableRows({ key: "aws", entries: [awsE("a"), awsE("b", { source: "config" }), awsE("c", { status: "invalid" })] });
  assert.deepStrictEqual(rows[0].cells[4].action, { id: "use", label: "Use in profile\u2026" });
  assert.deepStrictEqual(rows[1].cells[4].action, { id: "use", label: "Use in profile\u2026" });
  assert.strictEqual(rows[2].cells[4].action, undefined);
  for (const r of rows) for (const i of [0, 1, 2, 3]) assert.strictEqual(r.cells[i].action, undefined, "only the Used by cell");
});

// A guard against what the fake DOM of credentials-dom.test.js hides: its querySelectorAll answers a plain Array, a browser's a NodeList (and
// children an HTMLCollection) with no find / filter / map / some / every / slice / indexOf / includes. A call like that throws in a browser
// and passes here. Array.from(...) first. The fake's own `.parent` is not a DOM property either (parentNode is).
const ARRAY_ONLY = "find|filter|map|some|every|reduce|slice|indexOf|includes|concat|flatMap|findIndex";
const STR = '(?:"[^"\\n]*"|\'[^\'\\n]*\'|`[^`\\n]*`)';
// querySelectorAll( <strings or anything without parentheses> ).<array method>(
const NODELIST_ARRAY = new RegExp("querySelectorAll\\((?:" + STR + "|[^()\\n])*\\)\\s*\\.(?:" + ARRAY_ONLY + ")\\(", "g");
const CHILDREN_ARRAY = new RegExp("\\.(?:children|childNodes)\\s*\\.(?:" + ARRAY_ONLY + ")\\(", "g");
// `.parent` that is not parentNode / parentElement / a longer name; a word boundary after it, then not `Node`/`Element`.
const FAKE_PARENT = /\.parent\b(?!Node|Element)/g;

function arrayOnlyCalls(src) {
  const hits = [];
  for (const re of [NODELIST_ARRAY, CHILDREN_ARRAY]) {
    re.lastIndex = 0;
    let m;
    while ((m = re.exec(src))) hits.push(src.slice(0, m.index).split("\n").length + ": " + m[0].slice(0, 70));
  }
  return hits;
}

test("page scripts call no Array method straight on a querySelectorAll / children result (a browser's NodeList has none)", () => {
  const dir = path.join(__dirname, "../static");
  const bad = [];
  for (const f of fs.readdirSync(dir).filter((n) => n.endsWith(".js"))) {
    for (const h of arrayOnlyCalls(fs.readFileSync(path.join(dir, f), "utf8"))) bad.push(f + ":" + h);
  }
  assert.deepStrictEqual(bad, [], "wrap the result in Array.from(...) first");
});

test("credentials.js reads no `.parent` (the fake DOM's own property; a node has parentNode)", () => {
  const src = fs.readFileSync(path.join(__dirname, "../static/credentials.js"), "utf8");
  const bad = [];
  src.split("\n").forEach((l, i) => { if (FAKE_PARENT.test(l)) bad.push(i + 1 + ": " + l.trim()); FAKE_PARENT.lastIndex = 0; });
  assert.deepStrictEqual(bad, []);
});

test("the array-method guard sees the calls it is for (the code it was written after, and the shapes around it)", () => {
  assert.strictEqual(arrayOnlyCalls('host.querySelectorAll("button").find((b) => b.disabled)').length, 1);
  assert.strictEqual(arrayOnlyCalls('x.querySelectorAll(".a, .b:not(.c)").filter(f)').length, 1, "a selector with its own parentheses");
  assert.strictEqual(arrayOnlyCalls("x.querySelectorAll(sel).map(f)").length, 1);
  assert.strictEqual(arrayOnlyCalls("at.children.find((c) => c.x)").length, 1);
  assert.strictEqual(arrayOnlyCalls('Array.from(x.querySelectorAll("button")).find(f)').length, 0);
  assert.strictEqual(arrayOnlyCalls('x.querySelectorAll("a").forEach(f)').length, 0, "forEach is on a NodeList");
  assert.ok(FAKE_PARENT.test("use.parent === at"));
  FAKE_PARENT.lastIndex = 0;
  assert.ok(!FAKE_PARENT.test("a.parentNode === b || a.parentElement"));
});
