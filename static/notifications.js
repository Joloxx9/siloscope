"use strict";

const NotificationSettings = (() => {
  let generation = 0;
  let pending = false;
  let flushSave = () => true;
  let pendingOperation = Promise.resolve(true);

  function node(tag, className, text) {
    const element = document.createElement(tag);
    element.className = className;
    if (text !== undefined) element.textContent = text;
    return element;
  }

  function subscriptionData(subscription) {
    const { endpoint, keys } = subscription.toJSON();
    return { endpoint, keys };
  }

  async function api(action, subscription, rules) {
    const response = await fetch("/api/notifications", action ? {
      method: "POST",
      signal: AbortSignal.timeout(15000),
      headers: { "Content-Type": "application/json", "X-Siloscope-Settings": "1" },
      body: JSON.stringify({ action, subscription: subscriptionData(subscription), ...(rules ? { rules } : {}) }),
    } : { cache: "no-store", signal: AbortSignal.timeout(15000) });
    let payload;
    try { payload = await response.json(); } catch { throw new Error("Serwer powiadomień jest niedostępny."); }
    if (!response.ok) {
      const error = new Error(payload.error || "Żądanie powiadomień nie powiodło się.");
      error.status = response.status;
      throw error;
    }
    return payload;
  }

  function applicationKey(value) {
    const padded = value + "=".repeat((4 - value.length % 4) % 4);
    return Uint8Array.from(atob(padded.replace(/-/g, "+").replace(/_/g, "/")), character => character.charCodeAt(0));
  }

  // The worker shows alerts in the language it was registered with.
  const workerURL = `/notification-worker.js?lang=${I18N.lang}`;
  const registerWorker = () => navigator.serviceWorker.register(workerURL, { scope: "/", updateViaCache: "none" });
  navigator.serviceWorker?.getRegistration("/").then(registration => {
    const worker = registration?.active || registration?.waiting || registration?.installing;
    if (worker && !worker.scriptURL.endsWith(workerURL)) return registerWorker();
  }).catch(() => {});

  async function open(container, status) {
    const current = ++generation;
    pending = false;
    flushSave = () => true;
    container.replaceChildren();
    status.textContent = "Ładowanie ustawień powiadomień...";
    const ios = /iPad|iPhone|iPod/.test(navigator.userAgent) || (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
    if (ios && !matchMedia("(display-mode: standalone)").matches && !navigator.standalone) {
      status.textContent = "Powiadomienia działają w aplikacji dodanej do ekranu głównego iOS.";
      return;
    }
    if (!window.isSecureContext || !("serviceWorker" in navigator) || !("PushManager" in window) || !("Notification" in window)) {
      status.textContent = "Powiadomienia push są niedostępne w tej przeglądarce.";
      return;
    }
    try {
      const config = await api();
      if (current !== generation) return;
      if (!config.enabled) { status.textContent = "Powiadomienia push nie są skonfigurowane na tym serwerze."; return; }
      const registration = await registerWorker();
      await navigator.serviceWorker.ready;
      let subscription = await registration.pushManager.getSubscription();
      let registered = false;
      let rules = config.defaults;
      if (subscription) {
        try { rules = (await api("get", subscription)).rules; registered = true; }
        catch (error) { if (error.status !== 404) throw error; }
      }
      if (current !== generation) return;
      const form = node("form", "notification-settings");
      const actions = node("div", "notification-actions");
      const enable = node("button", "restart-now", "Włącz powiadomienia");
      const disable = node("button", "restart-now", "Wyłącz powiadomienia");
      const test = node("button", "restart-now", "Wyślij test");
      for (const button of [enable, disable, test]) button.type = "button";
      actions.append(enable, disable, test);
      const inputs = {};
      const outputs = {};
      const headings = { cpu: "Alerty CPU", disk: "Alerty dysków", playback: "Alerty odtwarzania", service_down: "Alerty usług" };
      let fields;
      form.append(actions);
      for (const [key, label, type, minimum, maximum] of [
        ["cpu", "Długotrwale wysokie CPU", "checkbox"],
        ["threshold", "Próg użycia", "range", 70, 100],
        ["minutes", "Utrzymuje się przez", "range", 5, 15],
        ["cooldown", "Odstęp powtórzeń", "range", 10, 60],
        ["recovery", "Powiadomienie o powrocie do normy", "checkbox"],
        ["disk", "Wysoka zajętość dysku", "checkbox"],
        ["disk_threshold", "Próg użycia", "range", 75, 100],
        ["playback", "Rozpoczęto odtwarzanie", "checkbox"],
        ["transcode", "Rozpoczęto transkodowanie", "checkbox"],
        ["details", "Dołącz tytuły i nazwy użytkowników", "checkbox"],
        ["service_down", "Awarie usług i ich powrót", "checkbox"],
      ]) {
        if (headings[key]) {
          fields = node("fieldset", "settings-fieldset notification-group");
          const legend = node("legend", "");
          legend.append(node("h4", "notification-heading", headings[key]));
          fields.append(legend);
          form.append(fields);
        }
        const row = node("label", type === "checkbox" ? "settings-toggle" : "settings-height");
        const input = node("input", "");
        input.type = type;
        input.name = key;
        input.setAttribute("aria-label", label);
        if (type === "checkbox") input.checked = rules[key];
        else { input.min = minimum; input.max = maximum; input.step = 1; input.required = true; input.value = rules[key]; }
        inputs[key] = input;
        row.append(node("span", "", label));
        if (type === "range") {
          const output = node("output", "");
          const refresh = () => {
            output.textContent = `${input.value}${key.includes("threshold") ? "%" : " min"}`;
            input.setAttribute("aria-valuetext", output.textContent);
          };
          outputs[key] = refresh;
          input.addEventListener("input", refresh);
          refresh();
          row.append(output);
        }
        row.append(input);
        fields.append(row);
      }
      container.append(form);
      const readRules = () => Object.fromEntries(Object.entries(inputs).map(([key, input]) => [key, input.type === "checkbox" ? input.checked : Number(input.value)]));
      const update = () => {
        enable.hidden = registered;
        disable.hidden = !subscription;
        test.hidden = !registered;
        for (const control of [enable, disable, test, ...Object.values(inputs)]) control.disabled = pending;
        for (const key of ["threshold", "minutes", "cooldown", "recovery"]) inputs[key].disabled = pending || !inputs.cpu.checked;
        inputs.disk_threshold.disabled = pending || !inputs.disk.checked;
        if (Notification.permission === "denied") enable.disabled = true;
      };
      inputs.cpu.addEventListener("change", update);
      inputs.disk.addEventListener("change", update);
      const perform = action => {
        if (pending) return pendingOperation;
        pending = true;
        update();
        pendingOperation = (async () => {
          try { await action(); return true; }
          catch (error) {
            if (current === generation) status.textContent = error.message || "Żądanie powiadomień nie powiodło się.";
            return false;
          }
          finally { pending = false; if (current === generation) update(); }
        })();
        return pendingOperation;
      };
      const persist = () => {
        if (pending) return pendingOperation;
        if (current !== generation || !registered || !form.checkValidity()) return true;
        const next = readRules();
        if (Object.keys(next).every(key => next[key] === rules[key])) return true;
        status.textContent = "Zapisywanie ustawień powiadomień...";
        return perform(async () => {
          try {
            rules = (await api("save", subscription, next)).rules;
            status.textContent = "Zapisano ustawienia powiadomień.";
          } catch (error) {
            for (const [key, input] of Object.entries(inputs)) {
              if (input.type === "checkbox") input.checked = rules[key];
              else input.value = rules[key];
              outputs[key]?.();
            }
            throw error;
          }
        });
      };
      flushSave = persist;
      form.addEventListener("change", persist);
      enable.addEventListener("click", () => {
        if (!form.reportValidity()) return;
        perform(async () => {
          const permission = await Notification.requestPermission();
          if (permission !== "granted") throw new Error("Nie udzielono zgody na powiadomienia.");
          if (subscription) {
            if (!await subscription.unsubscribe()) throw new Error("Nie udało się usunąć starej subskrypcji przeglądarki.");
            subscription = null;
          }
          if (!subscription) subscription = await registration.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: applicationKey(config.public_key) });
          rules = (await api("save", subscription, readRules())).rules;
          registered = true;
          status.textContent = "Powiadomienia włączone na tym urządzeniu.";
        });
      });
      disable.addEventListener("click", () => perform(async () => {
        await api("delete", subscription);
        registered = false;
        if (!await subscription.unsubscribe()) throw new Error("Alerty serwera wyłączone. Nie udało się usunąć subskrypcji przeglądarki; spróbuj ponownie.");
        subscription = null;
        status.textContent = "Powiadomienia wyłączone na tym urządzeniu.";
      }));
      test.addEventListener("click", () => perform(async () => {
        await api("test", subscription);
        status.textContent = "Powiadomienie testowe w kolejce.";
      }));
      form.addEventListener("submit", event => {
        event.preventDefault();
        if (form.reportValidity()) persist();
      });
      status.textContent = Notification.permission === "denied" ? "Powiadomienia są zablokowane w ustawieniach urządzenia." : "";
      update();
    } catch (error) {
      if (current === generation) status.textContent = error.message || "Ustawienia powiadomień są niedostępne.";
    }
  }

  const requestedView = new URLSearchParams(location.search).get("view");
  if (requestedView === "system" || requestedView === "playing") {
    document.querySelector(`[data-tab="${requestedView}"]`)?.click();
  }
  return { open, canLeave: async () => await flushSave() !== false, leave: () => { generation++; } };
})();