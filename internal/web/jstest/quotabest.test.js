"use strict";
const test = require("node:test");
const assert = require("node:assert");
const { acctOptionLabel, acctBestLimits } = require("../static/accounts.js");

// acctBestLimits: whether the quota is per account or per model is not known, so
// each window shows the HIGHEST current reading still inside its window: per
// model it is the most constraining limit. A reading a usage reset outdated is
// not current (#417, at the end of this file).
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
  const viaSeen = { updated_at: T - 60, seven_day: win(1, T + 44 * H), seen: { seven_day: [seen(95, T + 44 * H, T - 12 * H)] } };
  const viaBucket = { updated_at: T - 60, seven_day: win(1, T + 44 * H), by_model: { haiku: { updated_at: T - 12 * H, seven_day: win(95, T + 44 * H) } } };
  for (const lim of [viaSeen, viaBucket]) {
    const b = acctBestLimits(lim, T);
    assert.equal(b.seven_day.used_percentage, 1);
    assert.equal(b.seven_day.updated_at, T - 60);
  }
});

test("acctBestLimits after a reset that starts a new window: a reading from before it began is dropped", () => {
  // The founder's meter, 2026-12-09: "5h 1% · 4h 44m left", "wk 95% · 1d 20h left · 12h old".
  const reset = T - 12 * H + 300;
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

test("acctBestLimits: two equally new readings of one resets_at show the higher", () => {
  const lim = { updated_at: T, seven_day: win(70, T + 3 * D), by_model: { opus: { updated_at: T, seven_day: win(77, T + 3 * D) } } };
  assert.equal(acctBestLimits(lim, T).seven_day.used_percentage, 77);
});
