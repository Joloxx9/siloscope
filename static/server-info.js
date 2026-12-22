"use strict";

// The Settings "Serwer" card: Silo's addresses, build and totals.
(() => {
  const list = document.getElementById("server-info-list");
  const status = document.getElementById("server-info-status");
  if (!list || !status) return;
  let loadedAt = 0;
  let pending = false;

  const number = value => (Number.isFinite(value) ? value.toLocaleString((globalThis.I18N_LOCALE || "pl-PL")) : "");
  function bytes(value) {
    if (!Number.isFinite(value) || value <= 0) return "";
    const units = ["B", "KB", "MB", "GB", "TB", "PB"];
    let index = 0;
    while (value >= 1024 && index < units.length - 1) { value /= 1024; index++; }
    return `${value.toLocaleString((globalThis.I18N_LOCALE || "pl-PL"), { maximumFractionDigits: index >= 3 ? 2 : 0 })} ${units[index]}`;
  }
  function version(build) {
    if (!build?.available) return "";
    if (build.display) return build.display;
    if (Number.isSafeInteger(build.build_number) && build.build_number > 0) return `Build ${build.build_number}`;
    return typeof build.revision === "string" ? build.revision.slice(0, 8) : "";
  }

  const sameURL = (a, b) => String(a || "").replace(/\/+$/, "") === String(b || "").replace(/\/+$/, "");

  function render(info) {
    const stats = info.stats || {};
    const connections = info.connections || {};
    const publicURL = (connections.endpoints || []).find(endpoint => endpoint.kind === "public")?.url || "";
    const overlays = (connections.endpoints || []).filter(endpoint => endpoint.kind === "provider" && endpoint.url)
      .map(endpoint => `${endpoint.display_name || endpoint.provider}: ${endpoint.url}`);
    const localURL = connections.local_route?.url || info.silo_url || "";
    const rows = [
      ["Adres IP", info.host],
      ["Adres lokalny", localURL],
      // Siloscope's own route to Silo, only when it differs from the local address.
      ["Adres Silo", sameURL(info.silo_url, localURL) ? "" : info.silo_url],
      ["Adres publiczny", publicURL],
      ...overlays.map(value => ["Dostęp zdalny", value]),
      ["Wersja Silo", version(info.build)],
      ["Użytkownicy", number(stats.total_users)],
      ["Filmy", number(stats.total_movies)],
      ["Seriale", number(stats.total_shows)],
      ["Pozycje w katalogu", number(stats.total_items)],
      ["Pliki", number(stats.total_files)],
      ["Rozmiar biblioteki", bytes(stats.total_storage_bytes)],
      ["Aktywne strumienie", number(stats.active_streams)],
    ].filter(([, value]) => value !== "" && value != null);
    list.replaceChildren(...rows.flatMap(([label, value]) => {
      const term = document.createElement("dt");
      term.textContent = label;
      const detail = document.createElement("dd");
      detail.textContent = value;
      return [term, detail];
    }));
    status.textContent = info.stats ? "" : "Statystyki Silo niedostępne";
  }

  async function load() {
    if (pending || Date.now() - loadedAt < 60_000) return;
    pending = true;
    try {
      const response = await fetch("/api/server-info", { cache: "no-store" });
      if (!response.ok) throw new Error(String(response.status));
      render(await response.json());
      loadedAt = Date.now();
    } catch {
      status.textContent = "Nie udało się pobrać informacji o serwerze";
    } finally {
      pending = false;
    }
  }

  // Load whenever the Settings view is shown, however it was opened.
  const section = document.querySelector('.settings-section[data-view="settings"]');
  const loadIfShown = () => { if (section && !section.hidden) void load(); };
  if (section) new MutationObserver(loadIfShown).observe(section, { attributes: true, attributeFilter: ["hidden"] });
  loadIfShown();
})();
