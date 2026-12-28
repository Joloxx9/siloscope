"use strict";

// Interface language. Polish is the source language: the views are written
// in Polish, and for any other language this file translates what they put on
// the page (text, aria-label, title, placeholder, alt and dialogs) using the
// I18N_TEXT dictionary of that language (i18n-en.js, i18n-de.js…), which
// i18n-lang.js loads. The choice is kept per browser.
const I18N = (() => {
  const storageKey = "siloscope.language";
  const languages = globalThis.I18N_LANGUAGES || [];
  const lang = globalThis.I18N_LANG || "pl";
  const text = lang !== "pl" && typeof I18N_TEXT !== "undefined" ? I18N_TEXT : null;
  const locale = text ? { en: "en-GB", de: "de-DE", es: "es-ES", fr: "fr-FR" }[lang] || lang : "pl-PL";
  const pluralRules = new Intl.PluralRules(locale);

  // plural gives the translated noun for a count, keyed by the noun's Polish
  // singular, or null when the Polish forms apply.
  function plural(n, polishSingular) {
    const forms = text?.plurals[polishSingular];
    if (!forms) return null;
    return pluralRules.select(Math.abs(Number(n) || 0)) === "one" ? forms[0] : forms[1];
  }

  // Patterns: "Profil: {0}" matches "Profil: Marta" and gives "Profile: Marta",
  // translating each filled-in value too. Patterns with more fixed text go
  // first, and ones with no words of their own are left out.
  // Texts are looked up with their line breaks and spaces collapsed.
  const oneLine = value => value.replace(/\s+/g, " ");
  const exact = new Map();
  const patterns = [];
  if (text) {
    for (const [key, value] of Object.entries(text.exact)) exact.set(oneLine(key), value);
    for (const [polish, value] of Object.entries(text.patterns)) {
      const key = oneLine(polish);
      const fixed = key.replace(/\{\d+\}/g, "");
      if (!/\p{L}/u.test(fixed)) continue;
      const order = [];
      const source = key.split(/(\{\d+\})/).map(part => {
        const slot = part.match(/^\{(\d+)\}$/);
        // A value at the start stays within its own " · " piece, so "{0} temu"
        // does not swallow the pieces before it.
        if (slot) { order.push(Number(slot[1])); return order.length === 1 && key.startsWith("{") && !key.includes(" · ") ? "((?:(?! · )[\\s\\S])*?)" : "([\\s\\S]*?)"; }
        return part.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
      }).join("");
      patterns.push({ regex: new RegExp(`^${source}$`, "u"), order, value, weight: fixed.length, ago: /temu\)?$/.test(key) ? text.ago : null });
    }
    patterns.sort((a, b) => b.weight - a.weight);
  }

  const cache = new Map();
  function lookup(source, depth) {
    if (exact.has(source)) return exact.get(source);
    if (depth > 3) return null;
    for (const pattern of patterns) {
      const match = pattern.regex.exec(source);
      if (!match) continue;
      const values = {};
      pattern.order.forEach((slot, index) => { values[slot] = translate(match[index + 1], depth + 1); });
      // German: "5 Tage", but "vor 5 Tagen".
      if (pattern.ago) {
        for (const slot of pattern.order) values[slot] = values[slot].replace(/\p{L}+/gu, word => pattern.ago[word] || word);
      }
      return pattern.value.replace(/\{(\d+)\}/g, (_, slot) => values[slot] ?? "");
    }
    // Details joined with " · " are translated piece by piece.
    if (source.includes(" · ")) {
      const parts = source.split(" · ");
      const translated = parts.map(part => translate(part, depth + 1));
      if (translated.some((part, index) => part !== parts[index])) return translated.join(" · ");
    }
    return null;
  }

  // translate returns the chosen language's text for Polish text, keeping the
  // whitespace around it; anything it does not know comes back unchanged.
  function translate(value, depth = 0) {
    if (!text || typeof value !== "string" || !/\p{L}/u.test(value)) return value;
    const core = oneLine(value.trim());
    if (!core) return value;
    let result = cache.get(core);
    if (result === undefined) {
      result = lookup(core, depth);
      if (cache.size > 5000) cache.clear();
      cache.set(core, result);
    }
    if (result === null) return value;
    const lead = value.match(/^\s*/)[0];
    const trail = value.match(/\s*$/)[0];
    return lead + result + trail;
  }

  const attributes = ["aria-label", "title", "placeholder", "alt"];
  const skip = new Set(["SCRIPT", "STYLE", "TEXTAREA", "CODE", "PRE"]);
  // Titles, names and other things people typed stay as they are.
  const userContent = "[data-no-i18n], .session-title, .session-subtitle, .session-user, .activity-title, .activity-subtitle, .activity-user, .node-name, .stats-top-name, .stats-person-name";
  function skipped(element) {
    return !element || skip.has(element.tagName) || element.isContentEditable || Boolean(element.closest?.(userContent));
  }
  // What was put on each node, so that a translation which happens to read as
  // a Polish source text ("Start server", "Profile") is not translated again.
  const written = new WeakMap();
  function translateText(node) {
    if (skipped(node.parentElement)) return;
    const value = node.nodeValue;
    if (written.get(node) === value) return;
    const next = translate(value);
    if (next === value) return;
    written.set(node, next);
    node.nodeValue = next;
  }
  function translateAttributes(element) {
    if (skipped(element)) return;
    for (const name of attributes) {
      const value = element.getAttribute(name);
      if (value === null || written.get(element)?.[name] === value) continue;
      const next = translate(value);
      if (next === value) continue;
      written.set(element, { ...written.get(element), [name]: next });
      element.setAttribute(name, next);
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

  // The sign-in and setup pages have no Settings, so they carry a small picker.
  function fillPicker(picker) {
    for (const [key, label] of languages) {
      const option = document.createElement("option");
      option.value = option.lang = key;
      option.textContent = label;
      option.selected = key === lang;
      picker.append(option);
    }
    picker.addEventListener("change", () => { set(picker.value); location.reload(); });
  }

  function start() {
    if (typeof document === "undefined") return;
    const picker = document.getElementById("language-select");
    if (picker) fillPicker(picker);
    if (!text) return;
    document.documentElement.lang = lang;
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

  return { lang, locale, languages, translate, plural, set, start };
})();

// The locale the views use for numbers and dates.
globalThis.I18N_LOCALE = I18N.locale;

// Polish text helpers shared by the views. In another language, counts use
// its noun instead.
const PL = (() => {
  // count(5, ["zadanie", "zadania", "zadań"]) → "5 zadań".
  function form(n, forms) {
    const translated = I18N.plural(n, forms[0]);
    if (translated) return translated;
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
