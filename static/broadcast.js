"use strict";

// Send a message to everyone: on screen to people watching on Silo, or by
// email to Silo users. The server sends to one recipient at a time.
const Broadcast = (() => {
  const dialog = document.getElementById("broadcast-dialog");
  const openButton = document.getElementById("broadcast-open");
  const form = document.getElementById("broadcast-form");
  const kindInputs = form.querySelectorAll('[name="broadcast-kind"]');
  const titleLabel = document.getElementById("broadcast-title-label");
  const title = document.getElementById("broadcast-title");
  const message = document.getElementById("broadcast-message");
  const recipientsHeading = document.getElementById("broadcast-recipients-heading");
  const recipients = document.getElementById("broadcast-recipients");
  const toggleAll = document.getElementById("broadcast-toggle-all");
  const note = document.getElementById("broadcast-note");
  const status = document.getElementById("broadcast-status");
  const results = document.getElementById("broadcast-results");
  const recent = document.getElementById("broadcast-recent");
  const send = document.getElementById("broadcast-send");
  const close = document.getElementById("broadcast-close");
  let info = null, sessions = [], sending = false, pollTimer = null;

  function node(tag, className, text) {
    const element = document.createElement(tag);
    if (className) element.className = className;
    if (text !== undefined && text !== null && text !== "") element.textContent = text;
    return element;
  }

  async function api(endpoint, payload) {
    const options = { cache: "no-store", signal: AbortSignal.timeout(payload ? 120_000 : 15_000) };
    if (payload) Object.assign(options, { method: "POST", headers: { "Content-Type": "application/json", "X-Siloscope-Settings": "1" }, body: JSON.stringify(payload) });
    const response = await fetch(endpoint, options);
    const value = await response.json().catch(() => null);
    if (!response.ok || !value) throw new Error(value?.error || `Żądanie nie powiodło się (HTTP ${response.status})`);
    return value;
  }

  const kind = () => form.querySelector('[name="broadcast-kind"]:checked').value;

  function sessionLabel(session) {
    const what = session.series_name ? `${session.series_name} – ${session.media_title}` : session.media_title;
    return [session.username + (session.profile_name && session.profile_name !== session.username ? ` (${session.profile_name})` : ""), what, session.client_name].filter(Boolean).join(" · ");
  }

  // Set when the dialog is opened from one session card: only that session is ticked.
  let only = "";

  function emailNote(available) {
    const email = info.email;
    const parts = available
      ? [`Wysyłane z ${email.from} (${email.source === "manual" ? "dane wpisane ręcznie" : "dane z serwera Silo"}), jeden e-mail na adres.`, email.note]
      : [email.reason || "E-mail jest niedostępny."];
    if (email.users_from_copy) parts.push("Lista użytkowników pochodzi z ostatniej zapisanej kopii.");
    if (available && email.sending) parts.push("Inna wysyłka jeszcze trwa.");
    return parts.filter(Boolean).join(" ");
  }

  function renderRecipients() {
    const screen = kind() === "screen";
    titleLabel.firstChild.textContent = screen ? "Tytuł (opcjonalnie)" : "Temat";
    title.required = !screen;
    message.maxLength = screen ? 2048 : 20000;
    recipientsHeading.textContent = screen ? "Kto teraz ogląda" : "Konta i profile";
    const items = screen
      ? sessions.map(session => ({ id: session.session_id, label: sessionLabel(session) }))
      : (info?.email.users || []).map(user => ({ id: user.id, label: `${user.username} <${user.email}>` }));
    const available = screen ? info?.screen.available : info?.email.available;
    note.textContent = !info ? "Ładowanie..."
      : screen ? (available ? (items.length ? "Wiadomość pojawi się w odtwarzaczu każdej zaznaczonej sesji." : "Nikt teraz nie ogląda w Silo.") : "Ten serwer Silo nie potrafi wyświetlać wiadomości w odtwarzaczach.")
      : emailNote(available);
    recipients.replaceChildren(...items.map(item => {
      const label = node("label", "broadcast-recipient");
      const input = node("input");
      input.type = "checkbox";
      input.value = item.id;
      input.checked = screen && only ? item.id === only : true;
      label.append(input, node("span", "", item.label));
      return label;
    }));
    toggleAll.hidden = items.length < 2;
    updateSend();
  }

  function selectedIds() {
    return Array.from(recipients.querySelectorAll("input:checked"), input => input.value);
  }

  function updateSend() {
    const screen = kind() === "screen";
    const available = screen ? info?.screen.available : info?.email.available && !info.email.sending;
    const count = selectedIds().length;
    send.disabled = sending || !available || count === 0 || !message.value.trim() || (!screen && !title.value.trim());
    send.textContent = sending ? "Wysyłanie..." : `Wyślij (${count})`;
    for (const input of kindInputs) input.disabled = sending;
  }

  function renderRecent() {
    recent.replaceChildren();
    if (!info?.history_available) {
      recent.append(node("li", "metric-detail", "Historia jest wyłączona: ustaw DATABASE_PATH, aby ją zachować."));
      return;
    }
    if (!info.recent.length) {
      recent.append(node("li", "metric-detail", "Jeszcze nic nie wysłano."));
      return;
    }
    for (const item of info.recent) {
      const row = node("li", "broadcast-recent-row");
      const when = new Intl.DateTimeFormat((globalThis.I18N_LOCALE || "pl-PL"), { dateStyle: "short", timeStyle: "short" }).format(new Date(item.created_at));
      row.append(node("strong", "", item.title || item.body.slice(0, 80)));
      const counts = [`wysłane: ${item.sent}`, item.failed && `błędy: ${item.failed}`, item.pending && `w trakcie: ${item.pending}`].filter(Boolean).join(", ");
      row.append(node("span", "metric-detail", `${item.kind === "email" ? "E-mail" : "Na ekranie"} · ${when} · ${counts}`));
      recent.append(row);
    }
  }

  function renderResults(list) {
    results.replaceChildren(...list.map(item => {
      const row = node("li", `broadcast-result broadcast-result-${item.status}`);
      row.append(node("span", "", item.label), node("span", "broadcast-result-state", item.status === "sent" ? (item.error ? "Wysłane (niepotwierdzone)" : "Wysłane") : item.status === "failed" ? `Błąd: ${item.error}` : "Oczekuje"));
      return row;
    }));
  }

  async function load() {
    status.textContent = "";
    note.textContent = "Ładowanie...";
    try {
      const [value, live] = await Promise.all([api("/api/broadcast"), api("/api/sessions").catch(() => [])]);
      info = value;
      sessions = Array.isArray(live) ? live.filter(session => session.session_id) : [];
    } catch (error) {
      info = null;
      note.textContent = error.message;
    }
    renderRecipients();
    renderRecent();
  }

  function pollEmail(id) {
    window.clearTimeout(pollTimer);
    pollTimer = window.setTimeout(async () => {
      try {
        const record = await api(`/api/broadcast/${id}`);
        renderResults(record.recipients);
        status.textContent = record.finished_at ? `Gotowe: wysłane ${record.sent}, błędy ${record.failed}.` : `Wysyłanie ${record.sent + record.failed + 1} z ${record.recipients.length}...`;
        if (!record.finished_at) return pollEmail(id);
        sending = false;
        await load();
      } catch (error) {
        status.textContent = error.message;
        sending = false;
        updateSend();
      }
    }, 2000);
  }

  form.addEventListener("submit", async event => {
    event.preventDefault();
    if (send.disabled) return;
    const screen = kind() === "screen";
    const ids = selectedIds();
    const question = screen
      ? `Wyświetlić tę wiadomość na ${PL.count(ids.length, ["ekranie", "ekranach", "ekranach"])}?`
      : `Wysłać ten e-mail na ${PL.count(ids.length, ["adres", "adresy", "adresów"])}?`;
    if (!window.confirm(question)) return;
    sending = true;
    updateSend();
    results.replaceChildren();
    status.textContent = screen ? "Wysyłanie do każdego odtwarzacza..." : "Kolejkowanie e-maili...";
    try {
      if (screen) {
        const result = await api("/api/broadcast/screen", { title: title.value, message: message.value, session_ids: ids });
        renderResults(result.recipients);
        const sent = result.recipients.filter(item => item.status === "sent").length;
        status.textContent = `Gotowe: wysłano ${sent} z ${result.recipients.length}.`;
        sending = false;
        await load();
      } else {
        const result = await api("/api/broadcast/email", { subject: title.value, message: message.value, user_ids: ids });
        status.textContent = "Wysyłanie...";
        pollEmail(result.id);
      }
    } catch (error) {
      status.textContent = error.name === "TimeoutError" ? "Brak odpowiedzi na czas. Sprawdź historię przed ponowną wysyłką." : error.message;
      sending = false;
      updateSend();
    }
  });

  for (const input of kindInputs) input.addEventListener("change", () => { results.replaceChildren(); status.textContent = ""; renderRecipients(); });
  form.addEventListener("input", updateSend);
  toggleAll.addEventListener("click", () => {
    const boxes = recipients.querySelectorAll("input");
    const check = Array.from(boxes).some(box => !box.checked);
    for (const box of boxes) box.checked = check;
    updateSend();
  });
  function open(sessionId = "") {
    only = sessionId;
    if (sessionId) {
      const screenKind = Array.from(kindInputs).find(input => input.value === "screen");
      if (screenKind) screenKind.checked = true;
    }
    if (!sending) { results.replaceChildren(); status.textContent = ""; }
    dialog.showModal();
    void load();
  }
  openButton.addEventListener("click", () => open());
  close.addEventListener("click", () => dialog.close());
  return { load, openFor: open };
})();
