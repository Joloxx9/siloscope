"use strict";

// Interface language. Polish is the source language: the views are written
// in Polish, and when English is chosen this file translates what they put
// on the page (text, aria-label, title, placeholder, alt and dialogs) using
// the I18N_EN dictionary from i18n-en.js. The choice is kept per browser.
const I18N = (() => {
  const storageKey = "siloscope.language";
  const languages = [["pl", "Polski"], ["en", "English"]];
  let lang = "pl";
  try {
    const stored = globalThis.localStorage?.getItem(storageKey);
    if (languages.some(([key]) => key === stored)) lang = stored;
  } catch {
    // Without storage the page stays in Polish.
  }
  const english = lang === "en" && typeof I18N_EN !== "undefined";
  const locale = english ? "en-GB" : "pl-PL";

  // English singular and plural for each Polish noun the views count, keyed
  // by its Polish singular.
  const plurals = {
    adres: ["address", "addresses"], dzień: ["day", "days"], ekranie: ["screen", "screens"],
    godzina: ["hour", "hours"], miesiąc: ["month", "months"], min: ["min", "min"],
    odcinek: ["episode", "episodes"], odtworzenie: ["play", "plays"], plik: ["file", "files"],
    powtórka: ["rewatch", "rewatches"], rok: ["year", "years"], strumień: ["stream", "streams"],
    transkodowanie: ["transcode", "transcodes"], tydzień: ["week", "weeks"], tytuł: ["title", "titles"],
    urządzenie: ["device", "devices"], użytkownik: ["user", "users"], zadanie: ["job", "jobs"],
  };
  function plural(n, polishSingular) {
    const forms = plurals[polishSingular];
    if (!english || !forms) return null;
    return Math.abs(Number(n)) === 1 ? forms[0] : forms[1];
  }

  // Patterns: "Profil: {0}" matches "Profil: Marta" and gives "Profile: Marta",
  // translating each filled-in value too. Patterns with more fixed text go
  // first, and ones with no words of their own are left out.
  const exact = new Map();
  const patterns = [];
  if (english) {
    for (const [key, value] of Object.entries(I18N_EN.exact)) exact.set(key, value);
    for (const [key, value] of Object.entries(I18N_EN.patterns)) {
      const fixed = key.replace(/\{\d+\}/g, "");
      if (!/\p{L}/u.test(fixed)) continue;
      const order = [];
      const source = key.split(/(\{\d+\})/).map(part => {
        const slot = part.match(/^\{(\d+)\}$/);
        if (slot) { order.push(Number(slot[1])); return "([\\s\\S]*?)"; }
        return part.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
      }).join("");
      patterns.push({ regex: new RegExp(`^${source}$`, "u"), order, value, weight: fixed.length });
    }
    patterns.sort((a, b) => b.weight - a.weight);
  }

  const cache = new Map();
  function lookup(text, depth) {
    if (exact.has(text)) return exact.get(text);
    if (depth > 3) return null;
    for (const pattern of patterns) {
      const match = pattern.regex.exec(text);
      if (!match) continue;
      const values = {};
      pattern.order.forEach((slot, index) => { values[slot] = translate(match[index + 1], depth + 1); });
      return pattern.value.replace(/\{(\d+)\}/g, (_, slot) => values[slot] ?? "");
    }
    // Details joined with " · " are translated piece by piece.
    if (text.includes(" · ")) {
      const parts = text.split(" · ");
      const translated = parts.map(part => translate(part, depth + 1));
      if (translated.some((part, index) => part !== parts[index])) return translated.join(" · ");
    }
    return null;
  }

  // translate returns English for Polish text, keeping the whitespace around
  // it; anything it does not know comes back unchanged.
  function translate(text, depth = 0) {
    if (!english || typeof text !== "string" || !/\p{L}/u.test(text)) return text;
    const core = text.trim().replace(/\s+/g, " ");
    if (!core) return text;
    let result = cache.get(core);
    if (result === undefined) {
      result = lookup(core, depth);
      if (cache.size > 5000) cache.clear();
      cache.set(core, result);
    }
    if (result === null) return text;
    const lead = text.match(/^\s*/)[0];
    const trail = text.match(/\s*$/)[0];
    return lead + result + trail;
  }

  const attributes = ["aria-label", "title", "placeholder", "alt"];
  const skip = new Set(["SCRIPT", "STYLE", "TEXTAREA", "CODE", "PRE"]);
  // Titles, names and other things people typed stay as they are.
  const userContent = "[data-no-i18n], .session-title, .session-subtitle, .session-user, .activity-title, .activity-subtitle, .activity-user, .node-name, .stats-top-name, .stats-person-name";
  function skipped(element) {
    return !element || skip.has(element.tagName) || element.isContentEditable || Boolean(element.closest?.(userContent));
  }
  function translateText(node) {
    if (skipped(node.parentElement)) return;
    const value = node.nodeValue;
    const next = translate(value);
    if (next !== value) node.nodeValue = next;
  }
  function translateAttributes(element) {
    if (skipped(element)) return;
    for (const name of attributes) {
      const value = element.getAttribute(name);
      if (value === null) continue;
      const next = translate(value);
      if (next !== value) element.setAttribute(name, next);
    }
  }
  function translateTree(root) {
    if (root.nodeType === Node.TEXT_NODE) { translateText(root); return; }
    if (root.nodeType !== Node.ELEMENT_NODE && root.nodeType !== Node.DOCUMENT_FRAGMENT_NODE) return;
    if (root.nodeType === Node.ELEMENT_NODE) {
      if (skipped(root)) return;
      translateAttributes(root);
    }
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      if (node.nodeType === Node.TEXT_NODE) translateText(node);
      else translateAttributes(node);
    }
  }

  function start() {
    if (!english || typeof document === "undefined") return;
    document.documentElement.lang = "en";
    translateTree(document.documentElement);
    new MutationObserver(records => {
      for (const record of records) {
        if (record.type === "childList") record.addedNodes.forEach(translateTree);
        else if (record.type === "characterData") translateText(record.target);
        else if (record.type === "attributes") translateAttributes(record.target);
      }
    }).observe(document.documentElement, {
      subtree: true, childList: true, characterData: true, attributes: true, attributeFilter: attributes,
    });
    for (const name of ["alert", "confirm", "prompt"]) {
      const original = window[name].bind(window);
      window[name] = (message, ...rest) => original(translate(String(message ?? "")), ...rest);
    }
  }

  function set(next) {
    if (!languages.some(([key]) => key === next)) return;
    try { globalThis.localStorage?.setItem(storageKey, next); } catch {}
  }

  return { lang, english, locale, languages, translate, plural, set, start };
})();

// The locale the views use for numbers and dates.
globalThis.I18N_LOCALE = I18N.locale;

// Polish text helpers shared by the views. With English chosen, counts use
// the English noun instead.
const PL = (() => {
  // count(5, ["zadanie", "zadania", "zadań"]) → "5 zadań".
  function form(n, forms) {
    const english = I18N.plural(n, forms[0]);
    if (english) return english;
    const [one, few, many] = forms;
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
else I18N.start();
