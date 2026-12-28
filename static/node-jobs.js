"use strict";

// Task history on a node card: the download preparations the node ran and the
// streams it served, newest first, with who asked for what file in which
// quality. Siloscope records preparations itself, because Silo forgets one
// once it finishes. Node cards are rebuilt on every refresh, so the history
// lives here and each card asks for a fresh section.
const NodeJobs = (() => {
  const PAGE = 30;
  const REFRESH_MS = 30_000;
  const OPEN_KEY = "siloscope.nodeJobs.open";
  const FILTERS = [["all", "Wszystko"], ["preparation", "Pobrania"], ["stream", "Strumienie"]];
  const METHODS = { direct_play: "Odtwarzanie bezpośrednie", direct_stream: "Direct stream", transcode: "Transkodowanie" };
  const DECISIONS = { direct: "bez zmian", copy: "kopiowany", transcode: "transkodowany" };

  // Per node: { items, more, loading, error, loadedAt, filter }.
  const histories = new Map();
  // Rows whose details are open, so a card rebuild keeps them open.
  const openRows = new Set();
  let open = new Set();
  try {
    open = new Set(JSON.parse(localStorage.getItem(OPEN_KEY) || "[]").map(String));
  } catch {
    // Remembering which histories are open is only a convenience.
  }

  function saveOpen() {
    try {
      localStorage.setItem(OPEN_KEY, JSON.stringify([...open]));
    } catch {
      // See above.
    }
  }

  const el = (tag, className, text) => Preparations.element(tag, className, text);

  const dateTime = new Intl.DateTimeFormat((globalThis.I18N_LOCALE || "pl-PL"), { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
  const timeOnly = new Intl.DateTimeFormat((globalThis.I18N_LOCALE || "pl-PL"), { hour: "2-digit", minute: "2-digit" });

  function when(ms) {
    if (!Number.isFinite(ms)) return "";
    return dateTime.format(new Date(ms));
  }

  // "16 gru, 10:01 → 10:48 (47 min)", with the end's date only when it differs.
  function period(start, end) {
    if (!Number.isFinite(start)) return end ? when(end) : "";
    if (!Number.isFinite(end)) return `${when(start)} → trwa`;
    const sameDay = new Date(start).toDateString() === new Date(end).toDateString();
    const duration = Preparations.span((end - start) / 1000);
    return `${when(start)} → ${sameDay ? timeOnly.format(new Date(end)) : when(end)}${duration ? ` (${duration})` : ""}`;
  }

  function episode(season, number) {
    if (season == null || number == null) return "";
    return `S${String(season).padStart(2, "0")}E${String(number).padStart(2, "0")}`;
  }

  function resolution(value) {
    const text = String(value || "").trim();
    if (!text || text.toLowerCase() === "unknown") return "";
    return text;
  }

  // Who asked for a preparation: every requester, with their device.
  function requesters(job) {
    const list = Array.isArray(job.requesters) ? job.requesters : [];
    return list.map(r => {
      const device = [r.device_name, r.device_platform].filter(Boolean).join(", ");
      const name = r.profile_name && r.username && r.profile_name !== r.username ? `${r.username} (${r.profile_name})` : r.profile_name || r.username || "?";
      return device ? `${name} · ${device}` : name;
    }).join("; ");
  }

  // The quality a preparation asked for, in a few words.
  function preparationQuality(job) {
    const output = job.output || {};
    if (job.format === "remux") return `Remux do ${String(output.container || "").toUpperCase() || "?"}`;
    const video = String(output.video_codec).toLowerCase() === "copy" ? "obraz bez zmian"
      : [Preparations.codec(output.video_codec), resolution(output.resolution), output.bitrate_kbps ? `≤ ${Preparations.bitrate(output.bitrate_kbps)}` : ""].filter(Boolean).join(" ");
    return [video, output.tone_map_mode ? "HDR → SDR" : ""].filter(Boolean).join(" · ");
  }

  // Where a finished file is, how long Silo keeps it and who has fetched it.
  function fileRows(file, ready, expires) {
    if (file.state === "missing") return [["Plik", "Silo nie ma już tego pliku: został usunięty albo jego kodowanie przerwano"]];
    const devices = `pobrało: ${file.finished}, pobiera: ${file.downloading}, czeka: ${file.waiting}`;
    if (!ready) return [["Plik", "Usunięty z serwera; pobrane kopie zostają na urządzeniach"], ["Urządzenia", devices]];
    const size = Preparations.bytes(file.bytes) || "?";
    let until = "dopóki czeka na niego lub pobiera go urządzenie";
    if (file.state === "cached") {
      until = expires > Date.now() ? `${when(expires)}, a przy braku miejsca krócej` : "zniknie przy najbliższym czyszczeniu";
    }
    return [
      ["Plik", file.location === "server" ? `na serwerze Silo, ${size}` : `na węźle ${file.location_name || file.location}, ${size}`],
      ["Dostępny do", until],
      ["Urządzenia", devices],
    ];
  }

  function preparationRow(entry) {
    const job = { ...(entry.job || {}), state: entry.state };
    const file = entry.state === "done" ? entry.file : null;
    const ready = file?.state === "in_use" || file?.state === "cached";
    const badge = !file || ready ? Preparations.stateBadge(job) : { kind: "queued", label: "Usunięty" };
    if (ready) badge.label = "Gotowy do pobrania";
    const who = requesters(job);
    const expires = file?.state === "cached" ? Date.parse(file.expires_at) : NaN;
    const summary = [when(entry.created_at ?? entry.at), who, preparationQuality(job), expires > Date.now() ? `dostępny do ${when(expires)}` : ""].filter(Boolean).join(" · ");
    const rows = Preparations.details(job).filter(([label]) => label !== "Dla" && label !== "Wykonuje");
    rows.unshift(["Zlecił", who || "brak danych"]);
    rows.splice(1, 0, ["Zlecono", when(entry.created_at) || "brak danych"]);
    if (entry.started_at) rows.push(["Kodowanie", period(entry.started_at, entry.finished_at)]);
    if (entry.state === "canceled") rows.push(["Uwagi", entry.started_at ? "Przerwane, zanim plik był gotowy" : "Usunięte z kolejki, zanim węzeł je wykonał"]);
    if (file) rows.push(...fileRows(file, ready, expires));
    else if (entry.state === "done") rows.push(["Uwagi", "Kodowanie się zakończyło; Silo nie odróżnia gotowego pliku od przerwania przez administratora"]);
    return row(`preparation:${entry.id}`, "Pobranie", Preparations.title(job), Preparations.subtitle(job), badge, summary, rows);
  }

  function track(codec, channels) {
    return [Preparations.codec(codec), Preparations.channels(channels)].filter(Boolean).join(" ");
  }

  function streamRow(entry) {
    const s = entry.stream || {};
    const title = s.series_name || s.title || "Nieznany tytuł";
    const subtitle = s.series_name ? [episode(s.season_number, s.episode_number), s.episode_name].filter(Boolean).join(" ") : "";
    const user = s.profile && s.user && s.profile !== s.user ? `${s.user} (${s.profile})` : s.user || s.profile || "";
    const method = METHODS[s.method] || s.method || "Strumień";
    const active = entry.state === "active";
    const badge = { kind: active ? "running" : s.method === "transcode" ? "warning" : "queued", label: active ? "Trwa" : method };
    const target = [String(s.container || "").toUpperCase(), Preparations.codec(s.stream_video_codec), resolution(s.stream_resolution), Preparations.bitrate(s.stream_bitrate_kbps)].filter(Boolean).join(" ");
    const summary = [when(entry.started_at), user, target].filter(Boolean).join(" · ");
    const rows = [];
    rows.push(["Kto", user || "brak danych"]);
    const device = [s.device, s.platform].filter(Boolean).join(", ");
    if (device) rows.push(["Urządzenie", device]);
    rows.push(["Czas", period(entry.started_at, entry.finished_at)]);
    if (s.played_seconds > 0) rows.push(["Obejrzane", Preparations.span(s.played_seconds)]);
    rows.push(["Sposób", method]);
    rows.push(["Źródło", [Preparations.codec(s.source_video_codec), resolution(s.source_resolution), s.source_dynamic_range && s.source_dynamic_range !== "SDR" ? s.source_dynamic_range : "",
      track(s.source_audio_codec, s.source_audio_channels), Preparations.bitrate(s.source_bitrate_kbps)].filter(Boolean).join(" · ") || "brak danych"]);
    const video = s.video_decision ? `obraz ${DECISIONS[s.video_decision] || s.video_decision}` : "";
    const audio = s.audio_decision ? `dźwięk ${DECISIONS[s.audio_decision] || s.audio_decision}` : "";
    rows.push(["Strumień", [String(s.container || "").toUpperCase(), Preparations.codec(s.stream_video_codec), resolution(s.stream_resolution), Preparations.bitrate(s.stream_bitrate_kbps),
      track(s.stream_audio_codec, s.stream_audio_channels)].filter(Boolean).join(" · ") || "brak danych"]);
    if (video || audio) rows.push(["Decyzje", [video, audio].filter(Boolean).join(", ")]);
    if (s.tone_mapping) rows.push(["Tone mapping", s.tone_mapping]);
    if (s.hw_encode) rows.push(["Akceleracja", String(s.hw_encode).toUpperCase()]);
    if (s.reason) rows.push(["Powód", s.reason.split(",").map(reason => reason.replace(/_/g, " ")).join(", ")]);
    return row(`stream:${entry.id}`, "Strumień", title, subtitle, badge, summary, rows);
  }

  // One collapsible history row: the summary line opens the full details.
  function row(key, kind, title, subtitle, badge, summary, rows) {
    const item = el("li", "node-job");
    const details = el("details", "node-job-details");
    details.open = openRows.has(key);
    details.addEventListener("toggle", () => (details.open ? openRows.add(key) : openRows.delete(key)));
    const head = el("summary", "node-job-summary");
    const copy = el("div", "job-copy");
    const heading = el("strong", "job-title", title);
    copy.append(heading);
    if (subtitle) copy.append(el("span", "job-subtitle", subtitle));
    copy.append(el("span", "node-job-meta", `${kind} · ${summary}`));
    head.append(copy, el("span", `job-state job-state-${badge.kind}`, badge.label));
    const list = el("dl", "prep-details");
    for (const [label, value] of rows) list.append(el("dt", "", label), el("dd", "", value));
    details.append(head, list);
    item.append(details);
    return item;
  }

  async function load(node, append = false) {
    const id = String(node.id);
    const history = histories.get(id) || { items: [], more: false, filter: "all" };
    if (history.loading) return;
    history.loading = true;
    histories.set(id, history);
    const params = new URLSearchParams({ name: node.name || "", limit: String(PAGE) });
    if (append && history.items.length) {
      const last = history.items[history.items.length - 1];
      params.set("before", String(last.at));
      params.set("after", `${last.kind}:${last.id}`);
    }
    try {
      const response = await fetch(`/api/nodes/${encodeURIComponent(id)}/jobs?${params}`, { cache: "no-store", headers: { Accept: "application/json" }, signal: AbortSignal.timeout(10_000) });
      if (!response.ok) throw new Error(String(response.status));
      const payload = await response.json();
      const items = Array.isArray(payload.items) ? payload.items : [];
      history.items = append ? [...history.items, ...items] : items;
      history.more = Boolean(payload.more);
      history.available = payload.available !== false;
      history.error = false;
    } catch {
      history.error = true;
    } finally {
      history.loading = false;
      history.loadedAt = Date.now();
    }
    refresh(node);
  }

  function refresh(node) {
    const section = document.querySelector(`.node-card[data-node-id="${CSS.escape(String(node.id))}"] .node-jobs`);
    if (section) section.replaceWith(section_(node));
  }

  function body(node, history) {
    const wrapper = el("div", "node-jobs-body");
    const toolbar = el("div", "node-jobs-toolbar");
    const select = el("select", "range-select");
    select.setAttribute("aria-label", "Rodzaj zadań");
    for (const [key, label] of FILTERS) {
      const option = el("option", "", label);
      option.value = key;
      select.append(option);
    }
    select.value = history?.filter || "all";
    select.addEventListener("change", () => {
      const current = histories.get(String(node.id));
      if (current) current.filter = select.value;
      refresh(node);
    });
    toolbar.append(select);
    wrapper.append(toolbar);

    if (!history || (!history.items.length && history.loading)) {
      wrapper.append(el("p", "node-history-empty", "Ładowanie historii zadań"));
      return wrapper;
    }
    if (history.available === false) {
      wrapper.append(el("p", "node-history-empty", "Historia zadań wymaga bazy danych (DATABASE_PATH)."));
      return wrapper;
    }
    const filter = history.filter || "all";
    const items = history.items.filter(entry => filter === "all" || entry.kind === filter);
    if (!items.length) {
      wrapper.append(el("p", "node-history-empty", history.error ? "Nie udało się wczytać historii zadań" : "Brak zadań w historii"));
    } else {
      const list = el("ol", "node-job-list");
      list.append(...items.map(entry => (entry.kind === "stream" ? streamRow(entry) : preparationRow(entry))));
      wrapper.append(list);
    }
    if (history.more) {
      const more = el("button", "node-jobs-more", history.loading ? "Ładowanie…" : "Pokaż starsze");
      more.type = "button";
      more.disabled = Boolean(history.loading);
      more.addEventListener("click", () => void load(node, true));
      wrapper.append(more);
    }
    return wrapper;
  }

  // section_ builds the node card's history section, loading it when open.
  function section_(node) {
    const id = String(node.id);
    const history = histories.get(id);
    const section = el("details", "node-jobs");
    section.open = open.has(id);
    const summary = el("summary", "node-jobs-heading", "Historia zadań");
    if (history?.items?.length) summary.append(el("span", "node-jobs-count", history.more ? `${history.items.length}+` : String(history.items.length)));
    section.append(summary);
    if (section.open) section.append(body(node, history));
    section.addEventListener("toggle", () => {
      if (section.open) open.add(id);
      else open.delete(id);
      saveOpen();
      if (section.open && !section.querySelector(".node-jobs-body")) section.append(body(node, histories.get(id)));
      if (section.open) maybeLoad(node);
    });
    if (section.open) maybeLoad(node);
    return section;
  }

  function maybeLoad(node) {
    const history = histories.get(String(node.id));
    if (history?.loading) return;
    if (!history || Date.now() - (history.loadedAt || 0) > REFRESH_MS) {
      // A refresh replaces only the first page; one with older pages loaded keeps them.
      if (history && history.items.length > PAGE) return;
      queueMicrotask(() => void load(node));
    }
  }

  return { section: section_, preparationRow };
})();

// The Downloads tab in Tasks: every download preparation, wherever it ran, and
// whether Silo still holds its file.
(() => {
  const REFRESH_MS = 30_000;
  const section = document.querySelector('[data-task-tab="downloads"]');
  if (!section) return;
  const list = document.getElementById("downloads-list");
  const status = document.getElementById("downloads-status");
  const older = document.getElementById("downloads-older");
  let items = [], paged = false, loading = false;

  const visible = () => document.visibilityState === "visible" && !section.hidden && !section.classList.contains("is-other-tab");

  async function load(append = false) {
    if (loading) return;
    loading = true;
    older.disabled = true;
    const params = new URLSearchParams({ limit: "30" });
    const last = append ? items[items.length - 1] : null;
    if (last) {
      params.set("before", String(last.at));
      params.set("after", `${last.kind}:${last.id}`);
    }
    try {
      const response = await fetch(`/api/jobs/preparations?${params}`, { cache: "no-store", signal: AbortSignal.timeout(20_000) });
      const payload = await response.json().catch(() => null);
      if (!response.ok || !payload) throw new Error(payload?.error || `HTTP ${response.status}`);
      items = append ? [...items, ...payload.items] : payload.items;
      paged = append;
      older.hidden = !payload.more;
      status.textContent = payload.available === false ? "Historia zadań wymaga bazy danych (DATABASE_PATH)."
        : items.length ? "" : "Brak pobrań w historii";
      list.replaceChildren(...items.map(NodeJobs.preparationRow));
    } catch {
      status.textContent = "Nie udało się wczytać historii zadań";
    } finally {
      loading = false;
      older.disabled = false;
    }
  }

  // Older pages stay on screen while the tab is open.
  const refresh = () => { if (visible() && !paged) void load(); };
  older.addEventListener("click", () => void load(true));
  document.addEventListener("visibilitychange", refresh);
  let shown = false;
  new MutationObserver(() => {
    const now = visible();
    if (now && !shown) void load();
    shown = now;
  }).observe(section, { attributes: true, attributeFilter: ["hidden", "class"] });
  window.setInterval(refresh, REFRESH_MS);
})();
