"use strict";

// Settings "Zasilanie Silo": restart, shut down or start Silo through Unraid, with
// an on-screen countdown for anyone watching (server_power.go).
(() => {
  const root = document.getElementById("server-power");
  if (!root) return;
  const buttons = [...root.querySelectorAll("[data-power]")];
  const confirmBox = document.getElementById("server-power-confirm");
  const confirmText = document.getElementById("server-power-confirm-text");
  const confirmGo = document.getElementById("server-power-confirm-go");
  const confirmWarning = document.getElementById("server-power-confirm-warning");
  const confirmCancel = document.getElementById("server-power-confirm-cancel");
  const statusBox = document.getElementById("server-power-status");
  const title = document.getElementById("server-power-title");
  const message = document.getElementById("server-power-message");
  const cancel = document.getElementById("server-power-cancel");
  const headers = { "Content-Type": "application/json", "X-Siloscope-Settings": "1" };
  let chosen = "";
  let state = {};
  let timer;
  let tick;
  let error = "";

  const names = { restart: "Restart serwera", shutdown: "Wyłączenie serwera", start: "Uruchomienie serwera" };
  const seconds = value => `${value} s`;

  function render() {
    const busy = state.phase === "countdown" || state.phase === "running";
    for (const button of buttons) button.disabled = busy || !state.unraid;
    const shown = error || !state.unraid || state.phase;
    statusBox.hidden = !shown;
    statusBox.dataset.phase = error ? "failed" : state.phase || "";
    cancel.hidden = state.phase !== "countdown";
    if (error) {
      title.textContent = "Błąd";
      message.textContent = error;
      return;
    }
    if (!state.unraid) {
      title.textContent = "Niedostępne";
      message.textContent = "Ustaw adres i klucz API Unraid w Ustawieniach › Połączenia.";
      return;
    }
    const name = names[state.action] || "";
    switch (state.phase) {
      case "countdown": {
        const left = Math.max(0, Math.ceil(((state.deadline || Date.now()) - Date.now()) / 1000));
        title.textContent = `${name} za ${seconds(left)}`;
        message.textContent = state.viewers > 0
          ? `Ogląda: ${state.viewers}. Wysłane powiadomienia: ${state.notified}.`
          : "Nikt nie ogląda.";
        break;
      }
      case "running":
        title.textContent = { shutdown: "Wyłączanie…", start: "Uruchamianie…" }[state.action] || "Restartowanie…";
        message.textContent = state.action === "shutdown" ? "Czekam, aż kontener się zatrzyma." : state.action === "start" ? "Czekam, aż Silo odpowie." : "Czekam, aż Silo znów odpowie.";
        break;
      case "done":
        title.textContent = "Gotowe";
        message.textContent = state.message || "";
        break;
      case "failed":
        title.textContent = `${name}: błąd`;
        message.textContent = state.message || "";
        break;
      case "cancelled":
        title.textContent = `${name}: anulowano`;
        message.textContent = state.notified > 0 ? "Oglądający dostali informację o anulowaniu." : "";
        break;
      default:
        statusBox.hidden = true;
    }
  }

  function apply(result) {
    state = result || {};
    // Count down locally between polls.
    if (state.phase === "countdown") state.deadline = Date.now() + (state.seconds_left || 0) * 1000;
    render();
    clearInterval(tick);
    if (state.phase === "countdown") tick = setInterval(render, 250);
  }

  async function refresh() {
    clearTimeout(timer);
    try {
      const response = await fetch("/api/server/power", { cache: "no-store" });
      if (response.ok) apply(await response.json());
    } catch {
      // Siloscope itself is fine; the next poll tries again.
    }
    const busy = state.phase === "countdown" || state.phase === "running";
    if (!root.closest("[hidden]") && !document.hidden) timer = setTimeout(refresh, busy ? 2000 : 30000);
  }

  async function post(path, body) {
    error = "";
    try {
      const response = await fetch(path, { method: "POST", headers, body: JSON.stringify(body || {}) });
      const result = await response.json().catch(() => ({}));
      if (!response.ok) error = result.error || `HTTP ${response.status}`;
      else apply(result);
    } catch {
      error = "Nie udało się połączyć z Siloscope";
    }
    render();
    refresh();
  }

  async function ask(action) {
    chosen = action;
    const base = action === "shutdown"
      ? "Wyłączyć Silo? Kontener zostanie zatrzymany i włączysz go z powrotem przyciskiem „Uruchom serwer”."
      : "Zrestartować Silo?";
    confirmText.textContent = `${base} Sprawdzam, czy ktoś ogląda…`;
    confirmWarning.hidden = true;
    confirmGo.textContent = action === "shutdown" ? "Wyłącz" : "Restartuj";
    confirmGo.classList.toggle("server-power-off", action === "shutdown");
    confirmGo.disabled = true;
    confirmBox.hidden = false;
    let active = [];
    let problem = "";
    try {
      const response = await fetch("/api/server/power?check=1", { cache: "no-store" });
      const result = await response.json();
      active = result.active || [];
      problem = result.check || "";
    } catch {
      problem = "Nie udało się sprawdzić, czy ktoś ogląda";
    }
    if (chosen !== action || confirmBox.hidden) return;
    if (active.length) {
      confirmText.textContent = `${base} Odliczanie potrwa minutę, a oglądający co 15 sekund zobaczą ostrzeżenie.`;
      confirmWarning.replaceChildren(
        Object.assign(document.createElement("strong"), { textContent: `Uwaga: ${active.length === 1 ? "aktywna sesja" : `aktywne sesje (${active.length})`}` }),
        ...active.map(label => Object.assign(document.createElement("span"), { textContent: label })),
      );
      confirmWarning.hidden = false;
    } else if (problem) {
      confirmText.textContent = `${base} ${problem}.`;
    } else {
      confirmText.textContent = `${base} Nikt nie ogląda, więc nastąpi to po 5 sekundach.`;
    }
    confirmGo.disabled = false;
    confirmGo.focus();
  }

  for (const button of buttons) button.addEventListener("click", () => {
    if (button.dataset.power !== "start") return void ask(button.dataset.power);
    confirmBox.hidden = true;
    void post("/api/server/power", { action: "start", language: I18N.lang });
  });
  confirmCancel.addEventListener("click", () => { confirmBox.hidden = true; });
  confirmGo.addEventListener("click", () => {
    confirmBox.hidden = true;
    void post("/api/server/power", { action: chosen, language: I18N.lang });
  });
  cancel.addEventListener("click", () => void post("/api/server/power/cancel"));

  window.ServerPower = { start: action => void ask(action), refresh: () => void refresh() };

  const section = document.querySelector('.settings-section[data-view="settings"]');
  const refreshIfShown = () => { if (section && !section.hidden) void refresh(); };
  if (section) new MutationObserver(refreshIfShown).observe(section, { attributes: true, attributeFilter: ["hidden"] });
  document.addEventListener("visibilitychange", refreshIfShown);
  refreshIfShown();
})();
