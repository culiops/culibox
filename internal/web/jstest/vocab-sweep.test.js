"use strict";
// #414 Task 15: the UI says project and template, never profile. Only the UI text changed: the schema, the API paths, the JSON field names,
// the Go identifiers and the AWS CLI's own "profile" stay. This reads every static/*.js (vendor/ and xterm/ are subfolders, not read)
// and the two HTML pages, collects what a person can read (JS string literals and template text, HTML text nodes and the title,
// aria-label, placeholder and alt attributes) and fails on any of it that says "profile" and is not in ALLOW below, with a reason.
// An ALLOW entry that matches nothing fails too, so the list cannot rot.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

const STATIC = path.join(__dirname, "..", "static");

// literals: the string literals and template-text parts of JS source, with comments and regex literals skipped.
function literals(src) {
  const out = [];
  const n = src.length;
  let i = 0, line = 1, prev = "", braceDepth = 0;
  const stack = []; // brace depth outside each open ${ ... }
  function template() {
    let buf = "";
    const l = line;
    while (i < n) {
      const c = src[i];
      if (c === "\\") { buf += src[i + 1] === "n" ? " " : src[i + 1]; if (src[i + 1] === "\n") line++; i += 2; continue; }
      if (c === "`") { i++; out.push({ line: l, text: buf }); prev = "`"; return; }
      if (c === "$" && src[i + 1] === "{") { i += 2; out.push({ line: l, text: buf }); stack.push(braceDepth); braceDepth = 0; prev = "{"; return; }
      if (c === "\n") line++;
      buf += c;
      i++;
    }
  }
  while (i < n) {
    const c = src[i];
    if (c === "\n") { line++; i++; continue; }
    if (/\s/.test(c)) { i++; continue; }
    if (c === "/" && src[i + 1] === "/") { while (i < n && src[i] !== "\n") i++; continue; }
    if (c === "/" && src[i + 1] === "*") {
      const e = src.indexOf("*/", i + 2);
      line += (src.slice(i, e + 2).match(/\n/g) || []).length;
      i = e + 2;
      continue;
    }
    if (c === '"' || c === "'") {
      let buf = "";
      const l = line;
      i++;
      while (i < n && src[i] !== c) {
        if (src[i] === "\\") { const d = src[i + 1]; buf += d === "n" ? " " : d; i += 2; continue; }
        buf += src[i++];
      }
      i++;
      out.push({ line: l, text: buf });
      prev = c;
      continue;
    }
    if (c === "`") { i++; template(); continue; }
    if (c === "{") { braceDepth++; prev = "{"; i++; continue; }
    if (c === "}") {
      i++;
      if (stack.length && braceDepth === 0) { braceDepth = stack.pop(); template(); continue; }
      braceDepth--;
      prev = "}";
      continue;
    }
    if (c === "/") {
      const isRe = prev === "" || /[(,=:[!&|?{};+\-*%<>~^]/.test(prev) || /^(return|typeof|case|in|of|else|do)$/.test(prev);
      if (isRe) {
        i++;
        let cls = false;
        while (i < n) {
          const d = src[i];
          if (d === "\\") { i += 2; continue; }
          if (d === "[") cls = true;
          else if (d === "]") cls = false;
          else if (d === "/" && !cls) break;
          i++;
        }
        i++;
        while (/[a-z]/.test(src[i] || "")) i++;
        prev = "r";
        continue;
      }
      prev = "/";
      i++;
      continue;
    }
    if (/[A-Za-z_$0-9]/.test(c)) {
      let j = i;
      while (j < n && /[A-Za-z_$0-9]/.test(src[j])) j++;
      prev = src.slice(i, j);
      i = j;
      continue;
    }
    prev = c;
    i++;
  }
  return out;
}

// htmlText: the readable text of an HTML page: text nodes (not <script>/<style>/comments) plus title, aria-label, placeholder and alt values.
function htmlText(html) {
  const out = [];
  const body = html.replace(/<!--[\s\S]*?-->/g, (m) => "\n".repeat((m.match(/\n/g) || []).length))
    .replace(/<(script|style)\b[\s\S]*?<\/\1>/gi, (m) => "\n".repeat((m.match(/\n/g) || []).length));
  const lineAt = (idx) => body.slice(0, idx).split("\n").length;
  for (const m of body.matchAll(/<[^>]*>/g)) {
    for (const a of m[0].matchAll(/\b(?:title|aria-label|placeholder|alt)="([^"]*)"/g)) out.push({ line: lineAt(m.index), text: a[1] });
  }
  for (const m of body.replace(/<[^>]*>/g, (t) => "\u0000".repeat(0) + "\u0001".repeat(t.length)).matchAll(/[^\u0001]+/g)) {
    const text = m[0].replace(/\s+/g, " ").trim();
    if (text) out.push({ line: lineAt(m.index), text });
  }
  return out;
}

// What a "profile" may still mean in the UI. [file, a substring of the literal, why]. A CuliBox profile is a project (or a template) on screen.
const WHY_API = "an API path or query key: the wire format keeps its name";
const WHY_FIELD = "the JSON field or an internal source tag, never shown";
const WHY_AWS = "the AWS CLI's own profile (the AWS config file), not a CuliBox profile";
const WHY_CMD = "a command line or placeholder the user pastes, naming the culibox CLI's profile argument or the AWS CLI's flag";
const ALLOW = [
  ["spawnform.js", "#dockers-seccomp-profile", "the anchor of Docker's own seccomp profile heading in docs/STORE.md: Docker's word, in a link"],
  ["accesstab.js", "/api/profiles/", WHY_API],
  ["analytics.js", /^profile$/, WHY_FIELD],
  ["analytics.js", "box \u00b7 {profile}", "the {profile} placeholder of the usage label template, filled from the row's profile field"],
  ["app.js", "/api/clone/tracked-shares?profile=", WHY_API],
  ["app.js", "/api/profiles", WHY_API],
  ["app.js", "&profile=", WHY_API],
  ["app.js", /^profile$/, WHY_FIELD + " (the New session folder's source tag)"],
  ["appsgithub.js", "/api/profiles/", WHY_API],
  ["camehome.js", "/api/profiles/", WHY_API],
  ["copydialog.js", "/api/profiles", WHY_API],
  ["credentials.js", "/api/profiles", WHY_API],
  ["credentials.js", "/api/credentials/aws/host-profiles", WHY_API],
  ["credentials.js", "/api/credentials/aws/sso-login?profile=", WHY_API],
  ["credentials.js", "aws sso login --profile ", WHY_AWS],
  ["credentials.js", "aws sts get-caller-identity --profile ", WHY_AWS],
  ["credentials.js", "aws configure sso --profile ", WHY_AWS],
  ["credentials.js", "<profile>", WHY_CMD],
  ["credentials.js", "Not an SSO profile", WHY_AWS],
  ["credentials.js", "SSO profile incomplete", WHY_AWS],
  ["credentials.js", "Profile not found", WHY_AWS],
  ["credentials.js", "the identity of AWS profile ", WHY_AWS],
  ["credentials.js", "source_profile in config.json", WHY_AWS],
  ["credentials.js", "Change profile", WHY_AWS],
  ["credentials.js", "This profile can't list roles", WHY_AWS],
  ["credentials.js", "No roles found for this profile", WHY_AWS],
  ["credentials.js", "never your profile", WHY_AWS],
  ["credentials.js", "The agent never gets these profiles", WHY_AWS],
  ["credentials.js", "Host profiles", WHY_AWS],
  ["credentials.js", "Tick a profile above", WHY_AWS],
  ["credentials.js", "Profiles on this host", WHY_AWS],
  ["credentials.js", "Reading the host's AWS profiles", WHY_AWS],
  ["credentials.js", "No profiles found in this host's AWS config file", WHY_AWS],
  ["credentials.js", "Could not read the host's AWS profiles", WHY_AWS],
  ["credentials.js", "Source profile", WHY_AWS],
  ["credentials.js", "A profile in the host's AWS config file", WHY_AWS],
  ["credentials.js", "There is no profile to look up roles with", WHY_AWS],
  ["credentials.js", "Choose a source profile first", WHY_AWS],
  ["credentials.js", "your host profile are not touched", WHY_AWS],
  ["credentials.js", "Nothing to check yet: tick a profile above", WHY_AWS],
  ["credentials.js", /^Profile$/, WHY_AWS + " (the AWS entry's detail row, labelled for its source_profile)"],
  ["desk.js", "&profile=", WHY_API],
  ["editmode.js", ".profile", "the .profile dotfile, a file name"],
  ["elevation.js", "SSO profile incomplete", WHY_AWS],
  ["elevation.js", "profile not in the AWS config", WHY_AWS],
  ["fsops.js", "/api/profiles/", WHY_API],
  ["handbackview.js", "/api/clone-review?profile=", WHY_API],
  ["handbackview.js", "/api/clone-review/changes?profile=", WHY_API],
  ["keephosts.js", "/api/profiles/", WHY_API],
  ["keptview.js", "/api/profiles/", WHY_API],
  ["mdsafe.js", "color-profile", "an SVG element name"],
  ["monacolang.js", ".profile", "the .profile dotfile, a file name"],
  ["pfv-apps.js", "/api/profiles/", WHY_API],
  ["pfv-cloud.js", "/api/profiles/", WHY_API],
  ["pfv-leftover.js", "/api/profiles/", WHY_API],
  ["pfv-new.js", "/api/profiles", WHY_API],
  ["profileedit.js", "unknown profile block", "a thrown developer error naming the code's own 'profile block' (an identifier), never shown"],
  ["profileform.js", "/api/profiles/", WHY_API],
  ["profilepage.js", "&profile=", WHY_API],
  ["profilepage.js", "/api/profiles/", WHY_API],
  ["profilepage.js", "profile block editor registered twice", "a thrown developer error naming the code's own 'profile block' (an identifier), never shown"],
  ["profileview.js", "Source profile", WHY_AWS],
  ["reviewviewer.js", "profile:", "a cache key built from the query's profile field"],
  ["reviewviewer.js", "profile=", WHY_API],
  ["spawnpanel.js", "/api/profiles/", WHY_API],
  ["spawnpreview.js", /^profile$/, WHY_FIELD + " (the New session folder's source tag)"],
  ["index.html", "login: source profile", "the base environment 'login' sources the user's shell profile (.profile), not a CuliBox profile"],
  ["unattmodel.js", /^profile$/, "the name of a step of the server's check (Step.name): the IAM Roles Anywhere profile, AWS's word; not shown"],
];

const files = fs.readdirSync(STATIC).filter((f) => f.endsWith(".js")).sort();
const pages = fs.readdirSync(STATIC).filter((f) => f.endsWith(".html")).sort();
const rx = /\bprofiles?\b/i;

function findings() {
  const out = [];
  for (const f of files) for (const l of literals(fs.readFileSync(path.join(STATIC, f), "utf8"))) if (rx.test(l.text)) out.push({ file: f, line: l.line, text: l.text });
  for (const f of pages) for (const l of htmlText(fs.readFileSync(path.join(STATIC, f), "utf8"))) if (rx.test(l.text)) out.push({ file: f, line: l.line, text: l.text });
  return out;
}
const hit = (sub, text) => (typeof sub === "string" ? text.includes(sub) : sub.test(text));
const allowed = (x) => ALLOW.some(([f, sub]) => f === x.file && hit(sub, x.text));

test("the extractor reads strings, template text and HTML text, and skips comments, regexes and scripts", () => {
  const got = literals("// a profile\nconst a = 'one profile'; /* two profile */ const r = /x'profile/; const t = `t ${ \"in\" + `deep profile` } tail`; const s = \"se\\\"q\";\n").map((l) => l.text);
  assert.deepEqual(got, ["one profile", "t ", "in", "deep profile", " tail", 'se"q']);
  const h = htmlText('<!-- profile --><p title="t profile">Hello <b>profile</b></p><script>var profile = "x profile";</script><input placeholder="p profile">');
  assert.deepEqual(h.map((x) => x.text), ["t profile", "p profile", "Hello", "profile"]);
  assert.ok(files.includes("app.js") && files.includes("profilepage.js") && pages.includes("index.html"), "the files are found");
  assert.ok(findings().length > 40, "the sweep sees the page's text");
});

test("no static file shows the word profile unless ALLOW says why", () => {
  const bad = findings().filter((x) => !allowed(x)).map((x) => x.file + ":" + x.line + "  " + x.text.replace(/\s+/g, " ").slice(0, 140));
  assert.deepEqual(bad, [], "these say profile; reword them to project or template, or add them to ALLOW with a reason:\n" + bad.join("\n"));
});

test("every ALLOW entry still matches something (no stale entries) and carries a reason", () => {
  const all = findings();
  const stale = ALLOW.filter(([f, sub, why]) => !why || !all.some((x) => x.file === f && hit(sub, x.text))).map(([f, sub]) => f + " " + sub);
  assert.deepEqual(stale, []);
});

// R10: the Host lock is "Never run on Host" wherever a person reads it, never "box only" or "never on Host". The literals below use
// "box only" in another sense ("inside the box only", "notes a box only reads", "a box only changed": the scripts a box edited but did not
// add, #420, and "box-only options": what a Host save would drop).
const BOX_ONLY_OK = [
  ["terminal-tab.js", "inside the box only"],
  ["vmfolders.js", "a box only reads"],
  ["profileform.js", "box-only options"],
  ["handbackmodel.js", "the box only changed"],
];
test("the Host lock reads Never run on Host: no static text says 'box only' or 'never on Host'", () => {
  const all = [];
  for (const f of files) for (const l of literals(fs.readFileSync(path.join(STATIC, f), "utf8"))) all.push({ file: f, line: l.line, text: l.text });
  for (const f of pages) for (const l of htmlText(fs.readFileSync(path.join(STATIC, f), "utf8"))) all.push({ file: f, line: l.line, text: l.text });
  const bad = all.filter((x) => /\bbox[ -]only\b|\bnever on host\b/i.test(x.text) && !BOX_ONLY_OK.some(([f, sub]) => f === x.file && x.text.includes(sub)));
  assert.deepEqual(bad.map((x) => x.file + ":" + x.line + "  " + x.text.slice(0, 100)), []);
  assert.ok(all.some((x) => x.file === "profilepage.js" && x.text === "Never run on Host"), "the nav chip says it");
  assert.ok(all.some((x) => x.file === "spawnpreview.js" && x.text === "Never run on Host"), "the New session list tag says it");
  for (const [f, sub] of BOX_ONLY_OK) assert.ok(all.some((x) => x.file === f && x.text.includes(sub)), f + " " + sub + " is stale");
});

test("the read-only bar's text in index.html is app.js's PF_LOCK_TEXT: Built-in template, Duplicate it", () => {
  const js = fs.readFileSync(path.join(STATIC, "app.js"), "utf8");
  const m = /const PF_LOCK_TEXT = "([^"]+)";/.exec(js);
  assert.ok(m, "PF_LOCK_TEXT is a plain string in app.js");
  assert.equal(m[1], "Built-in template — read only. Duplicate it to make one you own.");
  const html = fs.readFileSync(path.join(STATIC, "index.html"), "utf8");
  const bar = /<div class="lockbar" id="pf-lock" hidden>([^<]*)<\/div>/.exec(html);
  assert.ok(bar, "the #pf-lock bar");
  assert.equal(bar[1], m[1]);
});
