"use strict";

// Error reports (crashes, hangs, manual reports) that Silo's apps send to the server.
(() => {
  const section = document.querySelector(".diagnostics-section");
  const list = document.getElementById("diagnostics-list");
  const status = document.getElementById("diagnostics-status");
  const summary = document.getElementById("diagnostics-summary");
  const more = document.getElementById("diagnostics-more");
  const platform = document.getElementById("diagnostics-platform");
  const type = document.getElementById("diagnostics-type");
  if (!section || !list) return;

  const PLATFORMS = { ios: "iPhone / iPad", tvos: "Apple TV", android: "Android", "android-tv": "Android TV", roku: "Roku" };
  const TYPES = { crash: "Awaria", native_crash: "Awaria natywna", anr: "Brak odpowiedzi", hang: "Zawieszenie", abnormal_exit: "Nieoczekiwane zamknięcie", manual: "Zgłoszenie ręczne" };
  const STATES = { receiving: "Odbieranie", ready: "Gotowy", failed: "Błąd" };
  let reports = [];
  let cursor = "";
  let loading = false;
  let loadedAt = 0;
  let userNames = new Map();
  const open = new Set();
  const details = new Map();

  function node(tag, className, text) {
    const element = document.createElement(tag);
    if (className) element.className = className;
    if (text != null) element.textContent = text;
    return element;
  }
  const when = value => new Date(value).toLocaleString((globalThis.I18N_LOCALE || "pl-PL"), { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
  function size(bytes) {
    if (!Number.isFinite(bytes) || bytes <= 0) return "";
    const units = ["B", "KB", "MB", "GB"];
    let index = 0;
    while (bytes >= 1024 && index < units.length - 1) { bytes /= 1024; index++; }
    return `${bytes.toLocaleString((globalThis.I18N_LOCALE || "pl-PL"), { maximumFractionDigits: index ? 1 : 0 })} ${units[index]}`;
  }

  async function loadUsers() {
    try {
      const response = await fetch("/api/people", { cache: "no-store" });
      const people = response.ok ? await response.json() : [];
      const names = new Map();
      for (const person of Array.isArray(people) ? people : []) {
        for (const account of person.accounts || []) names.set(String(account.external_id), account.display_name || account.username || person.display_name);
      }
      userNames = names;
    } catch {
      // Reports still show, with the account number instead of a name.
    }
  }

  async function showDetail(report, holder) {
    holder.replaceChildren(node("p", "metric-detail", "Ładowanie szczegółów…"));
    try {
      let detail = details.get(report.id);
      if (!detail) {
        const response = await fetch(`/api/diagnostics/${encodeURIComponent(report.id)}`, { cache: "no-store" });
        const payload = await response.json().catch(() => ({}));
        if (!response.ok) throw new Error(payload.error || "Nie udało się odczytać raportu");
        detail = payload;
        details.set(report.id, detail);
      }
      const pre = node("pre", "diagnostics-manifest", JSON.stringify(detail.manifest ?? detail, null, 2));
      holder.replaceChildren(pre);
    } catch (error) {
      holder.replaceChildren(node("p", "metric-detail subtitle-error", error.message));
    }
  }

  function row(report) {
    const item = node("li", "job-row");
    const heading = node("div", "job-heading");
    const copy = node("div", "job-copy");
    copy.append(node("strong", "job-title", `${TYPES[report.report_type] || report.report_type} · ${PLATFORMS[report.platform] || report.platform}`));
    if (report.crash_summary) copy.append(node("span", "job-subtitle diagnostics-summary-text", report.crash_summary));
    heading.append(copy, node("span", `job-state${report.state === "failed" ? " subtitle-error" : ""}`, STATES[report.state] || report.state));
    item.append(heading);
    const user = userNames.get(String(report.user_id)) || `Konto ${report.user_id}`;
    const meta = [user, `Aplikacja ${report.app_version}${report.app_build ? ` (${report.app_build})` : ""}`, when(report.captured_at), size(report.blob_bytes), `#${report.short_id}`].filter(Boolean);
    item.append(node("p", "metric-detail job-meta", meta.join(" · ")));

    const actions = node("div", "subtitle-actions");
    const toggle = node("button", "settings-command subtitle-action", open.has(report.id) ? "Ukryj szczegóły" : "Szczegóły");
    toggle.type = "button";
    const holder = node("div", "diagnostics-detail");
    holder.hidden = !open.has(report.id);
    toggle.addEventListener("click", () => {
      if (open.has(report.id)) open.delete(report.id);
      else open.add(report.id);
      holder.hidden = !open.has(report.id);
      toggle.textContent = open.has(report.id) ? "Ukryj szczegóły" : "Szczegóły";
      if (open.has(report.id)) void showDetail(report, holder);
    });
    actions.append(toggle);
    if (report.state === "ready") {
      const download = node("a", "settings-command subtitle-action", "Pobierz");
      download.href = `/api/diagnostics/${encodeURIComponent(report.id)}/download`;
      download.setAttribute("download", "");
      actions.append(download);
    }
    const remove = node("button", "settings-command subtitle-action subtitle-delete", "Usuń");
    remove.type = "button";
    remove.addEventListener("click", async () => {
      if (!window.confirm(`Usunąć raport #${report.short_id}?`)) return;
      remove.disabled = true;
      try {
        const response = await fetch(`/api/diagnostics/${encodeURIComponent(report.id)}`, { method: "DELETE", headers: { "Content-Type": "application/json", "X-Siloscope-Settings": "1" }, body: "{}" });
        if (!response.ok) throw new Error((await response.json().catch(() => ({}))).error || "Nie udało się usunąć raportu");
        reports = reports.filter(entry => entry.id !== report.id);
        render();
      } catch (error) {
        remove.disabled = false;
        status.textContent = error.message;
      }
    });
    actions.append(remove);
    item.append(actions, holder);
    if (open.has(report.id)) void showDetail(report, holder);
    return item;
  }

  function render() {
    list.replaceChildren(...reports.map(row));
    more.hidden = !cursor;
    summary.textContent = reports.length ? `${reports.length}${cursor ? "+" : ""}` : "";
    if (!loading && !status.dataset.error) status.textContent = reports.length ? "" : "Brak raportów błędów";
  }

  async function load(append = false) {
    if (loading) return;
    loading = true;
    delete status.dataset.error;
    if (!append) status.textContent = "Ładowanie raportów…";
    const params = new URLSearchParams();
    if (platform.value) params.set("platform", platform.value);
    if (type.value) params.set("report_type", type.value);
    if (append && cursor) params.set("cursor", cursor);
    try {
      const [response] = await Promise.all([fetch(`/api/diagnostics?${params}`, { cache: "no-store" }), userNames.size ? null : loadUsers()]);
      const payload = await response.json().catch(() => ({}));
      if (!response.ok) throw new Error(payload.error || "Nie udało się pobrać raportów");
      const items = Array.isArray(payload.items) ? payload.items : [];
      reports = append ? reports.concat(items) : items;
      cursor = payload.page?.has_more ? payload.page.next_cursor || "" : "";
      loadedAt = Date.now();
      status.textContent = "";
    } catch (error) {
      status.dataset.error = "1";
      status.textContent = error.message;
    } finally {
      loading = false;
      render();
    }
  }

  platform.addEventListener("change", () => void load());
  type.addEventListener("change", () => void load());
  more.addEventListener("click", () => void load(true));
  const loadIfShown = () => { if (!section.hidden && Date.now() - loadedAt > 60_000) void load(); };
  new MutationObserver(loadIfShown).observe(section, { attributes: true, attributeFilter: ["hidden"] });
  loadIfShown();
})();
