// The desktop session row's logo carries the row's state (#377, founder pick V2): colour = state, a 1.5px amber ring
// while waiting, a 2px foreground ring while the session is viewed elsewhere, a muted look while the list is stale.
// Read as text, like sidebar-ws.test.js. The tests pin the CASCADE, not only the rule text: every state rule must beat
// the base `.ak` rule (an id-level rule that would otherwise keep every logo muted), the stale rule must beat every
// colour rule, and every rule must sit at the top level of kit.css (shared by desktop and phone; no width media there).
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

const STATIC = path.join(__dirname, "..", "static");
const stripComments = (s) => s.replace(/\/\*[\s\S]*?\*\//g, "");
const css = stripComments(fs.readFileSync(path.join(STATIC, "kit.css"), "utf8"));
const SHARED = ""; // no at-rule around a shared rule (kit-scope.test.js: kit.css has no width media)

// parseRules: every style rule of `src` as { selector, decls: [[prop, value]], at, pos }, in file order. `at` is the chain of
// at-rules around the rule; a ";" or a brace inside quotes or parentheses belongs to the value (as in desktop-primitives.test.js).
function parseRules(src) {
  const rules = [];
  const stack = [];
  let buf = "";
  let paren = 0;
  let quote = null;
  const flush = () => {
    const d = buf.trim();
    buf = "";
    if (!d || !stack.length) return;
    const i = d.indexOf(":");
    if (i < 0) return;
    stack[stack.length - 1].decls.push([d.slice(0, i).trim().toLowerCase(), d.slice(i + 1).replace(/\s+/g, " ").trim()]);
  };
  for (const ch of src) {
    if (quote) { buf += ch; if (ch === quote) quote = null; continue; }
    if (ch === '"' || ch === "'") { quote = ch; buf += ch; continue; }
    if (ch === "(") paren++;
    else if (ch === ")") paren--;
    if (paren === 0 && ch === "{") {
      const at = stack.filter((r) => r.selector.startsWith("@")).map((r) => r.selector).join(" ");
      stack.push({ selector: buf.trim().replace(/\s+/g, " "), decls: [], at });
      buf = "";
    } else if (paren === 0 && ch === ";") {
      flush();
    } else if (paren === 0 && ch === "}") {
      flush();
      const done = stack.pop();
      if (done && !done.selector.startsWith("@")) { done.pos = rules.length; rules.push(done); }
    } else {
      buf += ch;
    }
  }
  return rules;
}

// parts: a selector list split on its top-level commas.
function parts(sel) {
  const out = [];
  let depth = 0;
  let cur = "";
  for (const ch of sel) {
    if (ch === "(" || ch === "[") depth++;
    else if (ch === ")" || ch === "]") depth--;
    if (ch === "," && depth === 0) { out.push(cur.trim()); cur = ""; } else cur += ch;
  }
  if (cur.trim()) out.push(cur.trim());
  return out;
}

// specificity: [ids, classes + attributes + pseudo-classes, types + pseudo-elements] of one complex selector. Enough for
// what the shared session rows use: :not()/:is()/:has() count as their argument, :where() as nothing.
function specificity(sel) {
  const s = [0, 0, 0];
  const add = (t) => { s[0] += t[0]; s[1] += t[1]; s[2] += t[2]; };
  let rest = sel.replace(/:(not|is|has|where)\(([^()]*)\)/g, (m, fn, arg) => {
    if (fn !== "where") add(parts(arg).map(specificity).sort((a, b) => b[0] - a[0] || b[1] - a[1] || b[2] - a[2])[0]);
    return " ";
  });
  rest = rest.replace(/\[[^\]]*\]/g, () => { s[1]++; return " "; });
  rest = rest.replace(/::[\w-]+/g, () => { s[2]++; return " "; });
  rest = rest.replace(/:[\w-]+/g, () => { s[1]++; return " "; });
  rest = rest.replace(/#[\w-]+/g, () => { s[0]++; return " "; });
  rest = rest.replace(/\.[\w-]+/g, () => { s[1]++; return " "; });
  rest = rest.replace(/(^|[\s>+~])([a-z][\w-]*)/gi, () => { s[2]++; return " "; });
  return s;
}
const cmp = (a, b) => a[0] - b[0] || a[1] - b[1] || a[2] - b[2];

// entries: one per selector of every rule's list, carrying the rule's declarations, specificity and file position.
const rules = parseRules(css);
const entries = rules.flatMap((r) => parts(r.selector).map((sel) => ({ sel, rule: r, spec: specificity(sel), pos: r.pos })));

function one(sel) {
  const hits = entries.filter((e) => e.sel === sel);
  assert.strictEqual(hits.length, 1, "exactly one rule for `" + sel + "`, found " + hits.length);
  assert.strictEqual(hits[0].rule.at, SHARED, "`" + sel + "` lives at the top level of kit.css");
  return hits[0];
}
const decl = (e, prop) => (e.rule.decls.find(([p]) => p === prop) || [])[1];

const BASE = "#sessions .drow .sname .ak";
const S = "#sessions .drow .sname ";
const COLOUR = [S + ".ak-working", S + ".ak-claude.ak-working", S + ".ak-waiting", S + ".ak-crashed"];
const STALE = "#sessions.sess-stale .drow .sname .ak.ak";
const ALL = [
  ...COLOUR, S + ".ak-waiting::after", S + ".ak-watching", S + ".ak-watching::before",
  S + ".ak-waiting.ak-watching::before", STALE, STALE + "::after",
];

test("specificity helper: counts ids, classes, pseudo-classes and pseudo-elements", () => {
  assert.deepStrictEqual(specificity("#sessions .drow .sname .ak"), [1, 3, 0]);
  assert.deepStrictEqual(specificity("#sessions.sess-stale .drow .sname .ak.ak::after"), [1, 5, 1]);
  assert.deepStrictEqual(specificity("#sessions .drow:not(.nested):has(.ak) .sub"), [1, 4, 0]);
  assert.deepStrictEqual(specificity("a > li:hover"), [0, 1, 2]);
});

test("the base logo rule stays muted (idle, ended, reconnecting and unknown keep today's look)", () => {
  assert.strictEqual(decl(one(BASE), "color"), "var(--muted)");
});

test("working: text colour, and the brand colour for a Claude session", () => {
  assert.strictEqual(decl(one(S + ".ak-working"), "color"), "var(--fg)");
  assert.strictEqual(decl(one(S + ".ak-claude.ak-working"), "color"), "var(--agent-brand)");
});

test("waiting: amber logo and a 1.5px amber pseudo-element ring that takes no room", () => {
  const w = one(S + ".ak-waiting");
  assert.strictEqual(decl(w, "color"), "var(--warn-fg)");
  assert.strictEqual(decl(w, "position"), "relative");
  const ring = one(S + ".ak-waiting::after");
  assert.strictEqual(decl(ring, "content"), '""');
  assert.strictEqual(decl(ring, "position"), "absolute");
  assert.strictEqual(decl(ring, "inset"), "-3px");
  assert.strictEqual(decl(ring, "border"), "1.5px solid var(--warn-fg)");
  assert.strictEqual(decl(ring, "border-radius"), "50%");
  assert.strictEqual(decl(ring, "pointer-events"), "none");
});

test("crashed: danger colour", () => {
  assert.strictEqual(decl(one(S + ".ak-crashed"), "color"), "var(--danger)");
});

test("viewed elsewhere: a 2px foreground ring, moved out to -4px (clear of the name) when the amber ring is there too", () => {
  assert.strictEqual(decl(one(S + ".ak-watching"), "position"), "relative");
  const ring = one(S + ".ak-watching::before");
  assert.strictEqual(decl(ring, "content"), '""');
  assert.strictEqual(decl(ring, "position"), "absolute");
  assert.strictEqual(decl(ring, "inset"), "-3px");
  assert.strictEqual(decl(ring, "border"), "2px solid var(--fg)");
  assert.strictEqual(decl(ring, "border-radius"), "50%");
  assert.strictEqual(decl(ring, "pointer-events"), "none");
  const both = one(S + ".ak-waiting.ak-watching::before");
  assert.strictEqual(decl(both, "inset"), "-4px");
  assert.strictEqual(decl(both, "border"), "1.5px solid var(--fg)");
  // Same property, same pseudo-element as the plain ring: only the later and heavier rule moves it.
  assert.ok(cmp(both.spec, ring.spec) > 0 && both.pos > ring.pos);
});

test("stale list: muted logo, no amber ring, the viewer's ring kept", () => {
  assert.strictEqual(decl(one(STALE), "color"), "var(--muted)");
  assert.strictEqual(decl(one(STALE + "::after"), "display"), "none");
  assert.ok(!entries.some((e) => /sess-stale.*\.ak.*::before/.test(e.sel)), "no stale rule hides the viewer's ring (::before)");
});

test("the cascade: every state rule beats the base rule, the stale rules beat every colour and ring rule", () => {
  const base = one(BASE);
  for (const sel of COLOUR) {
    const e = one(sel);
    // Equal specificity is a win only by coming later: the state rules are written after the base rule for that.
    assert.ok(cmp(e.spec, base.spec) >= 0, sel + " " + e.spec + " must not be weaker than the base .ak rule " + base.spec);
    assert.ok(e.pos > base.pos, sel + " comes after the base .ak rule");
  }
  const stale = one(STALE);
  for (const sel of COLOUR) {
    const e = one(sel);
    assert.ok(cmp(stale.spec, e.spec) > 0, "the stale rule " + stale.spec + " must out-specify " + sel + " " + e.spec);
    assert.ok(stale.pos > e.pos, "the stale rule comes after " + sel);
  }
  const ring = one(S + ".ak-waiting::after");
  const hide = one(STALE + "::after");
  assert.ok(cmp(hide.spec, ring.spec) > 0 && hide.pos > ring.pos, "the stale rule hides the amber ring");
});

test("every new rule sits at the top level of kit.css, with no outline, no hex and no layout change", () => {
  assert.doesNotMatch(css, /@media[^{]*\b(min|max)-width/, "no width media in the shared kit");
  for (const sel of ALL) {
    const e = one(sel);
    for (const [p, v] of e.rule.decls) {
      assert.notStrictEqual(p, "outline", sel + " draws no outline (Safari 16)");
      assert.doesNotMatch(v, /#[0-9a-f]{3,8}\b/i, sel + " holds no hex");
      assert.doesNotMatch(v, /color-mix\(/, sel + " uses no color-mix (Safari 16)");
      if (/^(width|height|margin|padding|gap|flex)/.test(p)) assert.fail(sel + " sets " + p + ": no layout shift");
    }
  }
  // The base rule itself is untouched by this change: still no width, margin or padding.
  for (const [p] of one(BASE).rule.decls) assert.ok(!/^(width|margin|padding)/.test(p), "base .ak rule sets " + p);
});

test("mobile never sees the token", () => {
  assert.ok(!fs.readFileSync(path.join(STATIC, "tokens.css"), "utf8").includes("--agent-brand"));
});
