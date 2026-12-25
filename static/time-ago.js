"use strict";

// How long ago something happened, in the two largest units that apply:
// "37 min temu", "5 godzin, 12 min temu", "1 dzień, 23 godziny temu",
// "3 tygodnie, 2 dni temu". The second unit is the next one down and is left
// out when it is zero ("1 dzień temu"). A month is 30 days and a year twelve
// of them, so 11 months rolls straight into "1 rok" rather than "12 miesięcy".
const TimeAgo = (() => {
  const units = [
    [["rok", "lata", "lat"], 360 * 86400],
    [["miesiąc", "miesiące", "miesięcy"], 30 * 86400],
    [["tydzień", "tygodnie", "tygodni"], 7 * 86400],
    [["dzień", "dni", "dni"], 86400],
    [["godzina", "godziny", "godzin"], 3600],
    [["min", "min", "min"], 60],
  ];

  // Polish plural: 1 → one, 2–4 (not 12–14) → few, else many.
  function count(value, [one, few, many]) {
    const tens = value % 100, units = value % 10;
    const translated = typeof I18N !== "undefined" ? I18N.plural(value, one) : null;
    const word = translated || (value === 1 ? one : units >= 2 && units <= 4 && (tens < 12 || tens > 14) ? few : many);
    return `${value} ${word}`;
  }

  function format(ms, now = Date.now()) {
    const seconds = Math.floor((now - ms) / 1000);
    if (!Number.isFinite(seconds) || seconds < 60) return "Przed chwilą";
    const index = units.findIndex(([, size]) => seconds >= size);
    const [name, size] = units[index];
    const parts = [count(Math.floor(seconds / size), name)];
    const next = units[index + 1];
    if (next) {
      const rest = Math.floor((seconds % size) / next[1]);
      if (rest > 0) parts.push(count(rest, next[0]));
    }
    return `${parts.join(", ")} temu`;
  }

  return { format };
})();

if (typeof module !== "undefined" && module.exports) module.exports = TimeAgo;
