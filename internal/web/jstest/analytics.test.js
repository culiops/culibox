"use strict";

const test = require("node:test");
const assert = require("node:assert");
const {
  fmtCompact, usd, tokensPerPrompt, modelsByCost, foldCostByDay, normModels,
  topSessionsByCost, distinctSessions,
  prevWindow, pctDelta, modelColor, collapseZeroCost, pricedModelIds,
  daysBetween, clampRange, stackedLayout, anCountText, anSessionKpis, projShort, anWsName,
  anModelFold, anPct, anSessionRow,
  anYTicks, AN_PAGE_CHART, anLegendItems, anXLabels,
  median, cacheHit, kpiDelta, anOverviewKpis, anWorkspaceRows, anDriverCards, anModelMedians, AN_COPY,
  anWhereText, anTabKey, anWhereLabel, anWhereOptions, anDeltaParts, anPerPrompt, anModelTableRow,
  anWorkspaceRowModel, anWorkspaceTiles, anDriverTiles, anCoverageText, anWorkspaceBars,
  anEstMark, anPriceSourceLine, anRangeEstLine,
} = require("../static/analytics.js");

test("fmtCompact: units at the right thresholds", () => {
  assert.equal(fmtCompact(0), "0");
  assert.equal(fmtCompact(999), "999");
  assert.equal(fmtCompact(1500), "2k");
  assert.equal(fmtCompact(2_400_000), "2.4M");
  assert.equal(fmtCompact(24_200_000_000), "24.2B");
});

test("usd: cents under $100, rounded to $1k above", () => {
  assert.equal(usd(0), "$0.00");
  assert.equal(usd(12.5), "$12.50");
  assert.equal(usd(250), "$250");
  assert.equal(usd(9583.37), "$9.6k");
});

test("tokensPerPrompt: divides, and never divides by zero", () => {
  assert.equal(tokensPerPrompt(300, 4), 75);
  assert.equal(tokensPerPrompt(300, 0), 0);
});

test("modelsByCost: orders model ids by total cost, most first", () => {
  const rows = [
    { model: "a", costUsd: 1 },
    { model: "b", costUsd: 5 },
    { model: "a", costUsd: 2 },
  ];
  assert.deepEqual(modelsByCost(rows), ["b", "a"]);
});

test("foldCostByDay: folds byDayModel into per-day cost stacks + totals", () => {
  const rows = [
    { day: "2026-08-05", model: "a", input: 100, output: 0, cacheRead: 0, cacheCreation: 0, prompts: 1, costUsd: 2 },
    { day: "2026-08-05", model: "b", input: 0, output: 50, cacheRead: 0, cacheCreation: 0, prompts: 1, costUsd: 3 },
    { day: "2026-08-06", model: "a", input: 0, output: 0, cacheRead: 200, cacheCreation: 0, prompts: 2, costUsd: 1 },
  ];
  const agg = foldCostByDay(rows);
  assert.equal(agg.days.length, 2);
  assert.equal(agg.days[0].day, "2026-08-05");
  assert.ok(Math.abs(agg.days[0].cost - 5) < 1e-9);
  assert.equal(agg.days[0].segs.a, 2);
  assert.ok(Math.abs(agg.maxCost - 5) < 1e-9);
  assert.ok(Math.abs(agg.totals.cost - 6) < 1e-9);
  assert.equal(agg.totals.tokens, 350);
  assert.equal(agg.totals.prompts, 4);
});

test("foldCostByDay: empty input yields no days and zero totals", () => {
  const agg = foldCostByDay([]);
  assert.equal(agg.days.length, 0);
  assert.equal(agg.totals.cost, 0);
  assert.equal(agg.maxCost, 0);
});

test("normModels: derives tokens + out/prompt, cost-descending", () => {
  const out = normModels([
    { model: "cheap", input: 10, output: 10, cacheRead: 0, cacheCreation: 0, prompts: 2, sessions: 1, costUsd: 1 },
    { model: "dear", input: 100, output: 40, cacheRead: 0, cacheCreation: 0, prompts: 4, sessions: 3, costUsd: 9 },
  ]);
  assert.equal(out[0].model, "dear"); // sorted by cost desc
  assert.equal(out[0].tokens, 140);
  assert.equal(out[0].outPerPrompt, 10);
  assert.equal(out[1].outPerPrompt, 5);
});

test("topSessionsByCost + distinctSessions: aggregate across day/model rows", () => {
  const rows = [
    { sessionId: "S1", project: "p", day: "2026-08-05", model: "a", input: 100, costUsd: 2, prompts: 1 },
    { sessionId: "S1", project: "p", day: "2026-08-06", model: "b", input: 0, output: 50, costUsd: 3, prompts: 2 },
    { sessionId: "S2", project: "p", day: "2026-08-05", model: "a", input: 10, costUsd: 1, prompts: 1 },
  ];
  assert.equal(distinctSessions(rows), 2);
  const top = topSessionsByCost(rows, 10);
  assert.equal(top[0].sid, "S1");
  assert.ok(Math.abs(top[0].cost - 5) < 1e-9); // 2 + 3
  assert.equal(top[0].model, "mixed"); // two models
  assert.equal(top[0].day, "2026-08-06"); // latest day
});

test("prevWindow: equal-length window immediately before", () => {
  // 14-day window → previous 14 days.
  assert.deepEqual(prevWindow("2026-07-24", "2026-08-06"), { from: "2026-07-10", to: "2026-07-23" });
  // single day → the day before.
  assert.deepEqual(prevWindow("2026-08-06", "2026-08-06"), { from: "2026-08-05", to: "2026-08-05" });
});

test("pctDelta: percent change, null when no baseline", () => {
  assert.equal(pctDelta(120, 100), 20);
  assert.equal(pctDelta(80, 100), -20);
  assert.equal(pctDelta(5, 0), null);
});

test("collapseZeroCost: folds $0 models into one 'other (unpriced)' row, keeps prompts", () => {
  const rows = [
    { model: "claude-opus-5", cost: 9, tokens: 100, prompts: 4, sessions: 2 },
    { model: "", cost: 0, tokens: 0, prompts: 27, sessions: 1 },
    { model: "<synthetic>", cost: 0, tokens: 0, prompts: 41, sessions: 3 },
  ];
  const out = collapseZeroCost(rows);
  assert.equal(out.length, 2); // opus + one "other"
  assert.equal(out[0].model, "claude-opus-5");
  const other = out[1];
  assert.equal(other.model, "other (unpriced)");
  assert.equal(other.cost, 0);
  assert.equal(other.prompts, 68); // 27 + 41 — activity preserved, not hidden
  assert.equal(other.sessions, 4);
});

test("collapseZeroCost: no $0 models → unchanged, no 'other' row", () => {
  const rows = [{ model: "a", cost: 5, tokens: 1, prompts: 1, sessions: 1 }];
  const out = collapseZeroCost(rows);
  assert.equal(out.length, 1);
  assert.equal(out[0].model, "a");
});

test("pricedModelIds: only models with cost > 0, order preserved", () => {
  const rows = [
    { model: "a", cost: 5 }, { model: "", cost: 0 }, { model: "b", cost: 1 },
  ];
  assert.deepEqual(pricedModelIds(rows), ["a", "b"]);
});

test("daysBetween: inclusive day count", () => {
  assert.equal(daysBetween("2026-08-01", "2026-08-07"), 7);
  assert.equal(daysBetween("2026-08-06", "2026-08-06"), 1);
});

test("clampRange: orders from ≤ to, swapping if reversed", () => {
  assert.deepEqual(clampRange("2026-08-01", "2026-08-10"), { from: "2026-08-01", to: "2026-08-10" });
  assert.deepEqual(clampRange("2026-08-10", "2026-08-01"), { from: "2026-08-01", to: "2026-08-10" });
});

test("stackedLayout: date-mode positions bars by real date offset (gaps show)", () => {
  const days = [
    { day: "2026-08-01", cost: 5, segs: { a: 5 } },
    { day: "2026-08-05", cost: 3, segs: { a: 3 } },
  ];
  const lay = stackedLayout(days, "2026-08-01", "2026-08-07");
  assert.equal(lay.dateMode, true);
  assert.equal(lay.slots, 7);
  assert.equal(lay.bars[0].slot, 0); // Aug 1 → offset 0
  assert.equal(lay.bars[1].slot, 4); // Aug 5 → offset 4 (gap of 3 empty days shows)
  assert.equal(lay.bars[1].cost, 3);
});

test("stackedLayout: huge span falls back to index mode (no absurd compression)", () => {
  const days = [
    { day: "2000-06-01", cost: 1, segs: {} },
    { day: "2026-08-05", cost: 2, segs: {} },
  ];
  const lay = stackedLayout(days, "2000-01-01", "2026-08-07");
  assert.equal(lay.dateMode, false);
  assert.equal(lay.slots, 2);
  assert.equal(lay.bars[0].slot, 0);
  assert.equal(lay.bars[1].slot, 1);
});

test("modelColor returns the --an-N token, so the desktop palette can swap the hues", () => {
  assert.equal(modelColor(["a", "b"], "b"), "var(--an-2)");
  assert.equal(modelColor(["a", "b"], "a"), "var(--an-1)");
  const models = ["a", "b", "c", "d", "e", "f", "g", "h"];
  assert.equal(modelColor(models, "g"), "var(--an-7)");
  assert.equal(modelColor(models, "h"), "var(--an-1)"); // index 7 wraps
  assert.equal(modelColor(models, "zzz"), "var(--an-1)"); // unknown model: first slot, as before
});

test("analytics.js hard-codes no chart hex: every chart colour is a var()", () => {
  const src = require("node:fs").readFileSync(require("node:path").join(__dirname, "..", "static", "analytics.js"), "utf8");
  assert.deepEqual(src.match(/#[0-9a-fA-F]{6}\b/g) || [], []);
  assert.doesNotMatch(src, /"var\(--(danger|ok)\)"/, "diverging fills use --an-up / --an-down");
});

test("modelColor: stable per model index, wraps the palette", () => {
  const models = ["a", "b", "c", "d", "e", "f", "g", "h"];
  assert.equal(modelColor(models, "a"), modelColor(models, "a")); // stable
  assert.notEqual(modelColor(models, "a"), modelColor(models, "b"));
  assert.equal(modelColor(models, "a"), modelColor(models, "h")); // 8th wraps to 1st (7 colors)
});

// ---- the page's KPI counts and the Sessions view's three tiles (UI plan 5, #175; digest-design §A2, §A3) ----

test("anCountText: thousands separators under 10,000, fmtCompact from there", () => {
  assert.equal(anCountText(0), "0");
  assert.equal(anCountText(1420), "1,420");
  assert.equal(anCountText(3994), "3,994");
  assert.equal(anCountText(9999), "9,999");
  assert.equal(anCountText(10000), fmtCompact(10000));
  assert.equal(anCountText(10400000000), fmtCompact(10400000000));
  assert.equal(anCountText(10400000000), "10.4B");
});

// A made-up window: two projects, three sessions. The costliest SESSION is in acme-api (one session, $120.50) and the
// costliest PROJECT is acme-web-frontend (two sessions, $160.14): the two tiles name different projects.
const SESS_ROWS = [
  { sessionId: "3d6b98e8aaaa", project: "-home-dev-acme-api", day: "2026-10-30", model: "claude-opus-5-5", input: 1000, output: 200, cacheRead: 5000, cacheCreation: 0, prompts: 10, costUsd: 120 },
  { sessionId: "3d6b98e8aaaa", project: "-home-dev-acme-api", day: "2026-10-31", model: "claude-sonnet-5-5", input: 10, output: 5, cacheRead: 0, cacheCreation: 0, prompts: 1, costUsd: 0.5 },
  { sessionId: "2cf1c405bbbb", project: "-home-dev-acme-web-frontend", day: "2026-10-30", model: "claude-opus-5-5", input: 100, output: 20, cacheRead: 500, cacheCreation: 0, prompts: 4, costUsd: 90 },
  { sessionId: "9d3dc2afcccc", project: "-home-dev-acme-web-frontend", day: "2026-10-26", model: "claude-opus-5-5", input: 1, output: 1, cacheRead: 0, cacheCreation: 0, prompts: 1, costUsd: 70.14 },
];
// The data the view reads (topSessions, sessionCount).
const sessionData = (rows) => ({
  sessionCount: distinctSessions(rows),
  topSessions: topSessionsByCost(rows, 18),
});

test("anSessionKpis: sessions in the window, the costliest session by its workspace, the median per session", () => {
  const d = { ...sessionData(SESS_ROWS), median: 1.5 };
  assert.equal(d.sessionCount, 3);
  assert.deepEqual(anSessionKpis(d).map((t) => ({ value: t.value, label: t.label })), [
    { value: "3", label: "Sessions in this window" },
    { value: "$121", label: "Costliest session · acme-api" },
    { value: "$1.50", label: "Median per session" },
  ]);
  // A session that carries its own workspace names that, not the folder.
  const ws = anSessionKpis({ ...d, topSessions: [{ project: "-x-y", workspace: "culiops-agent-box", cost: 86.1 }] });
  assert.equal(ws[1].label, "Costliest session · culiops-agent-box");
  // A window of 1,420 sessions reads 1,420, not 1k.
  assert.equal(anSessionKpis({ ...d, sessionCount: 1420 })[0].value, "1,420");
  assert.equal(anSessionKpis({ ...d, sessionCount: 12500 })[0].value, fmtCompact(12500));
});

test("anSessionKpis: no sessions gives a dash and the plain label; a nameless session leaves no dangling separator", () => {
  const tiles = anSessionKpis({ sessionCount: 0, topSessions: [], median: null });
  assert.deepEqual(tiles.map((t) => ({ value: t.value, label: t.label })), [
    { value: "0", label: "Sessions in this window" },
    { value: "—", label: "Costliest session" },
    { value: "—", label: "Median per session" },
  ]);
  const nameless = anSessionKpis({ sessionCount: 1, topSessions: [{ project: "", cost: 3 }], median: 3 });
  assert.deepEqual(nameless.map((t) => t.label), ["Sessions in this window", "Costliest session", "Median per session"]);
  assert.deepEqual(nameless.map((t) => t.value), ["1", "$3.00", "$3.00"]);
});

// ---- the data both builders share (the phone's modal and the desktop page): one preparation, two sets of DOM ----

test("anModelFold and anPct: the Models figures", () => {
  const rows = normModels([
    { model: "claude-opus-5-5", input: 4100, output: 200, cacheRead: 6100, cacheCreation: 0, prompts: 4, sessions: 4, costUsd: 4300 },
    { model: "<synthetic>", prompts: 41, sessions: 3 },
    { model: "", prompts: 27, sessions: 1 },
  ]);
  const f = anModelFold(rows);
  assert.deepEqual(f.rows.map((r) => r.model), ["claude-opus-5-5", "other (unpriced)"], "zero-cost models fold into one row");
  assert.equal(f.totalCost, 4300);
  assert.equal(f.totalTokens, 10400);
  assert.equal(f.maxTokens, 10400);
  assert.equal(f.maxCost, 4300);
  assert.equal(anPct(1, 3), "33%");
  assert.equal(anPct(2, 3), "67%");
  // Nothing priced and nothing counted: totals and maxima stay at 1, so no bar or share divides by zero.
  const none = anModelFold([]);
  assert.deepEqual([none.rows.length, none.totalCost, none.totalTokens, none.maxTokens, none.maxCost], [0, 1, 1, 1, 1]);
});

test("anWorkspaceBars: the top workspaces by cost, each bar split host then box in the --an-6 and --an-1 slots, scaled to the longest", () => {
  const rows = [
    { name: "small", cost: 10, hostCost: 10, boxCost: 0 },
    { name: "big", cost: 100, hostCost: 31, boxCost: 69 },
    { name: "mid", cost: 50, hostCost: 0, boxCost: 50 },
  ];
  const b = anWorkspaceBars(rows, 2);
  assert.equal(b.max, 100);
  assert.deepEqual(b.bars.map((x) => [x.name, x.cost]), [["big", 100], ["mid", 50]], "dearest first, capped");
  assert.deepEqual(b.bars[0].segs.map((g) => ({ ...g })), [
    { v: 31, c: "var(--an-6)", t: "host $31.00" },
    { v: 69, c: "var(--an-1)", t: "box $69.00" },
  ]);
  assert.deepEqual(rows.map((r) => r.name), ["small", "big", "mid"], "the input is not reordered");
  assert.equal(anWorkspaceBars(rows).bars.length, 3, "no limit shows them all");
  // Nothing at all: no bars, and a longest bar of 1 so no width divides by zero.
  assert.deepEqual([anWorkspaceBars([]).bars, anWorkspaceBars([]).max], [[], 1]);
  assert.equal(anWorkspaceBars([{ name: "free", cost: 0, hostCost: 0, boxCost: 0 }]).max, 1);
});

test("the phone's tab strip is Overview · Workspaces · Drivers · Sessions · Models, keyed like the page's views", () => {
  const html = readStatic("index.html");
  const strip = /<div class="dlg-tabs" id="an-tabs">([\s\S]*?)<\/div>/.exec(html)[1];
  const tabs = [...strip.matchAll(/<button type="button" data-antab="(\w+)"[^>]*>([^<]*)<\/button>/g)].map((m) => [m[1], m[2]]);
  assert.deepEqual(tabs, [["overview", "Overview"], ["workspaces", "Workspaces"], ["drivers", "Drivers"], ["sessions", "Sessions"], ["models", "Models"]]);
  assert.deepEqual(tabs.map((t) => t[0]), ["overview", "workspaces", "drivers", "sessions", "models"]);
  assert.deepEqual(tabs.map((t) => anTabKey(t[0])), tabs.map((t) => t[0]), "each key is its own view");
  // The page's seg carries the same keys in the same order.
  const seg = /<div class="seg" id="an-pview"[^>]*>([\s\S]*?)<\/div>/.exec(html)[1];
  assert.deepEqual([...seg.matchAll(/data-antab="(\w+)"/g)].map((m) => m[1]), tabs.map((t) => t[0]));
});

test("anSessionRow: one session's cells as text; mixed is flagged, a single model is short", () => {
  const top = topSessionsByCost(SESS_ROWS, 18);
  assert.deepEqual({ ...anSessionRow(top[0]) }, {
    sid: "3d6b98e8", day: "2026-10-31", project: "acme-api", model: "mixed", mixed: true, tokens: "6k", prompts: "11", cost: "$121",
    workspace: "acme-api", workspacePath: "", where: "unknown", box: false, branch: "", liveId: "", clickable: false,
  });
  const single = anSessionRow(top.find((s) => s.sid === "2cf1c405"));
  assert.equal(single.model, "opus-5-5");
  assert.equal(single.mixed, false);
});

test("anWsName: a session's workspace shows as its folder's name, and the Costliest session tile names it the same way", () => {
  assert.equal(anWsName("/home/u/box-clones/culiops-agent-box-prd"), "culiops-agent-box-prd");
  assert.equal(anWsName("/home/u/work/"), "work");
  assert.equal(anWsName("-home-claude-box-clones-old-proj"), "box-clones-old-proj"); // an unmatched row: its slug, as the Workspaces row names it
  assert.equal(anWsName("acme-ledger"), "acme-ledger");
  assert.equal(anWsName(""), "");
  const row = anSessionRow({ sid: "a1c3e507", day: "2026-11-12", project: "-x-y", workspace: "/home/u/work/acme-ledger", cost: 5, model: "claude-opus-5-5", runtime: "host" });
  assert.equal(row.workspace, "acme-ledger");
  assert.equal(row.workspacePath, "/home/u/work/acme-ledger");
  const k = anSessionKpis({ sessionCount: 1, topSessions: [{ project: "-x-y", workspace: "/home/u/work/acme-ledger", cost: 5 }], median: 5 });
  assert.equal(k[1].label, "Costliest session · acme-ledger");
});

// ---- the cost chart's y labels and the legend (UI plan 5 Task 6; digest-design §A2, §B6) ----

test("anYTicks: the page's three labels at the peak and its thirds, no zero label", () => {
  const t = anYTicks(421, false);
  assert.deepStrictEqual(t.map((x) => x.text), ["$421", "$281", "$140"], "§A2: peak, 2/3 and 1/3 of it, formatted by usd()");
  assert.deepStrictEqual(t.map((x) => x.frac), [1, 2 / 3, 1 / 3]);
  assert.ok(!t.some((x) => x.text === "$0.00" || x.frac === 0), "the baseline is not labelled");
  assert.deepStrictEqual(anYTicks(12.5, false).map((x) => x.text), ["$12.50", "$8.33", "$4.17"]);
});

test("anYTicks: no scale (0, NaN, negative, missing) means no labels, never $0.00 or NaN", () => {
  for (const bad of [0, NaN, -1, undefined, null, "x"]) {
    assert.deepStrictEqual(anYTicks(bad, false), [], String(bad));
    assert.deepStrictEqual(anYTicks(bad, true), [], String(bad) + " (with the zero)");
  }
});

test("anYTicks(max, true): the phone's four labels, text for text what 'usd(max * (1 - i / 3))' printed", () => {
  const t = anYTicks(421, true);
  assert.deepStrictEqual(t.map((x) => x.text), ["$421", "$281", "$140", "$0.00"]);
  assert.deepStrictEqual(t.map((x) => x.frac), [1, 2 / 3, 1 / 3, 0]);
  // The phone drew usd(max * (1 - i / 3)) for i = 0..3 (anStackedTime on main, c47442b). 1 - 1/3 is not 2/3 to the last bit, so the
  // thirds must not be computed any other way: the same expression, for any max, prints the same text.
  // 1725 and 2175 are values where 'max * 2 / 3' or 'max * (2 / 3)' prints $1.1k / $1.4k and the phone printed $1.2k / $1.5k.
  assert.deepStrictEqual(anYTicks(1725, true).map((x) => x.text), ["$1.7k", "$1.2k", "$575", "$0.00"]);
  assert.deepStrictEqual(anYTicks(2175, false).map((x) => x.text), ["$2.2k", "$1.5k", "$725"]);
  for (const max of [1, 1.5, 12.5, 33.33, 99.99, 100, 150, 421, 999.99, 1000, 1234.5, 1725, 2175, 9583.37, 123456.789, 0.7, 2.25, 299.97, 300.03]) {
    assert.deepStrictEqual(anYTicks(max, true).map((x) => x.text), [0, 1, 2, 3].map((i) => usd(max * (1 - i / 3))), String(max));
    assert.deepStrictEqual(anYTicks(max, false).map((x) => x.text), [0, 1, 2].map((i) => usd(max * (1 - i / 3))), String(max) + " (page)");
  }
});

test("AN_PAGE_CHART is the frame's chart: 150px plot, 44px gutter with a 38px label box, 16px bars, labels 6px below", () => {
  assert.deepStrictEqual({ ...AN_PAGE_CHART }, { plotH: 150, gutter: 44, labelBox: 38, bar: 16, xLabelGap: 6 });
});

test("anLegendItems: a name and a colour per model, coloured by its place in the canonical list", () => {
  const all = ["claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5"];
  assert.deepStrictEqual(anLegendItems(all), [
    { name: "opus-5-5", color: "var(--an-1)" }, { name: "sonnet-5-5", color: "var(--an-2)" }, { name: "haiku-5-5", color: "var(--an-3)" },
  ]);
  // A priced-only legend keeps the colours the bars have.
  assert.deepStrictEqual(anLegendItems(["claude-haiku-5-5"], all), [{ name: "haiku-5-5", color: "var(--an-3)" }]);
  assert.deepStrictEqual(anLegendItems([]), []);
});

test("anXLabels: in date mode every every-th slot of the window is labelled with its own date, a day with no cost included", () => {
  // 2026-10-11 .. 2026-11-09 is 30 slots; only six days cost anything (the gate's sparse 30d window), so the bars alone would label 6.
  const days = [0, 6, 12, 21, 24, 27].map((slot) => ({ day: new Date(Date.UTC(2026, 9, 11 + slot)).toISOString().slice(0, 10), segs: {}, cost: 1 }));
  const lay = stackedLayout(days, "2026-10-11", "2026-11-09");
  assert.deepStrictEqual(lay.bars.map((b) => b.slot), [0, 6, 12, 21, 24, 27]);
  const labels = anXLabels(lay, "2026-10-11", 3);
  assert.deepStrictEqual(labels.map((l) => l.slot), [0, 3, 6, 9, 12, 15, 18, 21, 24, 27], "every 3rd slot from the first (round(30 / 12) = 3, the frame's pitch)");
  assert.deepStrictEqual(labels.map((l) => l.text), ["10-11", "10-14", "10-17", "10-20", "10-23", "10-26", "10-29", "11-01", "11-04", "11-07"], "each slot's own date, across a month end");
  // A one-day window: its one slot. A pitch of 1 labels every slot.
  assert.deepStrictEqual(anXLabels(stackedLayout([], "2026-10-09", "2026-10-09"), "2026-10-09", 1), [{ slot: 0, text: "10-09" }]);
  assert.strictEqual(anXLabels(stackedLayout([], "2026-10-09", "2026-10-15"), "2026-10-09", 1).length, 7);
  // An empty window still has its slots (the chart draws the baseline and the dates under it).
  assert.deepStrictEqual(anXLabels(stackedLayout([], "2026-10-09", "2026-10-15"), "2026-10-09", 3).map((l) => l.text), ["10-09", "10-12", "10-15"]);
});

test("anXLabels: a very wide window is index mode, where the slots are the bars, as the phone's chart labels them", () => {
  const days = [];
  for (let i = 0; i < 40; i++) days.push({ day: new Date(Date.UTC(2026, 0, 1 + i * 3)).toISOString().slice(0, 10), segs: {}, cost: 1 });
  const lay = stackedLayout(days, "2000-01-01", "2026-08-07");
  assert.strictEqual(lay.dateMode, false);
  const labels = anXLabels(lay, "2000-01-01", 10);
  assert.deepStrictEqual(labels.map((l) => l.slot), [0, 10, 20, 30]);
  assert.deepStrictEqual(labels.map((l) => l.text), [days[0], days[10], days[20], days[30]].map((d) => d.day.slice(5)));
  assert.deepStrictEqual(anXLabels(stackedLayout([], "2000-01-01", "2026-08-07"), "2000-01-01", 10), []);
});

// ---- #168 G3 1, 3-6: Re-scan and the Tools card heads carry their glyphs ----------------------------------------------
// Each head glyph is keyed on the group's declared `kind` (Go analytics.AttrKey.Kind), never on the words; the rest of the
// page (card titles, rows, view switch, KPIs) stays plain (legend left-outs a-k).
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node } = require("./fakedom.js");
const { ICON_SRC } = require("./iconpage.js");
const { ICON_TOOL_KIND, iconOf } = require("../static/iconmap.js");

const STATIC = path.join(__dirname, "..", "static");
const readStatic = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

test("ICON_TOOL_KIND is G3 3-6, frozen and prototype-free", () => {
  assert.deepStrictEqual({ ...ICON_TOOL_KIND }, { mcp_server: "server", plugin: "puzzle", mcp_tool: "plug", skill: "book-open" });
  assert.ok(Object.isFrozen(ICON_TOOL_KIND));
  assert.equal(Object.getPrototypeOf(ICON_TOOL_KIND), null);
  for (const k of ["constructor", "__proto__", "toString", "", "other"]) assert.equal(iconOf(ICON_TOOL_KIND, k), "", k);
});

// analytics.js and the icon scripts in one vm context, on a fake document; `page` says whether the dialog is the desktop page.
function anPage(page) {
  const doc = { readyState: "loading", addEventListener() {} };
  doc.createElement = (t) => new Node(t, doc);
  doc.createElementNS = (_ns, t) => new Node(t, doc);
  doc.createTextNode = (t) => { const n = new Node("#text", doc); n.own = String(t); return n; };
  const dlg = new Node("dialog", doc);
  if (page) dlg.className = "as-page";
  doc.getElementById = (id) => (id === "analytics-modal" ? dlg : null);
  const ctx = vm.createContext({ console, Array, Object, Math, Date, document: doc });
  new vm.Script(ICON_SRC + "\n" + readStatic("analytics.js"), { filename: "analytics.js" }).runInContext(ctx);
  return { ctx, doc };
}

test("card titles stay plain: a titled card (the Overview's h2s) has no glyph", () => {
  const { ctx } = anPage(true);
  for (const t of ["Cost over time", "Cost by model", "Cost by workspace"]) {
    const card = ctx.anCard(t, "", "h2");
    assert.equal(card.querySelectorAll("svg").length, 0, t);
  }
  assert.equal(ctx.anCard("something", "cap").querySelectorAll("svg").length, 0);
});

test("Re-scan: #an-rescan holds the refresh-cw placeholder at 14 before its word", () => {
  const html = readStatic("index.html");
  const btn = /<button[^>]*id="an-rescan"[^>]*>[\s\S]*?<\/button>/.exec(html);
  assert.ok(btn, "#an-rescan is in index.html");
  assert.match(btn[0], /^<button[^>]*>\s*<svg data-uicon="refresh-cw" width="14" height="14" aria-hidden="true"><\/svg>Re-scan<\/button>$/);
  // The phone's own Re-scan (#analytics-refresh) is unchanged: words only.
  const ph = /<button[^>]*id="analytics-refresh"[^>]*>[\s\S]*?<\/button>/.exec(html);
  assert.equal(ph[0].includes("<svg"), false);
});

test("anRescan keeps the glyph while it says Scanning… and after, and still works on a words-only button", async () => {
  const { ctx, doc } = anPage(true);
  const mk = (withIcon) => {
    const b = new Node("button", doc);
    if (withIcon) { const s = new Node("svg", doc); s.className = "ui-icon"; b.appendChild(s); }
    b.own = withIcon ? "" : "Re-scan";
    if (withIcon) b.appendChild(doc.createTextNode("Re-scan"));
    return b;
  };
  const seen = [];
  ctx.api = async () => { seen.push(b.textContent + "|" + b.querySelectorAll("svg").length); };
  ctx.anLoad = async () => {};
  const b = mk(true);
  await ctx.anRescan(b);
  assert.deepEqual(seen, ["Scanning…|1"], "glyph kept, word replaced, while it runs");
  assert.equal(b.textContent, "Re-scan");
  assert.equal(b.querySelectorAll("svg").length, 1);
  assert.equal(b.disabled, false);
  const p = mk(false);
  seen.length = 0;
  ctx.api = async () => { seen.push(p.textContent); };
  await ctx.anRescan(p);
  assert.deepEqual(seen, ["Scanning…"]);
  assert.equal(p.textContent, "Re-scan");
});

test("anRescan: a rejected request leaves the glyph and the word in place and the button enabled", async () => {
  const { ctx, doc } = anPage(true);
  const b = new Node("button", doc);
  const s = new Node("svg", doc); s.className = "ui-icon";
  b.append(s, doc.createTextNode("Re-scan"));
  ctx.api = async () => { throw new Error("boom"); };
  ctx.anLoad = async () => {};
  await ctx.anRescan(b);
  assert.equal(b.textContent, "Re-scan");
  assert.equal(b.querySelectorAll("svg").length, 1);
  assert.equal(b.disabled, false);
});

// ---- Analytics v3: the shared preparation of workspaces, cost drivers, medians and cache hit ----

test("median: null for none, the middle value, the mean of the two middle values for an even count; the input is not reordered", () => {
  assert.equal(median([]), null);
  assert.equal(median(undefined), null);
  assert.equal(median([3]), 3);
  assert.equal(median([1, 9, 2, 4]), 3);
  assert.equal(median([10, 2, 7]), 7);
  const xs = [9, 1, 5];
  median(xs);
  assert.deepEqual(xs, [9, 1, 5]);
});

test("cacheHit: a ratio from the three token counts or from cacheRead and cacheDenom; null when the denominator is 0", () => {
  assert.equal(cacheHit({ cacheRead: 0, cacheDenom: 0 }), null);
  assert.equal(cacheHit({ cacheRead: 0, input: 0, cacheCreation: 0 }), null);
  assert.equal(cacheHit({ cacheRead: 96, cacheDenom: 100 }), 0.96);
  assert.equal(cacheHit({ cacheRead: 60, input: 20, cacheCreation: 20 }), 0.6);
  assert.equal(cacheHit({}), null);
  assert.equal(cacheHit(null), null);
});

test("kpiDelta: percent for counts and dollars, points for the cache ratio, null with no baseline", () => {
  assert.equal(kpiDelta(1.12, 1, "pct").text, "▲ 12%");
  assert.equal(kpiDelta(1.12, 1, "pct").dir, "up");
  assert.equal(kpiDelta(0.5, 1, "pct").text, "▼ 50%");
  assert.equal(kpiDelta(0.5, 1, "pct").dir, "down");
  assert.equal(kpiDelta(0.957, 0.961, "pt").text, "▼ 0.4 pt");
  assert.equal(kpiDelta(0.961, 0.957, "pt").text, "▲ 0.4 pt");
  assert.equal(kpiDelta(5, 0, "pct"), null);
  assert.equal(kpiDelta(5, null, "pct"), null);
  assert.equal(kpiDelta(null, 5, "pct"), null);
  assert.equal(kpiDelta(0.9, null, "pt"), null);
  assert.equal(kpiDelta(null, 0.9, "pt"), null);
  assert.equal(kpiDelta(1, 1, "pct").dir, "flat");
});

test("anOverviewKpis: the four tiles of §3.1, labels exactly, no delta without Compare", () => {
  const d = { costByDay: { totals: { cost: 112 } }, sessionCount: 50, median: 1.5, cache: 0.957 };
  const tiles = anOverviewKpis(d, null);
  assert.deepEqual(tiles.map((t) => t.label), ["API value", "Sessions", "Median per session", "Cache hit"]);
  assert.deepEqual(tiles.map((t) => t.value), ["$112", "50", "$1.50", "95.7%"]);
  for (const t of tiles) assert.equal(t.delta, null);
});

test("anOverviewKpis: with Compare each tile has its change; only the first says 'vs the N days before'; cache hit is in points", () => {
  const d = { costByDay: { totals: { cost: 112 } }, sessionCount: 60, median: 2, cache: 0.957 };
  const cmp = { days: 30, prev: { cost: 100, sessions: 50, median: 2.5, cache: 0.961 } };
  const t = anOverviewKpis(d, cmp);
  assert.equal(t[0].delta.text, "▲ 12% vs the 30 days before");
  assert.equal(t[0].delta.dir, "up");
  assert.equal(t[1].delta.text, "▲ 20%");
  assert.equal(t[2].delta.text, "▼ 20%");
  assert.equal(t[3].delta.text, "▼ 0.4 pt");
});

test("anOverviewKpis: no baseline for a tile leaves that tile without a delta, and an empty window shows dashes", () => {
  const d = { costByDay: { totals: { cost: 0 } }, sessionCount: 0, median: null, cache: null };
  const t = anOverviewKpis(d, { days: 7, prev: { cost: 0, sessions: 0, median: null, cache: null } });
  assert.deepEqual(t.map((x) => x.value), ["$0.00", "0", "—", "—"]);
  for (const x of t) assert.equal(x.delta, null);
});

test("anDriverCards: percentages are over the covered total; the muted last row takes the rest; coverage is covered/total", () => {
  const r = anDriverCards({ total: 100, coveredTotal: 10, agent: [{ name: "general-purpose", costUsd: 7 }], skill: [], plugin: [], mcp: [] });
  assert.equal(r.empty, false);
  assert.equal(r.coverage, 0.1);
  assert.deepEqual(r.cards.map((c) => c.kind), ["agent", "skill", "plugin", "mcp"]);
  const agent = r.cards[0];
  assert.deepEqual(agent.rows.map((x) => [x.name, x.cost, x.pct, x.muted, x.sub]), [
    ["general-purpose", 7, 70, false, false],
    ["main agent (no subagent)", 3, 30, true, false],
  ]);
  assert.equal(agent.max, 7);
  assert.equal(agent.title, "Subagents");
  assert.equal(agent.caption, "main agent vs subagents");
  assert.deepEqual(r.cards[1].rows.map((x) => [x.name, x.cost, x.pct, x.muted]), [["outside any skill", 10, 100, true]]);
  assert.deepEqual(r.cards[2].rows.map((x) => x.name), ["outside any plugin"]);
  assert.deepEqual(r.cards[3].rows.map((x) => x.name), ["outside any MCP tool"]);
  assert.equal(r.cards[1].max, 0, "no named row, no bar");
});

test("anDriverCards: full coverage has no coverage line; an overshoot clamps the muted row at zero", () => {
  assert.equal(anDriverCards({ total: 10, coveredTotal: 10, agent: [], skill: [], plugin: [], mcp: [] }).coverage, null);
  const r = anDriverCards({ total: 10, coveredTotal: 10, agent: [{ name: "a", costUsd: 6 }, { name: "b", costUsd: 6 }], skill: [], plugin: [], mcp: [] });
  const last = r.cards[0].rows[r.cards[0].rows.length - 1];
  assert.equal(last.muted, true);
  assert.equal(last.cost, 0);
  assert.equal(last.pct, 0);
});

test("anDriverCards: MCP servers are followed by their tools (indented rows); the muted row is the rest of the covered total", () => {
  const r = anDriverCards({
    total: 20, coveredTotal: 20, agent: [], skill: [], plugin: [],
    mcp: [{ server: "docs", costUsd: 8, tools: [{ name: "search", costUsd: 5 }, { name: "fetch", costUsd: 2 }] }, { server: "db", costUsd: 4, tools: [] }],
  });
  const mcp = r.cards[3];
  assert.equal(mcp.caption, "server → its tools");
  assert.deepEqual(mcp.rows.map((x) => [x.name, x.cost, x.sub, x.muted]), [
    ["docs", 8, false, false], ["search", 5, true, false], ["fetch", 2, true, false], ["db", 4, false, false],
    ["outside any MCP tool", 8, false, true],
  ]);
  assert.equal(mcp.max, 8);
  assert.equal(mcp.rows[4].pct, 40);
});

test("anDriverCards: no covered value is the empty state, never NaN or 0% tiles or a divide by zero", () => {
  const dead = [
    { total: 100, coveredTotal: 0, agent: [], skill: [], plugin: [], mcp: [] },
    { total: 0, coveredTotal: 0, agent: [], skill: [], plugin: [], mcp: [] },
    { total: 5, coveredTotal: 0, agent: [{ name: "x", costUsd: 0 }], skill: [], plugin: [], mcp: [] },
    {}, null, undefined,
  ];
  for (const resp of dead) {
    const r = anDriverCards(resp);
    assert.equal(r.empty, true);
    assert.equal(r.coverage, null);
    assert.deepEqual(r.cards, []);
    assert.ok(!JSON.stringify(r).includes("NaN"));
  }
});

test("anDriverCards: a name is kept as data, unescaped, newline and markup included", () => {
  const r = anDriverCards({ total: 10, coveredTotal: 10, agent: [{ name: "a\nb", costUsd: 4 }], skill: [{ name: "<b>x</b>", costUsd: 1 }], plugin: [], mcp: [{ server: "s\x1b[31m", costUsd: 1, tools: [{ name: "t\"'", costUsd: 1 }] }] });
  assert.equal(r.cards[0].rows[0].name, "a\nb");
  assert.equal(r.cards[1].rows[0].name, "<b>x</b>");
  assert.equal(r.cards[3].rows[0].name, "s\x1b[31m");
  assert.equal(r.cards[3].rows[1].name, "t\"'");
});

const WS_RESP = {
  from: "2026-11-01", to: "2026-11-27",
  workspaces: [
    {
      workspace: "/home/u2/acme", name: "acme", unmatched: false, costUsd: 100, sessions: 4, hostCost: 31, boxCost: 69,
      byModel: { opus: 75, haiku: 25 }, cacheRead: 90, cacheDenom: 100, sessionCosts: [10, 20, 30, 40],
      children: [
        { runtime: "host", profile: "", via: "", label: "host", path: "/home/u2/acme", costUsd: 31, sessions: 1, cacheRead: 9, cacheDenom: 10, sessionCosts: [31] },
        { runtime: "box", profile: "work", via: "clone", label: "box · work", path: "/home/agent/acme", costUsd: 69, sessions: 3, cacheRead: 0, cacheDenom: 0, sessionCosts: [10, 19, 40] },
      ],
    },
    { workspace: "-home-x-old", name: "old", unmatched: true, costUsd: 0, sessions: 1, hostCost: 0, boxCost: 0, byModel: {}, cacheRead: 0, cacheDenom: 0, sessionCosts: [], children: [] },
  ],
};

test("anWorkspaceRows: host and box shares add to 100, the model mix is dearest first, medians and cache hit come from the row's own figures", () => {
  const [a, old] = anWorkspaceRows(WS_RESP);
  assert.equal(a.name, "acme");
  assert.equal(a.path, "/home/u2/acme");
  assert.equal(a.unmatched, false);
  assert.equal(a.cost, 100);
  assert.equal(a.sessions, 4);
  assert.equal(a.hostPct + a.boxPct, 100);
  assert.deepEqual([a.hostPct, a.boxPct], [31, 69]);
  assert.deepEqual(a.mix.map((m) => [m.model, m.share]), [["opus", 0.75], ["haiku", 0.25]]);
  assert.equal(a.median, 25);
  assert.equal(a.cacheHit, 0.9);
  assert.equal(a.children.length, 2);
  assert.deepEqual(
    a.children.map((c) => [c.runtime, c.profile, c.via, c.label, c.path, c.cost, c.sessions, c.median, c.cacheHit]),
    [["host", "", "", "host", "/home/u2/acme", 31, 1, 31, 0.9], ["box", "work", "clone", "box · work", "/home/agent/acme", 69, 3, 19, null]],
  );
  // an unmatched row passes through, says why it has no path, and has no shares or medians to invent
  assert.equal(old.unmatched, true);
  assert.equal(old.name, "old");
  assert.equal(old.path, "unmatched · folder no longer known");
  assert.deepEqual([old.hostPct, old.boxPct, old.median, old.cacheHit], [0, 0, null, null]);
  assert.deepEqual(old.mix, []);
});

test("anWorkspaceRows: odd splits still add to 100; no response is no rows", () => {
  const r = anWorkspaceRows({ workspaces: [{ workspace: "w", name: "w", unmatched: false, costUsd: 3, sessions: 1, hostCost: 1, boxCost: 2, byModel: { m: 3 }, cacheRead: 0, cacheDenom: 0, sessionCosts: [3], children: [] }] })[0];
  assert.equal(r.hostPct + r.boxPct, 100);
  assert.deepEqual(anWorkspaceRows(null), []);
  assert.deepEqual(anWorkspaceRows({}), []);
  assert.deepEqual(anWorkspaceRows({ workspaces: [] }), []);
});

test("anModelMedians: each model's median over its own per-session cost", () => {
  const rows = [
    { sessionId: "s1", project: "p", model: "opus", costUsd: 5 },
    { sessionId: "s2", project: "p", model: "opus", costUsd: 3 },
    { sessionId: "s1", project: "p", model: "haiku", costUsd: 1 },
  ];
  assert.deepEqual({ ...anModelMedians(rows) }, { opus: 4, haiku: 1 });
  assert.deepEqual({ ...anModelMedians([]) }, {});
  assert.deepEqual({ ...anModelMedians(undefined) }, {});
});

test("anModelMedians: rows of one session and model are one session's cost; a model named like a prototype key is data", () => {
  const rows = [
    { sessionId: "s1", project: "p", model: "opus", costUsd: 2 },
    { sessionId: "s1", project: "p", model: "opus", costUsd: 3 },
    { sessionId: "s2", project: "p", model: "opus", costUsd: 1 },
    { sessionId: "s1", project: "p", model: "constructor", costUsd: 4 },
  ];
  const m = anModelMedians(rows);
  assert.equal(m.opus, 3);
  assert.equal(m.constructor, 4);
});

test("AN_COPY: the workspaces table has seven columns, Host · Box being one; the Models Sessions tooltip is the plan's wording", () => {
  assert.deepEqual(AN_COPY.workspaces.columns, ["Workspace", "API value", "Sessions", "Host · Box", "Model mix", "Median / session", "Cache hit"]);
  assert.equal(AN_COPY.workspaces.columns.length, 7);
  assert.equal(AN_COPY.models.sessionsTitle, "A session that used several models counts once in each.");
});

// ---- Analytics v3, the page: Where, the views, sessions that open (Task 10) ----

test("anSessionRow: a row with a liveId is clickable, a row without one is not", () => {
  const base = { sid: "7f3a91c2", day: "2026-11-26", project: "-home-dev-x", model: "claude-opus-5-5", tokens: 10, cost: 1, prompts: 2 };
  assert.equal(anSessionRow({ ...base, liveId: "s-123" }).clickable, true);
  assert.equal(anSessionRow({ ...base, liveId: "s-123" }).liveId, "s-123");
  assert.equal(anSessionRow({ ...base, liveId: "" }).clickable, false);
  assert.equal(anSessionRow(base).clickable, false);
  assert.equal(anSessionRow({ ...base, liveId: undefined }).clickable, false);
});

test("topSessionsByCost: a session carries its workspace, runtime, profile, branch and liveId from the rows that have them", () => {
  const rows = [
    { sessionId: "S1xxxxxxxx", project: "p", day: "2026-11-01", model: "a", costUsd: 2, prompts: 1, workspace: "", runtime: "", branch: "" },
    { sessionId: "S1xxxxxxxx", project: "p", day: "2026-11-02", model: "a", costUsd: 3, prompts: 1, workspace: "ws", runtime: "box", profile: "prd", branch: "feat/x", liveId: "live-1" },
    { sessionId: "S2xxxxxxxx", project: "p", day: "2026-11-02", model: "a", costUsd: 1, prompts: 1 },
  ];
  const [a, b] = topSessionsByCost(rows, 10);
  assert.deepEqual([a.workspace, a.runtime, a.profile, a.branch, a.liveId], ["ws", "box", "prd", "feat/x", "live-1"]);
  assert.deepEqual([b.workspace, b.runtime, b.profile, b.branch, b.liveId], ["", "", "", "", ""]);
});

test("anWhereText: host, box with its profile, box with none, a session with no runtime", () => {
  assert.equal(anWhereText("host", ""), "host");
  assert.equal(anWhereText("box", "prd"), "box · prd");
  assert.equal(anWhereText("box", ""), "box · unnamed");
  assert.equal(anWhereText("", ""), "unknown");
  assert.equal(anSessionRow({ sid: "a", project: "p", model: "m", runtime: "box", profile: "dev" }).box, true);
  assert.equal(anSessionRow({ sid: "a", project: "p", model: "m", runtime: "host" }).box, false);
});

test("anWhereLabel: the option's label, then its window's API value", () => {
  assert.equal(anWhereLabel({ label: "Box · prd", cost: 2100 }), "Box · prd · $2.1k");
  assert.equal(anWhereLabel({ label: "Box · prd", costUsd: 2100 }), "Box · prd · $2.1k", "the API's own field name");
  assert.equal(anWhereLabel({ label: "All", costUsd: 0 }), "All · $0.00");
});

test("anWhereOptions: one entry per API option; a chosen key the window no longer lists stays selectable at $0.00", () => {
  const opts = [{ key: "", label: "All", costUsd: 4300 }, { key: "host", label: "Host", costUsd: 1300 }, { key: "box:prd", label: "Box · prd", costUsd: 2100 }];
  assert.deepEqual(anWhereOptions(opts, ""), [{ key: "", text: "All · $4.3k" }, { key: "host", text: "Host · $1.3k" }, { key: "box:prd", text: "Box · prd · $2.1k" }]);
  assert.equal(anWhereOptions(opts, "box:prd").length, 3);
  const gone = anWhereOptions(opts, "box:old");
  assert.deepEqual(gone[3], { key: "box:old", text: "Box · old · $0.00" });
  assert.deepEqual(anWhereOptions([], ""), [{ key: "", text: "All" }], "before the first load there is still All");
  assert.deepEqual(anWhereOptions(undefined, "host").map((o) => o.key), ["", "host"]);
});

test("anTabKey: the five views, and the old projects and tools keys still open Workspaces and Cost drivers", () => {
  for (const k of ["overview", "workspaces", "drivers", "sessions", "models"]) assert.equal(anTabKey(k), k);
  assert.equal(anTabKey("projects"), "workspaces");
  assert.equal(anTabKey("tools"), "drivers");
  assert.equal(anTabKey("nonsense"), "overview");
  assert.equal(anTabKey(undefined), "overview");
  assert.equal(anTabKey("__proto__"), "overview");
});

test("anDeltaParts: the figure and the window it is against split apart", () => {
  assert.deepEqual(anDeltaParts("▲ 12% vs the 30 days before"), { lead: "▲ 12%", rest: " vs the 30 days before" });
  assert.deepEqual(anDeltaParts("▼ 0.4 pt"), { lead: "▼ 0.4 pt", rest: "" });
});

test("anPerPrompt: dollars per prompt, three decimals under a cent, a dash with no prompts", () => {
  assert.equal(anPerPrompt(42, 100), "$0.42");
  assert.equal(anPerPrompt(0.4, 100), "$0.004");
  assert.equal(anPerPrompt(5, 0), "—");
});

test("anModelTableRow: a model's cells; other (unpriced) has dashes for every value and keeps its sessions and tokens", () => {
  const rows = collapseZeroCost(normModels([
    { model: "claude-opus-5-5", input: 40, output: 10, cacheRead: 950, cacheCreation: 10, prompts: 100, sessions: 12, costUsd: 30 },
    { model: "claude-fable-5-1", input: 100, output: 5, cacheRead: 0, cacheCreation: 0, prompts: 2, sessions: 6, costUsd: 0 },
  ]));
  const fold = anModelFold(rows);
  const med = { "claude-opus-5-5": 2.31 };
  const opus = anModelTableRow(rows[0], fold, med);
  assert.deepEqual({ ...opus }, { other: false, cost: "$30.00", pct: "100%", sessions: "12", median: "$2.31", perPrompt: "$0.30", cache: "95.0%", tokens: "1k" });
  const other = anModelTableRow(rows[1], fold, med);
  assert.deepEqual({ ...other }, { other: true, cost: "—", pct: "—", sessions: "6", median: "—", perPrompt: "—", cache: "—", tokens: "105" });
  // a priced model with no median entry or no cache read shows dashes, not NaN
  const lone = anModelTableRow({ model: "m", cost: 1, sessions: 1, prompts: 0, tokens: 0, input: 0, cacheRead: 0, cacheCreation: 0 }, fold, {});
  assert.deepEqual([lone.median, lone.perPrompt, lone.cache], ["—", "—", "—"]);
});

test("anWorkspaceRows keeps the host and box costs the Overview's split bars draw", () => {
  const a = anWorkspaceRows(WS_RESP)[0];
  assert.deepEqual([a.hostCost, a.boxCost], [31, 69]);
});

// ---- Analytics v3, Task 11: the desktop Workspaces and Cost drivers views ----

const kid = (o) => ({ runtime: "host", profile: "", via: "", label: "host", path: "/w/acme", cost: 1, sessions: 1, median: 1, cacheHit: 0.5, ...o });
const wsRow = (children, o) => ({ name: "acme", path: "/w/acme", unmatched: false, cost: 10, sessions: 3, hostPct: 20, boxPct: 80, mix: [], median: 2, cacheHit: 0.9, children, ...o });

test("anWorkspaceRowModel: a row with several children is expandable, one with a single child (or none) is not", () => {
  const three = anWorkspaceRowModel(wsRow([kid(), kid({ label: "box · prd", runtime: "box", path: "/b/acme" }), kid({ label: "worktrees (2)", path: "/w/acme/.claude/worktrees/*" })]));
  assert.equal(three.expandable, true);
  assert.equal(three.children.length, 3);
  assert.equal(anWorkspaceRowModel(wsRow([kid()])).expandable, false);
  assert.equal(anWorkspaceRowModel(wsRow([])).expandable, false);
  assert.equal(anWorkspaceRowModel(wsRow([kid(), kid()])).expandable, true);
});

test("anWorkspaceRowModel: the row's cells are the strings the table prints", () => {
  const c = anWorkspaceRowModel(wsRow([], { cost: 1210, sessions: 1420, hostPct: 22, boxPct: 78, median: 1.92, cacheHit: 0.958 })).cells;
  assert.deepEqual([c.name, c.path, c.cost, c.sessions, c.split, c.median, c.cache], ["acme", "/w/acme", "$1.2k", "1,420", "22% · 78%", "$1.92", "95.8%"]);
  assert.equal(c.unmatched, false);
  const none = anWorkspaceRowModel(wsRow([], { cost: 0, sessions: 1, hostPct: 0, boxPct: 0, median: null, cacheHit: null })).cells;
  assert.deepEqual([none.split, none.median, none.cache], ["—", "—", "—"]);
  const un = anWorkspaceRowModel(wsRow([], { unmatched: true, path: "unmatched · folder no longer known" })).cells;
  assert.equal(un.unmatched, true);
  assert.equal(un.path, "unmatched · folder no longer known");
});

test("anWorkspaceRowModel: a box child says 'clone · {path}' whenever its path is not the workspace's, whatever its via says", () => {
  const m = anWorkspaceRowModel(wsRow([
    kid(),
    kid({ runtime: "box", label: "box · prd", via: "inplace", path: "/home/agent/acme-clone" }),
    kid({ runtime: "box", label: "box · unnamed", via: "clone", path: "/w/acme" }),
    kid({ label: "worktrees (2)", path: "/w/acme/.claude/worktrees/*" }),
  ]));
  assert.deepEqual(m.children.map((x) => [x.label, x.line, x.kind]), [
    ["host", "/w/acme", "host"],
    ["box · prd", "clone · /home/agent/acme-clone", "box"],
    ["box · unnamed", "", "box"],
    ["worktrees (2)", "/w/acme/.claude/worktrees/*", "other"],
  ]);
  const c = m.children[0];
  assert.deepEqual([c.cost, c.sessions, c.median, c.cache], ["$1.00", "1", "$1.00", "50.0%"]);
});

test("anWorkspaceTiles: count, host / box share of the API value, the costliest workspace", () => {
  const rows = [wsRow([], { name: "a", cost: 100, hostCost: 31, boxCost: 69 }), wsRow([], { name: "b", cost: 300, hostCost: 300, boxCost: 0 })];
  const t = anWorkspaceTiles(rows);
  assert.deepEqual(t.map((x) => x.label), ["Workspaces in this window", "Host · Box, share of API value", "Costliest workspace · b"]);
  assert.deepEqual(t.map((x) => x.value), ["2", "83% · 17%", "$300"]);
  const none = anWorkspaceTiles([]);
  assert.deepEqual(none.map((x) => x.value), ["0", "—", "—"]);
  assert.equal(none[2].label, "Costliest workspace");
});

const DRV = {
  total: 5000, coveredTotal: 4000,
  agent: [{ name: "general-purpose", costUsd: 3080 }],
  skill: [{ name: "s:one", costUsd: 100 }],
  plugin: [{ name: "culiops", costUsd: 61 }, { name: "superpowers", costUsd: 405 }],
  mcp: [{ server: "claude-design", costUsd: 61, tools: [] }, { server: "playwright", costUsd: 323, tools: [{ name: "browser_close", costUsd: 57 }] }],
};

test("anDriverTiles: the share of API value that ran in subagents, the costliest plugin and the costliest MCP server", () => {
  const t = anDriverTiles(DRV);
  assert.deepEqual(t.map((x) => x.value), ["77%", "$405", "$323"]);
  assert.deepEqual(t.map((x) => x.label), ["Of API value ran in subagents", "Costliest plugin · superpowers", "Costliest MCP server · playwright"]);
});

test("anDriverTiles: a kind with no rows has a dash; with no covered value every tile is a dash and nothing is NaN", () => {
  const t = anDriverTiles({ ...DRV, plugin: [] });
  assert.equal(t[1].value, "—");
  assert.equal(t[1].label, "Costliest plugin");
  assert.deepEqual(anDriverTiles({ ...DRV, agent: [] }).map((x) => x.value), ["—", "$405", "$323"]);
  const e = anDriverTiles({ total: 10, coveredTotal: 0, agent: [], skill: [], plugin: [], mcp: [] });
  assert.deepEqual(e.map((x) => x.value), ["—", "—", "—"]);
  assert.deepEqual(anDriverTiles(null).map((x) => x.value), ["—", "—", "—"]);
  assert.ok(!JSON.stringify(e).includes("NaN"));
});

test("anDriverCards / anDriverTiles: the API's fold row (other: N more) counts in the sums but is no name: no bar, never the costliest", () => {
  const resp = {
    total: 100, coveredTotal: 100,
    agent: [{ name: "Explore", costUsd: 10 }, { name: "other (60 more)", costUsd: 30, other: true }],
    skill: [], plugin: [{ name: "superpowers", costUsd: 5 }, { name: "other (9 more)", costUsd: 20, other: true }],
    mcp: [
      { server: "docs", costUsd: 8, tools: [{ name: "search", costUsd: 3 }, { name: "other (4 more)", costUsd: 4, other: true }] },
      { server: "other (7 more)", costUsd: 40, tools: [], other: true },
    ],
  };
  const r = anDriverCards(resp);
  const agent = r.cards[0], plugin = r.cards[2], mcp = r.cards[3];
  assert.deepEqual(agent.rows.map((x) => [x.name, x.cost, x.muted, !!x.other]), [
    ["Explore", 10, false, false], ["other (60 more)", 30, true, true], ["main agent (no subagent)", 60, true, false],
  ]);
  assert.equal(agent.max, 10, "the fold row sets no bar scale");
  assert.equal(plugin.max, 5);
  assert.deepEqual(mcp.rows.map((x) => [x.name, x.sub, x.muted]), [
    ["docs", false, false], ["search", true, false], ["other (4 more)", true, true], ["other (7 more)", false, true],
    ["outside any MCP tool", false, true],
  ]);
  assert.equal(mcp.rows[4].cost, 52, "the rest is covered minus every server row, fold included");
  assert.equal(mcp.max, 8);
  const t = anDriverTiles(resp);
  assert.deepEqual(t.map((x) => x.value), ["40%", "$5.00", "$8.00"], "subagent share counts the fold; costliest skips it");
  assert.deepEqual(t.map((x) => x.label), ["Of API value ran in subagents", "Costliest plugin · superpowers", "Costliest MCP server · docs"]);
});

test("anCoverageText: whole percent floored (never 100 for 0.996), '<1' for a sliver, nothing at full or no coverage", () => {
  assert.equal(anCoverageText(0.996), "Based on 99% of this window's API value: sessions whose transcripts are still on disk.");
  assert.match(anCoverageText(0.5), /^Based on 50% of/);
  assert.match(anCoverageText(0.29), /^Based on 29% of/, "0.29 * 100 is 28.999999999999996 in floating point");
  assert.match(anCoverageText(0.0004), /^Based on <1% of/);
  assert.match(anCoverageText(0.01), /^Based on 1% of/);
  assert.equal(anCoverageText(null), "");
  assert.equal(anCoverageText(1), "");
  assert.equal(anCoverageText(0), "");
});

// The two page builders on a fake document.
function anDraw(fn, data) {
  const { ctx, doc } = anPage(true);
  vm.runInContext("AN.data = " + JSON.stringify(data), ctx);
  const root = new Node("div", doc);
  ctx[fn](root);
  return { ctx, doc, root };
}
const allNodes = (n, out = []) => { for (const c of n.children) { out.push(c); allNodes(c, out); } return out; };
const trText = (tr) => tr.querySelectorAll("td").map((td) => td.textContent);

const WS_PAGE = () => ({
  models: ["opus", "haiku"],
  workspaces: anWorkspaceRows(WS_RESP),
});

test("anWorkspacesPage: tiles, the seven columns, a row per workspace, the footnote", () => {
  const { root } = anDraw("anWorkspacesPage", WS_PAGE());
  assert.deepEqual(root.querySelectorAll(".kpi-label").map((n) => n.textContent), ["Workspaces in this window", "Host · Box, share of API value", "Costliest workspace · acme"]);
  assert.deepEqual(root.querySelectorAll("th").map((n) => n.textContent), AN_COPY.workspaces.columns);
  assert.deepEqual(root.querySelectorAll("th").map((n) => n.className), ["", "num", "num", "", "", "num", "num"]);
  assert.equal(root.querySelectorAll("tr").length - 1, 2, "acme and old (children are not drawn closed)");
  assert.equal(root.querySelector(".an-foot").textContent, AN_COPY.workspaces.note);
});

test("anWorkspacesPage: the workspace cell is the name in mono with its path muted under it; an unmatched row is tagged and says why", () => {
  const { root } = anDraw("anWorkspacesPage", WS_PAGE());
  const rows = root.querySelectorAll("tr").slice(1);
  const a = rows[0], old = rows[1];
  assert.equal(a.querySelector(".an-wname").textContent, "acme");
  assert.ok(a.querySelector(".an-wname").className.includes("mono"));
  assert.equal(a.querySelector(".an-wpath").textContent, "/home/u2/acme");
  assert.equal(a.querySelector(".an-wtag"), null);
  assert.equal(old.querySelector(".an-wname").textContent, "old");
  assert.equal(old.querySelector(".an-wtag").textContent, "unmatched");
  assert.equal(old.querySelector(".an-wpath").textContent, "unmatched · folder no longer known");
  assert.deepEqual(trText(a).slice(1), ["$100", "4", "31% · 69%", "", "$25.00", "90.0%"]);
});

test("anWorkspacesPage: Host · Box and Model mix are mini bars: host --an-6 then box --an-1, models from the --an palette", () => {
  const { root } = anDraw("anWorkspacesPage", WS_PAGE());
  const a = root.querySelectorAll("tr")[1];
  const [split, mix] = a.querySelectorAll(".an-mini");
  assert.deepEqual(split.children.map((i) => [i.style.width, i.style.background]), [["31%", "var(--an-6)"], ["69%", "var(--an-1)"]]);
  assert.deepEqual(mix.children.map((i) => i.style.width), ["75%", "25%"]);
  assert.ok(mix.children.every((i) => /^var\(--an-[1-7]\)$/.test(i.style.background)), mix.children.map((i) => i.style.background).join());
  // a row with no cost draws an empty track
  const old = root.querySelectorAll("tr")[2];
  assert.equal(old.querySelectorAll(".an-mini").every((m) => m.children.length === 0), true);
});

test("anWorkspacesPage: the expand button is aria-expanded with ▸/▾, child rows follow its row, focus stays on it, a second press closes", () => {
  const { root, doc } = anDraw("anWorkspacesPage", WS_PAGE());
  const btn = root.querySelector("button");
  assert.equal(btn.getAttribute("aria-expanded"), "false");
  assert.equal(btn.textContent, "▸");
  assert.equal(root.querySelectorAll("button").length, 1, "only the row with two or more children has one");
  btn.focus();
  btn.click();
  assert.equal(btn.getAttribute("aria-expanded"), "true");
  assert.equal(btn.textContent, "▾");
  assert.equal(doc.activeElement, btn);
  const rows = root.querySelectorAll("tr");
  assert.equal(rows.length, 1 + 1 + 2 + 1, "head, acme, its two children, old");
  assert.ok(rows[2].className.includes("an-child") && rows[3].className.includes("an-child"));
  assert.deepEqual(trText(rows[2]), ["host/home/u2/acme", "$31.00", "1", "", "", "$31.00", "90.0%"]);
  assert.deepEqual(trText(rows[3]), ["box · workclone · /home/agent/acme", "$69.00", "3", "", "", "$19.00", "—"]);
  assert.equal(rows[4].querySelector(".an-wname").textContent, "old");
  btn.click();
  assert.equal(btn.getAttribute("aria-expanded"), "false");
  assert.equal(btn.textContent, "▸");
  assert.equal(root.querySelectorAll("tr").length, 3);
  assert.equal(doc.activeElement, btn);
});

test("anWorkspacesPage: names and paths are text, whatever they hold (a newline stays one text node, markup stays markup)", () => {
  const resp = { workspaces: [{ workspace: "/p/<img src=x onerror=1>", name: "a\nb<b>x</b>", unmatched: false, costUsd: 5, sessions: 1, hostCost: 5, boxCost: 0, byModel: { m: 5 }, cacheRead: 0, cacheDenom: 0, sessionCosts: [5],
    children: [{ runtime: "box", profile: "p\n<i>", via: "clone", label: "box · p\n<i>", path: "/c/<u>", costUsd: 2, sessions: 1, cacheRead: 0, cacheDenom: 0, sessionCosts: [2] }, { runtime: "host", profile: "", via: "", label: "host", path: "/p/<img src=x onerror=1>", costUsd: 3, sessions: 1, cacheRead: 0, cacheDenom: 0, sessionCosts: [3] }] }] };
  const { root } = anDraw("anWorkspacesPage", { models: ["m"], workspaces: anWorkspaceRows(resp) });
  root.querySelector("button").click();
  const nm = root.querySelector(".an-wname");
  assert.equal(nm.textContent, "a\nb<b>x</b>");
  assert.equal(nm.children.length, 0, "one text value, no child elements");
  assert.equal(root.querySelector(".an-wpath").textContent, "/p/<img src=x onerror=1>");
  assert.equal(allNodes(root).filter((n) => ["img", "b", "u"].includes(n.tag)).length, 0);
  const child = root.querySelectorAll(".an-child")[0];
  assert.equal(child.querySelector(".chip").textContent, "box · p\n<i>");
  assert.equal(child.querySelector(".an-wpath").textContent, "clone · /c/<u>");
});

test("the Workspaces and Cost drivers builders never use innerHTML", () => {
  const src = readStatic("analytics.js");
  for (const fn of ["anWorkspacesPage", "anDriversPage", "anDriverRow", "anWsChildRow"]) {
    const at = src.indexOf("function " + fn);
    assert.ok(at >= 0, fn);
    const end = src.indexOf("\n}\n", at);
    assert.ok(!/innerHTML|insertAdjacentHTML/.test(src.slice(at, end)), fn);
  }
});

const DRV_PAGE = (resp) => ({ drivers: anDriverCards(resp), driverTiles: anDriverTiles(resp) });

test("anDriversPage: three tiles, four cards in order with their captions, the footnote; no coverage line at full coverage", () => {
  const { root } = anDraw("anDriversPage", DRV_PAGE({ ...DRV, total: 4000 }));
  assert.deepEqual(root.querySelectorAll(".kpi-label").map((n) => n.textContent), ["Of API value ran in subagents", "Costliest plugin · superpowers", "Costliest MCP server · playwright"]);
  assert.deepEqual(root.querySelectorAll(".kpi-value").map((n) => n.textContent), ["77%", "$405", "$323"]);
  assert.equal(root.querySelector(".an-cov"), null);
  assert.deepEqual(root.querySelectorAll(".an-card h2").map((n) => n.textContent), ["Subagents", "Skills", "Plugins", "MCP"]);
  assert.deepEqual(root.querySelectorAll(".an-card .card-head .muted").map((n) => n.textContent), ["main agent vs subagents", "server → its tools"]);
  assert.equal(root.querySelectorAll(".an-dgrid .an-card").length, 4);
  assert.equal(root.querySelector(".an-foot").textContent, AN_COPY.drivers.note);
});

test("anDriversPage: under 100% coverage one muted line says so, floored (0.996 is 99%)", () => {
  const { root } = anDraw("anDriversPage", DRV_PAGE({ ...DRV, total: 4000 / 0.996 }));
  assert.equal(root.querySelector(".an-cov").textContent, "Based on 99% of this window's API value: sessions whose transcripts are still on disk.");
  const { root: r2 } = anDraw("anDriversPage", DRV_PAGE({ ...DRV, total: 4000 / 0.4 }));
  assert.match(r2.querySelector(".an-cov").textContent, /^Based on 40% of/);
});

test("anDriversPage: rows are name · bar · value · %; the muted last row has no bar fill; MCP tool rows are indented", () => {
  const { root } = anDraw("anDriversPage", DRV_PAGE(DRV));
  const cards = root.querySelectorAll(".an-dgrid .an-card");
  const agent = cards[0].querySelectorAll(".an-hrow");
  assert.equal(agent.length, 2);
  assert.deepEqual(agent[0].children.map((c) => c.textContent), ["general-purpose", "", "$3.1k", "77%"]);
  assert.equal(agent[0].querySelectorAll(".meter i").length, 1);
  assert.equal(agent[0].querySelector(".meter i").style.width, "100%");
  assert.deepEqual(agent[1].children.map((c) => c.textContent), ["main agent (no subagent)", "", "$920", "23%"]);
  assert.equal(agent[1].querySelectorAll(".meter i").length, 0);
  assert.ok(agent[1].className.includes("an-mut"));
  const mcp = cards[3].querySelectorAll(".an-hrow");
  assert.deepEqual(mcp.map((r) => r.children[0].textContent), ["claude-design", "playwright", "browser_close", "outside any MCP tool"]);
  assert.deepEqual(mcp.map((r) => r.className.includes("an-sub")), [false, false, true, false]);
  assert.equal(mcp[1].querySelector(".meter i").style.width, "100%");
  assert.equal(mcp[0].querySelector(".meter i").style.width.slice(0, 4), "18.8");
});

test("anDriversPage: a card with only its muted row draws no bar and divides by nothing", () => {
  const { root } = anDraw("anDriversPage", DRV_PAGE({ total: 10, coveredTotal: 10, agent: [], skill: [], plugin: [], mcp: [] }));
  const nodes = allNodes(root);
  assert.equal(nodes.filter((n) => n.tag === "i").length, 0);
  assert.ok(!nodes.some((n) => /NaN|Infinity/.test(JSON.stringify(n.style) + n.textContent)));
  assert.deepEqual(root.querySelectorAll(".kpi-value").map((n) => n.textContent), ["—", "—", "—"]);
});

test("anDriversPage: names are text, a newline stays one text node", () => {
  const resp = { total: 10, coveredTotal: 10, agent: [{ name: "a\nb<b>", costUsd: 4 }], skill: [], plugin: [], mcp: [{ server: "s<i>", costUsd: 1, tools: [{ name: "t\n<u>", costUsd: 1 }] }] };
  const { root } = anDraw("anDriversPage", DRV_PAGE(resp));
  const names = root.querySelectorAll(".an-hrow").map((r) => r.children[0]);
  assert.ok(names.some((n) => n.textContent === "a\nb<b>" && n.children.length === 0));
  assert.ok(names.some((n) => n.textContent === "t\n<u>" && n.children.length === 0));
  assert.equal(allNodes(root).filter((n) => ["b", "u"].includes(n.tag)).length, 0);
});

test("anDriversPage: no covered value shows the empty-state sentence and no tiles, bars or percentages", () => {
  const resp = { total: 10, coveredTotal: 0, agent: [], skill: [], plugin: [], mcp: [] };
  const { root } = anDraw("anDriversPage", DRV_PAGE(resp));
  assert.equal(root.querySelector(".an-empty").textContent, AN_COPY.drivers.empty);
  assert.equal(root.querySelector(".kpi-row"), null);
  assert.equal(root.querySelector(".an-card"), null);
  assert.ok(!/NaN|0%/.test(root.textContent));
});

test("anCoverageText: one ulp short of full coverage still says 99%, never 100%", () => {
  assert.match(anCoverageText(1 - Number.EPSILON), /^Based on 99% of/);
  assert.match(anCoverageText(0.9999999999999998), /^Based on 99% of/);
  assert.match(anCoverageText(0.999999999), /^Based on 99% of/);
});

test("anWorkspaceRowModel: an unmatched workspace's box child is compared with the real path, not the 'unmatched' sentence", () => {
  const row = anWorkspaceRows({ workspaces: [{
    workspace: "/gone/acme", name: "acme", unmatched: true, costUsd: 2, sessions: 2, hostCost: 0, boxCost: 2, byModel: {}, cacheRead: 0, cacheDenom: 0, sessionCosts: [1, 1],
    children: [
      { runtime: "box", profile: "p", via: "inplace", label: "box · p", path: "/gone/acme", costUsd: 1, sessions: 1, cacheRead: 0, cacheDenom: 0, sessionCosts: [1] },
      { runtime: "box", profile: "q", via: "clone", label: "box · q", path: "/clone/acme", costUsd: 1, sessions: 1, cacheRead: 0, cacheDenom: 0, sessionCosts: [1] },
    ] }] })[0];
  assert.equal(row.path, "unmatched · folder no longer known");
  assert.deepEqual(anWorkspaceRowModel(row).children.map((c) => c.line), ["", "clone · /clone/acme"]);
});


// ---- Task 8: the page says what is an estimate -------------------------------------------------------------------------

const EST_TITLE = "Includes $2.50 priced at this family's fallback rate: this model had no listed price when its messages were read.";

test("normModels maps estUsd to est (0 when absent) and collapseZeroCost sums it", () => {
  const rows = normModels([
    { model: "claude-opus-5-7", input: 1, output: 1, prompts: 1, sessions: 1, costUsd: 10, estUsd: 2.5 },
    { model: "claude-opus-5-5", input: 1, output: 1, prompts: 1, sessions: 1, costUsd: 4 },
    { model: "", input: 1, prompts: 1, sessions: 1, costUsd: 0 },
    { model: "<synthetic>", input: 1, prompts: 1, sessions: 1, costUsd: 0, estUsd: 0 },
  ]);
  assert.deepStrictEqual(rows.map((r) => [r.model, r.est]), [["claude-opus-5-7", 2.5], ["claude-opus-5-5", 0], ["", 0], ["<synthetic>", 0]]);
  const out = collapseZeroCost(rows);
  assert.strictEqual(out[out.length - 1].model, "other (unpriced)");
  assert.strictEqual(out[out.length - 1].est, 0);
  // the fold carries the sum of its members' estimates, whatever they are
  const folded = collapseZeroCost([{ model: "a", cost: 0, est: 1.25, tokens: 0 }, { model: "b", cost: 0, est: 0.5, tokens: 0 }]);
  assert.strictEqual(folded[0].est, 1.75);
});

test("anEstMark is the mark for a row with an estimated part, and nothing for a row without", () => {
  assert.strictEqual(anEstMark({ est: 2.5 }), "≈");
  assert.strictEqual(anEstMark({ est: 0 }), "");
  assert.strictEqual(anEstMark({}), "");
  assert.strictEqual(anEstMark(null), "");
});

test("anModelTableRow: an estimated row's dollar cell starts with the mark and carries the title; a row with estUsd 0 is as before", () => {
  const rows = collapseZeroCost(normModels([
    { model: "claude-opus-5-7", input: 40, output: 10, cacheRead: 950, cacheCreation: 10, prompts: 100, sessions: 12, costUsd: 10, estUsd: 2.5 },
    { model: "claude-opus-5-5", input: 40, output: 10, cacheRead: 950, cacheCreation: 10, prompts: 100, sessions: 12, costUsd: 30, estUsd: 0 },
    { model: "claude-fable-5-1", input: 100, output: 5, cacheRead: 0, cacheCreation: 0, prompts: 2, sessions: 6, costUsd: 0 },
  ]));
  const fold = anModelFold(rows);
  // rows are cost-descending: opus-5-5 ($30), opus-5-7 ($10), then other (unpriced)
  assert.deepStrictEqual(rows.map((r) => r.model), ["claude-opus-5-5", "claude-opus-5-7", "other (unpriced)"]);
  const [priced, plain, other] = rows.map((r) => anModelTableRow(r, fold, {}));
  assert.strictEqual(priced.cost, "$30.00");
  assert.ok(!("costTitle" in priced), "an unmarked row has no title");
  assert.strictEqual(plain.cost, "≈$10.00");
  assert.strictEqual(plain.costTitle, EST_TITLE);
  assert.strictEqual(other.cost, "—");
  assert.ok(!("costTitle" in other));
  assert.strictEqual(plain.pct, "25%", "the share is still of the whole figure");
});

test("the fold into other (unpriced) is unchanged by est: a $0 model stays folded and has no mark", () => {
  const rows = collapseZeroCost(normModels([
    { model: "a", prompts: 1, sessions: 1, costUsd: 5, estUsd: 1 },
    { model: "b", prompts: 2, sessions: 1, costUsd: 0 },
    { model: "c", prompts: 3, sessions: 2, costUsd: 0 },
  ]));
  assert.deepStrictEqual(rows.map((r) => r.model), ["a", "other (unpriced)"]);
  assert.strictEqual(rows[1].prompts, 5);
  assert.strictEqual(anModelTableRow(rows[1], anModelFold(rows), {}).cost, "—");
});

test("anPriceSourceLine: the page and the built-in table, one sentence per state", () => {
  assert.strictEqual(anPriceSourceLine({ source: "page", readAt: "2026-12-22", state: "ok" }), "Prices: Anthropic's pricing page, read 2026-12-22.");
  assert.strictEqual(anPriceSourceLine({ source: "page", readAt: "2026-12-22" }), "Prices: Anthropic's pricing page, read 2026-12-22.");
  assert.strictEqual(anPriceSourceLine({ source: "builtin", readAt: "2026-12-22", state: "unreachable" }),
    "Prices: built in (2026-12-22). Daily price check: Anthropic's pricing page could not be reached.");
  // never asked yet; asked and nothing newer than the built-in table
  assert.strictEqual(anPriceSourceLine({ source: "builtin", readAt: "2026-12-22", state: "" }), "Prices: built in (2026-12-22). The daily price check has not run yet.");
  assert.strictEqual(anPriceSourceLine({ source: "builtin", readAt: "2026-12-22", state: "ok" }),
    "Prices: built in (2026-12-22). Anthropic's pricing page was read and has nothing newer.");
  // the last good page table stays in use after a later failure: both sentences
  assert.strictEqual(anPriceSourceLine({ source: "page", readAt: "2026-12-20", state: "format_changed" }),
    "Prices: Anthropic's pricing page, read 2026-12-20. Daily price check: " + AN_COPY.price.states.format_changed);
});

test("anPriceSourceLine: no answer, no source, a missing date or a class this page does not know is still a plain line or nothing", () => {
  assert.strictEqual(anPriceSourceLine(null), "");
  assert.strictEqual(anPriceSourceLine({ from: "2026-10-05", to: "2026-11-01" }), "");
  assert.strictEqual(anPriceSourceLine({ source: "builtin", state: "off" }), "Prices: built in. Daily price check: " + AN_COPY.price.states.off);
  assert.strictEqual(anPriceSourceLine({ source: "page", state: "ok" }), "Prices: Anthropic's pricing page.");
  const odd = anPriceSourceLine({ source: "builtin", readAt: "2026-12-22", state: "some_new_class" });
  assert.ok(/^Prices: built in \(2026-12-22\)\. Daily price check: [A-Z a-z',.]+\.$/.test(odd) && !odd.includes("some_new_class"), odd);
});

test("every class in the Go list has a sentence, and every combination of source and state is a plain line", () => {
  const go = require("node:fs").readFileSync(require("node:path").join(__dirname, "..", "..", "modelcatalog", "cache.go"), "utf8");
  const classes = [...go.matchAll(/^\s*Class\w+\s*=\s*"([a-z_]+)"/gm)].map((m) => m[1]);
  assert.ok(classes.length >= 8 && classes.includes("format_changed") && classes.includes("ok"), "the class constants were read: " + classes);
  for (const c of classes) {
    if (c === "ok") continue; // ok is not a failure: it has no failure sentence
    const s = AN_COPY.price.states[c];
    assert.ok(typeof s === "string" && /^[^.]+\.$/.test(s) && !(c.includes("_") && s.includes(c)), c + " has one plain sentence: " + s);
  }
  assert.deepStrictEqual(Object.keys(AN_COPY.price.states).sort(), classes.filter((c) => c !== "ok").sort(), "no sentence for a class Go does not have");
  for (const source of ["page", "builtin"]) {
    for (const state of ["", ...classes]) {
      for (const readAt of ["2026-12-22", ""]) {
        const line = anPriceSourceLine({ source, readAt, state, estUsd: 0 });
        assert.ok(line.startsWith("Prices: ") && line.length > 12 && !/undefined|null|\[object/.test(line), JSON.stringify({ source, state, readAt }) + ": " + line);
        if (state.includes("_")) assert.ok(!line.includes(state), "never the raw class: " + line);
      }
    }
  }
});

test("anRangeEstLine: nothing when no part of the range is an estimate, one sentence when some is", () => {
  assert.strictEqual(anRangeEstLine({ estUsd: 0 }), "");
  assert.strictEqual(anRangeEstLine({}), "");
  assert.strictEqual(anRangeEstLine(null), "");
  assert.strictEqual(anRangeEstLine({ estUsd: 3.2 }), "≈ $3.20 of this range was priced at a fallback rate. See Models.");
  assert.strictEqual(anRangeEstLine({ estUsd: 1234 }), "≈ $1.2k of this range was priced at a fallback rate. See Models.");
});

test("an estimate under half a cent shows no mark, no row title and no range line; from half a cent it shows all three with $0.01", () => {
  assert.strictEqual(anEstMark({ est: 0.004 }), "");
  assert.strictEqual(anEstMark({ est: 0.006 }), "≈");
  assert.strictEqual(anRangeEstLine({ estUsd: 0.004 }), "");
  assert.strictEqual(anRangeEstLine({ estUsd: 0.006 }), "≈ $0.01 of this range was priced at a fallback rate. See Models.");
  const row = (est) => anModelTableRow({ model: "claude-opus-5-7", cost: 10, est, sessions: 1, prompts: 1, tokens: 10 }, { totalCost: 10 }, {});
  const tiny = row(0.004);
  assert.strictEqual(tiny.cost, "$10.00");
  assert.ok(!("costTitle" in tiny), "no title under half a cent");
  const small = row(0.006);
  assert.strictEqual(small.cost, "≈$10.00");
  assert.ok(small.costTitle.includes("$0.01"), small.costTitle);
});

// --- UI simplify slice E: Sessions (U7) ------------------------------------------------------------------------

const sess = (o) => Object.assign({ sid: "aaaaaaaa", day: "2026-12-22", project: "-h-u-repo", workspace: "/h/u/repo", runtime: "host", profile: "", branch: "main", liveId: "", model: "mixed", tokens: 1, cost: 10, prompts: 3 }, o);
const sessPage = (top, count) => anDraw("anSessionsPage", { topSessions: top, sessionCount: count === undefined ? top.length : count, median: 1 }).root;
const heads = (root) => root.querySelectorAll("th").map((n) => n.textContent);
const caption = (root) => root.querySelectorAll(".card-head span").map((n) => n.textContent);
const bodyRows = (root) => root.querySelectorAll("tr").slice(1);

test("anSessionsPage: a row is its workspace and branch, the id in the tooltip; where and model said once when every row agrees", () => {
  const root = sessPage([sess({ sid: "0c51b269", cost: 200 }), sess({ sid: "48bf6157", day: "2026-12-11", branch: "fix/x", cost: 100 })]);
  assert.deepEqual(heads(root), ["Session", "Last day", "Prompts", "Share of the costliest", "API value"]);
  assert.equal(caption(root)[0], "All ran on the host with more than one model");
  const [a, b] = bodyRows(root);
  assert.equal(a.querySelector(".an-sname").textContent, "repo main");
  assert.equal(b.querySelector(".an-sname").textContent, "repo fix/x");
  assert.match(a.querySelector(".an-sname").getAttribute("title"), /^Session 0c51b269\n\/h\/u\/repo\nBranch main$/);
  assert.equal(a.getAttribute("title"), "Session 0c51b269");
  assert.deepEqual([a, b].map((r) => r.querySelector(".meter i").style.width), ["100%", "50%"], "the bar is the share of the costliest");
  const barHead = root.querySelector("th.an-c-bar");
  assert.equal(barHead.querySelector("span.sr-only").textContent, "Share of the costliest", "the bar column has a name, unseen");
});

test("anSessionsPage: a column whose rows differ stays; each of Where and Model on its own", () => {
  const where = sessPage([sess({}), sess({ sid: "b", runtime: "box", profile: "prd", branch: "x" })]);
  assert.deepEqual(heads(where), ["Session", "Last day", "Where", "Prompts", "Share of the costliest", "API value"]);
  assert.equal(caption(where)[0], "All used more than one model");
  assert.equal(bodyRows(where)[1].querySelector(".chip").textContent, "box · prd");
  const model = sessPage([sess({}), sess({ sid: "b", model: "claude-opus-5-5", branch: "x" })]);
  assert.deepEqual(heads(model), ["Session", "Last day", "Model", "Prompts", "Share of the costliest", "API value"]);
  assert.equal(caption(model)[0], "All ran on the host");
  const both = sessPage([sess({}), sess({ sid: "b", model: "claude-opus-5-5", runtime: "", branch: "x" })]);
  assert.deepEqual(heads(both), ["Session", "Last day", "Where", "Model", "Prompts", "Share of the costliest", "API value"]);
  assert.deepEqual(caption(both), ["click a row to open the session"]);
});

test("anAllRanText: the words for every agreed value, and nothing when neither agrees", () => {
  const { ctx } = anPage(true);
  const t = (where, model, n = 2) => ctx.anAllRanText(where, model, n);
  assert.equal(t("box · prd", "opus-5-5"), "All ran in a box (prd) with opus-5-5");
  assert.equal(t("box · unnamed", null), "All ran in a box with no project name");
  assert.equal(t("unknown", "mixed"), "All used more than one model; where they ran is not recorded");
  assert.equal(t("unknown", null), "Where they ran is not recorded");
  assert.equal(t("host", "(unknown)"), "All ran on the host with no model recorded");
  assert.equal(t(null, "(unknown)"), "No model is recorded for them");
  assert.equal(t(null, "(unknown)", 1), "No model is recorded for it");
  assert.equal(t("unknown", "(unknown)", 1), "No model is recorded for it; where they ran is not recorded".replace("they ran", "it ran"));
  assert.equal(t("unknown", null, 1), "Where it ran is not recorded");
  assert.equal(t("host", null, 1), "It ran on the host");
  assert.equal(t(null, null), "");
});

test("anSessionsPage: two sessions of one workspace, branch and day show their ids; different days need none", () => {
  const same = sessPage([sess({ sid: "11111111" }), sess({ sid: "22222222" }), sess({ sid: "33333333", day: "2026-12-01" })]);
  assert.deepEqual(bodyRows(same).map((r) => r.querySelector(".an-sname").textContent), ["repo main 11111111", "repo main 22222222", "repo main"]);
});

test("anSessionsPage: the table says how many it holds, and an empty window is a line, not headings", () => {
  const title = (root) => root.querySelector("h2").textContent;
  const many = Array.from({ length: 18 }, (_, i) => sess({ sid: "s" + i, branch: "b" + i }));
  assert.equal(title(sessPage(many, 163)), "18 costliest sessions");
  assert.equal(title(sessPage(many, 18)), "All 18 sessions, costliest first");
  assert.equal(title(sessPage([sess({})])), "1 session");
  const none = sessPage([]);
  assert.equal(none.querySelector("table"), null);
  assert.equal(none.querySelector(".an-empty").textContent, "No sessions in this window.");
});

// --- UI simplify slice E: Cost drivers (U8) --------------------------------------------------------------------

const named = (n, from = 100) => Array.from({ length: n }, (_, i) => ({ name: "n" + i, costUsd: from - i }));
const drvPage = (over) => anDraw("anDriversPage", DRV_PAGE(Object.assign({ total: 10000, coveredTotal: 10000, agent: [], skill: [], plugin: [], mcp: [] }, over)));
const card = (root, i) => root.querySelectorAll(".an-dgrid .an-card")[i];
const shown = (c) => c.querySelectorAll(".an-hrow").filter((r) => { for (let n = r; n && n !== c; n = n.parentNode) if (n.hidden) return false; return true; }).map((r) => r.children[0].textContent);

test("anDriversPage: the top 5, then one button for the rest with their sum; the server's other row and the rest row stay", () => {
  const { root, ctx } = drvPage({ skill: named(8).concat({ name: "other (4 more)", costUsd: 50, other: true }) });
  const c = card(root, 1);
  const btn = c.querySelector("button");
  assert.equal(btn.getAttribute("aria-expanded"), "false");
  assert.equal(btn.getAttribute("type"), null);
  assert.equal(btn.type, "button");
  assert.equal(btn.textContent, "3 more, " + ctx.usd(95 + 94 + 93) + " together", "n5 n6 n7, not the server's other");
  assert.deepEqual(shown(c), ["n0", "n1", "n2", "n3", "n4", "other (4 more)", "outside any skill"]);
  btn.click();
  assert.equal(btn.getAttribute("aria-expanded"), "true");
  assert.deepEqual(shown(c), ["n0", "n1", "n2", "n3", "n4", "n5", "n6", "n7", "other (4 more)", "outside any skill"]);
  assert.equal(c.querySelector("button"), btn, "the same button, so it keeps focus");
  // A repaint (a Where or range change) keeps the card open, and only that card.
  const again = new Node("div", root.doc);
  ctx.anDriversPage(again);
  assert.equal(card(again, 1).querySelector("button").getAttribute("aria-expanded"), "true");
  assert.equal(shown(card(again, 1)).length, 10);
  card(again, 1).querySelector("button").click();
  assert.equal(shown(card(again, 1)).length, 7);
});

test("anDriversPage: a single remaining row is shown, not folded; five or fewer have no button", () => {
  for (const n of [0, 5, 6]) {
    const { root } = drvPage({ plugin: named(n) });
    assert.equal(card(root, 2).querySelector("button"), null, n + " rows");
    assert.equal(shown(card(root, 2)).length, n + 1);
  }
  assert.ok(card(drvPage({ plugin: named(7) }).root, 2).querySelector("button"));
});

test("anDriversPage: MCP folds whole servers with their tools; the sum is the servers' cost, tools not added twice", () => {
  const mcp = named(5, 100).map((x) => ({ server: x.name, costUsd: x.costUsd, tools: [] }))
    .concat({ server: "s6", costUsd: 7, tools: [{ name: "t1", costUsd: 4 }, { name: "t2", costUsd: 3 }] });
  const { root, ctx } = drvPage({ mcp });
  const c = card(root, 3);
  assert.equal(c.querySelector("button").textContent, "1 more, " + ctx.usd(7) + " together", "one server, but three rows: folded");
  assert.ok(!shown(c).includes("t1"));
  c.querySelector("button").click();
  assert.deepEqual(shown(c).slice(5, 8), ["s6", "t1", "t2"]);
});

test("anDriversPage: a server's tools fold like the names do, on their own button, which a repaint keeps open", () => {
  const tools = named(8, 40).concat({ name: "other tools", costUsd: 1, other: true });
  const { root, ctx } = drvPage({ mcp: [{ server: "pw", costUsd: 400, tools }, { server: "gh", costUsd: 9, tools: named(2, 5) }] });
  const c = card(root, 3);
  assert.equal(c.querySelectorAll("button").length, 1, "two servers and two tools need none");
  const btn = c.querySelector("button");
  assert.equal(btn.textContent, "3 more tools, " + ctx.usd(35 + 34 + 33) + " together");
  assert.deepEqual(shown(c), ["pw", "n0", "n1", "n2", "n3", "n4", "other tools", "gh", "n0", "n1"].concat(shown(c).slice(10)));
  btn.click();
  assert.deepEqual(shown(c).slice(0, 10), ["pw", "n0", "n1", "n2", "n3", "n4", "n5", "n6", "n7", "other tools"]);
  const again = new Node("div", root.doc);
  ctx.anDriversPage(again);
  assert.equal(card(again, 3).querySelector("button").getAttribute("aria-expanded"), "true");
});

test("anSessionsPage: the cost bar is a block, so the kit's height applies to it inside a cell", () => {
  const m = sessPage([sess({})]).querySelector(".meter");
  assert.equal(m.tag, "div");
  assert.equal(m.children[0].style.width, "100%");
});
