"use strict";

// Tasks view: work Silo is doing right now, as in Silo's own server activity
// popover — running scheduled tasks, AI subtitle jobs and download preparations —
// plus whether each remote node is online and busy.
const Jobs = (() => {
  const ACTIVE_POLL_MS = 5_000;
  const BACKGROUND_POLL_MS = 30_000;
  const section = document.querySelector('[data-view="tasks"]');
  const list = document.getElementById("jobs");
  const summary = document.getElementById("jobs-summary");
  const freshness = document.getElementById("jobs-freshness");
  const badge = document.getElementById("tasks-badge");
  // The Nodes tab shows the download preparations each node runs, so it
  // needs the same fast refresh as this view.
  const nodesSection = document.querySelector('[data-view="infrastructure"]');
  const watched = () => !section.hidden || (nodesSection && !nodesSection.hidden);
  let timer = null, inFlight = false, lastLoadedAt = null;

  function node(tag, className, text) {
    const element = document.createElement(tag);
    if (className) element.className = className;
    if (text !== undefined && text !== null && text !== "") element.textContent = text;
    return element;
  }

  function elapsed(iso) {
    const started = Date.parse(iso);
    if (!Number.isFinite(started)) return "";
    const seconds = Math.max(0, Math.round((Date.now() - started) / 1000));
    if (seconds < 60) return `${seconds}s`;
    const minutes = Math.floor(seconds / 60);
    if (minutes < 60) return `${minutes}m ${seconds % 60}s`;
    return `${Math.floor(minutes / 60)}h ${minutes % 60}m`;
  }

  function episodeLabel(season, episode) {
    if (!Number.isFinite(season) || !Number.isFinite(episode)) return "";
    return `S${String(season).padStart(2, "0")}E${String(episode).padStart(2, "0")}`;
  }

  function capitalize(value) {
    return value ? value.charAt(0).toUpperCase() + value.slice(1) : "";
  }

  // percent: 0–100, null for work without measurable progress, undefined for no bar.
  function row({ title, subtitle, details, state, percent }) {
    const item = node("li", "job-row");
    const heading = node("div", "job-heading");
    const copy = node("div", "job-copy");
    copy.append(node("strong", "job-title", title));
    if (subtitle) copy.append(node("span", "job-subtitle", subtitle));
    heading.append(copy);
    heading.append(node("span", `job-state job-state-${state.kind}`, state.label));
    item.append(heading);
    const meta = details.filter(Boolean);
    if (meta.length) item.append(node("p", "metric-detail job-meta", meta.join(" · ")));
    if (percent !== undefined) {
      const track = node("div", percent === null ? "progress-track job-progress is-indeterminate" : "progress-track job-progress");
      const fill = node("div", "progress-fill");
      if (percent !== null) fill.style.width = `${Math.min(100, Math.max(0, percent))}%`;
      track.append(fill);
      item.append(track);
    }
    return item;
  }

  function taskRow(task) {
    const progress = Number(task.progress);
    const cancelling = task.state === "cancelling";
    return row({
      title: task.name || task.key,
      subtitle: task.description,
      details: [capitalize(task.category), task.started_at && `trwa ${elapsed(task.started_at)}`],
      state: cancelling ? { kind: "warning", label: "Anulowanie" }
        : { kind: "running", label: progress > 0 ? `${Math.floor(progress)}%` : "W toku" },
      percent: progress > 0 ? progress : null,
    });
  }

  function subtitleRow(job) {
    const progress = Number(job.progress);
    const queued = job.status === "queued" || job.status === "pending";
    const episode = [episodeLabel(job.season_number, job.episode_number), job.episode_title].filter(Boolean).join(" ");
    const languages = [job.source_language, job.target_language].filter(Boolean).map(value => value.toUpperCase()).join(" → ");
    return row({
      title: job.title || `Plik ${job.media_file_id}`,
      subtitle: episode,
      details: [
        `${PL.jobKind(job.kind)}${languages ? ` ${languages}` : ""}`,
        job.progress_message,
        job.model || job.engine,
        job.requested_by && `zlecił ${job.requested_by}`,
        job.created_at && `${elapsed(job.created_at)} temu`,
      ],
      state: queued ? { kind: "queued", label: "W kolejce" }
        : { kind: "running", label: progress > 0 ? `${Math.floor(progress * 100)}%` : "W toku" },
      percent: !queued && progress > 0 ? progress * 100 : null,
    });
  }

  function preparationRow(job) {
    const item = row({
      title: Preparations.title(job),
      subtitle: Preparations.subtitle(job),
      details: [],
      state: Preparations.stateBadge(job),
      percent: undefined,
    });
    if (job.state === "running") item.append(Preparations.progressBar(job));
    item.append(Preparations.detailList(job), Preparations.stopButton(job));
    return item;
  }

  // Mirrors the Nodes tab's health rule: a check older than 45 s is unknown.
  function nodeRow(item) {
    const checked = Date.parse(item.last_health_check);
    const fresh = Number.isFinite(checked) && Date.now() - checked <= 45_000 && checked <= Date.now() + 5_000;
    const jobs = Math.max(0, Number(item.active_jobs) || 0);
    const maxJobs = Number(item.max_jobs) > 0 ? Number(item.max_jobs) : null;
    const draining = item.drain_state === "draining" || item.drain_state === "drained";
    let state;
    if (!item.enabled) state = { kind: "queued", label: "Wyłączony" };
    else if (!fresh || typeof item.healthy !== "boolean") state = { kind: "warning", label: "Brak kontaktu" };
    else if (!item.healthy) state = { kind: "error", label: "Offline" };
    else if (draining) state = { kind: "warning", label: item.drain_state === "draining" ? "Opróżnianie" : "Opróżniony" };
    else state = jobs > 0 ? { kind: "running", label: "Zajęty" } : { kind: "online", label: "Online" };
    const egress = Number(item.egress_kbps);
    return row({
      title: item.name || `Węzeł ${item.id}`,
      subtitle: [`Węzeł ${item.type || ""}`.trim(), item.group].filter(Boolean).join(" · "),
      details: [
        maxJobs ? `zadania: ${jobs}/${maxJobs}` : PL.count(jobs, ["zadanie", "zadania", "zadań"]),
        egress > 0 && `${(egress / 1000).toFixed(1)} Mb/s wychodzące`,
        item.last_health_check && `sprawdzono ${elapsed(item.last_health_check)} temu`,
      ],
      state,
      percent: maxJobs && item.enabled ? (jobs / maxJobs) * 100 : undefined,
    });
  }

  function group(title, rows) {
    const wrapper = node("section", "job-group");
    const heading = node("div", "job-group-heading");
    heading.append(node("h3", "", title));
    heading.append(node("span", "metric-detail", String(rows.length)));
    const items = node("ol", "job-list");
    items.append(...rows);
    wrapper.append(heading, items);
    return wrapper;
  }

  function render(data, nodes) {
    const tasks = data.tasks?.items || [];
    const subtitles = data.subtitle_ai?.items || [];
    const preparations = Preparations.set(data.preparations?.items);
    const total = tasks.length + subtitles.length + preparations.length;

    badge.textContent = total > 99 ? "99+" : String(total);
    badge.setAttribute("aria-label", `Aktywne zadania: ${total}`);
    badge.hidden = total === 0;
    summary.textContent = total === 0 ? "Bezczynny" : `Aktywne: ${total}`;

    const groups = [];
    if (tasks.length) groups.push(group("Zadania zaplanowane", tasks.map(taskRow)));
    if (subtitles.length) groups.push(group("Napisy AI", subtitles.map(subtitleRow)));
    if (preparations.length) groups.push(group("Przygotowanie pobrań", preparations.map(preparationRow)));
    if (!groups.length) {
      const empty = node("div", "empty-state");
      const icon = node("span", "empty-icon");
      icon.setAttribute("aria-hidden", "true");
      icon.append(node("span", "ui-icon icon-tasks"));
      empty.append(icon, node("strong", "", "Nic nie jest uruchomione"), node("span", "", "Tutaj pojawią się zadania, tłumaczenia i przygotowania pobrań."));
      groups.push(empty);
    }
    const unavailable = [
      [data.tasks, "zadania"],
      [data.subtitle_ai, "napisy AI"],
      [data.preparations, "przygotowanie pobrań"],
    ].filter(([value]) => value && value.available === false).map(([, label]) => label);
    if (nodes) {
      const sorted = [...nodes].sort((a, b) => String(a.type).localeCompare(String(b.type)) || String(a.name).localeCompare(String(b.name)));
      if (sorted.length) groups.push(group("Węzły", sorted.map(nodeRow)));
      else groups.push(node("p", "metric-detail job-unavailable", "Brak zdalnych węzłów: odtwarzanie i transkodowanie działa na serwerze Silo."));
    } else unavailable.push("węzły");
    if (unavailable.length) groups.push(node("p", "metric-detail job-unavailable", `Niedostępne na tym serwerze: ${unavailable.join(", ")}`));
    list.replaceChildren(...groups);
  }

  function updateFreshness(error) {
    if (error) {
      freshness.textContent = lastLoadedAt ? `Zadania: ${error} (ostatnia aktualizacja ${elapsed(lastLoadedAt.toISOString())} temu)` : `Zadania: ${error}`;
      freshness.classList.add("is-stale");
      return;
    }
    freshness.textContent = `Zadania: zaktualizowano ${new Intl.DateTimeFormat((globalThis.I18N_LOCALE || "pl-PL"), { hour: "numeric", minute: "2-digit", second: "2-digit" }).format(lastLoadedAt)}`;
    freshness.classList.remove("is-stale");
  }

  async function refresh() {
    if (inFlight) return;
    inFlight = true;
    try {
      const [response, nodes] = await Promise.all([
        fetch("/api/jobs", { cache: "no-store", signal: AbortSignal.timeout(10_000) }),
        fetch("/api/nodes", { cache: "no-store", signal: AbortSignal.timeout(10_000) })
          .then(result => (result.ok ? result.json() : null))
          .then(value => (Array.isArray(value) ? value : null))
          .catch(() => null),
      ]);
      const value = await response.json().catch(() => null);
      if (!response.ok || !value) throw new Error(value?.error || `HTTP ${response.status}`);
      lastLoadedAt = new Date();
      render(value, nodes);
      updateFreshness();
    } catch (error) {
      updateFreshness(error.name === "TimeoutError" ? "Przekroczono czas oczekiwania" : error.message || "Niedostępne");
    } finally {
      inFlight = false;
    }
  }

  function schedule() {
    window.clearInterval(timer);
    timer = null;
    if (document.visibilityState !== "visible") return;
    timer = window.setInterval(() => void refresh(), watched() ? ACTIVE_POLL_MS : BACKGROUND_POLL_MS);
  }

  function onChange() {
    schedule();
    if (document.visibilityState === "visible" && watched()) void refresh();
  }

  window.addEventListener("monitor-view-change", onChange);
  document.addEventListener("visibilitychange", onChange);
  void refresh();
  schedule();
  return { refresh };
})();

// The Tasks view holds four separate lists; buttons under the heading switch
// between them, so none sits at the bottom of another.
(() => {
  const bar = document.getElementById("task-tabs");
  const sections = [...document.querySelectorAll("[data-task-tab]")];
  if (!bar || !sections.length) return;
  const names = { active: "Aktywne", downloads: "Pobrania", trickplay: "Trickplay", diagnostics: "Raporty błędów" };
  const buttons = sections.map(section => {
    const button = document.createElement("button");
    button.type = "button";
    button.setAttribute("role", "tab");
    button.textContent = names[section.dataset.taskTab];
    button.addEventListener("click", () => {
      show(section.dataset.taskTab);
      button.focus();
    });
    return button;
  });
  function show(key) {
    sections.forEach((section, index) => {
      const selected = section.dataset.taskTab === key;
      section.classList.toggle("is-other-tab", !selected);
      buttons[index].className = selected ? "request-view active" : "request-view";
      buttons[index].setAttribute("aria-selected", String(selected));
      if (selected) section.querySelector(".section-heading").after(bar);
    });
  }
  bar.append(...buttons);
  show("active");
})();
