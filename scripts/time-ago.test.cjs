// Unit tests for History and Stats "ago" labels: node --test scripts/time-ago.test.cjs
const test = require("node:test");
const assert = require("node:assert/strict");
const TimeAgo = require("../static/time-ago.js");

const now = Date.UTC(2026, 10, 23, 12, 0, 0);
const ago = seconds => TimeAgo.format(now - seconds * 1000, now);
const m = 60, h = 3600, d = 86400;

test("two largest units, rolling over at each boundary", () => {
  const cases = [
    [59, "Przed chwilą"],
    [60, "1 min temu"],
    [37 * m, "37 min temu"],
    [59 * m, "59 min temu"],
    [h, "1 godzina temu"],
    [5 * h + 12 * m, "5 godzin, 12 min temu"],
    [23 * h + 59 * m, "23 godziny, 59 min temu"],
    [24 * h, "1 dzień temu"],
    [47 * h, "1 dzień, 23 godziny temu"],
    [102 * h, "4 dni, 6 godzin temu"],
    [6 * d, "6 dni temu"],
    [7 * d, "1 tydzień temu"],
    [23 * d, "3 tygodnie, 2 dni temu"],
    [29 * d, "4 tygodnie, 1 dzień temu"],
    [30 * d, "1 miesiąc temu"],
    [70 * d, "2 miesiące, 1 tydzień temu"],
    [359 * d, "11 miesięcy, 4 tygodnie temu"],
    [360 * d, "1 rok temu"],
    [430 * d, "1 rok, 2 miesiące temu"],
  ];
  for (const [seconds, label] of cases) assert.equal(ago(seconds), label, `${seconds}s`);
});

test("a zero second unit is left out, not shown as 0", () => {
  assert.equal(ago(2 * d + 59), "2 dni temu");
  assert.equal(ago(3 * h + 30), "3 godziny temu");
});

test("a time in the future or an invalid one reads Just now", () => {
  assert.equal(ago(-120), "Przed chwilą");
  assert.equal(TimeAgo.format(NaN, now), "Przed chwilą");
});
