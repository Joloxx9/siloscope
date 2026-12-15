"use strict";

// Polish text helpers shared by the views.
const PL = (() => {
  // count(5, ["zadanie", "zadania", "zadań"]) → "5 zadań".
  function form(n, [one, few, many]) {
    const value = Math.abs(Math.trunc(Number(n) || 0));
    if (value === 1) return one;
    const tens = value % 100, units = value % 10;
    return units >= 2 && units <= 4 && (tens < 12 || tens > 14) ? few : many;
  }
  function count(n, forms) {
    return `${n} ${form(n, forms)}`;
  }
  const kinds = { translate: "Tłumaczenie", transcribe: "Transkrypcja", transcribe_translate: "Transkrypcja i tłumaczenie" };
  function jobKind(kind) {
    return kinds[kind] || (kind ? kind.charAt(0).toUpperCase() + kind.slice(1) : "Napisy");
  }
  return { form, count, jobKind };
})();

if (typeof module !== "undefined") module.exports = PL;
