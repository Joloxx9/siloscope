"use strict";

(() => {
  const section = document.querySelector('[data-view="settings"]');
  const banner = document.getElementById("settings-restart-banner");
  const title = document.getElementById("settings-restart-title");
  const message = document.getElementById("settings-restart-message");
  const button = document.getElementById("settings-restart-now");
  const buttonLabel = document.getElementById("settings-restart-button-label");
  const cancel = document.getElementById("settings-restart-cancel");
  let pending = false;
  // Restart asks for a second tap on the page itself: browser pop-ups such as
  // confirm() are blocked in embedded web views (nzb360 and similar).
  let confirming = false;
  let confirmTimer;
  let preview = false;
  let version = 0;
  let inFlight = false;
  let timer;
  let restarting = false;
  let startedAt = "";
  let restartStartedAt = "";
  let restartBegan = 0;
  let failure = "";
  const visible = () => !section.hidden && !document.hidden;

  function render(unavailable = false) {
    banner.hidden = !pending && !restarting && !failure;
    button.disabled = restarting;
    buttonLabel.textContent = restarting ? "Restartowanie..." : confirming ? "Potwierdź restart" : "Restartuj teraz";
    cancel.hidden = !confirming || restarting;
    title.textContent = preview ? "Wymagany restart (podgląd)" : "Wymagany restart Silo";
    message.textContent = unavailable ? "Stan restartu jest chwilowo niedostępny. Ostatni znany stan nadal wymaga restartu." : preview ? "Ustawienia podglądu czekają na restart. Działające Silo jest bez zmian." : "Część zapisanych ustawień zadziała dopiero po restarcie Silo.";
    if (restarting) {
      title.textContent = preview ? "Restartowanie podglądu" : "Czekam na restart Silo";
      message.textContent = "Czekam, aż serwer znów będzie dostępny.";
    }
    if (confirming && !restarting) {
      message.textContent = preview ? "Zasymulować restart w lokalnym podglądzie? Działające Silo się nie zrestartuje." : "Zrestartować teraz Silo? Odtwarzanie może zostać przerwane na czas restartu.";
    }
    if (failure) message.textContent = failure;
  }

  function stopConfirming() {
    clearTimeout(confirmTimer);
    confirming = false;
  }

  async function refresh() {
    clearTimeout(timer);
    if (!visible() || inFlight) return;
    inFlight = true;
    const requestedVersion = version;
    try {
      const response = await fetch("/api/restart-status", { cache: "no-store", signal: AbortSignal.timeout(10000) });
      const result = await response.json();
      if (!response.ok || typeof result.restart_required !== "boolean") throw new Error("Stan restartu niedostępny");
      if (requestedVersion !== version) return;
      if (restarting && restartStartedAt && result.started_at !== restartStartedAt) {
        restarting = false;
        failure = "";
      }
      if (!restarting && result.restart_requested && !failure) {
        restarting = true;
        restartStartedAt = result.started_at;
        restartBegan = Date.now();
      }
      startedAt = result.started_at;
      if (restarting && !restartStartedAt) restartStartedAt = startedAt;
      pending = result.restart_required;
      preview = result.preview === true;
      render();
    } catch {
      if (requestedVersion === version) render(true);
    } finally {
      inFlight = false;
      if (restarting && Date.now() - restartBegan > 120000) {
        restarting = false;
        pending = true;
        failure = "Nie udało się potwierdzić zakończenia restartu. Sprawdź Silo przed ponowną próbą.";
        render();
      }
      if (visible()) timer = setTimeout(refresh, restarting ? 3000 : 15000);
    }
  }

  button.addEventListener("click", async () => {
    if (restarting) return;
    if (window.TranscoderSettings?.canRestart() === false) {
      failure = "Przed restartem poczekaj na zapisanie ustawień albo popraw błędne wartości.";
      render();
      return;
    }
    // The countdown in "Zasilanie Silo" asks for confirmation itself.
    if (window.ServerPower) {
      if (!await window.SettingsMenu.open("server")) return;
      window.ServerPower.start("restart");
      document.getElementById("server-power")?.scrollIntoView({ behavior: "smooth", block: "center" });
      return;
    }
    if (!confirming) {
      confirming = true;
      failure = "";
      clearTimeout(confirmTimer);
      confirmTimer = setTimeout(() => { confirming = false; render(); }, 8000);
      render();
      return;
    }
    stopConfirming();
    await requestRestart();
  });

  // requestRestart asks Silo to restart; the banner then follows its progress.
  async function requestRestart() {
    if (restarting) return;
    if (window.TranscoderSettings?.canRestart() === false) {
      failure = "Przed restartem poczekaj na zapisanie ustawień albo popraw błędne wartości.";
      render();
      return;
    }
    version++;
    restarting = true;
    restartStartedAt = startedAt;
    restartBegan = Date.now();
    failure = "";
    clearTimeout(timer);
    render();
    try {
      const response = await fetch("/api/restart", { method: "POST", headers: { "Content-Type": "application/json", "X-Siloscope-Settings": "1" }, body: "{}", signal: AbortSignal.timeout(10000) });
      if ([400, 403, 503].includes(response.status)) {
        restarting = false;
        failure = "Silo odrzuciło żądanie restartu albo restart jest niedostępny.";
      } else if (response.status !== 202) {
        failure = "Nie udało się potwierdzić żądania restartu. Sprawdzam stan serwera...";
      }
    } catch {
      failure = "Nie udało się potwierdzić żądania restartu. Sprawdzam stan serwera...";
    }
    render();
    refresh();
  }

  cancel.addEventListener("click", () => {
    stopConfirming();
    render();
    button.focus();
  });

  window.addEventListener("monitor-restart-required", event => {
    version++;
    pending = true;
    preview = event.detail?.preview === true;
    render();
  });
  window.addEventListener("monitor-view-change", refresh);
  document.addEventListener("visibilitychange", refresh);
  refresh();
})();