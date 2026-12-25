"use strict";

// Picks the interface language before anything else runs, and loads only that
// language's text. English unless this browser has another choice saved.
// The page loads this file without defer, so the text file it writes into
// the page still runs ahead of the deferred scripts below it.
(() => {
  const version = "20261225-r5";
  const languages = [["en", "English"], ["de", "Deutsch"], ["es", "Español"], ["fr", "Français"], ["pl", "Polski"]];
  let lang = "en";
  try {
    const stored = globalThis.localStorage?.getItem("siloscope.language");
    if (languages.some(([key]) => key === stored)) lang = stored;
  } catch {
    // Without storage the page stays in English.
  }
  globalThis.I18N_LANGUAGES = languages;
  globalThis.I18N_LANG = lang;
  if (lang !== "pl") document.write(`<script src="/i18n-${lang}.js?v=${version}" defer></script>`);
})();
