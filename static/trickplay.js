"use strict";

// Zadania › Trickplay: per-library preview status, a scan for failing files
// and a button to queue an item's previews again.
(() => {
  const section = document.querySelector(".trickplay-section");
  const libraries = document.getElementById("trickplay-libraries");
  const summary = document.getElementById("trickplay-summary");
  const scanButton = document.getElementById("trickplay-scan");
  const scanStatus = document.getElementById("trickplay-scan-status");
  const retryAll = document.getElementById("trickplay-retry-all");
  const status = document.getElementById("trickplay-status");
  const problems = document.getElementById("trickplay-problems");
  if (!section || !libraries) return;

  const STATES = { unusable: "Nie da się wygenerować", pending: "Czeka na ponowienie", running: "W trakcie", ready: "Gotowy", off: "Wyłączony" };
  const SIDECARS = { sidecar_stale: "plik .trickplay/.bif jest od innej wersji wideo", sidecar_invalid: "plik .trickplay/.bif jest uszkodzony", awaiting_sidecar: "czeka na plik .trickplay/.bif" };
  let timer = 0;
  let loading = false;
  let shown = [];
  let retryingAll = false;

  function node(tag, className, text) {
    const element = document.createElement(tag);
    if (className) element.className = className;
    if (text != null) element.textContent = text;
    return element;
  }
  const number = value => Number(value || 0).toLocaleString((globalThis.I18N_LOCALE || "pl-PL"));
  function size(bytes) {
    if (!Number.isFinite(bytes) || bytes <= 0) return "0 B";
    const units = ["B", "KB", "MB", "GB", "TB"];
    let index = 0;
    while (bytes >= 1024 && index < units.length - 1) { bytes /= 1024; index++; }
    return `${bytes.toLocaleString((globalThis.I18N_LOCALE || "pl-PL"), { maximumFractionDigits: index >= 3 ? 1 : 0 })} ${units[index]}`;
  }

  let busy = false;

  function renderLibraries(items) {
    let unusable = 0;
    let pending = 0;
    let running = 0;
    libraries.replaceChildren(...items.map(library => {
      unusable += library.unusable;
      pending += library.pending;
      running += library.running;
      const block = node("div", "trickplay-library");
      const row = node("div", "subtitle-stat");
      const parts = [`${number(library.ready)} gotowych`];
      if (library.running) parts.push(`${number(library.running)} w trakcie`);
      if (library.pending) parts.push(`${number(library.pending)} w kolejce`);
      if (library.unusable) parts.push(`${number(library.unusable)} z błędem`);
      if (library.awaiting_sidecar) parts.push(`${number(library.awaiting_sidecar)} czeka na plik obok wideo`);
      parts.push(size(library.sheet_bytes));
      row.append(node("strong", "", library.name), node("span", library.unusable ? "subtitle-error" : "metric-detail", parts.join(" · ")));
      block.append(row);
      // Progress while Silo works through the queue.
      const total = library.ready + library.pending + library.running;
      if ((library.pending || library.running) && total) {
        const percent = Math.floor((library.ready / total) * 100);
        const track = node("div", "progress-track trickplay-progress");
        const fill = node("div", "progress-fill");
        fill.style.width = `${percent}%`;
        track.append(fill);
        block.append(track, node("span", "metric-detail trickplay-progress-label", `${percent}% · zostało ${number(library.pending + library.running)}`));
      }
      return block;
    }));
    busy = pending + running > 0;
    summary.textContent = busy ? `Generowanie: ${number(running)} w trakcie, ${number(pending)} w kolejce` : unusable ? `${number(unusable)} z błędem` : "Wszystko gotowe";
  }

  function problemRow(item) {
    const row = node("li", "job-row");
    const heading = node("div", "job-heading");
    const copy = node("div", "job-copy");
    copy.append(node("strong", "job-title", `${item.title}${item.year ? ` (${item.year})` : ""}`));
    copy.append(node("span", "job-subtitle", item.type === "series" ? `Serial · plików z błędem: ${item.files.length}` : "Film"));
    heading.append(copy);
    row.append(heading);
    for (const file of item.files) {
      const lines = node("div", "trickplay-file");
      if (file.label && item.type === "series") lines.append(node("strong", "", file.label));
      const reason = [STATES[file.state] || file.state, file.failures ? `nieudane próby: ${file.failures}` : "", SIDECARS[file.sidecar_status] || ""].filter(Boolean).join(" · ");
      lines.append(node("span", "metric-detail", reason));
      if (file.last_error) lines.append(node("code", "trickplay-error", file.last_error));
      // Unusable with no failed attempt: Silo found the file ineligible, not an FFmpeg error.
      else if (file.state === "unusable" && !file.failures) lines.append(node("span", "metric-detail", "Silo uznało plik za nieprzydatny: brak pliku, nieodczytane informacje o pliku, zerowa długość albo tylko dźwięk. Zwykle pomaga ponowne skanowanie biblioteki w Silo albo podmiana pliku."));
      lines.append(node("span", "metric-detail subtitle-path", file.path || `Plik #${file.file_id}`));
      if (item.type === "series" && file.item_id) lines.append(retryButton(file.item_id, file.label || item.title));
      row.append(lines);
    }
    // A series' own regeneration redoes every episode, so each file gets its own button.
    const perFile = item.type === "series" && item.files.every(file => file.item_id);
    if (!perFile) row.append(retryButton(item.id, item.title));
    return row;
  }

  async function regenerate(id) {
    const response = await fetch(`/api/trickplay/items/${encodeURIComponent(id)}/regenerate`, { method: "POST", headers: { "Content-Type": "application/json", "X-Siloscope-Settings": "1" }, body: "{}" });
    const payload = await response.json().catch(() => ({}));
    if (!response.ok) throw new Error(payload.error || "Nie udało się ponowić");
  }

  // A message about the user's own action outlives the next refresh.
  function say(message) {
    status.textContent = message;
    status.dataset.sticky = "1";
  }

  function retryButton(id, title) {
    const actions = node("div", "subtitle-actions");
    const retry = node("button", "settings-command subtitle-action", "Ponów generowanie");
    retry.type = "button";
    retry.disabled = retryingAll;
    retry.addEventListener("click", async () => {
      retry.disabled = true;
      retry.textContent = "Wysyłanie…";
      try {
        await regenerate(id);
        say(`${title}: ponowiono generowanie. Silo zrobi to przed resztą kolejki.`);
      } catch (error) {
        say(error.message);
      }
      void load();
    });
    actions.append(retry);
    return actions;
  }

  // What to send to Silo to redo only the failing files of these items.
  function retryTargets(items) {
    const ids = items.flatMap(item => item.type === "series" && item.files.every(file => file.item_id) ? item.files.map(file => file.item_id) : [item.id]);
    return [...new Set(ids)];
  }

  retryAll.addEventListener("click", async () => {
    const ids = retryTargets(shown);
    retryingAll = true;
    retryAll.disabled = true;
    let done = 0;
    let failures = 0;
    for (const id of ids) {
      retryAll.textContent = `Wysyłanie ${done + 1} z ${ids.length}`;
      try {
        await regenerate(id);
      } catch {
        failures++;
      }
      done++;
    }
    say(failures ? `Ponowiono ${ids.length - failures} z ${ids.length}. Reszty Silo nie przyjęło: użyj przycisku przy pliku, żeby zobaczyć powód.` : `Ponowiono generowanie: ${ids.length}. Silo zrobi to przed resztą kolejki.`);
    retryingAll = false;
    retryAll.disabled = false;
    void load();
  });

  function renderScan(scan) {
    scanButton.disabled = scan.running;
    scanButton.textContent = scan.running ? "Szukanie…" : scan.finished_at ? "Szukaj ponownie" : "Znajdź pliki z błędami";
    if (scan.running) scanStatus.textContent = scan.total ? `Sprawdzono ${number(scan.checked)} z ${number(scan.total)}` : "Czytanie katalogu…";
    else if (scan.error) scanStatus.textContent = scan.error;
    else if (scan.finished_at) scanStatus.textContent = `Sprawdzono ${new Date(scan.finished_at).toLocaleString((globalThis.I18N_LOCALE || "pl-PL"), { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" })}`;
    else scanStatus.textContent = "";
    const items = scan.items || [];
    shown = items;
    if (!retryingAll) {
      const targets = retryTargets(items).length;
      retryAll.hidden = !targets;
      retryAll.textContent = `Ponów wszystkie (${targets})`;
    }
    problems.replaceChildren(...items.map(problemRow));
    if (!scan.running && scan.finished_at && !scan.error && !items.length) problems.replaceChildren(node("li", "metric-detail", "Nie znaleziono plików z błędami"));
    if (!scan.running && scan.finished_at && !scan.error) {
      problems.append(node("li", "metric-detail trickplay-note", "Licznik „z błędem” w Silo obejmuje też pliki, których nie ma już na dysku (np. po podmianie na lepszą wersję). Nie należą do żadnej pozycji, więc skan ich nie pokazuje i nie trzeba ich naprawiać."));
    }
  }

  async function load() {
    if (loading) return;
    loading = true;
    try {
      const response = await fetch("/api/trickplay", { cache: "no-store" });
      const payload = await response.json().catch(() => ({}));
      if (!response.ok) throw new Error(payload.error || "Nie udało się pobrać stanu trickplay");
      if (payload.error) status.textContent = payload.error;
      else if (status.dataset.sticky !== "1") status.textContent = "";
      renderLibraries(payload.libraries?.items || []);
      renderScan(payload.scan || {});
      window.clearTimeout(timer);
      if (!section.hidden) timer = window.setTimeout(load, payload.scan?.running ? 2_000 : busy ? 5_000 : 30_000);
    } catch (error) {
      status.textContent = error.message;
    } finally {
      loading = false;
    }
  }

  scanButton.addEventListener("click", async () => {
    scanButton.disabled = true;
    status.dataset.sticky = "";
    try {
      const response = await fetch("/api/trickplay/scan", { method: "POST", headers: { "Content-Type": "application/json", "X-Siloscope-Settings": "1" }, body: "{}" });
      if (!response.ok) throw new Error((await response.json().catch(() => ({}))).error || "Nie udało się rozpocząć szukania");
    } catch (error) {
      say(error.message);
    }
    void load();
  });

  const loadIfShown = () => {
    if (section.hidden) window.clearTimeout(timer);
    else void load();
  };
  new MutationObserver(loadIfShown).observe(section, { attributes: true, attributeFilter: ["hidden"] });
  loadIfShown();
})();
