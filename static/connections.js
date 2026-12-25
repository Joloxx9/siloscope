"use strict";

// The connection form for Settings → Connections and the first-start setup
// page. Values are stored by Siloscope; ones set in the container
// environment are shown read-only. Saving restarts Siloscope.
window.ConnectionSettings = (() => {
  let generation = 0;
  let saving = false;

  function make(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined) node.textContent = text;
    return node;
  }

  async function request(path, options = {}) {
    const response = await fetch(path, { cache: "no-store", signal: AbortSignal.timeout(30_000), ...options });
    let payload = {};
    try { payload = await response.json(); } catch {}
    if (!response.ok) throw new Error(payload.error || `Żądanie nie powiodło się (${response.status})`);
    return payload;
  }

  async function waitForRestart(status, message = "Zapisano. Restartowanie Siloscope…") {
    status.textContent = message;
    await new Promise(resolve => setTimeout(resolve, 1500));
    for (let attempt = 0; attempt < 60; attempt += 1) {
      try {
        const response = await fetch("/healthz", { cache: "no-store", signal: AbortSignal.timeout(2000) });
        if (response.ok && (await response.text()).trim() === "ok") {
          window.location.assign("/");
          return;
        }
      } catch {}
      await new Promise(resolve => setTimeout(resolve, 1000));
    }
    status.textContent = "Siloscope się nie podniósł. Sprawdź log kontenera.";
  }

  function fieldInput(field, value, onChange) {
    const id = `connection-${field.key.toLowerCase()}`;
    const row = make("div", `connection-field connection-${field.kind}`);
    const label = make("label", "connection-label", field.label);
    label.htmlFor = id;
    let input;
    if (field.kind === "select") {
      input = make("select");
      for (const [index, option] of (field.options || []).entries()) {
        const element = make("option", "", field.labels?.[index] || option);
        element.value = option;
        input.append(element);
      }
      input.value = value.value || field.options?.[0] || "";
    } else {
      input = make("input");
      input.type = { url: "url", number: "number", secret: "password", bool: "checkbox" }[field.kind] || "text";
      if (field.kind === "bool") input.checked = value.value === "true";
      else if (field.kind !== "secret") input.value = value.value || "";
      if (field.kind === "secret") {
        input.autocomplete = "new-password";
        input.placeholder = value.set ? "Zapisane. Wpisz, aby zastąpić." : "";
      } else if (field.placeholder) input.placeholder = field.placeholder;
      if (field.kind !== "bool") {
        input.spellcheck = false;
        input.autocapitalize = "none";
      }
    }
    input.id = id;
    input.name = field.key;
    input.disabled = !!value.from_env;
    input.addEventListener("input", onChange);
    input.addEventListener("change", onChange);
    row.append(label, input);
    let cleared = false;
    if (field.kind === "secret" && value.set && !value.from_env) {
      const clear = make("button", "connection-clear", "Usuń");
      clear.type = "button";
      clear.addEventListener("click", () => {
        cleared = !cleared;
        input.value = "";
        input.placeholder = cleared ? "Zostanie usunięte przy zapisie" : "Zapisane. Wpisz, aby zastąpić.";
        clear.textContent = cleared ? "Zachowaj" : "Usuń";
        onChange();
      });
      row.append(clear);
    }
    const notes = [];
    if (value.from_env) notes.push("Ustawione w zmiennych kontenera. Usuń je tam, aby edytować tutaj.");
    if (field.help) notes.push(field.help);
    if (notes.length) row.append(make("p", "connection-help", notes.join(" ")));
    // What this field contributes to a save; null keeps a stored secret.
    const read = () => {
      if (value.from_env) return undefined;
      if (field.kind === "bool") return input.checked ? "true" : "false";
      if (field.kind === "secret") return input.value.trim() ? input.value.trim() : cleared ? "" : null;
      return input.value.trim();
    };
    return { row, read, input };
  }

  // render draws the form. setup: true uses the first-start endpoint and
  // asks for the code from the container log.
  async function render(container, status, { setup = false } = {}) {
    const current = ++generation;
    container.replaceChildren();
    status.textContent = "Ładowanie połączeń…";
    let data;
    try {
      data = await request(setup ? "/api/setup" : "/api/connections");
    } catch (error) {
      if (current === generation) status.textContent = error.message;
      return;
    }
    if (current !== generation) return;
    status.textContent = "";
    const form = make("form", "connection-form");
    form.noValidate = true;
    const readers = new Map();
    const groups = new Map();
    let dirty = setup;
    const save = make("button", setup ? "auth-submit" : "restart-now", setup ? "Zapisz i uruchom Siloscope" : "Zapisz i zrestartuj Siloscope");
    save.type = "submit";
    save.disabled = !dirty;
    const changed = () => {
      dirty = true;
      save.disabled = saving;
    };
    if (setup && data.problem) form.append(make("p", "connection-problem", `Jeszcze nieskonfigurowane: ${data.problem}.`));
    let code;
    if (setup) {
      const row = make("div", "connection-field");
      const label = make("label", "connection-label", "Kod konfiguracji");
      label.htmlFor = "connection-setup-code";
      code = make("input");
      code.id = "connection-setup-code";
      code.autocomplete = "off";
      code.autocapitalize = "characters";
      code.spellcheck = false;
      code.placeholder = "ABCD-EFGH";
      row.append(label, code, make("p", "connection-help", "Widoczny w logu kontenera Siloscope. Chroni przed skonfigurowaniem tego Siloscope przez inne osoby w twojej sieci."));
      form.append(row);
    }
    for (const field of data.fields) {
      if (!groups.has(field.group)) {
        const group = make("fieldset", "settings-fieldset settings-group connection-group");
        const legend = make("legend");
        legend.append(make("h4", "settings-group-heading", field.group));
        group.append(legend);
        groups.set(field.group, group);
        form.append(group);
      }
      const value = data.values[field.key] || { set: false };
      const input = fieldInput(field, value, changed);
      readers.set(field.key, input.read);
      groups.get(field.group).append(input.row);
    }
    const environmentKeys = Object.entries(data.values).filter(([, value]) => value.from_env).map(([key]) => key);
    const actions = make("div", "connection-actions");
    actions.append(save);
    if (!setup && environmentKeys.length) {
      const adopt = make("button", "settings-command", "Skopiuj wartości zmiennych do Siloscope");
      adopt.type = "button";
      adopt.addEventListener("click", async () => {
        adopt.disabled = true;
        try {
          const result = await request("/api/connections/adopt", { method: "POST" });
          status.textContent = `Skopiowano wartości: ${result.copied}. Usuń te zmienne z kontenera i odtwórz go, aby edytować je tutaj.`;
        } catch (error) {
          status.textContent = error.message;
        } finally {
          adopt.disabled = false;
        }
      });
      actions.append(adopt);
    }
    form.append(actions);
    form.addEventListener("submit", async event => {
      event.preventDefault();
      if (saving || !dirty) return;
      const values = {};
      for (const [key, read] of readers) {
        const value = read();
        if (value !== undefined) values[key] = value;
      }
      saving = true;
      save.disabled = true;
      status.textContent = setup ? "Sprawdzanie Silo…" : "Sprawdzanie ustawień…";
      try {
        await request(setup ? "/api/setup" : "/api/connections", {
          method: setup ? "POST" : "PUT",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(setup ? { values, code: code.value } : { values }),
        });
        await waitForRestart(status);
      } catch (error) {
        status.textContent = error.message;
        saving = false;
        save.disabled = false;
      }
    });
    container.append(form);
  }

  return {
    waitForRestart,
    open: (container, status) => render(container, status),
    setup: (container, status) => render(container, status, { setup: true }),
    canLeave: () => !saving,
    leave: () => { generation += 1; },
  };
})();
