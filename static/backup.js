"use strict";

// Settings "Kopia zapasowa": download the database or restore it from a copy
// (backup.go). The server refuses both when sign-in is off.
(async () => {
  const card = document.getElementById("backup-card");
  if (!card) return;
  const $ = id => document.getElementById(id);
  const download = $("backup-download");
  const choose = $("backup-choose");
  const input = $("backup-file");
  const confirmBox = $("backup-confirm");
  const status = $("backup-status");
  const headers = { "X-Siloscope-Settings": "1" };
  const limit = 30 * 60_000;

  function busy(on) {
    download.disabled = on;
    choose.disabled = on;
  }

  async function send(path, options = {}) {
    let response;
    try {
      response = await fetch(path, { cache: "no-store", headers, signal: AbortSignal.timeout(limit), ...options });
    } catch {
      throw new Error("Nie udało się połączyć z Siloscope");
    }
    if (response.ok) return response;
    const result = await response.json().catch(() => ({}));
    throw new Error(result.error || `HTTP ${response.status}`);
  }

  try {
    const response = await fetch("/api/auth/status", { cache: "no-store" });
    if (response.ok && !(await response.json()).required) {
      busy(true);
      status.textContent = "Kopia zapasowa wymaga włączonego logowania, bo zawiera zapisane klucze";
    }
  } catch {
    // The buttons report the problem themselves.
  }

  download.addEventListener("click", async () => {
    confirmBox.hidden = true;
    busy(true);
    status.textContent = "Przygotowywanie kopii…";
    try {
      const response = await send("/api/backup");
      const name = /filename="([^"]+)"/.exec(response.headers.get("Content-Disposition") || "")?.[1] || "siloscope.db";
      const link = document.createElement("a");
      link.href = URL.createObjectURL(await response.blob());
      link.download = name;
      document.body.append(link);
      link.click();
      link.remove();
      setTimeout(() => URL.revokeObjectURL(link.href), 60_000);
      status.textContent = "Kopia pobrana. Trzymaj ją w bezpiecznym miejscu.";
    } catch (error) {
      status.textContent = error.message || "Nie udało się pobrać kopii";
    }
    busy(false);
  });

  choose.addEventListener("click", () => input.click());
  input.addEventListener("change", () => {
    const file = input.files[0];
    if (!file) return;
    status.textContent = "";
    $("backup-confirm-file").textContent = file.name;
    confirmBox.hidden = false;
    $("backup-confirm-go").focus();
  });
  $("backup-confirm-cancel").addEventListener("click", () => {
    confirmBox.hidden = true;
    input.value = "";
  });
  $("backup-confirm-go").addEventListener("click", async () => {
    const file = input.files[0];
    if (!file) return;
    confirmBox.hidden = true;
    busy(true);
    status.textContent = "Wysyłanie i sprawdzanie kopii…";
    try {
      await send("/api/backup/restore", { method: "POST", headers: { ...headers, "Content-Type": "application/octet-stream" }, body: file });
      await window.ConnectionSettings.waitForRestart(status, "Kopia przywrócona. Restartowanie Siloscope…");
    } catch (error) {
      status.textContent = error.message;
    }
    input.value = "";
    busy(false);
  });
})();
