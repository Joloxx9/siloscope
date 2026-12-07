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

  function duration(seconds) {
    if (!Number.isFinite(seconds) || seconds < 0) return "--";
    const total = Math.round(seconds);
    const h = Math.floor(total / 3600), m = Math.floor((total % 3600) / 60), s = total % 60;
    return h ? `${h}:${String(m).padStart(2, "0")}:${String(s).padStart(2, "0")}` : `${m}:${String(s).padStart(2, "0")}`;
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
      details: [capitalize(task.category), task.started_at && `running ${elapsed(task.started_at)}`],
      state: cancelling ? { kind: "warning", label: "Cancelling" }
        : { kind: "running", label: progress > 0 ? `${Math.floor(progress)}%` : "Running" },
      percent: progress > 0 ? progress : null,
    });
  }

  function subtitleRow(job) {
    const progress = Number(job.progress);
    const queued = job.status === "queued" || job.status === "pending";
    const episode = [episodeLabel(job.season_number, job.episode_number), job.episode_title].filter(Boolean).join(" ");
    const languages = [job.source_language, job.target_language].filter(Boolean).map(value => value.toUpperCase()).join(" → ");
    return row({
      title: job.title || `File ${job.media_file_id}`,
      subtitle: episode,
      details: [
        `${capitalize(job.kind || "subtitle")}${languages ? ` ${languages}` : ""}`,
        job.progress_message,
        job.model || job.engine,
        job.requested_by && `by ${job.requested_by}`,
        job.created_at && `${elapsed(job.created_at)} ago`,
      ],
      state: queued ? { kind: "queued", label: "Queued" }
        : { kind: "running", label: progress > 0 ? `${Math.floor(progress * 100)}%` : capitalize(job.status) || "Running" },
      percent: !queued && progress > 0 ? progress * 100 : null,
    });
  }

  function preparationRow(job) {
    const progress = job.progress;
    const percent = progress && progress.duration_seconds > 0 ? (progress.encoded_seconds / progress.duration_seconds) * 100 : null;
    const episode = [episodeLabel(job.season_number, job.episode_number), job.episode_name].filter(Boolean).join(" ");
    const kinds = { running: "running", queued: "queued", retrying: "warning", paused: "queued" };
    const label = job.state === "running" && percent !== null ? `${Math.floor(percent)}%`
      : job.state === "queued" && Number.isFinite(job.queue_position) ? `Queued #${job.queue_position}` : capitalize(job.state);
    return row({
      title: job.series_name || job.media_title,
      subtitle: job.series_name ? episode || job.media_title : "",
      details: [
        `Download ${job.format}`,
        job.worker?.name,
        progress && `${duration(progress.encoded_seconds)} / ${duration(progress.duration_seconds)}`,
        progress?.speed > 0 && `${progress.speed.toFixed(1)}×`,
        job.requesters?.[0]?.username && `for ${job.requesters[0].username}`,
        job.state === "retrying" && job.error,
      ],
      state: { kind: kinds[job.state] || "queued", label },
      percent: job.state === "running" ? percent : null,
    });
  }

  // Mirrors the Nodes tab's health rule: a check older than 45 s is unknown.
  function nodeRow(item) {
    const checked = Date.parse(item.last_health_check);
    const fresh = Number.isFinite(checked) && Date.now() - checked <= 45_000 && checked <= Date.now() + 5_000;
    const jobs = Math.max(0, Number(item.active_jobs) || 0);
    const maxJobs = Number(item.max_jobs) > 0 ? Number(item.max_jobs) : null;
    const draining = item.drain_state === "draining" || item.drain_state === "drained";
    let state;
    if (!item.enabled) state = { kind: "queued", label: "Disabled" };
    else if (!fresh || typeof item.healthy !== "boolean") state = { kind: "warning", label: "No contact" };
    else if (!item.healthy) state = { kind: "error", label: "Offline" };
    else if (draining) state = { kind: "warning", label: capitalize(item.drain_state) };
    else state = jobs > 0 ? { kind: "running", label: "Busy" } : { kind: "online", label: "Online" };
    const egress = Number(item.egress_kbps);
    return row({
      title: item.name || `Node ${item.id}`,
      subtitle: `${capitalize(item.type || "node")} node${item.group ? ` · ${item.group}` : ""}`,
      details: [
        `${maxJobs ? `${jobs}/${maxJobs}` : jobs} ${jobs === 1 && !maxJobs ? "job" : "jobs"}`,
        egress > 0 && `${(egress / 1000).toFixed(1)} Mbps out`,
        item.last_health_check && `checked ${elapsed(item.last_health_check)} ago`,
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
    const preparations = data.preparations?.items || [];
    const total = tasks.length + subtitles.length + preparations.length;

    badge.textContent = total > 99 ? "99+" : String(total);
    badge.setAttribute("aria-label", `${total} active ${total === 1 ? "task" : "tasks"}`);
    badge.hidden = total === 0;
    summary.textContent = total === 0 ? "Idle" : `${total} active`;

    const groups = [];
    if (tasks.length) groups.push(group("Scheduled tasks", tasks.map(taskRow)));
    if (subtitles.length) groups.push(group("AI subtitles", subtitles.map(subtitleRow)));
    if (preparations.length) groups.push(group("Download preparation", preparations.map(preparationRow)));
    if (!groups.length) {
      const empty = node("div", "empty-state");
      const icon = node("span", "empty-icon");
      icon.setAttribute("aria-hidden", "true");
      icon.append(node("span", "ui-icon icon-tasks"));
      empty.append(icon, node("strong", "", "Nothing running"), node("span", "", "Tasks, translations and download preparations will appear here."));
      groups.push(empty);
    }
    const unavailable = [
      [data.tasks, "tasks"],
      [data.subtitle_ai, "AI subtitles"],
      [data.preparations, "download preparation"],
    ].filter(([value]) => value && value.available === false).map(([, label]) => label);
    if (nodes) {
      const sorted = [...nodes].sort((a, b) => String(a.type).localeCompare(String(b.type)) || String(a.name).localeCompare(String(b.name)));
      if (sorted.length) groups.push(group("Nodes", sorted.map(nodeRow)));
      else groups.push(node("p", "metric-detail job-unavailable", "No remote nodes: playback and transcoding run on the Silo server."));
    } else unavailable.push("nodes");
    if (unavailable.length) groups.push(node("p", "metric-detail job-unavailable", `Not available on this server: ${unavailable.join(", ")}`));
    list.replaceChildren(...groups);
  }

  function updateFreshness(error) {
    if (error) {
      freshness.textContent = lastLoadedAt ? `Tasks: ${error} (last update ${elapsed(lastLoadedAt.toISOString())} ago)` : `Tasks: ${error}`;
      freshness.classList.add("is-stale");
      return;
    }
    freshness.textContent = `Tasks: Updated ${new Intl.DateTimeFormat(undefined, { hour: "numeric", minute: "2-digit", second: "2-digit" }).format(lastLoadedAt)}`;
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
      updateFreshness(error.name === "TimeoutError" ? "Request timed out" : error.message || "Unavailable");
    } finally {
      inFlight = false;
    }
  }

  function schedule() {
    window.clearInterval(timer);
    timer = null;
    if (document.visibilityState !== "visible") return;
    timer = window.setInterval(() => void refresh(), section.hidden ? BACKGROUND_POLL_MS : ACTIVE_POLL_MS);
  }

  function onChange() {
    schedule();
    if (document.visibilityState === "visible" && !section.hidden) void refresh();
  }

  window.addEventListener("monitor-view-change", onChange);
  document.addEventListener("visibilitychange", onChange);
  void refresh();
  schedule();
  return { refresh };
})();
