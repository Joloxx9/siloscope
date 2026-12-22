"use strict";

// Subtitles view: what Silo's AI subtitle service is doing and has done, and
// the subtitles Silo stores (AI translations and transcriptions, uploads and
// provider downloads), with download, delete and stopping an AI job.
const Subtitles = (() => {
  const ACTIVE_POLL_MS = 5_000;
  const IDLE_POLL_MS = 30_000;
  const RECENT_SHOWN = 10;
  const section = document.querySelector('[data-view="subtitles"]');
  const summary = document.getElementById("subtitles-summary");
  const aiArea = document.getElementById("subtitle-ai");
  const badge = document.getElementById("subtitles-badge");
  const filters = document.getElementById("subtitle-filters");
  const providerInput = document.getElementById("subtitle-provider");
  const languageInput = document.getElementById("subtitle-language");
  const queryInput = document.getElementById("subtitle-query");
  const status = document.getElementById("subtitle-status");
  const list = document.getElementById("subtitle-list");
  const more = document.getElementById("subtitle-more");
  const providers = { translated: "Tłumaczenie AI", transcribed: "Transkrypcja AI", upload: "Wgrane", opensubtitles: "OpenSubtitles", subdl: "SubDL", subsource: "SubSource" };
  let timer = null, aiInFlight = false, activeJobs = 0, listLoaded = false, listRequest = 0, nextCursor = "", filterTimer = null;
  const stopping = new Set();

  function node(tag, className, text) {
    const element = document.createElement(tag);
    if (className) element.className = className;
    if (text !== undefined && text !== null && text !== "") element.textContent = text;
    return element;
  }

  function capitalize(value) {
    return value ? value.charAt(0).toUpperCase() + value.slice(1) : "";
  }

  function ago(iso) {
    const at = Date.parse(iso);
    if (!Number.isFinite(at)) return "";
    const minutes = Math.max(0, Math.round((Date.now() - at) / 60_000));
    if (minutes < 1) return "przed chwilą";
    if (minutes < 60) return `${minutes} min temu`;
    const hours = Math.floor(minutes / 60);
    if (hours < 48) return `${hours} godz. temu`;
    return new Intl.DateTimeFormat((globalThis.I18N_LOCALE || "pl-PL"), { dateStyle: "medium" }).format(at);
  }

  function episodeLabel(season, episode) {
    if (!Number.isFinite(season) || !Number.isFinite(episode)) return "";
    return `S${String(season).padStart(2, "0")}E${String(episode).padStart(2, "0")}`;
  }

  function languageName(code) {
    if (!code) return "";
    try {
      return new Intl.DisplayNames("pl", { type: "language" }).of(code) || code.toUpperCase();
    } catch {
      return code.toUpperCase();
    }
  }

  async function send(url, method) {
    const response = await fetch(url, {
      method,
      headers: { "Content-Type": "application/json", "X-Siloscope-Settings": "1" },
      body: "{}",
      signal: AbortSignal.timeout(15_000),
    });
    if (!response.ok) {
      const value = await response.json().catch(() => null);
      throw new Error(value?.error || `HTTP ${response.status}`);
    }
  }

  // --- AI jobs ---

  const STATES = {
    pending: ["queued", "W kolejce"], queued: ["queued", "W kolejce"], running: ["running", "W toku"],
    completed: ["online", "Gotowe"], failed: ["error", "Błąd"], cancelled: ["queued", "Zatrzymane"],
  };

  function jobRow(job, active) {
    const item = node("li", "job-row");
    const heading = node("div", "job-heading");
    const copy = node("div", "job-copy");
    copy.append(node("strong", "job-title", job.title || `Plik ${job.media_file_id}`));
    const episode = [episodeLabel(job.season_number, job.episode_number), job.episode_title].filter(Boolean).join(" ");
    if (episode) copy.append(node("span", "job-subtitle", episode));
    heading.append(copy);
    const progress = Number(job.progress);
    const [kind, label] = STATES[job.status] || ["queued", capitalize(job.status)];
    const running = job.status === "running";
    heading.append(node("span", `job-state job-state-${kind}`, running && progress > 0 ? `${Math.floor(progress * 100)}%` : label));
    item.append(heading);
    const languages = [job.source_language, job.target_language].filter(Boolean).map(value => value.toUpperCase()).join(" → ");
    const meta = [
      `${PL.jobKind(job.kind)}${languages ? ` ${languages}` : ""}`,
      active && job.progress_message,
      job.model || job.engine,
      job.requested_by && `zlecił ${job.requested_by}`,
      !active && ago(job.updated_at),
    ].filter(Boolean);
    item.append(node("p", "metric-detail job-meta", meta.join(" · ")));
    if (job.status === "failed" && (job.error_detail || job.error_message)) {
      item.append(node("p", "metric-detail job-meta subtitle-error", job.error_detail || job.error_message));
    }
    if (active) {
      if (running) {
        const track = node("div", progress > 0 ? "progress-track job-progress" : "progress-track job-progress is-indeterminate");
        const fill = node("div", "progress-fill");
        if (progress > 0) fill.style.width = `${Math.min(100, progress * 100)}%`;
        track.append(fill);
        item.append(track);
      }
      const stop = node("button", "settings-command subtitle-action", stopping.has(job.id) ? "Zatrzymywanie…" : "Zatrzymaj");
      stop.type = "button";
      stop.disabled = stopping.has(job.id);
      stop.addEventListener("click", () => void stopJob(job, stop));
      item.append(stop);
    }
    return item;
  }

  async function stopJob(job, button) {
    if (!window.confirm(`Zatrzymać zadanie „${PL.jobKind(job.kind)}” dla ${job.title || `pliku ${job.media_file_id}`}?`)) return;
    stopping.add(job.id);
    button.disabled = true;
    button.textContent = "Zatrzymywanie…";
    try {
      await send(`/api/subtitles/ai/${encodeURIComponent(job.id)}/cancel`, "POST");
    } catch (error) {
      window.alert(`Nie udało się zatrzymać zadania: ${error.message}`);
    } finally {
      stopping.delete(job.id);
      void refreshAI();
    }
  }

  function countsLine(label, counts) {
    if (!counts) return null;
    const parts = [
      `gotowe: ${counts.completed || 0}`,
      counts.failed ? `błędy: ${counts.failed}` : "",
      counts.cancelled ? `zatrzymane: ${counts.cancelled}` : "",
    ].filter(Boolean);
    const row = node("div", "subtitle-stat");
    row.append(node("span", "metric-detail", label), node("strong", "", parts.join(" · ")));
    return row;
  }

  function group(title, rows, count) {
    const wrapper = node("section", "job-group");
    const heading = node("div", "job-group-heading");
    heading.append(node("h3", "", title), node("span", "metric-detail", String(count ?? rows.length)));
    const items = node("ol", "job-list");
    items.append(...rows);
    wrapper.append(heading, items);
    return wrapper;
  }

  function renderAI(data) {
    const active = data.active || [];
    const recent = data.recent || [];
    activeJobs = active.length;
    badge.textContent = activeJobs > 99 ? "99+" : String(activeJobs);
    badge.setAttribute("aria-label", `Zadania napisów AI: ${activeJobs}`);
    badge.hidden = activeJobs === 0;

    const stats = node("div", "subtitle-stats");
    stats.append(...[countsLine("Ostatnie 24 godziny", data.last_24h), countsLine("Ostatnie 7 dni", data.last_7d), countsLine("Ostatnie 30 dni", data.last_30d)].filter(Boolean));
    const languages = (data.languages || []).filter(entry => entry.count > 0);
    if (languages.length) {
      const chips = node("p", "subtitle-languages metric-detail");
      chips.append(node("span", "", "Tłumaczono na: "));
      chips.append(...languages.map(entry => node("span", "subtitle-chip", `${languageName(entry.language)} ${entry.count}`)));
      stats.append(chips);
    }

    const parts = [node("h3", "subtitle-list-heading", "Napisy AI"), stats];
    parts.push(active.length ? group("Teraz w toku", active.map(job => jobRow(job, true))) : node("p", "metric-detail job-unavailable", "Żadne zadanie AI nie jest uruchomione."));
    if (recent.length) parts.push(group("Ostatnio zakończone", recent.slice(0, RECENT_SHOWN).map(job => jobRow(job, false)), Math.min(recent.length, RECENT_SHOWN)));
    aiArea.replaceChildren(...parts);
  }

  async function refreshAI() {
    if (aiInFlight) return;
    aiInFlight = true;
    try {
      const response = await fetch("/api/subtitles/ai", { cache: "no-store", signal: AbortSignal.timeout(10_000) });
      const value = await response.json().catch(() => null);
      if (!response.ok || !value) throw new Error(value?.error || `HTTP ${response.status}`);
      renderAI(value);
    } catch (error) {
      activeJobs = 0;
      badge.hidden = true;
      aiArea.replaceChildren(node("p", "metric-detail job-unavailable", `Napisy AI: ${error.name === "TimeoutError" ? "przekroczono czas oczekiwania" : error.message}`));
    } finally {
      aiInFlight = false;
      schedule();
    }
  }

  // --- Stored subtitles ---

  function subtitleRow(subtitle) {
    const item = node("li", "job-row subtitle-row");
    const heading = node("div", "job-heading");
    const copy = node("div", "job-copy");
    copy.append(node("strong", "job-title", subtitle.media_title || `Plik ${subtitle.media_file_id}`));
    if (subtitle.release_name) copy.append(node("span", "job-subtitle", subtitle.release_name));
    heading.append(copy, node("span", "job-state", (subtitle.language || "?").toUpperCase()));
    item.append(heading);
    const meta = [
      providers[subtitle.provider] || capitalize(subtitle.provider),
      subtitle.format && subtitle.format.toUpperCase(),
      subtitle.hearing_impaired && "SDH",
      subtitle.uploader_username && `wgrał ${subtitle.uploader_username}`,
      ago(subtitle.created_at),
    ].filter(Boolean);
    item.append(node("p", "metric-detail job-meta", meta.join(" · ")));
    if (subtitle.file_path) {
      const path = node("p", "metric-detail job-meta subtitle-path", subtitle.file_path);
      item.append(path);
    }
    const actions = node("div", "subtitle-actions");
    const download = node("a", "settings-command subtitle-action", "Pobierz");
    download.href = `/api/subtitles/${encodeURIComponent(subtitle.id)}/download`;
    download.setAttribute("download", "");
    const remove = node("button", "settings-command subtitle-action subtitle-delete", "Usuń");
    remove.type = "button";
    remove.addEventListener("click", () => void deleteSubtitle(subtitle, item, remove));
    actions.append(download, remove);
    item.append(actions);
    return item;
  }

  async function deleteSubtitle(subtitle, item, button) {
    const name = [subtitle.media_title, (subtitle.language || "").toUpperCase(), providers[subtitle.provider] || subtitle.provider].filter(Boolean).join(" · ");
    if (!window.confirm(`Usunąć te napisy z Silo?\n\n${name}\n${subtitle.release_name || ""}\n\nOdtwarzacze przestaną je proponować.`)) return;
    button.disabled = true;
    button.textContent = "Usuwanie…";
    try {
      await send(`/api/subtitles/${encodeURIComponent(subtitle.id)}`, "DELETE");
      item.remove();
      status.textContent = "Napisy usunięte.";
    } catch (error) {
      button.disabled = false;
      button.textContent = "Usuń";
      status.textContent = `Nie udało się usunąć: ${error.message}`;
    }
  }

  function currentFilters() {
    const params = new URLSearchParams();
    if (providerInput.value) params.set("provider", providerInput.value);
    if (languageInput.value.trim()) params.set("language", languageInput.value.trim().toLowerCase());
    if (queryInput.value.trim()) params.set("q", queryInput.value.trim());
    return params;
  }

  async function loadList(append) {
    const request = ++listRequest;
    const params = currentFilters();
    if (append && nextCursor) params.set("cursor", nextCursor);
    more.disabled = true;
    if (!append) status.textContent = "Ładowanie napisów…";
    try {
      const response = await fetch(`/api/subtitles?${params}`, { cache: "no-store", signal: AbortSignal.timeout(15_000) });
      const value = await response.json().catch(() => null);
      if (request !== listRequest) return;
      if (!response.ok || !value) throw new Error(value?.error || `HTTP ${response.status}`);
      const items = value.items || [];
      if (append) list.append(...items.map(subtitleRow));
      else list.replaceChildren(...items.map(subtitleRow));
      nextCursor = value.page?.has_more ? value.page.next_cursor || "" : "";
      more.hidden = !nextCursor;
      listLoaded = true;
      const total = Number(value.total) || 0;
      summary.textContent = `Zapisane: ${total}`;
      const filtered = params.has("provider") || params.has("language") || params.has("q");
      status.textContent = total === 0 ? (filtered ? "Żadne napisy nie pasują do filtrów." : "Silo nie ma zapisanych napisów.")
        : `${filtered ? "Pasujące" : "Zapisane"}: ${total} · wgrane: ${value.uploads || 0} · od dostawców i AI: ${value.provider_downloads || 0}`;
    } catch (error) {
      if (request !== listRequest) return;
      status.textContent = `Napisy: ${error.name === "TimeoutError" ? "przekroczono czas oczekiwania" : error.message}`;
    } finally {
      if (request === listRequest) more.disabled = false;
    }
  }

  // --- Polling ---

  function schedule() {
    window.clearTimeout(timer);
    timer = null;
    if (document.visibilityState !== "visible") return;
    // The tab badge counts running jobs, so keep a slow poll while hidden.
    const delay = !section.hidden && activeJobs > 0 ? ACTIVE_POLL_MS : IDLE_POLL_MS;
    timer = window.setTimeout(() => void refreshAI(), delay);
  }

  function onChange() {
    if (document.visibilityState === "visible" && !section.hidden) {
      void refreshAI();
      if (!listLoaded) void loadList(false);
    } else schedule();
  }

  filters.addEventListener("submit", event => {
    event.preventDefault();
    void loadList(false);
  });
  providerInput.addEventListener("change", () => void loadList(false));
  for (const input of [languageInput, queryInput]) {
    input.addEventListener("input", () => {
      window.clearTimeout(filterTimer);
      filterTimer = window.setTimeout(() => void loadList(false), 400);
    });
  }
  more.addEventListener("click", () => void loadList(true));
  window.addEventListener("monitor-view-change", onChange);
  document.addEventListener("visibilitychange", onChange);
  void refreshAI();
  return { refresh: refreshAI };
})();
