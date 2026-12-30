"use strict";
// What the profile editor may do, and what a destructive confirm says. Kept out
// of the DOM so the rules can be read and tested without a browser: "built-in"
// is the server's own `editable` verdict, and the containment confirm's wording
// is the whole point of the control.
const test = require("node:test");
const assert = require("node:assert");
const { editorState, saveTarget, duplicateDraft, saveLabel, duplicateName, containmentConfirm, pfCredsPhrase, pfHostKeeps, segValue, setSegValue, awsFieldsState, segFromRuntime, runtimeToSend, profileNeedsBox, replyableToSend, contextPathsFromText, contextPathsToText, contextWarningsText, autoReturnToSend, mergeHomeToSend, egressAllowFromText, egressAllowToText, egressToSend, withRev, withSchema, schemaPin, staleSave, profileSourceLabel, profileListLabels, deletePath, withSavedRev } =
  require("../static/profileform.js");

test("a new profile can be saved but not deleted or duplicated", () => {
  assert.deepStrictEqual(editorState(null),
    { locked: false, nameLocked: false, save: "on", delete: "off", duplicate: "off" });
});

test("a stored profile can do everything", () => {
  assert.deepStrictEqual(editorState({ name: "a", editable: true }),
    { locked: false, nameLocked: true, save: "on", delete: "on", duplicate: "on" });
});

test("a built-in is read-only, and duplicate is the way out", () => {
  assert.deepStrictEqual(editorState({ name: "claude", editable: false }),
    { locked: true, nameLocked: true, save: "off", delete: "off", duplicate: "on" });
});

// The Duplicate-then-rename bug: Save picked PUT or POST by whether the typed
// name existed, so renaming a saved profile created a second one and left the
// original behind. A saved profile's name is now fixed, and only a draft (New
// or Duplicate) can choose one.
test("a saved profile keeps its name; only a draft can choose one", () => {
  assert.strictEqual(editorState(null).nameLocked, false);
  assert.strictEqual(editorState({ name: "a", editable: true }).nameLocked, true);
  assert.strictEqual(editorState({ name: "claude", editable: false }).nameLocked, true);
});

test("Save on a saved profile updates it; on a draft it creates exactly one", () => {
  assert.deepStrictEqual(saveTarget("bash", "bash", ["bash"]), { method: "PUT", name: "bash" });
  assert.deepStrictEqual(saveTarget("", "bash copy", ["bash"]), { method: "POST" });
  assert.deepStrictEqual(saveTarget("", "renamed", ["bash", "bash copy"]), { method: "POST" });
});

test("a draft never overwrites a stored profile that has its name", () => {
  const t = saveTarget("", "bash", ["claude", "bash"]);
  assert.strictEqual(t.method, undefined);
  assert.match(t.error, /"bash" already exists/);
});

test("a duplicate draft is the form with a free name, and leaves the form alone", () => {
  const form = { name: "bash", bin: "/bin/bash", args: ["-l"] };
  const d = duplicateDraft(form, "bash", ["bash", "bash copy"]);
  assert.deepStrictEqual(d, { name: "bash copy 2", bin: "/bin/bash", args: ["-l"] });
  assert.strictEqual(form.name, "bash");
});

test("saving into host promises the question", () => {
  assert.strictEqual(saveLabel("host"), "Save…");
  assert.strictEqual(saveLabel("box"), "Save");
  assert.strictEqual(saveLabel(""), "Save");
});

test("a duplicate gets a free name, never a collision", () => {
  assert.strictEqual(duplicateName("claude", ["claude"]), "claude copy");
  assert.strictEqual(duplicateName("claude", ["claude", "claude copy"]), "claude copy 2");
  assert.strictEqual(duplicateName("claude", ["claude", "claude copy", "claude copy 2"]), "claude copy 3");
  assert.strictEqual(duplicateName("claude", []), "claude copy");
});

test("box needs no confirm; host names what it gives away", () => {
  assert.strictEqual(containmentConfirm("box", "a"), null);
  assert.strictEqual(containmentConfirm("", "a"), null);
  const c = containmentConfirm("host", "review");
  assert.strictEqual(c.confirmLabel, "Save as host");
  assert.strictEqual(c.danger, true);
  assert.match(c.body, /review/);
  assert.match(c.body, /no container/i);
  // No type-to-confirm anywhere in this dialog: the confirm states the
  // consequence instead of asking for a password of a name.
  assert.strictEqual(c.mustMatch, undefined);
});

test("the host question of a project with credentials says they come along", () => {
  const creds = pfCredsPhrase({ tokens: ["openai", "telegram"], github: { owners: [{ owner: "culiops" }] } });
  assert.strictEqual(containmentConfirm("host", "example-marketing", creds).body,
    'Sessions from "example-marketing" will run with no container, as your user, with everything you can reach: your whole home ' +
    "directory, your SSH keys, your Docker socket. Its credentials (tokens openai, telegram; GitHub culiops) come along as the " +
    "default, not a limit: any program running as you can get them. Save it that way?");
  // With none the question is the one it always was.
  assert.strictEqual(containmentConfirm("host", "p", "").body, containmentConfirm("host", "p").body);
  assert.ok(!containmentConfirm("host", "p").body.includes("credentials"));
  assert.strictEqual(containmentConfirm("box", "p", creds), null);
});

test("pfCredsPhrase names the tokens, then GitHub, then AWS", () => {
  assert.strictEqual(pfCredsPhrase({ tokens: ["openai", "telegram"], github: { owners: [{ owner: "culiops" }] } }), "tokens openai, telegram; GitHub culiops");
  assert.strictEqual(pfCredsPhrase({ tokens: ["openai"] }), "token openai");
  assert.strictEqual(pfCredsPhrase({ aws_connections: ["acme-prod"], github: { owners: [{ owner: "a" }, { owner: "b" }] }, tokens: ["t"] }),
    "token t; GitHub a, b; AWS acme-prod");
  assert.strictEqual(pfCredsPhrase({ aws: { source_profile: "s", label: "old-aws" } }), "AWS old-aws");
  assert.strictEqual(pfCredsPhrase({ aws: { source_profile: "s" } }), "AWS");
  // An object counts as held whether or not it has anything in it (profileNeedsBox).
  assert.strictEqual(pfCredsPhrase({ github: { owners: [] } }), "GitHub");
  assert.strictEqual(pfCredsPhrase({ tokens: [], aws_connections: [], context_paths: ["/a"], egress_allow: ["a.example.com"] }), "");
  assert.strictEqual(pfCredsPhrase({}), "");
  assert.strictEqual(pfCredsPhrase(null), "");
});

test("pfHostKeeps: only a Host save of a project stored as Host, or one whose question was answered", () => {
  assert.strictEqual(pfHostKeeps("host", "host", false), true);
  assert.strictEqual(pfHostKeeps("host", "box", true), true);
  assert.strictEqual(pfHostKeeps("host", "", true), true);
  assert.strictEqual(pfHostKeeps("host", "", false), false);
  assert.strictEqual(pfHostKeeps("host", "box", false), false);
  assert.strictEqual(pfHostKeeps("box", "host", true), false);
  assert.strictEqual(pfHostKeeps("", "host", true), false);
});

test("a segmented control's value round-trips through its container", () => {
  const el = { dataset: {}, querySelectorAll: () => [] };
  setSegValue(el, "host");
  assert.strictEqual(segValue(el), "host");
  assert.strictEqual(segValue(null), "");
  assert.strictEqual(segValue({ dataset: {} }), "");
});

test("the credential blocks are off on a locked profile only: a Host project takes them too", () => {
  assert.deepStrictEqual(awsFieldsState(false), { disabled: false });
  assert.deepStrictEqual(awsFieldsState(true), { disabled: true });
  // The tier no longer closes them (the phone editor passed it as a second argument): a Host project is offered every block.
  assert.deepStrictEqual(awsFieldsState(false, "host"), { disabled: false });
  assert.deepStrictEqual(awsFieldsState(true, "host"), { disabled: true });
});

test("the editor lights the tier the profile really runs on", () => {
  assert.strictEqual(segFromRuntime("box", "box"), "box");
  assert.strictEqual(segFromRuntime("host", "host"), "host");
  assert.strictEqual(segFromRuntime("", "host"), "host");     // blank on a host-default instance (PROD)
  assert.strictEqual(segFromRuntime(undefined, "box"), "box");
  assert.strictEqual(segFromRuntime(undefined, undefined), "box"); // new profile
});

test("the editor always sends the tier it shows", () => {
  assert.strictEqual(runtimeToSend("box", "", true), "box");
  assert.strictEqual(runtimeToSend("host", "box", true), "host");
  assert.strictEqual(runtimeToSend("", "host", true), "host");
  assert.strictEqual(runtimeToSend("", "", true), "");
});

// #414 Task 14: runtimeToSend keeps the pick the seg shows, Host included, whatever the profile holds; the move to Box of a Host project
// given a box-only item is pfAutoBox's, run after it on the whole draft (readForm), so the two rules stay apart.
test("runtimeToSend keeps an explicit pick; moving a Host project that holds a box-only item to Box is pfAutoBox's", () => {
  const holds = { aws_connections: ["sandbox"] };
  assert.strictEqual(runtimeToSend("host", "host", true, holds), "host");
  assert.strictEqual(runtimeToSend("host", "", true, holds), "host");
  assert.strictEqual(runtimeToSend("box", "host", true, {}), "box");
  const { pfAutoBox } = require("../static/profileform.js");
  assert.strictEqual(pfAutoBox(Object.assign({ runtime: runtimeToSend("host", "host", true, holds) }, holds)).doc.runtime, "box");
  assert.strictEqual(pfAutoBox({ runtime: runtimeToSend("host", "host", true, {}) }).doc.runtime, "host", "nothing box-only: Host stays");
});

test("with no box layer, an unset tier lit as box stays unset", () => {
  // The seg lights box for a blank profile whose default resolves to box; sending
  // it would pin a profile that cannot spawn on an instance without containment.
  assert.strictEqual(runtimeToSend("box", "", false), "");
  assert.strictEqual(runtimeToSend("box", "box", false), "box"); // explicit stays explicit
  assert.strictEqual(runtimeToSend("host", "", false), "host");
  assert.strictEqual(runtimeToSend("box", "", true), "box");
});

// What names box on an unset project with no box layer: credentials are refused without an explicit tier, egress without
// runtime: box, and a readable folder or a private copy only works in a box.
test("a profile needs a box when it holds anything that needs one", () => {
  assert.strictEqual(profileNeedsBox({ name: "p", bin: "claude", runtime: "", default_cwd: "/w" }), false);
  assert.strictEqual(profileNeedsBox({ aws: { source_profile: "old" } }), true, "the legacy inline AWS binding");
  assert.strictEqual(profileNeedsBox({ aws_connections: ["prod-read"] }), true);
  assert.strictEqual(profileNeedsBox({ tokens: ["gh-pat"] }), true);
  assert.strictEqual(profileNeedsBox({ egress_allow: ["api.example.com"] }), true);
  assert.strictEqual(profileNeedsBox({ context_paths: ["/home/you/docs"] }), true);
  assert.strictEqual(profileNeedsBox({ github: { owners: [{ owner: "culiops", app: "bot", repos: [] }] } }), true);
  assert.strictEqual(profileNeedsBox({ egress_open: true }), true);
  assert.strictEqual(profileNeedsBox({ clone_of: "/home/you/work/repo" }), true, "a private copy");
  // An object counts as held with nothing in it: the server checks that the binding is set, not what is in it.
  assert.strictEqual(profileNeedsBox({ aws: {} }), true);
  assert.strictEqual(profileNeedsBox({ github: {} }), true);
});

test("empty and missing shapes hold nothing that needs a box", () => {
  assert.strictEqual(profileNeedsBox(undefined), false);
  assert.strictEqual(profileNeedsBox(null), false);
  assert.strictEqual(profileNeedsBox({}), false);
  assert.strictEqual(profileNeedsBox({ aws: null, github: null }), false);
  assert.strictEqual(profileNeedsBox({ aws_connections: [], tokens: [], egress_allow: [], context_paths: [] }), false);
  assert.strictEqual(profileNeedsBox({ egress_open: false }), false);
  assert.strictEqual(profileNeedsBox({ egress_open: "true" }), false, "only a real true counts");
  assert.strictEqual(profileNeedsBox({ clone_of: "" }), false);
  assert.strictEqual(profileNeedsBox({ clone_of: "   " }), false, "a blank folder is no copy");
  assert.strictEqual(profileNeedsBox({ tokens: "gh-pat" }), false, "a list key that is not a list is not a grant");
});

test("with no box layer, an unset tier lit as box is sent as box once the profile holds something that needs one", () => {
  const holds = { tokens: ["gh-pat"] };
  assert.strictEqual(runtimeToSend("box", "", false, holds), "box", "a blank would be refused by the server");
  assert.strictEqual(runtimeToSend("box", "", false, { name: "p" }), "", "nothing box-only: still left unset");
  assert.strictEqual(runtimeToSend("box", "", false, undefined), "", "no profile given: as before");
  // Every other branch ignores the profile.
  assert.strictEqual(runtimeToSend("host", "", false, holds), "host");
  assert.strictEqual(runtimeToSend("box", "box", false, holds), "box");
  assert.strictEqual(runtimeToSend("box", "", true, holds), "box");
  assert.strictEqual(runtimeToSend("box", "", true, { name: "p" }), "box");
  assert.strictEqual(runtimeToSend("", "host", false, holds), "host");
  assert.strictEqual(runtimeToSend("", "", false, holds), "", "the seg always has a value; with none and no stored tier nothing is sent");
});

// The retired per-profile box.image: the server refuses a save that carries it,
// so the editor must never send `box`. app.js needs a DOM and cannot be
// require()d, so pin it at the source level (see profile-save-refill.test.js).
test("readForm never sends a box override", () => {
  const fs = require("node:fs");
  const path = require("node:path");
  const app = fs.readFileSync(path.join(__dirname, "..", "static", "app.js"), "utf8");
  const m = /function readForm\s*\(/.exec(app);
  assert.ok(m, "readForm not found in app.js");
  const open = app.indexOf("{", app.indexOf(")", m.index));
  let depth = 0, end = -1;
  for (let i = open; i < app.length && end < 0; i++) {
    if (app[i] === "{") depth++;
    else if (app[i] === "}" && --depth === 0) end = i;
  }
  assert.ok(end > open, "unbalanced braces in readForm");
  const b = app.slice(open, end + 1);
  assert.doesNotMatch(b, /\bp\.box\b/);
  assert.doesNotMatch(b, /boxToSend/);
  assert.doesNotMatch(b, /pfLoadedBox/);
});

// A phone save builds the profile from scratch and the PUT replaces the stored one, so a
// lock set on the desktop (Settings > Profiles) must ride along or the save drops it
// silently. The phone has no Box only control: it only keeps a stored lock. readForm is
// run for real: app.js needs a DOM, so its source is evaluated against stubs (every name
// readForm reaches for is an inert stub unless set here).
function runReadForm(loaded) {
  const fs = require("node:fs");
  const path = require("node:path");
  const app = fs.readFileSync(path.join(__dirname, "..", "static", "app.js"), "utf8");
  const m = /function readForm\s*\(/.exec(app);
  assert.ok(m, "readForm not found in app.js");
  const open = app.indexOf("{", app.indexOf(")", m.index));
  let depth = 0, end = -1;
  for (let i = open; i < app.length && end < 0; i++) {
    if (app[i] === "{") depth++;
    else if (app[i] === "}" && --depth === 0) end = i;
  }
  const field = { value: "", checked: false, hidden: true, disabled: false, dataset: {}, querySelectorAll: () => [] };
  const env = {
    $: () => field,
    rowsToConfig: () => ({ env: {}, secrets: [] }),
    contextPathsFromText: () => [],
    pfEnvRows: [],
    pfLoaded: loaded,
    ACCT_DEFAULT: "",
    pfAutoBox: require("../static/profileform.js").pfAutoBox, // #414 Task 14: readForm sends a Host project holding a box-only item as Box
  };
  const guard = new Proxy(env, {
    has: () => true,
    get: (t, k) => (typeof k === "symbol" ? undefined : k in t ? t[k] : k in globalThis ? globalThis[k] : () => undefined),
  });
  const make = new Function("guard", "with (guard) { return (function readForm()" + app.slice(open, end + 1) + "); }");
  return make(guard)();
}

test("readForm keeps a stored Box only lock through a phone save", () => {
  const p = runReadForm({ name: "locked", box_only: true });
  assert.strictEqual(p.box_only, true);
});

test("readForm adds no box_only key when the loaded profile has none", () => {
  assert.ok(!("box_only" in runReadForm({ name: "plain" })));
  assert.ok(!("box_only" in runReadForm({ name: "off", box_only: false })));
  assert.ok(!("box_only" in runReadForm(null)));
});

test("a hidden replies row keeps what the profile stored", () => {
  assert.strictEqual(replyableToSend(false, false, true), true);
  assert.strictEqual(replyableToSend(false, false, undefined), false);
  assert.strictEqual(replyableToSend(true, false, true), false); // visible: the checkbox decides
  assert.strictEqual(replyableToSend(true, true, false), true);
});

// N3: the Tokens block's pure rules.
const { stGroups, stEntryLine, stTokensToSend } = require("../static/profileform.js");

test("stGroups: providers sorted, entries without one under 'other' last, names sorted", () => {
  const got = stGroups([
    { name: "zeta" }, { name: "sentry-b", provider: "sentry" }, { name: "alpha", provider: "grafana" },
    { name: "sentry-a", provider: "sentry" }, { name: "beta", provider: "" },
  ]);
  assert.deepStrictEqual(got.map((g) => g.provider), ["grafana", "sentry", "other"]);
  assert.deepStrictEqual(got.map((g) => g.entries.map((e) => e.name)), [["alpha"], ["sentry-a", "sentry-b"], ["beta", "zeta"]]);
  assert.deepStrictEqual(stGroups([]), []);
  assert.deepStrictEqual(stGroups(undefined), []);
});

test("stEntryLine: env, config keys and hosts; the port only when not 443; (private) marked", () => {
  const e = {
    env: ["A", "B"], config_env_keys: ["K1"],
    hosts: [{ host: "h1", port: 443 }, { host: "h2", port: 8443, private: true }],
  };
  assert.strictEqual(stEntryLine(e), "env A, B · config K1 · hosts h1, h2:8443 (private)");
  assert.strictEqual(stEntryLine({ env: ["X"], config_env_keys: [], hosts: [] }), "env X");
  assert.strictEqual(stEntryLine({ env: ["X"], hosts: [{ host: "h" }] }), "env X · hosts h");
  assert.strictEqual(stEntryLine(undefined), "");
});

test("stTokensToSend: sorted, no repeats, undefined when none is ticked", () => {
  assert.deepStrictEqual(stTokensToSend(["b", "a", "b"]), ["a", "b"]);
  assert.strictEqual(stTokensToSend([]), undefined);
  assert.strictEqual(stTokensToSend(undefined), undefined);
});

// #155: the AWS connections picker's pure rules.
const { awscPickerRows, awscExclusiveState, awscToSend } = require("../static/profileform.js");

test("awscPickerRows: prod first, then by name; the account and chips come through", () => {
  const meta = [
    { name: "sbx-b", label: "Sandbox B", account_id: "222222222222", prod: false, write_capable: false },
    { name: "prd-z", label: "Prod Z", account_id: "999999999999", prod: true, write_capable: true },
    { name: "sbx-a", account_id: "111111111111", prod: false, write_capable: true },
    { name: "prd-a", prod: true },
  ];
  const got = awscPickerRows(meta, []);
  assert.deepStrictEqual(got.map((r) => r.name), ["prd-a", "prd-z", "sbx-a", "sbx-b"]);
  assert.deepStrictEqual(got[1], { name: "prd-z", label: "Prod Z", prod: true, write: true, account: "999999999999", missing: false });
  assert.deepStrictEqual(got[0], { name: "prd-a", label: "", prod: true, write: false, account: "", missing: false });
  assert.deepStrictEqual(awscPickerRows([], []), []);
  assert.deepStrictEqual(awscPickerRows(undefined, undefined), []);
});

test("awscPickerRows: a ticked name that config no longer defines is missing, and sorts last", () => {
  const meta = [{ name: "sbx-a", prod: false }, { name: "prd-a", prod: true }];
  const got = awscPickerRows(meta, ["zzz-gone", "sbx-a", "aaa-gone"]);
  assert.deepStrictEqual(got.map((r) => [r.name, r.missing]), [["prd-a", false], ["sbx-a", false], ["aaa-gone", true], ["zzz-gone", true]]);
  assert.deepStrictEqual(got[2], { name: "aaa-gone", label: "", prod: false, write: false, account: "", missing: true });
});

test("awscExclusiveState: connections ticked turn the inline binding off", () => {
  assert.deepStrictEqual(awscExclusiveState(2, ""),
    { pickerDisabled: false, inlineDisabled: true, note: "Using AWS connections — the inline binding is off" });
  assert.deepStrictEqual(awscExclusiveState(1, "arn:aws:iam::1:role/x").inlineDisabled, true);
});

test("awscExclusiveState: a filled inline role turns the picker off", () => {
  assert.deepStrictEqual(awscExclusiveState(0, " arn:aws:iam::123456789012:role/x "),
    { pickerDisabled: true, inlineDisabled: false, note: "Convert or remove the inline binding to use connections" });
});

test("awscExclusiveState: neither used leaves both open and says nothing", () => {
  assert.deepStrictEqual(awscExclusiveState(0, ""), { pickerDisabled: false, inlineDisabled: false, note: "" });
  assert.deepStrictEqual(awscExclusiveState(0, "   "), { pickerDisabled: false, inlineDisabled: false, note: "" });
  assert.deepStrictEqual(awscExclusiveState(undefined, undefined), { pickerDisabled: false, inlineDisabled: false, note: "" });
});

test("awscToSend: sorted, no repeats, undefined when none is ticked (the key is left out)", () => {
  assert.deepStrictEqual(awscToSend(["b", "a", "b"]), ["a", "b"]);
  assert.strictEqual(awscToSend([]), undefined);
  assert.strictEqual(awscToSend(undefined), undefined);
  // the form's property assignment follows this: nothing ticked leaves the profile JSON with no key at all
  const p = { name: "x" };
  const names = awscToSend([]);
  if (names) p.aws_connections = names;
  assert.strictEqual(JSON.stringify(p), '{"name":"x"}');
});

// --- Task 14: the profile form picks credentials only; an inline AWS binding is a summary ---
const fs = require("node:fs");
const path = require("node:path");
const { inlineAWSSummary, awsInlineToSend, convertAWSConfirm, convertConnName, convertAWSErrText } =
  require("../static/profileform.js");

test("inlineAWSSummary: source profile, role name and region on one line", () => {
  assert.strictEqual(
    inlineAWSSummary({ source_profile: "sandbox-admin", role_arn: "arn:aws:iam::210987654321:role/agentbox-agent", region: "ap-southeast-1" }),
    "sandbox-admin → agentbox-agent (ap-southeast-1)");
  // a role with a path shows only its name
  assert.strictEqual(
    inlineAWSSummary({ source_profile: "p", role_arn: "arn:aws:iam::210987654321:role/team/x", region: "eu-west-1" }),
    "p → x (eu-west-1)");
});

test("inlineAWSSummary: a missing part never prints 'undefined' or an empty ()", () => {
  assert.strictEqual(inlineAWSSummary({ source_profile: "p", role_arn: "arn:aws:iam::1:role/r" }), "p → r");
  assert.doesNotMatch(inlineAWSSummary({}), /undefined|null|\(\)/);
  assert.doesNotMatch(inlineAWSSummary(null), /undefined|null|\(\)/);
});

test("awsInlineToSend: an untouched inline binding round-trips unchanged, copied", () => {
  const aws = {
    source_profile: "sandbox-admin", role_arn: "arn:aws:iam::210987654321:role/agentbox-agent", region: "ap-southeast-1",
    s3_read: ["b/p/"], label: "sandbox", prod: true, egress_allow: ["*.example.com"],
    elevate: { role_arn: "arn:aws:iam::210987654321:role/agentbox-agent-write", max_minutes: 30, allow_iam: true },
  };
  const out = awsInlineToSend(aws, false);
  assert.deepStrictEqual(out, aws);
  assert.notStrictEqual(out, aws);
  assert.notStrictEqual(out.elevate, aws.elevate);
  // the saved JSON carries it unchanged
  const p = { name: "x" };
  if (out) p.aws = out;
  assert.deepStrictEqual(JSON.parse(JSON.stringify(p)).aws, aws);
});

test("awsInlineToSend: Remove drops it, and a profile with none sends none", () => {
  const aws = { source_profile: "p", role_arn: "arn:aws:iam::1:role/r" };
  assert.strictEqual(awsInlineToSend(aws, true), null);
  assert.strictEqual(awsInlineToSend(null, false), null);
  assert.strictEqual(awsInlineToSend(undefined, false), null);
});

test("convertAWSConfirm: the exact sentence, with the connection name twice", () => {
  assert.strictEqual(convertAWSConfirm("ops-legacy"),
    "This creates a connection named ops-legacy and points the project at it. The next session gets a new box, and AWS_PROFILE becomes ops-legacy.");
});

test("convertConnName mirrors the server's slug: lowercase, [a-z0-9-] only, no leading dash, 63 max, 'aws' if empty", () => {
  assert.strictEqual(convertConnName("ops-legacy"), "ops-legacy");
  assert.strictEqual(convertConnName("Ops Legacy_2"), "ops-legacy-2");
  assert.strictEqual(convertConnName("--x"), "x");
  assert.strictEqual(convertConnName("___"), "aws");
  assert.strictEqual(convertConnName("a".repeat(80)).length, 63);
});

test("convertAWSErrText: the two refusals with their own wording", () => {
  assert.strictEqual(convertAWSErrText({ status: 409, code: "profile_changed" }),
    "This project changed while converting; reload and try again");
  assert.strictEqual(convertAWSErrText({ status: 409, code: "no_broker" }),
    "AWS connections need the boxed runtime");
  assert.strictEqual(convertAWSErrText({ status: 409, code: "exists" }), "");
  assert.strictEqual(convertAWSErrText(null), "");
});

test("the 'none defined' hints no longer send the reader to config.json; each is a link to the Credentials tab", () => {
  const html = fs.readFileSync(path.join(__dirname, "..", "static", "index.html"), "utf8");
  for (const [id, group] of [["pf-awsc-none", "aws"], ["pf-gh-noapps", "github"], ["pf-st-none", "tokens"]]) {
    const m = html.match(new RegExp('<p[^>]*id="' + id + '"[^>]*>([\\s\\S]*?)</p>'));
    assert.ok(m, id + " is in the page");
    assert.doesNotMatch(m[1], /config\.json|restart|aws_connections|github_apps|static_tokens/, id);
    assert.match(m[1], new RegExp('<a [^>]*data-creds-group="' + group + '"'), id);
  }
});

test("the inline AWS inputs are gone from the profile form", () => {
  const html = fs.readFileSync(path.join(__dirname, "..", "static", "index.html"), "utf8");
  for (const id of ["profile", "region", "role", "s3", "egress", "label", "prod", "elev-role", "elev-max", "elev-iam", "elev-warn", "elev-help"]) {
    assert.ok(!html.includes('id="pf-aws-' + id + '"'), "pf-aws-" + id);
  }
  assert.ok(html.includes('id="pf-aws-convert"') && html.includes('id="pf-aws-remove"'));
});

// A live refresh of the pickers (the lists changed in Credentials) keeps the
// ticks the operator made, and drops only those for an entry that WAS defined
// and no longer is. A tick for a name that was never defined (a stored profile
// pointing at a removed entry) stays, so its "not defined" row survives.
const { ticksAfterRefresh } = require("../static/profileform.js");

test("a refresh keeps ticks for entries that still exist", () => {
  assert.deepStrictEqual(ticksAfterRefresh(["a", "b"], ["a", "b"], ["a", "b", "c"]), ["a", "b"]);
});

test("a refresh drops a tick whose entry was deleted meanwhile", () => {
  assert.deepStrictEqual(ticksAfterRefresh(["a", "b"], ["a", "b"], ["a"]), ["a"]);
});

test("a tick on a name that was never defined stays so the server names it", () => {
  assert.deepStrictEqual(ticksAfterRefresh(["gone"], ["a"], ["a", "b"]), ["gone"]);
});

test("a tick on a newly defined entry is kept and nothing is invented", () => {
  assert.deepStrictEqual(ticksAfterRefresh(["new"], ["a"], ["a", "new"]), ["new"]);
  assert.deepStrictEqual(ticksAfterRefresh([], ["a"], ["a", "b"]), []);
  assert.deepStrictEqual(ticksAfterRefresh(null, null, null), []);
});

test("context paths: one per line, trimmed, blanks dropped, order kept", () => {
  assert.deepStrictEqual(contextPathsFromText("  /a\n\n/b  \n"), ["/a", "/b"]);
  assert.deepStrictEqual(contextPathsFromText(""), []);
  assert.deepStrictEqual(contextPathsFromText(undefined), []);
});

test("context paths fill the textarea one per line, empty when there are none", () => {
  assert.strictEqual(contextPathsToText(["/a", "/b"]), "/a\n/b");
  assert.strictEqual(contextPathsToText(undefined), "");
  assert.strictEqual(contextPathsToText(null), "");
});

test("context warnings come from the save response body, safely absent", () => {
  assert.strictEqual(contextWarningsText({ warnings: ["x", "y"] }), "x\ny");
  // clone_share lines belong to the private-copy block (wmShareWarningsText)
  assert.strictEqual(contextWarningsText({ warnings: ['clone_share "a" …', "x", "y"] }), "x\ny");
  assert.strictEqual(contextWarningsText({ warnings: [] }), "");
  assert.strictEqual(contextWarningsText({}), "");
  assert.strictEqual(contextWarningsText(null), "");
  assert.strictEqual(contextWarningsText(undefined), "");
});

// #414 D2: readable folders no longer hide on a Host project (the save moves it to Box, pfAutoBox), so the row has no tier rule left:
// contextRowState went with it. The row itself is pinned where it runs (workmode-wiring.test.js, phoneeditor.js).
test("readable host paths have no tier rule left: contextRowState is gone", () => {
  assert.strictEqual(require("../static/profileform.js").contextRowState, undefined);
  assert.doesNotMatch(fs.readFileSync(path.join(__dirname, "..", "static", "profileform.js"), "utf8"), /function contextRowState/);
});

test("autoReturnToSend: only an unticked switch is sent", () => {
  assert.deepStrictEqual(autoReturnToSend(true), {});
  assert.deepStrictEqual(autoReturnToSend(false), { clone_no_auto_return: true });
});

test("egressAllowFromText: split, trim, drop empties, dedupe in first order", () => {
  assert.deepStrictEqual(egressAllowFromText(" a.example \n\n*.b.example\r\na.example,c.example "), ["a.example", "*.b.example", "c.example"]);
  assert.deepStrictEqual(egressAllowFromText(""), []);
  assert.deepStrictEqual(egressAllowFromText(undefined), []);
  // Junk is sent as typed; the server's validator refuses it.
  assert.deepStrictEqual(egressAllowFromText("https://x.example"), ["https://x.example"]);
});

test("egressAllowToText: one host per line", () => {
  assert.strictEqual(egressAllowToText(["a", "b"]), "a\nb");
  assert.strictEqual(egressAllowToText(undefined), "");
  assert.strictEqual(egressAllowToText([]), "");
});

test("egressToSend: only a visible block sends, and only what is set", () => {
  assert.deepStrictEqual(egressToSend(true, "a.example\nb.example", true), { egress_allow: ["a.example", "b.example"], egress_open: true });
  assert.deepStrictEqual(egressToSend(true, "", false), {});
  assert.deepStrictEqual(egressToSend(true, "a.example", false), { egress_allow: ["a.example"] });
  assert.deepStrictEqual(egressToSend(false, "a.example", true), {});
  // Round trip: load -> text -> save keeps both.
  const loaded = { egress_allow: ["a.example", "*.b.example"], egress_open: true };
  assert.deepStrictEqual(egressToSend(true, egressAllowToText(loaded.egress_allow), loaded.egress_open), loaded);
});

test("withRev carries the revision the form was opened at", () => {
  const p = { name: "a" };
  assert.deepStrictEqual(withRev(p, { rev: "abc" }), { name: "a", rev: "abc" });
  // The input is never mutated: the caller reuses it for the POST branch.
  assert.deepStrictEqual(p, { name: "a" });
  assert.notStrictEqual(withRev(p, null), p);
  // A draft, an unset loaded profile and an empty revision carry no rev at all:
  // the server's 428 is the answer to a missing one, not an empty string.
  for (const loaded of [null, undefined, {}, { rev: "" }, { rev: 7 }]) {
    assert.deepStrictEqual(withRev({ name: "a" }, loaded), { name: "a" });
    assert.ok(!("rev" in withRev({ name: "a" }, loaded)));
  }
});

test("staleSave names only the stale refusal", () => {
  const msg = "profile changed since you opened it; nothing was saved";
  const s = staleSave({ status: 409, code: "profile_changed", message: msg });
  assert.strictEqual(s.button, "Load latest");
  assert.ok(s.message.includes(msg.slice(1)), "the server's message, first letter aside");
  assert.ok(s.message.startsWith("Profile changed since"), "shown as a sentence");
  assert.ok(s.message.includes("Load latest"));
  assert.ok(s.message.includes("Your edits are still here"));
  for (const e of [
    { status: 409, code: "profile_exists", message: "x" },
    { status: 409, code: "profiles_file_changed", message: "x" },
    { status: 428, code: "rev_required", message: "x" },
    { status: 400, code: "", message: "x" },
    { status: 400, code: "profile_changed", message: "x" },
    null,
    undefined,
  ]) assert.strictEqual(staleSave(e), null);
});

// #109: the page pins the profile schema it read at load and sends it with every
// profile save, so a page from before an update (whose form lacks a field the
// server now has) is refused instead of dropping that field. withRev keeps its
// own contract; withSchema is the sibling.
test("withSchema adds the pinned schema and nothing else, without mutating", () => {
  const p = { name: "a", rev: "abc" };
  assert.deepStrictEqual(withSchema(p, "0123456789abcdef"), { name: "a", rev: "abc", schema: "0123456789abcdef" });
  assert.deepStrictEqual(p, { name: "a", rev: "abc" });
  assert.notStrictEqual(withSchema(p, ""), p);
  // Nothing pinned (the page never read one): no schema key at all, so the
  // server's own answer to a missing one stands.
  for (const none of ["", null, undefined, 7, {}]) {
    assert.deepStrictEqual(withSchema({ name: "a" }, none), { name: "a" });
    assert.ok(!("schema" in withSchema({ name: "a" }, none)));
  }
  // Composes with withRev in either order.
  assert.deepStrictEqual(withSchema(withRev({ name: "a" }, { rev: "r" }), "s1"), { name: "a", rev: "r", schema: "s1" });
});

test("schemaPin keeps the first schema it was given and never updates", () => {
  const pin = schemaPin();
  assert.strictEqual(pin.get(), "");
  // An answer without a usable value does not pin (a later good one still can).
  for (const bad of ["", null, undefined, 3, {}]) pin.pin(bad);
  assert.strictEqual(pin.get(), "");
  assert.strictEqual(pin.pin("first0123456789a"), "first0123456789a");
  assert.strictEqual(pin.pin("later0123456789b"), "first0123456789a");
  assert.strictEqual(pin.get(), "first0123456789a");
  // Each page gets its own pin.
  assert.strictEqual(schemaPin().get(), "");
});

test("staleSave gives no Load latest for a page from before an update", () => {
  // Load latest would load into the old form and drop the new field again: the
  // plain "Save failed: ..." line carries the reload message instead.
  assert.strictEqual(staleSave({ status: 409, code: "page_outdated", message: "CuliBox was updated since this page was loaded; reload the page, then save again; nothing was saved" }), null);
});

// A profile deleted meanwhile has no saved version: Load latest opens a blank
// draft, so the text must not promise one. The server marks that 409 with
// gone:true (api() keeps the parsed body on err.body).
test("staleSave tells a changed profile from a deleted one", () => {
  const changed = "this profile was changed after you opened it (another tab, another device or a restart); nothing was saved";
  const gone = "this profile no longer exists (it was deleted after you opened it); nothing was saved";
  const c = staleSave({ status: 409, code: "profile_changed", message: changed, body: { error: changed, code: "profile_changed" } });
  assert.strictEqual(c.message, "This" + changed.slice(4) + ". Your edits are still here; Load latest replaces them with the saved version.");
  assert.strictEqual(c.button, "Load latest");
  const g = staleSave({ status: 409, code: "profile_changed", message: gone, body: { error: gone, code: "profile_changed", gone: true } });
  assert.strictEqual(g.message, "This" + gone.slice(4) + ". Your edits are still here; Duplicate saves them as a new project, Load latest clears the form.");
  assert.strictEqual(g.button, "Load latest");
  assert.ok(!g.message.includes("saved version"));
  // Only a real true counts: no body, or a non-true "gone", is the changed text.
  for (const body of [undefined, null, {}, { gone: false }, { gone: "true" }, { gone: 1 }]) {
    const e = staleSave({ status: 409, code: "profile_changed", message: changed, body });
    assert.ok(e.message.includes("saved version"), JSON.stringify(body));
  }
});

// The server's Go error strings start lowercase; the banner shows a sentence.
test("staleSave starts its message with a capital letter", () => {
  const e = (message, body) => staleSave({ status: 409, code: "profile_changed", message, body });
  assert.ok(e("this profile was changed after you opened it; nothing was saved").message.startsWith("This profile was changed after you opened it; nothing was saved. "));
  assert.ok(e("this profile no longer exists; nothing was saved", { gone: true }).message.startsWith("This profile no longer exists; nothing was saved. "));
  // Already capitalised, or not a letter: left as it is. Only the first
  // character changes.
  assert.ok(e("Already a sentence").message.startsWith("Already a sentence. "));
  assert.ok(e("3 edits lost").message.startsWith("3 edits lost. "));
  assert.ok(e("a b C").message.startsWith("A b C. "));
});

// #121: the profile list says where a read-only profile came from, not "built-in" for all of them.
test("profileSourceLabel: built-in for a code seed, config.json for an agents entry, nothing otherwise", () => {
  assert.strictEqual(profileSourceLabel("builtin"), "built-in");
  assert.strictEqual(profileSourceLabel("config"), "config.json");
  assert.strictEqual(profileSourceLabel("runtime"), "");
  assert.strictEqual(profileSourceLabel(""), "");
  assert.strictEqual(profileSourceLabel(undefined), "");
  assert.strictEqual(profileSourceLabel("something-new"), "", "an unknown source is not claimed to be built-in");
});

test("profileListLabels: the badge follows the source, and only a read-only profile has one", () => {
  assert.deepStrictEqual(profileListLabels({ name: "claude", editable: false, source: "builtin", bin: "claude", runtime: "host" }), { badge: "built-in" });
  assert.deepStrictEqual(profileListLabels({ name: "bash", editable: false, source: "config", bin: "bash", runtime: "host" }), { badge: "config.json" });
  assert.deepStrictEqual(profileListLabels({ name: "mine", editable: true, source: "runtime", bin: "claude", runtime: "box" }), { badge: "" }, "a profile you own has no badge");
});

test("profileListLabels: an unknown source on a read-only profile has no badge (not a guess)", () => {
  assert.deepStrictEqual(profileListLabels({ editable: false, source: "future", runtime: "host" }), { badge: "" });
  assert.deepStrictEqual(profileListLabels({ editable: false, runtime: "host" }), { badge: "" });
});

// app.js needs a DOM and cannot be require()d: pin the list's wiring at the source level.
test("renderProfileList takes the badge from profileListLabels, not a literal", () => {
  const fs = require("node:fs");
  const path = require("node:path");
  const app = fs.readFileSync(path.join(__dirname, "..", "static", "app.js"), "utf8");
  const m = /function renderProfileList\s*\(/.exec(app);
  assert.ok(m, "renderProfileList not found in app.js");
  const open = app.indexOf("{", app.indexOf(")", m.index));
  let depth = 0, end = -1;
  for (let i = open; i < app.length && end < 0; i++) {
    if (app[i] === "{") depth++;
    else if (app[i] === "}" && --depth === 0) end = i;
  }
  const b = app.slice(open, end + 1);
  assert.match(b, /profileListLabels\(p\)/);
  assert.doesNotMatch(b, /"built-in"/);
});

// #120: a delete names the revision the page opened the profile at (?rev=), so a
// tab that is behind cannot delete what was edited since. The revision comes from
// the loaded profile only when it is that profile's own.
test("deletePath carries the loaded profile's revision in the query", () => {
  assert.strictEqual(deletePath("a b", { name: "a b", rev: "r/1" }), "/api/profiles/a%20b?rev=r%2F1");
  assert.strictEqual(deletePath("a", { name: "a", rev: "abc" }), "/api/profiles/a?rev=abc");
});

test("deletePath sends no rev when none is held for that profile, so the server answers", () => {
  for (const loaded of [null, undefined, {}, { name: "a" }, { name: "a", rev: "" }, { name: "other", rev: "abc" }, { name: "a", rev: 5 }]) {
    assert.strictEqual(deletePath("a", loaded), "/api/profiles/a", JSON.stringify(loaded));
  }
});

// #120: a save answers with the revision of what it stored; the page keeps it, so a
// failed re-read does not leave the old one (the next Save would be refused for the
// user's own save).
test("withSavedRev takes the revision a save answered with, without mutating", () => {
  const sent = { name: "a", bin: "x", rev: "old" };
  const got = withSavedRev(sent, { rev: "new", warnings: ["w"] });
  assert.deepStrictEqual(got, { name: "a", bin: "x", rev: "new" });
  assert.strictEqual(sent.rev, "old");
  assert.notStrictEqual(got, sent);
});

test("withSavedRev keeps the old revision when the answer carries none", () => {
  for (const saved of [null, undefined, {}, { rev: "" }, { rev: 7 }, "x"]) {
    assert.deepStrictEqual(withSavedRev({ name: "a", rev: "old" }, saved), { name: "a", rev: "old" }, JSON.stringify(saved));
  }
});

test("mergeHomeToSend: checked + acked sends the flag and the ack; unchecked sends neither; auto-return off sends none", () => {
  assert.deepStrictEqual(mergeHomeToSend(true, true, true), { clone_merge_home: true, ack_merge_home: true });
  assert.deepStrictEqual(mergeHomeToSend(true, true, false), { clone_merge_home: true });
  assert.deepStrictEqual(mergeHomeToSend(true, false, true), {});
  assert.deepStrictEqual(mergeHomeToSend(true, false, false), {});
  // The server refuses clone_merge_home with clone_no_auto_return.
  assert.deepStrictEqual(mergeHomeToSend(false, true, true), {});
});

// --- #414 Task 10: a box-only item moves a Host or unset project to Box in the same save ----------------------------------------
const { pfBoxReasons, pfAutoBox, pfMovedLine, pfHostLock, pfHostLockLine } = require("../static/profileform.js");
const { tierPreselect } = require("../static/tierpick.js");

test("pfBoxReasons: each kind of box-only item gives its word, in the fixed order", () => {
  assert.deepStrictEqual(pfBoxReasons({}), []);
  assert.deepStrictEqual(pfBoxReasons(null), []);
  assert.deepStrictEqual(pfBoxReasons({ aws: { source_profile: "s" } }), ["credentials"]);
  assert.deepStrictEqual(pfBoxReasons({ aws_connections: ["a"] }), ["credentials"]);
  assert.deepStrictEqual(pfBoxReasons({ github: { owners: [] } }), ["credentials"]);
  assert.deepStrictEqual(pfBoxReasons({ tokens: ["t"] }), ["credentials"]);
  assert.deepStrictEqual(pfBoxReasons({ context_paths: ["/srv/a"] }), ["folders it can read"]);
  assert.deepStrictEqual(pfBoxReasons({ egress_allow: ["x.example.com"] }), ["websites"]);
  assert.deepStrictEqual(pfBoxReasons({ egress_open: true }), ["websites"]);
  assert.deepStrictEqual(pfBoxReasons({ clone_of: "/srv/repo" }), ["a private copy"]);
  assert.deepStrictEqual(pfBoxReasons({ box_only: true }), ["box-only options"]);
  // Library picks are no reason for a box (#485): skills load on Host, and the other kinds wait for a box session.
  assert.deepStrictEqual(pfBoxReasons({ library: [{ kind: "skill", name: "pre-flight" }, { kind: "mcp", name: "grafana" }] }), []);
  assert.deepStrictEqual(pfBoxReasons({ tokens: ["t"], box_only: true, library: [{ kind: "mcp", name: "grafana" }] }), ["credentials", "box-only options"]);
  for (const kind of ["mcp", "skill", "plugin", "folder", "tool"]) {
    const d = { runtime: "host", library: [{ kind, name: "x" }] };
    assert.deepStrictEqual(pfAutoBox(d), { doc: d, moved: false }, kind);
    assert.deepStrictEqual(pfAutoBox({ library: [{ kind, name: "x" }] }), { doc: { library: [{ kind, name: "x" }] }, moved: false }, kind + ", tier unset");
  }
  // Empty lists, false switches and blank strings hold nothing.
  assert.deepStrictEqual(pfBoxReasons({ aws_connections: [], tokens: [], context_paths: [], egress_allow: [], egress_open: false, clone_of: " ", box_only: false }), []);
  // Everything at once: one word per kind, once, in the spec's order whatever the key order is.
  assert.deepStrictEqual(
    pfBoxReasons({ box_only: true, clone_of: "/r", egress_open: true, egress_allow: ["a.example.com"], context_paths: ["/p"], tokens: ["t"], aws_connections: ["c"] }),
    ["credentials", "folders it can read", "websites", "a private copy", "box-only options"]);
});

test("pfAutoBox: a box-only item on a Host or unset project moves it to Box in the same save", () => {
  assert.deepStrictEqual(pfAutoBox({ runtime: "host", aws_connections: ["s"] }), { doc: { runtime: "box", aws_connections: ["s"] }, moved: true });
  assert.strictEqual(pfAutoBox({ aws_connections: ["s"] }).doc.runtime, "box");
  assert.strictEqual(pfAutoBox({ aws_connections: ["s"] }).moved, true);
  assert.strictEqual(pfAutoBox({ runtime: "host" }).moved, false);
  assert.strictEqual(pfAutoBox({ runtime: "box", tokens: ["t"] }).moved, false);
  assert.strictEqual(pfAutoBox({ runtime: "box", tokens: ["t"] }).doc.runtime, "box");
});

test("pfAutoBox: nothing box-only leaves the doc and its tier as they were; the draft is never mutated", () => {
  const host = { name: "p", runtime: "host", default_cwd: "/h/x" };
  const r = pfAutoBox(host);
  assert.deepStrictEqual(r.doc, host);
  assert.strictEqual(r.moved, false);
  assert.ok(!("runtime" in pfAutoBox({ name: "p" }).doc), "an unset tier with nothing box-only stays unset");
  const held = { name: "p", runtime: "host", tokens: ["t"] };
  const out = pfAutoBox(held);
  assert.strictEqual(held.runtime, "host", "the draft keeps its own tier");
  assert.notStrictEqual(out.doc, held);
});

test("pfAutoBox: every kind of box-only item moves a Host project, and the rest of the doc comes along untouched", () => {
  for (const extra of [{ aws: { source_profile: "s" } }, { github: { owners: [] } }, { tokens: ["t"] }, { context_paths: ["/a"] }, { egress_allow: ["a.example.com"] }, { egress_open: true }, { clone_of: "/r", default_cwd: "/c" }, { box_only: true }]) {
    const r = pfAutoBox(Object.assign({ name: "p", bin: "claude", runtime: "host" }, extra));
    assert.strictEqual(r.doc.runtime, "box", Object.keys(extra)[0]);
    assert.strictEqual(r.moved, true, Object.keys(extra)[0]);
    assert.strictEqual(r.doc.bin, "claude");
  }
});

test("pfAutoBox with hostKeeps: credentials stay on Host; everything else still needs a box", () => {
  assert.deepStrictEqual(pfAutoBox({ runtime: "host", tokens: ["openai"] }, true), { doc: { runtime: "host", tokens: ["openai"] }, moved: false });
  for (const extra of [{ aws: { source_profile: "s" } }, { aws_connections: ["c"] }, { github: { owners: [] } }]) {
    assert.deepStrictEqual(pfBoxReasons(extra, true), [], Object.keys(extra)[0]);
    assert.strictEqual(pfAutoBox(Object.assign({ runtime: "host" }, extra), true).moved, false, Object.keys(extra)[0]);
  }
  // A project that stores no tier on an instance whose default is Host: the caller says the credentials may not stay.
  assert.strictEqual(pfAutoBox({ runtime: "host", tokens: ["openai"] }, false).doc.runtime, "box");
  assert.strictEqual(pfAutoBox({ tokens: ["openai"] }).doc.runtime, "box");
  assert.strictEqual(pfAutoBox({ runtime: "host", tokens: ["openai"], egress_allow: ["a.example.com"] }, true).doc.runtime, "box");
  assert.deepStrictEqual(pfBoxReasons({ tokens: ["t"], egress_allow: ["a.example.com"], box_only: true }, true), ["websites", "box-only options"]);
  // Only true keeps them: an index or a string handed over by accident does not.
  assert.deepStrictEqual(pfBoxReasons({ tokens: ["t"] }, 1), ["credentials"]);
});

test("pfMovedLine names the actual reason", () => {
  assert.strictEqual(pfMovedLine(["credentials"]), "New session now opens on Box, because this project holds credentials. Host is still one click away.");
  assert.strictEqual(pfMovedLine(["websites"]), "New session now opens on Box, because this project has websites. Host is still one click away.");
  assert.strictEqual(pfMovedLine(["folders it can read"]), "New session now opens on Box, because this project has folders it can read. Host is still one click away.");
  assert.strictEqual(pfMovedLine(["a private copy"]), "New session now opens on Box, because this project has a private copy. Host is still one click away.");
  assert.strictEqual(pfMovedLine(["credentials", "websites"]), "New session now opens on Box, because this project holds credentials and websites. Host is still one click away.");
  assert.strictEqual(pfMovedLine([]), "", "no reason, no line");
});

// A machine without boxes (no Docker): New session cannot start a Box project and has no Host card, so neither line may point at one.
// The page's two globals are app.js's `let`s, so the check runs in a vm context that declares them the same way.
test("without boxes, neither line points at a Host card that New session does not have", () => {
  const vm = require("node:vm");
  const fs = require("node:fs");
  const path = require("node:path");
  const page = (meta, runtime) => {
    const ctx = vm.createContext({});
    for (const f of ["tier.js", "profileform.js"]) new vm.Script(fs.readFileSync(path.join(__dirname, "../static", f), "utf8"), { filename: f }).runInContext(ctx);
    new vm.Script("let metaLoaded = " + meta + "; let boxRuntime = " + JSON.stringify(runtime) + ";").runInContext(ctx);
    return (expr) => vm.runInContext(expr, ctx);
  };
  const none = page(true, "");
  assert.strictEqual(none("pfMovedLine(['credentials'])"),
    "New session now opens on Box, because this project holds credentials. Boxes do not work on this computer, so it cannot start until you set it to Host.");
  assert.strictEqual(none("pfMovedLine([])"), "");
  // Anything else switches Host off while it is there, so "set it to Host" alone could not be done.
  for (const [reasons, has] of [["['websites']", "has websites"], ["['folders it can read']", "has folders it can read"],
    ["['a private copy']", "has a private copy"], ["['box-only options']", "has box-only options"], ["['credentials', 'websites']", "holds credentials and websites"]]) {
    assert.strictEqual(none("pfMovedLine(" + reasons + ")"),
      "New session now opens on Box, because this project " + has + ". Boxes do not work on this computer, so it cannot start until you remove that and set it to Host.");
  }
  assert.strictEqual(none("pfHostLockLine(['websites'])"), "Box, because this project has websites.");
  // With boxes, and before /api/meta has answered (boxRuntime is "" then too), the Host card is assumed.
  for (const run of [page(true, "runc"), page(false, "")]) {
    assert.strictEqual(run("pfMovedLine(['credentials'])"), "New session now opens on Box, because this project holds credentials. Host is still one click away.");
    assert.strictEqual(run("pfHostLockLine(['websites'])"), "Box, because this project has websites. Host is one click away in New session.");
  }
});

const LOCK_VIEWS = [
  { name: "plain" },
  { name: "guarded", host_guardrail: ["AWS binding"] },
  { name: "folders", host_drops: ["context paths"], context_paths: ["/srv/a"] },
  { name: "dropsOnly", host_drops: ["context paths"] },
  { name: "env", host_drops: ["HTTPS_PROXY setting"] },
  { name: "option", host_drops: ['"Sandbox" option'] },
  { name: "sites", egress_allow: ["pypi.org"] },
  { name: "open", egress_open: true },
  { name: "copy", clone_of: "/h/repo", default_cwd: "/h/copy" },
  { name: "lock", box_only: true, host_block: "this project is set to never run on Host" },
  { name: "all", host_guardrail: ["GitHub binding"], context_paths: ["/a"], egress_open: true, clone_of: "/r", default_cwd: "/c", box_only: true, host_drops: ["context paths", "X option"] },
];

test("pfHostLock covers every case tierPreselect would pick Box, and the line", () => {
  const home = "/h";
  let boxed = 0;
  for (const v of LOCK_VIEWS) {
    if (tierPreselect({ profile: Object.assign({}, v, { runtime: "host" }), cwd: v.default_cwd, home }) !== "host") {
      boxed++;
      assert.ok(pfHostLock(v).length > 0, v.name);
    }
  }
  assert.ok(boxed >= 6, "the table has real cases (" + boxed + ")");
  assert.deepStrictEqual(pfHostLock({ name: "plain" }), []);
  assert.deepStrictEqual(pfHostLock(null), []);
  assert.strictEqual(pfHostLockLine(["credentials", "websites"]), "Box, because this project has credentials and websites. Host is one click away in New session.");
  assert.strictEqual(pfHostLockLine(["a private copy"]), "Box, because this project has a private copy. Host is one click away in New session.");
  assert.strictEqual(pfHostLockLine([]), "");
});

test("pfHostLock: the words, in the fixed order, from the view's own fields", () => {
  // Credentials never keep a project off Host: there they are its default.
  assert.deepStrictEqual(pfHostLock({ host_guardrail: ["token binding"] }), []);
  assert.deepStrictEqual(pfHostLock({ context_paths: ["/a"] }), ["folders it can read"]);
  assert.deepStrictEqual(pfHostLock({ egress_allow: ["a.example.com"] }), ["websites"]);
  assert.deepStrictEqual(pfHostLock({ egress_open: true }), ["websites"]);
  assert.deepStrictEqual(pfHostLock({ clone_of: "/r" }), ["a private copy"]);
  assert.deepStrictEqual(pfHostLock({ box_only: true }), ["box-only options"]);
  assert.deepStrictEqual(pfHostLock({ host_drops: ["HTTPS_PROXY setting"] }), ["box-only options"]);
  assert.deepStrictEqual(pfHostLock({ host_drops: ["context paths"] }), ["folders it can read"], "a drop of context paths is the folders word, not box-only options");
  assert.deepStrictEqual(
    pfHostLock({ box_only: true, clone_of: "/r", egress_open: true, context_paths: ["/a"], host_guardrail: ["AWS binding"] }),
    ["folders it can read", "websites", "a private copy", "box-only options"]);
});
