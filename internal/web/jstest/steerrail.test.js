// The two rails' pure layer. This half is the icon rail's item list: what a
// 52px column of 40×40 buttons contains, in order, with an accessible name on
// every one of them. The design gives only the sidebar toggle a title; a button
// a screen reader cannot name is not a button anyone can use.
const test = require("node:test");
const assert = require("node:assert");
const { railItems, railMeta, startedText, ctxFill, ctxEmptyNote, ctxUsedText, awsStatsRows, egressRow, policyRow, dropLabel, toastDropsSuffix, dropsRow, hostOwnLoginRow, lockedRow, guardRow, cloneParts, cloneLevel, cloneRow, toastCloneSuffix, kvRow } = require("../static/steerrail.js");
// steerrail.js is a browser script: withCommas is usage.js's global there.
globalThis.withCommas = require("../static/usage.js").withCommas;
// The real tierBadge, not a hand-written stand-in: the point of the change these
// tests cover is that the rail consumes tier.js's verdict rather than deriving a
// second one, so a fixture that agreed with the rail but not with tier.js would
// pass while the two surfaces disagreed on screen.
const { tierBadge } = require("../static/tier.js");

// startedText prepends a clock read in the machine's own local time (same as
// the rest of the app), so the expected clock half is computed the same way
// here rather than hard-coded — that keeps the test passing under any TZ.
function hhmm(iso) {
  const d = new Date(Date.parse(iso));
  return String(d.getHours()).padStart(2, "0") + ":" + String(d.getMinutes()).padStart(2, "0");
}

test("the toggle leads and the add trails, even with no sessions", () => {
  const items = railItems([], {});
  assert.deepStrictEqual(items.map((i) => i.kind), ["toggle", "new"]);
  assert.strictEqual(items[0].label, "Show sidebar (Ctrl+Shift+B)");
  assert.strictEqual(items[1].label, "New session");
});

// F57: the way back to the sidebar is the frame's ghost "»", named with the real chord.
test("the toggle is the » glyph and names the chord of this platform", () => {
  assert.strictEqual(railItems([], {})[0].glyph, "\u00bb");
  assert.strictEqual(railItems([], { mac: false })[0].label, "Show sidebar (Ctrl+Shift+B)");
  assert.strictEqual(railItems([], { mac: true })[0].label, "Show sidebar (\u21e7\u2318B)");
});

test("one item per session, in the list's own order", () => {
  const items = railItems(
    [{ id: "a", name: "review", activity: "working" }, { id: "b", name: "drain", activity: "done" }], {});
  assert.deepStrictEqual(items.map((i) => i.kind), ["toggle", "session", "session", "new"]);
  assert.deepStrictEqual(items.slice(1, 3).map((i) => i.id), ["a", "b"]);
});

test("a waiting session is alert; the focused one is on; both at once is legal", () => {
  const [, w] = railItems([{ id: "a", name: "n", activity: "waiting" }], { focusedId: "a" });
  assert.strictEqual(w.alert, true);
  assert.strictEqual(w.on, true);
  const [, q] = railItems([{ id: "a", name: "n", activity: "working" }], { focusedId: "b" });
  assert.strictEqual(q.alert, false);
  assert.strictEqual(q.on, false);
});

test("an expired AWS sign-in is alert even while the agent is working", () => {
  const [, s] = railItems([{ id: "a", name: "n", activity: "working", need: "sso" }], {});
  assert.strictEqual(s.alert, true);
  assert.match(s.label, /waiting for you/);
  assert.strictEqual(s.name, "n", "the tab title never carries the suffix");
});

test("alert follows the activity, never the focus", () => {
  const [, s] = railItems([{ id: "a", name: "n", activity: "working" }], { focusedId: "a" });
  assert.strictEqual(s.on, true);
  assert.strictEqual(s.alert, false);
});

test("every item carries a non-empty label", () => {
  const items = railItems([{ id: "a", name: "", activity: "waiting" }, { id: "b" }], { focusedId: "" });
  for (const i of items) assert.ok(i.label.length > 0, i.kind + " has no label");
});

test("an unnamed session falls back to its id, and a waiting one says so", () => {
  const [, a, b] = railItems([{ id: "abc123", activity: "waiting" }, { id: "d", name: "drain" }], {});
  assert.strictEqual(a.label, "abc123 — waiting for you");
  assert.strictEqual(b.label, "drain");
});

test("a waiting session's name stays undecorated even though its label carries the suffix", () => {
  const [, a] = railItems([{ id: "abc123", name: "review", activity: "waiting" }], {});
  assert.strictEqual(a.name, "review");
  assert.strictEqual(a.label, "review — waiting for you");
});

test("a rail entry carries the session name as its hover title", () => {
  const [, a, b] = railItems([{ id: "abc123", name: "review", activity: "waiting" }, { id: "d" }], {});
  assert.strictEqual(a.title, "review");
  assert.strictEqual(b.title, "d", "an unnamed session titles by id");
});

// F21-B (#172): a finished turn is neutral on the rail too: no amber dot, and the
// hover says whose turn it is. The session's name never carries the suffix.
test("a finished turn is not an alert: its dot is neutral and it says it is your turn", () => {
  const [, t] = railItems([{ id: "a", name: "review", activity: "waiting", need: "turn", attention: "done" }], {});
  assert.strictEqual(t.attention, "done");
  assert.strictEqual(t.alert, false);
  assert.strictEqual(t.title, "review \u00b7 your turn");
  assert.strictEqual(t.label, "review \u2014 your turn");
  assert.strictEqual(t.name, "review", "the tab title never carries the suffix");
  const [, u] = railItems([{ id: "a", name: "review", activity: "waiting", need: "turn" }], {});
  assert.strictEqual(u.attention, "done", "derived when the server sends no field");
});

test("a blocked session is an alert with attention block; a working one has neither", () => {
  const [, a, w] = railItems([{ id: "a", name: "n", activity: "waiting", need: "ask", attention: "block" }, { id: "b", name: "m", activity: "working" }], {});
  assert.strictEqual(a.attention, "block");
  assert.strictEqual(a.alert, true);
  assert.strictEqual(a.title, "n");
  assert.strictEqual(w.attention, "");
  assert.strictEqual(w.alert, false);
});

test("an exited session's stale sign-in need is no alert on the rail", () => {
  const [, s] = railItems([{ id: "a", name: "n", exited: true, activity: "done", need: "sso" }], {});
  assert.strictEqual(s.attention, "");
  assert.strictEqual(s.alert, false);
});

test("an entry is elevated only while a write window is open, on the record or a connection", () => {
  const now = Date.parse("2026-10-27T10:00:00Z");
  const live = "2026-10-27T10:30:00Z", gone = "2026-10-27T09:00:00Z";
  const items = railItems([
    { id: "a", name: "a", activity: "working", aws: { elevated_until: live } },
    { id: "b", name: "b", activity: "working", aws_connections: [{ name: "x", elevated_until: live }] },
    { id: "c", name: "c", activity: "working", aws: { elevated_until: gone } },
    { id: "d", name: "d", activity: "working" },
  ], { nowMs: now });
  assert.deepStrictEqual(items.slice(1, 5).map((i) => i.elevated), [true, true, false, false]);
  assert.strictEqual(items[0].elevated, false, "the toggle is never elevated");
});

test("an absent list is empty, never a throw", () => {
  assert.deepStrictEqual(railItems(null, null).map((i) => i.kind), ["toggle", "new"]);
});

// The steer rail's own half: the panel beside ONE session. Every assertion here
// is about a field the daemon really returns — the rail invents nothing, and a
// row it cannot fill is a row it does not draw.

test("the rail shows a row only for a field that has a value", () => {
  const s = { id: "a", name: "review", activity: "working", runtime: "box", created: "2026-09-05T10:00:00Z" };
  const m = railMeta(s, { model: "opus-5", effort: "high" }, "~/culiops-agent-box",
    Date.parse("2026-09-05T13:12:00Z"), tierBadge(s, "runc"));
  assert.deepStrictEqual(m.rows, [
    { k: "model", v: "opus-5" },
    { k: "effort", v: "high" },
    { k: "cwd", v: "~/culiops-agent-box" },
    { k: "started", v: hhmm("2026-09-05T10:00:00Z") + " · 3h 12m ago" },
  ]);
  // A contained session takes .bdg.box, matching tierBadge's neutral tone —
  // the host colour is reserved for the tier that has none.
  assert.strictEqual(m.tier.label, "box");
  assert.strictEqual(m.tier.cls, "bdg box");
  assert.match(m.tier.title, /Contained \(runc\)/);
  assert.strictEqual(m.name, "review");
});

test("no usage, no cwd, no created — the rail renders no rows, and invents none", () => {
  const m = railMeta({ id: "a", activity: "done" }, null, "", 0, null);
  assert.deepStrictEqual(m.rows, []);
  assert.strictEqual(m.name, "a");
  assert.strictEqual(m.tier, null); // no badge from the caller, no badge drawn
});

test("an uncontained session is drawn in tier.js's words, at tier.js's severity", () => {
  const s = { id: "a", runtime: "host" };
  const t = railMeta(s, null, "", 0, tierBadge(s, "runc")).tier;
  assert.strictEqual(t.label, "host");
  assert.strictEqual(t.cls, "bdg host"); // danger tone reads as the canvas's warn-coloured host chip
  assert.match(t.title, /NOT contained/);
});

test("an unknown or absent runtime reads as host, never as no tier at all", () => {
  // The fail-loud fallback. A rail that draws nothing here would tell the
  // operator there is nothing to worry about, on the surface they steer from,
  // while the sidebar shouts danger about the same session.
  for (const s of [{ id: "a" }, { id: "b", runtime: "" }, { id: "c", runtime: "mystery" }]) {
    const t = railMeta(s, null, "", 0, tierBadge(s, "runc")).tier;
    assert.strictEqual(t.label, "host", JSON.stringify(s));
    assert.strictEqual(t.cls, "bdg host", JSON.stringify(s));
  }
});

test("an exited session shows no tier row: a dead session's containment is not actionable", () => {
  const s = { id: "a", runtime: "host", exited: true };
  assert.strictEqual(tierBadge(s, "runc"), null); // tier.js's decision...
  assert.strictEqual(railMeta(s, null, "", 0, tierBadge(s, "runc")).tier, null); // ...carried through
});

test("an absent session is null, never a throw", () => {
  assert.strictEqual(railMeta(null, null, "", 0, null), null);
});

test("started is relative, and degrades rather than lying", () => {
  const created = "2026-09-05T10:00:00Z";
  const t0 = Date.parse(created);
  const clock = hhmm(created);
  assert.strictEqual(startedText(created, t0 + 30_000), clock + " · just now");
  assert.strictEqual(startedText(created, t0 + 9 * 60_000), clock + " · 9m ago");
  assert.strictEqual(startedText(created, t0 + 3 * 3600_000 + 12 * 60_000), clock + " · 3h 12m ago");
  assert.strictEqual(startedText(created, t0 + 2 * 86400_000 + 4 * 3600_000), clock + " · 2d 4h ago");
  assert.strictEqual(startedText(created, t0 - 5000), clock + " · just now"); // clock skew is not "-1m ago"
  assert.strictEqual(startedText("", t0), "");
  assert.strictEqual(startedText("not a date", t0), "");
});

test("started leads with a zero-padded HH:MM clock, joined by ·", () => {
  // A separate, format-focused assertion (independent of the relative-time
  // fixture above): the clock half is always two digits each side of the
  // colon, even for a single-digit hour/minute.
  const created = "2026-09-05T00:05:00Z";
  const text = startedText(created, Date.parse(created) + 60_000);
  const [clockPart, relPart] = text.split(" · ");
  assert.match(clockPart, /^\d{2}:\d{2}$/);
  assert.strictEqual(clockPart, hhmm(created));
  assert.strictEqual(relPart, "1m ago");
});

test("the context bar prefers the server's percentage to its own arithmetic", () => {
  // usage.go omits pct when the max is unknown or already exceeded, so a
  // present pct is the server's verdict and must win over a local division.
  assert.deepStrictEqual(ctxFill({ contextTokens: 134982, contextMax: 200000, pct: 67 }),
    { pct: 67, width: "67%", used: 134982, max: 200000 });
});

test("with no percentage it computes one, and clamps it", () => {
  assert.strictEqual(ctxFill({ contextTokens: 100000, contextMax: 200000 }).pct, 50);
  assert.strictEqual(ctxFill({ contextTokens: 300000, contextMax: 200000 }).pct, 100);
  assert.strictEqual(ctxFill({ contextTokens: 5000, contextMax: 0 }).pct, null);
  assert.strictEqual(ctxFill({}).pct, null);
  assert.strictEqual(ctxFill(null).pct, null);
});

test("a null percentage draws no fill rather than a zero-width one", () => {
  assert.strictEqual(ctxFill(null).width, "0%");
});

test("the empty context note: compacted with no size reported is not 'no usage yet'", () => {
  assert.strictEqual(ctxEmptyNote({ claude: true }, null), "No transcript usage reported yet.");
  assert.strictEqual(ctxEmptyNote({ claude: true }, { postCompact: true, contextTokens: 0 }), "Compacted; size not reported.");
  // tokens but no pct: the model is not in the window table, so no bar is drawn.
  assert.strictEqual(ctxEmptyNote({ claude: true }, { contextTokens: 25340, postCompact: true }), "Window size unknown for this model.");
  assert.strictEqual(ctxEmptyNote({ claude: true }, { contextTokens: 5000, model: "claude-opus-4-6" }), "Window size unknown for this model.");
  assert.strictEqual(ctxEmptyNote({ claude: false }, null), "Not a Claude session \u2014 no context to report.");
});

test("the 'used' row says so when the count is the size right after a compaction", () => {
  assert.strictEqual(ctxUsedText(ctxFill({ contextTokens: 25340, contextMax: 1000000, pct: 3, postCompact: true }), { postCompact: true }),
    "25,340 / 1,000,000 (after compact)");
  assert.strictEqual(ctxUsedText(ctxFill({ contextTokens: 25340, contextMax: 1000000, pct: 3 }), {}), "25,340 / 1,000,000");
  assert.strictEqual(ctxUsedText(ctxFill({ contextTokens: 25340 }), null), "25,340");
});

test("railMeta appends the caller's extra rows after its own", () => {
  const s = { id: "a", activity: "done", created: "2026-09-05T10:00:00Z" };
  const m = railMeta(s, { model: "opus-5" }, "", Date.parse("2026-09-05T10:00:30Z"), null,
    [{ k: "aws", v: "sandbox · 123456789012" }, null]);
  assert.deepStrictEqual(m.rows.map((r) => r.k), ["model", "started", "aws"]);
  assert.deepStrictEqual(railMeta(s, null, "", 0, null, null).rows.map((r) => r.k), ["started"]);
});

test("awsStatsRows: never before the first mint, the zero time is not year 1", () => {
  assert.deepStrictEqual(awsStatsRows(null, 0), []);
  assert.deepStrictEqual(awsStatsRows({ stats: { mints: 0, last_mint: "0001-01-01T00:00:00Z" } }, Date.now()),
    [{ k: "minted", v: "0 mints · last mint never" }]);
  const now = Date.parse("2026-10-16T12:10:00Z");
  const rows = awsStatsRows({ stats: { mints: 1, last_mint: "2026-10-16T12:05:00Z" } }, now);
  assert.strictEqual(rows.length, 1);
  assert.strictEqual(rows[0].v, "1 mint · last mint " + startedText("2026-10-16T12:05:00Z", now));
});

test("awsStatsRows: last error is its own wrapping row, verbatim", () => {
  const err = "aws sso login --profile sandbox-admin (session expired)";
  const rows = awsStatsRows({ stats: { mints: 3, last_mint: "0001-01-01T00:00:00Z", last_error: err } }, 0);
  assert.deepStrictEqual(rows[1], { k: "error", v: err, wrap: true });
  assert.strictEqual(awsStatsRows({ stats: { mints: 3, last_mint: "0001-01-01T00:00:00Z", last_error: "" } }, 0).length, 1);
});

test("egressRow: absent without the egress object; listed websites only and the denied count otherwise (spec §6 words)", () => {
  assert.strictEqual(egressRow(null), null);
  assert.strictEqual(egressRow({ stats: {} }), null);
  assert.deepStrictEqual(egressRow({ egress: { mode: "allowlist", denied: 0 } }), { k: "egress", v: "listed websites only \u00b7 0 denied since start", wrap: true });
  assert.deepStrictEqual(egressRow({ egress: { mode: "allowlist", denied: 3 } }), { k: "egress", v: "listed websites only \u00b7 3 denied since start", wrap: true });
});

test("egressRow: a missing or non-numeric denied count reads as zero, never NaN", () => {
  assert.strictEqual(egressRow({ egress: { mode: "allowlist" } }).v, "listed websites only \u00b7 0 denied since start");
  assert.strictEqual(egressRow({ egress: { mode: "allowlist", denied: "x" } }).v, "listed websites only \u00b7 0 denied since start");
});

test("egressRow: open mode says any public website and counts denials; anything else stays listed websites only", () => {
  assert.strictEqual(egressRow({ egress: { mode: "open", denied: 2 } }).v, "any public website \u00b7 2 denied since start");
  assert.strictEqual(egressRow({ egress: { mode: "open", denied: "x" } }).v, "any public website \u00b7 0 denied since start");
  assert.strictEqual(egressRow({ egress: { mode: "allowlist", denied: 2 } }).v, "listed websites only \u00b7 2 denied since start");
  assert.strictEqual(egressRow({ egress: { denied: 1 } }).v, "listed websites only \u00b7 1 denied since start");
});

test("egressRow: the polled session's mode wins over the cached one, which is only as fresh as the last focus (#95)", () => {
  assert.strictEqual(egressRow({ egress: { mode: "allowlist", denied: 1 } }, "open").v, "any public website \u00b7 1 denied since start");
  assert.strictEqual(egressRow({ egress: { mode: "open", denied: 1 } }, "allowlist").v, "listed websites only \u00b7 1 denied since start");
  assert.strictEqual(egressRow({ egress: { mode: "open", denied: 1 } }, "").v, "any public website \u00b7 1 denied since start");
  assert.strictEqual(egressRow(null, "open"), null);
});

// egress_change (#95): a profile edit reached the running session.
test("policyRow: absent without egress_change", () => {
  assert.strictEqual(policyRow(null), null);
  assert.strictEqual(policyRow({}), null);
});

test("policyRow: a widening says what was added, that it applies now, and is a warning", () => {
  const at = "2026-11-24T09:05:00Z";
  const r = policyRow({ egress_change: { at, added: ["pypi.org", "files.pythonhosted.org"], open: false } });
  assert.strictEqual(r.k, "policy");
  assert.strictEqual(r.v, "changed " + hhmm(at) + " \u00b7 added pypi.org, files.pythonhosted.org \u00b7 applies now");
  assert.strictEqual(r.chip, "v warn");
  assert.strictEqual(r.wrap, true);
  assert.ok(r.title.includes("next connection"));
  const o = policyRow({ egress_change: { at, open: true, open_changed: true } });
  assert.strictEqual(o.v, "changed " + hhmm(at) + " \u00b7 now open to any public host on 443 \u00b7 applies now");
  assert.strictEqual(o.chip, "v warn");
});

test("policyRow: a narrowing names what was removed and the tunnels it closed, without a warning", () => {
  const at = "2026-11-24T09:05:00Z";
  const r = policyRow({ egress_change: { at, removed: ["pypi.org"], open: false, open_changed: true, closed: 2 } });
  assert.strictEqual(r.v, "changed " + hhmm(at) + " \u00b7 removed pypi.org \u00b7 no longer open \u00b7 2 tunnels closed \u00b7 applies now");
  assert.strictEqual(r.chip, undefined);
  assert.ok(policyRow({ egress_change: { at, removed: ["a.example"], closed: 1 } }).v.includes("1 tunnel closed"));
});

test("policyRow: a hold says what the box holds back and why", () => {
  const r = policyRow({ egress_change: { open: false, held: ["pypi.org"], held_open: true, reason: "shared_box" } });
  assert.strictEqual(r.v, "held back: pypi.org, open \u2014 another project shares this box; applies when its sessions end, or on a new session");
  assert.strictEqual(r.chip, undefined);
  const g = policyRow({ egress_change: { at: "2026-11-24T09:05:00Z", removed: ["pypi.org"], open: false, reason: "profile_gone" } });
  assert.ok(g.v.endsWith("project removed or no longer boxed: only the binding's own hosts apply"), g.v);
});

// #485: a Host session has no box that left things out, and its Library entries read in New session's words.
test("a Host session's Library entries in the toast and the rail", () => {
  const d = (kind, name, code, reason) => ({ kind, name, entry: name, code, reason: reason || "" });
  const drops = [d("mcp", "grafana", "needs_box"), d("plugin", "deploy", "needs_box"), d("skill", "a", "acts_alone", "hooks"), d("skill", "b", "copy_changed")];
  assert.strictEqual(toastDropsSuffix(drops, "host"), " \u00b7 not loaded 2: a, b");
  assert.strictEqual(toastDropsSuffix(drops.slice(0, 2), "host"), "");
  assert.strictEqual(toastDropsSuffix(drops.slice(2, 3), "box"), " \u00b7 box left out 1: a");
  const own = { kind: "mcp", name: "jira", reason: "command jira was not found on this session's PATH" };
  assert.deepStrictEqual(dropsRow({ id: "s1", runtime: "host", bundle_drops: [own, ...drops] }), { k: "left out", wrap: true, v:
    "jira \u2014 command jira was not found on this session's PATH; " +
    "a \u2014 it can run commands without the agent deciding to (hooks). Start in a box to use it; " +
    "b \u2014 its stored copy changed. Remove it and add it again; Box sessions only: grafana, deploy" });
});

// bundle_drops: what the config bundle left out of a box. The toast is a glance,
// so it names at most three; the rail has room, so it names all of them but
// groups by reason rather than repeating one long reason per key.
const drop = (kind, name, reason) => ({ kind, name, reason });

test("dropLabel: a whole-kind drop (name *) is named by its kind, anything else by its name", () => {
  assert.strictEqual(dropLabel(drop("settings", "*", "r")), "settings");
  assert.strictEqual(dropLabel(drop("mcp", "playwright", "r")), "playwright");
});

test("toastDropsSuffix: empty for no drops; names at most three, then an ellipsis", () => {
  assert.strictEqual(toastDropsSuffix([]), "");
  assert.strictEqual(toastDropsSuffix(undefined), "");
  const d = (n) => drop("skill", n, "r");
  assert.strictEqual(toastDropsSuffix([d("a"), d("b"), d("c")]), " \u00b7 box left out 3: a, b, c");
  assert.strictEqual(toastDropsSuffix([d("a"), d("b"), d("c"), d("d"), d("e")]), " \u00b7 box left out 5: a, b, c, \u2026");
  assert.strictEqual(toastDropsSuffix([drop("settings", "*", "r")]), " \u00b7 box left out 1: settings");
});

test("dropsRow: null without drops; otherwise one wrapping row grouped by kind and reason in first-seen order", () => {
  assert.strictEqual(dropsRow({}), null);
  assert.strictEqual(dropsRow({ bundle_drops: [] }), null);
  const row = dropsRow({ bundle_drops: [
    drop("settings", "hooks", "r1"), drop("mcp", "playwright", "replaced by the image's playwright"),
    drop("settings", "env", "r1"), drop("settings", "permissions", "r1"),
  ] });
  assert.deepStrictEqual(row, { k: "left out", v: "hooks, env, permissions \u2014 r1; playwright \u2014 replaced by the image's playwright", wrap: true });
  // The same reason under two kinds is two groups: the kind is part of the key.
  const two = dropsRow({ bundle_drops: [drop("skill", "a", "r"), drop("mcp", "b", "r")] });
  assert.strictEqual(two.v, "a \u2014 r; b \u2014 r");
});

test("dropsRow(s, {skipCoded}): leaves out the mcp rows that carry a reason code, keeps the others; dropsRow(s) is unchanged (#409)", () => {
  const coded = { kind: "mcp", name: "kb", reason: "r1", host: "mcp.example-kb.com", code: "not_allowed", allowable: true };
  const stdio = drop("mcp", "local-stdio", "command x does not exist inside the box image");
  const s = { bundle_drops: [coded, stdio, { kind: "settings", name: "env", reason: "r2", code: "x" }] };
  assert.strictEqual(dropsRow(s, { skipCoded: true }).v, "local-stdio \u2014 command x does not exist inside the box image; env \u2014 r2", "only kind mcp with a code is skipped");
  assert.strictEqual(dropsRow(s).v, "kb \u2014 mcp.example-kb.com is not allowed; local-stdio \u2014 command x does not exist inside the box image; env \u2014 r2");
  assert.strictEqual(dropsRow({ bundle_drops: [coded] }, { skipCoded: true }), null, "nothing left after the skip: no row");
  assert.strictEqual(dropsRow({ bundle_drops: [coded] }, {}).v, "kb \u2014 mcp.example-kb.com is not allowed");
});

// #424: a left-out MCP server's line is the Access tab's own words (accessmodel.js mcpLineText), and the row ends with a link to that tab.
test("dropsRow: each coded mcp line reads as mcpLineText does, and the row carries the Open Access link with the session id (#424)", () => {
  const { mcpLineText } = require("../static/accessmodel.js");
  const mk = (code, extra) => Object.assign({ kind: "mcp", name: "kb", reason: "old reason words", host: "mcp.example-kb.com", code }, extra);
  const drops = [mk("not_allowed"), mk("http", { name: "web" }), mk("port", { name: "p", port: 8443 }), mk("local", { name: "loc", host: "10.0.0.1" }), mk("bad_url", { name: "bad" }), mk("brand_new", { name: "nw", reason: "a newer server's words" })];
  const row = dropsRow({ id: "s1", bundle_drops: drops });
  assert.strictEqual(row.v, drops.map((d) => mcpLineText({ name: d.name, host: d.host, port: Number(d.port) || 0, code: d.code, reason: d.code === "brand_new" ? d.reason : "" }, false)).join("; "));
  assert.ok(/nw \u2014 a newer server's words$/.test(row.v), "a code this page does not know says the server's words");
  assert.ok(!/old reason words/.test(row.v), "the drop's own reason is not the words");
  assert.deepStrictEqual(row.home, { label: "Open Access", state: "mcp", ctx: { sid: "s1" } });
  assert.strictEqual(row.k, "left out");
  assert.strictEqual(row.wrap, true);
});

test("dropsRow: a host the session's project lists since it began reads allowed now, as on the Access tab (#424)", () => {
  const coded = { kind: "mcp", name: "kb", reason: "r", host: "mcp.example-kb.com", code: "not_allowed" };
  const keep = globalThis.profiles;
  globalThis.profiles = [{ name: "other", egress_allow: [] }, { name: "work", egress_allow: ["*.example-kb.com"] }];
  try {
    assert.strictEqual(dropsRow({ id: "s1", agent: "work", bundle_drops: [coded] }).v, "kb \u2014 mcp.example-kb.com is allowed now; back in the next session");
    assert.strictEqual(dropsRow({ id: "s1", agent: "other", bundle_drops: [coded] }).v, "kb \u2014 mcp.example-kb.com is not allowed");
    assert.strictEqual(dropsRow({ id: "s1", agent: "gone", bundle_drops: [coded] }).v, "kb \u2014 mcp.example-kb.com is not allowed", "a deleted project");
  } finally { if (keep === undefined) delete globalThis.profiles; else globalThis.profiles = keep; }
});

test("dropsRow: drops that are not coded mcp lines keep today's row and get no link (#424)", () => {
  const s = { id: "s1", bundle_drops: [drop("settings", "hooks", "r1"), drop("mcp", "stdio", "command x does not exist inside the box image"), drop("skill", "a", "r2")] };
  assert.deepStrictEqual(dropsRow(s), { k: "left out", v: "hooks \u2014 r1; stdio \u2014 command x does not exist inside the box image; a \u2014 r2", wrap: true });
  const coded = { kind: "mcp", name: "kb", reason: "r", host: "h.example.com", code: "http" };
  assert.strictEqual(dropsRow({ id: "s1", bundle_drops: [coded, drop("skill", "a", "r2")] }, { skipCoded: true }).home, undefined, "the Access tab draws its own lines and needs no link to itself");
  assert.strictEqual(dropsRow({ id: "s1", bundle_drops: [coded, drop("skill", "a", "r2")] }).home.ctx.sid, "s1");
});

test("kvRow with a home: the value ends with the safety-home button for that state; a host name with markup stays text (#424)", () => {
  const { Node, Text } = require("./fakedom.js");
  const doc = {};
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const keep = globalThis.document;
  globalThis.document = doc;
  try {
    const evil = "<img src=x onerror=1>";
    const row = dropsRow({ id: "s9", bundle_drops: [{ kind: "mcp", name: "'" + evil + "'", reason: "r", host: evil, code: "not_allowed" }] });
    const el = kvRow(row.k, row.v, row.wrap, row.chip, row.title, row.doc, row.home);
    assert.strictEqual(el.children.length, 2, "key and value: the link is inside the value, so the row keeps label beside value");
    const link = el.children[1].children[el.children[1].children.length - 1];
    assert.strictEqual(link.tag, "button");
    assert.strictEqual(link.textContent, "Open Access");
    assert.ok(link.className.split(/\s+/).includes("safety-home"));
    assert.ok(el.children[1].textContent.includes(evil), "the host is text in the value");
    const all = (n, out = []) => { out.push(n); n.children.forEach((c) => all(c, out)); return out; };
    assert.ok(!all(el).some((n) => n.tag === "img"), "no element made from a host name");
    assert.strictEqual(kvRow("k", "v", true).children.length, 2, "no home: the two spans it always was");
    // the link is safetyHomeLink("Open Access", "mcp", {sid}): same arguments through the page's global
    const calls = [];
    const keepLink = globalThis.safetyHomeLink;
    globalThis.safetyHomeLink = (label, state, ctx, opts) => { calls.push([label, state, ctx, opts]); return doc.createElement("button"); };
    try { kvRow(row.k, row.v, row.wrap, row.chip, row.title, row.doc, row.home); } finally { if (keepLink === undefined) delete globalThis.safetyHomeLink; else globalThis.safetyHomeLink = keepLink; }
    assert.deepStrictEqual(calls.map((c) => c.slice(0, 3)), [["Open Access", "mcp", { sid: "s9" }]]);
  } finally {
    if (keep === undefined) delete globalThis.document; else globalThis.document = keep;
  }
});

// N3: the steer rail's token rows. Only names, outcomes and times: the payload
// has no value, variable name or path to print.
const { stRowText, stRailRows } = require("../static/steerrail.js");

test("stRowText: entry, outcome and the local clock", () => {
  const time = "2026-10-19T14:05:00Z";
  assert.strictEqual(stRowText({ provider: "static", subject: "sentry-corp", outcome: "fetched", time }), "Token \u00b7 sentry-corp \u00b7 fetched \u00b7 " + hhmm(time));
  assert.strictEqual(stRowText({ subject: "sentry-corp", outcome: "denied_scope", time }), "Token \u00b7 sentry-corp \u00b7 denied scope \u00b7 " + hhmm(time));
  assert.strictEqual(stRowText({ subject: "sentry-corp", outcome: "rate_limited", time }), "Token \u00b7 sentry-corp \u00b7 rate limited \u00b7 " + hhmm(time));
  // a row with no usable time has no clock, never "Invalid Date"
  assert.strictEqual(stRowText({ subject: "x", outcome: "fetched" }), "Token \u00b7 x \u00b7 fetched");
  assert.doesNotMatch(stRowText({ subject: "x", outcome: "fetched", time, error: "tok-SECRET-1234" }), /SECRET/);
});

test("stRailRows: at most five fetch rows, then one row naming the bound entries", () => {
  const static_recent = Array.from({ length: 8 }, (_, i) => ({ provider: "static", subject: "t" + i, outcome: "fetched", time: "2026-10-19T14:05:00Z" }));
  const rows = stRailRows({ static_recent, tokens: [{ name: "sentry-corp" }, { name: "grafana-prd" }] });
  assert.strictEqual(rows.length, 6);
  assert.deepStrictEqual(rows[0], { k: "token", v: "Token \u00b7 t0 \u00b7 fetched \u00b7 " + hhmm("2026-10-19T14:05:00Z"), wrap: true });
  assert.deepStrictEqual(rows[5], { k: "tokens", v: "sentry-corp, grafana-prd", wrap: true });
  assert.deepStrictEqual(stRailRows(null), []);
  assert.deepStrictEqual(stRailRows({}), []);
});

test("stRailRows: a production entry adds a row drawn as the AWS production chip", () => {
  const rows = stRailRows({ static_recent: [], tokens: [{ name: "a" }, { name: "b", prod: true }] });
  assert.deepStrictEqual(rows.map((r) => r.k), ["tokens", "prod tokens"]);
  assert.deepStrictEqual(rows[1], { k: "prod tokens", v: "b", chip: "bdg aws prod", wrap: true });
});

// Clone refresh state. The row and the toast tail are pure strings; the
// rail draws them with textContent (kvRow), the toast with textContent too.
test("cloneRow: null without s.clone", () => {
  assert.strictEqual(cloneRow({}), null);
  assert.strictEqual(toastCloneSuffix({}), "");
  assert.strictEqual(cloneLevel(undefined), null);
});

test("cloneRow: up to date is an info row with the fetch-origin tooltip", () => {
  const r = cloneRow({ agent: "ab", clone: { refreshed: true, base: "main", head_in_host: true } });
  assert.strictEqual(r.k, "clone");
  assert.strictEqual(r.v, "up to date with host main");
  assert.strictEqual(r.wrap, true);
  assert.strictEqual(r.chip, undefined);
  assert.ok(r.title.includes("git fetch origin"));
  assert.strictEqual(cloneLevel({ refreshed: true }), "info");
});

test("cloneRow: the 'Starting a clone over' citation is a link; the toast keeps plain text", () => {
  const s = { agent: "ab", clone: { rewritten: true, refreshed: false, base: "main" } };
  const r = cloneRow(s);
  assert.deepStrictEqual(r.doc, { text: 'docs/CLONE-MODE.md, "Starting a clone over"', path: "docs/CLONE-MODE.md#starting-a-clone-over" });
  assert.ok(r.v.includes(r.doc.text));
  assert.ok(toastCloneSuffix(s).includes("docs/CLONE-MODE.md"), "toast unchanged");
  assert.strictEqual(cloneRow({ agent: "ab", clone: { refreshed: true, base: "main", head_in_host: true } }).doc, undefined);
});

test("kvRow with a doc: the text before, a link with doc.text, the text after; every node is text or an anchor", () => {
  const { Node, Text } = require("./fakedom.js");
  const doc = {};
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const keep = globalThis.document;
  globalThis.document = doc;
  try {
    const t = '<b>x</b> (docs/CLONE-MODE.md, "Starting a clone over"). then <i>more</i>';
    const row = kvRow("clone", t, true, undefined, "tip", { text: 'docs/CLONE-MODE.md, "Starting a clone over"', path: "docs/CLONE-MODE.md#starting-a-clone-over" });
    const v = row.children[1];
    assert.deepStrictEqual(v.children.map((n) => (n instanceof Text ? "text" : n.tag)), ["text", "a", "text"]);
    assert.strictEqual(v.children[0].textContent, "<b>x</b> (");
    assert.strictEqual(v.children[1].textContent, 'docs/CLONE-MODE.md, "Starting a clone over"');
    assert.strictEqual(v.children[1].href, "https://github.com/culiops/culibox/blob/main/docs/CLONE-MODE.md#starting-a-clone-over");
    assert.strictEqual(v.children[1].target, "_blank");
    assert.strictEqual(v.children[1].rel, "noopener noreferrer");
    assert.ok(v.children[1].className.split(/\s+/).includes("docs-cite"));
    assert.ok(!v.children[1].className.split(/\s+/).includes("docs-link"), "the phone keeps the citation's words");
    assert.strictEqual(v.children[2].textContent, "). then <i>more</i>");
    assert.strictEqual(v.textContent, t);
    assert.strictEqual(v.title, "tip");
    // no doc, or a doc whose text is not in the value: the row is the plain one it was
    for (const d of [undefined, { text: "nowhere", path: "docs/X.md" }]) {
      const p = kvRow("clone", t, true, undefined, undefined, d).children[1];
      assert.strictEqual(p.children.length, 0);
      assert.strictEqual(p.textContent, t);
    }
  } finally {
    if (keep === undefined) delete globalThis.document; else globalThis.document = keep;
  }
});

test("cloneRow: unsent work says so in words, no typed command, and carries the Bring work home now button; detached has none (#426)", () => {
  const r = cloneRow({ agent: "ab", clone: { refreshed: true, head_in_host: false, branch: "feat", ahead: 2 } });
  assert.ok(r.v.includes("branch feat: 2 commits not sent to host"));
  assert.ok(!/clone fetch|culibox|`/.test(r.v), r.v);
  assert.deepStrictEqual(r.bring, { label: "Bring work home now" });
  const one = cloneRow({ agent: "ab", clone: { head_in_host: false, branch: "feat", ahead: 1 } });
  assert.ok(one.v.includes("1 commit not sent"));
  const zero = cloneRow({ agent: "ab", clone: { head_in_host: false, branch: "feat", ahead: 0 } });
  assert.ok(zero.v.includes("branch feat: commits not sent to host") && !zero.v.includes("`"));
  assert.ok(zero.bring && one.bring);
  const d = cloneRow({ agent: "ab", clone: { head_in_host: false, branch: "" } });
  assert.ok(d.v.includes("detached HEAD: commits not sent to host"));
  assert.ok(!d.v.includes("clone fetch"));
  assert.strictEqual(d.bring, undefined, "a detached HEAD is no branch the button can bring");
  assert.strictEqual(cloneRow({ agent: "ab", clone: { refreshed: true, head_in_host: true, branch: "feat" } }).bring, undefined);
  // A rewritten host base suppresses the unsent clause, and the button with it.
  assert.strictEqual(cloneRow({ agent: "ab", clone: { rewritten: true, refreshed: false, head_in_host: false, branch: "feat", ahead: 1 } }).bring, undefined);
  // Unknown (absent) is not "unsent".
  assert.ok(!cloneRow({ agent: "ab", clone: { refreshed: true, branch: "feat" } }).v.includes("not sent"));
});

test("cloneRow: rewritten is a warning naming stale branches, or 'may carry'", () => {
  const r = cloneRow({ clone: { rewritten: true, refreshed: true, base: "main", stale_branches: ["a", "b"] } });
  assert.strictEqual(r.chip, "v warn");
  assert.ok(r.v.startsWith("Host main was rewritten since this clone last saw it. Branches a, b still carry the old history: rebase them onto origin/main, or start the clone over (docs/CLONE-MODE.md, \"Starting a clone over\")."));
  const m = cloneRow({ clone: { rewritten: true, refreshed: false, base: "main", stale_branches: [] } });
  assert.strictEqual(m.chip, "v warn");
  assert.ok(m.v.includes("Branches may carry the old history: rebase them onto origin/main, or start the clone over (docs/CLONE-MODE.md, \"Starting a clone over\")."));
  assert.strictEqual(cloneLevel({ rewritten: true, refreshed: false }), "warn");
});

test("cloneRow: rewritten but fully fixed is only info", () => {
  const c = { rewritten: true, refreshed: true, base: "main", stale_branches: [], head_in_host: false, branch: "x", ahead: 3 };
  const r = cloneRow({ agent: "ab", clone: c });
  assert.strictEqual(r.chip, undefined);
  assert.ok(r.v.includes("host main was rewritten earlier; no branch here carries the old history"));
  assert.ok(!r.v.includes("Host main was rewritten since"));
  assert.ok(!r.v.includes("not sent")); // unsent is suppressed while rewritten
  assert.strictEqual(cloneLevel(c), "info");
});

test("cloneRow: master base is used in every clause", () => {
  const r = cloneRow({ clone: { refreshed: true, base: "master", ff_from: "aaaaaaaaaa", ff_to: "bbbbbbbbbb", ff_count: 3, branch: "feat", behind: 2 } });
  assert.ok(r.v.includes("master updated aaaaaaa..bbbbbbb (+3)"));
  assert.ok(r.v.includes("feat is 2 behind master"));
  assert.ok(!r.v.includes("main"));
  assert.ok(r.title.includes("origin/master"));
  // No clause carries a typed command, whatever the base (#426).
  const u = cloneRow({ agent: "ab", clone: { base: "master", head_in_host: false, branch: "feat", ahead: 1 } });
  assert.ok(u.v.includes("branch feat: 1 commit not sent to host"));
  assert.ok(!/clone fetch|-base|culibox/.test(u.v), u.v);
  assert.ok(!u.v.includes("main"));
  // A missing or garbled ff_count drops the "(+N)" instead of printing undefined.
  assert.strictEqual(cloneRow({ clone: { refreshed: true, base: "main", ff_from: "aaaaaaaaaa", ff_to: "bbbbbbbbbb" } }).v, "main updated aaaaaaa..bbbbbbb");
  assert.ok(!cloneRow({ clone: { refreshed: true, ff_from: "aaaaaaaaaa", ff_to: "bbbbbbbbbb", ff_count: "x" } }).v.includes("+"));
  assert.ok(cloneRow({ clone: { refreshed: true, base: "master", ff_refused: true } }).v.includes("local master has commits host master lacks; not updated"));
  assert.ok(cloneRow({ clone: { skipped: "created", base: "master" } }).v.includes("new clone of host master"));
});

test("cloneRow: in-use, other-instance and no-base texts", () => {
  assert.strictEqual(cloneRow({ clone: { skipped: "in-use" } }).v, "not refreshed: another session is using this clone");
  assert.strictEqual(cloneRow({ clone: { skipped: "other-instance" } }).v, "not refreshed: a box from another CuliBox instance holds this clone");
  assert.strictEqual(cloneRow({ clone: { skipped: "no-base" } }).v, "not refreshed: host repo has neither main nor master");
});

test("cloneRow: error and unverified are warnings", () => {
  const r = cloneRow({ clone: { error: "x", unverified: true } });
  assert.strictEqual(r.chip, "v warn");
  assert.ok(r.v.includes("Clone not refreshed: x; the box is on older code."));
  assert.ok(r.v.includes("This clone's history is unverified (made before refresh tracking). To clear it: end its sessions, bring each branch home on the Came home page after you have checked it (Bring home anyway\u2026 where the host refuses its history), move the clone folder aside, then start a new session. CuliBox makes a fresh copy (docs/CLONE-MODE.md, \"Starting a clone over\")."));
  assert.ok(!/clone fetch|allow-old-history|culibox/.test(cloneRow({ agent: "ab", clone: { unverified: true } }).v));
});

test("cloneParts: no clause says a bare 'recreate'; each dead end points at Starting a clone over", () => {
  const inputs = [
    { rewritten: true, refreshed: true, base: "main", stale_branches: ["a"] },
    { rewritten: true, refreshed: false, base: "main", stale_branches: [] },
    { unverified: true },
  ];
  for (const c of inputs) {
    const out = JSON.stringify(cloneParts(c, "ab"));
    assert.ok(!/ecreate/.test(out), out);
    assert.ok(out.includes("Starting a clone over"), out);
  }
});

test("cloneRow: an error beside a completed refresh does not say the box is on older code", () => {
  const r = cloneRow({ clone: { refreshed: true, error: "could not check host history: x" } });
  assert.strictEqual(r.chip, "v warn");
  assert.ok(r.v.includes("Clone refreshed, but could not check host history: x."));
  assert.ok(!r.v.includes("older code"));
  assert.ok(!r.v.includes("not refreshed"));
  assert.strictEqual(toastCloneSuffix({ clone: { refreshed: true, error: "y" } }), " \u00b7 Clone refreshed, but y.");
});

test("toastCloneSuffix: one warn clause, else one short info clause", () => {
  assert.strictEqual(toastCloneSuffix({ clone: { error: "x" } }), " \u00b7 Clone not refreshed: x; the box is on older code.");
  assert.strictEqual(cloneLevel({ error: "x" }), "warn");
  const s = { agent: "ab", clone: { refreshed: true, base: "main", head_in_host: false, branch: "f", ahead: 1 } };
  // The spawn toast still carries exactly one clause. The unverified one is long
  // for a toast.
  assert.strictEqual(toastCloneSuffix({ agent: "ab", clone: { unverified: true } }),
    " \u00b7 This clone's history is unverified (made before refresh tracking). To clear it: end its sessions, bring each branch home on the Came home page after you have checked it (Bring home anyway\u2026 where the host refuses its history), move the clone folder aside, then start a new session. CuliBox makes a fresh copy (docs/CLONE-MODE.md, \"Starting a clone over\").");
  assert.strictEqual(toastCloneSuffix(s), " \u00b7 clone: branch f: 1 commit not sent to host");
  assert.strictEqual(toastCloneSuffix({ clone: { skipped: "in-use" } }), " \u00b7 clone: not refreshed: another session is using this clone");
  assert.strictEqual(toastCloneSuffix({ clone: { refreshed: true, base: "main" } }), " \u00b7 clone: up to date with host main");
  assert.strictEqual(toastCloneSuffix({ clone: {} }), "");
});

test("clone values stay literal text: markup in a branch is never interpreted", () => {
  const evil = "<img src=x onerror=alert(1)>";
  const s = { agent: "ab", clone: { head_in_host: false, branch: evil, ahead: 1, stale_branches: [evil], rewritten: true, error: evil } };
  const r = cloneRow(s);
  assert.ok(r.v.includes(evil)); // present verbatim, as a string
  assert.ok(toastCloneSuffix(s).includes(evil));
  assert.ok(cloneParts(s.clone, "ab").warn.join("").includes(evil));
  // The render path: kvRow (the only consumer of the row) uses textContent, and
  // the toast sets #toast-msg via textContent. Neither may use innerHTML.
  const fs = require("node:fs");
  const path = require("node:path");
  const rail = fs.readFileSync(path.join(__dirname, "../static/steerrail.js"), "utf8");
  const shell = fs.readFileSync(path.join(__dirname, "../static/shell.js"), "utf8");
  assert.ok(/function kvRow[\s\S]*?b\.textContent = v;/.test(rail));
  assert.ok(!/innerHTML/.test(rail));
  assert.ok(/getElementById\("toast-msg"\)\.textContent = msg/.test(shell));
});

test("lockedRow: null without locked files; otherwise one wrapping row naming them and why", () => {
  assert.strictEqual(lockedRow({}), null);
  assert.strictEqual(lockedRow({ locked_files: [] }), null);
  const row = lockedRow({ locked_files: [".mcp.json", "CLAUDE.md"] });
  assert.strictEqual(row.k, "locked");
  assert.strictEqual(row.wrap, true);
  assert.strictEqual(row.v, "Locked on your Mac while this session runs: .mcp.json, CLAUDE.md " +
    "(macOS cannot otherwise stop the box changing them through another letter case)");
});

test("guardRow: null without dropped guards; otherwise a wrapping warn row naming the files and the way out (#400)", () => {
  assert.strictEqual(guardRow({}), null);
  assert.strictEqual(guardRow({ guard_dropped: [] }), null);
  assert.strictEqual(guardRow(null), null);
  assert.deepEqual(guardRow({ guard_dropped: ["CLAUDE.md"] }), { k: "guard", chip: "v warn", wrap: true,
    v: "Replaced on the host while this box runs, so no longer read-only in it: CLAUDE.md. An agent here can change it. End this box's sessions to get a fresh box." });
  assert.strictEqual(guardRow({ guard_dropped: ["CLAUDE.md", ".mcp.json"] }).v,
    "Replaced on the host while this box runs, so no longer read-only in it: CLAUDE.md, .mcp.json. An agent here can change them. End this box's sessions to get a fresh box.");
});

test("guardRow: a boxed session's row also carries the End this box's sessions… control; a Host session's does not (#425)", () => {
  assert.deepStrictEqual(guardRow({ box: "ab-box-0123", guard_dropped: ["CLAUDE.md"] }).end, { label: "End this box's sessions…", box: "ab-box-0123" });
  assert.strictEqual(guardRow({ guard_dropped: ["CLAUDE.md"] }).end, undefined);
  assert.strictEqual(guardRow({ box: "", guard_dropped: ["CLAUDE.md"] }).end, undefined);
  assert.strictEqual("end" in guardRow({ guard_dropped: ["CLAUDE.md"] }), false, "the row without a box is exactly what it was");
});

test("kvRow with an end control: a button after the value that hands the box name to the page's confirm; none without (#425)", () => {
  const { Node, Text } = require("./fakedom.js");
  const doc = {};
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const keep = globalThis.document, keepEnd = globalThis.endBoxSessions;
  globalThis.document = doc;
  const calls = [];
  globalThis.endBoxSessions = (b) => calls.push(b);
  try {
    const row = guardRow({ box: "ab-box-0123", guard_dropped: ["<img src=x onerror=1>"] });
    const el = kvRow(row.k, row.v, row.wrap, row.chip, row.title, row.doc, row.home, row.end);
    // Placed like the #424 home link: inside the value, under its words, so the row stays label beside value.
    assert.strictEqual(el.children.length, 2, "key, value");
    const val = el.children[1];
    const b = val.children[val.children.length - 1];
    assert.strictEqual(b.tag, "button");
    assert.strictEqual(b.textContent, "End this box's sessions…");
    assert.ok(b.className.split(/\s+/).includes("btn"));
    assert.ok(b.className.split(/\s+/).includes("kv-home"), "the safety-home link's look and place");
    assert.ok(!el.className.split(/\s+/).includes("has-home"), "no row-level wrap class (#424 removed it)");
    b.onclick({});
    assert.deepStrictEqual(calls, ["ab-box-0123"]);
    const all = (n, out = []) => { out.push(n); n.children.forEach((c) => all(c, out)); return out; };
    assert.ok(!all(el).some((n) => n.tag === "img"));
    assert.strictEqual(kvRow(row.k, row.v, row.wrap, row.chip, row.title, row.doc, row.home).children.length, 2, "no end: the two spans");
  } finally {
    if (keep === undefined) delete globalThis.document; else globalThis.document = keep;
    if (keepEnd === undefined) delete globalThis.endBoxSessions; else globalThis.endBoxSessions = keepEnd;
  }
});

test("kvRow with a bring control: a Bring work home now button inside the value, handing the press to the page; none without (#426)", () => {
  const { Node, Text } = require("./fakedom.js");
  const doc = {};
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const keep = globalThis.document;
  globalThis.document = doc;
  const calls = [];
  try {
    const row = cloneRow({ agent: "ab", clone: { head_in_host: false, branch: "<img src=x onerror=1>", ahead: 2 } });
    const el = kvRow(row.k, row.v, row.wrap, row.chip, row.title, row.doc, row.home, row.end, () => calls.push("run"));
    assert.strictEqual(el.children.length, 2, "key, value");
    const val = el.children[1];
    const b = val.children[val.children.length - 1];
    assert.strictEqual(b.tag, "button");
    assert.strictEqual(b.textContent, "Bring work home now");
    const cls = b.className.split(/\s+/);
    assert.ok(cls.includes("btn") && cls.includes("btn-ghost") && cls.includes("kv-home"), "the same look and place as the End this box button");
    b.onclick({});
    assert.deepStrictEqual(calls, ["run"]);
    const all = (n, out = []) => { out.push(n); n.children.forEach((c) => all(c, out)); return out; };
    assert.ok(!all(el).some((n) => n.tag === "img"));
    assert.strictEqual(kvRow(row.k, row.v, row.wrap, row.chip, row.title, row.doc).children[1].children.length, 0, "no run function: no button");
  } finally {
    if (keep === undefined) delete globalThis.document; else globalThis.document = keep;
  }
});

test("the rail hands a bring row's press to the session's bringHomeNow (#426)", () => {
  const rail = require("node:fs").readFileSync(require("node:path").join(__dirname, "../static/steerrail.js"), "utf8");
  assert.match(rail, /kvRow\(r\.k, r\.v, r\.wrap, r\.chip, r\.title, r\.doc, r\.home, r\.end, r\.bring \? \(\) => bringHomeNow\(s\) : null\)/);
  assert.ok(!/clone fetch|allow-old-history/.test(rail.replace(/\/\/.*$/gm, "")), "no typed clone command in the rail's strings");
});

test("guardRow: the row sits in the rail's extra rows (#400)", () => {
  const rail = require("node:fs").readFileSync(require("node:path").join(__dirname, "../static/steerrail.js"), "utf8");
  assert.match(rail, /lockedRow\(s\), guardRow\(s\), cloneRow\(s\)\]/);
  assert.ok(!/innerHTML/.test(rail), "the rail renders every value with textContent");
});

test("hostOwnLoginRow: host only, the kinds as text (#375)", () => {
  assert.deepEqual(hostOwnLoginRow({ runtime: "host", host_own_login: ["github"] }), { k: "Uses this machine's login", v: "GitHub" });
  assert.deepEqual(hostOwnLoginRow({ runtime: "host", host_own_login: ["aws", "github"] }).v, "GitHub, AWS");
  assert.equal(hostOwnLoginRow({ runtime: "box", host_own_login: ["github"] }), null);
  assert.equal(hostOwnLoginRow({ runtime: "host" }), null);
  assert.equal(hostOwnLoginRow(null), null);
});

test("kvRow without safetyhome.js (no global and no require, as in a browser where it failed to load): the row draws, with no link and no throw", () => {
  const vm = require("node:vm");
  const fs = require("node:fs");
  const { Node: FakeNode } = require("./fakedom.js");
  const doc = {};
  doc.createElement = (t) => new FakeNode(t, doc);
  doc.createTextNode = (t) => { const x = new FakeNode("#text", doc); x.own = String(t); return x; };
  const ctx = vm.createContext({ document: doc });
  new vm.Script(fs.readFileSync(require("node:path").join(__dirname, "..", "static", "steerrail.js"), "utf8"), { filename: "steerrail.js" }).runInContext(ctx);
  const find = (n, cls) => (n.className && String(n.className).includes(cls) ? [n] : []).concat(...(n.children || []).map((c) => find(c, cls)));
  const row = ctx.kvRow("left out", "kb is not allowed", true, undefined, "", undefined, { label: "Open Access", state: "mcp", ctx: { sid: "s1" } });
  assert.strictEqual(row.children.length, 2, "the label and the value, as ever");
  assert.strictEqual(row.children[1].textContent, "kb is not allowed");
  assert.strictEqual(find(row, "kv-home").length, 0);
});

test("dropsRow: a coded mcp drop with no name is skipped, never shown as undefined (#424)", () => {
  const coded = { kind: "mcp", reason: "r", host: "h.example.com", code: "http" };
  assert.strictEqual(dropsRow({ id: "s1", bundle_drops: [coded] }), null, "only nameless coded drops: no row");
  assert.strictEqual(dropsRow({ id: "s1", bundle_drops: [{ kind: "mcp", name: "", code: "http", reason: "r" }] }), null);
  const row = dropsRow({ id: "s1", bundle_drops: [coded, drop("skill", "a", "r2")] });
  assert.strictEqual(row.v, "a — r2");
  assert.ok(!/undefined/.test(row.v));
  assert.strictEqual(row.home, undefined, "no coded line drawn, so no link");
  const named = dropsRow({ id: "s1", bundle_drops: [coded, Object.assign({}, coded, { name: "kb" })] });
  assert.ok(named.v.startsWith("kb") && !/undefined/.test(named.v));
});
