"use strict";
const test = require("node:test");
const assert = require("node:assert");
const { acctOptionLabel, acctBestLimits } = require("../static/accounts.js");

// acctBestLimits: readings with one resets_at are one quota, and the newest of
// them counts (#486). Of quotas with different resets_at (#78) each window shows
// the HIGHEST current reading still inside its window, the most constraining
// limit. A reading a usage reset outdated is not current (#417).
const NOW = 1000;
const win = (pct, resets) => ({ used_percentage: pct, resets_at: resets });

test("acctBestLimits per-account case: a fresh higher top level wins over an older bucket", () => {
  const lim = {
    updated_at: 990, five_hour: win(40, 5000), seven_day: win(80, 9000),
    by_model: { opus: { updated_at: 900, five_hour: win(30, 5000), seven_day: win(70, 9000) } },
  };
  const b = acctBestLimits(lim, NOW);
  assert.equal(b.five_hour.used_percentage, 40);
  assert.equal(b.seven_day.used_percentage, 80);
  assert.equal(b.updated_at, 990); // both windows come from the top-level reading
});

test("acctBestLimits per-model case: an older bucket still in its window beats a fresh lower top level", () => {
  // opus session wrote last (top level); the haiku bucket reported 94% for the week.
  const lim = {
    updated_at: 990, five_hour: win(9, 5000), seven_day: win(76, 9000),
    by_model: {
      opus: { updated_at: 990, five_hour: win(9, 5000), seven_day: win(76, 9000) },
      haiku: { updated_at: 700, five_hour: win(0, 4000), seven_day: win(94, 8000) },
    },
  };
  const b = acctBestLimits(lim, NOW);
  assert.equal(b.five_hour.used_percentage, 9);
  assert.equal(b.seven_day.used_percentage, 94);
  assert.equal(b.seven_day.resets_at, 8000); // the winning reading's own reset time
  assert.equal(b.updated_at, 700);           // age is the oldest reading shown
});

test("acctBestLimits ignores a reading whose window has already reset", () => {
  const lim = {
    updated_at: 990, five_hour: win(9, 5000), seven_day: win(76, 9000),
    by_model: { haiku: { updated_at: 100, five_hour: win(99, 900), seven_day: win(94, NOW) } },
  };
  const b = acctBestLimits(lim, NOW);
  assert.equal(b.five_hour.used_percentage, 9);
  assert.equal(b.seven_day.used_percentage, 76);
  assert.equal(b.updated_at, 990);
});

test("acctBestLimits uses a live bucket when the top level has reset, and keeps a reset window when none is live", () => {
  const live = { updated_at: 990, five_hour: win(50, 500), by_model: { haiku: { updated_at: 800, five_hour: win(20, 5000) } } };
  assert.equal(acctBestLimits(live, NOW).five_hour.used_percentage, 20);
  // nothing live: the window is returned as is, so the meter renders it as reset
  const dead = { updated_at: 990, five_hour: win(50, 500), by_model: { haiku: { updated_at: 800, five_hour: win(20, 600) } } };
  const d = acctBestLimits(dead, NOW);
  assert.equal(d.five_hour.used_percentage, 50);
  assert.equal(d.five_hour.resets_at, 500);
});

test("acctBestLimits: a bucket without a window does not invent it; legacy and absent data pass through", () => {
  const lim = { updated_at: 990, five_hour: win(9, 5000), by_model: { opus: { updated_at: 990, five_hour: win(9, 5000) } } };
  assert.equal(acctBestLimits(lim, NOW).seven_day, undefined);
  const legacy = { updated_at: 5, five_hour: win(1, 9000) };
  assert.equal(acctBestLimits(legacy, NOW), legacy);
  assert.equal(acctBestLimits(null, NOW), null);
});

test("acctBestLimits tolerates malformed buckets", () => {
  const lim = { updated_at: 990, five_hour: win(9, 5000), by_model: { a: null, b: "x", c: { five_hour: { used_percentage: "9" } } } };
  assert.equal(acctBestLimits(lim, NOW).five_hour.used_percentage, 9);
});

test("acctOptionLabel (the spawn picker) shows the same reading as the header", () => {
  const lim = {
    updated_at: NOW - 10, five_hour: win(9, 5000), seven_day: win(76, 9000),
    by_model: { haiku: { updated_at: NOW - 60, five_hour: win(0, 4000), seven_day: win(94, 8000) } },
  };
  assert.equal(acctOptionLabel("work", lim, NOW), "work · 5h 9% · wk 94%");
});

// The daemon remembers the readings it has seen per window (limits.seen), because
// the host file only ever holds the last writer's numbers: opus 76% one moment,
// haiku 94% the next. The client shows the highest live one of them.
const seen = (pct, resets, at) => ({ used_percentage: pct, resets_at: resets, updated_at: at });

test("acctBestLimits shows the highest remembered live reading, whichever model wrote the file last", () => {
  const seenLim = { five_hour: [seen(9, 5000, 990)], seven_day: [seen(94, 8000, 700), seen(76, 9000, 990)] };
  // the file currently holds the opus-like numbers...
  const opusLast = { updated_at: 990, five_hour: win(9, 5000), seven_day: win(76, 9000), seen: seenLim };
  // ...or the haiku-like ones: the same answer either way
  const haikuLast = { updated_at: 700, five_hour: win(0, 4000), seven_day: win(94, 8000), seen: seenLim };
  for (const lim of [opusLast, haikuLast]) {
    const b = acctBestLimits(lim, NOW);
    assert.equal(b.seven_day.used_percentage, 94);
    assert.equal(b.seven_day.resets_at, 8000);
    assert.equal(b.five_hour.used_percentage, 9);
    assert.equal(b.updated_at, 700);
  }
});

test("acctBestLimits ignores a remembered reading whose window has reset", () => {
  const lim = { updated_at: 990, seven_day: win(76, 9000), seen: { seven_day: [seen(94, NOW, 700), seen(76, 9000, 990)] } };
  assert.equal(acctBestLimits(lim, NOW).seven_day.used_percentage, 76);
});

test("acctBestLimits copes with a malformed seen block", () => {
  const lim = { updated_at: 990, seven_day: win(76, 9000), seen: { seven_day: [null, "x", { used_percentage: "9" }] } };
  assert.equal(acctBestLimits(lim, NOW).seven_day.used_percentage, 76);
  assert.equal(acctBestLimits({ updated_at: 1, seven_day: win(5, 9000), seen: 3 }, NOW).seven_day.used_percentage, 5);
});

test("acctOptionLabel (the spawn picker) uses the remembered readings too", () => {
  const lim = { updated_at: NOW - 10, five_hour: win(9, 5000), seven_day: win(76, 9000), seen: { seven_day: [seen(94, 8000, NOW - 60), seen(76, 9000, NOW - 10)] } };
  assert.equal(acctOptionLabel("default", lim, NOW), "default · 5h 9% · wk 94%");
});

// #417: usage does not only rise within a window. A usage reset either zeroes the
// counters and keeps resets_at, or starts a new window with a later resets_at;
// the highest live reading then kept the pre-reset weekly 95% for days. Per
// resets_at the newest reading counts, and a reading taken before a newer
// reading's window began is dropped. Realistic times: window lengths matter here.
const T = 1_800_000_000, H = 3600, D = 86400;

test("acctBestLimits after a reset that keeps resets_at: the newer, lower reading wins, with its own age", () => {
  const unnamed = { updated_at: T - 60, seven_day: win(1, T + 44 * H), seen: { seven_day: [seen(95, T + 44 * H, T - 12 * H)] } };
  const named = {
    updated_at: T - 60, model_family: "opus", seven_day: win(1, T + 44 * H),
    seen: { seven_day: [Object.assign(seen(95, T + 44 * H, T - 12 * H), { bucket: "opus" })] },
  };
  for (const lim of [unnamed, named]) {
    const b = acctBestLimits(lim, T);
    assert.equal(b.seven_day.used_percentage, 1);
    assert.equal(b.seven_day.updated_at, T - 60);
  }
});

test("acctBestLimits after a reset that starts a new window: a reading from before it began is dropped", () => {
  // The founder's meter, 2026-12-09: "5h 1% · 4h 44m left", "wk 95% · 1d 20h left · 12h old".
  const reset = T - 12 * H + 300;
  // Whole-hour resets_at: the reset at 00:50 gets its hour rounded down + 7d, and
  // the last pre-reset reading (00:40) is after that computed start. The host file
  // names no model, so the weekly hour of slack applies (founder 2026-12-09).
  const pre = T - 13 * H + 40 * 60, newR = T - 13 * H + 7 * D;
  const aligned = { updated_at: T - 60, seven_day: win(1, newR), seen: { seven_day: [seen(95, T + 44 * H, pre), seen(1, newR, T - 60)] } };
  assert.equal(acctBestLimits(aligned, T).seven_day.used_percentage, 1);
  const five = win(1, T + 4 * H + 44 * 60);
  const viaSeen = {
    updated_at: T - 60, five_hour: five, seven_day: win(1, reset + 7 * D),
    seen: { seven_day: [seen(95, T + 44 * H, T - 12 * H), seen(1, reset + 7 * D, T - 60)] },
  };
  const viaBucket = {
    updated_at: T - 60, five_hour: five, seven_day: win(1, reset + 7 * D),
    by_model: { haiku: { updated_at: T - 12 * H, seven_day: win(95, T + 44 * H) } }, // unused since the reset
  };
  for (const lim of [viaSeen, viaBucket]) {
    const b = acctBestLimits(lim, T);
    assert.equal(b.seven_day.used_percentage, 1);
    assert.equal(b.seven_day.resets_at, reset + 7 * D);
    assert.equal(b.seven_day.updated_at, T - 60);
    assert.equal(b.updated_at, T - 60);
  }
});

test("acctBestLimits drops a pre-reset five-hour reading the same way", () => {
  const reset = T - H + 300;
  const lim = { updated_at: T - 60, five_hour: win(2, reset + 5 * H), seen: { five_hour: [seen(80, T + 3 * H, T - H)] } };
  assert.equal(acctBestLimits(lim, T).five_hour.used_percentage, 2);
});

test("acctBestLimits #78 two buckets whose weeks begin hours apart: the higher live one still shows", () => {
  const weekH = T + 3 * D, weekO = T + 3 * D + 6 * H; // haiku began 4d ago, opus 6h later
  const buckets = {
    opus: { updated_at: T, seven_day: win(76, weekO) },
    haiku: { updated_at: T - H, seven_day: win(94, weekH) },
  };
  const opusLast = { updated_at: T, seven_day: win(76, weekO), by_model: buckets };
  const haikuLast = { updated_at: T - H, seven_day: win(94, weekH), by_model: buckets };
  const viaSeen = { updated_at: T, seven_day: win(76, weekO), seen: { seven_day: [seen(94, weekH, T - H), seen(76, weekO, T)] } };
  for (const lim of [opusLast, haikuLast, viaSeen]) {
    const b = acctBestLimits(lim, T);
    assert.equal(b.seven_day.used_percentage, 94);
    assert.equal(b.seven_day.resets_at, weekH);
  }
});

test("acctBestLimits: a bucket reading from between two buckets' week starts is dropped until that bucket reports again", () => {
  // The price of the rule: such a reading cannot be told from a pre-reset one.
  const weekH = T + 3 * D, weekO = T + 3 * D + 6 * H;
  const gap = T - 4 * D + 3 * H; // after weekH began, before weekO did
  const lim = { updated_at: T, seven_day: win(20, weekO), by_model: { haiku: { updated_at: gap, seven_day: win(30, weekH) } } };
  assert.equal(acctBestLimits(lim, T).seven_day.used_percentage, 20);
  lim.by_model.haiku = { updated_at: T + 5, seven_day: win(31, weekH) };
  assert.equal(acctBestLimits(lim, T + 5).seven_day.used_percentage, 31);
});

test("acctBestLimits: two equally new readings of one bucket and resets_at show the higher", () => {
  const lim = { updated_at: T, model_family: "opus", seven_day: win(70, T + 3 * D), by_model: { opus: { updated_at: T, seven_day: win(77, T + 3 * D) } } };
  assert.equal(acctBestLimits(lim, T).seven_day.used_percentage, 77);
});

const named = (pct, resets, at, bucket) => Object.assign(seen(pct, resets, at), { bucket });

// #486, measured 2026-12-24: the models share one weekly counter, and a usage
// reset keeps resets_at. Readings with one resets_at are one quota, whichever
// model wrote them, so the newest counts; Fable's 78% from before the reset
// stayed on the meter until its week ended, because Fable was not used since.
const at486 = (iso) => Date.parse(iso) / 1000;
const W486 = at486("2026-12-25T13:00:00Z"), FABLE_AT = at486("2026-12-22T05:16:00Z"), OPUS_AT = at486("2026-12-24T02:18:00Z");
const NOW486 = OPUS_AT + 60;

test("acctBestLimits #486: a reset seen by one model shows, though another model was not used since", () => {
  const top = { updated_at: OPUS_AT, model_family: "opus", seven_day: win(28, W486) };
  const buckets = { opus: { updated_at: OPUS_AT, seven_day: win(28, W486) }, "claude-fable-5-2": { updated_at: FABLE_AT, seven_day: win(78, W486) } };
  const seenBoth = { seven_day: [named(78, W486, FABLE_AT, "claude-fable-5-2"), named(28, W486, OPUS_AT, "opus")] };
  const states = {
    file: Object.assign({ by_model: buckets }, top),
    seen: Object.assign({ seen: seenBoth }, top),
    "unnamed top level": { updated_at: OPUS_AT, seven_day: win(28, W486), by_model: { "claude-fable-5-2": buckets["claude-fable-5-2"] } },
    // Two snapshots joined: the top level is not the newest reading.
    "older top level": { updated_at: FABLE_AT, model_family: "claude-fable-5-2", seven_day: win(78, W486), by_model: buckets },
  };
  for (const [name, lim] of Object.entries(states)) {
    const b = acctBestLimits(lim, NOW486);
    assert.equal(b.seven_day.used_percentage, 28, name);
    assert.equal(b.seven_day.updated_at, OPUS_AT, name);
    assert.equal(acctOptionLabel("work", lim, NOW486), "work · wk 28%", name);
  }
});

test("acctBestLimits #486: five-hour readings with one resets_at are one quota too", () => {
  const r = T + 2 * H;
  const lim = { updated_at: T, model_family: "opus", five_hour: win(3, r), by_model: { haiku: { updated_at: T - H, five_hour: win(80, r) } } };
  assert.equal(acctBestLimits(lim, T).five_hour.used_percentage, 3);
});

test("acctBestLimits #486: one resets_at follows the newest reading, and another resets_at still counts on its own", () => {
  const r = T + 3 * D, other = r + 6 * H;
  const lim = {
    updated_at: T, model_family: "opus", seven_day: win(28, r),
    by_model: { fable: { updated_at: T - D, seven_day: win(78, r) }, haiku: { updated_at: T - H, seven_day: win(40, other) } },
  };
  assert.equal(acctBestLimits(lim, T).seven_day.used_percentage, 40);
  assert.equal(acctBestLimits(lim, T).seven_day.resets_at, other);
  lim.by_model.fable = { updated_at: T + 60, seven_day: win(41, r) };
  assert.equal(acctBestLimits(lim, T + 60).seven_day.used_percentage, 41);
});

test("acctBestLimits #486: a pre-reset reading from the reset's own hour stays dropped after another model reported", () => {
  // T is a whole hour: the reset at 00:50 got resets_at rounded down to T + 7d.
  // Haiku's own 3% drops its 95% from 00:10, though opus is newer than both.
  const oldR = T + 2 * D, newR = T + 7 * D, at = T + 3 * H;
  const lim = {
    updated_at: at, model_family: "opus", seven_day: win(3, newR),
    seen: { seven_day: [named(95, oldR, T + 600, "haiku"), named(3, newR, T + 2 * H, "haiku"), named(3, newR, at, "opus")] },
  };
  assert.equal(acctBestLimits(lim, at).seven_day.used_percentage, 3);
});

test("acctBestLimits: a whole-hour reset drops the same bucket's reading from the reset's own hour, not another bucket's", () => {
  const pre = T + 2400, at = T + 3600; // pre-reset at 00:40, reset at 00:50, new resets_at rounded down to 00:00 + 7d
  const oldR = T + 44 * H, newR = T + 7 * D;
  const lim = {
    updated_at: at, model_family: "opus", seven_day: win(1, newR),
    seen: { seven_day: [named(95, oldR, pre, "opus"), named(1, newR, at, "opus")] },
  };
  assert.equal(acctBestLimits(lim, at).seven_day.used_percentage, 1);
  lim.by_model = { haiku: { updated_at: pre - 60, seven_day: win(40, oldR) } };
  assert.equal(acctBestLimits(lim, at).seven_day.used_percentage, 40); // no slack across buckets
});

test("acctBestLimits known limit: a reset that keeps resets_at does not reach a bucket with another resets_at until it reports", () => {
  const rH = T + 2 * D, rO = T + 3 * D;
  const lim = {
    updated_at: T + 600, model_family: "opus", seven_day: win(1, rO),
    by_model: { opus: { updated_at: T + 600, seven_day: win(1, rO) }, haiku: { updated_at: T - H, seven_day: win(94, rH) } },
  };
  assert.equal(acctBestLimits(lim, T + 600).seven_day.used_percentage, 94);
  lim.by_model.haiku = { updated_at: T + 900, seven_day: win(0, rH) };
  assert.equal(acctBestLimits(lim, T + 900).seven_day.used_percentage, 1);
});

test("acctBestLimits: unnamed readings get the hour of slack on the weekly window only", () => {
  const weekA = T + 5 * D, weekB = T + 6 * D; // weeks began T-2d and T-1d
  const wk = { updated_at: T, seven_day: win(20, weekB), seen: { seven_day: [seen(30, weekA, T - D + 1800), seen(20, weekB, T)] } };
  assert.equal(acctBestLimits(wk, T).seven_day.used_percentage, 20); // first hour of the newer week: dropped
  const fiveA = T + 2 * H, fiveB = T + 4 * H; // began T-3h and T-1h
  const five = { updated_at: T, five_hour: win(10, fiveB), seen: { five_hour: [seen(30, fiveA, T - H + 1800), seen(10, fiveB, T)] } };
  assert.equal(acctBestLimits(five, T).five_hour.used_percentage, 30); // five-hour: no slack, kept
});
