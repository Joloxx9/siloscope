"use strict";

// A session that ends (expired, signed out elsewhere, or no longer an admin)
// makes every API call answer 401; send the viewer back to the sign-in page.
if (typeof window !== "undefined" && window.fetch && location.pathname !== "/login") {
  const nativeFetch = window.fetch.bind(window);
  window.fetch = async (...args) => {
    const response = await nativeFetch(...args);
    const target = String(args[0]?.url ?? args[0]);
    if (response.status === 401 && target.startsWith("/api/") && !target.startsWith("/api/auth/")) {
      location.assign(`/login?next=${encodeURIComponent(location.pathname + location.search)}`);
    }
    return response;
  };
}

const MonitorPreferences = (() => {
  const storageKey = "silo-monitor.ui.v1";
  const systemOrder = ["disk", "cpu", "network", "ifd", "memory"];
  const navOrder = ["system", "playing", "stats", "tasks", "requests", "subtitles", "library", "infrastructure", "settings"];
  // [key, label, description, preview: background, surface, accent, text]
  const themes = [
    ["silo", "Silo", "Stonowana czerń Silo", ["#141417", "#1c1c20", "#e8e8ec", "#a4a4ae"]],
    ["rose", "Róż", "Oryginalny ciemny motyw", ["#100c0e", "#231a1e", "#ee8b9d", "#f5f0f2"]],
    ["midnight", "Północ", "Głęboki granat, chłodny błękit", ["#0b0f17", "#151c28", "#6cb6ff", "#eef2f8"]],
    ["light", "Jasny", "Jasne tła na dzień", ["#f6f3f4", "#ffffff", "#c2445e", "#22171b"]],
    ["contrast", "Wysoki kontrast", "Czerń, biel i wyraźne krawędzie", ["#000000", "#000000", "#ffd600", "#ffffff"]],
    ["console", "Konsola", "Zielony terminal fosforowy", ["#050805", "#0a110a", "#33ff66", "#b6ffb6"]],
    ["matrix", "Matrix", "Spadający kod w tle", ["#000000", "#03200a", "#00ff41", "#c8ffd4"]],
    ["synthwave", "Synthwave", "Neonowy róż i cyjan", ["#14081f", "#20102f", "#ff4fd8", "#2de2e6"]],
  ];
  // New browsers match Silo; a theme someone already chose is kept.
  const defaultTheme = "silo";
  // Now Playing card text size, as a percentage of the original card text.
  const cardTextScale = { min: 90, max: 150, step: 5, default: 100 };
  const accents = [
    ["#ee8b9d", "Róż"], ["#ff6b6b", "Czerwony"], ["#ff9f43", "Pomarańczowy"], ["#f3bd4f", "Bursztynowy"], ["#a3e635", "Limonkowy"],
    ["#43d3a2", "Zielony"], ["#2dd4bf", "Morski"], ["#22d3ee", "Cyjan"], ["#60a5fa", "Niebieski"], ["#a78bfa", "Fioletowy"], ["#f472b6", "Różowy"],
  ];
  const groups = {
    system: {
      label: "System",
      options: [
        ["heading", "Nagłówek sekcji", ".resource-section > .section-heading > div"],
        ["status", "Lampka połączenia", "#connection-status"],
        ["build", "Wersja serwera", "#server-build"],
        ["disk", "Zajętość dysków", ".disk-panel"],
        ["disk.heading", "Nagłówek", ".disk-heading", "disk"],
        ["disk.values", "Wartości zajętości", ".disk-summary", "disk"],
        ["disk.bars", "Paski zajętości", ".disk-track", "disk"],
        ["disk.media", "Dyski z mediami", ".disk-row.media-disk", "disk"],
        ["disk.libraries", "Rozmiary bibliotek", ".disk-libraries", "disk.media"],
        ["cpu", "CPU", ".cpu-panel"],
        ["cpu.heading", "Nagłówek", ".cpu-panel .metric-section-heading", "cpu"],
        ["cpu.value", "Bieżące użycie", ".cpu-panel .metric-header > div", "cpu"],
        ["cpu.detail", "Rdzenie i obciążenie", "#cpu-detail", "cpu"],
        ["cpu.chart", "Wykres", ".cpu-panel .chart-wrap", "cpu"],
        ["cpu.scale", "Skala wykresu", ".cpu-panel .chart-scale", "cpu.chart"],
        ["cpu.time", "Etykiety czasu", ".cpu-panel .chart-footer", "cpu.chart"],
        ["cpu.processes", "Procesy najbardziej obciążające CPU", ".cpu-processes", "cpu"],
        ["network", "Przepustowość", ".network-panel"],
        ["network.heading", "Nagłówek", ".network-panel .metric-section-heading", "network"],
        ["network.download", "Wartość pobierania", ".network-download", "network"],
        ["network.upload", "Wartość wysyłania", ".network-upload", "network"],
        ["network.detail", "Szczegóły przepustowości", "#network-detail", "network"],
        ["network.chart", "Wykres", ".network-panel .chart-wrap", "network"],
        ["network.scale", "Skala wykresu", ".network-panel .chart-scale", "network.chart"],
        ["network.time", "Etykiety czasu", ".network-panel .chart-footer", "network.chart"],
        ["ifd", "InfiniDysk", ".ifd-panel"],
        ["ifd.heading", "Nagłówek", ".ifd-heading", "ifd"],
        ["ifd.status", "Stan połączenia", "#ifd-status", "ifd"],
        ["ifd.fetched", "Przepustowość pobierania", ".ifd-fetched", "ifd"],
        ["ifd.served", "Przepustowość serwowania", ".ifd-served", "ifd"],
        ["ifd.connections", "Używane połączenia", ".ifd-connections", "ifd"],
        ["ifd.chart", "Wykres", ".ifd-panel .chart-wrap", "ifd"],
        ["ifd.scale", "Skala wykresu", ".ifd-panel .chart-scale", "ifd.chart"],
        ["ifd.time", "Etykiety czasu", ".ifd-panel .chart-footer", "ifd.chart"],
        ["ifd.files", "Aktywne pliki", ".ifd-files", "ifd"],
        ["ifd.speed", "Szybkość pobierania plików", ".ifd-file-speed", "ifd.files"],
        ["ifd.bytes", "Pobrane bajty plików", ".ifd-file-bytes", "ifd.files"],
        ["memory", "Pamięć", ".ram-panel"],
        ["memory.heading", "Nagłówek", ".ram-panel .metric-section-heading", "memory"],
        ["memory.value", "Bieżące użycie", ".ram-panel .metric-header > div", "memory"],
        ["memory.detail", "Pojemność", "#ram-detail", "memory"],
        ["memory.chart", "Wykres", ".ram-panel .chart-wrap", "memory"],
        ["memory.scale", "Skala wykresu", ".ram-panel .chart-scale", "memory.chart"],
        ["memory.time", "Etykiety czasu", ".ram-panel .chart-footer", "memory.chart"],
      ],
    },
    playing: {
      label: "Odtwarzanie",
      options: [
        ["heading", "Nagłówek sekcji", ".sessions-section .section-heading > div"],
        ["count", "Liczba strumieni", "#session-count"],
        ["badge", "Licznik na karcie", "#playing-badge"],
        ["cards", "Karty sesji", "#sessions"],
        ["adaptive", "Większy dopasowany tekst", "", "cards", false],
        ["posters", "Plakaty", ".session-card .poster", "cards"],
        ["title", "Tytuł", ".session-title", "cards"],
        ["subtitle", "Odcinek i szczegóły mediów", ".session-subtitle", "cards"],
        ["source", "Źródło odtwarzania", ".session-source", "cards"],
        ["resolution", "Rozdzielczość wideo", ".session-resolution", "cards"],
        ["tonemap", "Mapowanie tonów", ".session-tonemap", "cards"],
        ["audio", "Kodek audio", ".session-audio", "cards"],
        ["bitrate", "Bitrate pliku", ".session-bitrate", "cards"],
        ["method", "Metoda odtwarzania", ".session-tags .tag-method, .session-tags .tag-transcode", "cards"],
        ["client", "Klient", ".session-client", "cards"],
        ["node", "Węzeł odtwarzania", ".session-node", "cards"],
        ["profile", "Profil", ".session-profile", "cards"],
        ["progress", "Postęp odtwarzania", ".session-card .progress-track", "cards"],
        ["ends", "Szacowany koniec", ".session-ends", "cards", false],
        ["user", "Użytkownik", ".session-footer .avatar, .session-user", "cards"],
        ["time", "Czas startu / stan odtwarzania", ".session-time", "cards"],
      ],
    },
    infrastructure: {
      label: "Węzły",
      options: [
        ["heading", "Nagłówek sekcji", ".nodes-section .section-heading > div"],
        ["summary", "Podsumowanie stanu", "#node-summary"],
        ["badge", "Licznik transkodowań", "#nodes-badge"],
        ["cards", "Karty węzłów", "#nodes"],
        ["name", "Nazwa", ".node-name", "cards"],
        ["role", "Rola", ".node-role", "cards"],
        ["health", "Stan", ".node-status", "cards"],
        ["routes", "Kierowane strumienie", ".node-route", "cards"],
        ["jobs", "Zadania", ".node-stat-jobs", "cards"],
        ["egress", "Ruch wychodzący", ".node-stat-egress", "cards"],
        ["checked", "Ostatnie sprawdzenie", ".node-stat-checked", "cards"],
        ["accelerator", "Akcelerator", ".node-stat-accelerator", "cards"],
        ["resources", "Podsumowanie zasobów", ".node-resources", "cards"],
      ],
    },
  };

  function normalize(raw) {
    const result = { visibility: {}, systemOrder: [...systemOrder], navOrder: [...navOrder], navHidden: [], historyFilter: "all", chartHeight: 140, chartMinutes: 5, theme: defaultTheme, accent: "", effects: true, cardTextScale: cardTextScale.default };
    for (const [group, definition] of Object.entries(groups)) {
      for (const [key, , , , defaultValue = true] of definition.options) {
        const fullKey = `${group}.${key}`;
        result.visibility[fullKey] = typeof raw?.visibility?.[fullKey] === "boolean" ? raw.visibility[fullKey] : defaultValue;
      }
    }
    if (Array.isArray(raw?.systemOrder)) {
      result.systemOrder = [...new Set([...raw.systemOrder.filter(key => systemOrder.includes(key)), ...systemOrder])];
    }
    if (Array.isArray(raw?.navOrder)) {
      // A tab added since the order was saved goes after the tab it follows
      // by default, so Settings stays last unless it was moved.
      const order = [...new Set(raw.navOrder.filter(key => navOrder.includes(key)))];
      navOrder.forEach((key, index) => {
        if (order.includes(key)) return;
        const before = navOrder.slice(0, index).reverse().find(previous => order.includes(previous));
        if (before) order.splice(order.indexOf(before) + 1, 0, key);
        else order.push(key);
      });
      result.navOrder = order;
    }
    // Settings can never be hidden: it is the only way back to this option.
    if (Array.isArray(raw?.navHidden)) result.navHidden = [...new Set(raw.navHidden.filter(key => navOrder.includes(key) && key !== "settings"))];
    if (themes.some(([key]) => key === raw?.theme)) result.theme = raw.theme;
    if (typeof raw?.accent === "string" && /^#[0-9a-f]{6}$/i.test(raw.accent)) result.accent = raw.accent.toLowerCase();
    if (typeof raw?.effects === "boolean") result.effects = raw.effects;
    if (["all", "silo"].includes(raw?.historyFilter)) result.historyFilter = raw.historyFilter;
    if (Number.isFinite(raw?.chartHeight)) result.chartHeight = Math.min(220, Math.max(100, raw.chartHeight));
    if ([2, 3, 4, 5].includes(raw?.chartMinutes)) result.chartMinutes = raw.chartMinutes;
    if (Number.isFinite(raw?.cardTextScale)) {
      const stepped = Math.round(raw.cardTextScale / cardTextScale.step) * cardTextScale.step;
      result.cardTextScale = Math.min(cardTextScale.max, Math.max(cardTextScale.min, stepped));
    }
    return result;
  }

  function enabled(preferences, group, key) {
    const option = groups[group]?.options.find(option => option[0] === key);
    return !!option && preferences.visibility[`${group}.${key}`] !== false
      && (!option[3] || enabled(preferences, group, option[3]));
  }

  function load(storage) {
    try { return normalize(JSON.parse(storage.getItem(storageKey))); }
    catch { return normalize(null); }
  }

  function save(storage, preferences) {
    try { storage.setItem(storageKey, JSON.stringify(normalize(preferences))); return true; }
    catch { return false; }
  }

  // applyTheme sets the theme, accent and effects on <html>; CSS does the rest.
  function applyTheme(preferences) {
    const root = document.documentElement;
    root.dataset.theme = preferences.theme;
    root.dataset.effects = preferences.effects ? "on" : "off";
    for (const name of ["--primary", "--cpu", "--primary-soft"]) root.style.removeProperty(name);
    if (preferences.accent) {
      root.style.setProperty("--primary", preferences.accent);
      root.style.setProperty("--cpu", preferences.accent);
      root.style.setProperty("--primary-soft", `color-mix(in srgb, ${preferences.accent} 18%, var(--surface))`);
    }
    const meta = document.querySelector('meta[name="theme-color"]');
    if (meta) meta.content = color("--background") || "#171113";
    window.dispatchEvent(new CustomEvent("monitor-theme-change", { detail: { theme: preferences.theme, effects: preferences.effects } }));
  }

  // color reads a theme token, for SVG attributes that cannot take var().
  function color(name) {
    return getComputedStyle(document.documentElement).getPropertyValue(name).trim();
  }

  // Apply the stored theme as soon as this script runs, before the app draws.
  if (typeof document !== "undefined") {
    try { applyTheme(load(window.localStorage)); } catch { applyTheme(normalize(null)); }
  }

  return { storageKey, systemOrder, navOrder, groups, themes, defaultTheme, accents, cardTextScale, normalize, enabled, load, save, applyTheme, color };
})();

if (typeof module !== "undefined" && module.exports) module.exports = MonitorPreferences;