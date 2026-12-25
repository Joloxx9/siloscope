"use strict";

// Requests view: the titles people asked Silo for, with what an admin can do
// to each (approve, decline, cancel, retry), the server-wide request
// settings and each account's limit. Silo has no other edits for a request.
const Requests = (() => {
  const POLL_MS = 60_000;
  const ACTIVE_POLL_MS = 15_000;
  const section = document.querySelector('[data-view="requests"]');
  const summary = document.getElementById("requests-summary");
  const badge = document.getElementById("requests-badge");
  const disabledNote = document.getElementById("requests-disabled");
  const viewBar = document.getElementById("request-views");
  const filters = document.getElementById("request-filters");
  const typeInput = document.getElementById("request-type");
  const userInput = document.getElementById("request-user");
  const queryInput = document.getElementById("request-query");
  const status = document.getElementById("request-status");
  const list = document.getElementById("request-list");
  const more = document.getElementById("request-more");
  const optionsDialog = document.getElementById("request-options");
  const settingsPanel = document.getElementById("request-settings");
  const settingsBody = document.getElementById("request-settings-body");
  const limitsPanel = document.getElementById("request-limits");
  const limitsBody = document.getElementById("request-limits-body");

  const VIEWS = [["needs_approval", "Do akceptacji"], ["in_progress", "W drodze"], ["failed", "Błędy"], ["done", "Zakończone"], ["", "Wszystkie"]];
  const STATES = {
    pending: ["warning", "Czeka na akceptację"], approved: ["running", "Zaakceptowana"], processing: ["running", "W realizacji"],
    partially_available: ["online", "Częściowo dostępna"], available: ["online", "W bibliotece"],
    declined: ["queued", "Odrzucona"], cancelled: ["queued", "Anulowana"], failed: ["error", "Błąd"],
  };
  const PHASES = { queued: "w kolejce pobierania", downloading: "pobieranie", paused: "wstrzymane", stalled: "zablokowane", importing: "importowanie", import_blocked: "import wstrzymany" };
  const EVENTS = {
    created: "Utworzona", approved: "Zaakceptowana", retried: "Ponowiona", submit_deferred: "Wysłanie odłożone",
    available_in_library: "Dostępna w bibliotece", status_pending: "Czeka", status_approved: "Zaakceptowana", status_queued: "W kolejce",
    status_downloading: "Pobieranie w toku", status_completed: "Ukończona", outcome_declined: "Odrzucona", outcome_cancelled: "Anulowana",
    outcome_failed: "Błąd", outcome_active: "Aktywna",
  };
  let view = "needs_approval", counts = null, timer = null, listRequest = 0, nextCursor = "", filterTimer = null, listLoaded = false, activeDownloads = false;
  const users = new Map();
  const busy = new Set();
  // Release dates by "movie:<tmdb>" or "series:<tmdb>", kept while the page is open.
  const RELEASE_BATCH = 10;
  const RELEASE_KEEP_MS = 6 * 60 * 60_000;
  const releases = new Map();
  const openReleases = new Set();
  const cardRequests = new WeakMap();
  let releasesLoading = false;

  function node(tag, className, text) {
    const element = document.createElement(tag);
    if (className) element.className = className;
    if (text !== undefined && text !== null && text !== "") element.textContent = text;
    return element;
  }

  // Each part is its own text node, so the translator handles them one by one.
  function dotted(className, parts) {
    const line = node("p", `${className} dot-list`);
    line.append(...parts.filter(Boolean).map(part => node("span", "", part)));
    return line;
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

  function clock(iso) {
    const at = Date.parse(iso);
    if (!Number.isFinite(at)) return "";
    const sameDay = new Date(at).toDateString() === new Date().toDateString();
    return new Intl.DateTimeFormat((globalThis.I18N_LOCALE || "pl-PL"), sameDay ? { hour: "numeric", minute: "2-digit" } : { day: "numeric", month: "short", hour: "numeric", minute: "2-digit" }).format(at);
  }

  function bytes(value) {
    if (!Number.isFinite(value)) return "";
    const units = ["B", "KB", "MB", "GB", "TB"];
    let index = 0;
    while (value >= 1024 && index < units.length - 1) { value /= 1024; index++; }
    return `${value.toFixed(index > 2 ? 1 : 0)} ${units[index]}`;
  }

  function errorText(error) {
    return error.name === "TimeoutError" ? "przekroczono czas oczekiwania" : error.message;
  }

  async function getJSON(url) {
    const response = await fetch(url, { cache: "no-store", signal: AbortSignal.timeout(15_000) });
    const value = await response.json().catch(() => null);
    if (!response.ok || !value) {
      const error = new Error(value?.error || `HTTP ${response.status}`);
      error.status = response.status;
      throw error;
    }
    return value;
  }

  async function send(url, method, body) {
    const response = await fetch(url, {
      method,
      headers: { "Content-Type": "application/json", "X-Siloscope-Settings": "1" },
      body: JSON.stringify(body || {}),
      signal: AbortSignal.timeout(20_000),
    });
    const value = await response.json().catch(() => null);
    if (!response.ok) {
      const error = new Error(value?.error || `HTTP ${response.status}`);
      error.status = response.status;
      throw error;
    }
    return value;
  }

  // --- Summary and badge ---

  function renderViews() {
    const buttons = VIEWS.map(([key, label]) => {
      const button = node("button", key === view ? "request-view active" : "request-view");
      button.type = "button";
      button.setAttribute("role", "tab");
      button.setAttribute("aria-selected", String(key === view));
      button.append(node("span", "", label));
      const count = key ? counts?.[key] : null;
      if (Number.isFinite(count)) button.append(node("span", key === "needs_approval" && count > 0 ? "request-view-count is-alert" : "request-view-count", String(count)));
      button.addEventListener("click", () => {
        if (view === key) return;
        view = key;
        renderViews();
        void loadList(false);
      });
      return button;
    });
    viewBar.replaceChildren(...buttons);
  }

  async function refreshSummary() {
    try {
      const value = await getJSON("/api/requests/summary");
      counts = value.counts || null;
      const waiting = Number(counts?.needs_approval) || 0;
      badge.textContent = waiting > 99 ? "99+" : String(waiting);
      badge.setAttribute("aria-label", `Prośby do akceptacji: ${waiting}`);
      badge.hidden = waiting === 0;
      disabledNote.hidden = counts?.requests_enabled !== false;
      const capability = value.capabilities;
      if (capability && capability.available === false) {
        summary.textContent = capability.state === "not_configured" ? "Prośby nie są skonfigurowane w Silo" : "Prośby są niedostępne w Silo";
      } else {
        summary.textContent = waiting ? `Do akceptacji: ${waiting}` : "Nic nie czeka";
      }
      renderViews();
    } catch (error) {
      badge.hidden = true;
      summary.textContent = `Prośby: ${errorText(error)}`;
    } finally {
      schedule();
    }
  }

  // --- Request cards ---

  function seasonsText(request) {
    if (request.media_type !== "series") return "";
    const seasons = (request.seasons || []).filter(Number.isFinite);
    if (!seasons.length) return "Cały serial";
    return seasons.length === 1 ? `Sezon ${seasons[0]}` : `Sezony ${seasons.join(", ")}`;
  }

  // --- Release dates ---

  function releaseKey(request) {
    const kind = request.media_type === "series" ? "series" : "movie";
    return Number.isSafeInteger(request.tmdb_id) && request.tmdb_id > 0 ? `${kind}:${request.tmdb_id}` : "";
  }

  function releaseDate(date) {
    const at = date ? Date.parse(`${date}T00:00:00`) : NaN;
    if (!Number.isFinite(at)) return "TBC";
    return new Intl.DateTimeFormat((globalThis.I18N_LOCALE || "pl-PL"), { day: "numeric", month: "short", year: "numeric" }).format(at);
  }

  function releaseLine(tag, label, parts) {
    const line = node(tag, "request-release-line");
    line.append(node("span", "request-release-label", label), ...parts.map(part => node("strong", "", part)));
    return line;
  }

  // The seasons asked for, or all of them when the whole series was.
  function wantedSeasons(request, known) {
    const wanted = (request.seasons || []).filter(Number.isFinite);
    if (!wanted.length) return known;
    return wanted.map(season => known.find(entry => entry.season === season) || { season });
  }

  function releaseBlock(request) {
    const key = releaseKey(request);
    const release = releases.get(key)?.value;
    const series = request.media_type === "series";
    const wrapper = node("div", "request-release");
    const label = series ? "Premiera" : "Na streamingu";
    if (!key) wrapper.append(releaseLine("p", label, ["TBC"]));
    else if (!release) wrapper.append(releaseLine("p", label, ["…"]));
    else if (release.state === "no_source") wrapper.append(releaseLine("p", label, ["wymaga połączenia z Radarr"]));
    else if (release.state !== "ok") wrapper.append(releaseLine("p", label, ["nie udało się sprawdzić"]));
    else if (!series) wrapper.append(releaseLine("p", label, [releaseDate(release.date)]));
    else {
      const seasons = wantedSeasons(request, release.seasons || []);
      if (seasons.length < 2) {
        const only = seasons[0];
        wrapper.append(releaseLine("p", label, only ? [`S${only.season}`, releaseDate(only.date)] : ["TBC"]));
        return wrapper;
      }
      // Closed, it shows what comes next: the nearest date, else an
      // unannounced season, else the latest premiere.
      const now = new Date();
      const today = `${now.getFullYear()}-${String(now.getMonth() + 1).padStart(2, "0")}-${String(now.getDate()).padStart(2, "0")}`;
      const dated = seasons.filter(entry => entry.date).sort((a, b) => a.date.localeCompare(b.date));
      const next = dated.find(entry => entry.date >= today) || seasons.find(entry => !entry.date) || dated.at(-1);
      const details = node("details", "request-release-seasons");
      details.open = openReleases.has(request.id);
      details.addEventListener("toggle", () => { if (details.open) openReleases.add(request.id); else openReleases.delete(request.id); });
      const rows = node("ul", "request-release-list");
      rows.append(...seasons.map(entry => releaseLine("li", `Sezon ${entry.season}`, [releaseDate(entry.date)])));
      details.append(releaseLine("summary", "Premiery sezonów", [`S${next.season}`, releaseDate(next.date)]), rows);
      wrapper.append(details);
    }
    return wrapper;
  }

  function refreshReleaseBlocks(keys) {
    for (const item of list.children) {
      const request = cardRequests.get(item);
      if (request && keys.has(releaseKey(request))) item.querySelector(".request-release")?.replaceWith(releaseBlock(request));
    }
  }

  // Fetches the dates still missing for the cards on the page, a few titles
  // at a time so the first ones show up quickly.
  async function loadReleases() {
    if (releasesLoading) return;
    releasesLoading = true;
    const tried = new Set();
    try {
      for (;;) {
        const missing = [...new Set([...list.children].map(item => releaseKey(cardRequests.get(item) || {})))]
          .filter(key => key && !tried.has(key) && !(releases.get(key)?.until > Date.now())).slice(0, RELEASE_BATCH);
        if (!missing.length || section.hidden) return;
        for (const key of missing) tried.add(key);
        let titles = {};
        try {
          const response = await fetch(`/api/requests/releases?titles=${missing.join(",")}`, { cache: "no-store", signal: AbortSignal.timeout(50_000) });
          if (response.ok) titles = (await response.json()).titles || {};
        } catch {
          // Shown as failed below; the next list refresh tries again.
        }
        for (const key of missing) {
          const value = titles[key] || { state: "failed" };
          releases.set(key, { value, until: Date.now() + (value.state === "ok" ? RELEASE_KEEP_MS : 60_000) });
        }
        refreshReleaseBlocks(new Set(missing));
      }
    } finally {
      releasesLoading = false;
    }
  }

  function downloadBlock(download) {
    if (!download) return null;
    const wrapper = node("div", "request-download");
    const percent = Number(download.percent);
    const known = Number.isFinite(percent);
    const phase = PHASES[download.phase] || "pobieranie";
    const parts = known ? [phase, `${percent}%`] : [phase];
    if (Number.isFinite(download.bytes_left) && Number.isFinite(download.bytes_total)) parts.push(`zostało ${bytes(download.bytes_left)} z ${bytes(download.bytes_total)}`);
    if (download.estimated_completion_at) parts.push(`koniec ok. ${clock(download.estimated_completion_at)}`);
    wrapper.append(dotted("metric-detail request-download-label", parts));
    const stuck = ["stalled", "import_blocked", "paused"].includes(download.phase);
    const track = node("div", `progress-track job-progress${known ? "" : " is-indeterminate"}${stuck ? " is-stuck" : ""}`);
    const fill = node("div", "progress-fill");
    if (known) fill.style.width = `${Math.min(100, percent)}%`;
    track.append(fill);
    wrapper.append(track);
    return wrapper;
  }

  function seasonProgress(request) {
    const rows = (request.season_progress || []).filter(entry => Number.isFinite(entry.season_number));
    if (!rows.length) return null;
    const line = node("p", "request-seasons");
    for (const entry of rows) {
      const aired = Number(entry.episodes_aired) || 0;
      const available = Number(entry.episodes_available) || 0;
      const chip = node("span", aired && available >= aired ? "subtitle-chip is-complete" : "subtitle-chip", aired ? `S${entry.season_number} ${available}/${aired}` : `S${entry.season_number} ${available}`);
      line.append(chip);
    }
    return line;
  }

  function actionsFor(request) {
    if (request.outcome === "failed") return ["retry", "cancel"];
    if (request.outcome && request.outcome !== "active") return [];
    if (request.status === "pending") return ["approve", "decline"];
    if (request.status === "completed" || request.state === "available") return [];
    return ["cancel"];
  }

  const ACTIONS = {
    approve: ["Akceptuj", "request-approve"],
    decline: ["Odrzuć", "request-danger"],
    cancel: ["Anuluj", "request-danger"],
    retry: ["Ponów", "request-approve"],
  };

  function requestCard(request) {
    const item = node("li", "request-card");
    item.dataset.id = request.id;
    cardRequests.set(item, request);
    const poster = node("div", "request-poster");
    if (request.poster_url) {
      const image = node("img", "");
      image.src = request.poster_url;
      image.alt = "";
      image.loading = "lazy";
      image.decoding = "async";
      image.addEventListener("error", () => image.remove());
      poster.append(image);
    }
    poster.append(node("span", "request-poster-type", request.media_type === "series" ? "Serial" : "Film"));
    item.append(poster);

    const body = node("div", "request-body");
    const heading = node("div", "request-heading");
    const title = node("h3", "request-title activity-title");
    title.textContent = request.title || `Prośba ${request.id}`;
    if (request.year) title.append(node("span", "request-year", ` ${request.year}`));
    const [kind, label] = STATES[request.state] || ["queued", request.state || request.status || "?"];
    heading.append(title, node("span", `job-state job-state-${kind} request-state`, label));
    body.append(heading);

    const who = request.requested_by_username || (request.requested_by_app ? request.requested_by_app : request.requested_by_user_id ? `#${request.requested_by_user_id}` : "");
    const meta = [
      seasonsText(request),
      who && `zamówił(a) ${who}`,
      request.source === "watchlist" && "z listy do obejrzenia",
      ago(request.created_at),
    ].filter(Boolean);
    body.append(dotted("metric-detail request-meta", meta), releaseBlock(request));

    const progress = seasonProgress(request);
    if (progress) body.append(progress);
    if (request.outcome === "active" && request.state !== "available") {
      const download = downloadBlock(request.download);
      if (download) body.append(download);
    }
    if (request.last_error && request.outcome !== "declined" && request.outcome !== "cancelled") body.append(node("p", "metric-detail request-error", request.last_error));
    if (request.outcome_reason) body.append(node("p", "metric-detail request-reason", `Powód: ${request.outcome_reason}`));

    const actions = node("div", "request-actions");
    for (const action of actionsFor(request)) {
      const [text, className] = ACTIONS[action];
      const button = node("button", `settings-command request-action ${className}`, text);
      button.type = "button";
      button.disabled = busy.has(request.id);
      button.addEventListener("click", () => void runAction(request, action, item));
      actions.append(button);
    }
    const history = node("button", "settings-command request-action request-history-toggle", "Historia");
    history.type = "button";
    history.setAttribute("aria-expanded", "false");
    history.addEventListener("click", () => void toggleHistory(request, item, history));
    actions.append(history);
    body.append(actions);
    item.append(body);
    return item;
  }

  async function runAction(request, action, item) {
    const name = request.title || `prośby ${request.id}`;
    let reason = "";
    if (action === "decline" || action === "cancel") {
      const asked = window.prompt(action === "decline" ? `Odrzucić „${name}”? Możesz podać powód (opcjonalnie):` : `Anulować „${name}”? Możesz podać powód (opcjonalnie):`, "");
      if (asked === null) return;
      reason = asked.trim().slice(0, 500);
    }
    busy.add(request.id);
    for (const button of item.querySelectorAll(".request-action:not(.request-history-toggle)")) button.disabled = true;
    try {
      const updated = await send(`/api/requests/${encodeURIComponent(request.id)}/${action}`, "POST", reason ? { reason } : {});
      busy.delete(request.id);
      status.textContent = ({ approve: "Prośba zaakceptowana.", decline: "Prośba odrzucona.", cancel: "Prośba anulowana.", retry: "Prośba wysłana ponownie." })[action];
      if (updated && updated.id) {
        if (updated.poster_url) updated.poster_url = request.poster_url;
        updated.requested_by_username = request.requested_by_username;
        item.replaceWith(requestCard(updated));
      }
    } catch (error) {
      busy.delete(request.id);
      for (const button of item.querySelectorAll(".request-action")) button.disabled = false;
      status.textContent = `Nie udało się: ${errorText(error)}`;
    }
    void refreshSummary();
  }

  async function toggleHistory(request, item, button) {
    const open = item.querySelector(".request-events");
    if (open) {
      open.remove();
      button.setAttribute("aria-expanded", "false");
      return;
    }
    button.setAttribute("aria-expanded", "true");
    const events = node("ol", "request-events");
    events.append(node("li", "metric-detail", "Ładowanie historii…"));
    item.querySelector(".request-body").append(events);
    try {
      const value = await getJSON(`/api/requests/${encodeURIComponent(request.id)}/events`);
      const rows = (value.items || []).map(event => {
        const row = node("li", "request-event");
        row.append(node("span", "request-event-time", clock(event.created_at)));
        const text = node("span", "request-event-text", EVENTS[event.type] || event.type);
        if (event.actor_username) text.append(node("span", "request-event-actor", ` · ${event.actor_username}`));
        row.append(text);
        if (event.message) row.append(node("span", "metric-detail request-event-message", event.message));
        return row;
      });
      events.replaceChildren(...(rows.length ? rows : [node("li", "metric-detail", "Brak wpisów w historii.")]));
    } catch (error) {
      events.replaceChildren(node("li", "metric-detail", `Historia: ${errorText(error)}`));
    }
  }

  function currentFilters() {
    const params = new URLSearchParams();
    if (view) params.set("view", view);
    if (typeInput.value) params.set("media_type", typeInput.value);
    if (userInput.value) params.set("requested_by_user_id", userInput.value);
    if (queryInput.value.trim()) params.set("q", queryInput.value.trim());
    return params;
  }

  async function loadList(append) {
    const request = ++listRequest;
    const params = currentFilters();
    if (append && nextCursor) params.set("cursor", nextCursor);
    more.disabled = true;
    if (!append) status.textContent = "Ładowanie próśb…";
    try {
      const value = await getJSON(`/api/requests?${params}`);
      if (request !== listRequest) return;
      const items = value.items || [];
      const cards = items.map(requestCard);
      if (append) list.append(...cards);
      else list.replaceChildren(...cards);
      activeDownloads = items.some(item => item.download && item.outcome === "active");
      nextCursor = value.page?.has_more ? value.page.next_cursor || "" : "";
      more.hidden = !nextCursor;
      listLoaded = true;
      void loadReleases();
      const shown = list.children.length;
      const filtered = params.has("media_type") || params.has("requested_by_user_id") || params.has("q");
      status.textContent = shown === 0 ? (filtered ? "Żadna prośba nie pasuje do filtrów." : view === "needs_approval" ? "Nic nie czeka na akceptację." : "Brak próśb w tym widoku.")
        : nextCursor ? `Pokazano: ${shown} (jest więcej)` : `Pokazano: ${shown}`;
    } catch (error) {
      if (request !== listRequest) return;
      status.textContent = `Prośby: ${errorText(error)}`;
    } finally {
      if (request === listRequest) more.disabled = false;
      schedule();
    }
  }

  async function loadUsers() {
    try {
      const value = await getJSON("/api/requests/users");
      users.clear();
      for (const account of value.items || []) users.set(account.id, account.username);
    } catch {
      return;
    }
    const selected = userInput.value;
    userInput.replaceChildren(new Option("Wszyscy użytkownicy", ""), ...[...users].map(([id, name]) => new Option(name, id)));
    userInput.value = users.has(selected) ? selected : "";
  }

  // --- Server-wide settings ---

  function field(label, input, hint) {
    const row = node("label", input.type === "checkbox" ? "settings-toggle" : "request-field");
    const copy = node("span", "request-field-label", label);
    if (hint) copy.append(node("small", "metric-detail", hint));
    row.append(copy, input);
    return row;
  }

  function checkbox(checked) {
    const input = node("input", "");
    input.type = "checkbox";
    input.checked = !!checked;
    return input;
  }

  function number(value, min) {
    const input = node("input", "request-number");
    input.type = "number";
    input.min = String(min);
    input.max = "100000";
    input.step = "1";
    input.inputMode = "numeric";
    if (value !== null && value !== undefined) input.value = String(value);
    return input;
  }

  function select(options, value) {
    const input = node("select", "request-select");
    for (const [key, label] of options) input.append(new Option(label, key));
    input.value = value;
    return input;
  }

  function readNumber(input, min, label) {
    const value = Number(input.value);
    if (input.value.trim() === "" || !Number.isInteger(value) || value < min) throw new Error(`${label}: podaj liczbę całkowitą od ${min}`);
    return value;
  }

  function saveMessage(error) {
    if (error.status === 412 || error.status === 428) return "Ktoś zmienił to w międzyczasie. Wczytano aktualne wartości, wprowadź zmiany jeszcze raz.";
    return `Nie zapisano: ${errorText(error)}`;
  }

  async function loadSettings(message) {
    settingsBody.replaceChildren(node("p", "metric-detail", "Ładowanie ustawień…"));
    let data;
    try {
      data = await getJSON("/api/requests/settings");
    } catch (error) {
      settingsBody.replaceChildren(node("p", "metric-detail", `Ustawienia próśb: ${errorText(error)}`));
      return;
    }
    const value = data.value || {};
    const enabled = checkbox(value.requests_enabled);
    const auto = checkbox(value.global_auto_approval_enabled);
    const dual = checkbox(value.force_dual_quality);
    const watchlist = Object.hasOwn(value, "watchlist_requests") ? checkbox(value.watchlist_requests) : null;
    const max = number(value.global_max_requests, 0);
    const days = number(value.global_window_days, 1);
    const form = node("form", "request-form");
    form.append(
      field("Prośby włączone", enabled, "Użytkownicy mogą prosić o nowe tytuły"),
      field("Akceptuj automatycznie", auto, "Domyślnie dla wszystkich kont"),
      field("Zawsze 1080p i 4K", dual, "Każda prośba pobiera obie jakości"),
    );
    if (watchlist) form.append(field("Prośby z listy do obejrzenia", watchlist, "Dodanie brakującego tytułu do listy tworzy prośbę"));
    const numbers = node("div", "request-number-row");
    numbers.append(field("Limit próśb", max, "0 = bez limitu"), field("Okres (dni)", days));
    form.append(numbers);
    const footer = node("div", "request-form-footer");
    const result = node("p", "metric-detail request-form-status", message || "");
    result.setAttribute("role", "status");
    const save = node("button", "settings-command request-save", "Zapisz ustawienia");
    save.type = "submit";
    footer.append(result, save);
    form.append(footer);
    form.addEventListener("submit", async event => {
      event.preventDefault();
      let next;
      try {
        next = {
          ...value,
          requests_enabled: enabled.checked,
          global_auto_approval_enabled: auto.checked,
          force_dual_quality: dual.checked,
          global_max_requests: readNumber(max, 0, "Limit próśb"),
          global_window_days: readNumber(days, 1, "Okres"),
        };
        if (watchlist) next.watchlist_requests = watchlist.checked;
      } catch (error) {
        result.textContent = error.message;
        return;
      }
      save.disabled = true;
      result.textContent = "Zapisywanie…";
      try {
        await send("/api/requests/settings", "PUT", { etag: data.etag, value: next });
        void loadSettings("Zapisano w Silo.");
        void refreshSummary();
      } catch (error) {
        if (error.status === 412 || error.status === 428) void loadSettings(saveMessage(error));
        else {
          save.disabled = false;
          result.textContent = saveMessage(error);
        }
      }
    });
    settingsBody.replaceChildren(form);
  }

  // --- Per-account limits ---

  const LIMIT_MODES = [["inherit", "Jak globalnie"], ["custom", "Własny limit"], ["unlimited", "Bez limitu"], ["blocked", "Zablokowane"]];
  const APPROVAL_MODES = [["inherit", "Jak globalnie"], ["manual", "Ręczna akceptacja"], ["auto", "Automatyczna akceptacja"], ["blocked", "Zablokowane"]];

  function usageText(usage) {
    if (!usage) return [];
    const parts = [];
    if (!usage.requests_enabled) parts.push("prośby wyłączone w Silo");
    else if (!usage.allowed) parts.push("nie może teraz prosić");
    if (usage.unlimited) parts.push("bez limitu");
    else parts.push(`wykorzystano ${usage.used} z ${usage.max_requests} w ciągu ${usage.window_days} dni`, `pozostało ${usage.remaining}`);
    parts.push(usage.auto_approve ? "akceptacja automatyczna" : "akceptacja ręczna");
    return parts;
  }

  function renderLimitsPicker() {
    const picker = select([["", "Wybierz użytkownika"], ...users], "");
    picker.id = "request-limit-user";
    const editor = node("div", "request-limit-editor");
    picker.addEventListener("change", () => {
      if (picker.value) void loadLimit(picker.value, editor);
      else editor.replaceChildren();
    });
    limitsBody.replaceChildren(field("Konto", picker), editor);
    if (!users.size) editor.append(node("p", "metric-detail", "Nie udało się pobrać listy kont z Silo."));
  }

  async function loadLimit(user, editor, message) {
    editor.replaceChildren(node("p", "metric-detail", "Ładowanie limitu…"));
    let data;
    try {
      data = await getJSON(`/api/requests/users/${encodeURIComponent(user)}/limit`);
    } catch (error) {
      editor.replaceChildren(node("p", "metric-detail", `Limit: ${errorText(error)}`));
      return;
    }
    const value = data.value || {};
    const usage = dotted("metric-detail request-usage", usageText(data.usage));
    const limitMode = select(LIMIT_MODES, value.limit_mode || "inherit");
    const max = number(value.max_requests, 0);
    const days = number(value.window_days, 1);
    const approval = select(APPROVAL_MODES, value.approval_mode || "inherit");
    const numbers = node("div", "request-number-row");
    numbers.append(field("Limit próśb", max), field("Okres (dni)", days));
    const syncCustom = () => {
      const custom = limitMode.value === "custom";
      max.disabled = days.disabled = !custom;
      numbers.classList.toggle("is-disabled", !custom);
    };
    limitMode.addEventListener("change", syncCustom);
    syncCustom();
    const form = node("form", "request-form");
    const footer = node("div", "request-form-footer");
    const result = node("p", "metric-detail request-form-status", message || "");
    result.setAttribute("role", "status");
    const save = node("button", "settings-command request-save", "Zapisz limit");
    save.type = "submit";
    footer.append(result, save);
    form.append(usage, field("Limit", limitMode), numbers, field("Akceptacja", approval), footer);
    form.addEventListener("submit", async event => {
      event.preventDefault();
      const next = { ...value, limit_mode: limitMode.value, approval_mode: approval.value, max_requests: null, window_days: null };
      try {
        if (limitMode.value === "custom") {
          next.max_requests = readNumber(max, 0, "Limit próśb");
          next.window_days = readNumber(days, 1, "Okres");
        }
      } catch (error) {
        result.textContent = error.message;
        return;
      }
      save.disabled = true;
      result.textContent = "Zapisywanie…";
      try {
        await send(`/api/requests/users/${encodeURIComponent(user)}/limit`, "PUT", { etag: data.etag, value: next });
        void loadLimit(user, editor, "Zapisano w Silo.");
      } catch (error) {
        if (error.status === 412 || error.status === 428) void loadLimit(user, editor, saveMessage(error));
        else {
          save.disabled = false;
          result.textContent = saveMessage(error);
        }
      }
    });
    editor.replaceChildren(form);
  }

  // --- Polling ---

  function schedule() {
    window.clearTimeout(timer);
    timer = null;
    if (document.visibilityState !== "visible") return;
    // The badge counts requests waiting for approval, so keep a slow poll
    // while the view is hidden; refresh the list too while it is open.
    const open = !section.hidden;
    timer = window.setTimeout(() => {
      void refreshSummary();
      if (!section.hidden && listLoaded && !nextCursor && !busy.size && !section.querySelector(".request-events")) void loadList(false);
    }, open && activeDownloads ? ACTIVE_POLL_MS : POLL_MS);
  }

  function onChange() {
    if (document.visibilityState === "visible" && !section.hidden) {
      void refreshSummary();
      if (!listLoaded) void loadUsers().then(() => loadList(false));
    } else schedule();
  }

  renderViews();
  filters.addEventListener("submit", event => {
    event.preventDefault();
    void loadList(false);
  });
  typeInput.addEventListener("change", () => void loadList(false));
  userInput.addEventListener("change", () => void loadList(false));
  queryInput.addEventListener("input", () => {
    window.clearTimeout(filterTimer);
    filterTimer = window.setTimeout(() => void loadList(false), 400);
  });
  more.addEventListener("click", () => void loadList(true));
  document.getElementById("request-options-open").addEventListener("click", () => {
    optionsDialog.showModal();
    if (settingsPanel.open) void loadSettings();
    else settingsPanel.open = true;
  });
  document.getElementById("request-options-close").addEventListener("click", () => optionsDialog.close());
  settingsPanel.addEventListener("toggle", () => { if (settingsPanel.open) void loadSettings(); });
  limitsPanel.addEventListener("toggle", async () => {
    if (!limitsPanel.open) return;
    if (!users.size) await loadUsers();
    renderLimitsPicker();
  });
  window.addEventListener("monitor-view-change", onChange);
  document.addEventListener("visibilitychange", onChange);
  void refreshSummary();
  return { refresh: refreshSummary };
})();
